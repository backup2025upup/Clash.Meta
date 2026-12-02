package dialer

import (
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	mihomoAtomic "github.com/metacubex/mihomo/common/atomic"
	"github.com/metacubex/mihomo/common/net/packet"
)

// AddressTranslator rewrites a destination only where the kernel address is
// formed, so rules, metadata and statistics keep the address they resolved.
type AddressTranslator interface {
	Translate(addr netip.Addr) (netip.Addr, bool)
	Restore(addr netip.Addr) (netip.Addr, bool)
}

var DefaultAddressTranslator = mihomoAtomic.NewTypedValue[AddressTranslator](nil)

func translateDestination(network string, destination netip.Addr, port, address string) (string, netip.Addr, string) {
	translator := DefaultAddressTranslator.Load()
	if translator == nil {
		return network, destination, address
	}
	mapped, ok := translator.Translate(destination)
	if !ok {
		return network, destination, address
	}
	switch network {
	case "tcp4":
		network = "tcp6"
	case "udp4":
		network = "udp6"
	}
	return network, mapped, net.JoinHostPort(mapped.String(), port)
}

// A "udp4" socket cannot reach a translated address, so it becomes a
// dual-stack "udp" one; a udp4 socket for an address that stays as it is, such
// as the DHCP broadcast, is left alone.
func translatePacketListen(network string, rAddrPort netip.AddrPort) (AddressTranslator, string, netip.AddrPort) {
	translator := DefaultAddressTranslator.Load()
	if translator == nil {
		return nil, network, rAddrPort
	}
	mapped, ok := translator.Translate(rAddrPort.Addr())
	if ok {
		rAddrPort = netip.AddrPortFrom(mapped, rAddrPort.Port())
	}
	if network == "udp" || (network == "udp4" && ok) {
		return translator, "udp", rAddrPort
	}
	return nil, network, rAddrPort
}

// RestoredAddr gives the address a translated destination was dialled as, for
// the connection list and anything else that compares it with configured IPs.
func RestoredAddr(addr netip.Addr) netip.Addr {
	if translator := DefaultAddressTranslator.Load(); translator != nil {
		if original, ok := translator.Restore(addr); ok {
			return original
		}
	}
	return addr
}

// A connected UDP socket reports the address it was dialled with: WireGuard
// keys a peer's reserved bytes by that endpoint and adopts what it reads.
type dialledUDPConn struct {
	*net.UDPConn
	remote *net.UDPAddr
}

func (c *dialledUDPConn) RemoteAddr() net.Addr {
	return c.remote
}

func reportDialledAddress(conn net.Conn, dialled string) net.Conn {
	udpConn, ok := conn.(*net.UDPConn)
	if !ok {
		return conn
	}
	remote, err := netip.ParseAddrPort(dialled)
	if err != nil {
		return conn
	}
	return &dialledUDPConn{UDPConn: udpConn, remote: net.UDPAddrFromAddrPort(remote)}
}

func wrapTranslating(conn net.PacketConn, translator AddressTranslator) net.PacketConn {
	udpConn, ok := conn.(*net.UDPConn)
	if !ok || translator == nil {
		return conn
	}
	return &TranslatingPacketConn{conn: udpConn, reader: packet.NewEnhancePacketConn(udpConn), translator: translator}
}

// TranslatingPacketConn exposes only methods that translate or that carry no
// address. SyscallConn, File, ReadMsgUDP, WriteMsgUDP, the UDPAddr and AddrPort
// variants and an Upstream would each reach the socket with the untranslated
// address, so none of them is offered. Its deadlines are the socket's own.
type TranslatingPacketConn struct {
	conn       *net.UDPConn
	reader     packet.WaitReadFrom
	translator AddressTranslator
	mapped     atomic.Bool
}

func (c *TranslatingPacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	udpAddr, ok := addr.(*net.UDPAddr)
	if !ok {
		return c.conn.WriteTo(b, addr)
	}
	destination := udpAddr.AddrPort()
	if mapped, ok := c.translator.Translate(destination.Addr().Unmap()); ok {
		if !c.mapped.Load() {
			c.mapped.Store(true)
		}
		destination = netip.AddrPortFrom(mapped, destination.Port())
	}
	return c.conn.WriteToUDPAddrPort(b, destination)
}

func (c *TranslatingPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, addr, err := c.conn.ReadFrom(b)
	c.restoreSource(addr)
	return n, addr, err
}

func (c *TranslatingPacketConn) WaitReadFrom() (data []byte, put func(), addr net.Addr, err error) {
	data, put, addr, err = c.reader.WaitReadFrom()
	c.restoreSource(addr)
	return
}

// Only a conn that wrote to a translated address restores sources, so a real
// IPv6 peer inside the prefix keeps its address everywhere else.
func (c *TranslatingPacketConn) restoreSource(addr net.Addr) {
	if udpAddr, ok := addr.(*net.UDPAddr); ok && udpAddr != nil && c.mapped.Load() {
		c.restore(udpAddr)
	}
}

func (c *TranslatingPacketConn) restore(addr *net.UDPAddr) {
	source, ok := netip.AddrFromSlice(addr.IP)
	if !ok {
		return
	}
	original, ok := c.translator.Restore(source)
	if !ok {
		return
	}
	four := original.As4()
	addr.IP = append(addr.IP[:0], four[:]...)
	addr.Zone = ""
}

func (c *TranslatingPacketConn) Close() error {
	return c.conn.Close()
}

func (c *TranslatingPacketConn) LocalAddr() net.Addr {
	return c.conn.LocalAddr()
}

func (c *TranslatingPacketConn) SetDeadline(t time.Time) error {
	return c.conn.SetDeadline(t)
}

func (c *TranslatingPacketConn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(t)
}

func (c *TranslatingPacketConn) SetWriteDeadline(t time.Time) error {
	return c.conn.SetWriteDeadline(t)
}

func (c *TranslatingPacketConn) SetReadBuffer(bytes int) error {
	return c.conn.SetReadBuffer(bytes)
}

func (c *TranslatingPacketConn) SetWriteBuffer(bytes int) error {
	return c.conn.SetWriteBuffer(bytes)
}
