package launcher

import (
	"bytes"
	"context"
	"io"
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func TestLauncherStateIncludesSessionProxyCounts(t *testing.T) {
	t.Parallel()
	var wire bytes.Buffer
	m := &manager{writer: shimwire.NewWriter(&wire), child: &child{generation: 1, pid: 123, proxy: &sessionproxy.Proxy{}}}
	if err := m.state(); err != nil { t.Fatal(err) }
	f, err := shimwire.Decode(bytes.TrimSpace(wire.Bytes()))
	if err != nil { t.Fatal(err) }
	state := f.(shimwire.LauncherState)
	if state.Sessions == nil || *state.Sessions != (shimwire.LauncherSessions{}) { t.Fatalf("state sessions = %#v, want zero peaks", state.Sessions) }
	if state.Child == nil || state.Child.Generation != 1 { t.Fatalf("state child = %#v", state.Child) }
}

// The last generation's peaks remain available for the next state on reconnect.
func TestLauncherStateRetainsLastGenerationPeaks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" { t.Skip("peer credentials require Linux") }
	dialer := &sessionDialer{addr: echoUpstream(t)}
	socket := testtmp.Socket(t, "session.sock")
	proxy, err := sessionproxy.Start(context.Background(), sessionproxy.Config{
		Socket: socket, Instance: testInstance, ProofTimeout: time.Second,
		NewDialer: dialer.build, Side: sessionSide,
	})
	if err != nil { t.Fatal(err) }
	defer proxy.Close()
	client, err := net.Dial("unix", socket)
	if err != nil { t.Fatal(err) }
	if _, err := client.Write([]byte("x")); err != nil { t.Fatal(err) }
	if _, err := io.ReadFull(client, make([]byte, 1)); err != nil { t.Fatal(err) }
	client.Close()
	if err := proxy.Close(); err != nil { t.Fatal(err) }
	var wire bytes.Buffer
	m := &manager{writer: shimwire.NewWriter(&wire), lastProxy: proxy}
	if err := m.state(); err != nil { t.Fatal(err) }
	frame, err := shimwire.Decode(bytes.TrimSpace(wire.Bytes()))
	if err != nil { t.Fatal(err) }
	got := frame.(shimwire.LauncherState).Sessions
	if got == nil || got.Agent != 0 || got.Launcher != 1 { t.Fatalf("last generation peaks = %#v", got) }
}
