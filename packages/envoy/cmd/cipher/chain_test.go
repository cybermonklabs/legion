package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const chainValue = "chain-test-value"

type chainBroker struct {
	server *httptest.Server

	mu           sync.Mutex
	settings     map[string]any
	refuse       bool
	oldRequests  bool
	pending      bool
	exchanges    []url.Values
	enrollments  int
	thumbprints  map[string]string
	ended        map[string]bool
	signedBy     []string
	calls        int
	proofInvalid bool
	selfReads    int
	polledBy     []string
	releasedTo   []string

	beforeReleaseReply func()
}

func (b *chainBroker) writeNotLive(w http.ResponseWriter) {
	b.mu.Lock()
	legacy := b.proofInvalid
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	if legacy {
		_, _ = w.Write([]byte(`{"code":"PROOF_INVALID","error":"proof invalid: not live"}`))
		return
	}
	_, _ = w.Write([]byte(`{"code":"ENROLLMENT_NOT_LIVE","error":"this enrollment is not live"}`))
}

func (b *chainBroker) answerNotLiveAsProofInvalid() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.proofInvalid = true
}

func (b *chainBroker) pinKey(enrollmentID, thumbprint string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.thumbprints[enrollmentID] = thumbprint
}

func (b *chainBroker) selfReadCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.selfReads
}

func storeSettings(store, google string) map[string]any {
	settings := map[string]any{}
	switch store {
	case "aws":
		settings = map[string]any{"store": aws.Name, "secrets_prefix": policytest.Prefix}
		for name, value := range awsTestSettings().Fields {
			settings[name] = value
		}
	case "gcp":
		settings = map[string]any{"store": gcp.Name, "secrets_prefix": testGCPPrefix, "kms_key_name": testKMSKeyName,
			"gcp_project": testGCPProject}
	case "memory":
		settings = map[string]any{"store": memory.Name, "secrets_prefix": policytest.Prefix, "memory_secrets_file": "/srv/agent-secrets/memory.json"}
	case "onepassword":
		settings = map[string]any{"store": onepassword.Name, "secrets_prefix": testOnePasswordPrefix, "onepassword_vault": testOnePasswordVault}
	}
	if google != "" {
		settings["google_exchange_audience"] = google
	}
	return settings
}

