package launcher

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
)

const loginThumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"

const loginPodToken = "eyJhbGciOiJSUzI1NiJ9.e30.sig"

const fakeAgentSecrets = `#!/bin/sh
case "$1" in
  keygen)
    [ "$2" = "--out" ] || exit 64
    umask 077; printf 'fake key\n' >"$3/key.pem"
    printf '%s\n' "` + loginThumbprint + `"
    [ -z "$LOGIN_TEST_KEYGEN_SLEEP" ] || sleep "$LOGIN_TEST_KEYGEN_SLEEP"
    exit 0 ;;
  renew)
    shift; { printf 'renew %s\n' "$$"; printf '%s\0' "$@"; } >>"$AGENT_SECRETS_KEY_DIR/renew.log"
    if [ -n "$LOGIN_TEST_RENEW_HOLDS" ]; then sleep 120 & fi
    if [ -n "$LOGIN_TEST_RENEW_EXIT" ]; then exit "$LOGIN_TEST_RENEW_EXIT"; fi
    exec sleep 300 ;;
esac
exit 65
`

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type recordedRoleCommands struct {
	m      *manager
	mu     sync.Mutex
	argv   [][]string
	beside int
}

func (c *recordedRoleCommands) ran(call int) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if call >= len(c.argv) {
		return nil
	}
	return c.argv[call]
}

func (c *recordedRoleCommands) runs() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.argv)
}

func (c *recordedRoleCommands) besides() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.beside
}

func (c *recordedRoleCommands) Run(ctx context.Context, command roleCommand) error {
	c.mu.Lock()
	c.argv = append(c.argv, command.Argv)
	c.mu.Unlock()
	return c.m.Run(ctx, command)
}

func (c *recordedRoleCommands) Beside(ctx context.Context, command roleCommand) error {
	c.mu.Lock()
	c.argv = append(c.argv, command.Argv)
	c.beside++
	c.mu.Unlock()
	return c.m.Beside(ctx, command)
}

type loginRig struct {
	login     *AgentLogin
	keyDir    string
	tokenFile string
	binary    string
	commands  *recordedRoleCommands
	said      *syncBuffer
	guard     *pidGuard
	delays    chan time.Time
	env       []string
}

func newLoginRig(t *testing.T, env ...string) *loginRig {
	t.Helper()
	return newLoginRigOf(t, Config{roleFixedRoot: t.TempDir()}, "tester", env...)
}

