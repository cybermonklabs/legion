package launcher

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	testActorName = "legion-acme-controller-7f3a"
	testActorUID  = "uid-actor-7f3a"
)

func actorMetadataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, value := range map[string]string{actorNameFile: testActorName, actorUIDFile: testActorUID} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func testActorToken(iat, exp time.Time, n int) string {
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"ES256","typ":"JWT"}`)) + "." +
		enc.EncodeToString(fmt.Appendf(nil, `{"iat":%d,"exp":%d,"n":%d}`, iat.Unix(), exp.Unix(), n)) + "." +
		enc.EncodeToString([]byte("no-signature"))
}

func tokenFetch(t *testing.T, token string) int {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the token %q is no JSON Web Token", token)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct{ N int }
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	return claims.N
}

type tokenRoute struct {
	server  *httptest.Server
	caFile  string
	fetches atomic.Int64
	open    atomic.Int64
}

func newTokenRoute(t *testing.T, answer func(n int, w http.ResponseWriter, r *http.Request)) *tokenRoute {
	t.Helper()
	route := &tokenRoute{}
	route.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != ActorTokenPath || r.Header.Get("Authorization") != "" {
			http.Error(w, "not the token route's request", http.StatusNotFound)
			return
		}
		answer(int(route.fetches.Add(1)), w, r)
	}))
	route.server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			route.open.Add(1)
		case http.StateClosed, http.StateHijacked:
			route.open.Add(-1)
		}
	}
	route.server.StartTLS()
	t.Cleanup(route.server.Close)
	route.caFile = writeCertificate(t, route.server.Certificate().Raw)
	return route
}

func writeCertificate(t *testing.T, der []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func anotherCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "another CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func lifeRoute(t *testing.T, clock *wallClock) *tokenRoute {
	t.Helper()
	return newTokenRoute(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		now := clock.Now()
		_, _ = io.WriteString(w, testActorToken(now, now.Add(600*time.Second), n)+"\n")
	})
}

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
	testwait.Eventually(t, "the token route's connections to close after its fetches", func() bool { return route.open.Load() == 0 })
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

// The source reads its CA file again at each fetch: once the file holds another CA, the next fetch
// refuses the route's certificate, and once it holds the route's CA again, the next fetch answers.
func TestTheActorTokenSourceReadsItsCAFileAgainAtEachFetch(t *testing.T) {
	t.Parallel()
	clock := &wallClock{now: time.Now()}
	route := lifeRoute(t, clock)
	routeCA, err := os.ReadFile(route.caFile)
	if err != nil {
		t.Fatal(err)
	}
	source, err := newActorTokenSource(route.server.URL, route.caFile, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if _, err := source.get(ctx, false); err != nil {
		t.Fatalf("a fetch with the route's CA in the file = %v, want a token", err)
	}
	if err := os.WriteFile(route.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: anotherCA(t)}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := source.get(ctx, true); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("a fetch once the CA file holds another CA = %v, want a refusal of the route's certificate", err)
	}
	if err := os.WriteFile(route.caFile, routeCA, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := source.get(ctx, true); err != nil {
		t.Fatalf("a fetch once the CA file holds the route's CA again = %v, want a token", err)
	}
	if fetches := route.fetches.Load(); fetches != 2 {
		t.Errorf("the token route answered %d fetches, want 2: the one under another CA never reaches it", fetches)
	}
}

// The source follows no redirect: a token route that redirects to another path, which would answer
// a token, is refused, and the other path is never asked.
func TestTheActorTokenSourceFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	var asked, elsewhere atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc(ActorTokenPath, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		_, _ = io.WriteString(w, testActorToken(now, now.Add(600*time.Second), 1))
	})
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	source, err := newActorTokenSource(server.URL, writeCertificate(t, server.Certificate().Raw), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	token, err := source.get(testwait.Context(t), false)
	switch {
	case err == nil:
		t.Errorf("get = a token of %d bytes through a redirect, want a refusal", len(token))
	case !strings.Contains(err.Error(), "redirect"):
		t.Errorf("get = %v, want a refusal naming the redirect", err)
	}
	if route, other := asked.Load(), elsewhere.Load(); route != 1 || other != 0 {
		t.Errorf("the token route was asked %d times and the redirect's target %d times, want 1 and 0", route, other)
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

// The launcher reads only the actor's name and UID from the SystemInfo directory, so a directory
// that holds those two files alone is enough; a missing actor-uid is still refused.
func TestReadActorInfoReadsTheActorsNameAndUID(t *testing.T) {
	t.Parallel()
	dir := actorMetadataDir(t)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("the SystemInfo directory holds %d files (%v), want actor-name and actor-uid alone", len(entries), err)
	}
	info, err := ReadActorInfo(dir)
	if err != nil {
		t.Fatalf("ReadActorInfo of a directory with actor-name and actor-uid alone = %v, want them read", err)
	}
	if want := (ActorInfo{Name: testActorName, UID: testActorUID}); info != want {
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

// The activation UID is read from the SystemInfo directory at each call: a resume writes a new one
// while PID 1 runs, and the next read names it. A missing file is refused with its name.
func TestReadActorActivationReadsTheActivationAtEachCall(t *testing.T) {
	t.Parallel()
	dir := actorMetadataDir(t)
	if _, err := ReadActorActivation(dir); err == nil || !strings.Contains(err.Error(), actorActivationFile) {
		t.Fatalf("ReadActorActivation with no %s = %v, want a refusal naming it", actorActivationFile, err)
	}
	path := filepath.Join(dir, actorActivationFile)
	for _, want := range []string{"act-1", "act-2"} {
		if err := os.WriteFile(path, []byte(want+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadActorActivation(dir); err != nil || got != want {
			t.Fatalf("ReadActorActivation after the activation %s was written = %q, %v; want %s", want, got, err, want)
		}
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
		{"a token route with a trailing slash", func(c *Config) { c.ActorTokenURL = "https://tokens.internal/" }, "not an https origin"},
		{"actor flags without --actor", func(c *Config) { c.Actor = false }, "--" + ActorFlag},
	} {
		changed := base
		tc.change(&changed)
		if err := changed.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: validate = %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
}

type fakeActorDaemon struct {
	listener net.Listener
	ack      shimwire.LauncherHelloAck
	adoption shimwire.LauncherAdopt
	hellos   chan shimwire.LauncherHello
	actor    chan shimwire.Frame
	links    chan *fakeActorLink
	roles    chan *fakeRoleConn
}

type fakeActorLink struct {
	conn   net.Conn
	writer *shimwire.Writer
}

type fakeRoleConn struct {
	role   string
	conn   net.Conn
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
		actor: make(chan shimwire.Frame, 64), links: make(chan *fakeActorLink, 16), roles: make(chan *fakeRoleConn, 16)}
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
		select {
		case d.links <- &fakeActorLink{conn: conn, writer: writer}:
		default:
		}
	} else {
		if writer.WriteFrame(shimwire.LauncherHelloAck{}) != nil {
			return
		}
		sent = make(chan shimwire.Frame, 64)
		defer close(sent)
		d.roles <- &fakeRoleConn{role: hello.Role, conn: conn, writer: writer, frames: sent}
	}
	for {
		frame, err := readFrame(reader)
		if err != nil {
			return
		}
		sent <- frame
	}
}

func controllerActorAdoption(workspace string) shimwire.LauncherAdopt {
	return shimwire.LauncherAdopt{
		ID: "adopt-controller", Issue: "ACME", Workspace: workspace, Actor: true,
		Roles: map[string]shimwire.LauncherAdoptRole{"controller": {GH: map[string]string{"acme/hosts.yml": "gh-controller"}}},
	}
}

type actorRig struct {
	dir    string
	daemon *fakeActorDaemon
	route  *tokenRoute
	cfg    Config
	done   chan error
}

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

// An actor's launcher serves each role a later adoption adds, for the actor's whole life: it
// answers the adoption OK and writes the added role's gh files, then the added role says hello with
// the actor token. An adoption that leaves out a role it serves is refused. The control is a
// launcher that takes only the roles of its first adoption: it refuses the adoption that adds the
// implementer.
func TestAnActorsLauncherServesTheRolesALaterAdoptionAdds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, nil)
	actor := received(ctx, t, r.daemon.hellos, r.done, "the actor hello")
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the first adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the first adoption's answer is %+v, want OK", answer)
	}
	if role := received(ctx, t, r.daemon.hellos, r.done, "the controller's hello"); role.Role != "controller" {
		t.Fatalf("the first role hello is %+v, want the controller's", role)
	}
	more := r.daemon.adoption
	more.ID, more.Roles = "adopt-more", maps.Clone(more.Roles)
	more.Repo, more.DefaultBranch, more.InitArgv = "acme/widgets", "main", []string{"/bin/true"}
	more.Roles["implementer"] = shimwire.LauncherAdoptRole{GH: map[string]string{"acme/hosts.yml": "gh-implementer"}}
	if err := link.writer.WriteFrame(more); err != nil {
		t.Fatal(err)
	}
	answer, ok := received(ctx, t, r.daemon.actor, r.done, "the answer to the adoption that adds the implementer").(shimwire.LauncherAdoptResult)
	if !ok || !answer.OK || answer.ID != "adopt-more" {
		t.Fatalf("the answer to the adoption that adds the implementer is %+v, want OK", answer)
	}
	role := received(ctx, t, r.daemon.hellos, r.done, "the implementer's hello")
	if role.Actor || role.Role != "implementer" || role.Token != actor.Token {
		t.Fatalf("the hello after the adoption that adds the implementer is %+v, want the implementer's with the actor token", role)
	}
	if body, err := os.ReadFile(filepath.Join(r.dir, "implementer", RoleGHDir, "acme", "hosts.yml")); err != nil || string(body) != "gh-implementer" {
		t.Errorf("the implementer's gh file is %q, %v; want the adoption's", body, err)
	}
	less := r.daemon.adoption
	less.ID = "adopt-less"
	if err := link.writer.WriteFrame(less); err != nil {
		t.Fatal(err)
	}
	refused, ok := received(ctx, t, r.daemon.actor, r.done, "the answer to the adoption that leaves out the implementer").(shimwire.LauncherAdoptResult)
	if !ok || refused.OK || !strings.Contains(refused.Error, "implementer") {
		t.Errorf("the answer to the adoption that leaves out the implementer is %+v, want a refusal naming it", refused)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

// INFRA-9380 M1: an actor's role launcher replaces its running generation in the order that the
// actor runtime's relaunch sends (actors/spawn.go): launcher_stop of the running generation 1, then
// launcher_start of generation 2. The launcher tells generation 1's exit before it answers the start
// of generation 2, generation 2's first process starts after generation 1's last beat, and no
// process of generation 1 beats while generation 2 runs. Each role of an actor runs under role-init,
// so the test needs user namespaces and runs in GitHub CI. The control sends the start of generation
// 2 before the stop of generation 1: the launcher refuses it with "generation 1 is still running",
// and the test fails at that start.
func TestAnActorsRoleLauncherEndsTheRunningGenerationBeforeItStartsTheNext(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	scratch := namespaceScratch(t, "")
	rolesDir, home, homeMounts := filepath.Join(scratch, "roles"), filepath.Join(scratch, "home"), filepath.Join(scratch, "home-mounts")
	fixed, temp, tree := filepath.Join(scratch, "fixed"), filepath.Join(scratch, "role-tmp"), filepath.Join(scratch, "tree")
	for _, dir := range []string{home, homeMounts, tree, filepath.Join(rolesDir, RoleHomesDir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := layOutRoles(rolesDir, fixed, map[string]string{"controller": "an actor's role reads no launcher token\n"}); err != nil {
		t.Fatal(err)
	}
	useRoleLayout(t, home, homeMounts, fixed, temp)
	daemon := newFakeActorDaemon(t, shimwire.LauncherHelloAck{ActorFrames: true}, controllerActorAdoption(tree))
	route := lifeRoute(t, &wallClock{now: time.Now()})
	log := &lockedBuffer{}
	keepRigLog(t, log)
	cfg := launcherFor(t, Config{
		Connect: "tcp://" + daemon.listener.Addr().String(), RolesDir: rolesDir, Actor: true, ActorMetadata: actorMetadataDir(t),
		ActorTokenURL: route.server.URL, ActorTokenCAFile: route.caFile, PodUID: testActorUID,
		StopGrace: time.Second, LeakCheckDir: t.TempDir(), WatchmanDir: t.TempDir(), Stdout: log, Stderr: log,
	})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, cfg)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
			t.Errorf("the launcher did not leave after its context ended; its log: %s", log.String())
		}
	})
	if answer, ok := received(ctx, t, daemon.actor, done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK; the launcher's log: %s", answer, log.String())
	}
	role := received(ctx, t, daemon.roles, done, "the controller's connection")
	until := func(what string, want func(shimwire.Frame) bool) {
		t.Helper()
		for {
			frame := received(ctx, t, role.frames, done, what)
			if frame == nil {
				t.Fatalf("the controller's connection ended before %s; the launcher's log: %s", what, log.String())
			}
			if want(frame) {
				return
			}
		}
	}
	start := func(generation uint64) shimwire.LauncherStartResult {
		t.Helper()
		n := strconv.FormatUint(generation, 10)
		command := shimwire.LauncherStart{ID: "start-" + n, Generation: generation, Argv: []string{"/bin/sh", "-c",
			`/bin/date +%s%N > /tmp/start-` + n + `.tmp && /bin/mv /tmp/start-` + n + `.tmp /tmp/start-` + n +
				`; while :; do /bin/date +%s%N > /tmp/beat-` + n + `.tmp && /bin/mv /tmp/beat-` + n + `.tmp /tmp/beat-` + n + `; /bin/sleep 0.05; done`}}
		if err := role.writer.WriteFrame(command); err != nil {
			t.Fatal(err)
		}
		var result shimwire.LauncherStartResult
		until("the answer to "+command.ID, func(frame shimwire.Frame) bool {
			got, ok := frame.(shimwire.LauncherStartResult)
			result = got
			return ok && got.ID == command.ID
		})
		return result
	}
	stop := func(generation uint64) {
		t.Helper()
		n := strconv.FormatUint(generation, 10)
		// The actor runtime's stopFrame, with the rig's stop grace.
		if err := role.writer.WriteFrame(shimwire.LauncherStop{ID: "stop-" + n, Generation: generation, GraceMs: 1000}); err != nil {
			t.Fatal(err)
		}
		answered, exited := false, false
		until("the answer to stop-"+n+" and the exit of generation "+n, func(frame shimwire.Frame) bool {
			switch frame := frame.(type) {
			case shimwire.LauncherStopResult:
				if frame.ID == "stop-"+n {
					if !frame.OK {
						t.Fatalf("the stop of generation %d = %#v; the launcher's log: %s", generation, frame, log.String())
					}
					answered = true
				}
			case shimwire.LauncherState:
				exited = exited || frame.Child == nil && frame.LastExit != nil && frame.LastExit.Generation == generation
			}
			return answered && exited
		})
	}
	// The controller's /tmp is its own temporary directory under role-init (RoleCover.roleTemp),
	// which is under the pod's home layers directory, not beside the other roles'.
	roleTmp := filepath.Join(cfg.cover().roleTemp("controller"), "tmp")
	read := func(name string) (int64, bool) {
		body, err := os.ReadFile(filepath.Join(roleTmp, name))
		if err != nil {
			return 0, false
		}
		at, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
		return at, err == nil
	}
	// await waits until read(name) gives a value that holds, while generation runs: an exit of
	// generation, the end of the controller's connection or of Run fails it with what the launcher
	// told and logged.
	await := func(what string, generation uint64, name string, holds func(int64) bool) int64 {
		t.Helper()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		var latest shimwire.LauncherState
		for {
			if at, ok := read(name); ok && holds(at) {
				return at
			}
			select {
			case frame := <-role.frames:
				if frame == nil {
					t.Fatalf("the controller's connection ended before %s; the launcher's log: %s", what, log.String())
				}
				if state, ok := frame.(shimwire.LauncherState); ok {
					latest = state
					if state.LastExit != nil && state.LastExit.Generation == generation {
						t.Fatalf("generation %d exited before %s: %+v; the launcher's log: %s", generation, what, *state.LastExit, log.String())
					}
				}
			case err := <-done:
				t.Fatalf("Run returned %v before %s; the launcher's log: %s", err, what, log.String())
			case <-ctx.Done():
				t.Fatalf("no %s in %s before the test's context ended (%v); the latest state %+v; the launcher's log: %s",
					what, roleTmp, context.Cause(ctx), latest, log.String())
			case <-tick.C:
			}
		}
	}
	anyBeat := func(int64) bool { return true }

	if got := start(1); !got.OK {
		t.Fatalf("the start of generation 1 = %#v; the launcher's log: %s", got, log.String())
	}
	await("the first beat of generation 1", 1, "beat-1", anyBeat)
	last, _ := read("beat-1")
	if got := start(2); !got.OK {
		t.Fatalf("the start of generation 2 after the stop of generation 1 = %#v; the launcher's log: %s", got, log.String())
	}
	stop(1)
	began := await("the start of generation 2", 2, "start-2", anyBeat)
	if began <= last {
		t.Fatalf("generation 2 started at %d, not after the last beat of generation 1 at %d", began, last)
	}
	await("half a second of beats of generation 2", 2, "beat-2", func(at int64) bool { return time.Duration(at-began) >= 500*time.Millisecond })
	if again, _ := read("beat-1"); again != last {
		t.Fatalf("a process of generation 1 outlived its stop: its beat moved from %d to %d while generation 2 ran", last, again)
	}
	stop(2)
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

// Each reconnect says hello with a token fetched for it: when the daemon drops the actor link, its
// next hello carries the token route's second token, and when it drops the role's connection, the
// role's next hello carries the third. The first hellos share the first token. The actor link's
// hello names the roles it serves: none before its first adoption, and the controller after it,
// so that a daemon that restarted keeps each of them. The control is a hello that names no roles.
func TestTheActorLauncherSaysHelloWithAFreshTokenAfterEachReconnect(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, nil)
	first := received(ctx, t, r.daemon.hellos, r.done, "the actor hello")
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	role := received(ctx, t, r.daemon.hellos, r.done, "the controller's hello")
	roleConn := received(ctx, t, r.daemon.roles, r.done, "the controller's connection")
	if !first.Actor || role.Role != "controller" || tokenFetch(t, first.Token) != 1 || tokenFetch(t, role.Token) != 1 {
		t.Fatalf("the first hellos are %+v and %+v, want the actor link's and the controller's with the first token", first, role)
	}

	_ = link.conn.Close()
	again := received(ctx, t, r.daemon.hellos, r.done, "the actor link's hello after the daemon dropped it")
	if !again.Actor || tokenFetch(t, again.Token) != 2 {
		t.Fatalf("the hello after the actor link dropped is %+v with the token of fetch %d, want the actor link's with fetch 2's", again, tokenFetch(t, again.Token))
	}
	if len(first.AdoptedRoles) != 0 || !slices.Equal(again.AdoptedRoles, []string{"controller"}) {
		t.Errorf("the actor hellos name the roles %v and then %v, want none before the first adoption and then the controller it serves", first.AdoptedRoles, again.AdoptedRoles)
	}
	_ = roleConn.conn.Close()
	roleAgain := received(ctx, t, r.daemon.hellos, r.done, "the controller's hello after the daemon dropped it")
	if roleAgain.Actor || roleAgain.Role != "controller" || tokenFetch(t, roleAgain.Token) != 3 {
		t.Fatalf("the hello after the controller's connection dropped is %+v with the token of fetch %d, want the controller's with fetch 3's", roleAgain, tokenFetch(t, roleAgain.Token))
	}
	if fetches := r.route.fetches.Load(); fetches != 3 {
		t.Errorf("the token route was asked %d times, want 3: once for the first hellos and once for each reconnect", fetches)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

// The actor link answers launcher_saved_list with the saved reports of the actor's roles that have
// no final answer and the request files it cannot read; a report with an answer file is no hold.
// The reports lie where the agent run saves them: in the Saved directory that agentSettings gives
// the controller's agent run for a start whose XDG_STATE_HOME is RoleStateHome("controller"), the
// value that rolestart.RoleEnvironment puts in a role's start frame (its test
// TestARolesStartFrameSetsXDGStateHomeToTheLauncherRoleStateHome holds that), here under a test
// volume in place of VolumeRoot's. The launcher reads RoleStateHomeRoot under that same volume
// (Config.StateHome). The control is a launcher that reads
// `<roles dir>/<slot>/state/agent/saved` (RoleStateDir, the role's LEGION_STATE_DIR) in place of
// the state homes: it lists no hold, and this test fails.
func TestTheActorLinkAnswersLauncherSavedList(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	volume := t.TempDir()
	stateHome := filepath.Join(volume, RoleStateHome("controller"))
	roleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(roleDir, "role.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	start := shimwire.LauncherStart{Generation: 1, Agent: &shimwire.LauncherAgentOrder{
		Program: shimwire.AgentProgramClaudeCode, Role: "controller", RoleTextFile: filepath.Join(roleDir, "role.md"),
	}}
	settings, _, err := agentManager(t).agentSettings(start, []string{"XDG_STATE_HOME=" + stateHome}, roleDir, "")
	if err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(volume, RoleStateHomeRoot)
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
		cfg.StateHome = stateRoot
		cfg.volumeMounted = func() (bool, error) { return true, nil }
	})
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	savedAt := time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)
	dir := settings.Saved
	writeSaved(t, dir, "held.json", savedReport("held", savedAt))
	writeSaved(t, dir, "answered.json", savedReport("answered", savedAt))
	writeSaved(t, dir, "answered.answer.json", launcherwire.SavedAnswer{Status: 200, Body: "{}", At: savedAt.Add(time.Second)})
	if err := os.WriteFile(filepath.Join(dir, "garbled.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := link.writer.WriteFrame(shimwire.LauncherSavedList{ID: "list-1"}); err != nil {
		t.Fatal(err)
	}
	frame := received(ctx, t, r.daemon.actor, r.done, "the answer to launcher_saved_list")
	result, ok := frame.(shimwire.LauncherSavedListResult)
	if !ok {
		t.Fatalf("the actor link answered launcher_saved_list with %#v, want launcher_saved_list_result", frame)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("the result does not validate: %v", err)
	}
	wantUnread, err := filepath.Rel(stateRoot, filepath.Join(dir, "garbled.json"))
	if err != nil {
		t.Fatal(err)
	}
	if result.ID != "list-1" || result.Error != "" || len(result.Holds) != 1 || result.Holds[0].Slot != "controller" ||
		result.Holds[0].Key != "held" || !result.Holds[0].SavedAt.Equal(savedAt) || len(result.Unread) != 1 || result.Unread[0] != wantUnread {
		t.Fatalf("the result is %+v, want list-1 holding controller's held of %s, and %s unread: the reports the agent run saved in %s", result, savedAt, wantUnread, dir)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

// Until the issue volume is mounted at VolumeRoot, the actor link answers launcher_saved_list with
// an error and no list, which the daemon takes as a hold on the actor and its volume: a read of the
// state homes before the mount finds only the image's directory, and an empty list there would tell
// the daemon the actor holds no saved report. Both the unmounted volume and a mount table that cannot
// be read answer so, and neither lists the held report that lies under the state homes. The control
// is TestTheActorLinkAnswersLauncherSavedList, whose mounted volume lists it; a link that reads the
// state homes without asking whether the volume is mounted lists it here too, and this test fails.
func TestTheActorLinkAnswersNoSavedListBeforeTheIssueVolumeIsMounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mounted func() (bool, error)
		want    string
	}{
		{"not mounted", func() (bool, error) { return false, nil }, "is not mounted"},
		{"mounts unreadable", func() (bool, error) { return false, errors.New("mountinfo: permission denied") }, "mountinfo: permission denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			stateRoot := t.TempDir()
			saved := filepath.Join(stateRoot, "controller", agentSavedDir)
			if err := os.MkdirAll(saved, 0o700); err != nil {
				t.Fatal(err)
			}
			writeSaved(t, saved, "held.json", savedReport("held", time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)))
			r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
				cfg.StateHome, cfg.volumeMounted = stateRoot, tc.mounted
			})
			link := received(ctx, t, r.daemon.links, r.done, "the actor link")
			if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
				t.Fatalf("the adoption's answer is %+v, want OK", answer)
			}
			if err := link.writer.WriteFrame(shimwire.LauncherSavedList{ID: "list-early"}); err != nil {
				t.Fatal(err)
			}
			frame := received(ctx, t, r.daemon.actor, r.done, "the answer to launcher_saved_list")
			result, ok := frame.(shimwire.LauncherSavedListResult)
			if !ok {
				t.Fatalf("the actor link answered launcher_saved_list with %#v, want launcher_saved_list_result", frame)
			}
			if err := result.Validate(); err != nil {
				t.Fatalf("the result does not validate: %v", err)
			}
			if result.ID != "list-early" || !strings.Contains(result.Error, tc.want) || len(result.Holds) != 0 || len(result.Unread) != 0 {
				t.Fatalf("the result is %+v, want list-early with an error naming %q and no list: the volume is not known to be mounted", result, tc.want)
			}
			cancel()
			if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Run = %v", err)
			}
		})
	}
}

// An actor's launcher lists the saved reports under its roles' state homes alone, so it refuses an
// agent start whose XDG_STATE_HOME is another directory: a report saved there would be missed, and
// the daemon told that the actor holds none. The control is a start at the role's own state home,
// with or without a trailing slash, which the launcher takes.
func TestAnActorsAgentStartMustKeepItsRolesStateHome(t *testing.T) {
	t.Parallel()
	volume := t.TempDir()
	roleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(roleDir, "role.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m := agentManager(t)
	m.role, m.cfg.Actor, m.cfg.StateHome = "controller", true, filepath.Join(volume, RoleStateHomeRoot)
	start := shimwire.LauncherStart{Generation: 1, Agent: &shimwire.LauncherAgentOrder{
		Program: shimwire.AgentProgramClaudeCode, Role: "controller", RoleTextFile: filepath.Join(roleDir, "role.md"),
	}}
	home := filepath.Join(volume, RoleStateHome("controller"))
	for _, state := range []string{home, home + "/"} {
		if _, _, err := m.agentSettings(start, []string{"XDG_STATE_HOME=" + state}, roleDir, ""); err != nil {
			t.Fatalf("control: an actor's start whose XDG_STATE_HOME is its role's state home %s = %v, want it taken", state, err)
		}
	}
	for _, state := range []string{filepath.Join(volume, RoleStateHome("tester")), filepath.Join(volume, "elsewhere", "controller"), filepath.Join(home, "agent")} {
		if _, _, err := m.agentSettings(start, []string{"XDG_STATE_HOME=" + state}, roleDir, ""); err == nil || !strings.Contains(err.Error(), "XDG_STATE_HOME is "+state) {
			t.Errorf("an actor's start whose XDG_STATE_HOME is %s = %v, want a refusal naming that XDG_STATE_HOME", state, err)
		}
	}
}

// stepClock answers each After with a channel the test fires, so a loop that waits on it runs one
// step for each value the test sends.
type stepClock struct {
	steps chan chan time.Time
	done  <-chan struct{}
}

func (c *stepClock) Now() time.Time { return time.Now() }

func (c *stepClock) After(time.Duration) <-chan time.Time {
	step := make(chan time.Time, 1)
	select {
	case c.steps <- step:
	case <-c.done:
	}
	return step
}

// An actor's first adoption that names a cipher token route makes its launcher fetch the actor
// token for Cipher's audience and write it where each role's login reads a pod's projected token,
// before it makes the roles' files, so each slot gets its broker key directory as in a pod that
// projects the token; at a later check past the token's renewal, a fresh token replaces it there.
// The launcher also keeps each token at a pod's projected token path under the fixed root, which an
// enrolled role's shim renews its enrollment with and role-init leaves in each role's view. An
// adoption whose route answers no token is refused and writes nothing. Control: an adoption that
// names no route writes no token and makes no broker key directory, as in a pod that projects none.
func TestAnActorsLauncherKeepsTheCipherTokenWhereEachRolesLoginReadsIt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	route := newTokenRoute(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		// Each token's renewal is already past, so the next check fetches a fresh one.
		now := time.Now()
		_, _ = io.WriteString(w, testActorToken(now.Add(-600*time.Second), now.Add(60*time.Second), n)+"\n")
	})
	refusing := newTokenRoute(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no token for this actor", http.StatusForbidden)
	})
	adoption := func(origin string) shimwire.LauncherAdopt {
		return shimwire.LauncherAdopt{ID: "adopt-1", Issue: "ACME", Workspace: "/legion/tree", Actor: true, CipherTokenURL: origin,
			Roles: map[string]shimwire.LauncherAdoptRole{"controller": {}}}
	}
	link := func(caFile string) (*poolLink, *stepClock) {
		cfg := Config{RolesDir: t.TempDir(), Actor: true, ActorTokenCAFile: caFile, roleFixedRoot: t.TempDir()}
		p := newActorLink(cfg, &pidGuard{})
		clk := &stepClock{steps: make(chan chan time.Time), done: ctx.Done()}
		p.clock = clk
		return p, clk
	}
	read := func(cfg Config) (string, error) {
		body, err := os.ReadFile(podTokenFileOf(cfg))
		return strings.TrimSpace(string(body)), err
	}
	mirror := func(cfg Config) (string, error) {
		body, err := os.ReadFile(filepath.Join(cfg.roleFixedRoot, agentSecretsTokenDirName, AgentSecretsTokenFile))
		return strings.TrimSpace(string(body)), err
	}
	keyDir := func(cfg Config) bool {
		info, err := os.Stat(brokerKeysForSlot(cfg.RolesDir, "controller"))
		return err == nil && info.IsDir()
	}

	plain, _ := link(route.caFile)
	if answer := plain.adopt(ctx, adoption("")); !answer.OK {
		t.Fatalf("control: an adoption with no cipher route = %+v, want OK", answer)
	}
	if _, err := read(plain.cfg); !errors.Is(err, os.ErrNotExist) || keyDir(plain.cfg) {
		t.Fatalf("control: an adoption with no cipher route left a token (%v) or a broker key directory (%t)", err, keyDir(plain.cfg))
	}
	if _, err := mirror(plain.cfg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control: an adoption with no cipher route left a token where a shim renews (%v)", err)
	}

	refused, _ := link(refusing.caFile)
	if answer := refused.adopt(ctx, adoption(refusing.server.URL)); answer.OK || !strings.Contains(answer.Error, "the actor token for Cipher") {
		t.Fatalf("an adoption whose cipher route answers no token = %+v, want a refusal naming the Cipher token", answer)
	}
	if _, err := read(refused.cfg); !errors.Is(err, os.ErrNotExist) || keyDir(refused.cfg) {
		t.Fatalf("a refused adoption left a token (%v) or a broker key directory (%t)", err, keyDir(refused.cfg))
	}
	if _, err := mirror(refused.cfg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused adoption left a token where a shim renews (%v)", err)
	}

	p, clk := link(route.caFile)
	if answer := p.adopt(ctx, adoption(route.server.URL)); !answer.OK {
		t.Fatalf("an adoption with a cipher route = %+v, want OK", answer)
	}
	if want := filepath.Join(p.cfg.RolesDir, CipherTokenDirName, AgentSecretsTokenFile); podTokenFileOf(p.cfg) != want {
		t.Fatalf("an actor's login reads %s, want the launcher's cipher token %s", podTokenFileOf(p.cfg), want)
	}
	token, err := read(p.cfg)
	if err != nil || tokenFetch(t, token) != 1 {
		t.Fatalf("the token where each role's login reads it = %q, %v; want the route's first", token, err)
	}
	if !keyDir(p.cfg) {
		t.Fatal("the controller's slot has no broker key directory: its login has nowhere to keep its key")
	}
	if shim, err := mirror(p.cfg); err != nil || shim != token {
		t.Fatalf("the token where an enrolled role's shim reads it = %q, %v; want the route's first, %q", shim, err, token)
	}
	step := testwait.Receive[chan time.Time](t, "the cipher token's next check", clk.steps)
	step <- time.Now()
	testwait.Eventually(t, "the fresh cipher token to replace the first where each role's login and each shim read it", func() bool {
		token, err := read(p.cfg)
		shim, shimErr := mirror(p.cfg)
		return err == nil && shimErr == nil && tokenFetch(t, token) == 2 && shim == token
	})
}

// An actor's workspace provision reads the GitHub token its adoption carries: the launcher writes
// the token into the store-token directory under its roles directory and names that file to the
// provision in ProvisionTokenFileEnv, since the daemon cannot name the actor's roles directory.
// The control is a launcher that names no file: the provision reads no token and the test fails.
func TestAnActorsProvisionReadsTheTokenItsAdoptionCarries(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	mark := filepath.Join(t.TempDir(), "provision-env")
	adoption := shimwire.LauncherAdopt{ID: "adopt-1", Issue: "ACME-7", Repo: "acme/widgets", DefaultBranch: "main",
		Workspace: "/legion/acme/widgets/acme-7", Actor: true,
		InitArgv:  []string{"/bin/sh", "-c", `printf '%s\n%s\n' "$` + ProvisionTokenFileEnv + `" "$(cat "$` + ProvisionTokenFileEnv + `")" > "$MARK"`},
		InitEnv:   []string{"PATH=/usr/bin:/bin", "MARK=" + mark},
		Provision: map[string]string{ProvisionTokenFile: "ghs-provision-acme/widgets"},
		Roles:     map[string]shimwire.LauncherAdoptRole{"architect": {}}}
	p := newActorLink(Config{RolesDir: t.TempDir(), Actor: true}, &pidGuard{})
	if answer := p.adopt(ctx, adoption); !answer.OK {
		t.Fatalf("an actor's adoption with a provisioning token = %+v, want OK", answer)
	}
	file := filepath.Join(p.cfg.RolesDir, StoreTokenDirName, ProvisionTokenFile)
	body, err := os.ReadFile(mark)
	if want := file + "\nghs-provision-acme/widgets\n"; err != nil || string(body) != want {
		t.Fatalf("the actor's provision read %q, %v; want the token file %s and the adoption's token", body, err, file)
	}
}

// An actor's workspace provision reads the git origin's CA bundle its adoption carries, as a pod's
// workspace-init reads it from its provisioning Secret: the launcher names the file it wrote to the
// provision in workspace.GitOriginCAFileVariable, the variable workspace.GitOriginFrom reads. The
// control is a launcher that names the token file alone: the provision reads no CA bundle.
func TestAnActorsProvisionReadsTheGitOriginsCABundleItsAdoptionCarries(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	mark := filepath.Join(t.TempDir(), "provision-env")
	read := `printf '%s\n%s\n' "$` + workspace.GitOriginCAFileVariable + `" "$(cat "$` + workspace.GitOriginCAFileVariable + `")" > "$MARK"`
	adoption := shimwire.LauncherAdopt{ID: "adopt-1", Issue: "ACME-7", Repo: "acme/widgets", DefaultBranch: "main",
		Workspace: "/legion/acme/widgets/acme-7", Actor: true,
		InitArgv:  []string{"/bin/sh", "-c", read},
		InitEnv:   []string{"PATH=/usr/bin:/bin", "MARK=" + mark, workspace.GitBaseURLVariable + "=https://git.acme.example"},
		Provision: map[string]string{ProvisionTokenFile: "ghs-provision-acme/widgets", workspace.GitOriginCASecret: "acme-origin-ca"},
		Roles:     map[string]shimwire.LauncherAdoptRole{"architect": {}}}
	p := newActorLink(Config{RolesDir: t.TempDir(), Actor: true}, &pidGuard{})
	if answer := p.adopt(ctx, adoption); !answer.OK {
		t.Fatalf("an actor's adoption with the git origin's CA bundle = %+v, want OK", answer)
	}
	file := filepath.Join(p.cfg.RolesDir, StoreTokenDirName, workspace.GitOriginCASecret)
	body, err := os.ReadFile(mark)
	if want := file + "\nacme-origin-ca\n"; err != nil || string(body) != want {
		t.Fatalf("the actor's provision read %q, %v; want the CA file %s and the adoption's bundle", body, err, file)
	}
}