func newChainBroker(t *testing.T, settings map[string]any) *chainBroker {
	t.Helper()
	b := &chainBroker{settings: settings, thumbprints: map[string]string{}, ended: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, _ *http.Request) {
		b.mu.Lock()
		settings := maps.Clone(b.settings)
		b.mu.Unlock()
		writeJSON(w, settings)
	})
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "the exchange did not parse", http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		b.exchanges = append(b.exchanges, r.PostForm)
		n, refuse := len(b.exchanges), b.refuse
		b.mu.Unlock()
		if refuse {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_request","error_description":"The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: exchange: no entry lists this identity: no entry lists the Google account machine@example.iam.gserviceaccount.com."}`))
			return
		}
		writeJSON(w, map[string]any{
			"access_token": fmt.Sprintf("access-token-%d", n), "token_type": "DPoP", "expires_in": 3600,
			"credential_id": fmt.Sprintf("credential-%d", n), "credential_expires_at": "2099-01-01T00:00:00Z",
		})
	})
	mux.HandleFunc("POST /v1/enrollments", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Thumbprint string `json:"thumbprint"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.enrollments++
		id := fmt.Sprintf("machine-enrollment-%d", b.enrollments)
		b.thumbprints[id] = body.Thumbprint
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": id})
	})
	mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, r *http.Request) {
		eid := proofEID(r)
		b.mu.Lock()
		b.selfReads++
		ended, thumbprint := b.ended[eid], b.thumbprints[eid]
		b.mu.Unlock()
		if thumbprint != "" {
			verifier := &proof.Verifier{Skew: time.Minute,
				Lookup: func(context.Context, string) (proof.Enrollment, bool, error) {
					return proof.Enrollment{Thumbprint: thumbprint}, true, nil
				},
				Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil }}
			if _, err := verifier.Verify(r.Context(), r.Header.Get("Proof"), http.MethodGet, b.URL()+"/v1/enrollments/self", time.Now()); err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "PROOF_INVALID", "error": err.Error()})
				return
			}
		}
		if ended {
			b.writeNotLive(w)
			return
		}
		writeJSON(w, map[string]any{"enrollment_id": eid, "kind": "session", "lease_expires_at": time.Now().Add(time.Hour), "grants": []any{}})
	})
	mux.HandleFunc("POST /v1/enrollments/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		ended := b.ended[r.PathValue("id")]
		b.mu.Unlock()
		if ended {
			b.writeNotLive(w)
			return
		}
		writeJSON(w, map[string]any{"lease_expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		eid := proofEID(r)
		var body struct {
			Request    string `json:"request"`
			FreshGrant bool   `json:"fresh_grant"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.signedBy = append(b.signedBy, eid)
		ended, thumbprint := b.ended[eid], b.thumbprints[eid]
		freshGrant := body.FreshGrant && !b.oldRequests
		pending := b.pending
		b.mu.Unlock()
		if ended {
			b.writeNotLive(w)
			return
		}
		if thumbprint != "" {
			object, err := record.VerifyRequestObject(body.Request, b.URL(), time.Minute, time.Now())
			if err != nil || object.Thumbprint != thumbprint {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"REQUEST_INVALID","error":"iss is not this enrollment's own key"}`))
				return
			}
		}
		answer := map[string]any{
			"request_id": "req-chain", "state": "granted",
			"secrets":  []map[string]string{{"name": "TEST_KEY", "decision": "automatic"}},
			"grant_id": "grant-chain", "record_id": nil, "approver": nil,
		}
		if pending {
			answer["state"] = "pending"
			answer["grant_id"] = nil
		}
		if freshGrant {
			answer["fresh_grant"] = true
		}
		writeJSON(w, answer)
	})
	mux.HandleFunc("GET /v1/requests/req-chain", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.polledBy = append(b.polledBy, proofEID(r))
		b.mu.Unlock()
		writeJSON(w, map[string]any{"request_id": "req-chain", "state": "granted", "grant_id": "grant-chain"})
	})
	mux.HandleFunc("POST /v1/grants/grant-chain/values", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.releasedTo = append(b.releasedTo, proofEID(r))
		beforeReply := b.beforeReleaseReply
		b.mu.Unlock()
		if beforeReply != nil {
			beforeReply()
		}
		writeJSON(w, map[string]any{"values": map[string]string{"TEST_KEY": chainValue}, "expires_at": time.Now().Add(time.Hour)})
	})
	b.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.calls++
		b.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	b.server.Start()
	t.Cleanup(b.server.Close)
	return b
}

func (b *chainBroker) URL() string { return b.server.URL }

func (b *chainBroker) refuseExchanges() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refuse = true
}

func (b *chainBroker) setSettings(settings map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settings = settings
}

func (b *chainBroker) endEnrollment(enrollmentID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ended[enrollmentID] = true
}

func (b *chainBroker) thumbprintOf(enrollmentID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.thumbprints[enrollmentID]
}

func (b *chainBroker) exchanged() []url.Values {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.exchanges)
}

func (b *chainBroker) enrolled() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.enrollments
}

func (b *chainBroker) requestsSignedBy() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.signedBy)
}

func (b *chainBroker) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func proofEID(r *http.Request) string {
	parts := strings.Split(r.Header.Get("Proof"), ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		EnrollmentID string `json:"eid"`
	}
	_ = json.Unmarshal(payload, &claims)
	return claims.EnrollmentID
}

func chainBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets"})
}

const chainPeerPatience = "5m"

func chainPatientBinary(t *testing.T) string {
	t.Helper()
	return buildRecordingBackoff(t)
}

func writeProjectedToken(t *testing.T, path string, aud ...string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"aud": aud, "sub": "system:serviceaccount:legion:worker"})
	if err != nil {
		t.Fatal(err)
	}
	jwt := "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".c2lnbmF0dXJl"
	if err := os.WriteFile(path, []byte(jwt+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

type chainRig struct {
	t                    *testing.T
	binary               string
	home, runtime, state string
	env                  map[string]string
	// wrap, when set, makes the command that runs the binary with its arguments.
	wrap func(binary string, args ...string) *exec.Cmd
}

func newChainRig(t *testing.T, binary string, broker *chainBroker) *chainRig {
	t.Helper()
	r := &chainRig{t: t, binary: binary, home: t.TempDir(), runtime: shortTempDir(t), state: t.TempDir()}
	r.env = map[string]string{
		"HOME": r.home, "XDG_RUNTIME_DIR": r.runtime, "XDG_STATE_HOME": r.state, "PATH": "/usr/bin:/bin",
		"GCE_METADATA_HOST": testport.Refused(t),
	}
	if broker != nil {
		r.env["AGENT_SECRETS_URL"] = broker.URL()
	}
	return r
}

func (r *chainRig) withMetadata() *gcptest.MetadataServer {
	r.t.Helper()
	m, host := gcptest.ServeMetadata(r.t, "machine@example.iam.gserviceaccount.com")
	r.env["GCE_METADATA_HOST"] = host
	return m
}

func (r *chainRig) keyDir() string       { return filepath.Join(r.runtime, "agent-secrets") }
func (r *chainRig) machineCache() string { return filepath.Join(r.state, "agent-secrets", "machine") }

func (r *chainRig) getenv(name string) string { return r.env[name] }

func (r *chainRig) command(args ...string) *exec.Cmd {
	cmd := exec.Command(r.binary, args...)
	if r.wrap != nil {
		cmd = r.wrap(r.binary, args...)
	}
	cmd.Env = nil
	for _, name := range slices.Sorted(maps.Keys(r.env)) {
		cmd.Env = append(cmd.Env, name+"="+r.env[name])
	}
	return cmd
}

func (r *chainRig) run(args ...string) (code int, stdout, stderr string) {
	r.t.Helper()
	cmd := r.command(args...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			r.t.Fatalf("run agent-secrets %v: %v", args, err)
		}
	}
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

func TestTheCLIKeepsItsKeyDirSigner(t *testing.T) {
	t.Parallel()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	rig := newChainRig(t, chainBinary(t), broker)
	rig.env["AGENT_SECRETS_MACHINE_IDENTITY"] = "token-file"
	rig.env["CIPHER_TOKEN_FILE"] = filepath.Join(t.TempDir(), "missing")
	if code, _, _ := rig.use(); code == 0 || len(broker.requestsSignedBy()) != 0 {
		t.Fatal("the CLI used a credential before the key-directory signer was installed")
	}
	writeSessionFiles(t, rig.keyDir(), "launcher-enrollment")
	rig.mustUse()
	if signed := broker.requestsSignedBy(); !slices.Equal(signed, []string{"launcher-enrollment"}) {
		t.Fatalf("request signers = %v, want the key-directory enrollment", signed)
	}
	if exchanges := len(broker.exchanged()); exchanges != 0 {
		t.Fatalf("key-directory signer made %d exchanges", exchanges)
	}
}

func TestABoundGrantRejectsAReplacedKeyDirectory(t *testing.T) {
	t.Parallel()
	original := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	alternate := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	rig := newChainRig(t, chainBinary(t), original)
	first, second := t.TempDir(), t.TempDir()
	writeSessionFiles(t, first, "original-enrollment")
	writeSessionFiles(t, second, "replacement-enrollment")
	rig.env["AGENT_SECRETS_KEY_DIR"] = first
	binding, _ := rig.requireBindingReport(original.URL(), "key-dir", "")
	use := append([]string{"TEST_KEY", "--identity-binding", binding}, useArgs[1:]...)
	if code, stdout, _ := rig.run(use...); code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) {
		t.Fatalf("the matching launcher did not run the command: exit %d", code)
	}
	onlyOriginal := func() bool {
		return slices.Equal(original.requestsSignedBy(), []string{"original-enrollment"}) && len(alternate.requestsSignedBy()) == 0
	}
	rig.env["AGENT_SECRETS_KEY_DIR"] = second
	for _, fixture := range []struct{ broker, reason string }{
		{alternate.URL(), "the selected broker changed before the broker request"},
		{original.URL(), "the selected key directory changed before the broker request"},
	} {
		rig.env["AGENT_SECRETS_URL"] = fixture.broker
		code, stdout, stderr := rig.run(use...)
		if code == 0 || stdout != "" || !strings.Contains(stderr, fixture.reason) || !onlyOriginal() {
			t.Fatalf("replacement did not refuse with %q before requesting a grant: exit %d", fixture.reason, code)
		}
	}
	rig.env["AGENT_SECRETS_KEY_DIR"] = first
	writeSessionFiles(t, first, "replacement-enrollment")
	code, stdout, stderr := rig.run(use...)
	if code == 0 || stdout != "" || !strings.Contains(stderr, "the selected key directory changed") || !onlyOriginal() {
		t.Fatalf("replacing the signer at the same path did not refuse before requesting a grant: exit %d", code)
	}

	writeSessionFiles(t, first, "aliased-enrollment")
	for _, name := range []string{keyFile, enrollmentFile} {
		data, err := os.ReadFile(filepath.Join(first, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(second, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "key-dir")
	if err := os.Symlink(first, link); err != nil {
		t.Fatal(err)
	}
	rig.env["AGENT_SECRETS_KEY_DIR"] = link
	use[2], _ = rig.requireBindingReport(original.URL(), "key-dir", "")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = rig.run(use...)
	if code == 0 || stdout != "" || !strings.Contains(stderr, "the selected key directory changed") || !onlyOriginal() {
		t.Fatalf("repointing the directory link did not refuse before requesting a grant: exit %d", code)
	}
}

func TestABoundGrantRefusesAnOlderBrokersExistingGrant(t *testing.T) {
	t.Parallel()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	broker.mu.Lock()
	broker.oldRequests = true
	broker.mu.Unlock()
	rig := newChainRig(t, chainBinary(t), broker)
	writeSessionFiles(t, rig.keyDir(), "launcher-enrollment")
	rig.mustUse()

	binding, _ := rig.requireBindingReport(broker.URL(), "key-dir", "")
	use := append([]string{"TEST_KEY", "--identity-binding", binding}, useArgs[1:]...)
	code, stdout, stderr := rig.run(use...)
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if code != 1 || stdout != "" || !strings.Contains(stderr, "broker did not confirm a fresh grant") {
		t.Errorf("bound request exited %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if !slices.Equal(broker.releasedTo, []string{"launcher-enrollment"}) || len(broker.polledBy) != 0 ||
		!slices.Equal(broker.signedBy, []string{"launcher-enrollment", "launcher-enrollment"}) {
		t.Errorf("created as %v, polled as %v, and released to %v; only the unbound call may release values", broker.signedBy, broker.polledBy, broker.releasedTo)
	}
}

func TestABoundGrantPollsAndReleasesWithTheSelectedSignIn(t *testing.T) {
	t.Parallel()
	rig, broker := signInRig(t, chainBinary(t))
	broker.mu.Lock()
	broker.pending = true
	broker.mu.Unlock()
	const enrollment = "signin-enrollment"
	binding, _ := rig.requireBindingReport(broker.URL(), "sign-in", enrollment)
	code, stdout, stderr := rig.run("TEST_KEY", "--identity-binding", binding, "--wait", "10s", "--", "sh", "-c", "echo ${#TEST_KEY}")
	if code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) {
		t.Fatalf("bound pending request exited %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	want := []string{enrollment}
	if !slices.Equal(broker.signedBy, want) || !slices.Equal(broker.polledBy, want) || !slices.Equal(broker.releasedTo, want) {
		t.Errorf("created as %v, polled as %v, and released to %v; want %v for each", broker.signedBy, broker.polledBy, broker.releasedTo, want)
	}
}

func TestABoundGrantRejectsAReplacedMachineEnrollment(t *testing.T) {
	t.Parallel()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	rig := newChainRig(t, chainBinary(t), broker)
	metadata := rig.withMetadata()
	rig.writeMachineCacheFixture("original-machine")
	binding, _ := rig.requireBindingReport(broker.URL(), "machine", "")
	use := append([]string{"TEST_KEY", "--identity-binding", binding}, useArgs[1:]...)
	if code, stdout, _ := rig.run(use...); code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) {
		t.Fatalf("the matching machine did not run the command: exit %d", code)
	}
	broker.endEnrollment("original-machine")
	if code, stdout, stderr := rig.run(use...); code == 0 || stdout != "" ||
		!strings.Contains(stderr, "the selected machine enrollment is no longer live") {
		t.Fatalf("the lapsed binding enrolled a new signer or ran the command: exit %d", code)
	}
	rig.writeMachineCacheFixture("replacement-machine")
	code, stdout, stderr := rig.run(use...)
	signed := broker.requestsSignedBy()
	if code == 0 || stdout != "" || !strings.Contains(stderr, "the selected machine enrollment changed") ||
		!slices.Equal(signed, []string{"original-machine", "original-machine"}) {
		t.Fatalf("the replacement machine did not refuse before the grant: exit %d, request signers %v", code, signed)
	}
	if err := os.Remove(filepath.Join(rig.machineCache(), "enrollment")); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := rig.run(use...); code == 0 || stdout != "" ||
		!strings.Contains(stderr, "the selected machine enrollment changed") ||
		broker.enrolled() != 0 || len(broker.exchanged()) != 0 || metadata.IdentityRequests() != 0 ||
		!slices.Equal(broker.requestsSignedBy(), signed) {
		t.Fatalf("a bound machine enrolled, traded, or contacted the grant endpoint using an unbound signer: exit %d", code)
	}
}

func TestAColdMachineCanEnrollWithoutABoundGrant(t *testing.T) {
	t.Parallel()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	rig := newChainRig(t, chainBinary(t), broker)
	metadata := rig.withMetadata()
	code, stdout, stderr := rig.run("identity", "--source", "--binding")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "there is no machine enrollment to bind") ||
		broker.enrolled() != 0 || len(broker.exchanged()) != 0 || metadata.IdentityRequests() != 0 {
		t.Fatalf("the cold identity probe did not refuse without enrollment: exit %d", code)
	}
	rig.mustUse()
	if signed := broker.requestsSignedBy(); broker.enrolled() != 1 ||
		!slices.Equal(signed, []string{"machine-enrollment-1"}) {
		t.Fatalf("the ordinary command did not perform first enrollment: grant signers %v", signed)
	}
}

func TestABoundGrantChecksTheHelperThatSignsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		changedCall int
	}{
		{name: "same-signer", changedCall: -1},
		{name: "request-object-signer-changes", changedCall: 2},
		{name: "proof-signer-changes", changedCall: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
			rig := newChainRig(t, chainBinary(t), broker)
			socket := filepath.Join(shortTempDir(t), "helper.sock")
			fakeHelperAnswering(t, socket, func(call int) helper.Response {
				enrollment, binding := "original-helper", "fixture-original"
				if call == tc.changedCall {
					enrollment, binding = "replacement-helper", "fixture-replacement"
				}
				claims, _ := json.Marshal(map[string]string{"eid": enrollment})
				return helper.Response{
					OK: true, Proof: "x." + base64.RawURLEncoding.EncodeToString(claims) + ".x",
					RequestObject: "fixture-signed-object", SignerBinding: binding,
				}
			})
			rig.env["AGENT_SECRETS_HELPER_SOCK"] = socket
			binding, _ := rig.requireBindingReport(broker.URL(), "helper", "")
			use := append([]string{"TEST_KEY", "--identity-binding", binding}, useArgs[1:]...)
			code, stdout, stderr := rig.run(use...)
			signed := broker.requestsSignedBy()
			if tc.changedCall >= 0 {
				if code == 0 || stdout != "" || !strings.Contains(stderr, errHelperSelectionChanged.Error()) || len(signed) != 0 {
					t.Fatalf("a helper change during signing did not refuse before the grant: exit %d, request signers %v", code, signed)
				}
			} else if code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) ||
				!slices.Equal(signed, []string{"original-helper"}) {
				t.Fatalf("the matching helper did not issue the grant: exit %d, request signers %v", code, signed)
			}
		})
	}
}

func TestABoundGrantRefusesAHelperReplacementDuringRelease(t *testing.T) {
	t.Parallel()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	rig := newChainRig(t, chainBinary(t), broker)
	socket := filepath.Join(shortTempDir(t), "helper.sock")
	replaced := make(chan struct{})
	replaceOnce := sync.OnceFunc(func() { close(replaced) })
	broker.mu.Lock()
	broker.beforeReleaseReply = replaceOnce
	broker.mu.Unlock()
	fakeHelperAnswering(t, socket, func(int) helper.Response {
		enrollment, binding := "original-helper", "fixture-original"
		select {
		case <-replaced:
			enrollment, binding = "replacement-helper", "fixture-replacement"
		default:
		}
		claims, _ := json.Marshal(map[string]string{"eid": enrollment})
		return helper.Response{
			OK: true, Proof: "x." + base64.RawURLEncoding.EncodeToString(claims) + ".x",
			RequestObject: "fixture-signed-object", SignerBinding: binding,
		}
	})
	rig.env["AGENT_SECRETS_HELPER_SOCK"] = socket
	binding, _ := rig.requireBindingReport(broker.URL(), "helper", "")
	childStarted := filepath.Join(t.TempDir(), "child-started")
	code, stdout, stderr := rig.run("TEST_KEY", "--identity-binding", binding, "--", "sh", "-c",
		`: > "$1"; echo "${#TEST_KEY}"`, "sh", childStarted)
	broker.mu.Lock()
	releasedTo := slices.Clone(broker.releasedTo)
	broker.mu.Unlock()
	if !slices.Equal(releasedTo, []string{"original-helper"}) {
		t.Fatalf("broker released to %v, want one release to the original helper", releasedTo)
	}
	if code != 1 || stdout != "" || !strings.Contains(stderr, "selected helper session changed") {
		t.Errorf("a helper replacement during release was not refused: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(childStarted); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the credential consumer started after the helper changed: file status %v", err)
	}
}

type replaceHelperOnLaunchDiagnostic struct{ marker string }

func (w replaceHelperOnLaunchDiagnostic) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("agent-secrets: TEST_KEY from ")) {
		if err := os.WriteFile(w.marker, nil, 0o600); err != nil {
			return 0, err
		}
	}
	return os.Stderr.Write(p)
}

func TestABoundGrantRechecksTheHelperAfterTheLaunchDiagnostic(t *testing.T) {
	const markerVar = "AGENT_SECRETS_TEST_REPLACE_HELPER_ON_DIAGNOSTIC"
	if marker := os.Getenv(markerVar); marker != "" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Exit(cmdExec(args, os.Stdout, replaceHelperOnLaunchDiagnostic{marker: marker}))
	}
	t.Parallel()
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	rig := newChainRig(t, chainBinary(t), broker)
	dir := t.TempDir()
	replaced := filepath.Join(dir, "helper-replaced")
	socket := filepath.Join(shortTempDir(t), "helper.sock")
	fakeHelperAnswering(t, socket, func(int) helper.Response {
		enrollment, binding := "original-helper", "fixture-original"
		if _, err := os.Stat(replaced); err == nil {
			enrollment, binding = "replacement-helper", "fixture-replacement"
		}
		claims, _ := json.Marshal(map[string]string{"eid": enrollment})
		return helper.Response{
			OK: true, Proof: "x." + base64.RawURLEncoding.EncodeToString(claims) + ".x",
			RequestObject: "fixture-signed-object", SignerBinding: binding,
		}
	})
	rig.env["AGENT_SECRETS_HELPER_SOCK"] = socket
	binding, _ := rig.requireBindingReport(broker.URL(), "helper", "")
	// Re-enter this test in a child so cmdExec can run the actual exec syscall.
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rig.binary = binary
	rig.env[markerVar] = replaced
	childStarted := filepath.Join(dir, "child-started")
	code, stdout, stderr := rig.run("-test.run=^TestABoundGrantRechecksTheHelperAfterTheLaunchDiagnostic$", "--",
		"TEST_KEY", "--identity-binding", binding, "--", "sh", "-c", `: > "$1"`, "sh", childStarted)
	broker.mu.Lock()
	releasedTo := slices.Clone(broker.releasedTo)
	broker.mu.Unlock()
	if !slices.Equal(releasedTo, []string{"original-helper"}) {
		t.Fatalf("broker released to %v, want one release to the original helper", releasedTo)
	}
	if _, err := os.Stat(replaced); err != nil {
		t.Fatalf("launch diagnostic did not replace the helper: %v", err)
	}
	if code != 1 || stdout != "" || !strings.Contains(stderr, "selected helper session changed") {
		t.Errorf("a helper replacement during the launch diagnostic was not refused: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(childStarted); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the child started after the launch diagnostic replaced the helper: file status %v", err)
	}
}

type replaceSignInOnLaunchDiagnostic struct {
	selected, replacement string
}

func (w replaceSignInOnLaunchDiagnostic) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("agent-secrets: TEST_KEY from ")) {
		if err := os.Rename(w.replacement, w.selected); err != nil {
			return 0, err
		}
	}
	return os.Stderr.Write(p)
}

func TestABoundGrantRechecksTheSignInAfterTheLaunchDiagnostic(t *testing.T) {
	const selectedVar = "AGENT_SECRETS_TEST_SELECTED_SIGN_IN"
	const replacementVar = "AGENT_SECRETS_TEST_REPLACEMENT_SIGN_IN"
	if replacement := os.Getenv(replacementVar); replacement != "" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Exit(cmdExec(args, os.Stdout, replaceSignInOnLaunchDiagnostic{
			selected: os.Getenv(selectedVar), replacement: replacement,
		}))
	}

	t.Parallel()
	rig, broker := signInRig(t, chainBinary(t))
	const enrollment = "signin-enrollment"
	binding, _ := rig.requireBindingReport(broker.URL(), "sign-in", enrollment)
	fresh := newChainRig(t, "", nil)
	fresh.state = filepath.Join(fresh.state, `tmp with space-q?x-sq'x-back\slash-sq[x`)
	writeSignInFixture(t, fresh, "ada@example.com")
	recordPath := func(r *chainRig) string {
		t.Helper()
		dir := filepath.Join(r.state, "agent-secrets", "signins")
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var records []string
		for _, entry := range entries {
			if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json") {
				records = append(records, entry.Name())
			}
		}
		if len(records) != 1 {
			t.Fatalf("found %d sign-in records, want one", len(records))
		}
		return filepath.Join(dir, records[0])
	}
	selected, replacement := recordPath(rig), recordPath(fresh)
	freshRecord, err := os.ReadFile(replacement)
	if err != nil {
		t.Fatal(err)
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rig.binary = binary
	rig.env[selectedVar] = selected
	rig.env[replacementVar] = replacement
	childStarted := filepath.Join(t.TempDir(), "child-started")
	code, stdout, stderr := rig.run("-test.run=^TestABoundGrantRechecksTheSignInAfterTheLaunchDiagnostic$", "--",
		"TEST_KEY", "--identity-binding", binding, "--", "sh", "-c", `: > "$1"; test -n "$TEST_KEY"`, "sh", childStarted)

	broker.mu.Lock()
	releasedTo := slices.Clone(broker.releasedTo)
	broker.mu.Unlock()
	if !slices.Equal(releasedTo, []string{enrollment}) {
		t.Fatalf("broker released to %v, want one release to the selected sign-in", releasedTo)
	}
	if current, err := os.ReadFile(selected); err != nil || !bytes.Equal(current, freshRecord) {
		t.Fatalf("launch diagnostic did not replace the selected sign-in record: %v", err)
	}
	if code != 1 || stdout != "" {
		t.Errorf("a sign-in replacement during the launch diagnostic was not refused: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if !slices.Contains(strings.Split(stderr, "\n"), "agent-secrets: the selected sign-in changed") {
		t.Errorf("the refusal did not describe the changed sign-in accurately: stderr %q", stderr)
	}
	if _, err := os.Stat(childStarted); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the child started after the launch diagnostic replaced the sign-in: file status %v", err)
	}
}

var bindingReportDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func bindingFixtureDigest(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

func requireBindingString(t *testing.T, fields map[string]any, name string) string {
	t.Helper()
	value, exists := fields[name]
	if !exists {
		t.Fatalf("identity binding report is missing %q", name)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("identity binding report field %q has type %T, want string", name, value)
	}
	return text
}

func (r *chainRig) requireBindingReport(wantBrokerURL, wantSource, enrollment string) (binding, stderr string) {
	t := r.t
	t.Helper()
	code, stdout, stderr := r.run("identity", "--source", "--binding")
	if code != 0 {
		t.Fatalf("identity --source --binding for %s exited %d: %s", wantSource, code, stderr)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("decode identity binding report: %v", err)
	}
	if report == nil {
		t.Fatal("identity binding report must be an object")
	}
	broker := requireBindingString(t, report, "broker")
	if want := bindingFixtureDigest(wantBrokerURL); broker != want {
		t.Fatalf("identity binding broker = %q, want %q", broker, want)
	}
	source := requireBindingString(t, report, "source")
	if source != wantSource {
		t.Fatalf("identity binding source = %q, want %q", source, wantSource)
	}

	revisionFields := report
	if source == "sign-in" {
		signIn, ok := report["sign_in"].(map[string]any)
		if !ok {
			t.Fatal("identity binding report must contain a sign_in object")
		}
		if lineage := requireBindingString(t, signIn, "lineage"); !bindingReportDigest.MatchString(lineage) {
			t.Fatalf("identity binding sign_in.lineage = %q, want 64 lowercase hexadecimal characters", lineage)
		}
		wantEnrollment := ""
		if enrollment != "" {
			wantEnrollment = bindingFixtureDigest(enrollment)
		}
		if got := requireBindingString(t, signIn, "enrollment"); got != wantEnrollment {
			t.Fatalf("identity binding sign_in.enrollment = %q, want %q", got, wantEnrollment)
		}
		revisionFields = signIn
	} else if report["sign_in"] != nil {
		t.Fatalf("identity binding for %s must have no sign_in object", source)
	}
	revision := requireBindingString(t, revisionFields, "revision")
	if !bindingReportDigest.MatchString(revision) {
		t.Fatalf("identity binding revision for %s = %q, want 64 lowercase hexadecimal characters", source, revision)
	}
	return strings.Join([]string{broker, source, revision}, ":"), stderr
}

var useArgs = []string{"TEST_KEY", "--wait", "0s", "--", "sh", "-c", "echo ${#TEST_KEY}"}

func (r *chainRig) use() (code int, stdout, stderr string) {
	r.t.Helper()
	return r.run(useArgs...)
}

func (r *chainRig) mustUse() string {
	r.t.Helper()
	code, stdout, stderr := r.use()
	if code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) {
		r.t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want exit 0 and the value's length %d", code, stdout, stderr, len(chainValue))
	}
	return stderr
}

func assertInjectedFromStore(t *testing.T, store, stderr string) {
	t.Helper()
	kind := ""
	for _, b := range backends.All() {
		if b.ID() == store {
			kind = b.Kind()
		}
	}
	var injections []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "agent-secrets: ") && strings.Contains(line, "TEST_KEY") {
			injections = append(injections, line)
		}
	}
	if kind == "" || len(injections) != 1 || !strings.Contains(injections[0], "AGENT_SECRETS_URL") || !strings.Contains(injections[0], kind) || strings.Contains(stderr, chainValue) {
		t.Fatalf("stderr %q; want one line naming TEST_KEY, AGENT_SECRETS_URL and the store kind %q, and nothing of the value", stderr, kind)
	}
}