func newLoginRigOf(t *testing.T, cfg Config, role string, env ...string) *loginRig {
	t.Helper()
	fixed, keyDir, tokenFile := cfg.fixedRoot(), roleKeyDirOf(cfg, role), podTokenFileOf(cfg)
	for _, dir := range []string{keyDir, filepath.Dir(tokenFile)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(tokenFile, []byte(loginPodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(fixed, "bin")
	if err := os.MkdirAll(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(tools, agentSecretsBinary)
	if err := execfile.Write(binary, []byte(fakeAgentSecrets), 0o700); err != nil {
		t.Fatal(err)
	}
	said := &syncBuffer{}
	cfg.Stderr = said
	m := &manager{cfg: cfg, role: role, private: t.TempDir(),
		stderr: said, requests: map[string]request{}, log: &roleLog{stdout: said, stderr: said}, guard: &pidGuard{}}
	rig := &loginRig{guard: m.guard, keyDir: keyDir, tokenFile: tokenFile, binary: binary, commands: &recordedRoleCommands{m: m}, said: said,
		delays: make(chan time.Time),
		env:    append([]string{"PATH=" + tools + ":/usr/bin:/bin", "AGENT_SECRETS_KEY_DIR=" + keyDir, "AGENT_SECRETS_URL=http://broker.test"}, env...)}
	rig.login = NewAgentLogin(m, shimwire.LauncherStart{ID: "start-9", Generation: 9, Argv: []string{"/bin/sh"}, Env: rig.env,
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleType: "tester", Directory: "/workspace"}})
	if rig.login == nil {
		t.Fatal("a start of the new way got no login")
	}
	rig.login.commands = rig.commands
	rig.login.after = func(time.Duration) <-chan time.Time { return rig.delays }
	m.child = &child{generation: 9, login: rig.login}
	t.Cleanup(rig.login.Close)
	return rig
}

func (r *loginRig) open(t *testing.T) {
	t.Helper()
	if _, err := r.login.Open(t.Context(), r.env); err != nil {
		t.Fatalf("Open: %v", err)
	}
}

func TestTheLoginOfARunCarriesTheKeyOfTheRoleAndThePodsToken(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	if hello := r.login.Identity(); hello != nil {
		t.Fatalf("the login before the key = %+v, want none", hello)
	}
	r.open(t)
	if argv := r.commands.ran(0); !slices.Equal(argv, []string{r.binary, "keygen", "--out", r.keyDir}) {
		t.Errorf("the launcher ran %q, want agent-secrets keygen --out of the role's key directory", argv)
	}
	if _, err := os.Stat(filepath.Join(r.keyDir, "key.pem")); err != nil {
		t.Errorf("keygen wrote no key before the program: %v", err)
	}
	hello := r.login.Identity()
	if hello == nil || hello.Thumbprint != loginThumbprint || hello.PodToken != loginPodToken {
		t.Fatalf("the child's state carries %+v, want the key's thumbprint and the pod's token", hello)
	}
	if err := os.WriteFile(r.tokenFile, []byte("head.body.renewed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again := r.login.Identity(); again == nil || again.PodToken != "head.body.renewed" {
		t.Errorf("the state after the pod's token was renewed carries %+v, want the token read anew", again)
	}
	if err := os.Remove(r.tokenFile); err != nil {
		t.Fatal(err)
	}
	if gone := r.login.Identity(); gone == nil || gone.PodToken != "head.body.renewed" {
		t.Errorf("the state while the token file is unreadable carries %+v, want the token last read", gone)
	}
}

// The daemon knows the agent of a pane by this key, so each run needs one of its own.
func TestTheLauncherOfAPaneMakesAKeyForEachRun(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "process-key.pem")
	open := func(generation uint64) (*AgentLogin, string) {
		var wire bytes.Buffer
		m := &manager{cfg: Config{roleFixedRoot: t.TempDir(), Stderr: io.Discard}, role: "architect", private: t.TempDir(),
			requests: map[string]request{}, guard: &pidGuard{}, writer: shimwire.NewWriter(&wire)}
		env := []string{"PATH=/usr/bin:/bin", shimwire.ProcessKeyFileVariable + "=" + file}
		login := NewAgentLogin(m, shimwire.LauncherStart{ID: "start", Generation: generation, Argv: []string{"/bin/sh"}, Env: env,
			Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "architect", RoleType: "architect", Directory: "/workspace"}})
		if key := login.ProcessKey(); key != "" {
			t.Errorf("run %d names the key %q before it opened, want none", generation, key)
		}
		if _, err := login.Open(t.Context(), env); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(login.Close)
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		key := thumbprintOfPEM(t, raw)
		m.child = &child{generation: generation, pid: 42, login: login}
		if err := m.state(); err != nil {
			t.Fatal(err)
		}
		var state shimwire.LauncherState
		if err := json.Unmarshal(wire.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		if state.Child == nil || state.Child.ProcessKey != key {
			t.Errorf("the state of run %d is %s, want the key %q, which the file holds", generation, wire.Bytes(), key)
		}
		return login, key
	}
	first, key := open(1)
	if got := first.ProcessKey(); got != key {
		t.Errorf("the login has the key %q, want %q, which the file holds", got, key)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the key file has the mode %v (%v), want 0600", info.Mode(), err)
	}
	if hello := first.Identity(); hello != nil {
		t.Errorf("the state of a pane carries %+v, want no login of a pod", hello)
	}
	if second, next := open(2); second.ProcessKey() != next || next == key {
		t.Errorf("the next run has the key %q and its file %q after %q, want a new key in both", second.ProcessKey(), next, key)
	}
	var today *AgentLogin
	if key := today.ProcessKey(); key != "" {
		t.Errorf("a run of today's way has the key %q, want none", key)
	}
}

func thumbprintOfPEM(t *testing.T, raw []byte) string {
	t.Helper()
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatalf("the key file holds no PEM block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	point, err := parsed.(*ecdsa.PrivateKey).PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	sum := sha256.Sum256(fmt.Appendf(nil, `{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, b64(point[1:33]), b64(point[33:])))
	return b64(sum[:])
}

func TestARunWritesWhereItsLoginIsForBeforeItsKeyIsMade(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t, dispatchURLVariable+"=http://dispatch.test")
	if err := execfile.Write(r.binary, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Truncate(time.Millisecond)
	if _, err := r.login.Open(t.Context(), r.env); err == nil {
		t.Fatal("the run started without a key")
	}
	got, err := r.commands.m.dispatchLogin()
	if err != nil || got.Dispatch != "http://dispatch.test" || got.AgentSecrets != "http://broker.test" || got.Made.Before(before) || got.Made.After(time.Now()) {
		t.Errorf("the next launcher reads the login %+v, %v, want the two addresses of the run and the time of its start", got, err)
	}
}

func TestTheProgramOfARunWhoseKeygenIsCutShortNeverStarts(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t, "LOGIN_TEST_KEYGEN_SLEEP=30")
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		_, err := r.login.Open(ctx, r.env)
		ended <- err
	}()
	for r.commands.runs() == 0 {
		time.Sleep(time.Millisecond)
	}
	stop()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "keygen") {
			t.Fatalf("Open while its keygen was cut short = %v, want an error that names keygen, so that the start is refused", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Open did not return when its keygen was cut short")
	}
	if hello := r.login.Identity(); hello != nil {
		t.Errorf("a cut-short keygen left the login %+v, want none", hello)
	}
}

func TestTheEnrolmentIsWrittenWholeAndKeepsTheRenewerRunning(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	r.open(t)
	answer := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	if !answer.OK || answer.ID != "enr-1" || answer.Error != "" {
		t.Fatalf("the enrolment answered %+v, want it taken", answer)
	}
	written := filepath.Join(r.keyDir, agentSecretsEnrollmentFile)
	body, err := os.ReadFile(written)
	if err != nil || string(body) != "pod-7\n" {
		t.Fatalf("the enrolment file holds %q, %v, want the id and a newline", body, err)
	}
	info, err := os.Stat(written)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the enrolment file is %v, %v, want mode 600", info.Mode(), err)
	}
	waitFor(t, "the renewer runs", func() bool { return r.commands.besides() == 1 })
	again := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-2", EnrollmentID: "pod-7", Generation: 9})
	if !again.OK || again.ID != "enr-2" {
		t.Fatalf("the same enrolment a second time answered %+v, want it taken again", again)
	}
	if body, err := os.ReadFile(written); err != nil || string(body) != "pod-7\n" {
		t.Fatalf("the enrolment file after the second enrolment holds %q, %v", body, err)
	}
	entries, err := os.ReadDir(r.keyDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), agentSecretsEnrollmentFile+".") {
			t.Errorf("the key directory holds %s, want no half-written enrolment", entry.Name())
		}
	}
	if runs := r.commands.besides(); runs != 1 {
		t.Errorf("the enrolment that came twice started %d renewers, want one", runs)
	}
}

