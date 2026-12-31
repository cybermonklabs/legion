package launcher

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	testActorName = "legion-acme-controller-7f3a"
	testActorUID  = "uid-actor-7f3a"
)

// actorMetadataDir writes the four SystemInfo files of the tests' actor, each ending in a newline
// as a file a program writes does, under a directory of its own.
func actorMetadataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, value := range map[string]string{
		actorNameFile: testActorName, actorAtespaceFile: "legion-acme", actorUIDFile: testActorUID, actorActivationUIDFile: "activation-1",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// testActorToken has a JSON Web Token's shape: iat and exp, and n, which tells one fetch's token
// from another's. Its signature is none, which the launcher does not check: the daemon does.
func testActorToken(iat, exp time.Time, n int) string {
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"ES256","typ":"JWT"}`)) + "." +
		enc.EncodeToString(fmt.Appendf(nil, `{"iat":%d,"exp":%d,"n":%d}`, iat.Unix(), exp.Unix(), n)) + "." +
		enc.EncodeToString([]byte("no-signature"))
}

// tokenRoute is the egress gateway's token route as the launcher sees it: over TLS, which caFile
// trusts, each GET of ActorTokenPath with no credential answers the token answer gives for the
// fetch's number, counted from 1.
type tokenRoute struct {
	server  *httptest.Server
	caFile  string
	fetches atomic.Int64
}

func newTokenRoute(t *testing.T, answer func(n int, w http.ResponseWriter, r *http.Request)) *tokenRoute {
	t.Helper()
	route := &tokenRoute{}
	route.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != ActorTokenPath || r.Header.Get("Authorization") != "" {
			http.Error(w, "not the token route's request", http.StatusNotFound)
			return
		}
		answer(int(route.fetches.Add(1)), w, r)
	}))
	t.Cleanup(route.server.Close)
	route.caFile = filepath.Join(t.TempDir(), "token-route-ca.pem")
	if err := os.WriteFile(route.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: route.server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return route
}

// lifeRoute answers a token of a life of 600 seconds from now, by clock.
func lifeRoute(t *testing.T, clock *wallClock) *tokenRoute {
	t.Helper()
	return newTokenRoute(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		now := clock.Now()
		_, _ = io.WriteString(w, testActorToken(now, now.Add(600*time.Second), n)+"\n")
	})
}

// wallClock is a wall clock a test moves.
type wallClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *wallClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *wallClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// The token source keeps the token it fetched until two thirds of its life have passed, fetches a
// new one after, and fetches a fresh one whenever a reconnect asks, which the next plain ask takes.
func TestTheActorTokenSourceKeepsATokenForTwoThirdsOfItsLifeAndFetchesAFreshOneOnReconnect(t *testing.T) {
	t.Parallel()
	clock := &wallClock{now: time.Unix(1_800_000_000, 0)}
	route := lifeRoute(t, clock)
	source, err := newActorTokenSource(route.server.URL, route.caFile, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	get := func(what string, fresh bool, fetches int64) string {
		t.Helper()
		token, err := source.get(ctx, fresh)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := route.fetches.Load(); got != fetches {
			t.Fatalf("%s: the token route was asked %d times, want %d", what, got, fetches)
		}
		return token
	}
	first := get("the first token", false, 1)
	if again := get("the token asked for again at once", false, 1); again != first {
		t.Fatal("the token asked for again at once is another than the first")
	}
	clock.Advance(399 * time.Second)
	if kept := get("the token 399s into its life of 600s", false, 1); kept != first {
		t.Fatal("the token 399s into its life of 600s is another than the first")
	}
	clock.Advance(2 * time.Second)
	renewed := get("the token 401s into its life of 600s, past two thirds of it", false, 2)
	if renewed == first {
		t.Fatal("the token 401s into its life is the first, which the source should have renewed")
	}
	fresh := get("a fresh token for a reconnect", true, 3)
	if fresh == renewed {
		t.Fatal("the reconnect's fresh token is the one the source kept")
	}
	if kept := get("the token asked for after the reconnect's", false, 3); kept != fresh {
		t.Fatal("the token asked for after the reconnect's is not the fresh one")
	}
}

// The source trusts the token route by the CA file it is given: with none it takes the system's
// roots, which do not hold the test server's, and the fetch fails; the control is the same route
// with the CA file, which answers.
func TestTheActorTokenSourceTrustsTheRouteByItsCAFile(t *testing.T) {
	t.Parallel()
	clock := &wallClock{now: time.Now()}
	route := lifeRoute(t, clock)
	ctx := testwait.Context(t)
	untrusted, err := newActorTokenSource(route.server.URL, "", clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := untrusted.get(ctx, false); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("a fetch with no CA file = %v, want a refusal of the route's certificate", err)
	}
	garbage := filepath.Join(t.TempDir(), "garbage.pem")
	if err := os.WriteFile(garbage, []byte("no certificate here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if broken, err := newActorTokenSource(route.server.URL, garbage, clock.Now); err != nil {
		t.Fatal(err)
	} else if _, err := broken.get(ctx, false); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Errorf("a fetch with a CA file that holds no certificate = %v, want a refusal naming it", err)
	}
	trusted, err := newActorTokenSource(route.server.URL, route.caFile, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trusted.get(ctx, false); err != nil {
		t.Fatalf("control: a fetch with the route's CA file = %v, want a token", err)
	}
}

// The source refuses an answer it cannot keep or renew, and names none of the answer's body in its
// refusal; the control is a well-formed token from the same route.
func TestTheActorTokenSourceRefusesAnAnswerItCannotRenew(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	enc := base64.RawURLEncoding
	for _, tc := range []struct {
		name   string
		answer func(w http.ResponseWriter, r *http.Request)
		want   string
	}{
		{"an expired token", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, testActorToken(now.Add(-time.Hour), now.Add(-time.Minute), 1))
		}, "expired"},
		{"a token with no exp", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, enc.EncodeToString([]byte(`{}`))+"."+enc.EncodeToString([]byte(`{"iat":1}`))+".sig")
		}, "no exp"},
		{"no JSON Web Token", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "secret-body-not-a-token")
		}, "not a JSON Web Token"},
		{"a refusal", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "secret-body-of-the-refusal", http.StatusForbidden)
		}, "403"},
		{"a redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, ActorTokenPath+"?again", http.StatusFound)
		}, "redirect"},
		{"control: a token of a life of 600s", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, testActorToken(now, now.Add(600*time.Second), 1))
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			route := newTokenRoute(t, func(_ int, w http.ResponseWriter, r *http.Request) { tc.answer(w, r) })
			source, err := newActorTokenSource(route.server.URL, route.caFile, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			token, err := source.get(testwait.Context(t), false)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("get = %v, want the token", err)
			case tc.want == "":
				return
			case err == nil:
				t.Fatalf("get = %q, want a refusal naming %q", token, tc.want)
			case !strings.Contains(err.Error(), tc.want):
				t.Errorf("get = %v, want a refusal naming %q", err, tc.want)
			case strings.Contains(err.Error(), "secret-body"):
				t.Errorf("the refusal %v carries the route's answer", err)
			}
		})
	}
}

func TestReadActorInfoReadsTheFourSystemInfoFiles(t *testing.T) {
	t.Parallel()
	dir := actorMetadataDir(t)
	info, err := ReadActorInfo(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := (ActorInfo{Name: testActorName, Atespace: "legion-acme", UID: testActorUID, ActivationUID: "activation-1"}); info != want {
		t.Errorf("ReadActorInfo = %+v, want %+v", info, want)
	}
	for _, tc := range []struct{ name, file, value, want string }{
		{"a missing file", actorUIDFile, "", "actor-uid"},
		{"an empty file", actorNameFile, " \n", "empty"},
		{"a value that is no path name", actorNameFile, "a/b", "not one path name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broken := actorMetadataDir(t)
			path := filepath.Join(broken, tc.file)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if tc.value != "" {
				if err := os.WriteFile(path, []byte(tc.value), 0o400); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := ReadActorInfo(broken); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadActorInfo = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// An actor's launcher runs the roles-dir form with no roles, workspace or pool, and an https origin
// for its token route; a launcher that is no actor names none of the actor's flags.
func TestTheActorLauncherConfigRefusals(t *testing.T) {
	t.Parallel()
	base := Config{Connect: "tcp://127.0.0.1:1", Sandbox: testActorName, PodUID: testActorUID, RolesDir: "/roles", Actor: true, ActorTokenURL: "https://tokens.internal:8443"}
	if err := base.validate(); err != nil {
		t.Fatalf("control: an actor's launcher in the roles-dir form = %v, want it valid", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"a pool", func(c *Config) { c.Pool = true }, "--" + PoolFlag},
		{"no roles directory", func(c *Config) { c.RolesDir = "" }, "--roles-dir"},
		{"roles", func(c *Config) { c.Roles = []string{"controller"} }, "--role"},
		{"a workspace", func(c *Config) { c.Workspace = "/w" }, "--" + WorkspaceFlag},
		{"no token route", func(c *Config) { c.ActorTokenURL = "" }, "--" + ActorTokenURLFlag},
		{"a token route over http", func(c *Config) { c.ActorTokenURL = "http://tokens.internal" }, "not an https origin"},
		{"a token route with a path", func(c *Config) { c.ActorTokenURL = "https://tokens.internal/v1/actor-token" }, "not an https origin"},
		{"actor flags without --actor", func(c *Config) { c.Actor = false }, "--" + ActorFlag},
	} {
		changed := base
		tc.change(&changed)
		if err := changed.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: validate = %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
}

// fakeActorDaemon is the daemon's side of an actor's launcher stream for Run: it answers the actor
// hello with ack and the adoption, and every role hello with a plain ack, and hands on what each
// connection sends after its hello.
type fakeActorDaemon struct {
	listener net.Listener
	ack      shimwire.LauncherHelloAck
	adoption shimwire.LauncherAdopt
	hellos   chan shimwire.LauncherHello
	// actor gets each frame the actor link sends after its hello; roles gets each role connection.
	actor chan shimwire.Frame
	roles chan *fakeRoleConn
}

// fakeRoleConn is one role's connection: its writer, and each frame it sent after its hello,
// closed when the connection ends.
type fakeRoleConn struct {
	role   string
	writer *shimwire.Writer
	frames chan shimwire.Frame
}

func newFakeActorDaemon(t *testing.T, ack shimwire.LauncherHelloAck, adoption shimwire.LauncherAdopt) *fakeActorDaemon {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	d := &fakeActorDaemon{listener: listener, ack: ack, adoption: adoption, hellos: make(chan shimwire.LauncherHello, 16),
		actor: make(chan shimwire.Frame, 64), roles: make(chan *fakeRoleConn, 16)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go d.serve(conn)
		}
	}()
	return d
}

func (d *fakeActorDaemon) serve(conn net.Conn) {
	defer conn.Close()
	reader := shimwire.NewReader(bufio.NewReader(conn))
	writer := shimwire.NewWriter(conn)
	frame, err := readFrame(reader)
	if err != nil {
		return
	}
	hello, ok := frame.(shimwire.LauncherHello)
	if !ok || hello.Validate() != nil {
		return
	}
	d.hellos <- hello
	sent := d.actor
	if hello.Actor {
		if writer.WriteFrame(d.ack) != nil || writer.WriteFrame(d.adoption) != nil {
			return
		}
	} else {
		if writer.WriteFrame(shimwire.LauncherHelloAck{}) != nil {
			return
		}
		sent = make(chan shimwire.Frame, 64)
		defer close(sent)
		d.roles <- &fakeRoleConn{role: hello.Role, writer: writer, frames: sent}
	}
	for {
		frame, err := readFrame(reader)
		if err != nil {
			return
		}
		sent <- frame
	}
}

// controllerActorAdoption is a controller actor's adoption: no repository, no provision, its one
// role the controller, whose gh file it carries.
func controllerActorAdoption(workspace string) shimwire.LauncherAdopt {
	return shimwire.LauncherAdopt{
		ID: "adopt-controller", Issue: "ACME", Workspace: workspace, Actor: true,
		Roles: map[string]shimwire.LauncherAdoptRole{"controller": {GH: map[string]string{"acme/hosts.yml": "gh-controller"}}},
	}
}

// actorRig runs `legion launcher --actor` as Run against a fake daemon and a token route.
type actorRig struct {
	dir    string
	daemon *fakeActorDaemon
	route  *tokenRoute
	cfg    Config
	done   chan error
}

// startActorLauncher runs Run in actor mode until the test ends. Each fetch of the token route
// answers a token of its own, so a hello names the fetch it took. The roles directory holds a
// launcher token file for the controller, as a pod's does, which an actor's launcher must not read.
func startActorLauncher(t *testing.T, ctx context.Context, ack shimwire.LauncherHelloAck, change func(*Config)) *actorRig {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "controller", RoleLauncherDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "controller", RoleLauncherDir, LauncherTokenFile), []byte("static-file-token\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	clock := &wallClock{now: time.Now()}
	r := &actorRig{dir: dir, route: lifeRoute(t, clock), done: make(chan error, 1)}
	r.daemon = newFakeActorDaemon(t, ack, controllerActorAdoption(t.TempDir()))
	r.cfg = Config{
		Connect: "tcp://" + r.daemon.listener.Addr().String(), RolesDir: dir, Actor: true, ActorMetadata: actorMetadataDir(t),
		ActorTokenURL: r.route.server.URL, ActorTokenCAFile: r.route.caFile,
		StopGrace: time.Second, LeakCheckDir: t.TempDir(), WatchmanDir: t.TempDir(),
	}
	if change != nil {
		change(&r.cfg)
	}
	go func() { r.done <- Run(ctx, r.cfg) }()
	return r
}

// An actor's launcher says hello on its actor link with the actor token from the token route, the
// actor's name in place of a sandbox's and its UID in place of a pod's, naming no role; it writes
// the adoption's gh files and no launcher token, and says hello for the role the adoption named,
// with the same actor token, not the launcher token file a pod's role reads.
func TestTheActorLauncherSaysHelloWithTheActorTokenAndTakesItsRolesFromTheAdoption(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, nil)
	actor := received(ctx, t, r.daemon.hellos, r.done, "the actor hello")
	if !actor.Actor || actor.Pool || actor.Role != "" || actor.Sandbox != testActorName || actor.PodUID != testActorUID {
		t.Fatalf("the first hello is %+v, want the actor hello naming the actor %s of UID %s and no role", actor, testActorName, testActorUID)
	}
	if !strings.Contains(actor.Token, ".") || actor.Token == "static-file-token" {
		t.Fatalf("the actor hello carries the token %q, want the token route's", actor.Token)
	}
	answer := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer")
	if result, ok := answer.(shimwire.LauncherAdoptResult); !ok || !result.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	role := received(ctx, t, r.daemon.hellos, r.done, "the controller's hello")
	if role.Actor || role.Role != "controller" || role.Sandbox != testActorName || role.PodUID != testActorUID {
		t.Fatalf("the role's hello is %+v, want the controller's, naming the actor", role)
	}
	if role.Token != actor.Token {
		t.Errorf("the controller said hello with %q, want the actor token %q the actor link said hello with", role.Token, actor.Token)
	}
	if fetches := r.route.fetches.Load(); fetches != 1 {
		t.Errorf("the token route was asked %d times for the actor link's hello and the role's, want once", fetches)
	}
	if body, err := os.ReadFile(filepath.Join(r.dir, "controller", RoleGHDir, "acme", "hosts.yml")); err != nil || string(body) != "gh-controller" {
		t.Errorf("the controller's gh file is %q, %v; want the adoption's", body, err)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}