func (r *chainRig) writeMachineCacheFixture(enrollmentID string) []byte {
	r.t.Helper()
	return writeSessionFiles(r.t, r.machineCache(), enrollmentID)
}

func writeSessionFiles(t *testing.T, dir, enrollmentID string) []byte {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	pemBytes, err := encodeKeyPEM(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "enrollment"), []byte(enrollmentID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return pemBytes
}

func (r *chainRig) assertMachineCache() {
	r.t.Helper()
	for path, want := range map[string]os.FileMode{
		r.machineCache(): 0o700,
		filepath.Join(r.machineCache(), "key.pem"):    0o600,
		filepath.Join(r.machineCache(), "enrollment"): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			r.t.Fatalf("the machine cache: %v", err)
		}
		if info.Mode().Perm() != want {
			r.t.Fatalf("%s has mode %o, want %o", path, info.Mode().Perm(), want)
		}
	}
}

func machineExchanges(broker *chainBroker) []url.Values {
	var out []url.Values
	for _, form := range broker.exchanged() {
		if form.Get("subject_token_type") == oauthwire.SubjectTokenTypeGoogle {
			out = append(out, form)
		}
	}
	return out
}

func TestAUnitWithNoEnvironmentReadsTheConfigFile(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	fromFile := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	r := newChainRig(t, binary, nil)
	r.withMetadata()
	config := filepath.Join(r.home, ".config", "agent-secrets", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("# this machine's broker\nAGENT_SECRETS_URL="+fromFile.URL()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	r.mustUse()
	if got := machineExchanges(fromFile); len(got) != 1 || got[0].Get("subject_token") != "metadata-identity-token" {
		t.Fatalf("the file's broker saw the machine exchanges %v; want one, trading the metadata server's identity token", got)
	}

	fromEnvironment := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	second := newChainRig(t, binary, fromEnvironment)
	second.env["GCE_METADATA_HOST"] = r.env["GCE_METADATA_HOST"]
	second.home = r.home
	second.env["HOME"] = r.home
	calls := fromFile.callCount()
	second.mustUse()
	if fromEnvironment.callCount() == 0 || len(machineExchanges(fromEnvironment)) != 1 {
		t.Fatalf("the broker AGENT_SECRETS_URL names saw %d calls and %d machine exchanges; want the use command's calls", fromEnvironment.callCount(), len(machineExchanges(fromEnvironment)))
	}
	if got := fromFile.callCount(); got != calls {
		t.Fatalf("the file's broker saw %d more calls; the variable wins over the file", got-calls)
	}
}

func TestUseCommandOutsideASessionReachesTheMachineSource(t *testing.T) {
	t.Parallel()
	binary := chainPatientBinary(t)
	for _, b := range backends.All() {
		store := b.ID()
		t.Run(store, func(t *testing.T) {
			settings := storeSettings(store, "agent-secrets-vm")
			settings["kinds"] = fakeSettingsKinds
			broker := newChainBroker(t, settings)
			r := newChainRig(t, binary, broker)
			r.withMetadata()
			sock, _ := fakeHelper(t, helper.Response{Code: helper.CodeNotASession, Error: "pid 5 is not inside a registered machine session"})
			r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
			r.env[peerPatienceEnv] = chainPeerPatience

			assertInjectedFromStore(t, store, r.mustUse())
			if got := machineExchanges(broker); len(got) != 1 {
				t.Fatalf("the broker saw the machine exchanges %v; want one", got)
			}
			if broker.enrolled() != 1 {
				t.Fatalf("the broker saw %d enrollments; want one", broker.enrolled())
			}
			if signed := broker.requestsSignedBy(); len(signed) != 1 || signed[0] != "machine-enrollment-1" {
				t.Fatalf("the request was signed by %v; want the machine's enrollment", signed)
			}
			r.assertMachineCache()
		})
	}
}

func TestUseCommandUnderTheServiceBrokerNamingNoSessionStopsBeforeTheMachine(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	settings := storeSettings("gcp", "agent-secrets-vm")
	settings["kinds"] = fakeSettingsKinds
	broker := newChainBroker(t, settings)
	r := newChainRig(t, binary, broker)
	metadata := r.withMetadata()
	says := `pid 5 runs under omp's service broker (pid 4), which runs the services of several omp sessions, so it signs only as the session of the omp process that asked for the service, which its own OMP_SERVICE_REQUESTER names, and that process (pid 3) is in no session registered with this helper`
	sock, _ := fakeHelper(t, helper.Response{Code: helper.CodeServiceSession, Error: says})
	r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
	code, stdout, stderr := r.use()
	if code == 0 || stdout != "" {
		t.Fatalf("exit %d, stdout %q; want the command stopped and nothing run (stderr %q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, helper.CodeServiceSession) || !strings.Contains(stderr, says) {
		t.Fatalf("stderr %q; want the helper's %s and its reason", stderr, helper.CodeServiceSession)
	}
	if got := machineExchanges(broker); len(got) != 0 || broker.enrolled() != 0 || metadata.TotalRequests() != 0 {
		t.Fatalf("the broker saw machine exchanges %v and %d enrollments, the metadata server %d requests; want none", got, broker.enrolled(), metadata.TotalRequests())
	}
}

func TestAnOlderBrokerWithoutExchangeAudiencesSkipsTheMachineSource(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	broker := newChainBroker(t, storeSettings("gcp", ""))
	r := newChainRig(t, binary, broker)
	metadata := r.withMetadata()
	code, stdout, stderr := r.use()
	if code != 1 || stdout != "" {
		t.Fatalf("exit %d, stdout %q; want exit 1 and nothing run (stderr %q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "machine: the broker at") || !strings.Contains(stderr, "names no exchange audience") {
		t.Fatalf("stderr %q; want the machine source skipped because the broker names no exchange audience", stderr)
	}
	if n := metadata.TotalRequests(); n != 0 {
		t.Fatalf("the metadata server saw %d requests; want none", n)
	}
}

// writeConfigFile writes settings into the rig's ~/.config/agent-secrets/config, one KEY=value
// line each.
func (r *chainRig) writeConfigFile(settings map[string]string) {
	r.t.Helper()
	config := filepath.Join(r.home, ".config", "agent-secrets", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		r.t.Fatal(err)
	}
	var lines string
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		lines += name + "=" + settings[name] + "\n"
	}
	if err := os.WriteFile(config, []byte(lines), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func TestAForcedMachineIdentityIsTheOnlyMachineSource(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	for _, row := range []string{"the environment", "the config file"} {
		t.Run(row, func(t *testing.T) {
			broker := newChainBroker(t, storeSettings("gcp", ""))
			r := newChainRig(t, binary, broker)
			metadata := r.withMetadata()
			settings := map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "metadata", "AGENT_SECRETS_MACHINE_AUDIENCE": "forced-audience"}
			if row == "the environment" {
				maps.Copy(r.env, settings)
			} else {
				r.writeConfigFile(settings)
			}

			r.mustUse()
			exchanges := broker.exchanged()
			if len(exchanges) != 1 || exchanges[0].Get("subject_token_type") != oauthwire.SubjectTokenTypeGoogle {
				t.Fatalf("the broker saw the exchanges %v; want one trading the identity token the setting names", exchanges)
			}
			if n := metadata.IdentityRequests(); n != 1 {
				t.Fatalf("the metadata server minted %d identity tokens; want the forced identity's one", n)
			}
		})
	}

	t.Run("a cached machine session", func(t *testing.T) {
		broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
		r := newChainRig(t, binary, broker)
		r.writeMachineCacheFixture("cached-enrollment")
		r.env["AGENT_SECRETS_MACHINE_IDENTITY"] = "metadata"
		r.env["AGENT_SECRETS_MACHINE_AUDIENCE"] = "forced-audience"
		r.mustUse()
		if got := broker.exchanged(); len(got) != 0 {
			t.Fatalf("the broker saw the exchanges %v; a cached session signs and trades nothing", got)
		}
		if signed := broker.requestsSignedBy(); len(signed) != 1 || signed[0] != "cached-enrollment" {
			t.Fatalf("the request was signed by %v; want the cached enrollment", signed)
		}
	})
}

func TestNoFormSendsToTheProxyThatASpellingOfLocalhostNames(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	named := map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "metadata", "AGENT_SECRETS_MACHINE_AUDIENCE": "forced-audience"}
	unnamed := func(*testing.T, *chainRig) {}
	namedIdentity := func(_ *testing.T, r *chainRig) { maps.Copy(r.env, named) }
	keyDirectory := func(t *testing.T, r *chainRig) { copyKeyDir(t, newKeyDir(t), r.keyDir()) }
	for _, row := range []struct {
		name, address string
		source        func(*testing.T, *chainRig)
		proxied       bool
	}{
		{"no source named, LOCALHOST", "http://LOCALHOST:8443", unnamed, false},
		{"a named identity, LOCALHOST", "http://LOCALHOST:8443", namedIdentity, false},
		{"a named identity, localhost with its root's dot", " http://localhost.:8443", namedIdentity, false},
		{"a named identity, a loopback address with a dot", "http://127.0.0.1.:8443", namedIdentity, false},
		{"a key directory, LOCALHOST", "http://LOCALHOST:8443", keyDirectory, false},
		{"control: a named identity, a host on the network", "http://broker.example.test", namedIdentity, true},
		{"control: a key directory, a host on the network", "http://broker.example.test", keyDirectory, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
			r := newChainRig(t, binary, broker)
			metadata := r.withMetadata()
			row.source(t, r)
			r.env["AGENT_SECRETS_URL"], r.env["HTTP_PROXY"] = row.address, broker.URL()

			code, stdout, stderr := r.use()
			if row.proxied {
				if broker.callCount() == 0 {
					t.Fatalf("exit %d, stderr %q, and the proxy received nothing; the rows above need a form that calls the broker", code, stderr)
				}
				return
			}
			if n, calls := metadata.TotalRequests(), broker.callCount(); n != 0 || calls != 0 {
				t.Errorf("the metadata server saw %d requests and the proxy %d calls, want none", n, calls)
			}
			if code != exitUsageError || stdout != "" || !strings.Contains(stderr, "AGENT_SECRETS_URL") || !strings.Contains(stderr, "HTTP_PROXY") {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, naming the setting and the proxy", code, stdout, stderr, exitUsageError)
			}
		})
	}
}

func TestAKubernetesOrOIDCMachineIdentityIsRefusedBeforeAnyTrade(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	for _, kind := range []string{"kubernetes", "oidc"} {
		for _, row := range []string{"the environment", "the config file"} {
			t.Run(kind+" in "+row, func(t *testing.T) {
				broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
				r := newChainRig(t, binary, broker)
				metadata := r.withMetadata()
				token := filepath.Join(t.TempDir(), "token")
				writeProjectedToken(t, token, "agent-secrets-exchange")
				settings := map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": kind, "AGENT_SECRETS_MACHINE_TOKEN_FILE": token}
				if row == "the environment" {
					maps.Copy(r.env, settings)
				} else {
					r.writeConfigFile(settings)
				}

				code, stdout, stderr := r.use()
				if code != exitUsageError || stdout != "" || !strings.Contains(stderr, "AGENT_SECRETS_MACHINE_IDENTITY="+kind) ||
					!strings.Contains(stderr, "metadata") || !strings.Contains(stderr, "pool") {
					t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d refusing %s and naming metadata and pool", code, stdout, stderr, exitUsageError, kind)
				}
				if calls, n := broker.callCount(), metadata.TotalRequests(); calls != 0 || n != 0 {
					t.Fatalf("the broker saw %d calls and the metadata server %d requests; want none before the refusal", calls, n)
				}
			})
		}
	}
}

func TestAGitHubActionsMachineIdentityIsRefusedBeforeAnyTrade(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	for _, row := range []string{"the environment", "the config file"} {
		t.Run(row, func(t *testing.T) {
			broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
			r := newChainRig(t, binary, broker)
			metadata := r.withMetadata()
			var asked sync.Mutex
			githubRequests := 0
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked.Lock()
				githubRequests++
				asked.Unlock()
				http.Error(w, "no token for agent-secrets", http.StatusUnauthorized)
			}))
			t.Cleanup(github.Close)
			r.env["ACTIONS_ID_TOKEN_REQUEST_URL"] = github.URL + "/idtoken?api-version=2.0"
			r.env["ACTIONS_ID_TOKEN_REQUEST_TOKEN"] = "example-actions-request-token"
			settings := map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "github-actions", "AGENT_SECRETS_MACHINE_AUDIENCE": "https://cipher.example"}
			if row == "the environment" {
				maps.Copy(r.env, settings)
			} else {
				r.writeConfigFile(settings)
			}

			code, stdout, stderr := r.use()
			if code != exitUsageError || stdout != "" || !strings.Contains(stderr, "AGENT_SECRETS_MACHINE_IDENTITY=github-actions") ||
				!strings.Contains(stderr, "metadata") || !strings.Contains(stderr, "pool") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d refusing github-actions and naming metadata and pool", code, stdout, stderr, exitUsageError)
			}
			asked.Lock()
			defer asked.Unlock()
			if calls, n := broker.callCount(), metadata.TotalRequests(); calls != 0 || n != 0 || githubRequests != 0 {
				t.Fatalf("the broker saw %d calls, the metadata server %d requests and GitHub %d; want none before the refusal", calls, n, githubRequests)
			}
		})
	}
}

