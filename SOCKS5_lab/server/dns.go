package server

import (
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"net/netip"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	dnsTimeout     = 2 * time.Second
	dnsMaxAttempts = 3
	dnsMaxPending  = 60000
)

var (
	errDNSTimeout = errors.New("dns: timeout")
	errDNSFailed  = errors.New("dns: resolution failed")
	errDNSBadName = errors.New("dns: bad name")
	errDNSIgnore  = errors.New("dns: packet ignored")
)

func SystemResolver() (netip.AddrPort, error) {
	data, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return netip.AddrPort{}, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			a, err := netip.ParseAddr(f[1])
			if err == nil && a.Unmap().Is4() {
				return netip.AddrPortFrom(a.Unmap(), 53), nil
			}
		}
	}
	return netip.AddrPort{}, errors.New("no IPv4 nameserver found in /etc/resolv.conf")
}

func buildQuery(id uint16, name string) ([]byte, error) {
	name = strings.TrimSuffix(name, ".")
	if name == "" || len(name) > 253 {
		return nil, errDNSBadName
	}
	q := make([]byte, 12)
	binary.BigEndian.PutUint16(q[0:], id)
	binary.BigEndian.PutUint16(q[2:], 0x0100)
	binary.BigEndian.PutUint16(q[4:], 1)
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 {
			return nil, errDNSBadName
		}
		q = append(q, byte(len(label)))
		q = append(q, label...)
	}
	q = append(q, 0, 0, 1, 0, 1)
	return q, nil
}

func readName(msg []byte, off int) (string, int, error) {
	var sb strings.Builder
	next := -1
	jumps := 0
	for {
		if off >= len(msg) {
			return "", 0, errDNSFailed
		}
		b := int(msg[off])
		switch {
		case b == 0:
			if next < 0 {
				next = off + 1
			}
			return strings.ToLower(sb.String()), next, nil
		case b&0xC0 == 0xC0:
			if off+1 >= len(msg) {
				return "", 0, errDNSFailed
			}
			if next < 0 {
				next = off + 2
			}
			jumps++
			if jumps > 10 {
				return "", 0, errDNSFailed
			}
			off = (b&0x3F)<<8 | int(msg[off+1])
		case b&0xC0 != 0:
			return "", 0, errDNSFailed
		default:
			if off+1+b > len(msg) || sb.Len()+b > 253 {
				return "", 0, errDNSFailed
			}
			if sb.Len() > 0 {
				sb.WriteByte('.')
			}
			sb.Write(msg[off+1 : off+1+b])
			off += 1 + b
		}
	}
}

// parseResponse разбирает ответ на запрос A-записи для имени name
// (name - в нижнем регистре, без точки на конце).
func parseResponse(msg []byte, name string) ([4]byte, error) {
	var ip [4]byte
	if len(msg) < 12 {
		return ip, errDNSIgnore
	}
	flags := binary.BigEndian.Uint16(msg[2:4])
	if flags&0x8000 == 0 {
		return ip, errDNSIgnore
	}
	if binary.BigEndian.Uint16(msg[4:6]) != 1 {
		return ip, errDNSIgnore
	}

	// #8: разбираем вопрос и сравниваем по смыслу, а не побайтово
	qname, off, err := readName(msg, 12)
	if err != nil || off+4 > len(msg) {
		return ip, errDNSIgnore
	}
	qtype := binary.BigEndian.Uint16(msg[off:])
	qclass := binary.BigEndian.Uint16(msg[off+2:])
	if qname != name || qtype != 1 || qclass != 1 {
		return ip, errDNSIgnore
	}
	off += 4

	if flags&0x000F != 0 {
		return ip, errDNSFailed
	}

	// #7: берём A-запись только если её владелец - имя, которое мы сейчас ищем.
	// При CNAME переходим на его цель.
	cur := name
	an := int(binary.BigEndian.Uint16(msg[6:8]))
	for i := 0; i < an; i++ {
		owner, next, err := readName(msg, off)
		if err != nil || next+10 > len(msg) {
			return ip, errDNSFailed
		}
		typ := binary.BigEndian.Uint16(msg[next:])
		class := binary.BigEndian.Uint16(msg[next+2:])
		rdlen := int(binary.BigEndian.Uint16(msg[next+8:]))
		rdata := next + 10
		if rdata+rdlen > len(msg) {
			return ip, errDNSFailed
		}
		off = rdata + rdlen

		if class != 1 || owner != cur {
			continue
		}
		switch {
		case typ == 5: // CNAME
			target, _, err := readName(msg, rdata)
			if err != nil {
				return ip, errDNSFailed
			}
			cur = target
		case typ == 1 && rdlen == 4: // A
			copy(ip[:], msg[rdata:rdata+4])
			return ip, nil
		}
	}
	return ip, errDNSFailed
}

