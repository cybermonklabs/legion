//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	clientTestSecret   = "TEST_AUTO_SECRET"
	clientTestValue    = "test-auto-secret-v1"
	clientReleaseBound = 40 * time.Second
	clientCommandBound = 2 * time.Minute
)

func TestAHoldThroughTheRealClients(t *testing.T) {
	cli := cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets", Dir: "../cipher"})
	helper := cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets-helper", Dir: "../cipher-helper"})
	secret := []string{clientTestSecret, "--", "printenv", clientTestSecret}

	t.Run("machine login through the helper", func(t *testing.T) {
		r := newCredentialsRig(t, rigOptions{})
		ada := r.signIn(rigAda)
		r.mintPersonalToken(ada)
		machineFile := filepath.Join(t.TempDir(), "machine.json")
		env := append(clientMachineEnv(t, r), "AGENT_SECRETS_HELPER_SOCK="+testtmp.Socket(t, "helper.sock"))
		cmd := exec.Command(helper, "serve")
		cmd.Env = append(append([]string(nil), env...), "AGENT_SECRETS_OPERATOR_FILE="+r.broker.OperatorFile, "AGENT_SECRETS_MACHINE_FILE="+machineFile)
		proc := cmdtest.Start(t, "agent-secrets-helper", cmd)
		pid := cmd.Process.Pid
		proc.WaitForOutput(t, "agent-secrets-helper listening")

		var credential string
		approveClientCode(t, cli, env, false, "machine login code: ", func(code string) {
			credential = r.approveMachineLogin(ada, code)
		}, "machine", "login")
		keptLogin := func(when string) {
			t.Helper()
			select {
			case <-proc.Exited:
				t.Errorf("%s: helper pid %d exited; want it still running", when, pid)
			default:
			}
			body, err := os.ReadFile(machineFile)
			var login struct {
				CredentialID string `json:"credential_id"`
				RefreshToken string `json:"refresh_token"`
			}
			if err != nil || json.Unmarshal(body, &login) != nil || login.CredentialID != credential || login.RefreshToken == "" {
				t.Errorf("%s: helper pid %d's machine file %s does not hold the approved login (%v)", when, pid, machineFile, err)
			}
			if status := runClient(t, t.Context(), cli, env, "machine", "login-status"); status.err != nil || status.stdout != "issued\n" {
				t.Errorf("%s: helper pid %d does not hold the login from its machine file %s: %s", when, pid, machineFile, status)
			}
		}
		keptLogin("before the hold")
		inSession := func(ctx context.Context, args ...string) clientRun {
			// Register answers before enrollment; wait for the broker to enroll the session.
			return runClient(t, ctx, cli, env, append([]string{"register", "--wait", "5", "--exec", "--", cli}, args...)...)
		}
		if source := inSession(t.Context(), "identity", "--source"); source.err != nil || !strings.HasPrefix(source.firstLine(), "helper: ") {
			t.Fatalf("identity under register: %s; want helper as the source", source)
		}
		useSecret := func(ctx context.Context) clientRun { return inSession(ctx, secret...) }
		if before := useSecret(t.Context()); !before.served() {
			t.Fatalf("before the hold: %s; want the secret", before)
		}

		r.google.RefuseRefreshOf(ada.email)
		holdClientPerson(t, r, ada)
		waitForClient(t, "the hold", func(run clientRun) bool { return !run.served() }, useSecret).expectHeld(t, "MEMBERSHIP_HELD")
		keptLogin("during the hold")

		r.signInAs(ada, ada.subject)
		if waitForClient(t, "release of the helper's machine login", clientRun.served, useSecret).served() {
			if session := lastClientSession(t, r); session.credential != credential {
				t.Errorf("the recovered command used credential %s, want the helper's original %s", session.credential, credential)
			}
		}
		keptLogin("after sign-in to Dispatch")
	})

	t.Run("person's sign-in without a helper", func(t *testing.T) {
		r := newCredentialsRig(t, rigOptions{machineSignIn: true})
		ada := r.signIn(rigAda)
		r.mintPersonalToken(ada)
		// Refuse only the existing Dispatch grant. Google's later device grant stays live.
		r.google.RefuseRefreshOf(ada.email)
		const deviceSecret = "test-device-client-secret"
		r.google.EnableDeviceFlow(r.googleKey, ciphertest.GooglePersonAudience, deviceSecret)
		store := cipherclient.SignInStore{Dir: t.TempDir()}
		metadata := clientMetadataHost(t, r)
		env := append(clientMachineEnv(t, r),
			cipherclient.SignInIssuerVar+"="+r.google.URL(),
			cipherclient.SignInClientIDVar+"="+ciphertest.GooglePersonAudience,
			cipherclient.SignInClientSecretFileVar+"="+writeFile(t, "device-client-secret", deviceSecret),
			cipherclient.SignInDirVar+"="+store.Dir,
			cipherclient.IdentityVar+"="+cipherclient.IdentityMetadata,
			cipherclient.MachineAudienceVar+"="+ciphertest.GoogleMachineAudience,
			"GCE_METADATA_HOST="+metadata)
		t.Cleanup(func() { stopClientRenewers(t, store) })
		approveClientCode(t, cli, env, true, "type the code ", func(code string) {
			r.google.SignInAs(map[string]any{"sub": ada.subject, "email": ada.email, "email_verified": true, "hd": "example.com"})
			if err := r.google.ApproveDeviceCode(code); err != nil {
				t.Fatalf("approve the device code at the fake Google: %v", err)
			}
		}, "login")
		expectSource := func(when string) {
			t.Helper()
			if got := runClient(t, t.Context(), cli, env, "identity", "--source"); got.err != nil || got.firstLine() != "sign-in: "+rigAda {
				t.Errorf("%s: identity --source: %s; want the person's sign-in", when, got)
			}
		}
		signIn := func() cipherclient.SignInRecord {
			t.Helper()
			records, err := store.List()
			if err != nil || len(records) != 1 || records[0].Person != rigAda || records[0].EnrollmentID == "" {
				t.Fatalf("the sign-in store has %d records (%v), want Ada alone with an enrollment", len(records), err)
			}
			return records[0]
		}
		expectSource("after login")
		useSecret := func(ctx context.Context) clientRun { return runClient(t, ctx, cli, env, secret...) }
		if before := useSecret(t.Context()); !before.served() {
			t.Fatalf("before the hold: %s; want the secret", before)
		}
		original := signIn()

		// Wait for the broker's cached answer to expire before forcing a new trade. Otherwise
		// it can re-enroll the session while still using its pre-hold answer.
		holdClientPerson(t, r, ada)
		waitForClient(t, "the hold on the existing session", func(run clientRun) bool { return !run.served() }, useSecret).expectHeld(t, "MEMBERSHIP_HELD")
		lapseClientSignIn(t, r, original)
		waitForClient(t, "the hold on the person's trade", func(run clientRun) bool { return !run.served() }, useSecret).expectHeld(t, "membership_held")
		expectSource("during the hold")

		r.signInAs(ada, ada.subject)
		if waitForClient(t, "release of the person's sign-in", clientRun.served, useSecret).served() {
			resumed, session := signIn(), lastClientSession(t, r)
			wantSubject := "signin:" + rigAda + "|" + ciphertest.GoogleMachineAccount + "#" + original.Thumbprint
			if resumed.Thumbprint != original.Thumbprint || resumed.EnrollmentID == original.EnrollmentID || session.enrollment != resumed.EnrollmentID || session.operator != rigAda || session.subject != wantSubject {
				t.Errorf("the recovered command used %+v; want a new enrollment of Ada's original sign-in, with subject %q", session, wantSubject)
			}
		}
	})
}

