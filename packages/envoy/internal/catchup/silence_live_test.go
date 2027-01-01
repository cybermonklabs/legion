//go:build natslive

package catchup_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type door struct {
	url    string
	server string
	knocks atomic.Int64
	answer atomic.Pointer[func(net.Conn)]

	mu   sync.Mutex
	open []net.Conn
}

func openDoor(t *testing.T, url string) *door {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	d := &door{url: "nats://" + listener.Addr().String(), server: strings.TrimPrefix(url, "nats://")}
	d.letThrough()
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			d.keep(client)
			d.knocks.Add(1)
			go (*d.answer.Load())(client)
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		d.cut()
	})
	return d
}

func (d *door) answerWith(answer func(net.Conn)) { d.answer.Store(&answer) }

func (d *door) letThrough() {
	d.answerWith(func(client net.Conn) {
		server, err := net.Dial("tcp", d.server)
		if err != nil {
			client.Close()
			return
		}
		d.keep(server)
		go func() {
			defer client.Close()
			_, _ = io.Copy(client, server)
		}()
		defer server.Close()
		_, _ = io.Copy(server, client)
	})
}

func (d *door) sayNothing() { d.answerWith(func(net.Conn) {}) }

func (d *door) refuseWith(text string) {
	d.answerWith(func(client net.Conn) {
		defer client.Close()
		_, _ = io.WriteString(client, "INFO {\"server_id\":\"door\",\"version\":\"2.15.4\",\"proto\":1,\"max_payload\":1048576}\r\n")
		for lines := bufio.NewScanner(client); lines.Scan(); {
			if strings.HasPrefix(lines.Text(), "PING") {
				_, _ = io.WriteString(client, "-ERR '"+text+"'\r\n")
				return
			}
		}
	})
}

func (d *door) keep(conn net.Conn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.open = append(d.open, conn)
}

func (d *door) cut() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, conn := range d.open {
		conn.Close()
	}
	d.open = nil
}

func (d *door) awaitKnocks(t *testing.T, knocks int64) {
	t.Helper()
	testwait.Until(t, "connections to come to the door", func() (int64, bool) {
		came := d.knocks.Load()
		return came, came >= knocks
	})
}

func TestAStopLeavesBehindASignInThatNoServerAnswers(t *testing.T) {
	t.Parallel()
	for name, signedIn := range map[string]bool{"the first": false, "a renewal": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startHeldStore(t)
			d := openDoor(t, s.url)
			if !signedIn {
				d.sayNothing()
			}
			r := runReplica(t, d.url)
			if signedIn {
				r.awaitReady(t, http.StatusOK)
				r.share(t)
				d.sayNothing()
				r.step(t, r.untilRenewal())
				d.awaitKnocks(t, 3)
				s.requireStands(t, signIn(t, s.url, sessionA), 1)
			}
			d.awaitKnocks(t, 1)
			began := time.Now()
			require.NoError(t, r.stop(t))
			require.Less(t, time.Since(began), catchup.StopLimit/2)
		})
	}
}

func TestAStopEndsInTimeWhereTheConnectionIsLost(t *testing.T) {
	t.Parallel()
	d := openDoor(t, startHeldStore(t).url)
	r := startReplica(t, d.url)
	d.sayNothing()
	d.cut()
	d.awaitKnocks(t, 4)
	began := time.Now()
	r.end()
	testwait.Until(t, "the stop to begin", func() (bool, bool) { return r.service.Stopping(), r.service.Stopping() })
	code, body := r.get("/readyz")
	require.Less(t, time.Since(began), 2*time.Second, "/readyz waits for the servers")
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Contains(t, body, "stopping")
	err := r.stop(t)
	require.Less(t, time.Since(began), catchup.StopLimit+2*time.Second)
	require.ErrorContains(t, err, "the stop did not end within 10s")
}

func TestTheHealthPagesDoNotWaitForServersThatHang(t *testing.T) {
	t.Parallel()
	d := openDoor(t, startHeldStore(t).url)
	r := startReplica(t, d.url)
	came := d.knocks.Load()
	d.sayNothing()
	d.cut()
	r.awaitReady(t, http.StatusServiceUnavailable)
	var longest time.Duration
	said := map[string]bool{}
	testwait.Until(t, "each login to try the servers twice", func() (int64, bool) {
		for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusServiceUnavailable} {
			began := time.Now()
			code, body := r.get(path)
			longest = max(longest, time.Since(began))
			require.Equal(t, want, code, "%s: %s", path, body)
			said[path] = said[path] || strings.Contains(body, "waits for a NATS server that does not answer")
		}
		tries := d.knocks.Load() - came
		return tries, tries >= 4
	})
	require.Less(t, longest, time.Second, "a page waits for the servers")
	require.Equal(t, map[string]bool{"/healthz": true, "/readyz": true}, said)
	d.letThrough()
	r.awaitReady(t, http.StatusOK)
}

func TestNoTextOfAServerThatCanHoldASecretIsPassedOn(t *testing.T) {
	t.Parallel()
	const secret = "a-piece-of-a-credential"
	s := startHeldStore(t)
	d := openDoor(t, s.url)
	r := startReplica(t, d.url)
	r.share(t)
	d.refuseWith("Something Else " + secret)
	r.step(t, r.untilRenewal())
	r.clock.AwaitArmedAt(t, "the limit of a renewal", r.clock.Now().Add(renewLimit))
	d.awaitKnocks(t, 6)
	s.requireStands(t, signIn(t, s.url, sessionA), 1)
	r.step(t, renewLimit)
	r.awaitLine(t, "the replica to say that it cannot renew its logins", "catch-up cannot renew its logins", natsconn.ConnectionProtocolError)
	d.cut()
	r.awaitReadyz(t, http.StatusServiceUnavailable, natsgrant.KindCatchupAnswer+" has no connection to NATS: "+natsconn.ConnectionProtocolError, 0)
	for _, path := range []string{"/healthz", "/readyz"} {
		_, body := r.get(path)
		require.NotContains(t, body, secret, path)
	}
	require.NotContains(t, r.logs.String(), secret)
	d.letThrough()
	r.awaitReady(t, http.StatusOK)
}