// TestARoleEnrolsWhereTheRootOfThePodLiesBehindASymlink has the root as the image has it, where /var/run is a
// symlink to /run.
func TestARoleEnrolsWhereTheRootOfThePodLiesBehindASymlink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, rolesDir, role string }{
		{"a pod of one role", "", "controller"},
		{"the controller of a pod of roles", "roles", "controller"},
		{"a role of an issue pod", "roles", "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			image := t.TempDir()
			run, varRun := filepath.Join(image, "run"), filepath.Join(image, "var-run")
			if err := errors.Join(os.MkdirAll(filepath.Join(run, "legion"), 0o755), os.Symlink(run, varRun)); err != nil {
				t.Fatal(err)
			}
			cfg := Config{roleFixedRoot: filepath.Join(varRun, "legion")}
			if tc.rolesDir != "" {
				cfg.RolesDir = filepath.Join(cfg.roleFixedRoot, tc.rolesDir)
			}
			r := newLoginRigOf(t, cfg, tc.role)
			r.open(t)
			answer := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
			if !answer.OK {
				t.Fatalf("the enrolment answered %+v, want it taken", answer)
			}
			if body, err := os.ReadFile(filepath.Join(r.keyDir, agentSecretsEnrollmentFile)); err != nil || string(body) != "pod-7\n" {
				t.Fatalf("the enrolment file holds %q, %v, want the id and a newline", body, err)
			}
		})
	}
}

