// packages/envoy/cmd/cipher/nocredential_linux_test.go
//go:build linux

// A machine session on a helper that holds no launcher credential has no broker identity: a helper
// never logged in, whose login lapsed or was refused, or, in identity mode, whose trade loop has
// not traded or has stopped, enrolls no one until it holds a credential again, so identity sends
// its callers to their other backend, and every command that meets the helper's NO_CREDENTIAL
// answer quotes it in one line. Linux-only for the real helper's pidfd pinning.
package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const notLoggedInNotice = "agent-secrets: this machine's agent-secrets-helper holds no credential at the secrets broker; not an agent session (the helper: no machine credential; run: agent-secrets machine login, and have a human approve it)\n"

// runInSession runs `agent-secrets register --exec -- binary args...` against the helper at sock,
// so the command runs as a freshly registered machine session, and returns its exit code and output.
func runInSession(t *testing.T, binary, sock, broker string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	stdout, stderr, code = runAgentSecrets(t, binary, broker, "", []string{"AGENT_SECRETS_HELPER_SOCK=" + sock}, append([]string{"register", "--exec", "--", binary}, args...)...)
	return code, stdout, stderr
}

// TestIdentityOnAHelperWithoutALauncherCredential: a registered session whose helper was never
// logged in is not an agent session. identity exits 1 with the notice, where a helper still
// enrolling with a credential gets exit 0 (TestIdentityWhileAHelperWithACredentialEnrolls).
func TestIdentityOnAHelperWithoutALauncherCredential(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, broker := realHelper(t)
	code, stdout, stderr := runInSession(t, binary, sock, broker, "identity")
	if code != 1 || stdout != "" || stderr != notLoggedInNotice {
		t.Fatalf("identity in a registered session on a helper with no credential: exit %d, stdout %q, stderr %q; want 1, nothing, %q", code, stdout, stderr, notLoggedInNotice)
	}
}

// TestRegisterWaitReturnsAtOnceWithoutALauncherCredential runs `register --wait N --exec` against
// the real helper while it holds no launcher credential: its enroll loop cannot succeed, so the
// helper answers without holding the launch for the full wait. The launch still execs, warning
// that the machine is not logged in, what the session's secrets calls do until it is, and the
// login command. N outlasts the shared give-up (testwait.UntilGiveUp) by an hour, so a helper that
// held the launch for that wait would not answer while the test waits. The command's answer,
// not an elapsed-time measurement of another process, proves it did not hold the launch.
func TestRegisterWaitReturnsAtOnceWithoutALauncherCredential(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, _ := realHelper(t)
	wait := strconv.Itoa(int((testwait.UntilGiveUp(t) + time.Hour) / time.Second))
	cmd := exec.Command(binary, "register", "--wait", wait, "--exec", "--", "sh", "-c", "echo ran")
	cmd.Env = append(os.Environ(), "AGENT_SECRETS_HELPER_SOCK="+sock, "AGENT_SECRETS_KEY_DIR=")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	var err error
	go func() { err = cmd.Wait(); close(waited) }()
	t.Cleanup(func() {
		select {
		case <-waited:
			return
		default:
		}
		_ = cmd.Process.Kill()
		select {
		case <-waited:
		case <-time.After(testwait.CleanupShare):
			t.Errorf("register --wait %s had not ended %s after it was killed", wait, testwait.CleanupShare)
		}
	})
	testwait.Receive(t, "register --wait "+wait+" with no credential to finish launching its command", waited)
	if err != nil || strings.TrimSpace(stdout.String()) != "ran" {
		t.Fatalf("the command must still run: %q %v (stderr %q)", stdout.String(), err, stderr.String())
	}
	const warning = "agent-secrets register: launching anyway, and this session's agent-secrets calls fail until the helper holds a credential again: this machine's agent-secrets-helper holds no credential at the secrets broker (the helper: no machine credential; run: agent-secrets machine login, and have a human approve it)\n"
	if stderr.String() != warning {
		t.Fatalf("stderr %q, want the no-credential warning %q", stderr.String(), warning)
	}
}

