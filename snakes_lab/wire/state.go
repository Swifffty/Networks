package wire

import (
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"snakes_lab/game"
	"snakes_lab/protocol"
)

var ErrBadState = errors.New("invalid game state")

func badf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadState, fmt.Sprintf(format, a...))
}



type Player struct {
	ID     int32
	Name   string
	IP     string
	Port   int32
	Role   protocol.NodeRole
	Type   protocol.PlayerType
	Score  int32
	Status protocol.PlayerStatus
}


type Snapshot struct {
	Order        int32
	NextPlayerID int32
	Players      []Player
	Snakes       []*game.Snake
	Foods        []game.Point
}


func coord(x, y int) *protocol.GameState_Coord {
	c := &protocol.GameState_Coord{}
	if x != 0 {
		c.X = proto.Int32(int32(x))
	}
	if y != 0 {
		c.Y = proto.Int32(int32(y))
	}
	return c
}

func EncodePlayers(players []Player, omitAddrOf int32) *protocol.GamePlayers {
	out := &protocol.GamePlayers{}
	for _, p := range players {
		gp := &protocol.GamePlayer{
			Name:   proto.String(p.Name),
			Id:     proto.Int32(p.ID),
			Role:   p.Role.Enum(),
			Type:   p.Type.Enum(),
			Score:  proto.Int32(p.Score),
			Status: p.Status.Enum(),
		}
		if p.ID != omitAddrOf && p.IP != "" {
			gp.IpAddress = proto.String(p.IP)
			gp.Port = proto.Int32(p.Port)
		}
		out.Players = append(out.Players, gp)
	}
	return out
}


func EncodeState(s *Snapshot, cfg game.Config, omitAddrOf int32) *protocol.GameState {
	gs := &protocol.GameState{
		StateOrder:   proto.Int32(s.Order),
		NextPlayerId: proto.Int32(s.NextPlayerID),
		Players:      EncodePlayers(s.Players, omitAddrOf),
	}
	for _, sn := range s.Snakes {
		ps := &protocol.GameState_Snake{
			PlayerId:      proto.Int32(sn.PlayerID),
			HeadDirection: protocol.Direction(sn.Dir).Enum(),
		}
		for _, p := range game.EncodeSnake(sn.Cells, cfg.Width, cfg.Height) {
			ps.Points = append(ps.Points, coord(p.X, p.Y))
		}
		gs.Snakes = append(gs.Snakes, ps)
	}
	for _, f := range s.Foods {
		gs.Foods = append(gs.Foods, coord(f.X, f.Y))
	}
	return gs
}


func DecodeState(gs *protocol.GameState, cfg game.Config) (*Snapshot, error) {
	if gs == nil || cfg.Validate() != nil {
		return nil, badf("nil state")
	}
	s := &Snapshot{Order: gs.GetStateOrder(), NextPlayerID: gs.GetNextPlayerId()}
	for _, gp := range gs.GetPlayers().GetPlayers() {
		s.Players = append(s.Players, Player{
			ID:     gp.GetId(),
			Name:   gp.GetName(),
			IP:     gp.GetIpAddress(),
			Port:   gp.GetPort(),
			Role:   gp.GetRole(),
			Type:   gp.GetType(),
			Score:  gp.GetScore(),
			Status: gp.GetStatus(),
		})
	}
	for _, ps := range gs.GetSnakes() {
		pts := make([]game.Point, 0, len(ps.GetPoints()))
		for _, c := range ps.GetPoints() {
			pts = append(pts, game.Point{X: int(c.GetX()), Y: int(c.GetY())})
		}
		cells, err := game.DecodeSnake(pts, cfg.Width, cfg.Height)
		if err != nil {
			return nil, badf("snake of player %d: %v", ps.GetPlayerId(), err)
		}
		s.Snakes = append(s.Snakes, &game.Snake{
			PlayerID: ps.GetPlayerId(),
			Cells:    cells,
			Dir:      game.Dir(ps.GetHeadDirection()),
		})
	}
	for _, c := range gs.GetFoods() {
		s.Foods = append(s.Foods, game.Point{X: int(c.GetX()), Y: int(c.GetY())})
	}
	if err := Validate(s, cfg); err != nil {
		return nil, err
	}
	return s, nil
}