func holdClientPerson(t *testing.T, r *credentialsRig, ada *rigPerson) {
	t.Helper()
	setConfirmationAge(t, r.people.pool, ada.email, 2*time.Hour)
	if answer := r.personalTokenGet(ada, "/api/v1/whoami"); answer.status != http.StatusUnauthorized || answer.code != "MEMBERSHIP_HELD" {
		t.Fatalf("force the overdue Dispatch check: %s; want HTTP 401 MEMBERSHIP_HELD", answer)
	}
}

func clientMachineEnv(t *testing.T, r *credentialsRig) []string {
	t.Helper()
	home := t.TempDir()
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_STATE_HOME=" + filepath.Join(home, "state"), "XDG_RUNTIME_DIR=" + home, cipherclient.BrokerURLVar + "=" + r.broker.URL}
}

// A foreground command can leave a detached renewer. Its PID file is only a hint: check that
// the process still belongs to this test's own sign-in store before signaling it.
func stopClientRenewers(t *testing.T, store cipherclient.SignInStore) {
	t.Helper()
	dir := filepath.Join(store.RenewalDir(rigAda), "renewers")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Errorf("read the sign-in renewers: %v", err)
		return
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		proc, err := os.FindProcess(pid)
		if err != nil {
			t.Errorf("find sign-in renewer %d: %v", pid, err)
			continue
		}
		owns := func() bool {
			base := filepath.Join("/proc", entry.Name())
			body, _ := os.ReadFile(filepath.Join(base, "cmdline"))
			args := strings.Split(strings.TrimRight(string(body), "\x00"), "\x00")
			if len(args) != 3 || args[1] != "renew" || args[2] != "--sign-in" {
				return false
			}
			env, _ := os.ReadFile(filepath.Join(base, "environ"))
			return slices.Contains(strings.Split(string(env), "\x00"), cipherclient.SignInDirVar+"="+store.Dir)
		}
		if owns() {
			if err := proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("stop sign-in renewer %d: %v", pid, err)
			}
			testwait.Until(t, fmt.Sprintf("sign-in renewer %d to exit", pid), func() (bool, bool) {
				stopped := !owns()
				return stopped, stopped
			})
		}
		_ = proc.Release()
	}
}