func TestSignInTakesEffectAfterAMachineCache(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of XDG_STATE_HOME, cipherclient.SignInDirVar, cipherclient.BrokerURLVar and cipherclient.SessionVar; loginIssuer's t.Setenv; forceMetadataMachine, its t.Setenv and gcptest.StartMetadataServer), which signInForTest reads in the test process.
	binary := chainBinary(t)
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	r := newChainRig(t, binary, broker)
	r.withMetadata()
	r.mustUse()
	if signed := broker.requestsSignedBy(); len(signed) != 1 || signed[0] != "machine-enrollment-1" {
		t.Fatalf("the first use was signed by %v; want the machine's enrollment", signed)
	}

	signInBroker := newLoginBroker(t)
	issuer := loginIssuer(t, "ada@example.com")
	t.Setenv("XDG_STATE_HOME", r.state)
	t.Setenv(cipherclient.SignInDirVar, "")
	t.Setenv(cipherclient.BrokerURLVar, signInBroker.server.URL)
	t.Setenv(cipherclient.SessionVar, "")
	forceMetadataMachine(t)
	signInForTest(t, issuer)
	signIn := signInBroker.liveEnrollment()

	r.mustUse()
	if signed := broker.requestsSignedBy(); len(signed) != 2 || signed[1] != signIn {
		t.Fatalf("the uses were signed by %v; want the second by %s, the sign-in's enrollment", signed, signIn)
	}
	for _, name := range []string{"key.pem", "enrollment"} {
		if _, err := os.Stat(filepath.Join(r.machineCache(), name)); err != nil {
			t.Fatalf("the machine cache after the sign-in: %v", err)
		}
	}
}

