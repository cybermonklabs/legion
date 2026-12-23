package shim_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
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
  github-session)
    [ "$2" = --runtime-dir ] && [ "$4" = --profile ] && [ "$5" = GITHUB_SESSION ] &&
      [ "$6" = --ready-fd ] && [ "$7" = 3 ] && [ "$#" = 7 ] || exit 64
    [ "$(cat "$AGENT_SECRETS_KEY_DIR/enrollment")" = enr-github ] || exit 65
    [ -z "$OMP_SESSION_ID$ENVOY_SESSION_ID$CLAUDE_CODE_SESSION_ID$CODEX_THREAD_ID$AGENT_SECRETS_HELPER_SOCK" ] || exit 66
    umask 077
    attempt=$(cat "$AGENT_SECRETS_KEY_DIR/broker-step") || exit 67
    if [ "$attempt" = unconfigured ]; then
      printf 'unconfigured\n' >&3
      exit 0
    fi
    printf 'version: "1"\nhttp_unix_socket: "%s/github.sock"\n' "$3" >"$3/config.yml"
    printf 'github.com:\n    user: x-access-token\n    oauth_token: github-session-%s\n' "$attempt" >"$3/hosts.yml"
    printf 'started\n' >>"$AGENT_SECRETS_KEY_DIR/github.log"
    printf 'ready\n' >&3
    exec 3>&-
    cat >/dev/null
    rm -f "$3/config.yml" "$3/hosts.yml"
    printf 'closed\n' >>"$AGENT_SECRETS_KEY_DIR/github.log" ;;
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
	var capabilities struct {
		GitHubRoleStep bool `json:"githubRoleStep"`
	}
	if err := json.Unmarshal(peer.last, &capabilities); err != nil {
		t.Fatalf("decode Hello capabilities: %v", err)
	}
	if !capabilities.GitHubRoleStep {
		t.Fatal("the pod shim's Hello did not advertise githubRoleStep")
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
}

