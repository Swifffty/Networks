package network

import (
	"encoding/json"
	"log"
	"math"
	"net"
	"net/netip"
	"sort"
	"sync/atomic"
	"time"

	"snakes_lab/game"
	p "snakes_lab/protocol"
	"snakes_lab/wire"

	"google.golang.org/protobuf/proto"
)

const CourseHost = "snakes.ippolitov.me"
const CoursePort = 9193
const maxCatalog = 512

type Action struct {
	Kind, Name, Player, Key string
	Config                  game.Config
	Viewing                 bool
	Enabled                 bool
	Direction               game.Dir
}
type Entry struct {
	Key, Name, Endpoint, Source string
	Config                      game.Config
	Players, Snakes             int
	CanJoin                     bool
	seen                        time.Time
	addr                        netip.AddrPort
}
type View struct {
	Games                         []Entry
	Name, Phase, Error            string
	ID                            int32
	Config                        game.Config
	State                         *wire.Snapshot
	Local, Course, CourseResolved bool
	MasterEndpoint                string
	LocalPort                     int
	Busy                          bool
	IsMaster                      bool
	CanPlay                       bool
	AntiCollision                 bool
}
type Engine struct {
	Actions                                              chan Action
	view                                                 atomic.Value
	stop                                                 chan struct{}
	done                                                 chan struct{}
	dns                                                  <-chan netip.AddrPort
	course                                               netip.AddrPort
	courseSeen                                           time.Time
	conn, multi                                          *net.UDPConn
	ifaces                                               []iface
	catalog                                              map[string]Entry
	lastDiscover, lastAnnounce, lastView                 time.Time
	seq                                                  int64
	name, playerName, phase, message                     string
	id, masterID, tentativeID                            int32
	master                                               netip.AddrPort
	masterMode                                           bool
	cfg                                                  game.Config
	cfgKnown, joined                                     bool
	world                                                *game.World
	state                                                *wire.Snapshot
	buffered                                             *p.GameMessage
	peers                                                map[netip.AddrPort]*peer
	replay                                               map[netip.AddrPort]*replay
	pending                                              map[pendingKey]*pending
	waiting                                              map[pendingKey]*pending
	steer                                                map[int32]game.Dir
	nextTick, deadline, lastConfigRequest, recoveryUntil time.Time
	joinRequest                                          *p.GameMessage
	statusRequest, leaveRequest                          int64
	statusWaiting                                        bool
	statusDesired                                        p.PlayerStatus
	statusAck                                            bool
	statusSince                                          time.Time
	handoffStage                                         int
	handoffSeq                                           int64
	handoffPeer                                          netip.AddrPort
	roleOrder                                            int32
	waitingRole                                          p.NodeRole
	roleHint                                             bool
	awaitingMaster                                       bool
	previousMaster                                       netip.AddrPort
	previousMasterID                                     int32
	highest                                              map[netip.AddrPort]int64
	antiCollision                                        bool
	antiDirection                                        game.Dir
	antiHead                                             game.Point
}

