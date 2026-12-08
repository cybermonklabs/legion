package testnats

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// resetRefusalChildEnv makes this test binary, started again by
// TestTheResetRefusesAnExternalServerOlderThan2153, take its external server through URL.
const resetRefusalChildEnv = "LEGION_TESTNATS_RESET_REFUSAL_CHILD"

// The reset refuses an external server older than nats-server 2.15.3 by the version its /varz
// reports, before it drains the server or connects to it, and names that version
// (refuseOlderServer). TestTheResetRefusesAServerOlderThan2153 holds the comparison; this row holds
// the reset that makes it. It starts this test binary again as a child whose external server is a
// monitoring endpoint of the row's own, which answers /varz with the body a real nats-server v2.15.1
// served (testdata/varz-v2.15.1.json) and /connz with no connection, beside a client URL that
// nothing listens on. The child's test takes that server through URL, so the reset must fail it
// naming 2.15.1. A reset that took the server would go on to the drain and to the client URL, and
// the child would fail there instead, naming no version. The monitor counts the child's reads of
// /connz, which the drain makes, and the row requires none: a reset that drained the server before
// it refused it would still name 2.15.1, and fails on that count. The child runs under
// testwait.Context, so a child that hangs is ended before the test binary's deadline.
func TestTheResetRefusesAnExternalServerOlderThan2153(t *testing.T) {
	if os.Getenv(resetRefusalChildEnv) != "" {
		URL(t)
		return
	}
	varz, err := os.ReadFile(filepath.Join("testdata", "varz-v2.15.1.json"))
	if err != nil {
		t.Fatalf("read the captured /varz of nats-server v2.15.1: %v", err)
	}
	var versionReads atomic.Int32
	var connectionReads atomic.Int32
	// The stand-in monitor listens at a loopback address of its own (ListenLoopback), so a client
	// another test left behind cannot reach it and change the counts below.
	listener, err := ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the child's stand-in monitor: %v", err)
	}
	monitor := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/varz":
			versionReads.Add(1)
			_, _ = w.Write(varz)
		case "/connz":
			connectionReads.Add(1)
			_, _ = w.Write([]byte(`{"connections": []}`))
		default:
			http.NotFound(w, r)
		}
	}))
	_ = monitor.Listener.Close()
	monitor.Listener = listener
	monitor.Start()
	defer monitor.Close()
	// The child's client URL is a port held refused until this test ends (testport.Refused).
	client := "nats://" + testport.Refused(t)
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestTheResetRefusesAnExternalServerOlderThan2153$", "-test.count=1")
	child.Env = append(os.Environ(), resetRefusalChildEnv+"=1", externalURLEnv+"="+client, externalMonitorEnv+"="+monitor.URL)
	out, err := child.CombinedOutput()
	if err == nil {
		t.Fatalf("the child took an external nats-server 2.15.1 and passed:\n%s", out)
	}
	if !strings.Contains(string(out), "the NATS server is nats-server 2.15.1, older than 2.15.3") {
		t.Fatalf("the child's reset did not refuse the external nats-server 2.15.1 by name (%v):\n%s", err, out)
	}
	if versionReads.Load() == 0 {
		t.Fatalf("the child was refused without reading the server's /varz:\n%s", out)
	}
	if reads := connectionReads.Load(); reads != 0 {
		t.Fatalf("the child read the server's /connz %d times before its reset refused the server: the reset drained the server before it refused it:\n%s", reads, out)
	}
}