func TestAnEnrolmentIsRefusedWhereTheKeyDirectoryOfTheRoleIsASymlink(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	r.open(t)
	moved := r.keyDir + "-moved"
	if err := errors.Join(os.Rename(r.keyDir, moved), os.Symlink(moved, r.keyDir)); err != nil {
		t.Fatal(err)
	}
	answer := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	if answer.OK || !strings.Contains(answer.Error, filepath.Base(r.keyDir)+" is a symlink") {
		t.Errorf("the enrolment answered %+v, want a refusal that names the symlink", answer)
	}
	if _, err := os.Lstat(filepath.Join(moved, agentSecretsEnrollmentFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the enrolment file behind the symlink: %v, want none", err)
	}
}

func TestTheRenewerStartsAgainUntilItIsRefusedForGood(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		exit  string
		again bool
	}{
		{"a renewer that failed", "1", true},
		{"a renewer that was refused for good", "76", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLoginRig(t, "LOGIN_TEST_RENEW_EXIT="+tc.exit)
			r.open(t)
			r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
			waitFor(t, "the first renewer ran", func() bool { return r.commands.besides() == 1 })
			if !tc.again {
				waitFor(t, "the launcher says that the renewer was refused for good", func() bool { return strings.Contains(r.said.String(), "permanently refused") })
				select {
				case r.delays <- time.Now():
					t.Fatal("the renewer of an enrolment refused for good waits to be started again")
				case <-time.After(250 * time.Millisecond):
				}
				return
			}
			select {
			case r.delays <- time.Now():
			case <-time.After(30 * time.Second):
				t.Fatal("the renewer did not wait before starting again")
			}
			waitFor(t, "the renewer started again", func() bool { return r.commands.besides() == 2 })
		})
	}
}

func (r *loginRig) renewerPID(t *testing.T) int {
	t.Helper()
	pid := 0
	waitFor(t, "the renewer wrote its process id", func() bool {
		body, err := os.ReadFile(filepath.Join(r.keyDir, "renew.log"))
		if err != nil {
			return false
		}
		line, _, _ := strings.Cut(string(body), "\n")
		if _, after, ok := strings.Cut(line, "renew "); ok {
			pid, _ = strconv.Atoi(strings.TrimSpace(after))
		}
		return pid > 0
	})
	return pid
}

func TestTheMemoryGuardCountsTheRenewerWithTheLaunchersOwnTrees(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	r.open(t)
	r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	renewer := r.renewerPID(t)
	held := func() []int {
		r.guard.mu.Lock()
		defer r.guard.mu.Unlock()
		return r.guard.trees()
	}
	waitFor(t, "the pid guard holds the renewer", func() bool { return slices.Contains(held(), renewer) })
	if err := syscall.Kill(renewer, 0); err != nil {
		t.Fatalf("the renewer %d the guard holds is no running process: %v", renewer, err)
	}
	r.login.Close()
	waitFor(t, "the guard lets the renewer go once the run ended", func() bool { return !slices.Contains(held(), renewer) })
}

func TestAnEnrolmentAfterARefusedOneGetsARenewerOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t, "LOGIN_TEST_RENEW_EXIT=76")
	r.open(t)
	r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	waitFor(t, "the launcher says that the renewer was refused for good", func() bool {
		return strings.Contains(r.said.String(), "permanently refused")
	})
	if got := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-2", EnrollmentID: "pod-7", Generation: 9}); !got.OK {
		t.Fatalf("the enrolment the broker refused, sent again, answered %+v, want it taken", got)
	}
	select {
	case <-time.After(250 * time.Millisecond):
	case r.delays <- time.Now():
		t.Fatal("the launcher waits to start a renewer for the enrolment that was refused for good")
	}
	if n := r.commands.besides(); n != 1 {
		t.Fatalf("the launcher ran %d renewers for an enrolment refused for good, want the first alone", n)
	}
	if got := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-3", EnrollmentID: "pod-8", Generation: 9}); !got.OK {
		t.Fatalf("the enrolment the daemon made after the refusal answered %+v, want it taken", got)
	}
	waitFor(t, "the renewer of the new enrolment ran", func() bool { return r.commands.besides() == 2 })
}

