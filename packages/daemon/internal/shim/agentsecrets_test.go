package shim_test

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghairlock"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// fakeAgentSecrets is `agent-secrets` as the shim runs it: keygen writes key.pem and prints a
// fixed thumbprint; renew records its invocation, and, where fakeRenewRecordsEnv is set, in
// renew.env the BUN_OPTIONS and LEGION_NOT_DUMPABLE_PARENT it was started with ("unset" for either
// it was not), and either sleeps or exits the test-controlled code; anything else fails.
const fakeThumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"

const fakeRenewRestartDelay = 5 * time.Second

// fakeRenewRecordsEnv, set in the shim's environment, has the fake renewer write renew.env.
const fakeRenewRecordsEnv = "AGENT_SECRETS_TEST_RECORD_ENV"

func writeFakeAgentSecrets(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "agent-secrets")
	script := `#!/bin/sh
case "$1" in
  keygen)
    [ "$2" = "--out" ] || exit 64
    umask 077; printf 'fake key\n' >"$3/key.pem"; printf '%s\n' "` + fakeThumbprint + `"; exit 0 ;;
  renew)
    # One record per run: its pid, then each argument NUL-terminated, so a path with a space
    # reads back as one argument.
    shift; { printf 'renew %s\n' "$$"; printf '%s\0' "$@"; } >>"$AGENT_SECRETS_KEY_DIR/renew.log"
    if [ -n "$` + fakeRenewRecordsEnv + `" ]; then
      printf '%s|%s' "${BUN_OPTIONS-unset}" "${LEGION_NOT_DUMPABLE_PARENT-unset}" >"$AGENT_SECRETS_KEY_DIR/renew.env.tmp"
      mv "$AGENT_SECRETS_KEY_DIR/renew.env.tmp" "$AGENT_SECRETS_KEY_DIR/renew.env"
    fi
    if [ "$AGENT_SECRETS_TEST_RENEW_EXIT" = 76 ]; then
      printf 'agent-secrets renew: enrollment %s permanently refused by broker: HTTP 403 POD_TOKEN_REQUIRED: fake refusal\n' "$(cat "$AGENT_SECRETS_KEY_DIR/enrollment")" >&2
    fi
    if [ -n "$AGENT_SECRETS_TEST_RENEW_EXIT" ]; then exit "$AGENT_SECRETS_TEST_RENEW_EXIT"; fi
    exec sleep 300 ;;
esac
`
	if err := execfile.Write(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeFakeLegion is `legion` as the shim runs it beside the renewer: each run appends to keep.log
// beside the key a line with its pid and a line of its arguments, each NUL-terminated, then exits
// AGENT_SECRETS_TEST_KEEP_EXIT where that is set, and sleeps where it is not.
func writeFakeLegion(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "legion")
	script := `#!/bin/sh
{ printf 'keep %s\n' "$$"; printf '%s\0' "$@"; printf '\n'; } >>"$AGENT_SECRETS_KEY_DIR/keep.log"
if [ -n "$AGENT_SECRETS_TEST_KEEP_EXIT" ]; then exit "$AGENT_SECRETS_TEST_KEEP_EXIT"; fi
exec sleep 300
`
	if err := execfile.Write(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// keeperRuns is the arguments of each run keep.log records.
func keeperRuns(t *testing.T, keyDir string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(keyDir, "keep.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines)%2 != 0 {
		t.Fatalf("keep.log holds %q, which is no list of runs", raw)
	}
	var recorded [][]string
	for i := 0; i < len(lines); i += 2 {
		if _, err := strconv.Atoi(strings.TrimPrefix(lines[i], "keep ")); err != nil || !strings.HasPrefix(lines[i], "keep ") {
			t.Fatalf("keep.log holds %q, which is no list of runs", raw)
		}
		recorded = append(recorded, strings.Split(strings.TrimSuffix(lines[i+1], "\x00"), "\x00"))
	}
	return recorded
}

func agentSecretsConfig(t *testing.T, socket string, o *omp) (shim.Config, string, string) {
	t.Helper()
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("eyJhbGciOiJSUzI1NiJ9.e30.sig\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, socket, o)
	cfg.AgentSecrets = &shim.AgentSecrets{KeyDir: keyDir, TokenFile: tokenFile, Binary: writeFakeAgentSecrets(t, dir), Legion: writeFakeLegion(t, dir)}
	cfg.Env = append(cfg.Env, "AGENT_SECRETS_KEY_DIR="+keyDir, "AGENT_SECRETS_URL=http://broker.test")
	return cfg, keyDir, tokenFile
}

func TestTheHelloCarriesTheKeyThumbprintAndTheProjectedToken(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, keyDir, _ := agentSecretsConfig(t, path, o)
	r := run(t, cfg, newClock())
	peer := stub.accept(t)

	frame := peer.next(t)
	hello, ok := frame.(shimwire.Hello2)
	if !ok || hello.BootToken != bootToken || hello.AgentSecrets == nil {
		t.Fatalf("first frame %#v, want a hello2 with an identity", frame)
	}
	if hello.AgentSecrets.Thumbprint != fakeThumbprint || hello.AgentSecrets.PodToken != "eyJhbGciOiJSUzI1NiJ9.e30.sig" {
		t.Fatalf("identity %+v", *hello.AgentSecrets)
	}
	if _, err := os.Stat(filepath.Join(keyDir, "key.pem")); err != nil {
		t.Fatalf("keygen wrote no key before the hello: %v", err)
	}
	if o.started() {
		t.Fatal("OMP was spawned before the hello was acked")
	}
	peer.send(t, shimwire.HelloAck{})
	readyPID(t, peer.expectRaw(t, "fake_ready"))
	r.stop(t)
}

func TestAHelloWithoutAgentSecretsIsAPlainHello2(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	r := run(t, config(t, path, o), newClock())
	peer := stub.accept(t)
	hello, ok := peer.next(t).(shimwire.Hello2)
	if !ok || hello.BootToken != bootToken || hello.AgentSecrets != nil {
		t.Fatalf("hello %#v, want a hello2 with no identity", hello)
	}
	peer.send(t, shimwire.HelloAck{})
	readyPID(t, peer.expectRaw(t, "fake_ready"))
	r.stop(t)
}

// TestTheEnrollmentFrameIsWrittenBesideTheKeyAndStartsTheRenewer: the renewer is started with the
// projected token file the runtime mounts, `agent-secrets renew --pod-token-file <file>`, so each
// renewal carries the pod's current token for the broker to check against the enrollment.
func TestTheEnrollmentFrameIsWrittenBesideTheKeyAndStartsTheRenewer(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, keyDir, tokenFile := agentSecretsConfig(t, path, o)
	cfg.Env = append(cfg.Env, "AGENT_SECRETS_TEST_RENEW_EXIT=1")
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)

	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	got, err := os.ReadFile(filepath.Join(keyDir, "enrollment"))
	if err != nil || strings.TrimSpace(string(got)) != "enr-1" {
		t.Fatalf("enrollment file: %q, %v", got, err)
	}
	if info, _ := os.Stat(filepath.Join(keyDir, "enrollment")); info.Mode().Perm() != 0o600 {
		t.Fatalf("enrollment file mode %v, want 0600", info.Mode().Perm())
	}
	clock.next(t, fakeRenewRestartDelay)
	raw, err := os.ReadFile(filepath.Join(keyDir, "renew.log"))
	if err != nil {
		t.Fatal(err)
	}
	pid, args, _ := strings.Cut(string(raw), "\n")
	if _, err := strconv.Atoi(strings.TrimPrefix(pid, "renew ")); err != nil || !strings.HasPrefix(pid, "renew ") ||
		!slices.Equal(strings.Split(strings.TrimSuffix(args, "\x00"), "\x00"), []string{"--pod-token-file", tokenFile}) {
		t.Fatalf("renewer started as %q, want `renew --pod-token-file %s`", raw, tokenFile)
	}
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-2", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-2", OK: true})
	if frames := o.received(t); len(frames) != 0 {
		t.Fatalf("OMP received %v; the enrollment frames are the shim's alone", frameTypes(frames))
	}
	r.stop(t)
	if after, err := os.ReadFile(filepath.Join(keyDir, "renew.log")); err != nil || !slices.Equal(after, raw) {
		t.Fatalf("renew.log %q (%v), want exactly the one renewer already recorded in %q", after, err, raw)
	}
	if _, err := os.Stat(filepath.Join(keyDir, "keep.log")); !errors.Is(err, fs.ErrNotExist) || r.log.count("keeper") != 0 {
		t.Fatalf("a role whose environment names no %s started the gh-airlock keeper (keep.log: %v):\n%s", ghairlock.DirVar, err, r.log)
	}
}

