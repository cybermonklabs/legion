//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEnrolAPodFromItsProjectedToken(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:46).
	token := fakePodToken(t, testPodAccount, testPodUID)
	tokenFile := writePodToken(t, token)
	broker, calls := servePodBroker(t, "enrollment-of-the-pod")
	out := t.TempDir()
	t.Setenv("AGENT_SECRETS_URL", broker.URL)
	t.Setenv("AGENT_SECRETS_KEY_DIR", out)

	var stdout, stderr bytes.Buffer
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile}, &stdout, &stderr); code != 0 {
		t.Fatalf("enroll --pod: exit %d, stderr %q", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "enrollment-of-the-pod" {
		t.Fatalf("stdout = %q, want the enrollment id alone", stdout.String())
	}
	for _, want := range []string{"keep this lease alive with: AGENT_SECRETS_KEY_DIR=", "agent-secrets renew --pod-token-file "} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr %q does not name the next command's %q", stderr.String(), want)
		}
	}
	if strings.Contains(stderr.String(), token) {
		t.Fatal("the pod's token reached stderr")
	}
	got := calls()
	if len(got) != 2 || got[0].path != "/v1/launcher-credentials/token" || got[1].path != "/v1/enrollments" {
		t.Fatalf("broker calls = %+v, want the token login then the enrollment", got)
	}
	if got[0].body["token"] != token {
		t.Fatalf("token login sent %q, want the projected token", got[0].body["token"])
	}
	login, err := record.VerifyRequestObject(got[0].body["request"], broker.URL, time.Minute, time.Now())
	if err != nil {
		t.Fatalf("record.VerifyRequestObject(the pod's login request): %v", err)
	}
	if len(login.Details) != 1 || login.Details[0].Type != "launcher_credential" {
		t.Fatalf("login request details = %+v, want exactly one launcher_credential detail", login.Details)
	}
	if login.Details[0].Service != testPodService {
		t.Fatalf("login request service = %q, want --service's %q", login.Details[0].Service, testPodService)
	}
	if login.Details[0].Identifier != testPodUID {
		t.Fatalf("login request identifier = %q, want the pod UID %q", login.Details[0].Identifier, testPodUID)
	}
	enrol := got[1]
	if enrol.proof == "" {
		t.Fatal("the enrollment carried no Proof header")
	}
	if enrol.body["kind"] != "pod" {
		t.Fatalf("enrollment kind = %q, want pod", enrol.body["kind"])
	}
	if enrol.body["runtime_id"] != testPodUID {
		t.Fatalf("runtime_id = %q, want the pod UID the token names, %q", enrol.body["runtime_id"], testPodUID)
	}
	if enrol.body["pod_token"] != token {
		t.Fatalf("enrollment pod_token = %q, want the projected token", enrol.body["pod_token"])
	}
	sessionKey, err := loadKey(filepath.Join(out, keyFile), outKeyFile)
	if err != nil {
		t.Fatalf("read the session key the run wrote: %v", err)
	}
	sessionThumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if enrol.body["thumbprint"] != sessionThumbprint {
		t.Fatalf("enrollment thumbprint = %q, want key.pem's %q", enrol.body["thumbprint"], sessionThumbprint)
	}
	verifier := &proof.Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
			return proof.Enrollment{Thumbprint: sessionThumbprint}, id == "enrollment-of-the-pod", nil
		},
		LookupLauncher: func(_ context.Context, id string) (string, bool, error) {
			return login.Thumbprint, id == "credential-for-the-pod", nil
		},
		Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil },
	}
	subject, err := verifier.Verify(context.Background(), enrol.proof, http.MethodPost, broker.URL+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatalf("verify the enrollment's launcher proof: %v", err)
	}
	if subject.LauncherID != "credential-for-the-pod" {
		t.Fatalf("the enrollment's proof names launcher %q, want the credential the login issued", subject.LauncherID)
	}

	keyPath := filepath.Join(out, keyFile)
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key.pem: %v", err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key.pem mode = %v, want 0600", info.Mode().Perm())
	}
	if id, err := readTrimmed(filepath.Join(out, enrollmentFile)); err != nil || id != "enrollment-of-the-pod" {
		t.Fatalf("enrollment file = %q (%v), want the enrollment id", id, err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("second enroll --pod: exit %d, stderr %q", code, stderr.String())
	}
	again, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(keyPEM, again) {
		t.Fatal("re-running enroll --pod wrote a new key.pem, so the live enrollment of the first key would be lost")
	}
	if got := strings.TrimSpace(stdout.String()); got != "enrollment-of-the-pod" {
		t.Fatalf("second run stdout = %q, want the same enrollment id alone", stdout.String())
	}
	after := calls()
	if len(after) != 5 {
		t.Fatalf("broker calls after the second run = %d, want 5 (login, enrollment, renewal)", len(after))
	}
	if tp := after[3].body["thumbprint"]; tp != enrol.body["thumbprint"] {
		t.Fatalf("second enrollment thumbprint = %q, want the first key's %q", tp, enrol.body["thumbprint"])
	}
	renew := after[4]
	if renew.path != "/v1/enrollments/enrollment-of-the-pod/renew" {
		t.Fatalf("the second run's last call was %q, want the renewal of the enrollment it already holds", renew.path)
	}
	if renew.body["pod_token"] != token {
		t.Fatalf("renewal pod_token = %q, want the projected token", renew.body["pod_token"])
	}
	renewal, err := verifier.Verify(context.Background(), renew.proof, http.MethodPost, broker.URL+"/v1/enrollments/enrollment-of-the-pod/renew", time.Now())
	if err != nil {
		t.Fatalf("verify the renewal's session proof: %v", err)
	}
	if renewal.EnrollmentID != "enrollment-of-the-pod" {
		t.Fatalf("the renewal's proof names enrollment %q, want the one it holds", renewal.EnrollmentID)
	}
}

