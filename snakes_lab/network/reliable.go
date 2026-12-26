package network

import (
	"net/netip"
	"sort"
	"time"

	p "snakes_lab/protocol"
	"snakes_lab/wire"
)

const (
	windowSize       int64 = 1024
	maxEndpoints           = 128
	maxPending             = 64
	maxWaiting             = 1024
	reservedSlots          = 8
	repeatEvery            = 100 * time.Millisecond
	timeout                = time.Second
)

type replay struct {
	high        int64
	initialized bool
	replies     map[int64]*p.GameMessage
}

func (r *replay) lookup(seq int64) (*p.GameMessage, bool) {
	if r.initialized && seq <= r.high-windowSize {
		return nil, true
	}
	m, ok := r.replies[seq]
	return m, ok
}
func (r *replay) save(seq int64, m *p.GameMessage) {
	if r.replies == nil {
		r.replies = make(map[int64]*p.GameMessage)
	}
	if !r.initialized || seq > r.high {
		r.high = seq
		r.initialized = true
		for n := range r.replies {
			if n <= r.high-windowSize {
				delete(r.replies, n)
			}
		}
	}
	r.replies[seq] = m
}

type pending struct {
	m             *p.GameMessage
	to            netip.AddrPort
	sent, started time.Time
	transmitted   bool
}
type pendingKey struct {
	to  netip.AddrPort
	seq int64
}
type peer struct {
	lastSeen, lastSent  time.Time
	steerSeq, statusSeq int64
}

func (e *Engine) resetOutgoing() {
	e.pending = make(map[pendingKey]*pending)
	e.waiting = make(map[pendingKey]*pending)
	e.highest = make(map[netip.AddrPort]int64)
}
func (e *Engine) dropOutgoing(to netip.AddrPort) {
	for _, q := range []map[pendingKey]*pending{e.pending, e.waiting} {
		for k := range q {
			if k.to == to {
				delete(q, k)
			}
		}
	}

}
func (e *Engine) outgoing(k pendingKey) *pending {
	if q := e.pending[k]; q != nil {
		return q
	}
	return e.waiting[k]
}
func (e *Engine) queueCounts(to netip.AddrPort) (int, int) {
	n, w := 0, 0
	for k := range e.pending {
		if k.to == to {
			n++
		}
	}
	for k := range e.waiting {
		if k.to == to {
			w++
		}
	}
	return n, w
}
func (e *Engine) controlRoom(to netip.AddrPort) bool {
	_, w := e.queueCounts(to)
	return w < maxWaiting-reservedSlots
}
func supersedes(m, old *p.GameMessage) bool {
	return (m.GetState() != nil && old.GetState() != nil) || (m.GetSteer() != nil && old.GetSteer() != nil)
}