type lookup struct {
	id       uint16
	name     string
	query    []byte
	attempts int
	timer    *Timer
	cb       func(ip [4]byte, err error)
}

type resolver struct {
	sel     *Selector
	fd      int
	server  *unix.SockaddrInet4
	pending map[uint16]*lookup
	buf     []byte
}

func newResolver(sel *Selector, server netip.AddrPort) (*resolver, error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	r := &resolver{
		sel:     sel,
		fd:      fd,
		server:  &unix.SockaddrInet4{Port: int(server.Port()), Addr: server.Addr().As4()},
		pending: make(map[uint16]*lookup),
		buf:     make([]byte, 4096),
	}
	if err := sel.Add(fd, evIn, r); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return r, nil
}

func (r *resolver) Resolve(name string, cb func([4]byte, error)) (*lookup, error) {
	if len(r.pending) >= dnsMaxPending {
		return nil, errDNSFailed
	}
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	l := &lookup{name: name, cb: cb}
	if !r.allocID(l) {
		return nil, errDNSFailed
	}
	q, err := buildQuery(l.id, name)
	if err != nil {
		return nil, err
	}
	l.query = q
	r.pending[l.id] = l
	if err := r.send(l); err != nil {
		delete(r.pending, l.id)
		return nil, errDNSFailed
	}
	return l, nil
}

// allocID выбирает свободный id: случайная стартовая точка и линейный перебор от неё.
// Итераций не больше 65536, а pending ограничен dnsMaxPending (< 65536),
// поэтому свободный id находится всегда.
func (r *resolver) allocID(l *lookup) bool {
	id := uint16(rand.Uint32())
	for i := 0; i < 1<<16; i++ {
		if _, busy := r.pending[id]; !busy {
			l.id = id
			return true
		}
		id++
	}
	return false
}

func (r *resolver) Cancel(l *lookup) {
	if r.pending[l.id] == l {
		delete(r.pending, l.id)
		r.sel.Cancel(l.timer)
	}
}

// #9: попытка засчитывается и таймер ставится только если запрос реально ушёл.
// Если Sendto упал - возвращаем ошибку, и вызывающий сразу завершает запрос
// вместо того, чтобы ждать таймаутов впустую.
func (r *resolver) send(l *lookup) error {
	err := unix.Sendto(r.fd, l.query, 0, r.server)
	for err == unix.EINTR {
		err = unix.Sendto(r.fd, l.query, 0, r.server)
	}
	if err != nil {
		return err
	}
	l.attempts++
	l.timer = r.sel.After(dnsTimeout, func() {
		r.onTimeout(l)
	})
	return nil
}

func (r *resolver) onTimeout(l *lookup) {
	if r.pending[l.id] != l {
		return
	}
	if l.attempts >= dnsMaxAttempts {
		delete(r.pending, l.id)
		l.cb([4]byte{}, errDNSTimeout)
		return
	}
	if err := r.send(l); err != nil {
		delete(r.pending, l.id)
		l.cb([4]byte{}, errDNSFailed)
	}
}

func (r *resolver) HandleEvent(fd int, ev uint32) {
	for i := 0; i < 64; i++ {
		n, from, err := unix.Recvfrom(r.fd, r.buf, 0)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return
		}
		r.handlePacket(r.buf[:n], from)
	}
}

func (r *resolver) handlePacket(msg []byte, from unix.Sockaddr) {
	sa, ok := from.(*unix.SockaddrInet4)
	if !ok || sa.Addr != r.server.Addr || sa.Port != r.server.Port || len(msg) < 2 {
		return
	}
	l := r.pending[binary.BigEndian.Uint16(msg)]
	if l == nil {
		return
	}
	ip, err := parseResponse(msg, l.name)
	if err == errDNSIgnore {
		return
	}
	delete(r.pending, l.id)
	r.sel.Cancel(l.timer)
	l.cb(ip, err)
}