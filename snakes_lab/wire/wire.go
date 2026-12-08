package wire

import (
	"errors"
	"net/netip"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"snakes_lab/game"
	"snakes_lab/protocol"
)

const (
	ProtocolVersion = 2
	MaxDatagram     = 1200
	MaxErrorText    = 128
)

var (
	ErrTooLarge = errors.New("datagram exceeds 1200 bytes")
	ErrVersion  = errors.New("unsupported protocol version")
	ErrNoType   = errors.New("message has no type")
)

func NewEnvelope(seq int64, gameName string) *protocol.GameMessage {
	m := &protocol.GameMessage{
		ProtocolVersion: proto.Uint32(ProtocolVersion),
		MsgSeq:          proto.Int64(seq),
	}
	if gameName != "" {
		m.GameName = proto.String(gameName)
	}
	return m
}

func Marshal(m *protocol.GameMessage) ([]byte, error) {
	if m == nil || m.GetProtocolVersion() != ProtocolVersion {
		return nil, ErrVersion
	}
	if m.Type == nil || m.GetMsgSeq() < 0 {
		return nil, ErrNoType
	}
	b, err := proto.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxDatagram {
		return nil, ErrTooLarge
	}
	return b, nil
}

func Unmarshal(b []byte) (*protocol.GameMessage, error) {
	if len(b) > MaxDatagram {
		return nil, ErrTooLarge
	}
	m := new(protocol.GameMessage)
	if err := proto.Unmarshal(b, m); err != nil {
		return nil, err
	}
	if m.GetProtocolVersion() != ProtocolVersion {
		return nil, ErrVersion
	}
	if m.Type == nil || m.GetMsgSeq() < 0 {
		return nil, ErrNoType
	}
	return m, nil
}

func ValidText(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s)
}

func ValidPlayerName(s string) bool { return ValidText(s, game.MaxPlayerName) }
func ValidGameName(s string) bool   { return ValidText(s, game.MaxGameName) }

func ValidIPv4(s string) bool {
	if len(s) > 15 {
		return false
	}
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is4() && a.String() == s
}

func ConfigToProto(c game.Config) *protocol.GameConfig {
	return &protocol.GameConfig{
		Width:        proto.Int32(int32(c.Width)),
		Height:       proto.Int32(int32(c.Height)),
		FoodStatic:   proto.Int32(int32(c.FoodStatic)),
		StateDelayMs: proto.Int32(int32(c.StateDelayMs)),
	}
}

func ConfigFromProto(pc *protocol.GameConfig) (game.Config, error) {
	c := game.Config{
		Width:        int(pc.GetWidth()),
		Height:       int(pc.GetHeight()),
		FoodStatic:   int(pc.GetFoodStatic()),
		StateDelayMs: int(pc.GetStateDelayMs()),
	}
	return c, c.Validate()
}
