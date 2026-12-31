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
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const fakeThumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"

const fakeRenewRestartDelay = 5 * time.Second

const sameEnrollmentSettles = 250 * time.Millisecond

const fakeRenewRecordsEnv = "AGENT_SECRETS_TEST_RECORD_ENV"

const fakeRenewRefuseEnv = "AGENT_SECRETS_TEST_RENEW_REFUSE"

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
    if [ -n "$` + fakeRenewRefuseEnv + `" ] && [ "$` + fakeRenewRefuseEnv + `" = "$(cat "$AGENT_SECRETS_KEY_DIR/enrollment")" ]; then
      printf 'agent-secrets renew: enrollment %s permanently refused by broker: HTTP 403 POD_TOKEN_REQUIRED: fake refusal\n' "$` + fakeRenewRefuseEnv + `" >&2
      exit 76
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
	cfg.AgentSecrets = &shim.AgentSecrets{KeyDir: keyDir, TokenFile: tokenFile, Binary: writeFakeAgentSecrets(t, dir)}
	cfg.Env = append(cfg.Env, "AGENT_SECRETS_KEY_DIR="+keyDir, "AGENT_SECRETS_URL=http://broker.test")
	return cfg, keyDir, tokenFile
}

func TestTheHelloCarriesTheKeyThumbprintAndTheProjectedToken(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestTheEnrollmentFrameIsWrittenBesideTheKeyAndStartsTheRenewer(t *testing.T) {
	t.Parallel()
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
}

func TestPermanentlyRefusedRenewerStopsWithoutRestarting(t *testing.T) {
	t.Parallel()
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

func renewerPIDs(t *testing.T, keyDir string) []int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(keyDir, "renew.log"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var pids []int
	for _, line := range strings.Split(string(raw), "\n") {
		rest, ok := strings.CutPrefix(line, "renew ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			t.Fatalf("renew.log holds %q, want each record to begin with the renewer's process id", line)
		}
		pids = append(pids, pid)
	}
	return pids
}

func TestAnEnrollmentAfterARefusedOneGetsARenewerOfItsOwn(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, keyDir, _ := agentSecretsConfig(t, path, o)
	cfg.Env = append(cfg.Env, fakeRenewRefuseEnv+"=enr-1")
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	r.log.await(t, "renewer permanently refused for enrollment enr-1", 1)

	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-2", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-2", OK: true})
	time.Sleep(sameEnrollmentSettles)
	clock.idle(t)
	if started := r.log.count("renewer started"); started != 1 {
		t.Fatalf("the shim ran %d renewers, want the refused enrollment to get none again:\n%s", started, r.log)
	}

	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-3", EnrollmentID: "enr-2"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-3", OK: true})
	r.log.await(t, "for enrollment enr-2", 1)
	if got, err := os.ReadFile(filepath.Join(keyDir, "enrollment")); err != nil || strings.TrimSpace(string(got)) != "enr-2" {
		t.Fatalf("enrollment file %q (%v), want the enrollment the daemon made after the refusal", got, err)
	}
	clock.idle(t)
	if started := r.log.count("renewer started"); started != 2 {
		t.Fatalf("the shim ran %d renewers, want one for each enrollment:\n%s", started, r.log)
	}
	r.stop(t)
}

func TestASecondEnrollmentWithTheSameIDStartsNoSecondRenewer(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, keyDir, _ := agentSecretsConfig(t, path, o)
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	r.log.await(t, "renewer started", 1)
	testwait.Eventually(t, "the renewer of the first enrollment to record itself", func() bool {
		return len(renewerPIDs(t, keyDir)) == 1
	})
	renewer := renewerPIDs(t, keyDir)[0]

	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-2", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-2", OK: true})
	time.Sleep(sameEnrollmentSettles)
	if err := syscall.Kill(renewer, 0); err != nil {
		t.Fatalf("the renewer (pid %d) of the enrollment the shim already renews is gone (%v):\n%s", renewer, err, r.log)
	}
	clock.idle(t)
	if started := r.log.count("renewer started"); started != 1 {
		t.Fatalf("the shim ran %d renewers for the one enrollment, want the one it already had:\n%s", started, r.log)
	}
	r.stop(t)
}

func TestAnEnrollmentWithAnotherIDGetsARenewerOfItsOwn(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, keyDir, _ := agentSecretsConfig(t, path, o)
	clock := newClock()
	r := run(t, cfg, clock)
	peer := stub.accept(t)
	peer.open(t)
	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-1", OK: true})
	r.log.await(t, "renewer started (pid", 1)
	testwait.Eventually(t, "the renewer of the first enrollment to record itself", func() bool {
		return len(renewerPIDs(t, keyDir)) == 1
	})

	peer.send(t, shimwire.AgentSecretsEnrollment{ID: "req-2", EnrollmentID: "enr-2"})
	peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: "req-2", OK: true})
	r.log.await(t, "for enrollment enr-2", 1)
	if got, err := os.ReadFile(filepath.Join(keyDir, "enrollment")); err != nil || strings.TrimSpace(string(got)) != "enr-2" {
		t.Fatalf("enrollment file %q (%v), want the enrollment that came second", got, err)
	}
	gone := renewerPIDs(t, keyDir)[0]
	testwait.Eventually(t, "the renewer of the enrollment that is no longer this pod's to be gone", func() bool {
		return syscall.Kill(gone, 0) != nil
	})
	clock.idle(t)
	if started, first := r.log.count("renewer started"), r.log.count("for enrollment enr-1"); started != 2 || first != 1 {
		t.Fatalf("the shim ran %d renewers, %d of them for the enrollment that is no longer the pod's; want one for each enrollment:\n%s", started, first, r.log)
	}
	r.stop(t)
}

func TestTransientRenewerExitRestarts(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestATokenRequestIsAnsweredWithTheTokenTheMountHoldsNow(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, _, _ := agentSecretsConfig(t, path, o)
	if err := execfile.Write(cfg.AgentSecrets.Binary, []byte("#!/bin/sh\necho 'keygen: disk full' >&2; exit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := run(t, cfg, newClock())
	r.awaitExit(t)
	if r.code != 1 || !strings.Contains(r.err(), "agent-secrets keygen") || !strings.Contains(r.err(), "disk full") {
		t.Fatalf("exit %d, err %q; want 1 naming keygen and its stderr", r.code, r.err())
	}
	_ = stub.ln.(*net.UnixListener).SetDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := stub.ln.Accept(); err == nil {
		t.Fatal("the shim dialled before keygen succeeded")
	}
}
