
package game

import (
	"errors"
	"fmt"
)


const (
	MinSize         = 10
	MaxSize         = 100
	MaxFoodStatic   = 10
	MinDelayMs      = 100
	MaxDelayMs      = 3000
	MaxSnakes       = 4
	MaxParticipants = 6
	MinSnakeLen     = 2
	MaxSnakeLen     = 32
	MaxPlayerName   = 24
	MaxGameName     = 32
	SpawnRadius     = 2
)


type Point struct{ X, Y int }


type Dir int32

const (
	Up    Dir = 1
	Down  Dir = 2
	Left  Dir = 3
	Right Dir = 4
)

func (d Dir) Valid() bool { return d >= Up && d <= Right }


func (d Dir) Delta() (int, int) {
	switch d {
	case Up:
		return 0, -1
	case Down:
		return 0, 1
	case Left:
		return -1, 0
	case Right:
		return 1, 0
	}
	return 0, 0
}

func (d Dir) Opposite() Dir {
	switch d {
	case Up:
		return Down
	case Down:
		return Up
	case Left:
		return Right
	case Right:
		return Left
	}
	return d
}


type Config struct {
	Width, Height int
	FoodStatic    int
	StateDelayMs  int
}

func DefaultConfig() Config {
	return Config{Width: 40, Height: 30, FoodStatic: 1, StateDelayMs: 1000}
}

var ErrBadConfig = errors.New("bad game config")

func (c Config) Validate() error {
	switch {
	case c.Width < MinSize || c.Width > MaxSize:
		return fmt.Errorf("%w: width %d not in %d..%d", ErrBadConfig, c.Width, MinSize, MaxSize)
	case c.Height < MinSize || c.Height > MaxSize:
		return fmt.Errorf("%w: height %d not in %d..%d", ErrBadConfig, c.Height, MinSize, MaxSize)
	case c.FoodStatic < 0 || c.FoodStatic > MaxFoodStatic:
		return fmt.Errorf("%w: food_static %d not in 0..%d", ErrBadConfig, c.FoodStatic, MaxFoodStatic)
	case c.StateDelayMs < MinDelayMs || c.StateDelayMs > MaxDelayMs:
		return fmt.Errorf("%w: state_delay_ms %d not in %d..%d", ErrBadConfig, c.StateDelayMs, MinDelayMs, MaxDelayMs)
	}
	return nil
}


func WrapPoint(p Point, w, h int) Point {
	return Point{X: ((p.X % w) + w) % w, Y: ((p.Y % h) + h) % h}
}
