package dialer

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/metacubex/mihomo/common/net/packet"
)

var (
	loopback4 = netip.MustParseAddr("127.0.0.1")
	loopback6 = netip.IPv6Loopback()
)

type loopbackTranslator struct{}

func (loopbackTranslator) Translate(addr netip.Addr) (netip.Addr, bool) {
	if addr.Unmap() == loopback4 {
		return loopback6, true
	}
	return netip.Addr{}, false
}

func (loopbackTranslator) Restore(addr netip.Addr) (netip.Addr, bool) {
	if addr == loopback6 {
		return loopback4, true
	}
	return netip.Addr{}, false
}

func translateLoopback(t *testing.T) {
	t.Helper()
	DefaultAddressTranslator.Store(loopbackTranslator{})
	t.Cleanup(func() { DefaultAddressTranslator.Store(nil) })
}

func listenTCP6(t *testing.T) *net.TCPListener {
	t.Helper()
	listener, err := net.ListenTCP("tcp6", &net.TCPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return listener
}

func echoUDP6(t *testing.T) *net.UDPConn {
	t.Helper()
	server, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		buffer := make([]byte, 64)
		for {
			n, from, err := server.ReadFromUDPAddrPort(buffer)
			if err != nil {
				return
			}
			_, _ = server.WriteToUDPAddrPort(buffer[:n], from)
		}
	}()
	return server
}

func port(addr net.Addr) uint16 {
	return uint16(addr.(interface{ AddrPort() netip.AddrPort }).AddrPort().Port())
}

func TestNilTranslatorLeavesDialAndListenAlone(t *testing.T) {
	network, destination, address := translateDestination("tcp4", loopback4, "80", "127.0.0.1:80")
	if network != "tcp4" || destination != loopback4 || address != "127.0.0.1:80" {
		t.Fatalf("nil translator changed the dial: %s %s %s", network, destination, address)
	}
	conn, err := ListenPacket(context.Background(), "udp", "", netip.AddrPortFrom(loopback4, 53))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, ok := conn.(*net.UDPConn); !ok {
		t.Fatalf("nil translator wrapped the packet conn: %T", conn)
	}
}

func TestTranslatedTCP4DialReachesTheMappedAddress(t *testing.T) {
	listener := listenTCP6(t)
	translateLoopback(t)

	conn, err := DialContext(context.Background(), "tcp4", netip.AddrPortFrom(loopback4, port(listener.Addr())).String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if remote := conn.RemoteAddr().(*net.TCPAddr).AddrPort().Addr(); remote != loopback6 {
		t.Fatalf("dialed %s, want %s", remote, loopback6)
	}
}

func TestCustomNetDialerKeepsTheOriginalAddress(t *testing.T) {
	translateLoopback(t)
	seen := make(chan string, 1)
	refused := errors.New("recorded")
	_, err := DialContext(context.Background(), "udp", "127.0.0.1:443",
		WithNetDialer(NetDialerFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
			seen <- network + " " + address
			return nil, refused
		})))
	if !errors.Is(err, refused) {
		t.Fatalf("dial error %v", err)
	}
	if got := <-seen; got != "udp 127.0.0.1:443" {
		t.Fatalf("custom dialer saw %q", got)
	}
}

