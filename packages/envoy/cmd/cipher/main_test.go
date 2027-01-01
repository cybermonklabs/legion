package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testEnrollmentID = "enr-fake-1"

func buildAgentSecrets(t *testing.T) string {
	t.Helper()
	return cmdtest.Build(t, "agent-secrets")
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	return testtmp.Dir(t, filepath.Join("agent-secrets", "helper.sock"))
}

type brokerCounters struct {
	createRequest int32
	getRequest    int32
	calls         int32

	mu            sync.Mutex
	lastSessionID string
	pendingPoll   chan struct{}
	noSettings    bool
	settings      *Settings
	released      *string
}

// releaseValue makes POST /v1/grants/grant-granted/values answer value for GRANT_ME in place of
// the default, so a test can release a value of a shape of its own, such as one that ends in a
// line ending.
func (c *brokerCounters) releaseValue(value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.released = &value
}

func (c *brokerCounters) releasedValue() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.released != nil {
		return *c.released
	}
	return "topsecretvalue123"
}

func (c *brokerCounters) sessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSessionID
}

func (c *brokerCounters) holdPendingPolls(gate chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pendingPoll = gate
}

func (c *brokerCounters) hideSettings() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noSettings = true
}

func (c *brokerCounters) serveSettings(settings Settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settings = &settings
}

func (c *brokerCounters) servedSettings() *Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.noSettings:
		return nil
	case c.settings != nil:
		return c.settings
	default:
		return &fakeSettings
	}
}

var fakePending = map[string]struct {
	requestID, recordID, approver string
	page                          bool
	judging, handover             bool
}{
	"PENDING_ME":         {"req-pending", "rec-pending-1", "ada@example.com", true, false, false},
	"PENDING_ANYONE":     {"req-pending-anyone", "rec-pending-anyone", record.AnyoneApprover, true, false, false},
	"PENDING_UNNAMED":    {"req-pending-unnamed", "rec-pending-unnamed", "", true, false, false},
	"PENDING_ME_NO_PAGE": {"req-pending-no-page", "rec-pending-no-page", "ada@example.com", false, false, false},
	"PENDING_JUDGE":      {"req-pending-judge", "rec-pending-judge", "ada@example.com", false, true, false},
	"PENDING_HANDOVER":   {"req-pending-handover", "rec-pending-handover", "ada@example.com", false, true, true},
}

func pendingAnswer(name, base string, request bool) map[string]any {
	p := fakePending[name]
	page, judging := p.page, p.judging
	if p.handover && !request {
		page, judging = true, false
	}
	answer := map[string]any{"state": "pending", "grant_id": nil, "record_id": p.recordID}
	if p.approver != "" {
		answer["approver"] = p.approver
	}
	if page {
		answer["approve_url"] = base + "/approve/" + p.recordID
	}
	if judging {
		answer["judge_deciding"] = true
	}
	if request {
		answer["request_id"] = p.requestID
		answer["secrets"] = []map[string]string{{"name": name, "decision": "approval"}}
	} else {
		answer["decided_at"], answer["decision"] = nil, nil
	}
	return answer
}

const approvedStatusJSON = `{"state":"granted","grant_id":"grant-approved","record_id":"rec-approved","approver":"ada@example.com","decided_at":"2026-10-09T12:00:00Z","decision":{"by":"ada@example.com","at":"2026-10-09T12:00:00Z"}}`

const refusedDetail = "GCLOUD_DEMO: requester-not-listed"

const judgeRefusedText = "the model judge refused this request: the guidance asks for an approved post. This request will not be granted. Tell whoever gave you this work."

func TestAJudgedRefusalIsFinal(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	broker, _ := fakeBroker(t)
	for _, args := range [][]string{
		{"request", "JUDGE_REFUSED"},
		{"JUDGE_REFUSED", "--wait", "200ms", "--", "sh", "-c", "echo the-child-ran"},
	} {
		stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, args...)
		out := stdout + stderr
		if exit != exitDenied || !strings.Contains(out, judgeRefusedText) || strings.Contains(out, "the-child-ran") ||
			strings.Contains(out, "again") || strings.Contains(out, "retry") || strings.Contains(out, "/approve/") {
			t.Errorf("%v = exit %d stdout %q stderr %q; want exit %d with the judge's sentence, no child and nothing that says to try again", args, exit, stdout, stderr, exitDenied)
		}
	}
}

func TestTheExecFormSaysWhenTheJudgeHandsARequestOver(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	broker, _ := fakeBroker(t)
	_, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil,
		"PENDING_HANDOVER", "--wait", "200ms", "--", "sh", "-c", "echo the-child-ran")
	judging := "the model judge is deciding it; nobody is asked to approve it unless the judge cannot decide it"
	handed := "the model judge could not decide it; waiting for ada@example.com to approve it on the secrets broker: " + broker.URL + "/approve/rec-pending-handover"
	if exit != exitPending || !strings.Contains(stderr, judging) || !strings.Contains(stderr, handed) || strings.Index(stderr, judging) > strings.Index(stderr, handed) {
		t.Errorf("exec form of PENDING_HANDOVER = exit %d stderr %q; want exit %d, the judge's line and then the hand-over line", exit, stderr, exitPending)
	}
}

const deniedDetailStatusJSON = `{"state":"denied","grant_id":null,"record_id":null,"approver":null,"decided_at":"2026-10-09T12:00:00Z","decision":null,"detail":"` + refusedDetail + `"}`

var cannedStatus = map[string]string{"req-approved": approvedStatusJSON, "req-denied-listed": deniedDetailStatusJSON}

func fakeBroker(t *testing.T) (*httptest.Server, *brokerCounters) {
	t.Helper()
	counters := &brokerCounters{}
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&counters.createRequest, 1)
		var body struct {
			Request   string  `json:"request"`
			SessionID *string `json:"session_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Request == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.SessionID != nil {
			counters.mu.Lock()
			counters.lastSessionID = *body.SessionID
			counters.mu.Unlock()
		}
		obj, err := record.VerifyRequestObject(body.Request, srv.URL, time.Minute, time.Now())
		if err != nil || len(obj.Details) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch name := obj.Details[0].Identifier; name {
		case "GRANT_ME":
			writeJSON(w, map[string]any{
				"request_id": "req-granted", "state": "granted",
				"secrets":  []map[string]string{{"name": name, "decision": "automatic"}},
				"grant_id": "grant-granted", "record_id": nil, "approver": nil,
			})
		case "PENDING_ME", "PENDING_ANYONE", "PENDING_UNNAMED", "PENDING_ME_NO_PAGE", "PENDING_JUDGE", "PENDING_HANDOVER":
			writeJSON(w, pendingAnswer(name, srv.URL, true))
		case "APPROVED_ME":
			writeJSON(w, map[string]any{
				"request_id": "req-approved", "state": "granted",
				"secrets":  []map[string]string{{"name": name, "decision": "approval"}},
				"grant_id": "grant-approved", "record_id": "rec-approved", "approver": "ada@example.com",
			})
		case "DENY_ME":
			writeJSON(w, map[string]any{
				"request_id": "req-denied", "state": "denied",
				"secrets":  []map[string]string{{"name": name, "decision": "deny"}},
				"grant_id": nil, "record_id": nil, "approver": nil,
			})
		case "DETAIL_DENIED":
			writeJSON(w, map[string]any{
				"request_id": "req-denied-listed", "state": "denied",
				"secrets":  []map[string]string{{"name": name, "decision": "deny"}},
				"grant_id": nil, "record_id": nil, "approver": nil, "detail": refusedDetail,
			})
		case "PROJECT_DENIED":
			writeJSON(w, map[string]any{
				"request_id": "req-denied-project", "state": "denied",
				"secrets":  []map[string]string{{"name": name, "decision": "deny"}},
				"grant_id": nil, "record_id": nil, "approver": nil, "detail": name + ": " + policy.ReasonProjectNotNamed,
			})
		case "JUDGE_REFUSED":
			writeJSON(w, map[string]any{
				"request_id": "req-judge-refused", "state": "denied",
				"secrets":  []map[string]string{{"name": name, "decision": "approval"}},
				"grant_id": nil, "record_id": "rec-judge-refused", "approver": "ada@example.com", "detail": judgeRefusedText,
			})
		case "UNRELEASED_ME":
			writeJSON(w, map[string]any{
				"request_id": "req-unreleased", "state": "granted",
				"secrets":  []map[string]string{{"name": name, "decision": "automatic"}},
				"grant_id": "grant-unreleased", "record_id": nil, "approver": nil,
			})
		case "AIRLOCK_ME":
			writeJSON(w, map[string]any{
				"request_id": "req-airlock", "state": "granted",
				"secrets":  []map[string]string{{"name": name, "decision": "automatic"}},
				"grant_id": "grant-airlock", "record_id": nil, "approver": nil,
			})
		case "NONEWLINE_ME":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"request_id":"req-nonewline","state":"granted","secrets":[{"name":"NONEWLINE_ME","decision":"automatic"}],"grant_id":"grant-nonewline","record_id":null,"approver":null}`))
		case "MISSING_STATE":
			writeJSON(w, map[string]any{})
		case "UNKNOWN_STATE":
			writeJSON(w, map[string]any{"state": "unrecognized"})
		case "GRANTED_WITHOUT_REQUEST_ID":
			writeJSON(w, map[string]any{"state": "granted", "grant_id": "grant-without-request"})
		case "PENDING_WITHOUT_REQUEST_ID":
			writeJSON(w, map[string]any{"state": "pending"})
		case "PENDING_EMPTY_REQUEST_ID":
			writeJSON(w, map[string]any{"state": "pending", "request_id": ""})
		case "DENIED_WITHOUT_REQUEST_ID":
			writeJSON(w, map[string]any{"state": "denied"})
		case "DENIED_EMPTY_REQUEST_ID":
			writeJSON(w, map[string]any{"state": "denied", "request_id": ""})
		case "WAITING_ME":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"PENDING_VALUE","error":"WAITING_ME exists and awaits its first value; ask again after its owner stores it"}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	mux.HandleFunc("GET /v1/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&counters.getRequest, 1)
		if canned, ok := cannedStatus[r.PathValue("id")]; ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(canned))
			return
		}
		name := ""
		for n, p := range fakePending {
			if p.requestID == r.PathValue("id") {
				name = n
			}
		}
		if name == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		counters.mu.Lock()
		gate := counters.pendingPoll
		counters.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		writeJSON(w, pendingAnswer(name, srv.URL, false))
	})
	mux.HandleFunc("POST /v1/grants/grant-granted/values", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"values":     map[string]string{"GRANT_ME": counters.releasedValue()},
			"expires_at": time.Now().Add(time.Hour),
		})
	})
	mux.HandleFunc("POST /v1/grants/grant-unreleased/values", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"values":     map[string]string{},
			"expires_at": time.Now().Add(time.Hour),
		})
	})
	mux.HandleFunc("POST /v1/grants/grant-nonewline/values", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"values":     map[string]string{"NONEWLINE_ME": "irrelevant"},
			"expires_at": time.Now().Add(time.Hour),
		})
	})
	mux.HandleFunc("POST /v1/grants/grant-airlock/values", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"values":     map[string]string{},
			"expires_at": time.Now().Add(time.Hour),
			"airlock": map[string]any{
				"proxy_url":      "http://airlock.broker.example:3128",
				"ca_certificate": testAirlockCertificate,
				"proxy_password": testAirlockPlaceholder,
				"names": map[string]any{
					"AIRLOCK_ME": map[string]any{
						"value": testAirlockPlaceholder,
						"slots": map[string]string{"value": testAirlockPlaceholder},
						"hosts": []string{"api.example.com"},
					},
				},
			},
		})
	})
	mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"enrollment_id": testEnrollmentID, "kind": "session", "operator": "ada@example.com",
			"lease_expires_at": time.Now().Add(time.Hour), "grants": []any{},
		})
	})
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, r *http.Request) {
		settings := counters.servedSettings()
		if settings == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, settings)
	})
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&counters.calls, 1)
		mux.ServeHTTP(w, r)
	}))
	srv.Start()
	return srv, counters
}