func clientMetadataHost(t *testing.T, r *credentialsRig) string {
	t.Helper()
	now := time.Now()
	token := r.google.Mint(t, r.googleKey, map[string]any{
		"iss": r.google.URL(), "sub": "test-machine", "aud": ciphertest.GoogleMachineAudience,
		"email": ciphertest.GoogleMachineAccount, "email_verified": true,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		if req.Method != http.MethodGet || req.Header.Get("Metadata-Flavor") != "Google" {
			http.Error(w, "expected Google metadata request", http.StatusBadRequest)
			return
		}
		switch req.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			fmt.Fprint(w, ciphertest.GoogleMachineAccount)
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			if req.URL.Query().Get("audience") != ciphertest.GoogleMachineAudience {
				http.Error(w, "unexpected machine audience", http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, token)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

func approveClientCode(t *testing.T, cli string, env []string, codeOnStderr bool, marker string, approve func(string), args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), clientCommandBound)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.Env = env
	var other strings.Builder
	var out io.ReadCloser
	var err error
	if codeOnStderr {
		out, err = cmd.StderrPipe()
		cmd.Stdout = &other
	} else {
		out, err = cmd.StdoutPipe()
		cmd.Stderr = &other
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	var transcript strings.Builder
	approved := false
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		line := lines.Text()
		fmt.Fprintln(&transcript, line)
		_, suffix, found := strings.Cut(line, marker)
		if fields := strings.Fields(suffix); !approved && found && len(fields) > 0 {
			approve(fields[0])
			approved = true
		}
	}
	if err := cmd.Wait(); err != nil || !approved || lines.Err() != nil {
		t.Fatalf("agent-secrets %s: %v (approved=%t, read error=%v); %s%s", strings.Join(args, " "), err, approved, lines.Err(), transcript.String(), other.String())
	}
}

type clientRun struct {
	stdout, stderr string
	err            error
}

func (r clientRun) String() string {
	return fmt.Sprintf("exit %v, stdout %q, stderr %q", r.err, r.stdout, r.stderr)
}
func (r clientRun) served() bool      { return r.err == nil && r.stdout == clientTestValue+"\n" }
func (r clientRun) firstLine() string { first, _, _ := strings.Cut(r.stdout, "\n"); return first }
func (r clientRun) expectHeld(t *testing.T, code string) {
	t.Helper()
	var exited *exec.ExitError
	if !errors.As(r.err, &exited) || !strings.Contains(r.stderr, code) || !strings.Contains(r.stderr, "signs in to Dispatch") ||
		strings.Contains(r.stdout, clientTestValue) || strings.Contains(r.stderr, clientTestValue) {
		t.Errorf("during the hold: %s; want a nonzero exit with %s and the sign-in instruction, without the secret", r, code)
	}
}

func runClient(t *testing.T, parent context.Context, cli string, env []string, args ...string) clientRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, clientCommandBound)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return clientRun{stdout.String(), stderr.String(), err}
}

func waitForClient(t *testing.T, what string, want func(clientRun) bool, attempt func(context.Context) clientRun) clientRun {
	t.Helper()
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), clientReleaseBound)
	defer cancel()
	for {
		last := attempt(ctx)
		if ctx.Err() == nil && want(last) {
			t.Logf("%s took effect in %s", what, time.Since(started).Round(time.Millisecond))
			return last
		}
		select {
		case <-ctx.Done():
			t.Errorf("%s did not take effect within %s: %s", what, clientReleaseBound, last)
			return last
		case <-time.After(time.Second):
		}
	}
}

func lapseClientSignIn(t *testing.T, r *credentialsRig, record cipherclient.SignInRecord) {
	t.Helper()
	pool := r.broker.Store.Pool
	credential, err := pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '2 hours' where key_thumbprint = $1 and revoked_at is null`, record.Thumbprint)
	if err != nil || credential.RowsAffected() != 1 {
		t.Fatalf("lapse the person's launcher credential: %d rows, %v", credential.RowsAffected(), err)
	}
	lease, err := pool.Exec(t.Context(), `update enrollments set lease_expires_at = now() - interval '1 minute' where id = $1::uuid and revoked_at is null`, record.EnrollmentID)
	if err != nil || lease.RowsAffected() != 1 {
		t.Fatalf("lapse the person's session lease: %d rows, %v", lease.RowsAffected(), err)
	}
}

type clientSession struct{ enrollment, credential, operator, subject string }

func lastClientSession(t *testing.T, r *credentialsRig) clientSession {
	t.Helper()
	var s clientSession
	if err := r.broker.Store.Pool.QueryRow(t.Context(), `
		select e.id::text, c.id::text, coalesce(c.operator, ''), coalesce(c.subject, '')
		from requests q join enrollments e on e.id = q.enrollment_id
		join launcher_credentials c on c.id = e.launcher_credential_id
		where q.state = 'granted' order by q.created_at desc limit 1
	`).Scan(&s.enrollment, &s.credential, &s.operator, &s.subject); err != nil {
		t.Fatalf("read the broker session that granted the secret: %v", err)
	}
	return s
}
