//go:build linux

package network

import (
	"context"
	"log"
	"net"
	"net/netip"
	"syscall"
	"time"
)

var multicast = netip.MustParseAddrPort("239.192.0.4:9193")

type iface struct {
	index int
	ip    [4]byte
}

func interfaces() []iface {
	var out []iface
	all, _ := net.Interfaces()
	for _, i := range all {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if v := ip.To4(); v != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
				out = append(out, iface{i.Index, [4]byte(v)})
				break
			}
		}
	}
	return out
}
func listenMulticast() (*net.UDPConn, []iface, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var e error
		err := c.Control(func(fd uintptr) { e = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1) })
		if err != nil {
			return err
		}
		return e
	}}
	p, err := lc.ListenPacket(context.Background(), "udp4", ":9193")
	if err != nil {
		return nil, nil, err
	}
	c := p.(*net.UDPConn)
	raw, err := c.SyscallConn()
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	var joined []iface
	for _, i := range interfaces() {
		var e error
		err = raw.Control(func(fd uintptr) {
			e = syscall.SetsockoptIPMreqn(int(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, &syscall.IPMreqn{Multiaddr: multicast.Addr().As4(), Address: i.ip, Ifindex: int32(i.index)})
		})
		if err == nil && e == nil {
			joined = append(joined, i)
		} else {
			log.Printf("multicast join interface %d: %v / %v", i.index, err, e)
		}
	}
	return c, joined, nil
}
func multicastSend(c *net.UDPConn, b []byte, ifaces []iface) int {
	raw, err := c.SyscallConn()
	if err != nil {
		log.Printf("multicast socket: %v", err)
		return 0
	}
	successes := 0
	for _, i := range ifaces {
		var e error
		err = raw.Control(func(fd uintptr) {
			e = syscall.SetsockoptIPMreqn(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, &syscall.IPMreqn{Address: i.ip, Ifindex: int32(i.index)})
			if e == nil {
				e = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 1)
			}
			if e == nil {
				e = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
			}
		})
		if err == nil && e == nil {
			if err := c.SetWriteDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
				log.Printf("multicast deadline: %v", err)
				continue
			}
			n, err := c.WriteToUDPAddrPort(b, multicast)
			if err != nil || n != len(b) {
				log.Printf("multicast send interface %d: %d/%d: %v", i.index, n, len(b), err)
			} else {
				successes++
			}
		} else {
			log.Printf("multicast interface %d: %v / %v", i.index, err, e)
		}
	}
	return successes
}