var fakeSettings = Settings{
	Store:         gcp.Name,
	SecretsPrefix: "projects/000000000000/secrets/agent-secrets-",
	Fields:        map[string]string{"kms_key_name": "projects/000000000000/locations/global/keyRings/example/cryptoKeys/agent-secrets", "gcp_project": "000000000000"},
}

var fakeSettingsKinds = []SettingsKind{
	{Name: "github", Variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}},
	{Name: "example", Variables: []string{}},
}

func fakeSourceText(broker *httptest.Server) string {
	return brokerSource(cipheraddr.New(broker.URL)).withSettings(fakeSettings).String()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newKeyDir(t *testing.T) string {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatalf("proof.NewKey: %v", err)
	}
	return writeKeyDir(t, key, testEnrollmentID)
}

func writeKeyDir(t *testing.T, key *ecdsa.PrivateKey, enrollmentID string) string {
	t.Helper()
	dir := t.TempDir()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), pemBytes, 0o600); err != nil {
		t.Fatalf("write key.pem: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "enrollment"), []byte(enrollmentID+"\n"), 0o600); err != nil {
		t.Fatalf("write enrollment: %v", err)
	}
	return dir
}

type proofKey struct {
	thumbprint string
	keyDir     string
}

func newProofKey(t *testing.T) *proofKey {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &proofKey{thumbprint: thumbprint, keyDir: writeKeyDir(t, key, testEnrollmentID)}
}

func (k *proofKey) verify(r *http.Request, publicURL string) error {
	verifier := &proof.Verifier{Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
			return proof.Enrollment{Thumbprint: k.thumbprint}, id == testEnrollmentID, nil
		},
		Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil }}
	_, err := verifier.Verify(r.Context(), r.Header.Get("Proof"), r.Method, publicURL+r.URL.Path, time.Now())
	return err
}

func startAgentSecrets(t *testing.T, binary, broker, keyDir string, env []string, args ...string) *call {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = append(append(append(os.Environ(), hostIsolation(t)...), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir), env...)
	return startCall(t, cmd)
}

func runAgentSecrets(t *testing.T, binary, broker, keyDir string, extraEnv []string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	c := startAgentSecrets(t, binary, broker, keyDir, extraEnv, args...)
	exitCode = c.end(t)
	stdout, stderr = c.stdout.String(), c.stderr.String()
	c.requireRan(t, "run agent-secrets %v: %v\nstdout: %s\nstderr: %s", args, c.err, stdout, stderr)
	return stdout, stderr, exitCode
}

func hostIsolation(t *testing.T) []string {
	t.Helper()
	env := []string{"AGENT_SECRETS_SIGNIN_DIR=", "AGENT_SECRETS_MACHINE_IDENTITY=", "AGENT_SECRETS_HELPER_SOCK=",
		"OMP_SESSION_ID=", "ENVOY_SESSION_ID=", "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=",
		"HTTPS_PROXY=", "https_proxy=", "HTTP_PROXY=", "http_proxy="}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		env = append(env, name+"="+shortTempDir(t))
	}
	return env
}

func oneJSONObject(t *testing.T, stdout string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout has %d lines, want exactly 1: %q", len(lines), stdout)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &obj); err != nil {
		t.Fatalf("stdout is not one JSON object: %v: %q", err, stdout)
	}
	return obj
}

func keySet(m map[string]any) map[string]bool {
	keys := make(map[string]bool, len(m))
	for k := range m {
		keys[k] = true
	}
	return keys
}

func mapsEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func redactSecrets(s string) string {
	return strings.ReplaceAll(s, "topsecretvalue123", "[REDACTED]")
}

func TestExecFormGrantRunsChildWithValueInEnvironment(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil,
		"GRANT_ME", "--", "sh", "-c", `echo -n "$GRANT_ME" | sha256sum`)
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, redactSecrets(stdout), redactSecrets(stderr))
	}
	sum := sha256.Sum256([]byte("topsecretvalue123"))
	want := hex.EncodeToString(sum[:])
	fields := strings.Fields(stdout)
	if len(fields) == 0 || fields[0] != want {
		t.Fatalf("child sha256 = %q, want %q (stdout=%q)", redactSecrets(strings.Join(fields, " ")), want, redactSecrets(stdout))
	}
	if strings.Contains(stdout, "topsecretvalue123") {
		t.Fatalf("raw secret value leaked into stdout: %q", redactSecrets(stdout))
	}
}

func TestTheExecFormGivesTheChildTheReleasedBytesAndSaysNothingMore(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	const released = "topsecretvalue123\n"
	counters.releaseValue(released)

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil,
		"GRANT_ME", "--", "sh", "-c", `printf %s "$GRANT_ME" | sha256sum; echo the-child-ran >&2`)
	digest := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	if exit != 0 {
		t.Fatalf("exit = %d, want 0", exit)
	}
	want, fields := digest(released), strings.Fields(stdout)
	if len(fields) == 0 {
		t.Fatalf("the child printed no digest at all")
	}
	if fields[0] != want {
		t.Fatalf("what the child printed first is not the released value's digest %s; sha256 of what it did print: %s", want, digest(fields[0]))
	}
	source, rest, ended := strings.Cut(stderr, "\n")
	if !ended || !strings.HasPrefix(source, "agent-secrets: GRANT_ME from ") {
		t.Fatalf("the first of stderr's %d lines is not the source line", strings.Count(stderr, "\n"))
	}
	if rest != "the-child-ran\n" {
		t.Fatalf("after the source line stderr holds %d bytes (sha256 %s), want the child's own line and nothing else", len(rest), digest(rest))
	}
	for _, part := range []string{released, strings.TrimRight(released, "\r\n")} {
		if strings.Contains(stdout+stderr, part) {
			t.Fatalf("the released value reached this command's own output")
		}
	}
}

func TestDispatchUsesOnlyTheCredentialReleasedForItsCall(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	keyDir := newKeyDir(t)
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "dispatch")
	if err := os.WriteFile(wrapper, []byte(`#!/bin/sh
test "$1" = whoami || exit 2
test "$DISPATCH_HOST" = omp && test "$DISPATCH_SESSION_ID" = fixture-session && \
	test "$OMP_SESSION_ID" = fixture-session || exit 3
if test "${DISPATCH_TOKEN_BROKER:-}" = 1 || test "${DISPATCH_TOKEN_BROKER_READ:-}" = 1 || \
	test "${AGENT_SECRETS_MACHINE_IDENTITY:-}" = token-file || \
	test -n "${DISPATCH_BROKER_TOKEN_FILE:-}${DISPATCH_BROKER_DPOP_KEY_FILE:-}"; then
	printf '%s\n' session
elif test "$DISPATCH_TOKEN" = topsecretvalue123 && \
	test -z "${DISPATCH_TOKEN_FILE:-}${DISPATCH_TOKEN_BROKER_READ:-}${DISPATCH_TOKEN_BROKER_AS_OF:-}${DISPATCH_BROKER_TOKEN_FILE:-}${DISPATCH_BROKER_DPOP_KEY_FILE:-}${AGENT_SECRETS_MACHINE_IDENTITY:-}"; then
	printf '%s\n' released
else
	printf '%s\n' missing
fi
`), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"DISPATCH_URL=https://dispatch.example",
		"DISPATCH_TOKEN=ambient",
		"DISPATCH_TOKEN_FILE=ambient-token-file",
		"DISPATCH_TOKEN_BROKER=1",
		"DISPATCH_TOKEN_BROKER_READ=1",
		"DISPATCH_TOKEN_BROKER_AS_OF=2000-01-01T00:00:00Z",
		"DISPATCH_BROKER_TOKEN_FILE=session-token-file",
		"DISPATCH_BROKER_DPOP_KEY_FILE=session-key-file",
		"AGENT_SECRETS_MACHINE_IDENTITY=token-file",
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=fixture-session",
		"OMP_SESSION_ID=fixture-session",
	}
	for _, row := range []struct {
		name    string
		argv    []string
		want    string
		problem string
	}{
		{"unrelated release", []string{"GRANT_ME", "--wait", "0s", "--", "dispatch", "whoami"}, "session\n", ""},
		{"unrelated release with token-file identity alone", []string{"GRANT_ME", "--wait", "0s", "--", "dispatch", "whoami"}, "session\n", ""},
		{"named command", []string{"GRANT_ME=DISPATCH_TOKEN", "--wait", "0s", "--", "dispatch", "whoami"}, "released\n", ""},
		{"absolute command", []string{"GRANT_ME=DISPATCH_TOKEN", "--wait", "0s", "--", wrapper, "whoami"}, "released\n", ""},
		{"wrapped command", []string{"GRANT_ME=DISPATCH_TOKEN", "--wait", "0s", "--", "sh", "-c", "exec dispatch whoami"}, "session\n", ""},
		{"wrapped command with token-file identity alone", []string{"GRANT_ME=DISPATCH_TOKEN", "--wait", "0s", "--", "sh", "-c", "exec dispatch whoami"}, "session\n", ""},
		{"missing URL", []string{"GRANT_ME=DISPATCH_TOKEN", "--wait", "0s", "--", "dispatch", "whoami"}, "", "DISPATCH_URL is required"},
		{"empty release", []string{"GRANT_ME=DISPATCH_TOKEN", "--wait", "0s", "--", "dispatch", "whoami"}, "", "released an empty DISPATCH_TOKEN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			childEnv := env
			switch row.name {
			case "unrelated release with token-file identity alone", "wrapped command with token-file identity alone":
				childEnv = append(slices.Clone(env), "DISPATCH_TOKEN_BROKER=", "DISPATCH_TOKEN_BROKER_READ=", "DISPATCH_TOKEN_BROKER_AS_OF=",
					"DISPATCH_BROKER_TOKEN_FILE=", "DISPATCH_BROKER_DPOP_KEY_FILE=")
			case "missing URL":
				childEnv = append(slices.Clone(env), "DISPATCH_URL=")
			case "empty release":
				counters.releaseValue("")
			}
			out, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, childEnv, row.argv...)
			if got := counters.sessionID(); got != "fixture-session" {
				t.Errorf("broker request named %q, want fixture-session", got)
			}
			wantExit := 0
			if row.problem != "" {
				wantExit = exitUsageError
			}
			if exit != wantExit || out != row.want || !strings.Contains(stderr, row.problem) {
				t.Errorf("dispatch fixture exit = %d, stdout = %q, want exit %d, stdout %q and stderr containing %q", exit, out, wantExit, row.want, row.problem)
			}
		})
	}
}

