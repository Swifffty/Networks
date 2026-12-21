package network

import (
	"math"
	"net"
	"net/netip"
	"time"

	"google.golang.org/protobuf/proto"
	"snakes_lab/game"
	p "snakes_lab/protocol"
	"snakes_lab/wire"
)

func validStatus(s p.PlayerStatus) bool {
	return s == p.PlayerStatus_PLAYING || s == p.PlayerStatus_VIEWING
}
func validType(t p.PlayerType) bool { return t == p.PlayerType_HUMAN || t == p.PlayerType_ROBOT }
func (e *Engine) receive(m *p.GameMessage, from netip.AddrPort, multicast bool) {
	if !from.IsValid() || !from.Addr().Is4() || from.Port() == 0 {
		return
	}
	if m.GetAnnouncement() != nil {
		e.catalogue(m, from)
		return
	}
	if m.GetDiscover() != nil {
		if e.masterMode && e.phase == "active" {
			e.announce(from)
		}
		return
	}
	if multicast {
		return
	}
	if e.phase == "idle" || m.GetGameName() != e.name || !wire.ValidGameName(m.GetGameName()) {
		return
	}
	if m.GetAck() != nil {
		e.receiveAck(m, from)
		return
	}

	if e.masterMode {
		if from == e.previousMaster && m.GetSenderId() == e.previousMasterID && m.GetJoin() == nil {
			return
		}
		e.receiveMaster(m, from)
		return
	}
	if from != e.master {
		if e.awaitingMaster {
			return
		}
		d := e.deputy()
		r := m.GetNodeRoleChange()
		if d == nil || from != addrOf(d) || m.GetSenderId() != d.ID || m.GetReceiverId() != e.id || e.state == nil {
			return
		}
		validRole := r != nil && r.SenderRole != nil && r.GetSenderRole() == p.NodeRole_MASTER && (r.ReceiverRole == nil || r.GetReceiverRole() == p.NodeRole_DEPUTY) && r.GetStateOrder() > e.state.Order && r.GetStateOrder() >= e.roleOrder
		gs := m.GetState().GetState()
		validState := gs != nil && gs.GetStateOrder() > e.state.Order && gs.GetStateOrder() >= e.roleOrder && e.basicState(gs, d.ID, e.id, from)
		if validState {
			_, err := e.decode(gs, d.ID, from)
			validState = err == nil
		}
		if !validRole && !validState {
			return
		}

		e.switchMaster(from, d.ID)
	}
	e.receiveClient(m, from)
}
func (e *Engine) replayed(from netip.AddrPort, m *p.GameMessage) bool {
	if r := e.replay[from]; r != nil {
		if a, ok := r.lookup(m.GetMsgSeq()); ok {
			if a != nil {
				if m.GetJoin() == nil && a.GetReceiverId() != m.GetSenderId() {
					return true
				}
				if v := e.peers[from]; v != nil {
					v.lastSeen = time.Now()
				}
				if a.GetError() != nil {
					if e.outgoing(pendingKey{from, a.GetMsgSeq()}) != nil || e.controlRoom(from) {
						e.reliable(a, from)
					}
				} else {
					e.write(a, from)
				}
			}
			return true
		}
	}
	return false
}
func (e *Engine) receiveAck(m *p.GameMessage, from netip.AddrPort) {
	k := pendingKey{from, m.GetMsgSeq()}
	q := e.pending[k]
	if q == nil || !q.transmitted {
		return
	}
	if e.masterMode {
		if q.m.GetError() != nil && q.m.ReceiverId == nil {
			if m.SenderId != nil || m.GetReceiverId() != e.id {
				return
			}
		} else {
			v := e.byAddr(from)
			if v == nil || m.GetSenderId() != v.ID || m.GetReceiverId() != e.id {
				return
			}
		}
	} else {
		if from != e.master || m.GetSenderId() <= 0 || (e.masterID != 0 && m.GetSenderId() != e.masterID) {
			return
		}
		if q.m.GetJoin() != nil {
			if m.GetReceiverId() <= 0 || m.GetReceiverId() == m.GetSenderId() || (e.tentativeID != 0 && m.GetReceiverId() != e.tentativeID) {
				return
			}
			e.id = m.GetReceiverId()
			e.masterID = m.GetSenderId()
			e.joined = true
			e.touch(from)
			e.applyBuffered()
		} else if m.GetReceiverId() != e.id || e.id <= 0 {
			return
		}
	}
	delete(e.pending, k)
	if v := e.peers[from]; v != nil {
		v.lastSeen = time.Now()
	}
	if e.masterMode && e.phase == "leaving" && from == e.handoffPeer && m.GetMsgSeq() == e.handoffSeq {
		if e.handoffStage == 1 {
			e.handoffStage = 2
			e.handoffSeq = e.roleTo(e.byAddr(from), p.NodeRole_NORMAL.Enum(), p.NodeRole_MASTER.Enum(), e.state.Order+1)
		} else if e.handoffStage == 2 {
			e.finish("")
		}
		return
	}
	if !e.masterMode && e.phase == "leaving" && m.GetMsgSeq() == e.leaveRequest {
		e.finish("")
		return
	}
	if !e.masterMode && e.statusWaiting && m.GetMsgSeq() == e.statusRequest {
		e.statusAck = true
		e.checkStatus()
	}
}
func (e *Engine) receiveMaster(m *p.GameMessage, from netip.AddrPort) {
	j := m.GetJoin()
	if j != nil {
		if m.SenderId != nil || (m.ReceiverId != nil && m.GetReceiverId() != e.id) || j.GetGameName() != e.name || !wire.ValidPlayerName(j.GetPlayerName()) || !validStatus(j.GetRequestedStatus()) || !validType(j.GetPlayerType()) {
			return
		}
		if e.replayed(from, m) {
			return
		}
		if len(e.replay) >= maxEndpoints && e.replay[from] == nil {
			return
		}
		if v := e.byAddr(from); v != nil {
			e.touch(from)
			e.respond(from, m, e.ack(m, v.ID))
			if e.phase == "active" {
				e.stateTo(v)
			}
			return
		}
		if e.phase != "active" || !e.controlRoom(from) {
			return
		}
		if !e.canAddPlayer() {
			e.reject(from, m, "Game is full", 0)
			return
		}
		id := e.state.NextPlayerID
		if j.GetRequestedStatus() == p.PlayerStatus_PLAYING {
			if _, ok := e.world.PlaceSnake(id); !ok {
				e.reject(from, m, "No free snake slot or spawn position", 0)
				return
			}
		}
		e.state.NextPlayerID++
		e.state.Players = append(e.state.Players, wire.Player{ID: id, Name: j.GetPlayerName(), IP: from.Addr().String(), Port: int32(from.Port()), Role: p.NodeRole_NORMAL, Type: j.GetPlayerType(), Status: j.GetRequestedStatus()})
		e.touch(from)
		d := e.ensureDeputy()
		e.world.RefillFood()
		e.respond(from, m, e.ack(m, id))
		e.changed()
		e.notifyDeputy(d)
		return
	}

	if m.GetReceiverId() != e.id || m.GetSenderId() <= 0 {
		return
	}
	if e.replayed(from, m) {
		return
	}
	v := e.byAddr(from)
	if v == nil || v.ID != m.GetSenderId() {
		return
	}
	switch {
	case m.GetPing() != nil:
		e.touch(from)
		e.respond(from, m, e.ack(m, v.ID))
	case m.GetSteer() != nil:
		d := game.Dir(m.GetSteer().GetDirection())
		if !d.Valid() {
			return
		}
		q := e.touch(from)
		if v.Status == p.PlayerStatus_PLAYING && e.phase == "active" && m.GetMsgSeq() > q.steerSeq && e.setSteer(v.ID, d) {
			q.steerSeq = m.GetMsgSeq()
		}
		e.respond(from, m, e.ack(m, v.ID))
	case m.GetPlayerStatusChange() != nil:
		s := m.GetPlayerStatusChange().GetStatus()
		if !validStatus(s) || e.phase != "active" || !e.controlRoom(from) {
			return
		}
		q := e.touch(from)
		if m.GetMsgSeq() <= q.statusSeq {
			e.respond(from, m, e.ack(m, v.ID))
			e.stateTo(v)
			return
		}
		q.statusSeq = m.GetMsgSeq()
		changed, err := e.setStatus(v, s)
		if err != "" {
			e.reject(from, m, err, v.ID)
			return
		}
		e.respond(from, m, e.ack(m, v.ID))
		if changed {
			e.changed()
		} else {
			e.stateTo(v)
		}
	case m.GetLeave() != nil:
		if e.phase != "active" {
			return
		}
		e.touch(from)
		id := v.ID
		e.respond(from, m, e.ack(m, id))
		e.remove(id)
		d := e.ensureDeputy()
		e.changed()
		e.notifyDeputy(d)
	}
}
func (e *Engine) receiveClient(m *p.GameMessage, from netip.AddrPort) {
	if m.GetSenderId() <= 0 || (e.masterID != 0 && m.GetSenderId() != e.masterID) {
		return
	}
	if m.GetError() != nil && !e.joined {
		er := m.GetError()
		if (m.ReceiverId != nil && (e.tentativeID == 0 || m.GetReceiverId() != e.tentativeID)) || !wire.ValidText(er.GetErrorMessage(), wire.MaxErrorText) || e.joinRequest == nil || er.GetRequestSeq() != e.joinRequest.GetMsgSeq() {
			return
		}
		e.write(e.ack(m, m.GetSenderId()), from)
		e.finish(er.GetErrorMessage())
		return
	}
	if m.GetReceiverId() <= 0 || (e.id != 0 && m.GetReceiverId() != e.id) || (e.tentativeID != 0 && m.GetReceiverId() != e.tentativeID) {
		return
	}
	if e.replayed(from, m) {
		return
	}
	switch {
	case m.GetState() != nil:
		gs := m.GetState().GetState()
		if !e.basicState(gs, m.GetSenderId(), m.GetReceiverId(), from) {
			return
		}
		if e.cfgKnown {
			if _, err := e.decode(gs, m.GetSenderId(), from); err != nil {
				return
			}
		}
		if !e.joined {
			e.tentativeID = m.GetReceiverId()
			e.masterID = m.GetSenderId()
		}
		e.touch(from)
		e.respond(from, m, e.ack(m, m.GetSenderId()))
		if gs.GetStateOrder() < e.roleOrder {
			return
		}
		if e.joined && e.cfgKnown {
			e.applyState(m)
		} else if e.buffered == nil || gs.GetStateOrder() > e.buffered.GetState().GetState().GetStateOrder() {
			e.buffered = m
		}
	case m.GetPing() != nil:
		if !e.joined && e.tentativeID == 0 {
			return
		}
		e.touch(from)
		e.respond(from, m, e.ack(m, m.GetSenderId()))
	case m.GetError() != nil:
		er := m.GetError()
		if !e.joined || !wire.ValidText(er.GetErrorMessage(), wire.MaxErrorText) || er.GetRequestSeq() < 0 {
			return
		}
		e.touch(from)
		e.respond(from, m, e.ack(m, m.GetSenderId()))
		k := pendingKey{from, er.GetRequestSeq()}
		if q := e.pending[k]; q != nil && q.transmitted {
			delete(e.pending, k)
			if q.m.GetPlayerStatusChange() != nil && e.statusWaiting && e.statusRequest == er.GetRequestSeq() {
				e.statusWaiting = false
				e.message = er.GetErrorMessage()
			}
		}
	case m.GetNodeRoleChange() != nil:
		r := m.GetNodeRoleChange()
		if !e.joined || r.GetStateOrder() < 0 || (r.SenderRole == nil && r.ReceiverRole == nil) {
			return
		}
		assign := (r.SenderRole == nil || r.GetSenderRole() == p.NodeRole_MASTER) && r.ReceiverRole != nil && r.GetReceiverRole() == p.NodeRole_DEPUTY
		transfer := r.SenderRole != nil && r.GetSenderRole() == p.NodeRole_NORMAL && r.ReceiverRole != nil && r.GetReceiverRole() == p.NodeRole_MASTER
		announce := r.SenderRole != nil && r.GetSenderRole() == p.NodeRole_MASTER && r.ReceiverRole == nil
		if !assign && !transfer && !announce {
			return
		}
		if transfer {
			if e.phase != "active" || !e.readyToPromote() || r.GetStateOrder() != e.state.Order+1 {
				return
			}
		}
		e.touch(from)
		e.respond(from, m, e.ack(m, m.GetSenderId()))
		if e.state != nil && r.GetStateOrder() <= e.state.Order {
			return
		}
		if r.GetStateOrder() < e.roleOrder {
			return
		}
		if transfer {
			e.promote()
			return
		}
		e.roleOrder = r.GetStateOrder()
		if e.buffered != nil && e.buffered.GetState().GetState().GetStateOrder() < e.roleOrder {
			e.buffered = nil
		}
		if assign {
			e.roleHint = true
			e.waitingRole = p.NodeRole_DEPUTY
		}
	}
}
func (e *Engine) basicState(gs *p.GameState, masterID, ownID int32, from netip.AddrPort) bool {
	if gs == nil || gs.GetStateOrder() < 0 || gs.GetNextPlayerId() <= 0 || len(gs.GetPlayers().GetPlayers()) > game.MaxParticipants || len(gs.GetSnakes()) > game.MaxSnakes || len(gs.GetFoods()) > game.MaxFoodStatic+game.MaxSnakes {
		return false
	}
	var own, master bool
	deputies := 0
	ids := make(map[int32]bool)
	addresses := make(map[netip.AddrPort]bool)
	for _, v := range gs.GetPlayers().GetPlayers() {
		id := v.GetId()
		if id <= 0 || id >= gs.GetNextPlayerId() || ids[id] || !wire.ValidPlayerName(v.GetName()) || v.GetScore() < 0 || !validStatus(v.GetStatus()) || !validType(v.GetType()) {
			return false
		}
		ids[id] = true
		if id == masterID {
			if v.GetRole() != p.NodeRole_MASTER || v.IpAddress != nil || v.Port != nil {
				return false
			}
			master = true
		} else {
			if v.GetRole() == p.NodeRole_DEPUTY {
				deputies++
			}
			if v.GetRole() != p.NodeRole_NORMAL && v.GetRole() != p.NodeRole_DEPUTY {
				return false
			}
			if !wire.ValidIPv4(v.GetIpAddress()) || v.GetPort() < 1 || v.GetPort() > 65535 {
				return false
			}
			a := netip.AddrPortFrom(netip.MustParseAddr(v.GetIpAddress()), uint16(v.GetPort()))
			if addresses[a] {
				return false
			}
			addresses[a] = true
		}
		if id == ownID {
			if id == masterID || v.GetName() != e.playerName {
				return false
			}
			if !e.joined && !e.checkOwnEndpoint(v, from) {
				return false
			}
			own = true
		}
	}
	return own && master && deputies == 1
}


