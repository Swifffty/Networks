package network

import (
	"net"
	"net/netip"
	"time"

	"google.golang.org/protobuf/proto"
	"snakes_lab/game"
	p "snakes_lab/protocol"
	"snakes_lab/wire"
)

func localAddress(addr netip.Addr) bool {
	if addr.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		ip, _, err := net.ParseCIDR(a.String())
		if err == nil && ip.Equal(net.IP(addr.AsSlice())) {
			return true
		}
	}
	return false
}

func (e *Engine) catalogue(m *p.GameMessage, from netip.AddrPort) {
	if from == e.course {
		e.courseSeen = time.Now()
	}
	for _, a := range m.GetAnnouncement().GetGames() {
		if !wire.ValidGameName(a.GetGameName()) {
			continue
		}
		cfg, err := wire.ConfigFromProto(a.GetConfig())
		if err != nil {
			continue
		}
		n, playing, masters, deputies := 0, 0, 0, 0
		ids := map[int32]bool{}
		valid := true
		for _, v := range a.GetPlayers().GetPlayers() {
			n++
			if v.GetId() <= 0 || ids[v.GetId()] || !wire.ValidPlayerName(v.GetName()) || v.GetScore() < 0 || !validStatus(v.GetStatus()) || !validType(v.GetType()) {
				valid = false
				break
			}
			ids[v.GetId()] = true
			switch v.GetRole() {
			case p.NodeRole_MASTER:
				masters++
				if v.IpAddress != nil || v.Port != nil {
					valid = false
				}
			case p.NodeRole_DEPUTY:
				deputies++
				fallthrough
			case p.NodeRole_NORMAL:
				if !wire.ValidIPv4(v.GetIpAddress()) || v.GetPort() < 1 || v.GetPort() > 65535 {
					valid = false
				}
			default:
				valid = false
			}
			if v.GetStatus() == p.PlayerStatus_PLAYING {
				playing++
			}
		}
		if !valid || n < 1 || n > game.MaxParticipants || playing > game.MaxSnakes || masters != 1 || (n == 1 && deputies != 0) || (n > 1 && deputies != 1) {
			continue
		}
		endpoint := from
		if from != e.course && localAddress(from.Addr()) {
			endpoint = netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), from.Port())
		}
		key := a.GetGameName() + " @ " + endpoint.String()
		addr := from

		if g, ok := e.catalog[key]; ok && from != e.course && localAddress(from.Addr()) && localAddress(g.addr.Addr()) {
			addr = g.addr
		}
		source := "Локальная сеть"
		if from == e.course {
			source = "Сервер курса"
		}
		if _, ok := e.catalog[key]; ok || len(e.catalog) < maxCatalog {
			e.catalog[key] = Entry{Key: key, Name: a.GetGameName(), Endpoint: addr.String(), Source: source, Config: cfg, Players: n, Snakes: playing, CanJoin: a.GetCanJoin() && n < game.MaxParticipants && playing < game.MaxSnakes, seen: time.Now(), addr: addr}
		}
		if e.phase == "joining" && from == e.master && a.GetGameName() == e.name && !e.cfgKnown {
			e.cfg = cfg
			e.cfgKnown = true
			e.applyBuffered()
		}
	}
}
func (e *Engine) announce(to netip.AddrPort) bool {
	if e.state == nil || !e.masterMode {
		return false
	}
	a := &p.GameAnnouncement{Players: wire.EncodePlayers(e.state.Players, e.id), Config: wire.ConfigToProto(e.cfg), CanJoin: proto.Bool(len(e.state.Players) < game.MaxParticipants && e.world.CanPlaceSnake()), GameName: proto.String(e.name)}
	m := e.messageFor(&p.GameMessage_AnnouncementMsg{Games: []*p.GameAnnouncement{a}}, 0)
	if to.IsValid() {
		return e.write(m, to)
	}
	if m == nil {
		return false
	}
	b, err := wire.Marshal(m)
	if err != nil {
		e.finish(err.Error())
		return false
	}
	n := multicastSend(e.conn, b, interfaces())
	e.lastAnnounce = time.Now()
	return n > 0
}
func (e *Engine) discover(to netip.AddrPort) {
	if to.IsValid() {
		e.write(e.messageFor(&p.GameMessage_DiscoverMsg{}, 0), to)
	}
}
func (e *Engine) timers(now time.Time) {
	for k, g := range e.catalog {
		if now.Sub(g.seen) >= 3*time.Second {
			delete(e.catalog, k)
		}
	}
	if e.queueFailure {
		e.finish("Переполнена очередь управляющих сообщений")
		return
	}
	if (e.phase == "idle" || e.phase == "recovering") && now.Sub(e.lastDiscover) >= time.Second {
		e.discover(e.course)
		e.lastDiscover = now
	}
	if e.phase == "idle" {
		return
	}
	if e.phase == "recovering" {
		if now.After(e.recoveryUntil) {
			e.finish("Не удалось найти нового ведущего")
			return
		}
		for _, g := range e.catalog {
			if g.Name == e.name && g.addr != e.master && g.seen.After(e.recoveryUntil.Add(-3*time.Second)) {
				old := e.master
				delete(e.peers, old)
				e.master = g.addr
				e.replay = make(map[netip.AddrPort]*replay)
				e.masterID = 0
				e.tentativeID = 0
				e.id = 0
				e.joined = false
				e.cfg = g.Config
				e.cfgKnown = true
				e.buffered = nil
				e.resetOutgoing()
				e.phase = "joining"
				e.deadline = now.Add(5 * time.Second)
				e.reliable(e.joinRequest, g.addr)
				return
			}
		}
		return
	}
	if e.phase == "joining" {
		if now.After(e.deadline) {
			if !e.joined && e.joinRequest != nil {
				e.phase = "recovering"
				e.recoveryUntil = now.Add(3 * time.Second)
				e.resetOutgoing()
				return
			}
			e.finish("Не получены подтверждение, конфигурация или состояние игры")
			return
		}
		if e.joined && !e.cfgKnown && now.Sub(e.lastConfigRequest) >= 500*time.Millisecond {
			e.discover(e.master)
			e.lastConfigRequest = now
		}
	}
	if e.phase == "leaving" && now.After(e.deadline) {
		e.finish("")
		return
	}
	e.retryPending(now)
	if e.phase == "idle" {
		return
	}

	if e.masterMode {
		if e.phase != "active" {
			return
		}
		var lost []int32
		for _, v := range e.state.Players {
			if v.ID == e.id {
				continue
			}
			a := addrOf(&v)
			q := e.peers[a]
			if q == nil || now.Sub(q.lastSeen) >= timeout {
				lost = append(lost, v.ID)
			} else if now.Sub(q.lastSent) >= repeatEvery {
				e.ping(a, v.ID)
			}
		}
		if len(lost) > 0 {
			for _, id := range lost {
				e.remove(id)
			}
			d := e.ensureDeputy()
			e.changed()
			e.notifyDeputy(d)
		}
		if e.phase != "active" {
			return
		}
		if !now.Before(e.nextTick) {
			e.nextTick = e.nextTick.Add(e.tickDelay())
			if !e.nextTick.After(now) {
				e.nextTick = now.Add(e.tickDelay())
			}
			e.tick()
		}
		if e.masterMode && now.Sub(e.lastAnnounce) >= time.Second {
			e.announce(netip.AddrPort{})
		}
		return
	}
	if !e.joined {
		return
	}
	if e.statusWaiting && now.Sub(e.statusSince) >= 2*time.Second {

		if e.statusAck || e.outgoing(pendingKey{e.master, e.statusRequest}) == nil {
			e.statusWaiting = false
			if v := e.player(e.id); v != nil && v.Status != e.statusDesired {
				e.message = "Статус не изменился. Можно повторить запрос."
			}
		}
	}
	q := e.peers[e.master]
	if q == nil || now.Sub(q.lastSeen) >= timeout {
		if e.phase == "leaving" {
			if !e.awaitingMaster {
				if d := e.deputy(); d != nil && addrOf(d).IsValid() && addrOf(d) != e.master {
					e.switchMaster(addrOf(d), d.ID)
					return
				}
			}
			e.finish("")
			return
		}
		if e.phase == "joining" {
			if e.id > 0 {
				e.finish("Ведущий недоступен до получения состояния")
			}
			return
		}
		if e.awaitingMaster {
			e.finish("Новый ведущий недоступен")
			return
		}
		if e.isDeputy() {
			e.promote()
			return
		}
		d := e.deputy()
		if d == nil || !addrOf(d).IsValid() || addrOf(d) == e.master {
			e.finish("Ведущий и заместитель недоступны")
			return
		}
		e.switchMaster(addrOf(d), d.ID)
		return
	}
	if now.Sub(q.lastSent) >= repeatEvery {
		e.ping(e.master, e.masterID)
	}

}

func (e *Engine) ping(to netip.AddrPort, id int32) {
	for _, qmap := range []map[pendingKey]*pending{e.pending, e.waiting} {
		for k, q := range qmap {
			if k.to == to && q.m.GetPing() != nil {
				return
			}
		}
	}
	e.reliable(e.messageFor(&p.GameMessage_PingMsg{}, id), to)
}
