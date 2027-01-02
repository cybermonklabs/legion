//go:build actorjobs

package actorjobs

import (
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

type natsServer struct {
	*proc
	url string
}

func startNATS(t *testing.T, dir string) *natsServer {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./internal/testnats/cmd/natsd")
	port := freePort(t, "127.0.0.1")
	store := filepath.Join(dir, "jetstream")
	cmd := exec.Command(binary, "-a", "127.0.0.1", "-p", strconv.Itoa(port), "-js", "-sd", store, "-envoy-stream")
	n := &natsServer{proc: startProc(t, "nats-server", cmd), url: "nats://127.0.0.1:" + strconv.Itoa(port)}
	if !n.waitOutput(60*time.Second, "natsd: provisioned ") {
		t.Fatalf("nats-server (PID %d) did not provision the Envoy notification stream:\n%s", n.pid(), n.output.String())
	}
	return n
}

func (n *natsServer) ping(within time.Duration) error {
	conn, err := nats.Connect(n.url, nats.Timeout(within), nats.MaxReconnects(0))
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.FlushTimeout(within)
}

func freePort(t *testing.T, host string) int {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("take a free port on %s: %v", host, err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