func TestAnOldKeyDirMachineSessionMovesToTheMachineCacheOnce(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	t.Run("an empty cache", func(t *testing.T) {
		broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
		r := newChainRig(t, binary, broker)
		r.withMetadata()
		key := writeSessionFiles(t, r.keyDir(), "old-machine-enrollment")
		if err := os.WriteFile(filepath.Join(r.keyDir(), "machine-session"), nil, 0o600); err != nil {
			t.Fatal(err)
		}

		r.mustUse()
		r.mustUse()
		cached, err := os.ReadFile(filepath.Join(r.machineCache(), "key.pem"))
		if err != nil || string(cached) != string(key) {
			t.Fatalf("the machine cache's key.pem = %d bytes, %v; want the key dir's key, moved", len(cached), err)
		}
		if id, err := readTrimmed(filepath.Join(r.machineCache(), "enrollment")); err != nil || id != "old-machine-enrollment" {
			t.Fatalf("the machine cache's enrollment = %q, %v; want old-machine-enrollment", id, err)
		}
		for _, name := range []string{"key.pem", "enrollment", "machine-session"} {
			if _, err := os.Stat(filepath.Join(r.keyDir(), name)); !os.IsNotExist(err) {
				t.Fatalf("the key dir still holds %s (%v)", name, err)
			}
		}
		if got := broker.exchanged(); len(got) != 0 {
			t.Fatalf("the broker saw the exchanges %v; the moved session signs and nothing is traded", got)
		}
		if signed := broker.requestsSignedBy(); !slices.Equal(signed, []string{"old-machine-enrollment", "old-machine-enrollment"}) {
			t.Fatalf("the uses were signed by %v; want both by the moved session", signed)
		}
		r.assertMachineCache()
	})

	t.Run("a cache that holds a session", func(t *testing.T) {
		broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
		r := newChainRig(t, binary, broker)
		r.withMetadata()
		cached := r.writeMachineCacheFixture("cached-enrollment")
		writeSessionFiles(t, r.keyDir(), "old-machine-enrollment")
		if err := os.WriteFile(filepath.Join(r.keyDir(), "machine-session"), nil, 0o600); err != nil {
			t.Fatal(err)
		}

		r.mustUse()
		for _, name := range []string{"key.pem", "enrollment", "machine-session"} {
			if _, err := os.Stat(filepath.Join(r.keyDir(), name)); !os.IsNotExist(err) {
				t.Fatalf("the key dir still holds %s (%v)", name, err)
			}
		}
		if got, err := os.ReadFile(filepath.Join(r.machineCache(), "key.pem")); err != nil || string(got) != string(cached) {
			t.Fatalf("the machine cache's key changed (%v); want the session it already held", err)
		}
		if signed := broker.requestsSignedBy(); !slices.Equal(signed, []string{"cached-enrollment"}) {
			t.Fatalf("the use was signed by %v; want the cache's session", signed)
		}
	})
}

