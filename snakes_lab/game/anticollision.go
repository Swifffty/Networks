package game



func SafeDirection(cfg Config, snakes []*Snake, foods []Point, id int32, preferred Dir) Dir {
	food := make(map[Point]bool)
	for _, f := range foods {
		food[f] = true
	}
	var own *Snake
	blocked := make(map[Point]bool)
	dirs := []Dir{Up, Down, Left, Right}
	next := func(s *Snake, d Dir) Point {
		dx, dy := d.Delta()
		h := s.Head()
		return WrapPoint(Point{h.X + dx, h.Y + dy}, cfg.Width, cfg.Height)
	}
	for _, s := range snakes {
		if s.PlayerID == id {
			own = s
			continue
		}

		for _, c := range s.Cells[:len(s.Cells)-1] {
			blocked[c] = true
		}
		for _, d := range dirs {
			h := next(s, d)
			if h == s.Cells[1] {
				continue
			}
			blocked[h] = true
			if food[h] && len(s.Cells) < MaxSnakeLen {
				blocked[s.Cells[len(s.Cells)-1]] = true
			}
		}
	}
	if own == nil {
		return preferred
	}
	if !preferred.Valid() || next(own, preferred) == own.Cells[1] {
		preferred = own.Dir
	}
	for _, d := range append([]Dir{preferred, own.Dir}, dirs...) {
		h := next(own, d)
		if h == own.Cells[1] || blocked[h] {
			continue
		}
		n := len(own.Cells) - 1
		if food[h] && len(own.Cells) < MaxSnakeLen {
			n++
		}
		safe := true
		for _, c := range own.Cells[:n] {
			if c == h {
				safe = false
				break
			}
		}
		if safe {
			return d
		}
	}
	return preferred
}