func TestTheRenewerEndsWithTheRunAlsoWhenAChildOfItHoldsOn(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t, "LOGIN_TEST_RENEW_HOLDS=1")
	r.open(t)
	r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	waitFor(t, "the renewer runs", func() bool { return r.commands.besides() == 1 })
	renewer := r.renewerPID(t)
	if err := syscall.Kill(renewer, 0); err != nil {
		t.Fatalf("the renewer %d is no running process before the run ends: %v", renewer, err)
	}
	closed := make(chan struct{})
	go func() {
		r.login.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		t.Fatal("Close did not return while a child of the renewer held on")
	}
	waitFor(t, "the renewer is gone once the run ended", func() bool { return syscall.Kill(renewer, 0) != nil })
}

func TestARequestOfAnotherGenerationChangesNothing(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	r.open(t)
	for _, generation := range []uint64{0, 8, 10} {
		answer := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: generation})
		token := r.login.Token(shimwire.AgentSecretsToken{ID: "tok-1", Generation: generation})
		if answer.OK || !strings.Contains(answer.Error, "generation 9") || token.OK || token.PodToken != "" {
			t.Errorf("generation %d: the enrolment %+v and the token %+v, want both refused", generation, answer, token)
		}
	}
	if _, err := os.Stat(filepath.Join(r.keyDir, agentSecretsEnrollmentFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a request of another generation wrote the enrolment file: %v", err)
	}
	if runs := r.commands.besides(); runs != 0 {
		t.Errorf("a request of another generation started %d renewers, want none", runs)
	}
}

func TestNoSecretOfTheLoginIsWrittenWhereItCanBeRead(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	r.open(t)
	r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	waitFor(t, "the renewer runs", func() bool { return r.commands.besides() == 1 })
	r.login.Token(shimwire.AgentSecretsToken{ID: "tok-1", Generation: 9})
	if said := r.said.String(); strings.Contains(said, loginPodToken) {
		t.Errorf("the launcher's lines hold the pod's token: %q", said)
	}
	for call := range r.commands.runs() {
		if argv := strings.Join(r.commands.ran(call), " "); strings.Contains(argv, loginPodToken) {
			t.Errorf("a command line holds the pod's token: %q", argv)
		}
	}
	state, err := json.Marshal(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 9, PID: 42, AgentSecrets: r.login.Identity()}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(state), loginPodToken) {
		t.Fatalf("the state the daemon gets carries no pod token: %s", state)
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("waited in vain: %s", what)
}

