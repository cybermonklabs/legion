package testnats

import (
	"crypto/rand"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/testnatsinprocess"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// The repair's TestEveryStartRunsInTheProcess, its rows retargeted to the opt-in entries alone:
// InProcessURL and InProcessJetStream take a server of the in-process pool, the two in-process
// NKey starts a test's own, StartInProcess and StartAnnouncing as the repair has them. URL,
// JetStream, StartNkeyAuthorized and StartNkeyAuthorizedUsers keep their job-URL or container
// route and are no row here. The server each start's URL names is one this process runs, on an
// address of 127.0.0.0/8 and a port other than 4222, at an endpoint other than a second start's of
// the same kind, and it keeps its store under the row's TEST_TMPDIR. Each pool row runs on an
// in-process pool of its own (aPoolOfItsOwn), so its take starts a server rather than handing over
// one an earlier test started, and its second start is the pool's own (newInProcessServer).
func TestEveryStartRunsInTheProcess(t *testing.T) {
	// Not parallel: it sets the environment and sets the package's in-process pool aside.
	_, public := testnkeys.User(t)
	pool := func(t *testing.T) string {
		s := newInProcessServer(t)
		t.Cleanup(func() {
			if s.stop == nil {
				t.Errorf("second server %s has no in-process stop function", s.url)
				return
			}
			if err := s.stop(); err != nil {
				t.Errorf("shut down the second server: %v", err)
			}
		})
		return s.url
	}
	nkeyAuthorized := func(t *testing.T) string { return StartNkeyAuthorizedInProcess(t, public) }
	nkeyUsers := func(t *testing.T) string {
		_, uri := StartNkeyAuthorizedUsersInProcess(t, NkeyUser{Public: public, Permissions: `{ publish: { deny: ["x.>"] } }`})
		return uri
	}
	inProcess := func(t *testing.T) string {
		_, uri := StartInProcess(t)
		return uri
	}
	announcing := func(t *testing.T) string {
		_, uri := StartAnnouncing(t, "2.10.29")
		return uri
	}
	for _, row := range []struct {
		name          string
		start, second func(t *testing.T) string
	}{
		{"InProcessURL", func(t *testing.T) string { return InProcessURL(t) }, pool},
		{"InProcessJetStream", func(t *testing.T) string { return InProcessJetStream(t).Conn().ConnectedUrl() }, pool},
		{"StartNkeyAuthorizedInProcess", nkeyAuthorized, nkeyAuthorized},
		{"StartNkeyAuthorizedUsersInProcess", nkeyUsers, nkeyUsers},
		{"StartInProcess", inProcess, inProcess},
		{"StartAnnouncing", announcing, announcing},
	} {
		t.Run(row.name, func(t *testing.T) {
			tmpdir := t.TempDir()
			t.Setenv("TEST_TMPDIR", tmpdir)
			aPoolOfItsOwn(t)
			first := os.Getenv("LEGION_TEST_NATS_URL")
			server := testnatsinprocess.ServerAt(first)
			if server == nil {
				t.Fatalf("no NATS server of this process serves %s, the URL %s answered", first, row.name)
			}
			address := addressOf(t, first)
			if loopback := netip.MustParsePrefix("127.0.0.0/8"); !loopback.Contains(address.Addr()) {
				t.Errorf("the server listens on %s, want an address in %s", address, loopback)
			}
			second := addressOf(t, row.second(t))
			if address.Port() == 4222 || address == second {
				t.Errorf("the server listens on %s, want a port other than 4222 and an endpoint other than a second start's, %s", address, second)
			}
			if rel, err := filepath.Rel(tmpdir, server.StoreDir()); err != nil || strings.HasPrefix(rel, "..") {
				t.Errorf("the server's store is %s, want it under TEST_TMPDIR %s", server.StoreDir(), tmpdir)
			}
		})
	}
}

// addressOf is the address and port a NATS URL names, which fails t when it names none.
func addressOf(t *testing.T, uri string) netip.AddrPort {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the NATS URL %q: %v", uri, err)
	}
	address, err := netip.ParseAddrPort(parsed.Host)
	if err != nil {
		t.Fatalf("the NATS URL %q names no address and port: %v", uri, err)
	}
	return address
}