func TestTheChainSkipsAbsenceAndStopsOnABrokenSource(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	listsEverySource := func(stderr string) bool {
		for _, source := range []string{"key-dir: ", "sign-in: ", "helper: ", "machine: "} {
			if !strings.Contains(stderr, source) {
				return false
			}
		}
		return true
	}
	markers := []string{"enrollment.pending", "enrollment.error", "enrollment.wait"}
	stoppedHelper := func(t *testing.T, r *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string) {
		sock := helper.DefaultSocket(r.getenv)
		if named := r.env["AGENT_SECRETS_HELPER_SOCK"]; named != "" {
			sock = named
		}
		if code != 1 || stdout != "" || !strings.Contains(stderr, sock) || listsEverySource(stderr) {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 naming the helper's socket %s, and no fall through to the next source", code, stdout, stderr, sock)
		}
		if n, exchanges := metadata.TotalRequests(), broker.exchanged(); n != 0 || len(exchanges) != 0 {
			t.Fatalf("the metadata server saw %d requests and the broker the exchanges %v; a stopped helper stops before the machine source", n, exchanges)
		}
	}
	noSource := func(t *testing.T, _ *chainRig, _ *chainBroker, _ *gcptest.MetadataServer, code int, stdout, stderr string) {
		t.Helper()
		if code != 1 || stdout != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 and the one refusal", code, stdout, stderr)
		}
		sources := []struct{ name, setting string }{
			{"key-dir", "AGENT_SECRETS_KEY_DIR"}, {"sign-in", "AGENT_SECRETS_SIGNIN_DIR"},
			{"helper", "AGENT_SECRETS_HELPER_SOCK"}, {"machine", "GOOGLE_APPLICATION_CREDENTIALS"},
		}
		rest := stderr
		for i, source := range sources {
			_, after, found := strings.Cut(rest, source.name+": ")
			reason := after
			if i+1 < len(sources) {
				reason, _, _ = strings.Cut(after, sources[i+1].name+": ")
			}
			if !found || !strings.Contains(reason, source.setting) {
				t.Fatalf("stderr %q; want the %s source next, with a reason that names %s", stderr, source.name, source.setting)
			}
			rest = after
		}
	}
	noSourceAndNoPin := func(t *testing.T, r *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string) {
		t.Helper()
		noSource(t, r, broker, metadata, code, stdout, stderr)
		pin := filepath.Join(r.machineCache(), "google-exchange-audience")
		if _, err := os.Stat(pin); !os.IsNotExist(err) {
			t.Fatalf("%s is there (%v); a machine that minted nothing keeps no audience", pin, err)
		}
	}
	launcherFiles := func(t *testing.T, r *chainRig, named bool, files ...string) {
		t.Helper()
		if err := os.MkdirAll(r.keyDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if err := os.WriteFile(filepath.Join(r.keyDir(), name), []byte("broker 503\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if named {
			r.env["AGENT_SECRETS_KEY_DIR"] = r.keyDir()
		}
	}
	launcherLinks := func(t *testing.T, r *chainRig, names ...string) {
		t.Helper()
		launcherFiles(t, r, true)
		for _, name := range names {
			if err := os.Symlink(filepath.Join(r.keyDir(), "nothing-here"), filepath.Join(r.keyDir(), name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	unfinished := func(file string) func(*testing.T, *chainRig, *chainBroker, *gcptest.MetadataServer, int, string, string) {
		return func(t *testing.T, _ *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string) {
			t.Helper()
			marked := true
			for _, marker := range markers {
				if strings.Contains(stderr, marker) != (marker == file) {
					marked = false
				}
			}
			if code != 1 || stdout != "" || !marked || !strings.Contains(stderr, "AGENT_SECRETS_KEY_DIR") || !strings.Contains(stderr, "key.pem") ||
				listsEverySource(stderr) || strings.Contains(stderr, "broker 503") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 naming AGENT_SECRETS_KEY_DIR, key.pem and no launcher's marker but %s, not what the file says, and no fall through to the next source", code, stdout, stderr, file)
			}
			if n, exchanges := metadata.TotalRequests(), broker.exchanged(); n != 0 || len(exchanges) != 0 {
				t.Fatalf("the metadata server saw %d requests and the broker the exchanges %v; an unfinished enrollment stops before the machine source", n, exchanges)
			}
		}
	}
	machineSigns := func(t *testing.T, _ *chainRig, broker *chainBroker, _ *gcptest.MetadataServer, code int, stdout, stderr string) {
		t.Helper()
		if code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) || len(machineExchanges(broker)) != 1 {
			t.Fatalf("exit %d, stdout %q, stderr %q, %d machine exchanges; want the machine source to sign", code, stdout, stderr, len(machineExchanges(broker)))
		}
	}
	for _, b := range backends.All() {
		store := b.ID()
		t.Run(store, func(t *testing.T) {
			rows := []struct {
				name  string
				setup func(t *testing.T, r *chainRig, broker *chainBroker) *gcptest.MetadataServer
				check func(t *testing.T, r *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string)
			}{
				{
					name: "helper says not a session",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						sock, _ := fakeHelper(t, helper.Response{Code: helper.CodeNotASession, Error: "pid 5 is not inside a registered machine session"})
						r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
						return r.withMetadata()
					},
					check: func(t *testing.T, _ *chainRig, broker *chainBroker, _ *gcptest.MetadataServer, code int, stdout, stderr string) {
						if code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) || len(machineExchanges(broker)) != 1 {
							t.Fatalf("exit %d, stdout %q, stderr %q, %d machine exchanges; want the machine source to sign", code, stdout, stderr, len(machineExchanges(broker)))
						}
						assertInjectedFromStore(t, store, stderr)
					},
				},
				{
					name: "a named helper socket that is not there",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						r.env["AGENT_SECRETS_HELPER_SOCK"] = filepath.Join(r.runtime, "stopped-helper.sock")
						return r.withMetadata()
					},
					check: stoppedHelper,
				},
				{
					name: "an installed helper that is stopped",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						unit := helper.UnitPath(r.getenv)
						if err := os.MkdirAll(filepath.Dir(unit), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(unit, []byte("[Service]\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						return r.withMetadata()
					},
					check: stoppedHelper,
				},
				{
					name: "a launcher still enrolling the key directory",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						if err := os.MkdirAll(r.keyDir(), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(r.keyDir(), "enrollment.pending"), nil, 0o600); err != nil {
							t.Fatal(err)
						}
						r.env["AGENT_SECRETS_ENROLL_WAIT"] = "200ms"
						return r.withMetadata()
					},
					check: func(t *testing.T, _ *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string) {
						if code != 1 || stdout != "" || !strings.Contains(stderr, "enrollment.pending") || listsEverySource(stderr) {
							t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 naming the launcher's enrollment.pending, and no fall through to the next source", code, stdout, stderr)
						}
						if n, exchanges := metadata.TotalRequests(), broker.exchanged(); n != 0 || len(exchanges) != 0 {
							t.Fatalf("the metadata server saw %d requests and the broker the exchanges %v; a launcher still enrolling stops before the machine source", n, exchanges)
						}
					},
				},
				{
					name: "a key directory whose launcher's enrollment the broker refused",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						launcherFiles(t, r, true, "enrollment.error")
						return r.withMetadata()
					},
					check: unfinished("enrollment.error"),
				},
				{
					name: "a key directory with an enrollment and no key.pem",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						launcherFiles(t, r, true, "enrollment")
						return r.withMetadata()
					},
					check: unfinished("enrollment"),
				},
				{
					name: "a key directory with an enrollment.wait and no key.pem",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						launcherFiles(t, r, true, "enrollment.wait")
						return r.withMetadata()
					},
					check: unfinished("enrollment.wait"),
				},
				{
					name: "a key directory whose enrollment.pending is a link to nothing",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						launcherLinks(t, r, "enrollment.pending")
						return r.withMetadata()
					},
					check: unfinished("enrollment.pending"),
				},
				{
					name: "a key directory whose key.pem is a link to nothing",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						launcherLinks(t, r, "key.pem")
						return r.withMetadata()
					},
					check: unfinished("key.pem"),
				},
				{
					name: "a key directory AGENT_SECRETS_KEY_DIR names that is a file",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						if err := os.MkdirAll(filepath.Dir(r.keyDir()), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(r.keyDir(), []byte("not a directory\n"), 0o600); err != nil {
							t.Fatal(err)
						}
						r.env["AGENT_SECRETS_KEY_DIR"] = r.keyDir()
						return r.withMetadata()
					},
					check: func(t *testing.T, r *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string) {
						if code != 1 || stdout != "" || !strings.Contains(stderr, "AGENT_SECRETS_KEY_DIR") || !strings.Contains(stderr, syscall.ENOTDIR.Error()) ||
							slices.ContainsFunc(markers, func(marker string) bool { return strings.Contains(stderr, marker) }) || strings.Contains(stderr, r.keyDir()) || listsEverySource(stderr) {
							t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 naming AGENT_SECRETS_KEY_DIR and the system's %q, no launcher's marker, not its path, and no fall through", code, stdout, stderr, syscall.ENOTDIR.Error())
						}
						if n, exchanges := metadata.TotalRequests(), broker.exchanged(); n != 0 || len(exchanges) != 0 {
							t.Fatalf("the metadata server saw %d requests and the broker the exchanges %v; a key directory that cannot be looked in stops before the machine source", n, exchanges)
						}
					},
				},
				{
					name: "control: a key directory AGENT_SECRETS_KEY_DIR names, with no file of a launcher's",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						launcherFiles(t, r, true)
						return r.withMetadata()
					},
					check: machineSigns,
				},
				{
					name: "control: the default key directory holding enrollment.error",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						launcherFiles(t, r, false, "enrollment.error")
						return r.withMetadata()
					},
					check: machineSigns,
				},
				{
					name: "a plain-http broker off loopback",
					setup: func(t *testing.T, r *chainRig, broker *chainBroker) *gcptest.MetadataServer {
						r.env["AGENT_SECRETS_URL"] = "http://broker.example.test"
						r.env["HTTP_PROXY"] = broker.URL()
						return r.withMetadata()
					},
					check: func(t *testing.T, _ *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string) {
						if code != 2 || stdout != "" || !strings.Contains(stderr, "AGENT_SECRETS_URL") || !strings.Contains(stderr, "http://broker.example.test") {
							t.Fatalf("exit %d, stdout %q, stderr %q; want exit 2 naming AGENT_SECRETS_URL and the plain-http URL it holds", code, stdout, stderr)
						}
						if n, calls := metadata.TotalRequests(), broker.callCount(); n != 0 || calls != 0 {
							t.Fatalf("the metadata server saw %d requests and the broker %d calls; the refusal comes before the settings are read", n, calls)
						}
					},
				},
				{
					name: "key.pem does not parse",
					setup: func(t *testing.T, r *chainRig, _ *chainBroker) *gcptest.MetadataServer {
						if err := os.MkdirAll(r.keyDir(), 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(r.keyDir(), "key.pem"), []byte("not a pem"), 0o600); err != nil {
							t.Fatal(err)
						}
						return r.withMetadata()
					},
					check: func(t *testing.T, _ *chainRig, _ *chainBroker, metadata *gcptest.MetadataServer, code int, _, stderr string) {
						if code != 1 || !strings.Contains(stderr, "key.pem") || listsEverySource(stderr) {
							t.Fatalf("exit %d, stderr %q; want exit 1 naming key.pem, and no fall through to the next source", code, stderr)
						}
						if n := metadata.TotalRequests(); n != 0 {
							t.Fatalf("the metadata server saw %d requests; a broken key dir stops before the machine source", n)
						}
					},
				},
				{
					name: "broker refuses the machine exchange",
					setup: func(t *testing.T, r *chainRig, broker *chainBroker) *gcptest.MetadataServer {
						broker.refuseExchanges()
						return r.withMetadata()
					},
					check: func(t *testing.T, _ *chainRig, _ *chainBroker, _ *gcptest.MetadataServer, code int, _, stderr string) {
						if code != 1 || !strings.Contains(stderr, "invalid_request") || listsEverySource(stderr) {
							t.Fatalf("exit %d, stderr %q; want exit 1 naming the broker's refusal, as the refusal itself", code, stderr)
						}
					},
				},
				{
					name:  "no source",
					setup: func(*testing.T, *chainRig, *chainBroker) *gcptest.MetadataServer { return nil },
					check: noSource,
				},
				{
					name: "a machine with no identity, after an audience rotation",
					setup: func(t *testing.T, r *chainRig, broker *chainBroker) *gcptest.MetadataServer {
						code, stdout, stderr := r.use()
						noSource(t, r, broker, nil, code, stdout, stderr)
						broker.setSettings(storeSettings(store, "rotated-audience"))
						return nil
					},
					check: noSourceAndNoPin,
				},
				{
					name: "a machine with no identity, after a switch to another broker",
					setup: func(t *testing.T, r *chainRig, broker *chainBroker) *gcptest.MetadataServer {
						code, stdout, stderr := r.use()
						noSource(t, r, broker, nil, code, stdout, stderr)
						other := newChainBroker(t, storeSettings(store, "another-brokers-audience"))
						r.env["AGENT_SECRETS_URL"] = other.URL()
						return nil
					},
					check: noSourceAndNoPin,
				},
				{
					name: "a broker that still names a Kubernetes exchange audience",
					setup: func(t *testing.T, r *chainRig, broker *chainBroker) *gcptest.MetadataServer {
						settings := storeSettings(store, "agent-secrets-vm")
						settings["kubernetes_exchange_audience"] = "agent-secrets-exchange"
						broker.setSettings(settings)
						return r.withMetadata()
					},
					check: func(t *testing.T, _ *chainRig, broker *chainBroker, metadata *gcptest.MetadataServer, code int, stdout, stderr string) {
						if code != 0 || strings.TrimSpace(stdout) != fmt.Sprint(len(chainValue)) {
							t.Fatalf("exit %d, stdout %q, stderr %q; want the metadata source to sign", code, stdout, stderr)
						}
						exchanges := broker.exchanged()
						if len(exchanges) != 1 || exchanges[0].Get("subject_token_type") != oauthwire.SubjectTokenTypeGoogle || metadata.IdentityRequests() != 1 {
							t.Fatalf("the broker saw the exchanges %v; want one trading the metadata server's identity token, not the projected token", exchanges)
						}
						assertInjectedFromStore(t, store, stderr)
					},
				},
			}
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					broker := newChainBroker(t, storeSettings(store, "agent-secrets-vm"))
					r := newChainRig(t, binary, broker)
					metadata := row.setup(t, r, broker)
					code, stdout, stderr := r.use()
					row.check(t, r, broker, metadata, code, stdout, stderr)
				})
			}
		})
	}
}