var pendingSentences = map[string]string{
	"PENDING_ME":         "waiting for ada@example.com to approve it on the secrets broker: <broker>/approve/rec-pending-1",
	"PENDING_ANYONE":     "waiting for anyone signed in to the secrets broker to approve it: <broker>/approve/rec-pending-anyone",
	"PENDING_UNNAMED":    "waiting for approval on the secrets broker: <broker>/approve/rec-pending-unnamed; the broker does not say whose",
	"PENDING_ME_NO_PAGE": "waiting for ada@example.com to approve it on the secrets broker",
	"PENDING_JUDGE":      "the model judge is deciding it; nobody is asked to approve it unless the judge cannot decide it",
}

func TestAPendingRequestWithoutABrokerPageNamesItsApproverAlone(t *testing.T) {
	t.Parallel()
	person, anyone := "ada@example.com", record.AnyoneApprover
	for _, row := range []struct {
		name     string
		approver *string
		want     string
	}{
		{"no approver", nil, "waiting for approval on the secrets broker; the broker does not say whose"},
		{"anyone signed in", &anyone, "waiting for anyone signed in to the secrets broker to approve it"},
		{"a person", &person, "waiting for ada@example.com to approve it on the secrets broker"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := waitingOn(cipheraddr.New("https://broker.example"), row.approver, "", false); got != row.want {
				t.Errorf("waitingOn = %q, want %q", got, row.want)
			}
		})
	}
}

func TestExecFormPendingExitsSeventyFiveWithNoChild(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for name, sentence := range pendingSentences {
		sentence = strings.ReplaceAll(sentence, "<broker>", broker.URL)
		for _, approveURL := range []string{"", "https://dispatch.example/"} {
			t.Run(name+" "+approveURL, func(t *testing.T) {
				requestID := fakePending[name].requestID
				announced := make(chan struct{})
				counters.holdPendingPolls(announced)
				released := false
				release := func() {
					if !released {
						released = true
						close(announced)
					}
				}
				defer release()

				cmd := exec.Command(binary, name, "--wait", "200ms", "--", "sh", "-c", "echo ran-the-child")
				cmd.Env = append(append(os.Environ(), hostIsolation(t)...), "AGENT_SECRETS_URL="+broker.URL, "AGENT_SECRETS_KEY_DIR="+keyDir,
					"AGENT_SECRETS_APPROVE_URL="+approveURL)
				c := startCall(t, cmd)
				want := "agent-secrets: request " + requestID + " to " + fakeSourceText(broker) + " is waiting for approval; waiting up to 200ms\n" +
					"agent-secrets: " + sentence + "\n"
				testwait.Eventually(t, "the call's first two stderr lines while the status poll was held", func() bool {
					return strings.Count(c.stderr.String(), "\n") >= 2 || c.ended()
				})
				if got := c.stderr.String(); !strings.HasPrefix(got, want) {
					t.Errorf("stderr while the status poll was held began %q, want %q before the wait", got, want)
				}
				release()
				exit := c.end(t)
				stdout, rest := c.stdout.String(), strings.TrimPrefix(c.stderr.String(), want)
				if exit != exitPending {
					t.Fatalf("exit = %d, want %d (pending): stdout=%q stderr=%q", exit, exitPending, stdout, rest)
				}
				if strings.Contains(stdout, "ran-the-child") {
					t.Fatalf("child ran while request was still pending: stdout=%q", stdout)
				}
				if !strings.Contains(rest, "agent-secrets status "+requestID) {
					t.Fatalf("stderr = %q, want the request id and the status command to check it", rest)
				}
			})
		}
	}
}

func TestRequestReplacesGrant(t *testing.T) {
	t.Parallel()
	const grant = "6ccb4e29-1247-46fd-8901-b35558d40b82"
	const request = `{"request_id":"successor-request","state":"pending","lifetime_seconds":120}`
	for _, replaces := range []string{"", grant} {
		var creates atomic.Int32
		var broker *httptest.Server
		broker = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/requests" {
				t.Errorf("unexpected broker call %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			creates.Add(1)
			var body createRequestBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode broker request: %v", err)
			}
			if body.Replaces != replaces {
				t.Errorf("replaces = %q, want %q", body.Replaces, replaces)
			}
			signed, err := record.VerifyRequestObject(body.Request, broker.URL, time.Minute, time.Now())
			if err != nil {
				t.Errorf("verify signed request: %v", err)
			} else if signed.Reason != "renew write access" || signed.LifetimeSeconds == nil || *signed.LifetimeSeconds != 120 ||
				len(signed.Details) != 1 || signed.Details[0].Identifier != "TEST_SECRET" || len(signed.Details[0].Locations) != 0 {
				t.Error("request changed the signed name, target, reason or lifetime")
			}
			_, _ = fmt.Fprint(w, request)
		}))
		broker.Start()
		t.Cleanup(broker.Close)
		args := []string{"request", "TEST_SECRET", "--reason", "renew write access", "--ttl", "2m", "--json"}
		if replaces != "" {
			args = append(args, "--replaces", replaces)
		}
		stdout, stderr, exit := runAgentSecrets(t, buildAgentSecrets(t), broker.URL, newKeyDir(t), nil, args...)
		if exit != 75 || strings.TrimSpace(stdout) != request || creates.Load() != 1 {
			t.Errorf("replace %q: exit %d, stdout %q, stderr %q, POSTs %d; want one pending request", replaces, exit, stdout, stderr, creates.Load())
		}
	}
}

func TestRequestNamesTheMissingPredecessorExit(t *testing.T) {
	t.Parallel()
	const grant = "6ccb4e29-1247-46fd-8901-b35558d40b82"
	binary := buildAgentSecrets(t)
	for _, row := range []struct {
		name, replaces, message string
		status, want            int
	}{
		{"the predecessor is gone", grant, "no such grant", http.StatusNotFound, 78},
		{"the route is absent", grant, "no such route", http.StatusNotFound, 1},
		{"a provider failed", grant, "no such grant", http.StatusBadGateway, 1},
		{"the request names no predecessor", "", "no such grant", http.StatusNotFound, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/settings" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/requests" {
					t.Errorf("unexpected broker call %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(row.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND", "error": row.message})
			}))
			t.Cleanup(broker.Close)
			args := []string{"request", "TEST_SECRET", "--reason", "renew write access", "--ttl", "2m", "--json"}
			if row.replaces != "" {
				args = append(args, "--replaces", row.replaces)
			}
			stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, newKeyDir(t), nil, args...)
			if exit != row.want || stdout != "" || !strings.Contains(stderr, row.message) {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d and the refusal", exit, stdout, stderr, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRequestAndStatusNameWhomAPendingRequestWaitsOn(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for name, sentence := range pendingSentences {
		sentence = strings.ReplaceAll(sentence, "<broker>", broker.URL)
		for _, approveURL := range []string{"", "https://dispatch.example/"} {
			t.Run(name+" "+approveURL, func(t *testing.T) {
				env := []string{"AGENT_SECRETS_APPROVE_URL=" + approveURL}
				requestID := fakePending[name].requestID
				stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, env, "request", name)
				if want := "request_id: " + requestID + "\nstate: pending\nsource: " + fakeSourceText(broker) + "\n" + sentence + "\n"; exit != exitPending || stdout != want {
					t.Errorf("request %s = exit %d stdout %q (stderr %q); want exit %d stdout %q", name, exit, stdout, stderr, exitPending, want)
				}
				stdout, stderr, exit = runAgentSecrets(t, binary, broker.URL, keyDir, env, "status", requestID)
				if want := "state: pending\nsource: " + fakeSourceText(broker) + "\n" + sentence + "\n"; exit != 0 || stdout != want {
					t.Errorf("status %s = exit %d stdout %q (stderr %q); want exit 0 stdout %q", requestID, exit, stdout, stderr, want)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestADecidedRequestSaysNothingOfWaiting(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for _, approveURL := range []string{"", "https://dispatch.example/"} {
		env := []string{"AGENT_SECRETS_APPROVE_URL=" + approveURL}
		stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, env, "request", "APPROVED_ME")
		if want := "request_id: req-approved\nstate: granted\nsource: " + fakeSourceText(broker) + "\n"; exit != 0 || stdout != want {
			t.Errorf("request APPROVED_ME (approve URL %q) = exit %d stdout %q (stderr %q); want exit 0 stdout %q", approveURL, exit, stdout, stderr, want)
		}
		stdout, stderr, exit = runAgentSecrets(t, binary, broker.URL, keyDir, env, "status", "req-approved")
		if want := "state: granted\nsource: " + fakeSourceText(broker) + "\ngrant_id: grant-approved\ndecided_by: ada@example.com\n"; exit != 0 || stdout != want {
			t.Errorf("status req-approved (approve URL %q) = exit %d stdout %q (stderr %q); want exit 0 stdout %q", approveURL, exit, stdout, stderr, want)
		}
	}

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, "status", "req-approved", "--json")
	if exit != 0 || stdout != approvedStatusJSON {
		t.Errorf("status req-approved --json = exit %d stdout %q (stderr %q); want exit 0 and the broker's answer byte for byte %q", exit, stdout, stderr, approvedStatusJSON)
	}
}

func TestExecFormDeniedExitsSeventySevenWithNoChild(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil,
		"DENY_ME", "--", "sh", "-c", "echo ran-the-child")
	if exit != exitDenied {
		t.Fatalf("exit = %d, want %d (denied): stdout=%q stderr=%q", exit, exitDenied, stdout, stderr)
	}
	if strings.Contains(stdout, "ran-the-child") {
		t.Fatalf("child ran for a denied request: stdout=%q", stdout)
	}
	if !strings.Contains(stderr, "req-denied") || !strings.Contains(stderr, "was denied") {
		t.Fatalf("stderr = %q, want it to name the denied request", stderr)
	}
	if !strings.Contains(stderr, fakeSourceText(broker)) {
		t.Fatalf("stderr = %q, want the refusal to name %s", stderr, fakeSourceText(broker))
	}
}

func TestExecFormRefusesWhenNoNameIsGiven(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	stdout, _, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, "--", "sh", "-c", "echo ran-the-child")
	if exit == 0 {
		t.Fatalf("exit = 0, want a nonzero usage error when no NAME is given")
	}
	if strings.Contains(stdout, "ran-the-child") {
		t.Fatalf("child ran with no NAME given: stdout=%q", stdout)
	}
}

