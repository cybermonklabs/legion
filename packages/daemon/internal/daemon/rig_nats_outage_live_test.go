//go:build e2e

package daemon

import (
	"errors"
	"net"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheRigsNATSOutageHoldsItsClientPortAndStartsAgainLive(t *testing.T) {
	t.Parallel()
	grantsFile, natsBinary := os.Getenv(rigGrantsEnv), os.Getenv(rigNATSBinEnv)
	if grantsFile == "" || natsBinary == "" {
		t.Skipf("%s or %s is unset: scripts/e2e/lib/live-rig.sh reads the grants and installs the nats-server", rigGrantsEnv, rigNATSBinEnv)
	}
	n := startRigNATS(t, natsBinary, readRigGrants(t, grantsFile), t.TempDir())
	port, monitor, admin, js := n.port, n.monitorPort, n.admin, n.js
	ctx := testwait.Context(t)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "RIG_OUTAGE", Subjects: []string{"rig.outage.>"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(ctx, "rig.outage.probe", []byte("kept across restarts")); err != nil {
		t.Fatal(err)
	}
	for cycle := 1; cycle <= 3; cycle++ {
		if !admin.IsConnected() {
			t.Fatalf("outage %d: the harness connection is not open before the stop", cycle)
		}
		n.stop()
		for _, p := range []int{port, monitor} {
			ip := net.ParseIP(n.host).To4()
			fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
			if err != nil {
				t.Fatal(err)
			}
			err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: p, Addr: [4]byte(ip)})
			_ = syscall.Close(fd)
			if !errors.Is(err, syscall.EADDRINUSE) {
				t.Fatalf("outage %d: plain bind of %s:%d = %v, want EADDRINUSE", cycle, n.host, p, err)
			}
			address := net.JoinHostPort(n.host, strconv.Itoa(p))
			if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
				_ = conn.Close()
				t.Fatalf("outage %d: %s answered while the server was stopped", cycle, address)
			}
		}
		n.start()
		if n.port != port || n.monitorPort != monitor || n.admin != admin || n.js != js {
			t.Fatalf("outage %d changed ports or replaced the harness connection", cycle)
		}
		testwait.Eventually(t, "the harness connection to reconnect", admin.IsConnected)
		message, err := stream.GetMsg(ctx, 1)
		if err != nil || string(message.Data) != "kept across restarts" {
			t.Fatalf("outage %d: stored message = %v, %v", cycle, message, err)
		}
		found := false
		for _, c := range n.connections() {
			if n.userOf(c) == "harness" && c.CID != 0 && c.Start != "" {
				found = true
			}
		}
		if !found {
			t.Fatalf("outage %d: /connz names no harness connection with its id and start", cycle)
		}
		t.Logf("outage %d: both ports stayed reserved, refused dials, and served again with the same harness and store", cycle)
	}
}