func TestTheKeyDirectoryOfARoleIsTheOneItsOwnNamespaceBinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, rolesDir, role, want string
	}{
		{"a pod of one role", "", "controller", filepath.Join(FixedRoot, RoleAgentSecretsDir)},
		{"the controller of a pod of roles", "/var/run/legion/roles", "controller", "/var/run/legion/roles/controller/agent-secrets"},
		{"a role of an issue pod", "/var/run/legion/roles", "tester", "/var/run/legion/roles/.broker-keys/tester"},
	} {
		if got := roleKeyDirOf(Config{RolesDir: tc.rolesDir}, tc.role); got != tc.want {
			t.Errorf("%s: the launcher writes the enrolment in %s, want %s", tc.name, got, tc.want)
		}
	}
	if want := FixedRoot + "/" + agentSecretsTokenDirName + "/" + AgentSecretsTokenFile; podTokenFileOf(Config{}) != want {
		t.Errorf("the pod's token file is %s, want %s, which the container mounts", podTokenFileOf(Config{}), want)
	}
	if AgentSecretsTokenDir != FixedRoot+"/"+agentSecretsTokenDirName {
		t.Errorf("the token directory %s is no longer %s under the fixed root", AgentSecretsTokenDir, agentSecretsTokenDirName)
	}
	if AgentSecretsExchangeDir != FixedRoot+"/"+agentSecretsExchangeDirName {
		t.Errorf("the exchange token directory %s is no longer %s under the fixed root", AgentSecretsExchangeDir, agentSecretsExchangeDirName)
	}
	root := t.TempDir()
	exchange := filepath.Join(root, agentSecretsExchangeDirName, AgentSecretsExchangeFile)
	if err := errors.Join(os.MkdirAll(filepath.Dir(exchange), 0o700), os.WriteFile(exchange, []byte("token"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if got := exchangeTokenFileOf(Config{roleFixedRoot: root}); got != exchange {
		t.Errorf("a pod with an exchange token trades %s, want %s, which the container mounts", got, exchange)
	}
}

func TestTheDaemonGetsTheSameBytesFromAShimAndFromTheLauncher(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	r.open(t)
	mine := map[string][]byte{}
	for name, frame := range map[string]any{
		"hello":      r.login.Identity(),
		"enrollment": r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9}),
		"token":      r.login.Token(shimwire.AgentSecretsToken{ID: "tok-1", Generation: 9}),
	} {
		line, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		mine[name] = line
	}
	for name, line := range shimLoginBytes(t, r.binary) {
		if !bytes.Equal(mine[name], line) {
			t.Errorf("%s: the launcher sends %s, the shim sends %s", name, mine[name], line)
		}
	}
}

