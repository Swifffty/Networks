package game

import "errors"

var ErrBadSnake = errors.New("bad snake encoding")

func unitStep(a, b Point, w, h int) Point {
	dx, dy := b.X-a.X, b.Y-a.Y
	if dx > 1 {
		dx -= w
	} else if dx < -1 {
		dx += w
	}
	if dy > 1 {
		dy -= h
	} else if dy < -1 {
		dy += h
	}
	return Point{dx, dy}
}



func EncodeSnake(cells []Point, w, h int) []Point {
	if len(cells) == 0 {
		return nil
	}
	out := []Point{cells[0]}
	var cur, dir Point
	for i := 1; i < len(cells); i++ {
		step := unitStep(cells[i-1], cells[i], w, h)
		switch {
		case cur == (Point{}):
			cur, dir = step, step
		case step == dir:
			cur.X += step.X
			cur.Y += step.Y
		default:
			out = append(out, cur)
			cur, dir = step, step
		}
	}
	if cur != (Point{}) {
		out = append(out, cur)
	}
	return out
}

func sign(v int) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}


func DecodeSnake(pts []Point, w, h int) ([]Point, error) {
	if len(pts) == 0 || w < MinSize || w > MaxSize || h < MinSize || h > MaxSize {
		return nil, ErrBadSnake
	}
	cur := WrapPoint(pts[0], w, h)
	cells := []Point{cur}
	for _, off := range pts[1:] {
		if (off.X != 0) == (off.Y != 0) {
			return nil, ErrBadSnake
		}
		if off.X < -MaxSnakeLen || off.X > MaxSnakeLen || off.Y < -MaxSnakeLen || off.Y > MaxSnakeLen {
			return nil, ErrBadSnake
		}
		n := abs(off.X) + abs(off.Y)
		if n > MaxSnakeLen-1 {
			return nil, ErrBadSnake
		}
		sx, sy := sign(off.X), sign(off.Y)
		for k := 0; k < n; k++ {
			cur = WrapPoint(Point{cur.X + sx, cur.Y + sy}, w, h)
			cells = append(cells, cur)
		}
		if len(cells) > MaxSnakeLen {
			return nil, ErrBadSnake
		}
	}
	if len(cells) < MinSnakeLen {
		return nil, ErrBadSnake
	}
	return cells, nil
}