func TestAPodWithNoServiceLogsInAsAPersonsPod(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv below).
	tokenFile := writePodToken(t, fakePodToken(t, testPodAccount, testPodUID))
	broker, calls := servePodBroker(t, "enrollment-of-the-person-pod")
	t.Setenv("AGENT_SECRETS_URL", broker.URL)
	t.Setenv("AGENT_SECRETS_KEY_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := cmdEnroll([]string{"--pod", "--pod-token-file", tokenFile}, &stdout, &stderr); code != 0 {
		t.Fatalf("enroll --pod with no --service: exit %d, stderr %q", code, stderr.String())
	}
	got := calls()
	if len(got) != 2 || got[0].path != "/v1/launcher-credentials/token" {
		t.Fatalf("broker calls = %+v, want the token login then the enrollment", got)
	}
	login, err := record.VerifyRequestObject(got[0].body["request"], broker.URL, time.Minute, time.Now())
	if err != nil {
		t.Fatalf("record.VerifyRequestObject(the pod's login request): %v", err)
	}
	if len(login.Details) != 1 || login.Details[0].Service != podperson.LoginService {
		t.Fatalf("login request details = %+v, want one launcher_credential detail of the service %q", login.Details, podperson.LoginService)
	}
}

func TestPodUsageRefusals(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:220).
	tokenFile := writePodToken(t, fakePodToken(t, testPodAccount, testPodUID))
	broker, calls := servePodBroker(t, "never-reached")
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"no mode at all", nil, nil, "--pod"},
		{"no mode at all names the helper", nil, nil, "--helper is required"},
		{"--pod with --helper", []string{"--pod", "--helper", "--service", testPodService}, nil, "mutually exclusive"},
		{"--pod with no token file", []string{"--pod", "--service", testPodService, "--pod-token-file", ""}, nil, "--pod-token-file"},
		{"--pod with no key dir", []string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile}, map[string]string{"AGENT_SECRETS_KEY_DIR": ""}, "--out"},
		{"--pod with no broker URL", []string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile}, map[string]string{"AGENT_SECRETS_URL": ""}, brokerURLVar},
		{"--pod with --runtime-id", []string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--runtime-id", "pod-1"}, nil, "--runtime-id is --helper's"},
		{"--pod with --thumbprint", []string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--thumbprint", "tp"}, nil, "--thumbprint is --helper's"},
		{"--pod with --session-id", []string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--session-id", "s-1"}, nil, "--session-id is --helper's"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGENT_SECRETS_URL", broker.URL)
			t.Setenv("AGENT_SECRETS_KEY_DIR", t.TempDir())
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var stdout, stderr bytes.Buffer
			if code := cmdEnroll(tc.args, &stdout, &stderr); code != exitUsageError {
				t.Fatalf("exit %d, want %d (stderr %q)", code, exitUsageError, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("stderr %q does not name %q", stderr.String(), tc.want)
			}
		})
	}
	if n := len(calls()); n != 0 {
		t.Fatalf("the broker was asked %d times, want none: a usage refusal calls nothing", n)
	}
}

func TestAPodTokenFileThatCannotBeReadIsNamed(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:249).
	missing := filepath.Join(t.TempDir(), "absent")
	blank := writePodToken(t, "")
	for name, path := range map[string]string{"a missing file": missing, "an empty file": blank} {
		t.Run(name, func(t *testing.T) {
			broker, calls := servePodBroker(t, "never-reached")
			t.Setenv("AGENT_SECRETS_URL", broker.URL)
			var stdout, stderr bytes.Buffer
			code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", path, "--out", t.TempDir()}, &stdout, &stderr)
			if code != 1 {
				t.Fatalf("exit %d, want 1 (stderr %q)", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "--pod-token-file") || strings.Contains(stderr.String(), path) {
				t.Fatalf("stderr %q does not name the token file by --pod-token-file alone, without its path %q", stderr.String(), path)
			}
			if n := len(calls()); n != 0 {
				t.Fatalf("the broker was asked %d times, want none", n)
			}
		})
	}
}

func TestAPodTokenBoundToNoPodIsNamed(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:273).
	tokenFile := writePodToken(t, fakePodToken(t, testPodAccount, ""))
	broker, calls := servePodBroker(t, "never-reached")
	t.Setenv("AGENT_SECRETS_URL", broker.URL)
	var stdout, stderr bytes.Buffer
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", t.TempDir()}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, stderr.String())
	}
	for _, want := range []string{"bound to no pod", "kubernetes.io.pod.uid", "kubectl create token"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr %q does not say %q", stderr.String(), want)
		}
	}
	if n := len(calls()); n != 0 {
		t.Fatalf("the broker was asked %d times, want none", n)
	}
}

func TestNotAJWTInThePodTokenFileIsNamed(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:294).
	tokenFile := writePodToken(t, "not-a-jwt")
	broker, calls := servePodBroker(t, "never-reached")
	t.Setenv("AGENT_SECRETS_URL", broker.URL)
	var stdout, stderr bytes.Buffer
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", t.TempDir()}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "is not a JWT") {
		t.Fatalf("stderr %q does not say the token is not a JWT", stderr.String())
	}
	if n := len(calls()); n != 0 {
		t.Fatalf("the broker was asked %d times, want none", n)
	}
}

func TestARefusedPodLoginExitsAndNamesTheIdentity(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:324).
	token := fakePodToken(t, testPodAccount, testPodUID)
	tokenFile := writePodToken(t, token)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code": "ACCOUNT_NOT_LISTED", "error": "this ServiceAccount logs in as no service",
		})
	}))
	defer broker.Close()
	t.Setenv("AGENT_SECRETS_URL", broker.URL)
	var stdout, stderr bytes.Buffer
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", t.TempDir()}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, stderr.String())
	}
	for _, want := range []string{testPodAccount, testPodUID, "HTTP 403", "ACCOUNT_NOT_LISTED", "could not log in"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr %q does not name %q", stderr.String(), want)
		}
	}
	if strings.Contains(stderr.String(), token) {
		t.Fatal("the refusal printed the pod's token")
	}
}