func TestTmuxShimRefusesMissingLaunchKeyDespiteInheritedCredentials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	launch := filepath.Join(dir, "launch")
	payload, err := json.Marshal(shimwire.TmuxGitHubLaunch{
		EnrollmentID: "recorded-launch", BrokerURL: "https://broker.example", Binary: "/bin/false",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launch, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := shim.Run(t.Context(), shim.Config{
		GitHubLaunchFile: launch, Network: "unix", Address: filepath.Join(dir, "does-not-exist"),
		Env: []string{"LEGION_ROLE=tester", "GH_TOKEN=!",
			"AGENT_SECRETS_KEY_DIR=/machine-authority", "AGENT_SECRETS_HELPER_SOCK=/machine-helper"},
	})
	if status != 1 || err == nil || !strings.Contains(err.Error(), "GitHub launch file") {
		t.Fatalf("shim without launch key = %d, %v", status, err)
	}
}

func TestEnrolledWorkerStartsAndStopsGitHubForAuthorizedSteps(t *testing.T) {
	path := socketPath(t)
	stub := listen(t, path)
	o := newOMP(t)
	cfg, keyDir, _ := agentSecretsConfig(t, path, o)
	cfg.Env = append(cfg.Env,
		"LEGION_ROLE=implementer",
		"GH_CONFIG_DIR="+keyDir, "GH_TOKEN=!",
		"GITHUB_TOKEN=!", "GH_ENTERPRISE_TOKEN=!",
		"OMP_SESSION_ID=not-this-session", "AGENT_SECRETS_HELPER_SOCK=/not-this-session",
		"GITHUB_ENTERPRISE_TOKEN=!", "GH_HOST=operator.example",
	)
	observed := filepath.Join(keyDir, "child-env")
	cfg.Env = append(cfg.Env, "TEST_CHILD_ENV="+observed)
	cfg.Argv = append([]string{"/bin/sh", "-c", `
printf '%s\n' "$GH_CONFIG_DIR" "$GH_TOKEN$GITHUB_TOKEN$GH_ENTERPRISE_TOKEN$GITHUB_ENTERPRISE_TOKEN" "$GH_HOST" >"$TEST_CHILD_ENV"
exec "$@"
`, "child"}, cfg.Argv...)
	r := run(t, cfg, newClock())
	peer := stub.accept(t)
	peer.open(t)

	// A fresh session registers from this already-running child before it can be enrolled.
	// Until enrollment it must have an unreachable socket, not the operator's config/auth.
	raw, err := os.ReadFile(observed)
	if err != nil {
		t.Fatal(err)
	}
	pairs := strings.Split(string(raw), "\n")
	if len(pairs) != 4 || !filepath.IsAbs(pairs[0]) || pairs[0] == keyDir || pairs[1] != "" || (pairs[2] != "" && pairs[2] != "github.com") {
		t.Fatal("worker started with inherited GitHub configuration, host or token")
	}
	workerDir := pairs[0]
	config, err := os.ReadFile(filepath.Join(workerDir, "config.yml"))
	if err != nil || !strings.Contains(string(config), "http_unix_socket:") {
		t.Fatalf("before enrollment: worker has no socket configuration: %v", err)
	}
	if info, err := os.Stat(filepath.Join(workerDir, "relay")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the transport directory is not mode 0700: %v, %v", info, err)
	}
	hostsPath := filepath.Join(workerDir, "hosts.yml")
	sessionLog := filepath.Join(keyDir, "github.log")
	if _, err := os.Stat(sessionLog); !os.IsNotExist(err) {
		t.Fatalf("transport ran before enrollment: %v", err)
	}
	for _, id := range []string{"first", "reconnect"} {
		peer.send(t, shimwire.AgentSecretsEnrollment{ID: id, EnrollmentID: "enr-github"})
		peer.expect(t, shimwire.AgentSecretsEnrollmentResult{ID: id, OK: true})
	}
	step := func(id, enrollment, name string, active, ok bool) {
		t.Helper()
		peer.sendLine(t, fmt.Sprintf(`{"type":"github-session-step","id":%q,"enrollmentId":%q,"stepId":%q,"active":%t}`, id, enrollment, name, active))
		var result struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			OK   bool   `json:"ok"`
		}
		if err := peer.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		raw, err := peer.r.ReadLine()
		if err != nil {
			t.Fatalf("step %q received no acknowledgement: %v; shim log: %s", id, err, r.log.String())
		}
		if err := json.Unmarshal(raw, &result); err != nil || result.Type != "github-session-step-result" || result.ID != id || result.OK != ok {
			t.Fatalf("step reply = %s (%v), want %q success=%t", raw, err, id, ok)
		}
	}
	wantSentinel := func(name string) {
		t.Helper()
		hosts, err := os.ReadFile(hostsPath)
		if err != nil || !strings.Contains(string(hosts), "oauth_token: github-session-"+name+"\n") {
			t.Fatalf("step %q: worker did not see the expected sentinel: %v", name, err)
		}
	}
	authorize := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(keyDir, "broker-step"), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wantSentinel("unavailable")
	step("not-authorized", "enr-github", "first", true, false)
	wantSentinel("unavailable")
	authorize("first")
	step("wrong-enrollment", "enr-other", "first", true, false)
	wantSentinel("unavailable")
	step("start-first", "enr-github", "first", true, true)
	wantSentinel("first")
	step("repeat-first", "enr-github", "first", true, true)
	step("end-first", "enr-github", "first", false, true)
	wantSentinel("unavailable")
	authorize("next")
	step("start-next", "enr-github", "next", true, true)
	step("delayed-end-first", "enr-github", "first", false, true)
	wantSentinel("next")
	step("end-next", "enr-github", "next", false, true)
	authorize("unconfigured")
	step("start-unconfigured", "enr-github", "unconfigured", true, true)
	wantSentinel("unavailable")
	r.stop(t)
	log, err := os.ReadFile(sessionLog)
	if err != nil || string(log) != "started\nclosed\nstarted\nclosed\n" {
		t.Fatalf("transport lifecycle = %q, %v; want one child and stdin EOF for each step", log, err)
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
