package network

import (
	"snakes_lab/game"
	p "snakes_lab/protocol"
)

func (e *Engine) ownSnake() *game.Snake {
	if e.phase != "active" || e.state == nil {
		return nil
	}
	v := e.player(e.id)
	if v == nil || v.Status != p.PlayerStatus_PLAYING {
		return nil
	}
	for _, s := range e.state.Snakes {
		if s.PlayerID == e.id {
			return s
		}
	}
	return nil
}

func (e *Engine) localSteer(d game.Dir) {
	s := e.ownSnake()
	if s == nil || !d.Valid() {
		return
	}
	dx, dy := d.Delta()
	h := s.Head()
	if game.WrapPoint(game.Point{X: h.X + dx, Y: h.Y + dy}, e.cfg.Width, e.cfg.Height) == s.Cells[1] {
		return
	}
	if e.antiCollision {
		d = game.SafeDirection(e.cfg, e.state.Snakes, e.state.Foods, e.id, d)
	}
	e.sendDirection(s, d)
}

func (e *Engine) sendDirection(s *game.Snake, d game.Dir) {
	ok := false
	if e.masterMode {
		ok = e.setSteer(e.id, d)
	} else {
		ok = e.reliable(e.messageFor(&p.GameMessage_SteerMsg{Direction: p.Direction(d).Enum()}, e.masterID), e.master)
	}
	if ok {
		e.antiDirection = d
		e.antiHead = s.Head()
	}
}

func (e *Engine) correctDirection() {
	if !e.antiCollision || e.awaitingMaster {
		return
	}
	s := e.ownSnake()
	if s == nil {
		e.antiDirection = 0
		return
	}
	d := s.Dir
	if e.masterMode {
		if next, ok := e.steer[e.id]; ok {
			d = next
		}
	} else if e.antiDirection.Valid() && e.antiHead == s.Head() {
		d = e.antiDirection
	} else {
		e.antiDirection = 0
	}
	if safe := game.SafeDirection(e.cfg, e.state.Snakes, e.state.Foods, e.id, d); safe != d {
		e.sendDirection(s, safe)
	}
}