func TestARefusedPodLoginBesideAnAddressThatIsNotCleanPrintsItsStatusAlone(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:357).
	token := fakePodToken(t, testPodAccount, testPodUID)
	tokenFile := writePodToken(t, token)
	var words string
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "ACCOUNT_NOT_LISTED", "error": words})
	}))
	defer broker.Close()
	credentialed := strings.Replace(broker.URL, "://", "://demouser7q:demopass9z-not-a-secret@", 1)
	words = "the login names " + credentialed + ", which lists no service"
	t.Setenv("AGENT_SECRETS_URL", credentialed)
	var stdout, stderr bytes.Buffer
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", t.TempDir()}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, stderr.String())
	}
	for _, want := range []string{testPodAccount, testPodUID, "HTTP 403", "could not log in"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q does not name %q", stderr.String(), want)
		}
	}
	for _, withheld := range []string{"demouser7q", "demopass9z-not-a-secret", "ACCOUNT_NOT_LISTED", "lists no service"} {
		if strings.Contains(stderr.String(), withheld) {
			t.Errorf("stderr %q names %q, which the answerer wrote", stderr.String(), withheld)
		}
	}
}

func TestARefusedEnrolmentLeavesTheRefusalBesideTheKey(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:408).
	token := fakePodToken(t, testPodAccount, testPodUID)
	tokenFile := writePodToken(t, token)
	out := t.TempDir()
	refuse := true
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/launcher-credentials/token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"credential_id": "credential-for-the-pod", "expires_at": time.Now().Add(time.Hour),
			})
			return
		}
		if refuse {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code": "POD_SELF_ENROLL_ONLY", "error": "this machine login enrols its own pod alone",
			})
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"enrollment_id": "enrollment-of-the-pod", "lease_expires_at": time.Now().Add(time.Hour), "slot": nil,
		})
	}))
	defer broker.Close()
	t.Setenv("AGENT_SECRETS_URL", broker.URL)
	t.Setenv("AGENT_SECRETS_KEY_DIR", out)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", "")

	var stdout, stderr bytes.Buffer
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", out}, &stdout, &stderr); code != 1 {
		t.Fatalf("the refused enrolment = exit %d, want 1 (stderr %q)", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(out, keyFile)); err != nil {
		t.Fatalf("the key after a refused enrolment: %v; it is kept on purpose", err)
	}
	recorded, err := readTrimmed(filepath.Join(out, enrollmentErrorFile))
	if err != nil {
		t.Fatalf("read %s after a refused enrolment: %v", enrollmentErrorFile, err)
	}
	for _, want := range []string{"POD_SELF_ENROLL_ONLY", "HTTP 403", testPodUID} {
		if !strings.Contains(recorded, want) {
			t.Fatalf("%s holds %q, which does not name %q", enrollmentErrorFile, recorded, want)
		}
	}
	if strings.Contains(recorded, token) {
		t.Fatalf("%s holds the pod's token", enrollmentErrorFile)
	}

	if _, _, err := buildSigner(io.Discard); err == nil ||
		!strings.Contains(err.Error(), enrollmentErrorFile) || !strings.Contains(err.Error(), "POD_SELF_ENROLL_ONLY") {
		t.Fatalf("a later call after a refused enrolment = %v; want it to name %s and what the broker said", err, enrollmentErrorFile)
	}

	refuse = false
	stdout.Reset()
	stderr.Reset()
	if code := cmdEnroll([]string{"--pod", "--service", testPodService, "--pod-token-file", tokenFile, "--out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("the run that succeeds = exit %d, stderr %q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(out, enrollmentErrorFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s after a run that succeeded: %v; want it gone", enrollmentErrorFile, err)
	}
	if _, _, err := buildSigner(io.Discard); err != nil {
		t.Fatalf("a later call after the run that succeeded: %v", err)
	}
}

func TestTwoRunsOnOneDirectoryTakeTurns(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at pod_enroll_test.go:463).
	tokenFile := writePodToken(t, fakePodToken(t, testPodAccount, testPodUID))
	broker, calls := servePodBroker(t, "enrollment-of-the-pod")
	out := filepath.Join(t.TempDir(), "keys")
	t.Setenv("AGENT_SECRETS_URL", broker.URL)

	const runs = 4
	codes := make([]int, runs)
	outs := make([]strings.Builder, runs)
	errs := make([]strings.Builder, runs)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for i := range runs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			codes[i] = cmdEnrollPod(testPodService, tokenFile, out, podProjects{}, &outs[i], &errs[i])
		}()
	}
	close(start)
	wait.Wait()

	for i := range runs {
		if codes[i] != 0 {
			t.Fatalf("run %d = exit %d, stderr %q; every run on one directory must succeed in its turn", i, codes[i], errs[i].String())
		}
		if got := strings.TrimSpace(outs[i].String()); got != "enrollment-of-the-pod" {
			t.Fatalf("run %d printed %q, want the one enrollment id", i, got)
		}
	}
	if id, err := readTrimmed(filepath.Join(out, enrollmentFile)); err != nil || id != "enrollment-of-the-pod" {
		t.Fatalf("the enrollment file = %q (%v), want the one id", id, err)
	}
	thumbprints := map[string]bool{}
	for _, call := range calls() {
		if call.path == "/v1/enrollments" {
			thumbprints[call.body["thumbprint"]] = true
		}
	}
	if len(thumbprints) != 1 {
		t.Fatalf("the runs enrolled %d keys, want one: the lock did not serialize them", len(thumbprints))
	}
}

func TestARunThatFindsTheLockHeldSaysSoThenTakesItsTurn(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv below).
	tokenFile := writePodToken(t, fakePodToken(t, testPodAccount, testPodUID))
	broker, _ := servePodBroker(t, "enrollment-of-the-pod")
	t.Setenv("AGENT_SECRETS_URL", broker.URL)
	out := filepath.Join(t.TempDir(), "keys")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockEnrollDir(filepath.Join(out, enrollLockFile), nil)
	if errors.Is(err, errNoEnrollLock) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	var stdout strings.Builder
	var stderr syncWriter
	exited := make(chan int, 1)
	go func() { exited <- cmdEnrollPod(testPodService, tokenFile, out, podProjects{}, &stdout, &stderr) }()
	for {
		text, changed := stderr.Snapshot()
		if strings.Contains(text, "another enroll --pod holds the enrollment lock") {
			break
		}
		select {
		case code := <-exited:
			unlock()
			t.Fatalf("enroll --pod while another run held the lock = exit %d before the lock was let go, stderr %q; want it to say the lock is held and wait", code, text)
		case <-changed:
		}
	}
	select {
	case code := <-exited:
		t.Fatalf("enroll --pod ended with exit %d while another run still held the lock, stderr %q", code, stderr.String())
	default:
	}
	unlock()
	if code := <-exited; code != 0 || strings.TrimSpace(stdout.String()) != "enrollment-of-the-pod" {
		t.Fatalf("enroll --pod once the lock was let go = exit %d, stdout %q, stderr %q; want it to enrol", code, stdout.String(), stderr.String())
	}
}