func TestTranslatedPacketConnRoundTripRestoresTheSource(t *testing.T) {
	server := echoUDP6(t)
	translateLoopback(t)
	target := netip.AddrPortFrom(loopback4, port(server.LocalAddr()))

	for _, network := range []string{"udp", "udp4"} {
		conn, err := ListenPacket(context.Background(), network, "", target)
		if err != nil {
			t.Fatalf("%s: %v", network, err)
		}
		if _, err := conn.WriteTo([]byte("ping"), net.UDPAddrFromAddrPort(target)); err != nil {
			t.Fatalf("%s: write: %v", network, err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		buffer := make([]byte, 16)
		n, from, err := conn.ReadFrom(buffer)
		_ = conn.Close()
		if err != nil {
			t.Fatalf("%s: read: %v", network, err)
		}
		udpFrom := from.(*net.UDPAddr)
		if string(buffer[:n]) != "ping" || udpFrom.AddrPort() != target || len(udpFrom.IP) != net.IPv4len {
			t.Fatalf("%s: got %q from %v, want ping from %s", network, buffer[:n], from, target)
		}
	}
}

func TestPacketConnThatNeverMappedKeepsIPv6Sources(t *testing.T) {
	server := echoUDP6(t)
	translateLoopback(t)

	conn, err := ListenPacket(context.Background(), "udp", "", netip.AddrPort{})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	target := netip.AddrPortFrom(loopback6, port(server.LocalAddr()))
	if _, err := conn.WriteTo([]byte("ping"), net.UDPAddrFromAddrPort(target)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, from, err := conn.ReadFrom(make([]byte, 16))
	if err != nil {
		t.Fatal(err)
	}
	if got := from.(*net.UDPAddr).AddrPort(); got != target {
		t.Fatalf("source %s rewritten, want %s", got, target)
	}
}

func TestUDP4ForAnUntranslatedAddressIsNotWrapped(t *testing.T) {
	translateLoopback(t)
	broadcast := netip.AddrPortFrom(netip.AddrFrom4([4]byte{255, 255, 255, 255}), 67)
	conn, err := ListenPacket(context.Background(), "udp4", "", broadcast)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, ok := conn.(*net.UDPConn); !ok {
		t.Fatalf("udp4 socket for %s wrapped: %T", broadcast, conn)
	}
}

func TestTranslatingPacketConnOffersNoUntranslatedPath(t *testing.T) {
	translateLoopback(t)
	conn, err := ListenPacket(context.Background(), "udp", "", netip.AddrPort{})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var wrapped any = conn
	if _, ok := wrapped.(*TranslatingPacketConn); !ok {
		t.Fatalf("packet conn not wrapped: %T", conn)
	}
	wrappedType := reflect.TypeOf(wrapped)
	for _, name := range []string{
		"SyscallConn", "File", "Upstream", "ReadMsgUDP", "WriteMsgUDP", "ReadMsgUDPAddrPort", "WriteMsgUDPAddrPort",
		"ReadFromUDP", "WriteToUDP", "ReadFromUDPAddrPort", "WriteToUDPAddrPort", "Read", "Write", "RemoteAddr",
	} {
		if _, exposed := wrappedType.MethodByName(name); exposed {
			t.Errorf("wrapper exposes %s", name)
		}
	}
	if _, ok := wrappedType.MethodByName("SetReadBuffer"); !ok {
		t.Error("wrapper lost the read buffer setter quic-go sizes its socket with")
	}
	if _, ok := wrappedType.MethodByName("SetWriteBuffer"); !ok {
		t.Error("wrapper lost the write buffer setter")
	}
}

func TestTranslatedWriteDoesNotAllocate(t *testing.T) {
	server := echoUDP6(t)
	translateLoopback(t)
	target := net.UDPAddrFromAddrPort(netip.AddrPortFrom(loopback4, port(server.LocalAddr())))
	conn, err := ListenPacket(context.Background(), "udp", "", target.AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	payload := []byte("x")
	if allocs := testing.AllocsPerRun(100, func() { _, _ = conn.WriteTo(payload, target) }); allocs != 0 {
		t.Fatalf("WriteTo allocated %.1f times per packet", allocs)
	}
}

func TestWaitReadFromRestoresTheSource(t *testing.T) {
	server := echoUDP6(t)
	translateLoopback(t)
	target := netip.AddrPortFrom(loopback4, port(server.LocalAddr()))
	conn, err := ListenPacket(context.Background(), "udp", "", target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.WriteTo([]byte("ping"), net.UDPAddrFromAddrPort(target)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	data, put, from, err := conn.(packet.WaitReadFrom).WaitReadFrom()
	if err != nil {
		t.Fatal(err)
	}
	defer put()
	if string(data) != "ping" || from.(*net.UDPAddr).AddrPort() != target {
		t.Fatalf("got %q from %v, want ping from %s", data, from, target)
	}
}

func TestTranslatedConnectedUDPReportsTheDialledAddress(t *testing.T) {
	server := echoUDP6(t)
	translateLoopback(t)
	dialled := netip.AddrPortFrom(loopback4, port(server.LocalAddr()))
	conn, err := DialContext(context.Background(), "udp4", dialled.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if remote := conn.RemoteAddr().(*net.UDPAddr).AddrPort(); remote != dialled {
		t.Fatalf("remote %s, want the dialled %s", remote, dialled)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buffer := make([]byte, 16)
	if n, err := conn.Read(buffer); err != nil || string(buffer[:n]) != "ping" {
		t.Fatalf("read %q, %v", buffer[:n], err)
	}
}

func TestRestoredAddrIsIdentityWithoutATranslator(t *testing.T) {
	if got := RestoredAddr(loopback6); got != loopback6 {
		t.Fatalf("nil translator restored %s to %s", loopback6, got)
	}
	translateLoopback(t)
	if got := RestoredAddr(loopback6); got != loopback4 {
		t.Fatalf("restored %s to %s, want %s", loopback6, got, loopback4)
	}
	if got := RestoredAddr(netip.Addr{}); got.IsValid() {
		t.Fatalf("invalid address restored to %s", got)
	}
}