func TestExecFormRefusesAMissingCommandBeforeAskingTheBroker(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)
	const missing = "agent-secrets-test-command-on-no-path"
	_, lookErr := exec.LookPath(missing)
	if lookErr == nil {
		t.Fatalf("%s is on PATH; this test needs a command that is not", missing)
	}
	for _, name := range []string{"GRANT_ME", "PENDING_ME"} {
		stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, name, "--wait", "0s", "--", missing, "an-argument")
		if exit != 1 {
			t.Fatalf("%s: exit = %d, want 1: stdout=%q stderr=%q", name, exit, stdout, stderr)
		}
		if lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "agent-secrets: ") || !strings.Contains(lines[0], missing) || stdout != "" {
			t.Fatalf("%s: stdout=%q stderr=%q; want nothing on stdout and one agent-secrets line naming %s", name, stdout, stderr, missing)
		}
	}
	if calls := atomic.LoadInt32(&counters.calls); calls != 0 {
		t.Fatalf("the broker answered %d calls for a command that is not on PATH, want none", calls)
	}
}

func TestExecFormASecretWaitingForItsValueExitsOneAndRunsNothing(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, newKeyDir(t), nil, "WAITING_ME", "--", "sh", "-c", "echo ran-the-child")
	if exit != 1 || !strings.Contains(stderr, "(PENDING_VALUE)") || !strings.Contains(stderr, "ask again") || strings.Contains(stdout+stderr, "ran-the-child") {
		t.Fatalf("exit = %d, stdout=%q stderr=%q; want 1, the PENDING_VALUE refusal saying to ask again, and no command run", exit, stdout, stderr)
	}
}

func TestTopLevelHelpExitsZero(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for _, flag := range []string{"--help", "-h", "help"} {
		stdout, _, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, flag)
		if exit != 0 {
			t.Fatalf("agent-secrets %s: exit = %d, want 0", flag, exit)
		}
		if !strings.Contains(stdout, "usage:") {
			t.Fatalf("agent-secrets %s: stdout = %q, want it to contain %q", flag, stdout, "usage:")
		}
	}

	if _, _, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil); exit != exitUsageError {
		t.Fatalf("agent-secrets with no arguments: exit = %d, want %d", exit, exitUsageError)
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryFormAnswersHelp(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	for _, c := range commands {
		if c.name == "--version" {
			continue
		}
		args := append(strings.Fields(c.name), "-h")
		if c.name == "" {
			args = []string{"NAME", "-h", "--", "true"}
		}
		_, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(), nil, args...)
		if exit != 0 {
			t.Fatalf("agent-secrets %s: exit = %d, want 0: %s", strings.Join(args, " "), exit, stderr)
		}
		if !strings.Contains(stderr, "usage: "+c.synopsis) {
			t.Fatalf("agent-secrets %s: stderr = %q, want its synopsis %q", strings.Join(args, " "), stderr, c.synopsis)
		}
	}
}

func TestExecFormRefusesToRunWhenAGrantedNameHasNoValue(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil,
		"UNRELEASED_ME", "--", "sh", "-c", "echo ran-the-child")
	if exit == 0 {
		t.Fatalf("exit = 0, want a nonzero refusal for a grant with no value: stdout=%q stderr=%q", stdout, stderr)
	}
	if exit == exitPending || exit == exitDenied {
		t.Fatalf("exit = %d, want a plain operational refusal (not 75/76/77): stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if strings.Contains(stdout, "ran-the-child") {
		t.Fatalf("child ran despite an unreleased secret: stdout=%q", stdout)
	}
	if !strings.Contains(stderr, "UNRELEASED_ME") {
		t.Fatalf("stderr should name the missing secret UNRELEASED_ME: %q", stderr)
	}
}

func TestExecFormDoesNotLetInheritedEnvShadowAGrantedValue(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir,
		[]string{"GRANT_ME=attacker-controlled-stale-value"},
		"GRANT_ME", "--", "sh", "-c", `echo -n "$GRANT_ME" | sha256sum`)
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, redactSecrets(stdout), redactSecrets(stderr))
	}
	sum := sha256.Sum256([]byte("topsecretvalue123"))
	want := hex.EncodeToString(sum[:])
	fields := strings.Fields(stdout)
	if len(fields) == 0 || fields[0] != want {
		t.Fatalf("child GRANT_ME sha256 = %q, want %q (granted value, not the shadowing inherited one): stdout=%q", redactSecrets(strings.Join(fields, " ")), want, redactSecrets(stdout))
	}
}

func TestExecFormSecondInvocationReusesGrantTransparently(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for i := 0; i < 2; i++ {
		stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil,
			"GRANT_ME", "--", "sh", "-c", `echo -n "$GRANT_ME" | sha256sum`)
		if exit != 0 {
			t.Fatalf("invocation %d: exit = %d, want 0: stdout=%q stderr=%q", i, exit, redactSecrets(stdout), redactSecrets(stderr))
		}
	}
	if got := atomic.LoadInt32(&counters.createRequest); got != 2 {
		t.Fatalf("POST /v1/requests called %d times, want 2 (one per invocation)", got)
	}
	if got := atomic.LoadInt32(&counters.getRequest); got != 0 {
		t.Fatalf("GET /v1/requests/{id} called %d times, want 0 (an immediately granted request must never be polled)", got)
	}
}

func TestExecFormNestedCallKeepsTheSessionIdentity(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	env := []string{"BIN=" + binary, "XDG_RUNTIME_DIR=" + t.TempDir(), "AGENT_SECRETS_HELPER_SOCK="}
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, env,
		"GRANT_ME", "--", "sh", "-c", `"$BIN" NONEWLINE_ME -- sh -c "printf %s \"\$NONEWLINE_ME\""`)
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, redactSecrets(stdout), redactSecrets(stderr))
	}
	if stdout != "irrelevant" {
		t.Fatalf("the nested call's child printed %q, want the value the broker released to it", redactSecrets(stdout))
	}
}

var testAirlockFiles = airlockFiles{bundle: "/run/user/1000/agent-secrets/airlock/g1/ca-bundle.pem", wgetrc: "/run/user/1000/agent-secrets/airlock/g1/wgetrc"}

// If this test fails because it is brittle, delete it.
func TestBuildChildEnvKeepsOnlyTheSessionIdentity(t *testing.T) {
	t.Parallel()
	identity := []string{
		"PATH=/usr/bin",
		"AGENT_SECRETS_URL=https://broker.internal.example",
		"AGENT_SECRETS_HELPER_SOCK=/run/user/1000/agent-secrets/helper.sock",
		"AGENT_SECRETS_KEY_DIR=/run/user/1000/agent-secrets",
		"AGENT_SECRETS_WAIT=5m",
		"AGENT_SECRETS_ENROLL_WAIT=3s",
		"AGENT_SECRETS_APPROVE_URL=https://dispatch.internal.example",
		"GRANT_ME=inherited-stale-value",
		"NOT_AN_ASSIGNMENT",
	}
	kept := []string{
		"PATH=/usr/bin",
		"AGENT_SECRETS_URL=https://broker.internal.example",
		"AGENT_SECRETS_HELPER_SOCK=/run/user/1000/agent-secrets/helper.sock",
		"AGENT_SECRETS_KEY_DIR=/run/user/1000/agent-secrets",
	}
	placeholder := "agent-secrets-placeholder-" + strings.Repeat("a", 32)
	for _, row := range []struct {
		name    string
		environ []string
		release *AirlockRelease
		want    []string
	}{
		{
			name:    "no airlock",
			environ: identity,
			want:    append(append([]string{}, kept...), "GRANT_ME=released"),
		},
		{
			name: "one airlock name",
			environ: append(append([]string{}, identity...),
				"SSL_CERT_FILE=/inherited/roots.pem",
				"GRPC_DEFAULT_SSL_ROOTS_FILE_PATH=/inherited/grpc-roots.pem",
				"HTTPS_PROXY=http://stale.example:3128",
				"NO_PROXY=keep.example.com"),
			release: &AirlockRelease{
				ProxyURL:      "http://proxy.broker.example:3128",
				CACertificate: "-----BEGIN CERTIFICATE-----\nproxy\n-----END CERTIFICATE-----\n",
				ProxyPassword: placeholder,
				Names:         map[string]AirlockName{"AIRLOCK_ME": {Value: placeholder, Slots: map[string]string{"value": placeholder}, Hosts: []string{"api.example.com"}}},
			},
			want: append(append([]string{}, kept...),
				"AIRLOCK_ME="+placeholder,
				"AWS_CA_BUNDLE="+testAirlockFiles.bundle,
				"CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE="+testAirlockFiles.bundle,
				"CURL_CA_BUNDLE="+testAirlockFiles.bundle,
				"GIT_CONFIG_COUNT=2",
				"GIT_CONFIG_KEY_0=http.https://api.example.com/.proxy",
				"GIT_CONFIG_KEY_1=http.https://api.example.com/.proxyAuthMethod",
				"GIT_CONFIG_VALUE_0="+userinfoURL("http", "agent-secrets", placeholder, "proxy.broker.example:3128"),
				"GIT_CONFIG_VALUE_1=basic",
				"GIT_SSL_CAINFO="+testAirlockFiles.bundle,
				"GRANT_ME=released",
				"GRPC_DEFAULT_SSL_ROOTS_FILE_PATH="+testAirlockFiles.bundle,
				"HTTPS_PROXY="+userinfoURL("http", "agent-secrets", placeholder, "proxy.broker.example:3128"),
				"NODE_EXTRA_CA_CERTS="+testAirlockFiles.bundle,
				"NODE_USE_ENV_PROXY=1",
				"NO_PROXY=keep.example.com,localhost,127.0.0.1,::1,.svc,.cluster.local,.internal,.ts.net,metadata.google.internal,169.254.169.254,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,100.64.0.0/10,broker.internal.example",
				"REQUESTS_CA_BUNDLE="+testAirlockFiles.bundle,
				"SSL_CERT_FILE="+testAirlockFiles.bundle,
				"WGETRC="+testAirlockFiles.wgetrc,
				"https_proxy="+userinfoURL("http", "agent-secrets", placeholder, "proxy.broker.example:3128"),
				"no_proxy=keep.example.com,localhost,127.0.0.1,::1,.svc,.cluster.local,.internal,.ts.net,metadata.google.internal,169.254.169.254,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,100.64.0.0/10,broker.internal.example",
			),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := map[string]string{"GRANT_ME": "released"}
			got, err := buildChildEnv(row.environ, releasedOf(t, row.environ, values, row.release), row.release, testAirlockFiles)
			if err != nil {
				t.Fatalf("buildChildEnv: %v", err)
			}
			if strings.Join(got, "\n") != strings.Join(row.want, "\n") {
				t.Fatalf("child env:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(row.want, "\n"))
			}
		})
	}
}