func TestLoadPodKeyCapsAFutureMadeTimeAtTheRunsOwnClockReading(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	if _, _, err := makePodKey(out, time.Now().Add(2*time.Hour), nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, _, made, err := loadPodKey(out, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if !made.Equal(now) || !strings.Contains(made.String(), " m=") {
		t.Fatalf("loadPodKey returned %s for a key dated two hours ahead, want the run's own reading %s with its monotonic clock, so a step of the wall clock does not move the run's deadline", made, now)
	}
	if wait, ok := readKeyWait(out); !ok || !wait.Made.Equal(now) {
		t.Fatalf("%s = %+v (read %t), want its made time written back as %s", lostKeyMarker, wait, ok, now.UTC())
	}
}

func TestEnrollPodWaitsOutA503sRetryAfter(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv in its rows).
	const enrollmentID = "enrollment-of-the-pod"
	const login, enrolment, renewal = "/v1/launcher-credentials/token", "/v1/enrollments", "/v1/enrollments/" + enrollmentID + "/renew"
	fixture := unreadablekeysettest.Read(t).JSONRoute
	start := time.Date(2026, time.November, 28, 12, 0, 0, 0, time.UTC)
	token := fakePodToken(t, testPodAccount, testPodUID)
	for _, row := range []struct {
		name     string
		outage   podBrokerOutage
		enrolled bool
		wait     time.Duration
	}{
		{"login", podBrokerOutage{login, fixture.Asking("5"), 1}, false, 5 * time.Second},
		{"enrolment", podBrokerOutage{enrolment, fixture.Asking("5"), 1}, false, 5 * time.Second},
		{"renewal", podBrokerOutage{renewal, fixture.Asking("5"), 1}, true, 5 * time.Second},
		{"90 s", podBrokerOutage{login, fixture.Asking("90"), 1}, false, time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(start)
			broker, calls := servePodBroker(t, enrollmentID, podBrokerClock(fake.Now), podBrokerOutages(row.outage))
			t.Setenv("AGENT_SECRETS_URL", broker.URL)
			tokenFile := writePodToken(t, token)
			out := t.TempDir()
			if row.enrolled {
				if code, _, stderr, waits := enrolPodOnFakeClock(t, fake, tokenFile, out); code != 0 || len(waits) != 0 {
					t.Fatalf("the first run = exit %d after waits %v, stderr %q; want it to enrol the key at once", code, waits, stderr)
				}
			}
			earlier := len(calls())
			code, stdout, stderr, waits := enrolPodOnFakeClock(t, fake, tokenFile, out)
			if code != 0 || strings.TrimSpace(stdout) != enrollmentID {
				t.Fatalf("enroll --pod through a 503 asking %s = exit %d, stdout %q, stderr %q; want the enrollment id", row.outage.answer.RetryAfter, code, stdout, stderr)
			}
			if !slices.Equal(waits, []time.Duration{row.wait}) {
				t.Fatalf("the run waited %v on its clock through a 503 asking %s s, want %v", waits, row.outage.answer.RetryAfter, []time.Duration{row.wait})
			}
			var asked []podCall
			for _, call := range calls()[earlier:] {
				if call.path == row.outage.path {
					asked = append(asked, call)
				}
			}
			if len(asked) != 2 {
				t.Fatalf("the run asked %s %d times, want twice: the 503, then once its wait had passed", row.outage.path, len(asked))
			}
			if gap := asked[1].at.Sub(asked[0].at); gap < row.wait {
				t.Fatalf("the run asked %s again %s after the 503 on its clock, want no sooner than %s", row.outage.path, gap, row.wait)
			}
			if asked[1].body["request"] == asked[0].body["request"] && asked[1].proof == asked[0].proof {
				t.Fatalf("the run sent %s again with the first try's signed request object and proof", row.outage.path)
			}
			if id, err := readTrimmed(filepath.Join(out, enrollmentFile)); err != nil || id != enrollmentID {
				t.Fatalf("the enrollment file = %q (%v), want the enrollment id", id, err)
			}
		})
	}
	t.Run("bounded", func(t *testing.T) {
		fake := clocktest.New(start)
		broker, calls := servePodBroker(t, enrollmentID, podBrokerClock(fake.Now),
			podBrokerOutages(podBrokerOutage{login, fixture.Asking("5"), 2}, podBrokerOutage{enrolment, fixture.Asking("5"), 0}))
		t.Setenv("AGENT_SECRETS_URL", broker.URL)
		out := t.TempDir()
		code, stdout, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 1 || stdout != "" {
			t.Fatalf("enroll --pod through a broker answering 503 every time = exit %d, stdout %q, stderr %q; want exit 1 and no enrollment id", code, stdout, stderr)
		}
		tried := fake.Now().Sub(start)
		if tried != podOutageBudget-5*time.Second || len(waits) != 23 {
			t.Fatalf("the run waited %v and ended %s after it began on its clock, want 23 waits of 5 s, ending 5 s short of the %s budget", waits, tried, podOutageBudget)
		}
		logins, enrolments := 0, 0
		for _, call := range calls() {
			switch call.path {
			case login:
				logins++
			case enrolment:
				enrolments++
			}
		}
		if logins != 3 || enrolments != 22 {
			t.Fatalf("the broker was asked %d logins and %d enrolments, want 3 and 22, all in the one budget", logins, enrolments)
		}
		recorded, err := os.ReadFile(filepath.Join(out, enrollmentErrorFile))
		if err != nil {
			t.Fatalf("read %s: %v", enrollmentErrorFile, err)
		}
		if strings.TrimSpace(string(recorded)) != strings.TrimSpace(stderr) {
			t.Fatalf("%s holds %q, want the line stderr printed, %q", enrollmentErrorFile, recorded, stderr)
		}
		for _, words := range []string{
			"could not enrol: the broker could not check the pod's token, because its issuer's discovery document or key set could not be read",
			"HTTP 503 ISSUER_UNAVAILABLE",
			"tried for 1m55s, and the wait of 5s the broker asked for runs past the 2m0s",
		} {
			if !strings.Contains(stderr, words) {
				t.Errorf("stderr %q does not say %q", stderr, words)
			}
		}
		if strings.Contains(strings.ToLower(stderr), "refus") {
			t.Errorf("stderr %q reads as a refusal of the pod, which the broker never made", stderr)
		}
		if exists(filepath.Join(out, enrollmentFile)) {
			t.Fatal("the run wrote an enrollment file though the broker enrolled nothing")
		}
	})
}