// aPoolOfItsOwn is the repair's helper on the in-process pool's own state: the package's
// in-process pool is set aside until t ends, so t's first in-process take starts a server, and the
// servers t's pool started are shut down when t ends. The legacy pool is untouched. Only a test
// that runs with no t.Parallel test of the package beside it calls it.
func aPoolOfItsOwn(t *testing.T) {
	poolMu.Lock()
	kept := inProcessPool
	inProcessPool = serverPool{}
	poolMu.Unlock()
	t.Cleanup(func() {
		poolMu.Lock()
		own := inProcessPool.started
		inProcessPool = kept
		poolMu.Unlock()
		for _, s := range own {
			if s.stop == nil {
				t.Errorf("server %s of the test's own pool has no in-process stop function", s.url)
				continue
			}
			if err := s.stop(); err != nil {
				t.Errorf("shut down a server of the test's own pool: %v", err)
			}
		}
	})
}

// nkeyClient connects to uri as the nkey user whose seed is seed, named name, never reconnecting.
func nkeyClient(t *testing.T, uri, seed, name string) *nats.Conn {
	t.Helper()
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatalf("read the nkey seed: %v", err)
	}
	public, err := user.PublicKey()
	if err != nil {
		t.Fatalf("read the nkey's public key: %v", err)
	}
	conn, err := nats.Connect(uri, nats.Name(name), nats.NoReconnect(), nats.Timeout(5*time.Second), nats.Nkey(public, user.Sign))
	if err != nil {
		t.Fatalf("connect to %s as the nkey user: %v", uri, err)
	}
	return conn
}

// startRecorder is a leakRecorder whose Fatalf fails the test it stands in for: a start that
// fails fails the row by name, while what the leak check reports with Errorf is recorded.
type startRecorder struct{ *leakRecorder }

func (r startRecorder) Fatalf(format string, args ...any) {
	r.leakRecorder.TB.Helper()
	r.leakRecorder.TB.Fatalf(format, args...)
}

// The repair's own-server leak case on StartNkeyAuthorizedInProcess: a client the test leaves open
// on a server it started for itself fails the test, named by id and name, though the server is
// shut down when the test ends; the control closes its client and nothing is reported.
func TestAClientLeftOnATestsOwnServerFailsTheCheck(t *testing.T) {
	for _, row := range []struct {
		name   string
		closes bool
	}{{"leaves its client open", false}, {"control: closes its client", true}} {
		t.Run(row.name, func(t *testing.T) {
			seed, public := testnkeys.User(t)
			clientName := "a-client-of-a-tests-own-server-" + rand.Text()
			var conn *nats.Conn
			var recorder *leakRecorder
			started := false
			leakWaitsEndAtOnce(t, func() bool { return conn != nil && !conn.IsClosed() })
			t.Run("the test that starts the server", func(t *testing.T) {
				recorder = &leakRecorder{TB: t}
				uri := StartNkeyAuthorizedInProcess(startRecorder{recorder}, public)
				started = true
				conn = nkeyClient(t, uri, seed, clientName)
				if row.closes {
					conn.Close()
				}
			})
			if !started {
				t.Fatal("the server did not start; its subtest says why")
			}
			if conn != nil {
				t.Cleanup(conn.Close)
			}
			if row.closes {
				if len(recorder.messages) != 0 {
					t.Errorf("the leak check reported %q for a test that closed its client", recorder.messages)
				}
				return
			}
			report := recorder.only(t)
			if !strings.Contains(report, clientName) || !strings.Contains(report, "own NATS server") {
				t.Errorf("the leak check reported %q, which does not name the client %s left open on its own server", report, clientName)
			}
		})
	}
}