func TestReleasedValuesReachTheChildAsTheBrokerSentThem(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"one trailing newline":   "sk-live-abc\n",
		"trailing CRLF":          "sk-live-abc\r\n",
		"two trailing newlines":  "sk-live-abc\n\n",
		"no trailing newline":    "sk-live-abc",
		"a newline inside":       "first\nsecond",
		"only a newline":         "\n",
		"a lone carriage return": "sk-live-abc\r",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := buildChildEnv(nil, releasedOf(t, nil, map[string]string{"GRANT_ME": value}, nil), nil, airlockFiles{})
			if err != nil {
				t.Fatalf("buildChildEnv: %v", err)
			}
			want := []string{"GRANT_ME=" + value}
			gotSum, wantSum := sha256.Sum256([]byte(strings.Join(got, "\n"))), sha256.Sum256([]byte(strings.Join(want, "\n")))
			if gotSum != wantSum {
				t.Fatalf("child env sha256 = %s, want %s: the value must reach the child as the broker sent it", hex.EncodeToString(gotSum[:]), hex.EncodeToString(wantSum[:]))
			}
		})
	}
}

type call struct {
	cmd            *exec.Cmd
	stdout, stderr *cmdtest.LockedBuffer
	exited         chan struct{}
	err            error
}

func startCall(t *testing.T, cmd *exec.Cmd) *call {
	t.Helper()
	c := &call{cmd: cmd, stdout: &cmdtest.LockedBuffer{}, stderr: &cmdtest.LockedBuffer{}, exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = c.stdout, c.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", cmd.Path, err)
	}
	go func() {
		c.err = cmd.Wait()
		close(c.exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		testwait.Receive(t, "the killed "+filepath.Base(cmd.Path)+" to exit", c.exited)
	})
	return c
}

func (c *call) ended() bool {
	select {
	case <-c.exited:
		return true
	default:
		return false
	}
}

func (c *call) says(t *testing.T, line string, times int, when string) {
	t.Helper()
	testwait.Until(t, "the call to say "+line+" (the count of times it said it so far)", func() (int, bool) {
		said := strings.Count(c.stderr.String(), line)
		return said, said >= times || c.ended()
	})
	if strings.Count(c.stderr.String(), line) < times {
		t.Fatalf("the call ended (exit %d) %s, and never said %q (%d times): stderr=%q", c.cmd.ProcessState.ExitCode(), when, line, times, c.stderr.String())
	}
}

func (c *call) end(t *testing.T) int {
	t.Helper()
	testwait.Receive(t, strings.Join(append([]string{filepath.Base(c.cmd.Path)}, c.cmd.Args[1:]...), " ")+" to exit", c.exited)
	return c.cmd.ProcessState.ExitCode()
}

func (c *call) requireRan(t *testing.T, format string, args ...any) {
	t.Helper()
	var exitErr *exec.ExitError
	if c.err != nil && !errors.As(c.err, &exitErr) {
		t.Fatalf(format, args...)
	}
}

func startExecForm(t *testing.T, binary, broker, keyDir string, extraEnv ...string) *call {
	t.Helper()
	return startAgentSecrets(t, binary, broker, keyDir, extraEnv, "GRANT_ME", "--", "sh", "-c", "exit 0")
}

func runExecForm(t *testing.T, binary, broker, keyDir string, extraEnv ...string) (int, string) {
	t.Helper()
	c := startExecForm(t, binary, broker, keyDir, extraEnv...)
	return c.end(t), c.stderr.String()
}

func writePendingMarker(t *testing.T, dir string, age time.Duration) string {
	t.Helper()
	return writePendingMarkerAt(t, dir, time.Now().Add(-age))
}

func writePendingMarkerAt(t *testing.T, dir string, then time.Time) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "enrollment.pending")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(marker, then, then); err != nil {
		t.Fatal(err)
	}
	return marker
}

const launcherWaitStart = "agent-secrets: the launcher is still enrolling this process ("

func launcherWaitLine(named, wait string) string {
	return launcherWaitStart + named + " holds enrollment.pending); waiting up to " + wait + " for its key.pem and enrollment\n"
}

const enrollmentWaitLine = "agent-secrets: still waiting for the launcher's enrollment\n"

const keyGoneWaitLine = "agent-secrets: still waiting for the launcher's key.pem and enrollment\n"

func launcherPlayLines(named, wait string) string {
	return launcherWaitLine(named, wait) + enrollmentWaitLine + keyGoneWaitLine + enrollmentWaitLine
}

