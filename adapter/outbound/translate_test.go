package outbound

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/metacubex/mihomo/component/dialer"
	C "github.com/metacubex/mihomo/constant"
)

var (
	loopback4 = netip.MustParseAddr("127.0.0.1")
	loopback6 = netip.IPv6Loopback()
)

type loopbackTranslator struct{}

func (loopbackTranslator) Translate(addr netip.Addr) (netip.Addr, bool) {
	return loopback6, addr.Unmap() == loopback4
}

func (loopbackTranslator) Restore(addr netip.Addr) (netip.Addr, bool) {
	return loopback4, addr == loopback6
}

func translateLoopback(t *testing.T) {
	t.Helper()
	dialer.DefaultAddressTranslator.Store(loopbackTranslator{})
	t.Cleanup(func() { dialer.DefaultAddressTranslator.Store(nil) })
}

func echoUDP(t *testing.T, network string, ip net.IP) uint16 {
	t.Helper()
	server, err := net.ListenUDP(network, &net.UDPAddr{IP: ip})
	if err != nil {
		t.Skipf("no %s loopback: %v", network, err)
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
	return server.LocalAddr().(*net.UDPAddr).AddrPort().Port()
}

type directUDPAllocs struct{ roundTrip, write float64 }

func measureDirectUDP(t *testing.T, port uint16) directUDPAllocs {
	t.Helper()
	metadata := &C.Metadata{NetWork: C.UDP, DstIP: loopback4, DstPort: port}
	pc, err := NewDirect().ListenPacketContext(context.Background(), metadata)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	target := net.UDPAddrFromAddrPort(metadata.AddrPort())
	payload := []byte("ping")
	roundTrip := func() {
		_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := pc.WriteTo(payload, target); err != nil {
			t.Fatal(err)
		}
		data, put, from, err := pc.WaitReadFrom()
		if err != nil {
			t.Fatal(err)
		}
		source := from.(*net.UDPAddr).AddrPort()
		if string(data) != "ping" || source.Addr().Unmap() != loopback4 || source.Port() != port {
			t.Fatalf("read %q from %v", data, from)
		}
		put()
	}
	roundTrip()
	return directUDPAllocs{
		roundTrip: testing.AllocsPerRun(200, roundTrip),
		write:     testing.AllocsPerRun(200, func() { _, _ = pc.WriteTo(payload, target) }),
	}
}

// The tunnel sets a read deadline before every WaitReadFrom, which sends a
// conn that is not a socket through a goroutine and a result per packet.
func TestTranslatedDirectUDPAllocatesNoMoreThanAPlainSocket(t *testing.T) {
	plain := measureDirectUDP(t, echoUDP(t, "udp4", net.IPv4(127, 0, 0, 1)))
	port := echoUDP(t, "udp6", net.IPv6loopback)
	translateLoopback(t)
	translated := measureDirectUDP(t, port)
	t.Logf("allocs per packet: plain %+v, translated %+v", plain, translated)
	if translated.roundTrip > plain.roundTrip || translated.write != 0 {
		t.Fatalf("translated %+v, plain %+v", translated, plain)
	}
}

func TestRemoteDestinationShowsTheDialledIPv4(t *testing.T) {
	listener, err := net.ListenTCP("tcp6", &net.TCPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	defer listener.Close()
	go func() {
		if conn, err := listener.Accept(); err == nil {
			_ = conn.Close()
		}
	}()
	translateLoopback(t)
	port := listener.Addr().(*net.TCPAddr).AddrPort().Port()
	conn, err := NewDirect().DialContext(context.Background(), &C.Metadata{NetWork: C.TCP, DstIP: loopback4, DstPort: port})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := conn.RemoteDestination(); got != loopback4.String() {
		t.Fatalf("remote destination %s, want %s", got, loopback4)
	}
}