func TestTheMachineMintsOnlyForTheGoogleAudienceItFirstRead(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	r := newChainRig(t, binary, broker)
	metadata := r.withMetadata()
	r.mustUse()
	kept := filepath.Join(r.machineCache(), "google-exchange-audience")
	if got, err := readTrimmed(kept); err != nil || got != "agent-secrets-vm" {
		t.Fatalf("the kept audience = %q, %v; want agent-secrets-vm, the one the first use read", got, err)
	}

	broker.setSettings(storeSettings("gcp", "https://victim.example"))
	broker.endEnrollment("machine-enrollment-1")
	code, stdout, stderr := r.use()
	named := "google-exchange-audience in the machine cache (${XDG_STATE_HOME:-$HOME/.local/state}/agent-secrets/machine)"
	if code != 1 || stdout != "" || !strings.Contains(stderr, `"https://victim.example"`) || !strings.Contains(stderr, `"agent-secrets-vm"`) || !strings.Contains(stderr, named) || strings.Contains(stderr, kept) {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 naming both audiences and %s, never %s", code, stdout, stderr, named, kept)
	}
	if n := metadata.IdentityRequests(); n != 1 {
		t.Fatalf("the metadata server minted %d identity tokens; want only the first use's", n)
	}
	if got := machineExchanges(broker); len(got) != 1 {
		t.Fatalf("the broker saw the machine exchanges %v; want only the first use's", got)
	}
}

func TestAMachineRegistersAgainUnderAFreshKey(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	r := newChainRig(t, binary, broker)
	r.withMetadata()
	r.mustUse()
	keyPath := filepath.Join(r.machineCache(), "key.pem")
	first, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}

	broker.endEnrollment("machine-enrollment-1")
	r.mustUse()
	second, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("the machine registered again under the key it already held: a copy of that key.pem signs for every later enrollment")
	}
	if got, want := pemThumbprint(t, second), broker.thumbprintOf("machine-enrollment-2"); got != want {
		t.Fatalf("the cached key's thumbprint %s is not the one machine-enrollment-2 was registered for (%s)", got, want)
	}
	if id, err := readTrimmed(filepath.Join(r.machineCache(), "enrollment")); err != nil || id != "machine-enrollment-2" {
		t.Fatalf("the cached enrollment = %q, %v; want machine-enrollment-2", id, err)
	}
	if signed := broker.requestsSignedBy(); !slices.Equal(signed, []string{"machine-enrollment-1", "machine-enrollment-1", "machine-enrollment-2"}) {
		t.Fatalf("the requests were signed by %v; want the first use's, the lapsed one's refused, and the new enrollment's", signed)
	}
	if broker.enrolled() != 2 {
		t.Fatalf("the broker saw %d enrollments; want two", broker.enrolled())
	}
	r.assertMachineCache()
}