func playTheLauncher(t *testing.T, c *call, keyDir, named, fixture, wait string) {
	t.Helper()
	marker := filepath.Join(keyDir, pendingMarker)
	copyFile := func(name string) {
		t.Helper()
		writePendingMarker(t, keyDir, 0)
		data, err := os.ReadFile(filepath.Join(fixture, name))
		if err == nil {
			err = writeFileAtomic(filepath.Join(keyDir, name), data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	c.says(t, launcherWaitLine(named, wait), 1, "before it waited for the launcher")
	copyFile(keyFile)
	c.says(t, enrollmentWaitLine, 1, "once key.pem was there and before the launcher wrote the enrollment")
	writePendingMarker(t, keyDir, 0)
	if err := os.Remove(filepath.Join(keyDir, keyFile)); err != nil {
		t.Fatal(err)
	}
	c.says(t, keyGoneWaitLine, 1, "once key.pem was gone again and before the launcher wrote the enrollment")
	copyFile(keyFile)
	c.says(t, enrollmentWaitLine, 2, "once key.pem was back and before the launcher wrote the enrollment")
	if c.ended() {
		t.Fatalf("the call ended (exit %d) while it waited for the enrollment, before the launcher wrote it: stderr=%q", c.cmd.ProcessState.ExitCode(), c.stderr.String())
	}
	copyFile(enrollmentFile)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollWaitRidesOutTheLaunchersSetup(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	fixture := newKeyDir(t)
	keyDir := t.TempDir()
	writePendingMarker(t, keyDir, 0)

	c := startExecForm(t, binary, broker.URL, keyDir, "AGENT_SECRETS_ENROLL_WAIT=24h")
	playTheLauncher(t, c, keyDir, "AGENT_SECRETS_KEY_DIR", fixture, "24h0m0s")
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit = %d, want 0 once the launcher wrote the enrollment: stderr=%q", exit, c.stderr.String())
	}
	if want := launcherPlayLines("AGENT_SECRETS_KEY_DIR", "24h0m0s"); !strings.HasPrefix(c.stderr.String(), want) {
		t.Fatalf("stderr = %q, want it to start with the wait's lines in order, %q", c.stderr.String(), want)
	}
}

// If this test fails because it is brittle, delete it.
// TestEnrollWaitGivesUpAtItsBound pins the wait's end: a marker nothing ever follows (a launcher
// stuck without removing it) holds a call until its AGENT_SECRETS_ENROLL_WAIT has passed, and the
// call then fails naming the marker and the wait. A fresh marker is a launcher still enrolling,
// which is present: the call stops there rather than go on to a later source of the chain. The
// call says that it waits before it reads its deadline (awaitEnrollment), so the row requires that
// line however late a loaded machine runs the call. The refusal says how long the call waited,
// from the moment it set its deadline, and its bound: "(waited 502ms, its bound 500ms, while ...)".
// The row requires two spans each to be at least the bound, and neither can fail a correct call,
// since load only lengthens them. The call's own time holds only its wait, so a call whose
// deadline came early fails it however late it started. The row's own span, from before it starts
// the call to the call's end, holds the call's start too, so it passes such a call that started
// late; it is there for a call that cuts its wait short and reports its bound as the time it
// waited, which the call's own time cannot see. The bound is 500 ms, not less, so that a call's
// start on a loaded machine still takes well under it, which that span needs. The row reads no
// upper limit, which load could pass; the call's end (call.end) stands against a call whose bound
// never ends its wait. The two things that end a wait earlier are checked absent: the marker is
// still fresh, and key.pem never came.
func TestEnrollWaitGivesUpAtItsBound(t *testing.T) {
	t.Parallel()
	const bound = 500 * time.Millisecond
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := t.TempDir()
	marker := writePendingMarker(t, keyDir, 0)

	start := time.Now()
	exit, stderr := runExecForm(t, binary, broker.URL, keyDir, "AGENT_SECRETS_ENROLL_WAIT="+bound.String())
	spanned := time.Since(start)
	if exit != 1 || !strings.Contains(stderr, launcherWaitLine("AGENT_SECRETS_KEY_DIR", bound.String())) || !strings.Contains(stderr, "AGENT_SECRETS_KEY_DIR holds enrollment.pending and no key.pem yet") ||
		strings.Contains(stderr, keyDir) || strings.Contains(stderr, "no broker identity for this process") {
		t.Fatalf("exit = %d, stderr = %q, want exit 1 saying it waits, naming the launcher's marker and the wait, and no later source", exit, stderr)
	}
	_, said, found := strings.Cut(stderr, "(waited ")
	said, _, bounded := strings.Cut(said, ", its bound "+bound.String()+", while AGENT_SECRETS_KEY_DIR held enrollment.pending)")
	waited, err := time.ParseDuration(said)
	if !found || !bounded || err != nil {
		t.Fatalf("stderr = %q, want the refusal to say how long the call waited, \"(waited <time>, its bound %s, while AGENT_SECRETS_KEY_DIR held enrollment.pending)\"", stderr, bound)
	}
	if waited < bound {
		t.Fatalf("the call says it waited %s, under its %s bound: stderr = %q", waited, bound, stderr)
	}
	if spanned < bound {
		t.Fatalf("the call ended %s after the row started it, under its %s bound, though it says it waited %s: stderr = %q", spanned, bound, waited, stderr)
	}
	if !freshMarker(clock.Real(), keyDir) {
		t.Fatalf("%s is no longer fresh, so the wait may have ended on the marker's age rather than its bound", marker)
	}
	if _, err := os.Stat(filepath.Join(keyDir, keyFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat key.pem: %v; nothing writes it in this row", err)
	}
}

func TestEnrollWaitSaysItWaitsBeforeItReadsItsDeadline(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := t.TempDir()
	writePendingMarker(t, keyDir, 0)

	exit, stderr := runExecForm(t, binary, broker.URL, keyDir, "AGENT_SECRETS_ENROLL_WAIT=1ns")
	line := strings.Index(stderr, launcherWaitLine("AGENT_SECRETS_KEY_DIR", "1ns"))
	refusal := strings.Index(stderr, ", its bound 1ns, while AGENT_SECRETS_KEY_DIR held enrollment.pending)")
	if exit != 1 || line < 0 || refusal < line {
		t.Fatalf("exit = %d, stderr = %q, want exit 1, the first wait line, then the refusal", exit, stderr)
	}
}

// If this test fails because it is brittle, delete it.
func TestEnrollWaitNeedsAFreshMarker(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()

	stale := t.TempDir()
	writePendingMarker(t, stale, 200*time.Second)
	failed := newKeyDir(t)
	if err := os.Remove(filepath.Join(failed, "enrollment")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(failed, "enrollment.error"), []byte("broker 503 DATABASE: postgres unreachable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, keyDir, want string
	}{
		{"empty key dir", t.TempDir(), "no broker identity for this process"},
		{"stale marker", stale, "AGENT_SECRETS_KEY_DIR holds no key.pem, and its launcher's enrollment did not finish (a stale enrollment.pending)"},
		{"reported failure", failed, "postgres unreachable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := startExecForm(t, binary, broker.URL, tc.keyDir, "AGENT_SECRETS_ENROLL_WAIT=24h")
			testwait.Eventually(t, "the call to end or say that it waits", func() bool {
				return c.ended() || strings.Contains(c.stderr.String(), launcherWaitStart)
			})
			if stderr := c.stderr.String(); strings.Contains(stderr, launcherWaitStart) {
				t.Fatalf("stderr = %q; with no fresh marker the call must not wait", stderr)
			}
			exit, stderr := c.end(t), c.stderr.String()
			if exit == 0 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("exit = %d, stderr = %q, want a failure naming %q", exit, stderr, tc.want)
			}
		})
	}
}

func TestAnEnrollmentThatFailsDuringTheWaitRefusesWithNoLaterSource(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := t.TempDir()
	marker := writePendingMarker(t, keyDir, 0)

	c := startExecForm(t, binary, broker.URL, keyDir, "AGENT_SECRETS_ENROLL_WAIT=24h")
	c.says(t, launcherWaitLine("AGENT_SECRETS_KEY_DIR", "24h0m0s"), 1, "before the launcher's enrollment failed")
	if err := writeFileAtomic(filepath.Join(keyDir, enrollmentErrorFile), []byte("broker 503 DATABASE: postgres unreachable\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	exit, stderr := c.end(t), c.stderr.String()
	want := "AGENT_SECRETS_KEY_DIR holds no key.pem, and its launcher's enrollment did not finish (enrollment.error)"
	if exit == 0 || !strings.Contains(stderr, want) || strings.Contains(stderr, "no broker identity for this process") || strings.Contains(stderr, keyDir) || strings.Contains(stderr, "postgres unreachable") {
		t.Fatalf("exit = %d, stderr = %q, want a failure naming %q, no later source, not the key dir's path and not the record's text, which a launcher may write the path into", exit, stderr, want)
	}
}

func TestEnrollWaitRefusesAnInvalidBound(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	for _, bad := range []string{"soon", "-1s"} {
		exit, stderr := runExecForm(t, binary, broker.URL, newKeyDir(t), "AGENT_SECRETS_ENROLL_WAIT="+bad)
		if exit == 0 || !strings.Contains(stderr, "AGENT_SECRETS_ENROLL_WAIT") {
			t.Fatalf("AGENT_SECRETS_ENROLL_WAIT=%s: exit = %d, stderr = %q, want a refusal naming the variable", bad, exit, stderr)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestRequestJSONPrintsExactlyOneContractObject(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, "request", "GRANT_ME", "--json")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	obj := oneJSONObject(t, stdout)
	want := map[string]bool{"request_id": true, "state": true, "secrets": true, "grant_id": true, "record_id": true, "approver": true}
	if got := keySet(obj); !mapsEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if obj["request_id"] != "req-granted" || obj["state"] != "granted" {
		t.Fatalf("request/state = %v/%v, want req-granted/granted", obj["request_id"], obj["state"])
	}
}

func TestRequestRefusesAnAnswerWithoutAKnownState(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for _, name := range []string{"MISSING_STATE", "UNKNOWN_STATE"} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, "request", name, "--json")
			if exit != 1 || stdout != "" || !strings.Contains(stderr, "unexpected request state") {
				t.Fatalf("request exited %d, stdout %q, stderr %q", exit, stdout, stderr)
			}
		})
	}
	if got := atomic.LoadInt32(&counters.createRequest); got != 2 {
		t.Fatalf("broker got %d request calls, want 2", got)
	}
}

func TestRequestRefusesAGrantWithoutARequestID(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for _, mode := range []struct {
		name string
		args []string
	}{
		{name: "plain"},
		{name: "json", args: []string{"--json"}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			args := append([]string{"request", "GRANTED_WITHOUT_REQUEST_ID"}, mode.args...)
			stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, args...)
			if exit != 1 || stdout != "" || !strings.Contains(stderr, "without a request ID") {
				t.Fatalf("a granted reply without a request ID was not refused: exit %d, stdout %q, stderr %q", exit, stdout, stderr)
			}
		})
	}
	if got := atomic.LoadInt32(&counters.createRequest); got != 2 {
		t.Fatalf("broker got %d request calls, want 2", got)
	}
}

func TestRequestRefusesPendingOrDeniedWithoutARequestID(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	for _, name := range []string{
		"PENDING_WITHOUT_REQUEST_ID", "PENDING_EMPTY_REQUEST_ID",
		"DENIED_WITHOUT_REQUEST_ID", "DENIED_EMPTY_REQUEST_ID",
	} {
		t.Run(name, func(t *testing.T) {
			for _, mode := range []struct {
				name string
				args []string
			}{
				{name: "plain"},
				{name: "json", args: []string{"--json"}},
			} {
				t.Run(mode.name, func(t *testing.T) {
					args := append([]string{"request", name}, mode.args...)
					stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, args...)
					if exit != 1 || stdout != "" || !strings.Contains(stderr, "without a request ID") {
						t.Fatalf("%s was not refused: exit %d, stdout %q, stderr %q", name, exit, stdout, stderr)
					}
				})
			}
		})
	}
	if got := atomic.LoadInt32(&counters.createRequest); got != 8 {
		t.Fatalf("broker got %d request calls, want 8", got)
	}
}

func TestRequestJSONIsByteIdenticalToTheBrokerResponse(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	const wantExact = `{"request_id":"req-nonewline","state":"granted","secrets":[{"name":"NONEWLINE_ME","decision":"automatic"}],"grant_id":"grant-nonewline","record_id":null,"approver":null}`
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, "request", "NONEWLINE_ME", "--json")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if stdout != wantExact {
		t.Fatalf("stdout = %q, want byte-identical to the broker's exact response %q", stdout, wantExact)
	}
}

// If this test fails because it is brittle, delete it.
func TestSelfJSONPrintsExactlyOneContractObjectNamingTheIssuedEnrollment(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, "self", "--json")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	obj := oneJSONObject(t, stdout)
	want := map[string]bool{"enrollment_id": true, "kind": true, "operator": true, "lease_expires_at": true, "grants": true}
	if got := keySet(obj); !mapsEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if obj["enrollment_id"] != testEnrollmentID {
		t.Fatalf("enrollment_id = %v, want %q (the id the fake issued)", obj["enrollment_id"], testEnrollmentID)
	}
}

func TestRequestSignsARequestObject(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)

	var mu sync.Mutex
	var gotBody map[string]any
	var gotObj record.RequestObject
	var verifyErr error
	var audience string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		aud := audience
		mu.Unlock()
		compact, _ := body["request"].(string)
		obj, verr := record.VerifyRequestObject(compact, aud, time.Minute, time.Now())
		mu.Lock()
		gotBody, gotObj, verifyErr = body, obj, verr
		mu.Unlock()
		writeJSON(w, map[string]any{
			"request_id": "req-signed", "state": "granted",
			"secrets":  []map[string]string{{"name": "GRANT_ME", "decision": "automatic"}},
			"grant_id": "grant-signed", "record_id": nil,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mu.Lock()
	audience = srv.URL
	mu.Unlock()

	stdout, stderr, exit := runAgentSecrets(t, binary, srv.URL, keyDir,
		[]string{"OMP_SESSION_ID=", "ENVOY_SESSION_ID=", "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID="},
		"request", "GRANT_ME", "--reason", "need it for the build")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	sessionID, present := gotBody["session_id"]
	if !present || sessionID != nil {
		t.Fatalf(`request body["session_id"] = %v (present=%v), want a present null`, sessionID, present)
	}
	if verifyErr != nil {
		t.Fatalf("record.VerifyRequestObject(request): %v", verifyErr)
	}
	if len(gotObj.Details) != 1 || gotObj.Details[0].Type != "agent_secret" || gotObj.Details[0].Identifier != "GRANT_ME" {
		t.Fatalf("authorization_details = %+v, want exactly one agent_secret detail naming GRANT_ME", gotObj.Details)
	}
	if gotObj.Reason != "need it for the build" {
		t.Fatalf("reason = %q, want the --reason text", gotObj.Reason)
	}
}

func fakeLoginHelper(t *testing.T, code string, states []string) string {
	t.Helper()
	return fakeLoginHelperAt(t, code, "", states)
}

func fakeLoginHelperAt(t *testing.T, code, verificationURI string, states []string) string {
	t.Helper()
	answers := make([]loginAnswer, len(states))
	for i, state := range states {
		answers[i] = loginAnswer{state: state}
	}
	return fakeLoginHelperAnswering(t, code, verificationURI, answers, nil)
}

const (
	dropRefused        = "the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch)"
	dropRefreshRefused = "the broker refused the machine login's refresh: it was revoked, lapsed, or its refresh token was reused"
	dropExpired        = "the launcher credential reached its expiry"
)

type loginAnswer struct {
	state   string
	held    bool
	refused bool
	dropped string
}

func (a loginAnswer) shape() string {
	var parts []string
	if a.held {
		parts = append(parts, "held")
	}
	if a.refused {
		parts = append(parts, "refused: "+a.dropped)
	}
	return strings.Join(parts, ", ")
}

type loginTrace struct {
	mu      sync.Mutex
	entries []string
}

func (tr *loginTrace) add(entry string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.entries = append(tr.entries, entry)
}

func (tr *loginTrace) list() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.entries)
}