// TestIdentityWhileAHelperWithACredentialEnrolls: once the helper holds a launcher credential, a
// registered session it has not enrolled yet is an agent session (NOT_ENROLLED), and identity
// exits 0 silently. The broker here issues the machine login at its first poll and refuses every
// enrollment, so the session stays unenrolled for the whole test. The helper's wait before that
// poll, the broker's 1 s interval, is on a fake clock the test moves (serveLoginHelper's poll).
func TestIdentityWhileAHelperWithACredentialEnrolls(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/device_authorization", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"device_code": "device-1", "user_code": "ABCD-EFGH", "verification_uri": "https://s", "expires_in": 900, "interval": 1})
	})
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"access_token": "access" + "-1", "token_type": "DPoP", "expires_in": 900, "refresh_token": "refresh" + "-1",
			"credential_id": "cred-1", "credential_expires_at": time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)})
	})
	mux.HandleFunc("POST /v1/enrollments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code":"DATABASE","error":"postgres unreachable"}`))
	})
	broker := httptest.NewServer(mux)
	defer broker.Close()

	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, broker.URL, "ada@example.com", time.Second, nil)
	if _, err := h.srv.Broker.Login(testwait.Context(t), h.srv.Hostname); err != nil {
		t.Fatal(err)
	}
	h.poll(t)
	testwait.Until(t, "the helper to install the issued launcher credential (its login state)", func() (string, bool) {
		return fmt.Sprintf("%+v", h.srv.Broker.LoginStatus()), h.srv.Broker.HasCredential()
	})
	// The session's AGENT_SECRETS_URL is a port this test holds that refuses each dial, not the
	// helper's broker: identity asks the helper alone.
	code, stdout, stderr := runInSession(t, binary, h.sock, "http://"+testport.Refused(t), "identity")
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("identity in a registered, enrolling session on a logged-in helper: exit %d, stdout %q, stderr %q; want 0 and nothing", code, stdout, stderr)
	}
}

// TestCommandsOnAHelperWithoutALauncherCredentialPrintTheNotice: every command that asks the helper
// to sign, for a proof or for a request object, fails with identity's line rather than the
// helper's raw code.
func TestCommandsOnAHelperWithoutALauncherCredentialPrintTheNotice(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, broker := realHelper(t)
	for _, args := range [][]string{
		{"SOME_KEY", "--reason", "test", "--", "true"},
		{"request", "SOME_KEY", "--reason", "test"},
		{"self"},
		{"sign", "--method", "GET", "--url", "https://broker.internal.example/v1/enrollments/self"},
	} {
		code, stdout, stderr := runInSession(t, binary, sock, broker, args...)
		if code != 1 || stdout != "" || stderr != notLoggedInNotice {
			t.Errorf("agent-secrets %s: exit %d, stdout %q, stderr %q; want 1, nothing, %q", strings.Join(args, " "), code, stdout, stderr, notLoggedInNotice)
		}
	}
}

// TestLoginStatusSaysWhyTheHelperDroppedItsCredential: the helper drops its launcher credential
// when the broker refuses it (401 LAUNCHER_INVALID, which the broker answers for a clock step or an
// AGENT_SECRETS_URL mismatch as well as an expired or revoked credential) or when it reaches the
// expiry the broker named, and such a credential must not be reported as a login that merely
// expired unapproved. login-status keeps the word the dotfiles launcher gate matches, "expired",
// and says on stderr the cause the helper names (credential_dropped), in the words of the helper's
// own journal line. A helper from before credential_dropped sets login_refused alone, and only for
// a broker refusal, so that reads as one; with neither, "expired" is a login nobody approved, and
// one whose last polls the broker did not answer says so (login_reason).
func TestLoginStatusSaysWhyTheHelperDroppedItsCredential(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	const unreached = "the broker was unreachable or busy for the last 3 polls"
	for _, tc := range []struct {
		name    string
		refused bool
		dropped string
		reason  string
		want    string
	}{
		{"dropped at its expiry", true, "the launcher credential reached its expiry", "", "the launcher credential reached its expiry; run: agent-secrets machine login, and have a human approve it"},
		{"refused, from a helper before credential_dropped", true, "", "", "the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch); run: agent-secrets machine login, and have a human approve it"},
		{"a login nobody approved", false, "", "", "the most recent machine login expired before anyone approved it; run: agent-secrets machine login, and have a human approve it"},
		{"a login that lapsed while the broker was down", false, "", unreached, "the most recent machine login expired before anyone approved it; " + unreached + "; run: agent-secrets machine login, and have a human approve it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := filepath.Join(shortTempDir(t), "h.sock")
			fakeHelperAt(t, sock, helper.Response{OK: true, LoginState: "expired", LoginReason: tc.reason, LoginRefused: tc.refused, CredentialDropped: tc.dropped})
			stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(),
				[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock}, "machine", "login-status")
			want := "agent-secrets machine login-status: " + tc.want + "\n"
			if exit != 1 || stdout != "expired\n" || stderr != want {
				t.Fatalf("exit %d, stdout %q, stderr %q; want 1, %q, %q", exit, stdout, stderr, "expired\n", want)
			}
		})
	}
}

// TestAHelperInIdentityModeIsQuotedAndNamesNoMachineLogin: a helper in identity mode answers
// NO_CREDENTIAL with the cure of its own mode, its trade loop, and every command that meets the
// answer passes it on whole: identity, a machine or grant command, and register --exec's launch
// warning. None names a machine login, which is not how such a machine gets a credential. A
// machine command whose credential the broker refuses LAUNCHER_INVALID names the same cure, read
// from the helper's sign-launcher answer (machine_identity).
func TestAHelperInIdentityModeIsQuotedAndNamesNoMachineLogin(t *testing.T) {
	t.Parallel()
	const helperSays = "no machine credential; the helper's trade loop is trading this machine's identity for a new credential"
	const none = "this machine's agent-secrets-helper holds no credential at the secrets broker"
	answer := helper.Response{Code: helper.CodeNoCredential, Error: helperSays}
	binary := buildAgentSecrets(t)
	sock, _ := fakeHelperByOp(t, map[string]helper.Response{
		"sign": answer, "sign-launcher": answer,
		"register": {OK: true, State: "enrolling", Code: helper.CodeNoCredential, Error: helperSays},
	})
	env := []string{"AGENT_SECRETS_HELPER_SOCK=" + sock, "AGENT_SECRETS_KEY_DIR=", "HOME=" + t.TempDir(), "XDG_RUNTIME_DIR=" + t.TempDir()}
	// refused is a port this test holds that refuses each dial.
	refused := "http://" + testport.Refused(t)
	for _, tc := range []struct {
		args []string
		exit int
		want string
	}{
		{[]string{"identity"}, 1, "agent-secrets: " + none + "; not an agent session (the helper: " + helperSays + ")\n"},
		{[]string{"machine", "list"}, 1, "agent-secrets machine list: " + none + " (the helper: " + helperSays + ")\n"},
		{[]string{"register", "--wait", "1", "--exec", "--", "true"}, 0,
			"agent-secrets register: launching anyway, and this session's agent-secrets calls fail until the helper holds a credential again: " + none + " (the helper: " + helperSays + ")\n"},
	} {
		stdout, stderr, exit := runAgentSecrets(t, binary, refused, t.TempDir(), env, tc.args...)
		if exit != tc.exit || stdout != "" || stderr != tc.want || strings.Contains(stderr, "machine login") {
			t.Errorf("%v on a helper in identity mode: exit %d, stdout %q, stderr %q; want %d, nothing, %q", tc.args, exit, stdout, stderr, tc.exit, tc.want)
		}
	}

	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"LAUNCHER_INVALID","error":"the launcher credential is not valid"}`))
	}))
	t.Cleanup(broker.Close)
	// The proof is a credential the call carries, so the refusal prints with each run of it
	// redacted (redact.Carried): like a real proof, it shares no word with the broker's words.
	signs, _ := fakeHelperByOp(t, map[string]helper.Response{
		"sign-launcher": {OK: true, Proof: "a.9f3c27e1.b", CredentialID: "credential-1", MachineIdentity: true},
	})
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, t.TempDir(),
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + signs, "AGENT_SECRETS_KEY_DIR=", "HOME=" + t.TempDir()}, "machine", "list")
	want := "agent-secrets machine list: the launcher credential is not valid (LAUNCHER_INVALID); this machine's launcher credential at " + brokerSource(cipheraddr.New(broker.URL)).String() +
		" is expired or revoked; the helper's trade loop is trading this machine's identity for a new credential\n"
	if exit != 1 || stdout != "" || stderr != want {
		t.Fatalf("machine list refused LAUNCHER_INVALID on a helper in identity mode: exit %d, stdout %q, stderr %q; want 1, nothing, %q", exit, stdout, stderr, want)
	}
}