func TestAUnitWithNoHomeKeepsItsStateUnderItsUsersHome(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of HOME, XDG_STATE_HOME, AGENT_SECRETS_KEY_DIR, AGENT_SECRETS_HELPER_SOCK and GOOGLE_APPLICATION_CREDENTIALS); it sets a package variable the package's other tests read (passwdHome, set to the test's home).
	isolateChain(t)
	home := t.TempDir()
	original := passwdHome
	passwdHome = func() string { return home }
	t.Cleanup(func() { passwdHome = original })
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("AGENT_SECRETS_KEY_DIR", "")
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
	gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
	config := filepath.Join(home, ".config", "agent-secrets", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("AGENT_SECRETS_URL="+broker.URL()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clientConfig = nil })
	if err := loadClientConfig(); err != nil {
		t.Fatal(err)
	}

	for run := range 2 {
		if _, _, err := buildSigner(io.Discard); err != nil {
			t.Fatalf("command %d with no HOME: %v", run+1, err)
		}
	}
	if n, e := len(machineExchanges(broker)), broker.enrolled(); n != 1 || e != 1 {
		t.Fatalf("two commands traded %d times and enrolled %d times; want once each, the second signing with the session the first kept", n, e)
	}
	for _, name := range []string{"key.pem", "enrollment"} {
		if _, err := os.Stat(filepath.Join(home, ".local", "state", "agent-secrets", "machine", name)); err != nil {
			t.Fatalf("the machine cache under the user's home: %v", err)
		}
	}
}

func pemThumbprint(t *testing.T, data []byte) string {
	t.Helper()
	key, err := parseKeyPEM(data, "key.pem")
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return thumbprint
}

func TestIdentitySourceNamesTheSourceItWouldUse(t *testing.T) {
	t.Parallel()
	binary := chainBinary(t)
	type line struct {
		kind       string
		has, lacks []string
	}
	helperLine := func(sock string, lacks ...string) line {
		return line{has: []string{sock, fmt.Sprintf("/proc/%d/exe", os.Getpid())}, lacks: lacks}
	}
	rows := []struct {
		name  string
		setup func(t *testing.T, r *chainRig) []line
		exit  int
	}{
		{name: "key dir", setup: func(t *testing.T, r *chainRig) []line {
			writeSessionFiles(t, r.keyDir(), "launcher-enrollment")
			return []line{{kind: "key-dir", has: []string{"$XDG_RUNTIME_DIR/agent-secrets", "AGENT_SECRETS_KEY_DIR"}}}
		}},
		{name: "sign-in", setup: func(t *testing.T, r *chainRig) []line {
			writeSignInFixture(t, r, "ada@example.com")
			return []line{{kind: "sign-in", has: []string{"ada@example.com"}}}
		}},
		{name: "helper session", setup: func(t *testing.T, r *chainRig) []line {
			sock, _ := fakeHelper(t, helper.Response{OK: true, Proof: "eyJ.fake.proof"})
			r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
			return []line{helperLine(sock)}
		}},
		{name: "metadata", setup: func(t *testing.T, r *chainRig) []line {
			r.withMetadata()
			return []line{{kind: "machine", has: []string{"GCE_METADATA_HOST"}, lacks: []string{"agent-secrets/machine"}}}
		}},
		{name: "machine cache", setup: func(t *testing.T, r *chainRig) []line {
			r.writeMachineCacheFixture("cached-enrollment")
			return []line{{kind: "machine", has: []string{"XDG_STATE_HOME", "agent-secrets/machine"}, lacks: []string{"GCE_METADATA_HOST"}}}
		}},
		{name: "sign-in and a helper that says not a session", setup: func(t *testing.T, r *chainRig) []line {
			writeSignInFixture(t, r, "ada@example.com")
			sock, _ := fakeHelper(t, helper.Response{Code: helper.CodeNotASession, Error: "pid 5 is not inside a registered machine session"})
			r.env["AGENT_SECRETS_HELPER_SOCK"] = sock
			return []line{{kind: "sign-in", has: []string{"ada@example.com"}, lacks: []string{sock}}, helperLine(sock, "ada@example.com")}
		}},
		{name: "none", setup: func(*testing.T, *chainRig) []line { return nil }, exit: 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			broker := newChainBroker(t, storeSettings("gcp", "agent-secrets-vm"))
			r := newChainRig(t, binary, broker)
			want := row.setup(t, r)
			code, stdout, stderr := r.run("identity", "--source")
			var got []string
			if stdout != "" {
				got = strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
			}
			if code != row.exit || len(got) != len(want) || (stdout != "" && !strings.HasSuffix(stdout, "\n")) {
				t.Fatalf("identity --source: exit %d, stdout %q, stderr %q; want exit %d and %d whole lines", code, stdout, stderr, row.exit, len(want))
			}
			for i, l := range want {
				if l.kind != "" && !strings.HasPrefix(got[i], l.kind+": ") {
					t.Errorf("identity --source line %d %q; want it to start with the source kind %s", i+1, got[i], l.kind)
				}
				for _, fact := range l.has {
					if !strings.Contains(got[i], fact) {
						t.Errorf("identity --source line %d %q; want it to name %q", i+1, got[i], fact)
					}
				}
				for _, fact := range l.lacks {
					if strings.Contains(got[i], fact) {
						t.Errorf("identity --source line %d %q names %q, which is not this source's", i+1, got[i], fact)
					}
				}
			}
			if row.exit == 1 {
				for _, source := range []string{"key-dir: ", "sign-in: ", "helper: ", "machine: "} {
					if !strings.Contains(stderr, source) {
						t.Fatalf("stderr %q; want the refusal naming %q", stderr, source)
					}
				}
			}
			if broker.enrolled() != 0 || len(broker.exchanged()) != 0 {
				t.Fatalf("identity --source made %d enrollments and %d exchanges; it registers nothing", broker.enrolled(), len(broker.exchanged()))
			}
		})
	}
}

func writeSignInFixture(t *testing.T, r *chainRig, person string) string {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	store := cipherclient.SignIns(func(name string) string {
		return map[string]string{"XDG_STATE_HOME": r.state, "HOME": r.home}[name]
	})
	if err := store.Write(cipherclient.SignInRecord{
		Person: person, Issuer: "https://accounts.google.com", ClientID: "device-client", RefreshToken: "not-a-secret-refresh-token",
		BoxKey: string(keyPEM(key)), Thumbprint: thumbprint, EnrollmentID: "signin-enrollment", SignedInAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		parent := store.RenewalDir(person)
		scopes, err := os.ReadDir(parent)
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if err != nil {
			t.Fatalf("read renewal directories: %v", err)
		}
		for _, scope := range scopes {
			if scope.IsDir() {
				endSignInRenewers(t, filepath.Join(parent, scope.Name()))
			}
		}
	})
	return thumbprint
}

// endSignInRenewers removes the login and broker's renewal directory before the test's directories go, and
// leaves no sign-in renewer that can add to it. A renewer adds to that directory only while it
// holds its lock, and a renewer that finds the lock held or gone exits having added nothing, so
// the cleanup sends SIGTERM to each renewer the directory notes until it holds the lock itself, and
// removes the directory before it lets the lock go.
func endSignInRenewers(t *testing.T, dir string) {
	t.Helper()
	if !renewalSupported {
		return
	}
	var release func()
	var signalled []int
	testwait.Until(t, "the renewal lock in "+dir+" after SIGTERM to each renewer it notes (the renewers signalled)", func() ([]int, bool) {
		lock, held, err := tryRenewerLock(filepath.Join(dir, renewalLockFile), false)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			release = func() {}
			return signalled, true
		case err != nil:
			t.Fatalf("lock %s: %v", dir, err)
		case !held:
			release = lock
			return signalled, true
		}
		noted, err := os.ReadDir(filepath.Join(dir, renewalRenewersDir))
		if err != nil {
			t.Fatalf("read the renewers %s notes: %v", dir, err)
		}
		for _, entry := range noted {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil {
				t.Fatalf("%s notes a renewer %q that is no process number", dir, entry.Name())
			}
			if !slices.Contains(signalled, pid) && signalNotedRenewer(t, dir, pid) {
				signalled = append(signalled, pid)
			}
		}
		return signalled, false
	})
	defer release()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove the renewal directory %s: %v", dir, err)
	}
}

// signalNotedRenewer sends SIGTERM to the renewer whose process number a renewal directory notes,
// and reports whether it sent it. It finds the process before it checks that the note is still
// there, so where Linux gives os.FindProcess a pidfd, the signal reaches the renewer that wrote the
// note, which removes it before it exits, and no process that reused its number.
func signalNotedRenewer(t *testing.T, dir string, pid int) bool {
	t.Helper()
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("find the renewer %d that %s notes: %v", pid, dir, err)
	}
	defer process.Release()
	if _, err := os.Lstat(filepath.Join(dir, renewalRenewersDir, strconv.Itoa(pid))); errors.Is(err, fs.ErrNotExist) {
		return false
	} else if err != nil {
		t.Fatalf("read the note of renewer %d in %s: %v", pid, dir, err)
	}
	switch err := process.Signal(syscall.SIGTERM); {
	case errors.Is(err, os.ErrProcessDone):
		return false
	case err != nil:
		t.Fatalf("signal the renewer %d that %s notes: %v", pid, dir, err)
	}
	return true
}