func fakeLoginHelperAnswering(t *testing.T, code, verificationURI string, answers []loginAnswer, trace *loginTrace) string {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		reads := 0
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var req helper.Request
			_ = json.Unmarshal(line, &req)
			var resp helper.Response
			switch req.Op {
			case "login":
				resp = helper.Response{OK: true, Code: code, LoginState: "pending", VerificationURI: verificationURI}
			case "login-status":
				reads++
				answer := answers[min(reads, len(answers))-1]
				resp = helper.Response{OK: true, Code: code, LoginState: answer.state, CredentialHeld: answer.held, LoginRefused: answer.refused, CredentialDropped: answer.dropped}
				if trace != nil {
					entry := fmt.Sprintf("status %d: %s", reads, answer.state)
					if shape := answer.shape(); shape != "" {
						entry += " (" + shape + ")"
					}
					trace.add(entry)
				}
			}
			data, _ := json.Marshal(resp)
			_, _ = conn.Write(append(data, '\n'))
			conn.Close()
		}
	}()
	return sock
}

type tracedLogin struct {
	exit           int
	stdout, stderr string
	trace          []string
	backoffs       string
}

func tracedMachineLogin(t *testing.T, binary string, answers []loginAnswer) tracedLogin {
	t.Helper()
	trace := &loginTrace{}
	sock := fakeLoginHelperAnswering(t, "KQ7M-X4PZ", "", answers, trace)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /advance", func(w http.ResponseWriter, r *http.Request) {
		trace.add("backoff " + r.URL.Query().Get("by"))
		w.WriteHeader(http.StatusNoContent)
	})
	clockServer := httptest.NewServer(mux)
	t.Cleanup(clockServer.Close)
	backoffs := filepath.Join(t.TempDir(), "backoffs")
	stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(),
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock, "AGENT_SECRETS_APPROVE_URL=", backoffLogEnv + "=" + backoffs, backoffClockEnv + "=" + clockServer.URL + "/advance"},
		"machine", "login")
	logged, err := os.ReadFile(backoffs)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return tracedLogin{exit: exit, stdout: stdout, stderr: stderr, trace: trace.list(), backoffs: string(logged)}
}

// If this test fails because it is brittle, delete it.
func TestMachineLoginPrintsTheCodeAndWaits(t *testing.T) {
	t.Parallel()
	binary := buildRecordingBackoff(t)
	run := tracedMachineLogin(t, binary, []loginAnswer{{state: "pending"}, {state: "pending"}, {state: "issued"}})
	if run.exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q, the helper's answers and the sleeps between them %q", run.exit, run.stdout, run.stderr, run.trace)
	}
	want := "machine login code: KQ7M-X4PZ\nenter it on the Dispatch credential page\n"
	if run.stdout != want {
		t.Fatalf("stdout = %q, want %q", run.stdout, want)
	}
	if want := []string{"status 1: pending", "backoff 2s", "status 2: pending", "backoff 4s", "status 3: issued"}; !slices.Equal(run.trace, want) {
		t.Fatalf("the helper's answers and the sleeps between them, in order: %q; want %q", run.trace, want)
	}
	if want := "2s\n4s\n"; run.backoffs != want {
		t.Fatalf("pollBackoff recorded %q, want %q", run.backoffs, want)
	}

	for _, relogin := range []struct {
		name, shape string
		pending     loginAnswer
	}{
		{"held", "held", loginAnswer{state: "pending", held: true}},
		{"refused: dropRefused", "refused: " + dropRefused, loginAnswer{state: "pending", refused: true, dropped: dropRefused}},
		{"refused: dropRefreshRefused", "refused: " + dropRefreshRefused, loginAnswer{state: "pending", refused: true, dropped: dropRefreshRefused}},
		{"refused: dropExpired", "refused: " + dropExpired, loginAnswer{state: "pending", refused: true, dropped: dropExpired}},
	} {
		t.Run(relogin.name, func(t *testing.T) {
			run := tracedMachineLogin(t, binary, []loginAnswer{relogin.pending, {state: "denied"}})
			const wantStderr, wantBackoffs = "agent-secrets machine login: denied\n", "2s\n"
			wantTrace := []string{"status 1: pending (" + relogin.shape + ")", "backoff 2s", "status 2: denied"}
			if run.exit != 1 || run.stderr != wantStderr || !slices.Equal(run.trace, wantTrace) || run.backoffs != wantBackoffs {
				t.Fatalf("a re-login read pending (%s), then denied: exit %d, stdout %q, stderr %q, the helper's answers and the sleeps between them %q, pollBackoff recorded %q; want exit 1, stderr %q, %q, recorded %q",
					relogin.name, run.exit, run.stdout, run.stderr, run.trace, run.backoffs, wantStderr, wantTrace, wantBackoffs)
			}
		})
	}
}

func TestMachineLoginPrintsTheDispatchURLWhenApproveURLIsSet(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock := fakeLoginHelper(t, "KQ7M-X4PZ", []string{"issued"})
	stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(),
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock, "AGENT_SECRETS_APPROVE_URL=https://dispatch.example/"},
		"machine", "login")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	want := "machine login code: KQ7M-X4PZ\nenter it at https://dispatch.example/credentials/machine (AGENT_SECRETS_APPROVE_URL names its origin) — approve only if the code matches this terminal\n"
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
}