func Validate(s *Snapshot, cfg game.Config) error {
	if s == nil || cfg.Validate() != nil {
		return badf("bad config or nil snapshot")
	}
	if s.Order < 0 {
		return badf("negative state_order")
	}
	if s.NextPlayerID <= 0 {
		return badf("bad next_player_id %d", s.NextPlayerID)
	}
	if n := len(s.Players); n == 0 || n > game.MaxParticipants {
		return badf("%d players", n)
	}

	byID := make(map[int32]*Player, len(s.Players))
	var masters, deputies, noAddr, playing int
	addresses := make(map[string]bool)
	for i := range s.Players {
		p := &s.Players[i]
		if p.ID <= 0 || p.ID >= s.NextPlayerID {
			return badf("player id %d out of range", p.ID)
		}
		if byID[p.ID] != nil {
			return badf("duplicate player id %d", p.ID)
		}
		byID[p.ID] = p
		if !ValidPlayerName(p.Name) {
			return badf("bad name of player %d", p.ID)
		}
		if p.Score < 0 {
			return badf("negative score of player %d", p.ID)
		}
		switch p.Role {
		case protocol.NodeRole_MASTER:
			masters++
		case protocol.NodeRole_DEPUTY:
			deputies++
		case protocol.NodeRole_NORMAL:
		default:
			return badf("bad role of player %d", p.ID)
		}
		switch p.Status {
		case protocol.PlayerStatus_PLAYING:
			playing++
		case protocol.PlayerStatus_VIEWING:
		default:
			return badf("bad status of player %d", p.ID)
		}
		if p.Type != protocol.PlayerType_HUMAN && p.Type != protocol.PlayerType_ROBOT {
			return badf("bad type of player %d", p.ID)
		}
		if p.IP == "" && p.Port == 0 {
			if p.Role != protocol.NodeRole_MASTER {
				return badf("missing address of non-master %d", p.ID)
			}
			noAddr++
		} else if !ValidIPv4(p.IP) || p.Port < 1 || p.Port > 65535 {
			return badf("bad address of player %d", p.ID)
		} else {
			key := fmt.Sprintf("%s:%d", p.IP, p.Port)
			if addresses[key] {
				return badf("duplicate endpoint")
			}
			addresses[key] = true
		}
	}
	if masters != 1 {
		return badf("%d masters", masters)
	}
	if (len(s.Players) == 1 && deputies != 0) || (len(s.Players) > 1 && deputies != 1) {
		return badf("%d deputies", deputies)
	}
	if noAddr > 1 {
		return badf("%d players without address", noAddr)
	}
	if playing > game.MaxSnakes || len(s.Snakes) != playing {
		return badf("%d playing players, %d snakes", playing, len(s.Snakes))
	}

	occupied := make(map[game.Point]bool)
	owners := make(map[int32]bool)
	for _, sn := range s.Snakes {
		if sn == nil {
			return badf("nil snake")
		}
		p := byID[sn.PlayerID]
		if p == nil || p.Status != protocol.PlayerStatus_PLAYING {
			return badf("snake of non-playing player %d", sn.PlayerID)
		}
		if owners[sn.PlayerID] {
			return badf("two snakes of player %d", sn.PlayerID)
		}
		owners[sn.PlayerID] = true
		if !sn.Dir.Valid() {
			return badf("bad direction of snake %d", sn.PlayerID)
		}
		if len(sn.Cells) < game.MinSnakeLen || len(sn.Cells) > game.MaxSnakeLen {
			return badf("snake %d has %d cells", sn.PlayerID, len(sn.Cells))
		}
		dx, dy := sn.Dir.Delta()
		next := game.WrapPoint(game.Point{X: sn.Cells[0].X + dx, Y: sn.Cells[0].Y + dy}, cfg.Width, cfg.Height)
		if next == sn.Cells[1] {
			return badf("snake %d looks into its neck", sn.PlayerID)
		}
		for i, c := range sn.Cells {
			if i > 0 {
				prev := sn.Cells[i-1]
				adjacent := false
				for _, d := range []game.Dir{game.Up, game.Down, game.Left, game.Right} {
					dx, dy := d.Delta()
					if game.WrapPoint(game.Point{X: prev.X + dx, Y: prev.Y + dy}, cfg.Width, cfg.Height) == c {
						adjacent = true
					}
				}
				if !adjacent {
					return badf("non-adjacent cells")
				}
			}
			if !inField(c, cfg) {
				return badf("snake %d outside field", sn.PlayerID)
			}
			if occupied[c] {
				return badf("snake cells overlap at %v", c)
			}
			occupied[c] = true
		}
	}

	if len(s.Foods) > cfg.FoodStatic+game.MaxSnakes {
		return badf("%d food cells", len(s.Foods))
	}
	target := cfg.FoodStatic + len(s.Snakes)
	if free := cfg.Width*cfg.Height - len(occupied); target > free {
		target = free
	}
	if len(s.Foods) < target {
		return badf("not enough food: %d < %d", len(s.Foods), target)
	}
	seen := make(map[game.Point]bool, len(s.Foods))
	for _, f := range s.Foods {
		if !inField(f, cfg) {
			return badf("food %v outside field", f)
		}
		if seen[f] || occupied[f] {
			return badf("food %v duplicated or on a snake", f)
		}
		seen[f] = true
	}
	return nil
}

func inField(p game.Point, cfg game.Config) bool {
	return p.X >= 0 && p.X < cfg.Width && p.Y >= 0 && p.Y < cfg.Height
}
