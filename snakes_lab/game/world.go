package game

import "math/rand/v2"


type Snake struct {
	PlayerID int32
	Cells    []Point
	Dir      Dir
}

func (s *Snake) Head() Point { return s.Cells[0] }


type World struct {
	Cfg    Config
	Snakes []*Snake
	Foods  []Point
	rng    *rand.Rand
}

func NewWorld(cfg Config, rng *rand.Rand) *World {
	if rng == nil {
		rng = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}
	return &World{Cfg: cfg, rng: rng}
}

func (w *World) Wrap(p Point) Point { return WrapPoint(p, w.Cfg.Width, w.Cfg.Height) }

func (w *World) Snake(id int32) *Snake {
	for _, s := range w.Snakes {
		if s.PlayerID == id {
			return s
		}
	}
	return nil
}

func (w *World) RemoveSnake(id int32) bool {
	for i, s := range w.Snakes {
		if s.PlayerID == id {
			w.Snakes = append(w.Snakes[:i], w.Snakes[i+1:]...)
			return true
		}
	}
	return false
}

func (w *World) snakeCells() map[Point]bool {
	m := make(map[Point]bool)
	for _, s := range w.Snakes {
		for _, c := range s.Cells {
			m[c] = true
		}
	}
	return m
}

func (w *World) foodSet() map[Point]bool {
	m := make(map[Point]bool, len(w.Foods))
	for _, f := range w.Foods {
		m[f] = true
	}
	return m
}




func (w *World) PlaceSnake(id int32) (*Snake, bool) {
	return w.placeSnake(id, true)
}


func (w *World) CanPlaceSnake() bool {
	_, ok := w.placeSnake(0, false)
	return ok
}

func (w *World) placeSnake(id int32, commit bool) (*Snake, bool) {
	if len(w.Snakes) >= MaxSnakes || w.Snake(id) != nil {
		return nil, false
	}
	occ := w.snakeCells()
	food := w.foodSet()
	W, H := w.Cfg.Width, w.Cfg.Height
	dirs := []Dir{Up, Down, Left, Right}

	var indices []int
	if commit {
		indices = w.rng.Perm(W * H)
	}
	for i := 0; i < W*H; i++ {
		idx := i
		if commit {
			idx = indices[i]
		}
		head := Point{idx % W, idx / W}
		if food[head] || !w.squareFree(head, occ) {
			continue
		}
		if commit {
			w.rng.Shuffle(len(dirs), func(i, j int) { dirs[i], dirs[j] = dirs[j], dirs[i] })
		}
		for _, d := range dirs {
			dx, dy := d.Delta()
			tail := w.Wrap(Point{head.X + dx, head.Y + dy})
			if food[tail] {
				continue
			}
			s := &Snake{PlayerID: id, Cells: []Point{head, tail}, Dir: d.Opposite()}
			if commit {
				w.Snakes = append(w.Snakes, s)
			}
			return s, true
		}
	}
	return nil, false
}

func (w *World) squareFree(center Point, occ map[Point]bool) bool {
	for dy := -SpawnRadius; dy <= SpawnRadius; dy++ {
		for dx := -SpawnRadius; dx <= SpawnRadius; dx++ {
			if occ[w.Wrap(Point{center.X + dx, center.Y + dy})] {
				return false
			}
		}
	}
	return true
}


func (w *World) FoodTarget() int { return w.Cfg.FoodStatic + len(w.Snakes) }



func (w *World) RefillFood() {
	need := w.FoodTarget() - len(w.Foods)
	if need <= 0 {
		return
	}
	blocked := w.snakeCells()
	for _, f := range w.Foods {
		blocked[f] = true
	}
	var empty []Point
	for y := 0; y < w.Cfg.Height; y++ {
		for x := 0; x < w.Cfg.Width; x++ {
			if p := (Point{x, y}); !blocked[p] {
				empty = append(empty, p)
			}
		}
	}
	w.rng.Shuffle(len(empty), func(i, j int) { empty[i], empty[j] = empty[j], empty[i] })
	if need > len(empty) {
		need = len(empty)
	}
	w.Foods = append(w.Foods, empty[:need]...)
}


type StepResult struct {
	Dead   []int32
	Scores map[int32]int32
}


func (w *World) canTurn(s *Snake, d Dir) bool {
	dx, dy := d.Delta()
	next := w.Wrap(Point{s.Head().X + dx, s.Head().Y + dy})
	return next != s.Cells[1]
}




func (w *World) Step(steer map[int32]Dir) StepResult {
	res := StepResult{Scores: make(map[int32]int32)}
	foodAt := w.foodSet()
	eaten := make(map[Point]bool)


	for _, s := range w.Snakes {
		d := s.Dir
		if nd, ok := steer[s.PlayerID]; ok && nd.Valid() && w.canTurn(s, nd) {
			d = nd
		}
		dx, dy := d.Delta()
		head := w.Wrap(Point{s.Head().X + dx, s.Head().Y + dy})
		ate := foodAt[head]

		cells := make([]Point, 0, len(s.Cells)+1)
		cells = append(cells, head)
		cells = append(cells, s.Cells...)
		if !ate || len(s.Cells) >= MaxSnakeLen {
			cells = cells[:len(cells)-1]
		}
		if ate {
			eaten[head] = true
			res.Scores[s.PlayerID]++
		}
		s.Cells = cells
		s.Dir = d
	}
	if len(eaten) > 0 {
		kept := w.Foods[:0]
		for _, f := range w.Foods {
			if !eaten[f] {
				kept = append(kept, f)
			}
		}
		w.Foods = kept
	}


	dead := make([]bool, len(w.Snakes))
	for i, s := range w.Snakes {
		head := s.Head()
		for _, c := range s.Cells[1:] {
			if c == head {
				dead[i] = true
			}
		}
		for j, o := range w.Snakes {
			if i == j {
				continue
			}
			for _, c := range o.Cells {
				if c == head {
					dead[i] = true
					res.Scores[o.PlayerID]++
					break
				}
			}
		}
	}


	alive := w.Snakes[:0]
	for i, s := range w.Snakes {
		if dead[i] {
			res.Dead = append(res.Dead, s.PlayerID)
		} else {
			alive = append(alive, s)
		}
	}
	w.Snakes = alive
	w.RefillFood()
	return res
}
