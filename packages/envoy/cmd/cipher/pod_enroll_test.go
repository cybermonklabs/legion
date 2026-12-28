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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestEnrollPodWaitsForALostKeysLeaseOnlyWhenItMadeTheKeyAndForAnHourAtMost(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv in its rows).
	const login, enrolment, newID = "/v1/launcher-credentials/token", "/v1/enrollments", "enrollment-of-the-new-key"
	start := time.Date(2026, time.December, 28, 5, 8, 38, 0, time.UTC)
	token := fakePodToken(t, testPodAccount, testPodUID)
	type answer struct {
		status     int
		code       string
		retryAfter string
	}
	held := answer{http.StatusConflict, "ALREADY_ENROLLED", ""}
	serveSlot := func(t *testing.T, now func() time.Time, answers func(n int) answer) func() (logins, enrolments []time.Time) {
		var mu sync.Mutex
		var logged, enrolled []time.Time
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case login:
				logged = append(logged, now())
				_ = json.NewEncoder(w).Encode(map[string]any{"credential_id": "credential-for-the-pod", "expires_at": now().Add(time.Hour)})
			case enrolment:
				enrolled = append(enrolled, now())
				a := answers(len(enrolled))
				if a.status == http.StatusCreated {
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": newID, "lease_expires_at": now().Add(15 * time.Minute)})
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
		return func() ([]time.Time, []time.Time) {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(logged), slices.Clone(enrolled)
		}
	}
	minutes := func(n int) []time.Duration { return slices.Repeat([]time.Duration{time.Minute}, n) }

	t.Run("an emptied directory waits an hour at most", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, fake.Now, func(int) answer { return held })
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
		if len(logins) != 2 || logins[1].Sub(logins[0]) != 58*time.Minute {
			t.Fatalf("the run logged in at %v, want twice: at its start, and 58 minutes on, when its credential of an hour had two minutes left", logins)
		}
		lines := strings.Split(strings.TrimSpace(stderr), "\n")
		if len(lines) != 2 {
			t.Fatalf("stderr %q, want two lines: one when the run starts to wait and one when it stops", stderr)
		}
		for _, words := range []string{"pod uid " + testPodUID, "made a new key", "HTTP 409 ALREADY_ENROLLED", "asks again every 1m0s", "for at most 1h0m0s from its start"} {
			if !strings.Contains(lines[0], words) {
				t.Errorf("the first line %q does not say %q", lines[0], words)
			}
		}
		for _, words := range []string{"could not enrol", "stayed live through every ask of the 1h0m0s", "HTTP 409 ALREADY_ENROLLED"} {
			if !strings.Contains(lines[1], words) {
				t.Errorf("the last line %q does not say %q", lines[1], words)
			}
		}
		if recorded, err := readTrimmed(filepath.Join(out, enrollmentErrorFile)); err != nil || recorded != lines[1] {
			t.Fatalf("%s holds %q (%v), want the last line", enrollmentErrorFile, recorded, err)
		}
	})

	t.Run("a rate limit while it waits is waited out", func(t *testing.T) {
		fake := clocktest.New(start)
		asked := serveSlot(t, fake.Now, func(n int) answer {
			switch {
			case n <= 3:
				return held
			case n == 4:
				return answer{http.StatusTooManyRequests, "RATE_LIMITED", "30"}
			}
			return answer{status: http.StatusCreated}
		})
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
		if exists(filepath.Join(out, enrollmentErrorFile)) {
			t.Fatalf("%s is left in the key directory; want it gone once the run enrolled", enrollmentErrorFile)
		}
	})

	t.Run("a stale enrollment beside no key waits", func(t *testing.T) {
		fake := clocktest.New(start)
		serveSlot(t, fake.Now, func(n int) answer {
			if n == 1 {
				return held
			}
			return answer{status: http.StatusCreated}
		})
		out := t.TempDir()
		if err := writeFileAtomic(filepath.Join(out, enrollmentFile), []byte("enrollment-of-the-lost-key\n")); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr, waits := enrolPodOnFakeClock(t, fake, writePodToken(t, token), out)
		if code != 0 || !slices.Equal(waits, minutes(1)) {
			t.Fatalf("enroll --pod over a directory holding an enrollment and no key = exit %d after waits %v, stdout %q, stderr %q; want one wait, then the new enrollment", code, waits, stdout, stderr)
		}
		if id, err := readTrimmed(filepath.Join(out, enrollmentFile)); err != nil || id != newID {
			t.Fatalf("the enrollment file = %q (%v), want %s in place of the lost key's", id, err, newID)
		}
	})

	for _, row := range []struct {
		name       string
		enrollment bool
	}{
		{"a directory that held its key and its enrollment does not wait", true},
		{"a directory that held its key alone does not wait", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(start)
			asked := serveSlot(t, fake.Now, func(int) answer { return held })
			out := t.TempDir()
			if _, err := enrollSessionKey(out); err != nil {
				t.Fatal(err)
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
			if !strings.Contains(stderr, "could not enrol: HTTP 409 ALREADY_ENROLLED") || strings.Contains(stderr, "made a new key") {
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
	ctx, cancel := context.WithCancel(context.Background())
	run := &podRun{fake: fake, done: make(chan struct{})}
	go func() {
		defer close(run.done)
		run.code = enrolPod(ctx, fake, service, tokenFile, out, podProjects{}, brokerBaseURL(), "agent-secrets enroll", &run.stdout, &run.stderr)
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