// TestEnrollmentStartsTheKeeperBesideTheRenewer: a role whose environment names the airlock mirror
// gets `<legion> gh-airlock keep --agent-secrets-bin <agent-secrets>` beside its renewer, which
// keeps a broker grant for each owner its gh files mark: one keeper per shim, started again
// renewRestartDelay after it exits, as the renewer is, and none more for a later enrollment frame.
func TestEnrollmentStartsTheKeeperBesideTheRenewer(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, keyDir, _ := agentSecretsConfig(t, path, o)
	cfg.Env = append(cfg.Env, ghairlock.DirVar+"="+filepath.Join(t.TempDir(), "gh-airlock"), "AGENT_SECRETS_TEST_KEEP_EXIT=1")
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)

	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	clock.next(t, fakeRenewRestartDelay).elapse()
	clock.next(t, fakeRenewRestartDelay)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-2", EnrollmentID: "enr-2"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-2", OK: true})
	r.stop(t)
	want := []string{"gh-airlock", "keep", "--agent-secrets-bin", cfg.AgentSecrets.Binary}
	if runs := keeperRuns(t, keyDir); len(runs) != 2 || !slices.Equal(runs[0], want) || !slices.Equal(runs[1], want) {
		t.Fatalf("the keeper ran %q, want %q twice: at the enrollment, and once after it exited", runs, want)
	}
	if r.log.count("renewer started") != 1 || r.log.count("gh-airlock keeper started") != 2 || r.log.count("gh-airlock keeper exited") != 2 {
		t.Fatalf("shim log:\n%s", r.log)
	}
}