// A user started through StartNkeyAuthorizedUsersInProcess keeps its permissions: its allow list
// names both subjects and its deny list the second, so the server lets it publish only the first.
// A second user with no permissions block subscribes to both and sees what reached the server.
// Each list carries its own fault control: dropping the deny lets the denied publish through, and
// taking the allowed subject out of the allow list, which still names the denied one, refuses the
// allowed publish. Dropping the whole allow property would grant every subject, NATS's default,
// and would prove nothing about the allow list.
func TestTheInProcessNkeyStartKeepsItsUsersPermissions(t *testing.T) {
	seed, public := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	const allowed, denied = "control.allowed", "control.denied"
	_, uri := StartNkeyAuthorizedUsersInProcess(t,
		NkeyUser{Public: public, Permissions: `{ publish: { allow: ["control.allowed", "control.denied"], deny: ["control.denied"] } }`},
		NkeyUser{Public: adminPublic})
	admin := nkeyClient(t, uri, adminSeed, t.Name()+" admin")
	defer admin.Close()
	seen, err := admin.SubscribeSync("control.>")
	if err != nil {
		t.Fatalf("subscribe the second user to control.>: %v", err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the second user's subscription: %v", err)
	}
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatalf("read the nkey seed: %v", err)
	}
	violations := make(chan error, 4)
	conn, err := nats.Connect(uri, nats.Name(t.Name()), nats.NoReconnect(), nats.Timeout(5*time.Second), nats.Nkey(public, user.Sign),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { violations <- err }))
	if err != nil {
		t.Fatalf("connect as the user with permissions: %v", err)
	}
	defer conn.Close()

	if err := conn.Publish(allowed, []byte("allowed")); err != nil {
		t.Fatalf("publish to %s: %v", allowed, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the publish to %s: %v", allowed, err)
	}
	message, err := seen.NextMsg(10 * time.Second)
	if err != nil || message.Subject != allowed || string(message.Data) != "allowed" {
		t.Fatalf("the publish to %s did not reach the server's subscriber: %v, %v", allowed, message, err)
	}
	select {
	case err := <-violations:
		t.Fatalf("the publish to %s was refused: %v", allowed, err)
	default:
	}

	if err := conn.Publish(denied, []byte("denied")); err != nil {
		t.Fatalf("publish to %s: %v", denied, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the publish to %s: %v", denied, err)
	}
	select {
	case err := <-violations:
		if !errors.Is(err, nats.ErrPermissionViolation) || !strings.Contains(err.Error(), denied) {
			t.Fatalf("the publish to %s failed with %v, want a permissions violation naming it", denied, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the publish to %s met no permissions violation", denied)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the second user: %v", err)
	}
	if pending, _, err := seen.Pending(); err != nil || pending != 0 {
		t.Fatalf("the refused publish to %s reached the server's subscriber: %d pending, %v", denied, pending, err)
	}
}

// The two pools never hand out each other's servers. The run names a real nats-server in
// LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL, so the legacy pool's server is that job
// server and an in-process take that fell back to the job URL would be handed it. Missing URLs
// fail the case: it neither skips nor starts a container. The test takes and frees a server of
// each pool in turn, twice, and fails naming the server it was handed when a pool hands out the
// other's server.
func TestTheTwoPoolsNeverHandOutEachOthersServer(t *testing.T) {
	legacyURL, _, err := external()
	if err != nil || legacyURL == "" {
		t.Fatalf("the two-pool control needs a real legacy server named by %s and %s (%v)", externalURLEnv, externalMonitorEnv, err)
	}
	aPoolOfItsOwn(t)
	var legacy, embedded *server
	takeLegacy := func(t *testing.T) {
		uri := URL(t)
		held := heldBy(t)
		if uri != legacyURL || held == nil || held.inProcess != nil || testnatsinprocess.ServerAt(uri) != nil || (embedded != nil && held == embedded) {
			t.Fatalf("the legacy pool handed out %s, want the job server %s", uri, legacyURL)
		}
		if legacy != nil && held != legacy {
			t.Fatalf("the legacy pool handed out another server than its own: %s", uri)
		}
		legacy = held
	}
	takeInProcess := func(t *testing.T) {
		uri := InProcessURL(t)
		held := heldBy(t)
		if uri == legacyURL || held == nil || held.inProcess == nil || testnatsinprocess.ServerAt(uri) != held.inProcess || held == legacy {
			t.Fatalf("the in-process pool handed out %s, which is not a server of this process (the job server is %s)", uri, legacyURL)
		}
		if embedded != nil && held != embedded {
			t.Fatalf("the in-process pool handed out another server than its own: %s", uri)
		}
		embedded = held
	}
	for _, step := range []struct {
		name string
		take func(t *testing.T)
	}{{"legacy", takeLegacy}, {"in-process", takeInProcess}, {"legacy again", takeLegacy}, {"in-process again", takeInProcess}} {
		if !t.Run(step.name, step.take) {
			return
		}
	}
}