func TestMachineLoginPrintsTheBrokersVerificationURI(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock := fakeLoginHelperAt(t, "KQ7M-X4PZ", "https://dispatch.example/credentials/machine", []string{"issued"})
	for _, tc := range []struct{ approve, want string }{
		{"", "machine login code: KQ7M-X4PZ\nenter it at https://dispatch.example/credentials/machine — approve only if the code matches this terminal\n"},
		{"https://other.example", "machine login code: KQ7M-X4PZ\nenter it at https://other.example/credentials/machine (AGENT_SECRETS_APPROVE_URL names its origin) — approve only if the code matches this terminal\n"},
	} {
		stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(),
			[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock, "AGENT_SECRETS_APPROVE_URL=" + tc.approve}, "machine", "login")
		if exit != 0 || stdout != tc.want {
			t.Fatalf("AGENT_SECRETS_APPROVE_URL=%q: exit %d stdout %q stderr %q; want %q", tc.approve, exit, stdout, stderr, tc.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestMachineLoginStatusExitsZeroOnlyWhileACredentialIsHeld(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	const held = "the helper still holds the launcher credential an earlier login issued"
	const prefix = "agent-secrets machine login-status: "
	const unknown = prefix + "the helper does not know when the launcher credential expires (it, or its broker, is older than this client)\n"
	expires := time.Now().Add(50 * time.Hour).UTC().Truncate(time.Second)
	expiresAt := expires.Format(time.RFC3339)
	const left = "(in LEFT)"
	for _, tc := range []struct {
		name   string
		resp   helper.Response
		want   string
		exit   int
		remedy bool
		stderr string
	}{
		{name: "issued", resp: helper.Response{LoginState: "issued"}, want: "issued\n", stderr: unknown},
		{name: "issued with its expiry", resp: helper.Response{LoginState: "issued", CredentialHeld: true, CredentialExpiresAt: expiresAt}, want: "issued\n",
			stderr: prefix + "the machine login renews itself; without a refresh it lapses at " + expiresAt + " " + left + "\n"},
		{name: "pending", resp: helper.Response{LoginState: "pending"}, want: "pending\n", exit: 1},
		{name: "denied", resp: helper.Response{LoginState: "denied"}, want: "denied\n", exit: 1, remedy: true},
		{name: "expired", resp: helper.Response{LoginState: "expired"}, want: "expired\n", exit: 1, remedy: true},
		{name: "none", resp: helper.Response{}, want: "none\n", exit: 1, remedy: true,
			stderr: prefix + "no machine login since the helper started, and none kept on this machine; run: agent-secrets machine login, and have a human approve it\n"},
		{name: "none, in identity mode", resp: helper.Response{MachineIdentity: true}, want: "none\n", exit: 1,
			stderr: prefix + "no machine login since the helper started, and none kept on this machine; the helper's trade loop is trading this machine's identity for a new credential\n"},
		{name: "dropped at its expiry, in identity mode", resp: helper.Response{LoginState: "expired", LoginRefused: true, CredentialDropped: "the launcher credential reached its expiry", MachineIdentity: true},
			want: "expired\n", exit: 1,
			stderr: prefix + "the launcher credential reached its expiry; the helper's trade loop is trading this machine's identity for a new credential\n"},
		{name: "a live credential, the trade loop stopped", resp: helper.Response{LoginState: "issued", CredentialHeld: true, CredentialExpiresAt: expiresAt, MachineIdentity: true, IdentityStopped: true},
			want: "issued\n",
			stderr: prefix + "nothing renews the launcher credential, which lapses at " + expiresAt + " " + left + ", and no session enrols under this machine's credential after that; " +
				"the helper stopped trading this machine's identity, and its log gives the reason; restart agent-secrets-helper once that is fixed\n"},
		{name: "a live credential, the trade loop running", resp: helper.Response{LoginState: "issued", CredentialHeld: true, CredentialExpiresAt: expiresAt, MachineIdentity: true},
			want:   "issued\n",
			stderr: prefix + "the helper's trade loop renews the launcher credential; without a trade it lapses at " + expiresAt + " " + left + "\n"},
		{name: "dropped, the trade loop stopped", resp: helper.Response{LoginState: "expired", LoginRefused: true, CredentialDropped: "the launcher credential reached its expiry", MachineIdentity: true, IdentityStopped: true},
			want: "expired\n", exit: 1,
			stderr: prefix + "the launcher credential reached its expiry; the helper stopped trading this machine's identity, and its log gives the reason; restart agent-secrets-helper once that is fixed\n"},
		{name: "pending beside a refused credential", resp: helper.Response{LoginState: "pending", LoginRefused: true}, want: "pending\n", exit: 1},
		{name: "pending beside a held credential", resp: helper.Response{LoginState: "pending", CredentialHeld: true}, want: "issued\n",
			stderr: prefix + "a machine login is waiting for approval (code KQ7M-X4PZ); " + held + "\n" + unknown},
		{name: "expired beside a held credential", resp: helper.Response{LoginState: "expired", CredentialHeld: true}, want: "issued\n",
			stderr: prefix + "the most recent machine login (code KQ7M-X4PZ) expired before anyone approved it; " + held + "\n" + unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.resp.OK, tc.resp.Code = true, "KQ7M-X4PZ"
			sock, reqs := fakeHelper(t, tc.resp)
			before := time.Now()
			stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(),
				[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock}, "machine", "login-status")
			after := time.Now()
			if exit != tc.exit || stdout != tc.want {
				t.Fatalf("exit = %d stdout = %q, want exit %d stdout %q (stderr=%q)", exit, stdout, tc.exit, tc.want, stderr)
			}
			if got := strings.Contains(stderr, "run: agent-secrets machine login"); got != tc.remedy {
				t.Fatalf("stderr = %q, want the login remedy: %v", stderr, tc.remedy)
			}
			if want := expiryLines(tc.stderr, left, expires, before, after); tc.stderr != "" && !slices.Contains(want, stderr) {
				t.Fatalf("stderr = %q, want one of %q", stderr, want)
			}
			if req := <-reqs; req.Op != "login-status" || len(reqs) != 0 {
				t.Fatalf("helper calls: first %q, %d more; want one login-status", req.Op, len(reqs))
			}
		})
	}
}

func expiryLines(want, left string, expires, before, after time.Time) []string {
	if !strings.Contains(want, left) {
		return []string{want}
	}
	var lines []string
	for d := expires.Sub(after).Truncate(time.Minute); d <= expires.Sub(before); d += time.Minute {
		lines = append(lines, strings.Replace(want, left, "(in "+roughDuration(d)+")", 1))
	}
	return lines
}

func TestCredentialExpiryLine(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	machineLogin, identity := cipherclient.FailureNoMachineLogin, cipherclient.FailureIdentityLapsed
	for _, tc := range []struct {
		expiresAt string
		failure   cipherclient.Failure
		want      string
	}{
		{"2026-10-10T11:59:30Z", machineLogin, "the machine login renews itself; without a refresh it lapses at 2026-10-10T11:59:30Z (in 6d23h59m)"},
		{"2026-10-10T11:59:30Z", identity, "the helper's trade loop renews the launcher credential; without a trade it lapses at 2026-10-10T11:59:30Z (in 6d23h59m)"},
		{"2026-10-10T11:59:30Z", cipherclient.FailureIdentityStopped, "nothing renews the launcher credential, which lapses at 2026-10-10T11:59:30Z (in 6d23h59m), and no session enrols under this machine's credential after that; the helper stopped trading this machine's identity, and its log gives the reason; restart agent-secrets-helper once that is fixed"},
		{"2026-10-03T12:00:00Z", cipherclient.FailureIdentityStopped, "the launcher credential expired at 2026-10-03T12:00:00Z; the helper stopped trading this machine's identity, and its log gives the reason; restart agent-secrets-helper once that is fixed"},
		{"2026-10-03T15:05:00Z", machineLogin, "the machine login renews itself; without a refresh it lapses at 2026-10-03T15:05:00Z (in 3h5m)"},
		{"2026-10-03T12:00:40Z", machineLogin, "the machine login renews itself; without a refresh it lapses at 2026-10-03T12:00:40Z (in 0m)"},
		{"2026-10-03T12:00:00Z", machineLogin, "the launcher credential expired at 2026-10-03T12:00:00Z; run: agent-secrets machine login, and have a human approve it"},
		{"2026-10-03T12:00:00Z", identity, "the launcher credential expired at 2026-10-03T12:00:00Z; the helper's trade loop is trading this machine's identity for a new credential"},
		{"", machineLogin, "the helper does not know when the launcher credential expires (it, or its broker, is older than this client)"},
		{"next tuesday", machineLogin, `the helper reported an unreadable launcher credential expiry "next tuesday"`},
	} {
		if got := credentialExpiry(tc.expiresAt, now, tc.failure); got != tc.want {
			t.Errorf("credentialExpiry(%q, %v) = %q, want %q", tc.expiresAt, tc.failure, got, tc.want)
		}
	}
}

func TestEnrollHelperPrintsEnrollmentID(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true, EnrollmentID: "enr-box-1", LeaseExpires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	keyDir := t.TempDir()
	stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", keyDir,
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock},
		"enroll", "--helper", "--runtime-id", "box-1", "--thumbprint", "tp-box")
	if exit != 0 {
		t.Fatalf("enroll --helper exit = %d: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if stdout != "enr-box-1\n" {
		t.Fatalf("stdout = %q, want the bare enrollment id", stdout)
	}
	data, err := os.ReadFile(filepath.Join(keyDir, "enrollment"))
	if err != nil || strings.TrimSpace(string(data)) != "enr-box-1" {
		t.Fatalf("enrollment file: err=%v content=%q", err, string(data))
	}
}

func TestUnenrollHelperSucceeds(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true})
	stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(),
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock}, "unenroll", "--helper", "--enrollment", "enr-box-1")
	if exit != 0 {
		t.Fatalf("unenroll --helper exit = %d: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want nothing on success", stdout)
	}
}

func TestEnrollHelperFlagValidation(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := t.TempDir()

	if _, stderr, exit := runAgentSecrets(t, binary, "http://unused", keyDir, nil,
		"enroll", "--runtime-id", "box-1", "--thumbprint", "tp-box"); exit != exitUsageError {
		t.Fatalf("enroll without --helper exit = %d, want a usage error: %s", exit, stderr)
	}
	if _, stderr, exit := runAgentSecrets(t, binary, "http://unused", keyDir, nil,
		"unenroll", "--enrollment", "enr-1"); exit != exitUsageError {
		t.Fatalf("unenroll without --helper exit = %d, want a usage error: %s", exit, stderr)
	}
}

func TestRequestAndExecFormSendSessionIDWithFallbackOrder(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)
	clearFallbacks := []string{"ENVOY_SESSION_ID=", "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID="}

	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir,
		append([]string{"OMP_SESSION_ID=sess-request-123"}, clearFallbacks...), "request", "GRANT_ME")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if got := counters.sessionID(); got != "sess-request-123" {
		t.Fatalf("request form session_id = %q, want %q", got, "sess-request-123")
	}

	stdout, stderr, exit = runAgentSecrets(t, binary, broker.URL, keyDir,
		append([]string{"OMP_SESSION_ID=sess-exec-456"}, clearFallbacks...), "GRANT_ME", "--", "true")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if got := counters.sessionID(); got != "sess-exec-456" {
		t.Fatalf("exec form session_id = %q, want %q", got, "sess-exec-456")
	}

	stdout, stderr, exit = runAgentSecrets(t, binary, broker.URL, keyDir,
		[]string{"OMP_SESSION_ID=", "ENVOY_SESSION_ID=sess-envoy-789", "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID="},
		"request", "GRANT_ME")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if got := counters.sessionID(); got != "sess-envoy-789" {
		t.Fatalf("request form fallback session_id = %q, want %q", got, "sess-envoy-789")
	}
}

func TestRequestSessionIDCodex(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestHarness).
	cases := []struct {
		name          string
		claude, codex string
		nearest       string
		omp           string
		want          string
	}{
		{"CODEX_THREAD_ID alone", "", "thread-codex", "", "", "thread-codex"},
		{"Codex nearer than Claude Code", "sess-claude", "thread-codex", "codex", "", "thread-codex"},
		{"Claude Code nearer than Codex", "sess-claude", "thread-codex", "claude", "", "sess-claude"},
		{"neither found: Claude Code, as before", "sess-claude", "thread-codex", "", "", "sess-claude"},
		{"OMP_SESSION_ID when Oh My Pi is nearer", "", "thread-codex", "omp", "sess-omp", "sess-omp"},
		{"CODEX_THREAD_ID when Codex is nearer than Oh My Pi", "", "thread-codex", "codex", "sess-omp", "thread-codex"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("OMP_SESSION_ID", c.omp)
			t.Setenv("ENVOY_SESSION_ID", "")
			t.Setenv("CLAUDE_CODE_SESSION_ID", c.claude)
			t.Setenv("CODEX_THREAD_ID", c.codex)
			saved := nearestHarness
			nearestHarness = func(...string) string { return c.nearest }
			t.Cleanup(func() { nearestHarness = saved })
			if got := requestSessionID(); got != c.want {
				t.Fatalf("requestSessionID() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestRequestSessionIDFallbackOrder(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	cases := []struct {
		name               string
		omp, envoy, claude string
		want               string
	}{
		{"OMP_SESSION_ID alone", "sess-omp", "", "", "sess-omp"},
		{"OMP_SESSION_ID wins over the others", "sess-omp", "sess-envoy", "sess-claude", "sess-omp"},
		{"ENVOY_SESSION_ID when OMP_SESSION_ID is unset", "", "sess-envoy", "sess-claude", "sess-envoy"},
		{"CLAUDE_CODE_SESSION_ID when the first two are unset", "", "", "sess-claude", "sess-claude"},
		{"empty when none is set", "", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("OMP_SESSION_ID", c.omp)
			t.Setenv("ENVOY_SESSION_ID", c.envoy)
			t.Setenv("CLAUDE_CODE_SESSION_ID", c.claude)
			t.Setenv("CODEX_THREAD_ID", "")
			if got := requestSessionID(); got != c.want {
				t.Fatalf("requestSessionID() = %q, want %q", got, c.want)
			}
		})
	}
}
