package testbin

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	GitHubLaunchBroker   = "https://cipher.example"
	GitHubLaunchPodToken = "projected-token-for-the-fixture-pod"
	launchPodKey         = "fixture-pod-private-key"
	launchPodThumb       = "fixture-pod-key-thumbprint"
	launchEnrollment     = "764de4ed-b089-4899-bb51-55369efa9590"
	launchSession        = "7ba4258a-f9f1-4bbd-8da0-016519407a10"
	launchAPI            = "/repos/acme/widgets/commits/main"
	launchMarker         = "fixture-signed-session-marker"
	launchReply          = `{"source":"cipher-launch-fixture"}`
)

// GitHubLaunchProbe runs a generated launcher command into a real worker shim.
type GitHubLaunchProbe struct {
	Dir, Legion, Script, Addr, AgentSecrets string
	listener                                *net.UnixListener
}

func NewGitHubLaunchProbe(t *testing.T, legion string) *GitHubLaunchProbe {
	t.Helper()
	dir := t.TempDir()
	socket := testtmp.Socket(t, "gh-launch")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	p := &GitHubLaunchProbe{Dir: dir, Legion: legion, Addr: "unix://" + socket, listener: listener,
		Script: filepath.Join(dir, "role"), AgentSecrets: filepath.Join(dir, "agent-secrets")}
	if err := os.WriteFile(p.Script, []byte(`#!/bin/sh
read -r prompt || exit 1
gh api `+launchAPI[1:]+` >"$LEGION_GH_LAUNCH_REPLY" || exit $?
gh run watch 5 -R acme/widgets >/dev/null 2>"$LEGION_GH_LAUNCH_WATCH"
test "$?" -eq 2 || exit 1
gh pr checks 1 -R acme/widgets --watch >/dev/null 2>>"$LEGION_GH_LAUNCH_WATCH"
test "$?" -eq 2
`), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.AgentSecrets, []byte(`#!/bin/sh
LEGION_GH_LAUNCH_HELPER=1 exec "$LEGION_GH_LAUNCH_TEST_BINARY" -test.run '^TestGitHubLaunchHelper$' -- "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// BuiltLegion resolves the actual compiled daemon CLI from a test runfile.
func BuiltLegion(t *testing.T, runfileEnv string) string {
	t.Helper()
	if legion := os.Getenv("LEGION_TEST_BUILT_LEGION"); legion != "" {
		return legion
	}
	path := binary(t, runfileEnv, "compiled Legion")
	if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(path))
	}
	return path
}

// Check replays the launch with and without the inputs needed to route through Cipher.
func (p *GitHubLaunchProbe) Check(t *testing.T, argv, env []string, boot, tmuxKeyDigest, launchInput string) {
	t.Helper()
	t.Run("without launch input", func(t *testing.T) {
		got := p.run(t, argv, shimwire.WithoutEnv(env, launchInput), boot, tmuxKeyDigest, launchSession)
		if got.routeError() == nil || got.shim != nil || got.command == nil || got.socket != 0 || got.direct != 1 {
			t.Fatalf("removing %s must fail the routing assertion with zero socket requests and one visible direct CONNECT, got %v", launchInput, got.routeError())
		}
	})
	t.Run("launch", func(t *testing.T) {
		got := p.run(t, argv, env, boot, tmuxKeyDigest, launchSession)
		if err := got.routeError(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another session", func(t *testing.T) {
		got := p.run(t, argv, env, boot, tmuxKeyDigest, "f24ec593-f64d-4806-90b8-91db0956e8c5")
		if got.routeError() == nil || !errors.Is(got.shim, errLaunchRoleStep) || got.command == nil || got.socket != 0 || got.direct != 0 {
			t.Fatalf("the wrong session must fail the routing assertion with neither route receiving a request, got %v", got.routeError())
		}
	})
}

var errLaunchRoleStep = errors.New("the shim refused the fixture's GitHub role step")

type launchResult struct {
	socket, direct int
	log, request   string
	reply          string
	watch          string
	command, shim  error
}

func (r launchResult) routeError() error {
	if r.socket == 1 && r.direct == 0 && r.command == nil && r.shim == nil && strings.TrimSpace(r.reply) == launchReply &&
		r.request == "GET api.github.com "+launchAPI+" Bearer "+launchMarker+"\n" &&
		strings.Contains(r.watch, "notifications.github.<owner>.<repo>.workflow.<file>.completed") &&
		strings.Contains(r.watch, "notifications.github.<owner>.<repo>.pr.<n>.checks") {
		return nil
	}
	return fmt.Errorf("want one authenticated socket request, both watch refusals and zero direct CONNECTs, got socket %d, direct %d, command %v, shim %v, socket request %q, watch %q\n%s",
		r.socket, r.direct, r.command, r.shim, r.request, r.watch, r.log)
}

func (p *GitHubLaunchProbe) run(t *testing.T, argv, env []string, boot, tmuxKeyDigest, session string) launchResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 15*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := p.listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var direct atomic.Int64
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodConnect && req.Host == "api.github.com:443" {
			direct.Add(1)
		}
		http.Error(w, "fixture: direct route refused", http.StatusBadGateway)
	}))
	defer trap.Close()
	state := t.TempDir()
	receipt := filepath.Join(state, "request")
	reply := filepath.Join(state, "reply")
	watch := filepath.Join(state, "watch")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	tmux := tmuxKeyDigest != ""
	go func() { finished <- p.drive(deadline, boot, session, tmux) }()
	if !tmux {
		tmuxKeyDigest = fmt.Sprintf("%x", sha256.Sum256([]byte(launchPodKey)))
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = p.Dir
	cmd.Env = slices.Concat(fixtureenv.Isolated(state), env, []string{
		"HOME=" + state, "XDG_CONFIG_HOME=" + state, "XDG_CACHE_HOME=" + state, "XDG_STATE_HOME=" + state, "XDG_DATA_HOME=" + state,
		"TMPDIR=" + state,
		"HTTP_PROXY=" + trap.URL, "HTTPS_PROXY=" + trap.URL, "NO_PROXY=", "http_proxy=", "https_proxy=", "no_proxy=",
		"LEGION_GH_LAUNCH_TEST_BINARY=" + self, "LEGION_GH_LAUNCH_KEY_DIGEST=" + tmuxKeyDigest, "LEGION_GH_LAUNCH_RECEIPT=" + receipt,
		"LEGION_GH_LAUNCH_REPLY=" + reply, "LEGION_GH_LAUNCH_WATCH=" + watch,
	})
	out, err := cmd.CombinedOutput()
	if err := p.listener.SetDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	shimErr := testwait.Receive(t, "the daemon to finish the role's launch", finished)
	written, readErr := os.ReadFile(receipt)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	body, errRead := os.ReadFile(reply)
	if errRead != nil && !errors.Is(errRead, os.ErrNotExist) {
		t.Fatal(errRead)
	}
	refusals, errRead := os.ReadFile(watch)
	if errRead != nil && !errors.Is(errRead, os.ErrNotExist) {
		t.Fatal(errRead)
	}
	return launchResult{socket: strings.Count(string(written), "\n"), direct: int(direct.Load()), log: string(out),
		request: string(written), reply: string(body), watch: string(refusals), command: err, shim: shimErr}
}

func (p *GitHubLaunchProbe) drive(deadline time.Time, boot, session string, tmux bool) error {
	conn, err := p.listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	r, w := shimwire.NewReader(conn), shimwire.NewWriter(conn)
	line, err := r.ReadLine()
	if err != nil {
		return err
	}
	frame, err := shimwire.Decode(line)
	hello, ok := frame.(shimwire.Hello2)
	if err != nil || !ok || hello.BootToken != boot {
		return errors.New("fixture did not receive its launch's worker hello")
	}
	identity := hello.AgentSecrets
	if tmux && identity != nil || !tmux && (identity == nil || identity.Thumbprint != launchPodThumb || identity.PodToken != GitHubLaunchPodToken) {
		return errors.New("the shim hello did not match the launch's identity")
	}
	if err := w.WriteFrame(shimwire.HelloAck{}); err != nil {
		return err
	}
	var roleErr error
	if hello.GitHubRoleStep {
		roleErr = launchGitHubStep(r, w, session)
	}
	if err := w.WriteFrame(shimwire.Prompt{ID: "launch-invocation", DeliveryID: "launch-acceptance", Message: "read the fixture commit"}); err != nil {
		return errors.Join(roleErr, err)
	}
	for {
		if _, err := r.ReadLine(); err != nil {
			if errors.Is(err, io.EOF) {
				return roleErr
			}
			return errors.Join(roleErr, err)
		}
	}
}

func launchGitHubStep(r *shimwire.Reader, w *shimwire.Writer, session string) error {
	const enrollRequest, stepRequest = "fixture-enroll", "fixture-role"
	if err := w.WriteFrame(shimwire.AgentSecretsEnrollment{ID: enrollRequest, EnrollmentID: launchEnrollment}); err != nil {
		return err
	}
	if err := w.WriteFrame(shimwire.GitHubSessionStep{ID: stepRequest, EnrollmentID: launchEnrollment,
		StepID: "launch-acceptance", Session: session, Active: true}); err != nil {
		return err
	}
	var enrollmentOK bool
	for {
		line, err := r.ReadLine()
		if err != nil {
			return err
		}
		f, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		switch answer := f.(type) {
		case shimwire.AgentSecretsEnrollmentResult:
			enrollmentOK = answer.ID == enrollRequest && answer.OK
		case shimwire.GitHubSessionStepResult:
			if answer.ID != stepRequest || !enrollmentOK {
				return errors.New("the shim did not acknowledge the fixture's enrollment and role step")
			}
			if !answer.OK || answer.Unreachable {
				return fmt.Errorf("%w: %s", errLaunchRoleStep, answer.Error)
			}
			return nil
		}
	}
}

// GitHubLaunchHelper serves as the fixture's agent-secrets executable. Its sign-in
// check compares launch inputs and does not implement Cipher's signatures or policy.
func GitHubLaunchHelper() {
	if os.Getenv("LEGION_GH_LAUNCH_HELPER") != "1" {
		return
	}
	at := slices.Index(os.Args, "--")
	if at < 0 || at+1 >= len(os.Args) {
		os.Exit(1)
	}
	if err := runGitHubLaunchHelper(os.Args[at+1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runGitHubLaunchHelper(args []string) error {
	switch args[0] {
	case "keygen":
		if len(args) != 3 || args[1] != "--out" {
			return errors.New("fixture keygen requires its projected key directory")
		}
		if err := os.WriteFile(filepath.Join(args[2], "key.pem"), []byte(launchPodKey), 0o600); err != nil {
			return err
		}
		fmt.Println(launchPodThumb)
		return nil
	case "renew":
		os.Exit(76)
	case "github-session":
		if len(args) != 7 || args[1] != "--runtime-dir" || !slices.Equal(args[3:], []string{"--profile", "GITHUB_SESSION", "--ready-fd", "3"}) {
			return errors.New("the shim did not invoke the fixture's GitHub session mode")
		}
		return serveGitHubLaunch(args[2])
	}
	return fmt.Errorf("unexpected agent-secrets fixture command %q", args[0])
}

func serveGitHubLaunch(dir string) error {
	keyDir := os.Getenv("AGENT_SECRETS_KEY_DIR")
	key, keyErr := os.ReadFile(filepath.Join(keyDir, "key.pem"))
	enrolled, enrollErr := os.ReadFile(filepath.Join(keyDir, "enrollment"))
	if keyErr != nil || enrollErr != nil || string(enrolled) != launchEnrollment+"\n" ||
		fmt.Sprintf("%x", sha256.Sum256(key)) != os.Getenv("LEGION_GH_LAUNCH_KEY_DIGEST") ||
		os.Getenv("ENVOY_SESSION_ID") != launchSession || os.Getenv("AGENT_SECRETS_URL") != GitHubLaunchBroker ||
		os.Getenv("LEGION_ROLE") != "tester" {
		return errors.New("the GitHub fixture did not receive its launch key, enrollment, broker and signed-in session")
	}
	if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte("github.com:\n  oauth_token: "+launchMarker+"\n"), 0o600); err != nil {
		return err
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "github.sock"))
	if err != nil {
		return err
	}
	defer listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		out, err := os.OpenFile(os.Getenv("LEGION_GH_LAUNCH_RECEIPT"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			http.Error(w, "could not capture the fixture request", http.StatusInternalServerError)
			return
		}
		fmt.Fprintln(out, req.Method, req.Host, req.URL.RequestURI(), req.Header.Get("Authorization"))
		_ = out.Close()
		fmt.Fprint(w, launchReply)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	ready := os.NewFile(3, "worker readiness")
	_, err = io.WriteString(ready, "ready\n")
	if err := errors.Join(err, ready.Close()); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}
