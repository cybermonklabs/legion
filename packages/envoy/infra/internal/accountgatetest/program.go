package accountgatetest

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// StartProgram is a hub whose servers are processes of the nats-server at program, which all run text.
// None has a client, and the StatefulSet mounts no file until Write. Only Stop and Restart give such a
// server another text.
func StartProgram(t testing.TB, program, text string) *Hub {
	t.Helper()
	h := New(t)
	h.run = func(m *member, text string) { m.stop = m.process(t, program, text) }
	h.Begin(text)
	return h
}

func (m *member) process(t testing.TB, program, text string) (stop func()) {
	t.Helper()
	require.NoError(t, os.WriteFile(m.config, []byte(m.head+text), 0o600))
	process := cmdtest.Start(t, m.name, exec.Command(program, "-c", m.config))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s wrote:\n%s", m.name, process.Output.String())
		}
	})
	testwait.Eventually(t, m.name+" to be ready", func() bool {
		select {
		case <-process.Exited:
			t.Fatalf("%s ended before it was ready", m.name)
		default:
		}
		return strings.Contains(process.Output.String(), "Server is ready")
	})
	return func() {
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
	}
}

// ClientURL is where one server takes clients.
func (h *Hub) ClientURL(server int) string {
	return "nats://" + net.JoinHostPort(h.hosts[server], clientPort)
}

// MonitorURL is the monitoring port of one server.
func (h *Hub) MonitorURL(server int) string {
	return "http://" + net.JoinHostPort(h.hosts[server], monitorPort)
}

// AwaitLeader waits until each declared server follows a leader of JetStream. Without one, no server makes a
// stream, and a comparison cannot tell which readers a server keeps.
func (h *Hub) AwaitLeader() {
	h.t.Helper()
	testwait.Eventually(h.t, "each declared server to follow a leader of JetStream", func() bool {
		for i := range Members {
			if !h.answers(i, "/healthz?js-meta-only=true") {
				return false
			}
		}
		return true
	})
}

func (h *Hub) answers(server int, path string) bool {
	request, err := http.NewRequestWithContext(testwait.ReadingContext(h.t), http.MethodGet, h.MonitorURL(server)+path, nil)
	require.NoError(h.t, err)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	return answer.Body.Close() == nil && answer.StatusCode == http.StatusOK
}