func TestPermanentlyRefusedRenewerStopsWithoutRestarting(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, _, _ := agentSecretsConfig(t, path, o)
	cfg.Env = append(cfg.Env, "AGENT_SECRETS_TEST_RENEW_EXIT=76")
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	r.log.await(t, "renewer permanently refused for enrollment enr-1 (exit 76): \"agent-secrets renew: enrollment enr-1 permanently refused by broker: HTTP 403 POD_TOKEN_REQUIRED: fake refusal\"; not restarting", 1)
	clock.idle(t)
	if r.log.count("renewer started") != 1 || r.log.count("renewer exited") != 0 {
		t.Fatalf("permanently refused renewer log:\n%s", r.log)
	}
	r.stop(t)
}

func TestTransientRenewerExitRestarts(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, _, _ := agentSecretsConfig(t, path, o)
	cfg.Env = append(cfg.Env, "AGENT_SECRETS_TEST_RENEW_EXIT=1")
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	clock.next(t, fakeRenewRestartDelay).elapse()
	clock.next(t, fakeRenewRestartDelay)
	if r.log.count("renewer started") != 2 || r.log.count("restarting") != 2 {
		t.Fatalf("transient renewer log:\n%s", r.log)
	}
	r.stop(t)
}

func TestAnEnrollmentFrameOnAPaneWithoutAgentSecretsIsRefused(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	r := run(t, config(t, path, o), newClock())
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	result := peer.next(t).(shimwire.AgentSecretsEnrollmentResult)
	if result.OK || !strings.Contains(result.Error, "--agent-secrets-key-dir") {
		t.Fatalf("result %+v, want a refusal naming the flag", result)
	}
	r.stop(t)
}

// The kubelet rewrites the projected token in place before it expires, so the daemon's request
// is answered with the token as the mount holds it now, not as it held it at the hello.
func TestATokenRequestIsAnsweredWithTheTokenTheMountHoldsNow(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, _, _ := agentSecretsConfig(t, path, o)
	r := run(t, cfg, newClock())
	peer := stub.accept(t)
	peer.open(t)

	rotated := "eyJhbGciOiJSUzI1NiJ9.eyJleHAiOjF9.rotated"
	if err := os.WriteFile(cfg.AgentSecrets.TokenFile, []byte(rotated+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer.send(t, shimwire.AgentSecretsToken{ID: "req-1"})
	peer.expect(t, shimwire.AgentSecretsTokenResult{ID: "req-1", OK: true, PodToken: rotated})
	if frames := o.received(t); len(frames) != 0 {
		t.Fatalf("OMP received %v; the token request is the shim's alone", frameTypes(frames))
	}
	r.stop(t)
}

func TestATokenRequestOnAPaneWithoutAgentSecretsIsRefused(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	r := run(t, config(t, path, o), newClock())
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsToken{ID: "req-1"})
	result := peer.next(t).(shimwire.AgentSecretsTokenResult)
	if result.OK || result.PodToken != "" || !strings.Contains(result.Error, "--agent-secrets-key-dir") {
		t.Fatalf("result %+v, want a refusal naming the flag", result)
	}
	r.stop(t)
}

func TestKeygenFailureEndsTheShimBeforeAnyDial(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, _, _ := agentSecretsConfig(t, path, o)
	if err := execfile.Write(cfg.AgentSecrets.Binary, []byte("#!/bin/sh\necho 'keygen: disk full' >&2; exit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := run(t, cfg, newClock())
	// The shim ends on its own once keygen fails, from inside connect(), before any dial: wait
	// for that rather than cancelling, which would race the keygen subprocess and could end the
	// shim for the wrong reason (its own signalled stop) instead of the keygen failure.
	r.awaitExit(t)
	if r.code != 1 || !strings.Contains(r.err(), "agent-secrets keygen") || !strings.Contains(r.err(), "disk full") {
		t.Fatalf("exit %d, err %q; want 1 naming keygen and its stderr", r.code, r.err())
	}
	// The shim never dialled: draining the listener's accept queue with a short deadline finds
	// nothing waiting.
	_ = stub.ln.(*net.UnixListener).SetDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := stub.ln.Accept(); err == nil {
		t.Fatal("the shim dialled before keygen succeeded")
	}
}
