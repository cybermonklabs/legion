package launcherconn

import (
	"bufio"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAnInvalidLauncherStateIsLoggedAndTheConnectionTakesTheNextState(t *testing.T) {
	t.Parallel()
	logged := &testlog.Buffer{}
	d := testLaunchers()
	d.log = slog.New(slog.NewJSONHandler(logged, nil))
	session := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: loginPod, LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	write := shimwire.NewWriter(peer)
	bad := agentLoginState(7, nil)
	bad.Child.AgentSecrets.Thumbprint = "malformed"
	if err := write.WriteFrame(bad); err != nil {
		t.Fatal(err)
	}
	if err := write.WriteFrame(agentLoginState(7, nil)); err != nil {
		t.Fatalf("the malformed state closed the connection: %v", err)
	}
	if _, err := d.Await(t.Context(), workerToken, loginPod); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "launcher: a state cannot be applied") || !strings.Contains(logged.String(), loginPod) {
		t.Fatalf("the malformed state was not logged: %s", logged.String())
	}
}