func shimLoginBytes(t *testing.T, binary string) map[string][]byte {
	t.Helper()
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	tokenFile := filepath.Join(dir, "token")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte(loginPodToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := testtmp.Socket(t, "shim")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = shim.Run(ctx, shim.Config{
			Network: "unix", Address: socket, BootToken: "boot",
			Argv: []string{"/bin/sh", "-c", "exec sleep 120"},
			Env: []string{"PATH=" + filepath.Dir(binary) + ":/usr/bin:/bin", "AGENT_SECRETS_KEY_DIR=" + keyDir,
				"AGENT_SECRETS_URL=http://broker.test", "LOGIN_TEST_RENEW_EXIT=76"},
			AgentSecrets: &shim.AgentSecrets{KeyDir: keyDir, TokenFile: tokenFile, Binary: binary},
		})
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	reader, writer := shimwire.NewReader(conn), shimwire.NewWriter(conn)
	next := func(want string) shimwire.Frame {
		t.Helper()
		for range 64 {
			frame, err := readFrame(reader)
			if err != nil {
				t.Fatalf("read a %s from the shim: %v", want, err)
			}
			if frame.FrameType() == want {
				return frame
			}
		}
		t.Fatalf("the shim sent no %s", want)
		return nil
	}
	hello, ok := next(shimwire.TypeHello2).(shimwire.Hello2)
	if !ok || hello.AgentSecrets == nil {
		t.Fatalf("the shim's hello carries no login: %#v", hello)
	}
	lines := map[string][]byte{}
	for name, frame := range map[string]any{"hello": hello.AgentSecrets} {
		line, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		lines[name] = line
	}
	if err := writer.WriteFrame(shimwire.HelloAck{}); err != nil {
		t.Fatal(err)
	}
	for name, request := range map[string]shimwire.Frame{
		"enrollment": shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7"},
		"token":      shimwire.AgentSecretsToken{ID: "tok-1"},
	} {
		if err := writer.WriteFrame(request); err != nil {
			t.Fatal(err)
		}
		answer := next(request.FrameType() + "-result")
		line, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		lines[name] = line
	}
	return lines
}

func TestALauncherWithNoRunRefusesTheTwoRequestsOfTheDaemon(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	enrolled := m.agentSecretsEnrollment(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	if enrolled.ID != "enr-1" || enrolled.OK || !strings.Contains(enrolled.Error, "no login") {
		t.Errorf("the enrolment of a launcher with no run = %+v, want a refusal that says the run has no login of its own", enrolled)
	}
	token := m.agentSecretsToken(shimwire.AgentSecretsToken{ID: "tok-1", Generation: 9})
	if token.ID != "tok-1" || token.OK || token.PodToken != "" || !strings.Contains(token.Error, "no login") {
		t.Errorf("the token request of a launcher with no run = %+v, want a refusal with no token", token)
	}
	if malformed := m.agentSecretsToken(shimwire.AgentSecretsToken{Generation: 9}); malformed.OK || !strings.Contains(malformed.Error, "id") {
		t.Errorf("a token request without an id = %+v, want a refusal that names the id", malformed)
	}
}

func TestAStartOfTodaysWayGetsNoLoginOfTheLaunchersOwn(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	if login := NewAgentLogin(m, shimwire.LauncherStart{ID: "start-9", Generation: 9, Argv: []string{"/opt/legion/bin/legion", "worker-shim"}}); login != nil {
		t.Fatalf("a start with a shim of its own got the login %+v, want none", login)
	}
}

func TestARunOfAnAgentRefusesARequestOfAnotherGeneration(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	login := NewAgentLogin(m, shimwire.LauncherStart{ID: "start-9", Generation: 9, Argv: []string{"/bin/sh"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleType: "tester", Directory: "/workspace"}})
	if login == nil {
		t.Fatal("a start of the new way got no login")
	}
	m.child = &child{generation: 9, login: login}
	for _, tc := range []struct {
		name       string
		generation uint64
	}{{"an older generation", 8}, {"a later generation", 10}, {"the generation of a shim", 0}} {
		enrolled := m.agentSecretsEnrollment(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: tc.generation})
		token := m.agentSecretsToken(shimwire.AgentSecretsToken{ID: "tok-1", Generation: tc.generation})
		if enrolled.OK || !strings.Contains(enrolled.Error, "generation 9") || token.OK || !strings.Contains(token.Error, "generation 9") {
			t.Errorf("%s: enrolment %+v and token %+v, want both refused by a launcher that names its running generation", tc.name, enrolled, token)
		}
	}
}

func TestTheProviderKeysOfAPodReachTheProgramAndOverrideNothing(t *testing.T) {
	t.Parallel()
	const key = "sk-ant-the-providers-secret-5"
	providers := t.TempDir()
	if err := os.WriteFile(filepath.Join(providers, "ANTHROPIC_API_KEY"), []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(providers, "..data"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		dir   string
		env   []string
		holds bool
		says  string
	}{
		{name: "a key of the pod's providers", dir: providers, holds: true},
		{name: "a name the start already sets", dir: providers, env: []string{"ANTHROPIC_API_KEY=from-the-order"},
			says: "already a variable"},
		{name: "a providers directory that is not there", dir: filepath.Join(providers, "gone"),
			says: "is unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLoginRig(t)
			r.login.providers = tc.dir
			env, err := r.login.Open(t.Context(), append(slices.Clone(r.env), tc.env...))
			if tc.says != "" {
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("the start answered %v, want a refusal that says %q", err, tc.says)
				}
				if strings.Contains(err.Error(), key) || strings.Contains(r.said.String(), key) {
					t.Fatal("the refusal or the launcher's log carries the key itself")
				}
				return
			}
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !slices.Contains(env, "ANTHROPIC_API_KEY="+key) {
				t.Fatalf("the program's environment carries no key of the pod's providers")
			}
			if strings.Contains(r.said.String(), key) {
				t.Fatal("the launcher's log carries the key itself")
			}
		})
	}
}

func TestTheEnvironmentOfAProgramWhosePodHoldsNoProviderKeys(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	login := NewAgentLogin(m, shimwire.LauncherStart{ID: "start-9", Generation: 9, Argv: []string{"/bin/sh"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleType: "tester", Directory: "/workspace"}})
	defer login.Close()
	env, err := login.Open(context.Background(), []string{"PATH=/bin", "HOME=/home/legion"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !slices.Equal(env, []string{"PATH=/bin", "HOME=/home/legion"}) {
		t.Errorf("the program's environment = %q, want the order's own", env)
	}
	if hello := login.Identity(); hello != nil {
		t.Errorf("the login of an unenrolled pod = %+v, want none in the child's state", hello)
	}
}
