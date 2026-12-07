package server

import (
	"time"

	"SOCKS5_lab/server/socks5"

	"golang.org/x/sys/unix"
)

const (
	udpIdleTimeout   = 10 * time.Minute
	udpMaxPending    = 8
	udpMaxQueuedSize = 4096
	udpReadBatch     = 64
)

type udpAssoc struct {
	clientIP   [4]byte
	clientPort uint16
	pending    map[*lookup]struct{}
}

func (c *Conn) startUDP(reqPort uint16) {
	peer, err := unix.Getpeername(c.cfd)
	if err != nil {
		c.fail(socks5.RepGeneralFailure)
		return
	}
	local, err := unix.Getsockname(c.cfd)
	if err != nil {
		c.fail(socks5.RepGeneralFailure)
		return
	}
	p4, ok1 := peer.(*unix.SockaddrInet4)
	l4, ok2 := local.(*unix.SockaddrInet4)
	if !ok1 || !ok2 {
		c.fail(socks5.RepGeneralFailure)
		return
	}

	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		c.fail(socks5.RepGeneralFailure)
		return
	}
	if err := unix.Bind(fd, &unix.SockaddrInet4{}); err != nil {
		unix.Close(fd)
		c.fail(socks5.RepGeneralFailure)
		return
	}
	bound, err := unix.Getsockname(fd)
	b4, ok := bound.(*unix.SockaddrInet4)
	if err != nil || !ok {
		unix.Close(fd)
		c.fail(socks5.RepGeneralFailure)
		return
	}

	c.rfd = fd
	c.udp = &udpAssoc{
		clientIP:   p4.Addr,
		clientPort: reqPort,
		pending:    make(map[*lookup]struct{}),
	}
	c.state = stUDP
	c.c2r.consume(c.c2r.size)
	c.setTimer(udpIdleTimeout, c.close)
	c.r2c.put(socks5.BuildReply(socks5.RepSucceeded, l4.Addr, uint16(b4.Port)))
	c.flushClient()
}

func (c *Conn) onUDP(ev uint32) {
	if ev&evErr != 0 {
		_, _ = unix.GetsockoptInt(c.rfd, unix.SOL_SOCKET, unix.SO_ERROR)
	}
	got := false
	for i := 0; i < udpReadBatch; i++ {
		n, from, err := unix.Recvfrom(c.rfd, c.srv.udpIn, 0)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			break
		}
		src, ok := from.(*unix.SockaddrInet4)
		if !ok {
			continue
		}
		got = true
		c.handleDatagram(c.srv.udpIn[:n], src)
		if c.closed {
			return
		}
	}
	if got {
		c.setTimer(udpIdleTimeout, c.close)
	}
}

func (c *Conn) handleDatagram(msg []byte, src *unix.SockaddrInet4) {
	u := c.udp
	port := uint16(src.Port)
	if src.Addr == u.clientIP && (u.clientPort == 0 || port == u.clientPort) {
		if c.udpToTarget(msg) && u.clientPort == 0 {
			u.clientPort = port
		}
		return
	}
	c.udpToClient(msg, src)
}

func (c *Conn) udpToTarget(msg []byte) bool {
	h, n, err := socks5.ParseUDPHeader(msg)
	if err != nil {
		return false
	}
	if h.Frag != 0 {
		return true
	}
	payload := msg[n:]
	if h.Atyp == socks5.AtypIPv4 {
		c.udpSend(payload, h.IP, h.Port)
		return true
	}

	u := c.udp
	if len(u.pending) >= udpMaxPending || len(payload) > udpMaxQueuedSize {
		return true
	}
	data := append([]byte(nil), payload...)
	port := h.Port
	var q *lookup
	q, err = c.srv.dns.Resolve(h.Domain, func(ip [4]byte, rerr error) {
		delete(u.pending, q)
		if c.closed || rerr != nil {
			return
		}
		c.udpSend(data, ip, port)
	})
	if err == nil {
		u.pending[q] = struct{}{}
	}
	return true
}

func (c *Conn) udpToClient(msg []byte, src *unix.SockaddrInet4) {
	u := c.udp
	if u.clientPort == 0 {
		return
	}
	out := socks5.AppendUDPHeader(c.srv.udpOut[:0], src.Addr, uint16(src.Port))
	out = append(out, msg...)
	_ = unix.Sendto(c.rfd, out, 0, &unix.SockaddrInet4{Port: int(u.clientPort), Addr: u.clientIP})
}

func (c *Conn) udpSend(payload []byte, ip [4]byte, port uint16) {
	_ = unix.Sendto(c.rfd, payload, 0, &unix.SockaddrInet4{Port: int(port), Addr: ip})
}

func (c *Conn) cancelUDP() {
	if c.udp == nil {
		return
	}
	for q := range c.udp.pending {
		c.srv.dns.Cancel(q)
	}
	c.udp.pending = nil
}