func New(dns <-chan netip.AddrPort) (*Engine, error) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return nil, err
	}
	m, ifs, multiErr := listenMulticast()
	if multiErr != nil {
		log.Printf("multicast receive unavailable: %v", multiErr)
	}
	e := &Engine{Actions: make(chan Action, 64), stop: make(chan struct{}), done: make(chan struct{}), dns: dns, conn: c, multi: m, ifaces: ifs, catalog: make(map[string]Entry), phase: "idle"}
	e.resetSession()
	e.publish()
	go e.run()
	return e, nil
}
func (e *Engine) Close()       { close(e.stop); <-e.done }
func (e *Engine) JSON() []byte { return e.view.Load().([]byte) }
func (e *Engine) Submit(a Action) bool {
	select {
	case e.Actions <- a:
		return true
	default:
		return false
	}
}
func (e *Engine) resetSession() {
	e.name = ""
	e.playerName = ""
	e.id = 0
	e.masterID = 0
	e.tentativeID = 0
	e.master = netip.AddrPort{}
	e.masterMode = false
	e.phase = "idle"
	e.cfg = game.Config{}
	e.cfgKnown = false
	e.joined = false
	e.world = nil
	e.state = nil
	e.buffered = nil
	e.joinRequest = nil
	e.peers = make(map[netip.AddrPort]*peer)
	e.replay = make(map[netip.AddrPort]*replay)
	e.resetOutgoing()
	e.steer = make(map[int32]game.Dir)
	e.antiDirection = 0
	e.statusWaiting = false
	e.statusAck = false
	e.handoffStage = 0
	e.recoveryUntil = time.Time{}
	e.roleHint = false
	e.awaitingMaster = false
	e.previousMaster = netip.AddrPort{}
	e.previousMasterID = 0
	e.roleOrder = -1
	e.lastAnnounce = time.Time{}
	e.lastConfigRequest = time.Time{}
}
func (e *Engine) rotate() error {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return err
	}
	old := e.conn
	e.conn = c
	old.Close()
	e.seq = 0
	e.lastDiscover = time.Time{}
	return nil
}
func (e *Engine) finish(msg string) {
	if e.masterMode {
		for k, g := range e.catalog {
			if g.addr.Port() == uint16(e.conn.LocalAddr().(*net.UDPAddr).Port) && g.Name == e.name && localAddress(g.addr.Addr()) {
				delete(e.catalog, k)
			}
		}
	}
	e.resetSession()
	e.message = msg
	if err := e.rotate(); err != nil {
		e.message += "; UDP: " + err.Error()
	}
}
func (e *Engine) run() {
	defer close(e.done)
	defer func() {
		e.conn.Close()
		if e.multi != nil {
			e.multi.Close()
		}
	}()
	buf := make([]byte, wire.MaxDatagram+1)
	for {
		select {
		case <-e.stop:
			return
		default:
		}
		for i := 0; i < 16; i++ {
			select {
			case a := <-e.Actions:
				e.action(a)
			default:
				i = 16
			}
		}
		if e.dns != nil {
			select {
			case a, ok := <-e.dns:
				if !ok {
					e.dns = nil
				} else {
					e.course = a
				}
			default:
			}
		}

		for _, c := range []*net.UDPConn{e.conn, e.multi} {
			if c == nil {
				continue
			}
			for i := 0; i < 32; i++ {
				c.SetReadDeadline(time.Now().Add(time.Millisecond))
				n, from, err := c.ReadFromUDPAddrPort(buf)
				if err != nil {
					break
				}
				if n <= wire.MaxDatagram {
					if m, err := wire.Unmarshal(buf[:n]); err == nil {
						e.receive(m, from, c == e.multi)
					}
				}
				if c != e.conn && c != e.multi {
					break
				}
			}
		}
		now := time.Now()
		e.timers(now)
		if now.Sub(e.lastView) >= 50*time.Millisecond {
			e.publish()
			e.lastView = now
		}
	}
}
func (e *Engine) publish() {
	v := View{AntiCollision: e.antiCollision, Games: make([]Entry, 0, len(e.catalog)), Name: e.name, Phase: e.phase, Error: e.message, ID: e.id, Config: e.cfg, State: e.state, Local: len(e.ifaces) > 0, Course: !e.courseSeen.IsZero() && time.Since(e.courseSeen) < 3*time.Second, Busy: e.statusWaiting, IsMaster: e.masterMode, CourseResolved: e.course.IsValid(), MasterEndpoint: e.master.String(), LocalPort: e.conn.LocalAddr().(*net.UDPAddr).Port}
	for _, g := range e.catalog {
		v.Games = append(v.Games, g)
	}
	sort.Slice(v.Games, func(i, j int) bool {
		if v.Games[i].Name == v.Games[j].Name {
			return v.Games[i].Key < v.Games[j].Key
		}
		return v.Games[i].Name < v.Games[j].Name
	})
	if e.state != nil {
		w := e.world
		if w == nil {
			w = game.NewWorld(e.cfg, nil)
			w.Snakes = e.state.Snakes
			w.Foods = e.state.Foods
		}
		v.CanPlay = w.CanPlaceSnake()
	}
	b, err := json.Marshal(v)
	if err == nil {
		e.view.Store(b)
	}
}
func (e *Engine) player(id int32) *wire.Player {
	if e.state != nil {
		for i := range e.state.Players {
			if e.state.Players[i].ID == id {
				return &e.state.Players[i]
			}
		}
	}
	return nil
}
func addrOf(v *wire.Player) netip.AddrPort {
	if v == nil {
		return netip.AddrPort{}
	}
	a, err := netip.ParseAddr(v.IP)
	if err != nil || !a.Is4() || v.Port < 1 || v.Port > 65535 {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(a, uint16(v.Port))
}
func (e *Engine) byAddr(a netip.AddrPort) *wire.Player {
	if e.state != nil {
		for i := range e.state.Players {
			v := &e.state.Players[i]
			if addrOf(v) == a {
				return v
			}
		}
	}
	return nil
}
func (e *Engine) deputy() *wire.Player {
	if e.state != nil {
		for i := range e.state.Players {
			if e.state.Players[i].Role == p.NodeRole_DEPUTY {
				return &e.state.Players[i]
			}
		}
	}
	return nil
}
func (e *Engine) touch(a netip.AddrPort) *peer {
	v := e.peers[a]
	if v == nil {
		v = &peer{steerSeq: -1, statusSeq: -1}
		e.peers[a] = v
	}
	v.lastSeen = time.Now()
	return v
}
func (e *Engine) messageFor(payload any, toID int32) *p.GameMessage {
	if e.seq == math.MaxInt64 {
		e.finish("Исчерпан счётчик сообщений")
		return nil
	}
	e.seq++
	m := wire.NewEnvelope(e.seq, e.name)
	if e.id > 0 {
		m.SenderId = proto.Int32(e.id)
	}
	if toID > 0 {
		m.ReceiverId = proto.Int32(toID)
	}
	switch x := payload.(type) {
	case *p.GameMessage_PingMsg:
		m.Type = &p.GameMessage_Ping{Ping: x}
	case *p.GameMessage_SteerMsg:
		m.Type = &p.GameMessage_Steer{Steer: x}
	case *p.GameMessage_StateMsg:
		m.Type = &p.GameMessage_State{State: x}
	case *p.GameMessage_AnnouncementMsg:
		m.Type = &p.GameMessage_Announcement{Announcement: x}
		m.GameName = nil
		m.ReceiverId = nil
	case *p.GameMessage_DiscoverMsg:
		m.Type = &p.GameMessage_Discover{Discover: x}
		m.GameName = nil
		m.ReceiverId = nil
	case *p.GameMessage_JoinMsg:
		m.Type = &p.GameMessage_Join{Join: x}
		m.SenderId = nil
		m.ReceiverId = nil
	case *p.GameMessage_ErrorMsg:
		m.Type = &p.GameMessage_Error{Error: x}
	case *p.GameMessage_NodeRoleChangeMsg:
		m.Type = &p.GameMessage_NodeRoleChange{NodeRoleChange: x}
	case *p.GameMessage_PlayerStatusChangeMsg:
		m.Type = &p.GameMessage_PlayerStatusChange{PlayerStatusChange: x}
	case *p.GameMessage_LeaveMsg:
		m.Type = &p.GameMessage_Leave{Leave: x}
	}
	return m
}
func (e *Engine) write(m *p.GameMessage, to netip.AddrPort) bool {
	if m == nil || !to.IsValid() {
		return false
	}
	b, err := wire.Marshal(m)
	if err != nil {
		e.finish("Ошибка кодирования: " + err.Error())
		return false
	}
	if err := e.conn.SetWriteDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
		log.Printf("UDP %s: %v", to, err)
		return false
	}
	n, err := e.conn.WriteToUDPAddrPort(b, to)
	if err != nil || n != len(b) {
		log.Printf("UDP %s: sent %d/%d: %v", to, n, len(b), err)
		return false
	}
	if m.GetAck() == nil && m.GetDiscover() == nil && m.GetAnnouncement() == nil {
		if e.highest == nil {
			e.highest = make(map[netip.AddrPort]int64)
		}
		if m.GetMsgSeq() > e.highest[to] {
			e.highest[to] = m.GetMsgSeq()
		}
	}
	if peer := e.peers[to]; peer != nil {
		peer.lastSent = time.Now()
	}
	return true
}
func (e *Engine) ack(m *p.GameMessage, receiver int32) *p.GameMessage {
	a := wire.NewEnvelope(m.GetMsgSeq(), e.name)
	if e.id > 0 {
		a.SenderId = proto.Int32(e.id)
	} else if e.tentativeID > 0 {
		a.SenderId = proto.Int32(e.tentativeID)
	}
	if receiver > 0 {
		a.ReceiverId = proto.Int32(receiver)
	}
	a.Type = &p.GameMessage_Ack{Ack: &p.GameMessage_AckMsg{}}
	return a
}
func (e *Engine) respond(from netip.AddrPort, m, answer *p.GameMessage) bool {
	r := e.replay[from]
	if r == nil {
		if len(e.replay) >= maxEndpoints {
			return false
		}
		r = &replay{}
		e.replay[from] = r
	}
	r.save(m.GetMsgSeq(), answer)
	if answer.GetError() != nil {
		return e.reliable(answer, from)
	}
	return e.write(answer, from)
}
func (e *Engine) reject(from netip.AddrPort, m *p.GameMessage, text string, receiver int32) {
	a := e.messageFor(&p.GameMessage_ErrorMsg{ErrorMessage: proto.String(text), RequestSeq: proto.Int64(m.GetMsgSeq())}, receiver)
	if a != nil {
		e.respond(from, m, a)
	}
}
func (e *Engine) action(a Action) {
	switch a.Kind {
	case "clear":
		e.message = ""
	case "create", "course", "join":
		if e.phase != "idle" {
			return
		}
		e.message = ""
		if !wire.ValidPlayerName(a.Player) {
			e.message = "Имя игрока: от 1 до 24 байт UTF-8"
			return
		}
		if a.Kind != "join" && !wire.ValidGameName(a.Name) {
			e.message = "Имя игры: от 1 до 32 байт UTF-8"
			return
		}
		if a.Kind == "create" {
			if err := a.Config.Validate(); err != nil {
				e.message = err.Error()
				return
			}
		}
		if a.Kind == "course" {
			if !e.course.IsValid() {
				e.message = "Сервер курса недоступен"
				return
			}
			for _, g := range e.catalog {
				if g.Name == a.Name && g.addr == e.course {
					e.message = "Игра с таким именем уже есть на сервере"
					return
				}
			}
		}
		var g Entry
		if a.Kind == "join" {
			var ok bool
			g, ok = e.catalog[a.Key]
			if !ok {
				e.message = "Игра больше не доступна"
				return
			}
			if g.Players >= game.MaxParticipants || (!a.Viewing && !g.CanJoin) {
				e.message = "Нет места для подключения"
				return
			}
		}
		if err := e.rotate(); err != nil {
			e.message = err.Error()
			return
		}
		e.resetSession()
		e.playerName = a.Player
		if a.Kind == "create" {
			e.create(a)
			return
		}
		status := p.PlayerStatus_PLAYING
		if a.Viewing {
			status = p.PlayerStatus_VIEWING
		}
		if a.Kind == "course" {
			e.beginJoin(a.Name, e.course, game.Config{}, false, status)
		} else {
			e.beginJoin(g.Name, g.addr, g.Config, true, status)
		}
	case "anticollision":
		e.antiCollision = a.Enabled
		e.antiDirection = 0
		if a.Enabled && !e.masterMode {
			e.correctDirection()
		}
	case "steer":
		e.localSteer(a.Direction)
	case "status":
		if e.phase != "active" || e.statusWaiting {
			return
		}
		v := e.player(e.id)
		if v == nil {
			return
		}
		s := p.PlayerStatus_PLAYING
		if a.Viewing {
			s = p.PlayerStatus_VIEWING
		}
		if e.masterMode {
			changed, err := e.setStatus(v, s)
			if err != "" {
				e.message = err
			} else if changed {
				e.changed()
			}
		} else {
			m := e.messageFor(&p.GameMessage_PlayerStatusChangeMsg{Status: s.Enum()}, e.masterID)
			if e.reliable(m, e.master) {
				e.statusWaiting = true
				e.statusDesired = s
				e.statusAck = false
				e.statusRequest = m.GetMsgSeq()
				e.statusSince = time.Now()
			}
		}
	case "leave":
		e.leave()
	case "robot":
		if e.phase == "active" && e.masterMode && e.course.IsValid() {
			if e.announce(e.course) {
				e.message = "Приглашение роботу отправлено. Нужна прямая UDP-связность."
			} else {
				e.message = "Не удалось отправить приглашение роботу"
			}
		}
	}
}
func (e *Engine) canAddPlayer() bool {
	return e.state != nil && len(e.state.Players) < game.MaxParticipants && e.state.NextPlayerID > 0 && e.state.NextPlayerID < math.MaxInt32
}
func (e *Engine) create(a Action) {
	e.name = a.Name
	e.cfg = a.Config
	e.cfgKnown = true
	e.id = 1
	e.masterID = 1
	e.masterMode = true
	e.joined = true
	e.phase = "active"
	e.world = game.NewWorld(e.cfg, nil)
	e.world.PlaceSnake(1)
	e.world.RefillFood()
	e.state = &wire.Snapshot{NextPlayerID: 2, Players: []wire.Player{{ID: 1, Name: a.Player, Role: p.NodeRole_MASTER, Status: p.PlayerStatus_PLAYING}}}
	e.syncWorld()
	e.nextTick = time.Now().Add(e.tickDelay())
	e.announce(netip.AddrPort{})
}
func (e *Engine) beginJoin(name string, addr netip.AddrPort, cfg game.Config, known bool, status p.PlayerStatus) {
	e.name = name
	e.master = addr
	e.cfg = cfg
	e.cfgKnown = known
	e.phase = "joining"
	e.deadline = time.Now().Add(5 * time.Second)
	e.joinRequest = e.messageFor(&p.GameMessage_JoinMsg{PlayerName: proto.String(e.playerName), GameName: proto.String(name), RequestedStatus: status.Enum()}, 0)
	e.reliable(e.joinRequest, addr)
}
func (e *Engine) tickDelay() time.Duration {
	return time.Duration(e.cfg.StateDelayMs) * time.Millisecond
}
func (e *Engine) syncWorld() { e.state.Snakes = e.world.Snakes; e.state.Foods = e.world.Foods }
func (e *Engine) changed() {
	if e.state.Order == math.MaxInt32 {
		e.finish("Исчерпан счётчик состояний")
		return
	}
	e.state.Order++
	e.syncWorld()
	e.broadcast()
}
func (e *Engine) stateTo(v *wire.Player) int64 {
	if v == nil || v.ID == e.id {
		return -1
	}
	m := e.messageFor(&p.GameMessage_StateMsg{State: wire.EncodeState(e.state, e.cfg, e.id)}, v.ID)
	if e.reliable(m, addrOf(v)) {
		return m.GetMsgSeq()
	}
	return -1
}
func (e *Engine) broadcast() {
	if e.state == nil {
		return
	}
	for i := range e.state.Players {
		e.stateTo(&e.state.Players[i])
		if e.state == nil {
			return
		}
	}
}
func (e *Engine) ensureDeputy() int32 {
	if e.deputy() != nil {
		return 0
	}
	for i := range e.state.Players {
		v := &e.state.Players[i]
		if v.ID != e.id {
			v.Role = p.NodeRole_DEPUTY
			return v.ID
		}
	}
	return 0
}
func (e *Engine) roleTo(v *wire.Player, sender, receiver *p.NodeRole, order int32) int64 {
	if v == nil {
		return -1
	}
	m := e.messageFor(&p.GameMessage_NodeRoleChangeMsg{SenderRole: sender, ReceiverRole: receiver, StateOrder: proto.Int32(order)}, v.ID)
	if e.reliable(m, addrOf(v)) {
		return m.GetMsgSeq()
	}
	return -1
}
func (e *Engine) notifyDeputy(id int32) {
	if id > 0 && e.state != nil {
		e.roleTo(e.player(id), nil, p.NodeRole_DEPUTY.Enum(), e.state.Order)
	}
}
func (e *Engine) remove(id int32) {
	v := e.player(id)
	if v == nil {
		return
	}
	a := addrOf(v)
	for i := range e.state.Players {
		if e.state.Players[i].ID == id {
			e.state.Players = append(e.state.Players[:i], e.state.Players[i+1:]...)
			break
		}
	}
	e.world.RemoveSnake(id)
	e.world.RefillFood()
	delete(e.steer, id)
	delete(e.peers, a)
	e.dropOutgoing(a)
}
func (e *Engine) setStatus(v *wire.Player, s p.PlayerStatus) (bool, string) {
	if v.Status == s {
		return false, ""
	}
	if s == p.PlayerStatus_PLAYING {
		if _, ok := e.world.PlaceSnake(v.ID); !ok {
			return false, "No free snake slot or spawn position"
		}
	} else {
		e.world.RemoveSnake(v.ID)
		delete(e.steer, v.ID)
	}
	v.Status = s
	e.world.RefillFood()
	return true, ""
}
func (e *Engine) setSteer(id int32, d game.Dir) bool {
	s := e.world.Snake(id)
	if s == nil || !d.Valid() {
		return false
	}
	dx, dy := d.Delta()
	h := s.Head()
	if e.world.Wrap(game.Point{X: h.X + dx, Y: h.Y + dy}) == s.Cells[1] {
		return false
	}
	e.steer[id] = d
	return true
}
func (e *Engine) tick() {
	e.correctDirection()
	r := e.world.Step(e.steer)
	clear(e.steer)
	for id, score := range r.Scores {
		if v := e.player(id); v != nil {
			if v.Score > math.MaxInt32-score {
				v.Score = math.MaxInt32
			} else {
				v.Score += score
			}
		}
	}
	for _, id := range r.Dead {
		if v := e.player(id); v != nil {
			v.Status = p.PlayerStatus_VIEWING
		}
	}
	e.changed()
}
func (e *Engine) leave() {
	if e.phase == "idle" || e.phase == "leaving" {
		return
	}
	if e.phase == "joining" || e.phase == "recovering" {
		if e.id > 0 {
			e.write(e.messageFor(&p.GameMessage_LeaveMsg{}, e.masterID), e.master)
		}
		e.finish("")
		return
	}
	e.phase = "leaving"
	e.deadline = time.Now().Add(timeout)
	if e.masterMode {
		v := e.deputy()
		if v == nil || e.state.Order == math.MaxInt32 {
			e.finish("")
			return
		}
		e.handoffStage = 1
		e.handoffPeer = addrOf(v)
		e.handoffSeq = e.stateTo(v)
	} else {
		m := e.messageFor(&p.GameMessage_LeaveMsg{}, e.masterID)
		if e.reliable(m, e.master) {
			e.leaveRequest = m.GetMsgSeq()
		}
	}
}