func TestEnrollPodWaitsForALostKeysLeaseOnlyForAKeyItMadeAndForAnHourAtMost(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv in its rows).
	const login, enrolment, newID = "/v1/launcher-credentials/token", "/v1/enrollments", "enrollment-of-the-new-key"
	const madeAt, endsAt = "made at 2026-12-28T05:08:38Z", "up to 2026-12-28T06:08:38Z"
	start := time.Date(2026, time.December, 28, 5, 8, 38, 0, time.UTC)
	token := fakePodToken(t, testPodAccount, testPodUID)
	type answer struct {
		status     int
		code       string
		retryAfter string
	}
	held := answer{http.StatusConflict, "ALREADY_ENROLLED", ""}
	type sent struct {
		at         time.Time
		token      string
		thumbprint string
	}
	type slot struct {
		now     func() time.Time
		answers func(n int) answer
		renew   func(*http.Request)
		lost    int
	}
	serveSlot := func(t *testing.T, s slot) func() (logins, enrolments []sent) {
		var mu sync.Mutex
		var logged, enrolled []sent
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Token      string `json:"token"`
				PodToken   string `json:"pod_token"`
				Thumbprint string `json:"thumbprint"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if r.URL.Path == enrolment+"/"+newID+"/renew" && s.renew != nil {
				s.renew(r)
				_ = json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": s.now().Add(15 * time.Minute)})
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case login:
				logged = append(logged, sent{at: s.now(), token: body.Token})
				_ = json.NewEncoder(w).Encode(map[string]any{"credential_id": "credential-for-the-pod", "expires_at": s.now().Add(time.Hour)})
			case enrolment:
				enrolled = append(enrolled, sent{at: s.now(), token: body.PodToken, thumbprint: body.Thumbprint})
				if len(enrolled) == s.lost {
					if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
						_ = conn.Close()
					}
					return
				}
				a := s.answers(len(enrolled))
				if a.status == http.StatusCreated || a.status == http.StatusOK {
					w.WriteHeader(a.status)
					_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": newID, "lease_expires_at": s.now().Add(15 * time.Minute)})
					return
				}
				if a.retryAfter != "" {
					w.Header().Set("Retry-After", a.retryAfter)
				}
				w.WriteHeader(a.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": a.code, "error": "the broker's words for " + a.code})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(broker.Close)
		t.Setenv("AGENT_SECRETS_URL", broker.URL)
		return func() ([]sent, []sent) {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(logged), slices.Clone(enrolled)
		}
	}
	always := func(a answer) func(int) answer { return func(int) answer { return a } }
	heldThenEnrolled := func(heldFor int) func(int) answer {
		return func(n int) answer {
			if n <= heldFor {
				return held
			}
			return answer{status: http.StatusCreated}
		}
	}
	minutes := func(n int) []time.Duration { return slices.Repeat([]time.Duration{time.Minute}, n) }
	saysAll := func(t *testing.T, what, text string, words ...string) {
		t.Helper()
		for _, w := range words {
			if !strings.Contains(text, w) {
				t.Errorf("%s %q does not say %q", what, text, w)
			}
		}
	}
	twoLines := func(t *testing.T, stderr string) []string {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(stderr), "\n")
		if len(lines) != 2 {
			t.Fatalf("stderr %q, want two lines: one when the run starts to wait and one when it stops", stderr)
		}
		return lines
	}

	t.Run("an emptied directory waits an hour at most", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: always(held)})
		out := t.TempDir()
		code, stdout, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 1 || stdout != "" {
			t.Fatalf("enroll --pod while the slot stays live = exit %d, stdout %q, stderr %q; want exit 1 and no enrollment id", code, stdout, stderr)
		}
		if !slices.Equal(waits, minutes(59)) || fake.Now().Sub(start) != 59*time.Minute {
			t.Fatalf("the run waited %v and ended %s after it began on its clock, want 59 waits of a minute: no ask would start within the hour after a 60th", waits, fake.Now().Sub(start))
		}
		logins, enrolments := asked()
		if len(enrolments) != 60 {
			t.Fatalf("the run asked to enrol %d times, want 60: at its start and after each wait", len(enrolments))
		}
		if len(logins) != 2 || logins[1].at.Sub(logins[0].at) != 58*time.Minute {
			t.Fatalf("the run logged in %d times, want twice: at its start, and 58 minutes on, when its credential of an hour had two minutes left", len(logins))
		}
		lines := twoLines(t, stderr)
		saysAll(t, "the first line", lines[0], "pod uid "+testPodUID, madeAt, "HTTP 409 ALREADY_ENROLLED", "asks again every 1m0s until that enrollment's lease ends, "+endsAt+", 1h0m0s after it made the key")
		saysAll(t, "the last line", lines[1], "could not enrol", "stayed live through every ask "+endsAt+", 1h0m0s after enroll --pod made the key", "HTTP 409 ALREADY_ENROLLED")
		if recorded, err := readTrimmed(filepath.Join(out, enrollmentErrorFile)); err != nil || recorded != lines[1] {
			t.Fatalf("%s holds %q (%v), want the last line", enrollmentErrorFile, recorded, err)
		}
	})

	t.Run("a run stopped mid-wait leaves the rest of its hour to the next run", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: always(held)})
		tokenFile := writePodToken(t, token)
		out := t.TempDir()
		first := startEnrolPod(t, fake, testPodService, tokenFile, out)
		until, exited := first.next(t)
		if exited || !until.Equal(start.Add(time.Minute)) {
			t.Fatalf("the first run = exited %t, next wake %s; want it waiting a minute", exited, until)
		}
		if err := os.Remove(tokenFile); err != nil {
			t.Fatal(err)
		}
		fake.Set(until)
		if _, exited := first.next(t); !exited || first.code != 1 || !strings.Contains(first.stderr.String(), "--pod-token-file") {
			t.Fatalf("the first run once its token file was gone = exited %t, exit %d, stderr %q; want exit 1 naming --pod-token-file", exited, first.code, first.stderr.String())
		}
		if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fake.Set(start.Add(30 * time.Minute))
		code, _, stderr, waits := enrolPodOnFakeClock(t, fake, tokenFile, out)
		if code != 1 || !slices.Equal(waits, minutes(29)) || !fake.Now().Equal(start.Add(59*time.Minute)) {
			t.Fatalf("the next run on the directory = exit %d after waits %v, ending at %s, stderr %q; want it to wait out the rest of the first run's hour: 29 waits of a minute, ending at %s",
				code, waits, fake.Now(), stderr, start.Add(59*time.Minute))
		}
		lines := twoLines(t, stderr)
		saysAll(t, "the next run's first line", lines[0], madeAt, endsAt)
		saysAll(t, "the next run's last line", lines[1], "stayed live through every ask "+endsAt)
		if _, enrolments := asked(); len(enrolments) != 31 || enrolments[0].thumbprint != enrolments[30].thumbprint {
			t.Fatalf("the two runs asked to enrol %d times, want 31 with one key: one ask before the first stopped, then 30", len(enrolments))
		}
	})

	t.Run("a key whose hour has passed is asked for once, as any key is", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: func(n int) answer {
			if n == 1 {
				return answer{http.StatusServiceUnavailable, issuerUnavailable, "5"}
			}
			return held
		}})
		out := t.TempDir()
		if _, _, err := makePodKey(out, start.Add(-2*time.Hour), nil); err != nil {
			t.Fatal(err)
		}
		code, _, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 1 || !slices.Equal(waits, []time.Duration{5 * time.Second}) {
			t.Fatalf("enroll --pod with a key made two hours ago = exit %d after waits %v, stderr %q; want exit 1 after only the 503's wait of 5 s, which any run waits out", code, waits, stderr)
		}
		if strings.Contains(stderr, madeAt) || !strings.Contains(stderr, "stayed live through every ask up to 2026-12-28T04:08:38Z") {
			t.Fatalf("stderr %q, want no wait line and the last line naming the hour that ended", stderr)
		}
		if _, enrolments := asked(); len(enrolments) != 2 {
			t.Fatalf("the run asked to enrol %d times, want twice: once, and once more after the 503", len(enrolments))
		}
	})

	t.Run("a key dated after the clock waits an hour from now at most, and so does a run after it", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: always(held)})
		out := t.TempDir()
		if _, _, err := makePodKey(out, start.Add(2*time.Hour), nil); err != nil {
			t.Fatal(err)
		}
		code, _, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 1 || !slices.Equal(waits, minutes(59)) || fake.Now().Sub(start) != 59*time.Minute {
			t.Fatalf("enroll --pod with a key dated two hours ahead = exit %d after %d waits, ending %s after it began, stderr %q; want exit 1 after 59 waits of a minute: the hour counts from the run's clock, not from a time it has not reached",
				code, len(waits), fake.Now().Sub(start), stderr)
		}
		lines := twoLines(t, stderr)
		saysAll(t, "the first line", lines[0], madeAt, endsAt)
		if _, enrolments := asked(); len(enrolments) != 60 {
			t.Fatalf("the run asked to enrol %d times, want 60", len(enrolments))
		}
		if wait, ok := readKeyWait(out); !ok || !wait.Made.Equal(start) {
			t.Fatalf("%s after the run = %+v (read %t), want its made time capped at the run's start, %s, so a later run keeps the same hour", lostKeyMarker, wait, ok, start)
		}
		code, _, stderr, waits = enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 1 || len(waits) != 0 {
			t.Fatalf("the next run on the directory = exit %d after waits %v, stderr %q; want exit 1 with no wait: the hour from the capped made time has under a minute left", code, waits, stderr)
		}
		if _, enrolments := asked(); len(enrolments) != 61 {
			t.Fatalf("the two runs asked to enrol %d times, want 61: the next run asks once", len(enrolments))
		}
	})

	t.Run("a run that resumes an hour with seconds left sends nothing past it", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: func(n int) answer {
			if n == 1 {
				return answer{http.StatusServiceUnavailable, issuerUnavailable, "30"}
			}
			return held
		}})
		out := t.TempDir()
		if _, _, err := makePodKey(out, start.Add(10*time.Second-time.Hour), nil); err != nil {
			t.Fatal(err)
		}
		code, _, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		_, enrolments := asked()
		if code != 1 || len(waits) != 0 || len(enrolments) != 1 {
			t.Fatalf("enroll --pod resuming a wait with 10 s of its hour left, whose first ask the broker answers 503 asking 30 s = exit %d after waits %v and %d asks, stderr %q; want exit 1 with no wait and one ask, as that wait ends past the hour",
				code, waits, len(enrolments), stderr)
		}
		saysAll(t, "stderr", stderr, "HTTP 503 "+issuerUnavailable)
	})

	t.Run("a run naming other projects than the key was made under does not wait, nor does a run after it", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: always(held), lost: 1})
		tokenFile := writePodToken(t, token)
		out := t.TempDir()
		first := startEnrolPodNaming(t, fake, testPodService, tokenFile, out, podProjects{keys: []string{"PRIV"}})
		if _, exited := first.next(t); !exited || first.code != 1 {
			t.Fatalf("enroll --pod whose ask the broker took and whose answer was lost = exited %t, exit %d, stderr %q; want exit 1", exited, first.code, first.stderr.String())
		}
		for _, projects := range [][]string{nil, {"PRIV"}} {
			run := startEnrolPodNaming(t, fake, testPodService, tokenFile, out, podProjects{keys: projects})
			if _, exited := run.next(t); !exited || run.code != 1 || strings.Contains(run.stderr.String(), "made at") || !strings.Contains(run.stderr.String(), "could not enrol: HTTP 409 ALREADY_ENROLLED") {
				t.Fatalf("a run naming %v after a run naming PRIV lost its answer = exited %t, exit %d, stderr %q; want exit 1 at the refusal and no wait: the broker may hold this key under PRIV, and refuses it under other projects",
					projects, exited, run.code, run.stderr.String())
			}
		}
		if _, enrolments := asked(); len(enrolments) != 3 || enrolments[0].thumbprint != enrolments[2].thumbprint {
			t.Fatalf("the runs asked to enrol %d times, want 3 with one key", len(enrolments))
		}
		if exists(filepath.Join(out, lostKeyMarker)) {
			t.Fatalf("%s is still in the key directory, want it removed by the run that named other projects", lostKeyMarker)
		}
	})

	t.Run("a run that makes a key writes enrollment.wait before it removes the lost key's enrollment", func(t *testing.T) {
		fake := clocktest.New(start)
		serveSlot(t, slot{now: fake.Now, answers: always(held)})
		out := t.TempDir()
		t.Setenv("AGENT_SECRETS_KEY_DIR", out)
		if err := os.MkdirAll(filepath.Join(out, enrollmentFile, "kept"), 0o700); err != nil {
			t.Fatal(err)
		}
		code, _, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 1 || len(waits) != 0 || !strings.Contains(stderr, "remove the enrollment of the key that is gone") {
			t.Fatalf("enroll --pod that cannot remove the lost key's enrollment = exit %d after waits %v, stderr %q; want exit 1 saying so", code, waits, stderr)
		}
		if !exists(filepath.Join(out, lostKeyMarker)) || exists(filepath.Join(out, keyFile)) {
			t.Fatalf("the key directory after that stop: %s there %t, %s there %t; want %s written first and no key.pem",
				lostKeyMarker, exists(filepath.Join(out, lostKeyMarker)), keyFile, exists(filepath.Join(out, keyFile)), lostKeyMarker)
		}
		if err := os.RemoveAll(filepath.Join(out, enrollmentFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := keyDirSource(out).held(); err == nil || !strings.Contains(err.Error(), "enrollment did not finish (an enrollment.wait with no key.pem)") {
			t.Fatalf("a command reading a key directory that holds only %s gets %v; want it stopped, as a run stopped before it wrote key.pem leaves that directory", lostKeyMarker, err)
		}
	})

	t.Run("a rate limit while it waits is waited out", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: func(n int) answer {
			switch {
			case n <= 3:
				return held
			case n == 4:
				return answer{http.StatusTooManyRequests, "RATE_LIMITED", "30"}
			}
			return answer{status: http.StatusCreated}
		}})
		out := t.TempDir()
		code, stdout, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 0 || strings.TrimSpace(stdout) != newID {
			t.Fatalf("enroll --pod through a 429 asking 30 s while it waits = exit %d, stdout %q, stderr %q; want the new enrollment id", code, stdout, stderr)
		}
		if want := append(minutes(3), 30*time.Second); !slices.Equal(waits, want) {
			t.Fatalf("the run waited %v, want %v: three polls, then the 429's own wait", waits, want)
		}
		if logins, enrolments := asked(); len(logins) != 1 || len(enrolments) != 5 {
			t.Fatalf("the run logged in %d times and asked to enrol %d times, want 1 and 5", len(logins), len(enrolments))
		}
		if id, err := readTrimmed(filepath.Join(out, enrollmentFile)); err != nil || id != newID {
			t.Fatalf("the enrollment file = %q (%v), want %s", id, err, newID)
		}
		for _, left := range []string{enrollmentErrorFile, lostKeyMarker} {
			if exists(filepath.Join(out, left)) {
				t.Fatalf("%s is left in the key directory; want it gone once the run enrolled", left)
			}
		}
	})

	t.Run("a token the kubelet rotates during an outage goes on the retry", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, slot{now: fake.Now, answers: func(n int) answer {
			if n == 1 {
				return answer{http.StatusServiceUnavailable, issuerUnavailable, "5"}
			}
			return answer{status: http.StatusCreated}
		}})
		tokenFile := writePodToken(t, token)
		run := startEnrolPod(t, fake, testPodService, tokenFile, t.TempDir())
		until, exited := run.next(t)
		if exited || until.Sub(fake.Now()) != 5*time.Second {
			t.Fatalf("enroll --pod after a 503 asking 5 s = exited %t, next wake %s; want a wait of 5 s", exited, until)
		}
		rotated := strings.TrimSuffix(token, ".c2ln") + ".cm90YXRlZA"
		if err := os.WriteFile(tokenFile, []byte(rotated+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fake.Set(until)
		if _, exited := run.next(t); !exited || run.code != 0 {
			t.Fatalf("enroll --pod once the outage passed = exited %t, exit %d, stderr %q; want it enrolled", exited, run.code, run.stderr.String())
		}
		logins, enrolments := asked()
		if len(logins) != 1 || len(enrolments) != 2 || enrolments[0].token != token || enrolments[1].token != rotated {
			t.Fatalf("the run logged in %d times and asked to enrol %d times; want 1 and 2, the retry carrying the token the kubelet wrote during the wait", len(logins), len(enrolments))
		}
	})

	for _, row := range []struct {
		name    string
		answers func(int) answer
		code    int
	}{
		{"a login another process replaced is made again", func(n int) answer {
			if n == 1 {
				return answer{http.StatusUnauthorized, "LAUNCHER_INVALID", ""}
			}
			return answer{status: http.StatusCreated}
		}, 0},
		{"a login refused again once made again ends the run", always(answer{http.StatusUnauthorized, "LAUNCHER_INVALID", ""}), 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(start)
			asked := serveSlot(t, slot{now: fake.Now, answers: row.answers})
			code, _, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), t.TempDir())
			if code != row.code || len(waits) != 0 {
				t.Fatalf("enroll --pod = exit %d after waits %v, stderr %q; want exit %d and no wait", code, waits, stderr, row.code)
			}
			logins, enrolments := asked()
			if len(logins) != 2 || len(enrolments) != 2 || enrolments[0].thumbprint != enrolments[1].thumbprint {
				t.Fatalf("the run logged in %d times and asked to enrol %d times, want twice each with one key", len(logins), len(enrolments))
			}
			if row.code == 1 {
				saysAll(t, "stderr", stderr, "could not enrol: HTTP 401 LAUNCHER_INVALID")
			}
		})
	}

	t.Run("a renewal still unanswered when the hour ends is given up", func(t *testing.T) {
		fake := clocktest.New(start)
		serveSlot(t, slot{now: fake.Now, answers: func(n int) answer {
			if n < 3 {
				return held
			}
			fake.Set(start.Add(time.Hour - 200*time.Millisecond))
			return answer{status: http.StatusOK}
		}, renew: func(r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		}})
		began := time.Now()
		code, stdout, stderr, _ := enrolPodOnFakeClock(t, fake, writePodToken(t, token), t.TempDir())
		if took := time.Since(began); code != 1 || stdout != "" || took > 5*time.Second {
			t.Fatalf("enroll --pod whose renewal hangs at the end of the hour = exit %d after %s, stdout %q, stderr %q; want exit 1 once the hour ended, before the renewal's answer 10 s on", code, took, stdout, stderr)
		}
		saysAll(t, "stderr", stderr, "could not renew the lease of the enrollment it already holds")
	})

	t.Run("a stale enrollment beside no key is removed before the new key is written", func(t *testing.T) {
		fake := clocktest.New(start)
		serveSlot(t, slot{now: fake.Now, answers: heldThenEnrolled(1)})
		out := t.TempDir()
		if err := writeFileAtomic(filepath.Join(out, enrollmentFile), []byte("enrollment-of-the-lost-key\n")); err != nil {
			t.Fatal(err)
		}
		run := startEnrolPod(t, fake, testPodService, writePodToken(t, token), out)
		until, exited := run.next(t)
		if exited {
			t.Fatalf("enroll --pod over a directory holding an enrollment and no key = exit %d, stderr %q; want it to wait", run.code, run.stderr.String())
		}
		if exists(filepath.Join(out, enrollmentFile)) {
			t.Fatal("the lost key's enrollment is still in the directory while the run waits; want it removed before the new key was written, so no command pairs the new key with it")
		}
		if _, err := keyDirSource(out).held(); err == nil || !strings.Contains(err.Error(), madeAt) {
			t.Fatalf("a command reading the key directory while the run waits gets %v, want a refusal quoting the wait line", err)
		}
		fake.Set(until)
		if _, exited := run.next(t); !exited || run.code != 0 {
			t.Fatalf("enroll --pod once its slot was free = exited %t, exit %d, stderr %q; want it enrolled", exited, run.code, run.stderr.String())
		}
		if id, err := readTrimmed(filepath.Join(out, enrollmentFile)); err != nil || id != newID {
			t.Fatalf("the enrollment file = %q (%v), want %s", id, err, newID)
		}
	})

	for _, row := range []struct {
		name       string
		enrollment bool
		wait       bool
	}{
		{"a directory that held its key, its enrollment and the wait record of that key does not wait", true, true},
		{"a directory that held a key enroll --pod did not make does not wait", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(start)
			asked := serveSlot(t, slot{now: fake.Now, answers: always(held)})
			out := t.TempDir()
			if _, _, err := makePodKey(out, start, nil); err != nil {
				t.Fatal(err)
			}
			if !row.wait {
				if err := os.Remove(filepath.Join(out, lostKeyMarker)); err != nil {
					t.Fatal(err)
				}
			}
			if row.enrollment {
				if err := writeFileAtomic(filepath.Join(out, enrollmentFile), []byte("enrollment-of-this-key\n")); err != nil {
					t.Fatal(err)
				}
			}
			code, stdout, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
			if code != 1 || stdout != "" || len(waits) != 0 {
				t.Fatalf("enroll --pod with a key it did not make = exit %d after waits %v, stdout %q, stderr %q; want exit 1 at once", code, waits, stdout, stderr)
			}
			if _, enrolments := asked(); len(enrolments) != 1 {
				t.Fatalf("the run asked to enrol %d times, want once", len(enrolments))
			}
			if !strings.Contains(stderr, "could not enrol: HTTP 409 ALREADY_ENROLLED") || strings.Contains(stderr, "made at") {
				t.Fatalf("stderr %q, want the broker's refusal and no wait", stderr)
			}
		})
	}
}

type podRun struct {
	fake   *clocktest.Fake
	done   chan struct{}
	code   int
	stdout bytes.Buffer
	stderr bytes.Buffer
}

func startEnrolPod(t *testing.T, fake *clocktest.Fake, service, tokenFile, out string) *podRun {
	t.Helper()
	return startEnrolPodNaming(t, fake, service, tokenFile, out, podProjects{})
}

func startEnrolPodNaming(t *testing.T, fake *clocktest.Fake, service, tokenFile, out string, projects podProjects) *podRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	run := &podRun{fake: fake, done: make(chan struct{})}
	go func() {
		defer close(run.done)
		run.code = enrolPod(ctx, fake, service, tokenFile, out, projects, brokerBaseURL(), "agent-secrets enroll", &run.stdout, &run.stderr)
	}()
	t.Cleanup(func() {
		cancel()
		<-run.done
	})
	return run
}

func (r *podRun) next(t *testing.T) (until time.Time, exited bool) {
	t.Helper()
	type step struct {
		exited bool
		until  time.Time
	}
	s := testwait.Until(t, "enroll --pod to arm a wait on its clock or to exit", func() (step, bool) {
		select {
		case <-r.done:
			return step{exited: true}, true
		default:
		}
		if armed := r.fake.Armed(); len(armed) > 0 {
			return step{until: armed[0]}, true
		}
		return step{}, false
	})
	return s.until, s.exited
}

func enrolPodOnFakeClock(t *testing.T, fake *clocktest.Fake, tokenFile, out string) (code int, stdout, stderr string, waits []time.Duration) {
	t.Helper()
	run := startEnrolPod(t, fake, testPodService, tokenFile, out)
	for {
		until, exited := run.next(t)
		if exited {
			return run.code, run.stdout.String(), run.stderr.String(), waits
		}
		if len(waits) == 200 {
			t.Fatalf("enroll --pod armed its 201st wait on its clock, until %s; want it ended before then", until)
		}
		waits = append(waits, until.Sub(fake.Now()))
		fake.Set(until)
	}
}