func (e *Engine) reliable(m *p.GameMessage, to netip.AddrPort) bool {
	if m == nil || !to.IsValid() || e.highest[to]-m.GetMsgSeq() >= windowSize {
		return false
	}
	if _, err := wire.Marshal(m); err != nil {
		e.finish("Ошибка кодирования: " + err.Error())
		return false
	}
	k := pendingKey{to, m.GetMsgSeq()}
	if e.outgoing(k) != nil {
		return true
	}
	for _, q := range []map[pendingKey]*pending{e.pending, e.waiting} {
		for key, old := range q {
			if key.to == to && supersedes(m, old.m) {
				delete(q, key)
			}
		}
	}
	n, w := e.queueCounts(to)
	q := &pending{m: m, to: to}
	if n < sendLimit(m) && (w == 0 || m.GetError() == nil) {
		e.pending[k] = q
		e.sendPending(q, time.Now())
	} else {
		if w >= maxWaiting || (m.GetError() != nil && w >= maxWaiting-reservedSlots) {
			return false
		}
		e.waiting[k] = q
	}
	return e.outgoing(k) != nil
}
func sendLimit(m *p.GameMessage) int {
	if m.GetError() != nil {
		return maxPending - reservedSlots
	}
	return maxPending
}
func (e *Engine) sendPending(q *pending, now time.Time) {
	if q.started.IsZero() {
		q.started = now
	}
	q.sent = now
	if e.write(q.m, q.to) {
		q.transmitted = true
	}
}
func orderedKeys(q map[pendingKey]*pending) []pendingKey {
	keys := make([]pendingKey, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].seq < keys[j].seq })
	return keys
}
func (e *Engine) refreshPending(queue map[pendingKey]*pending, k pendingKey, now time.Time) bool {
	q := queue[k]
	if q == nil {
		return false
	}
	if e.masterMode && e.peers[k.to] == nil && q.m.GetError() != nil && !q.started.IsZero() && now.Sub(q.started) >= timeout {
		delete(queue, k)
		return false
	}
	if e.highest[k.to]-k.seq < windowSize {
		return true
	}
	delete(queue, k)
	switch {
	case q.m.GetLeave() != nil:
		if !e.masterMode && e.phase == "leaving" && k.to == e.master && k.seq == e.leaveRequest {
			e.finish("")
		}
	case q.m.GetJoin() != nil:
		if e.phase == "joining" && !e.joined && k.to == e.master && e.joinRequest != nil && e.joinRequest.GetMsgSeq() == k.seq {
			m := e.messageFor(q.m.GetJoin(), 0)
			if e.reliable(m, k.to) {
				e.joinRequest = m
			}
		}
	case q.m.GetPlayerStatusChange() != nil:
		if e.phase != "active" || k.to != e.master || !e.statusWaiting || e.statusRequest != k.seq {
			return false
		}
		v := e.player(e.id)
		if v == nil || v.Status == e.statusDesired {
			e.statusWaiting = false
			return false
		}
		m := e.messageFor(&p.GameMessage_PlayerStatusChangeMsg{Status: e.statusDesired.Enum()}, e.masterID)
		if e.reliable(m, k.to) {
			e.statusRequest = m.GetMsgSeq()
			e.statusSince = now
			e.statusAck = false
		} else {
			e.statusWaiting = false
		}
	case q.m.GetNodeRoleChange() != nil || q.m.GetState() != nil:
		if !e.masterMode || e.state == nil {
			return false
		}
		v := e.byAddr(k.to)
		if e.phase == "leaving" {
			if e.handoffPeer != k.to || e.handoffSeq != k.seq {
				return false
			}
			if e.handoffStage == 1 && v != nil && v.Role == p.NodeRole_DEPUTY && v.ID == q.m.GetReceiverId() {
				e.handoffSeq = e.stateTo(v)
			} else {
				e.finish("")
			}
		} else if e.phase == "active" && v != nil && v.ID == q.m.GetReceiverId() {
			e.stateTo(v)
		}
	}
	return false
}
func (e *Engine) retryPending(now time.Time) {

	for _, qmap := range []map[pendingKey]*pending{e.pending, e.waiting} {
		for _, k := range orderedKeys(qmap) {
			e.refreshPending(qmap, k, now)
			if e.phase == "idle" {
				return
			}
		}
	}
	counts := make(map[netip.AddrPort]int)
	for k := range e.pending {
		counts[k.to]++
	}
	for _, k := range orderedKeys(e.waiting) {
		q := e.waiting[k]
		if q == nil || counts[k.to] >= sendLimit(q.m) {
			continue
		}
		delete(e.waiting, k)
		e.pending[k] = q
		counts[k.to]++
	}

	keys := orderedKeys(e.pending)
	sort.SliceStable(keys, func(i, j int) bool { return e.pending[keys[i]].sent.Before(e.pending[keys[j]].sent) })
	stop := time.Now().Add(20 * time.Millisecond)
	for _, k := range keys {
		q := e.pending[k]
		if q == nil {
			continue
		}
		if !e.refreshPending(e.pending, k, now) {
			if e.phase == "idle" {
				return
			}
			continue
		}
		if now.Sub(q.sent) >= repeatEvery {
			e.sendPending(q, time.Now())
			if e.phase == "idle" {
				return
			}
		}
		if time.Now().After(stop) {
			break
		}
	}
}