func (e *Engine) checkOwnEndpoint(v *p.GamePlayer, from netip.AddrPort) bool {
	local := e.conn.LocalAddr().(*net.UDPAddr)
	if v.GetPort() != int32(local.Port) {
		return false
	}
	addr, err := netip.ParseAddr(v.GetIpAddress())
	if err != nil || !addr.Is4() {
		return false
	}
	if !local.IP.IsUnspecified() {
		return local.AddrPort().Addr().Unmap() == addr
	}
	c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(from))
	if err != nil {
		return false
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap() == addr
}
func (e *Engine) decode(gs *p.GameState, masterID int32, from netip.AddrPort) (*wire.Snapshot, error) {
	s, err := wire.DecodeState(gs, e.cfg)
	if err != nil {
		return nil, err
	}
	for i := range s.Players {
		v := &s.Players[i]
		if v.ID == masterID {
			v.IP = from.Addr().String()
			v.Port = int32(from.Port())
		}
	}
	return s, nil
}
func (e *Engine) applyBuffered() {
	if e.joined && e.cfgKnown && e.buffered != nil {
		m := e.buffered
		e.buffered = nil
		if m.GetReceiverId() == e.id && m.GetSenderId() == e.masterID {
			e.applyState(m)
		}
	}
}
func (e *Engine) applyState(m *p.GameMessage) {
	gs := m.GetState().GetState()
	if gs.GetStateOrder() < e.roleOrder || (e.state != nil && gs.GetStateOrder() <= e.state.Order) {
		return
	}
	s, err := e.decode(gs, e.masterID, e.master)
	if err != nil {
		return
	}
	e.state = s
	e.awaitingMaster = false
	if e.roleHint && s.Order >= e.roleOrder {
		e.roleHint = false
	}
	if e.phase == "joining" || e.phase == "recovering" {
		e.phase = "active"
	}
	e.checkStatus()
	e.correctDirection()
}
func (e *Engine) checkStatus() {
	if !e.statusWaiting || !e.statusAck {
		return
	}
	v := e.player(e.id)
	if v != nil && v.Status == e.statusDesired {
		e.statusWaiting = false
	}
}
func (e *Engine) isDeputy() bool {
	v := e.player(e.id)
	return v != nil && (v.Role == p.NodeRole_DEPUTY || (e.roleHint && e.waitingRole == p.NodeRole_DEPUTY))
}
func (e *Engine) switchMaster(addr netip.AddrPort, id int32) {
	old := e.master
	if addr == old || !addr.IsValid() || id <= 0 {
		return
	}
	e.awaitingMaster = true
	e.roleHint = false
	e.master = addr
	e.masterID = id
	delete(e.peers, old)
	e.touch(addr)

	e.replay = make(map[netip.AddrPort]*replay)
	moved := make(map[pendingKey]*pending)
	for _, qmap := range []map[pendingKey]*pending{e.pending, e.waiting} {
		for k, q := range qmap {
			if k.to != old {
				continue
			}
			delete(qmap, k)
			q.m.ReceiverId = proto.Int32(id)
			moved[pendingKey{addr, k.seq}] = q
		}
	}
	delete(e.highest, old)

	for _, k := range orderedKeys(moved) {
		e.reliable(moved[k].m, addr)
	}
	e.message = "Связь переключена на заместителя"
}
func (e *Engine) readyToPromote() bool {
	v := e.player(e.id)
	return v != nil && v.Role == p.NodeRole_DEPUTY && e.state.Order >= e.roleOrder && e.state.Order < math.MaxInt32
}
func (e *Engine) promote() {
	if !e.readyToPromote() {
		return
	}
	oldID := e.masterID
	e.previousMaster = e.master
	e.previousMasterID = oldID
	var latestSteer *p.GameMessage
	for _, qmap := range []map[pendingKey]*pending{e.pending, e.waiting} {
		for k, q := range qmap {
			if k.to == e.master && q.m.GetSteer() != nil && (latestSteer == nil || q.m.GetMsgSeq() > latestSteer.GetMsgSeq()) {
				latestSteer = q.m
			}
		}
	}
	e.master = netip.AddrPort{}
	e.masterMode = true
	e.masterID = e.id
	e.world = game.NewWorld(e.cfg, nil)
	e.world.Snakes = e.state.Snakes
	e.world.Foods = e.state.Foods
	e.resetOutgoing()
	e.replay = make(map[netip.AddrPort]*replay)
	e.peers = make(map[netip.AddrPort]*peer)
	e.remove(oldID)
	v := e.player(e.id)
	if v == nil {
		e.finish("Нет собственного участника в снимке")
		return
	}
	v.Role = p.NodeRole_MASTER
	v.IP = ""
	v.Port = 0
	d := e.ensureDeputy()
	e.phase = "active"
	e.message = "Вы стали ведущим игры"
	if e.statusWaiting && !e.statusAck {
		if v := e.player(e.id); v != nil {
			_, err := e.setStatus(v, e.statusDesired)
			if err != "" {
				e.message = err
			}
		}
	}
	if latestSteer != nil {
		e.setSteer(e.id, game.Dir(latestSteer.GetSteer().GetDirection()))
	}
	e.statusWaiting = false
	e.awaitingMaster = false
	e.roleHint = false
	e.nextTick = time.Now().Add(e.tickDelay())
	for i := range e.state.Players {
		v := &e.state.Players[i]
		if v.ID != e.id {
			a := addrOf(v)
			e.touch(a)
			if e.replay[a] == nil {
				e.replay[a] = &replay{}
			}
			e.roleTo(v, p.NodeRole_MASTER.Enum(), nil, e.state.Order+1)
		}
	}
	e.changed()
	e.notifyDeputy(d)
	e.announce(netip.AddrPort{})
}
