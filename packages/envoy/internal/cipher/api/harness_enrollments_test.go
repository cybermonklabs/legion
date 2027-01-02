package api_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

// harnessAccount is the central harness service's own ServiceAccount, which BROKER_SERVICE_LOGINS
// lists for the service legion-harness: its login enrols the harness's own pod, and
// BROKER_HARNESS_ENROLLMENT_VERIFIERS lists it to verify the pods that connect to it.
const harnessAccount = "system:serviceaccount:legion-system:legion-harness-test"

const harnessClaim = "issue-4821-implementer"

// wireHarnessEnrollment is POST /v1/harness-enrollments/{claim}/{nonce}'s answer as a client
// reads it.
type wireHarnessEnrollment struct {
	Claim          string `json:"claim"`
	EnrollmentID   string `json:"enrollment_id"`
	PodUID         string `json:"pod_uid"`
	Issuer         string `json:"issuer"`
	ServiceAccount string `json:"service_account"`
	KeyThumbprint  string `json:"key_thumbprint"`
	Epoch          int64  `json:"epoch"`
}

// enrolledPod is a pod enrollment with the key that signs its proofs and the launcher login that
// made it, which may revoke it.
type enrolledPod struct {
	uid, account, enrollmentID string
	key                        *ecdsa.PrivateKey
	launcherID                 string
	launcherKey                *ecdsa.PrivateKey
}

// newHarnessVerifierServer is a broker whose settings let the harness's account log in as the
// service legion-harness and list the daemon's and the harness's accounts to verify harness
// enrollments, the two entries a deployment adds for the route.
func newHarnessVerifierServer(t *testing.T) *testServer {
	t.Helper()
	return newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.ServiceLogins[harnessAccount] = enroll.ServiceLogin{Service: "legion-harness"}
		d.HarnessVerifiers = api.HarnessVerifiers{daemonAccount: {}, harnessAccount: {}}
	})
}

func newHarnessNonce(t *testing.T) string {
	t.Helper()
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(nonce)
}

func harnessPath(claim, nonce string) string {
	return "/v1/harness-enrollments/" + claim + "/" + nonce
}

// enrolPodAs enrols pod podUID of account through the launcher login launcherID, with a key of
// its own.
func (ts *testServer) enrolPodAs(t *testing.T, launcherID string, launcherKey *ecdsa.PrivateKey, account, podUID string) enrolledPod {
	t.Helper()
	key := newSigningKey(t)
	status, body := ts.launcher(t, launcherKey, launcherID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, key), "pod_token": ts.podToken(t, account, podUID),
	})
	if status != http.StatusCreated {
		t.Fatalf("enrol pod %s of %s = %d %s, want 201", podUID, account, status, body)
	}
	return enrolledPod{uid: podUID, account: account, enrollmentID: decode[wireEnrolled](t, body).EnrollmentID, key: key,
		launcherID: launcherID, launcherKey: launcherKey}
}

// enrolWorkerPod is a pod the daemon's login enrols, as it enrols a claim's executor pod.
func (ts *testServer) enrolWorkerPod(t *testing.T) enrolledPod {
	t.Helper()
	launcherID, launcherKey := ts.mintServiceLauncherCredential(t)
	return ts.enrolPodAs(t, launcherID, launcherKey, workerAccount, uuid.NewString())
}

// enrolHarnessPod is the harness's pod enrolling itself, as agent-secrets enroll --pod --service
// legion-harness does: a token login of the harness's account with its pod's token, then an
// enrollment of that same pod.
func (ts *testServer) enrolHarnessPod(t *testing.T) enrolledPod {
	t.Helper()
	podUID, launcherKey := uuid.NewString(), newSigningKey(t)
	status, body := ts.tokenLogin(t, ts.accountToken(t, harnessAccount, podUID, time.Hour),
		signMachineLoginRequest(t, launcherKey, ts.URL, "", podUID, "legion-harness"))
	if status != http.StatusOK {
		t.Fatalf("the harness's token login = %d %s, want 200", status, body)
	}
	return ts.enrolPodAs(t, decode[wireTokenLogin](t, body).CredentialID, launcherKey, harnessAccount, podUID)
}

// harnessProof is the proof a pod signs with its enrollment's key for path at the broker.
func (ts *testServer) harnessProof(t *testing.T, pod enrolledPod, path string, at time.Time) string {
	t.Helper()
	p, err := proof.Sign(pod.key, pod.enrollmentID, http.MethodPost, ts.URL+path, at)
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return p
}

// askHarness is verifier's call of path relaying proofHeader, none when it is empty.
func (ts *testServer) askHarness(t *testing.T, verifier, path, proofHeader string) (int, []byte) {
	t.Helper()
	headers := map[string]string{"Authorization": "Bearer " + ts.accountToken(t, verifier, "", time.Hour)}
	if proofHeader != "" {
		headers["Proof"] = proofHeader
	}
	return ts.req(t, http.MethodPost, path, headers, nil)
}

func harnessRefused(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
	if code := decode[wireError](t, body).Code; code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
}

// askVerified is verifier's call of path relaying proofHeader, required to answer 200 with the
// contract's body (verifiedHarness).
func (ts *testServer) askVerified(t *testing.T, what, verifier, path, proofHeader string) wireHarnessEnrollment {
	t.Helper()
	status, body := ts.askHarness(t, verifier, path, proofHeader)
	return verifiedHarness(t, what, status, body)
}

func (ts *testServer) createdMicros(t *testing.T, enrollmentID string) int64 {
	t.Helper()
	var created time.Time
	if err := ts.Store.Pool.QueryRow(context.Background(), `select created_at from enrollments where id=$1`, enrollmentID).Scan(&created); err != nil {
		t.Fatalf("read enrollment %s: %v", enrollmentID, err)
	}
	return created.UnixMicro()
}

// verifiedHarness requires a 200 whose body is exactly the contract's seven fields, and returns it.
func verifiedHarness(t *testing.T, what string, status int, body []byte) wireHarnessEnrollment {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", what, status, body)
	}
	fields := decode[map[string]json.RawMessage](t, body)
	for _, name := range []string{"claim", "enrollment_id", "pod_uid", "issuer", "service_account", "key_thumbprint", "epoch"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("%s answered %s, which has no %q", what, body, name)
		}
	}
	if len(fields) != 7 {
		t.Fatalf("%s answered %s, want the seven fields alone", what, body)
	}
	return decode[wireHarnessEnrollment](t, body)
}

func TestAListedVerifierLearnsWhichPodEnrollmentSignedTheProof(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	for _, c := range []struct {
		name, verifier string
		pod            enrolledPod
	}{
		{"the daemon verifies the harness's own pod", daemonAccount, ts.enrolHarnessPod(t)},
		{"the harness verifies a claim's executor pod", harnessAccount, ts.enrolWorkerPod(t)},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := harnessPath(harnessClaim, newHarnessNonce(t))
			got := ts.askVerified(t, c.name, c.verifier, path, ts.harnessProof(t, c.pod, path, time.Now()))
			want := wireHarnessEnrollment{
				Claim: harnessClaim, EnrollmentID: c.pod.enrollmentID, PodUID: c.pod.uid, Issuer: ts.podIssuer.URL(),
				ServiceAccount: c.pod.account, KeyThumbprint: thumbprintOf(t, c.pod.key), Epoch: ts.createdMicros(t, c.pod.enrollmentID),
			}
			if got != want {
				t.Fatalf("%s answered %+v, want %+v", c.name, got, want)
			}
		})
	}
}

func TestAHarnessEnrollmentProofOfAnotherKeyIsInvalid(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	forger := pod
	forger.key = newSigningKey(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	status, body := ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, forger, path, time.Now()))
	harnessRefused(t, "a proof of the pod's enrollment signed with another key", status, body, http.StatusBadRequest, "PROOF_INVALID")
	ts.askVerified(t, "the pod's own proof after it", harnessAccount, path, ts.harnessProof(t, pod, path, time.Now()))
}

func TestARevokedOrLapsedHarnessEnrollmentIsNotLive(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	revoked := ts.enrolWorkerPod(t)
	if status, body := ts.launcher(t, revoked.launcherKey, revoked.launcherID, http.MethodDelete, "/v1/enrollments/"+revoked.enrollmentID, nil); status != http.StatusNoContent {
		t.Fatalf("revoke the pod's enrollment = %d %s, want 204", status, body)
	}
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	status, body := ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, revoked, path, time.Now()))
	harnessRefused(t, "a proof of a revoked enrollment", status, body, http.StatusGone, "ENROLLMENT_NOT_LIVE")

	lapsed := ts.enrolWorkerPod(t)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update enrollments set lease_expires_at = now() - interval '1 minute' where id=$1`, lapsed.enrollmentID); err != nil {
		t.Fatal(err)
	}
	status, body = ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, lapsed, path, time.Now()))
	harnessRefused(t, "a proof of an enrollment past its lease", status, body, http.StatusGone, "ENROLLMENT_NOT_LIVE")

	status, body = ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, enrolledPod{enrollmentID: uuid.NewString(), key: newSigningKey(t)}, path, time.Now()))
	harnessRefused(t, "a proof of an enrollment the broker never made", status, body, http.StatusGone, "ENROLLMENT_NOT_LIVE")
}

func TestAPodThatEnrolsAgainHasALaterEpochAndItsOldEnrollmentIsNotLive(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	old := ts.enrolHarnessPod(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	before := ts.askVerified(t, "the first enrollment", daemonAccount, path, ts.harnessProof(t, old, path, time.Now()))
	if status, body := ts.launcher(t, old.launcherKey, old.launcherID, http.MethodDelete, "/v1/enrollments/"+old.enrollmentID, nil); status != http.StatusNoContent {
		t.Fatalf("the harness revokes its enrollment = %d %s, want 204", status, body)
	}
	again := ts.enrolPodAs(t, old.launcherID, old.launcherKey, harnessAccount, old.uid)
	if again.enrollmentID == old.enrollmentID {
		t.Fatal("the pod's second enrollment kept the first one's id")
	}
	after := ts.askVerified(t, "the second enrollment", daemonAccount, path, ts.harnessProof(t, again, path, time.Now()))
	if after.PodUID != before.PodUID || after.Epoch <= before.Epoch {
		t.Fatalf("the pod's second enrollment = pod %s epoch %d, want pod %s and an epoch above %d", after.PodUID, after.Epoch, before.PodUID, before.Epoch)
	}
	status, body := ts.askHarness(t, daemonAccount, path, ts.harnessProof(t, old, path, time.Now()))
	harnessRefused(t, "a proof of the pod's first enrollment", status, body, http.StatusGone, "ENROLLMENT_NOT_LIVE")
}

func TestAHarnessEnrollmentProofIsUsedOnce(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	p := ts.harnessProof(t, pod, path, time.Now())
	ts.askVerified(t, "the proof", harnessAccount, path, p)
	status, body := ts.askHarness(t, harnessAccount, path, p)
	harnessRefused(t, "the same proof again", status, body, http.StatusConflict, "PROOF_REPLAYED")
	status, body = ts.askHarness(t, daemonAccount, path, p)
	harnessRefused(t, "the same proof relayed by another verifier", status, body, http.StatusConflict, "PROOF_REPLAYED")
}

func TestAStaleHarnessEnrollmentProofIsRefused(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	for _, c := range []struct {
		name string
		at   time.Time
	}{
		{"signed two minutes ago", time.Now().Add(-2 * time.Minute)},
		{"signed two minutes ahead", time.Now().Add(2 * time.Minute)},
	} {
		status, body := ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, pod, path, c.at))
		harnessRefused(t, "a proof "+c.name, status, body, http.StatusConflict, "PROOF_STALE")
	}
}

func TestAHarnessEnrollmentProofServesOnlyItsClaimNonceAndRoute(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	nonce := newHarnessNonce(t)
	path := harnessPath(harnessClaim, nonce)
	sign := func(method, url string) string {
		t.Helper()
		p, err := proof.Sign(pod.key, pod.enrollmentID, method, url, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	otherScheme := "https://" + strings.TrimPrefix(ts.URL, "http://")
	if strings.HasPrefix(ts.URL, "https://") {
		otherScheme = "http://" + strings.TrimPrefix(ts.URL, "https://")
	}
	for _, c := range []struct{ name, proof string }{
		{"another claim", sign(http.MethodPost, ts.URL+harnessPath("issue-4821-reviewer", nonce))},
		{"another nonce, another connection's", sign(http.MethodPost, ts.URL+harnessPath(harnessClaim, newHarnessNonce(t)))},
		{"another route", sign(http.MethodGet, ts.URL+"/v1/enrollments/self")},
		{"another method", sign(http.MethodGet, ts.URL+path)},
		{"another host", sign(http.MethodPost, "https://secrets.other.example"+path)},
		// A pod or daemon configured with a broker URL that is not byte for byte the broker's
		// public URL signs a target the broker must refuse.
		{"the broker's host under another scheme", sign(http.MethodPost, otherScheme+path)},
		{"the broker's URL with a trailing slash", sign(http.MethodPost, ts.URL+"/"+path)},
		{"an in-cluster name of the broker", sign(http.MethodPost, "http://broker.example-ns.svc.cluster.local"+path)},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := ts.askHarness(t, harnessAccount, path, c.proof)
			harnessRefused(t, "a proof signed for "+c.name, status, body, http.StatusBadRequest, "PROOF_INVALID")
		})
	}
	status, body := ts.req(t, http.MethodGet, "/v1/enrollments/self", map[string]string{"Proof": ts.harnessProof(t, pod, path, time.Now())}, nil)
	harnessRefused(t, "this route's proof sent to another route", status, body, http.StatusUnauthorized, "PROOF_INVALID")
}

func TestOnlyAListedServiceVerifiesAHarnessEnrollment(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	p := ts.harnessProof(t, pod, path, time.Now())
	status, body := ts.askHarness(t, otherDaemonAccount, path, p)
	harnessRefused(t, "a service BROKER_SERVICE_LOGINS lists and BROKER_HARNESS_ENROLLMENT_VERIFIERS does not", status, body, http.StatusForbidden, "HARNESS_VERIFIER_NOT_LISTED")
	status, body = ts.askHarness(t, unlistedAccount, path, p)
	harnessRefused(t, "an account BROKER_SERVICE_LOGINS does not list", status, body, http.StatusForbidden, "ACCOUNT_NOT_LISTED")
	status, body = ts.req(t, http.MethodPost, path, map[string]string{"Proof": p}, nil)
	harnessRefused(t, "no bearer", status, body, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
	ts.askVerified(t, "a listed verifier's call with the proof the refused calls carried", harnessAccount, path, p)

	unset := newTestServer(t)
	other := unset.enrolWorkerPod(t)
	status, body = unset.askHarness(t, daemonAccount, path, unset.harnessProof(t, other, path, time.Now()))
	harnessRefused(t, "the daemon on a broker without BROKER_HARNESS_ENROLLMENT_VERIFIERS", status, body, http.StatusForbidden, "HARNESS_VERIFIER_NOT_LISTED")
}

// newCountedHarnessServer is a broker whose proof verifier counts each call it makes to the
// proof and enrollment store: the enrollment lookup, the launcher lookup and the jti table. The
// route reads the pod's enrollment only with the id the verified proof names, so a request that
// makes no call here reads no enrollment either.
func newCountedHarnessServer(t *testing.T, verifiers api.HarnessVerifiers) (*testServer, *atomic.Int64) {
	t.Helper()
	calls := new(atomic.Int64)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.ServiceLogins[harnessAccount] = enroll.ServiceLogin{Service: "legion-harness"}
		d.HarnessVerifiers = verifiers
		inner := d.Proof
		d.Proof = &proof.Verifier{
			Skew: inner.Skew,
			Lookup: func(ctx context.Context, id string) (proof.Enrollment, bool, error) {
				calls.Add(1)
				return inner.Lookup(ctx, id)
			},
			LookupLauncher: func(ctx context.Context, id string) (string, bool, error) {
				calls.Add(1)
				return inner.LookupLauncher(ctx, id)
			},
			Replay: func(ctx context.Context, jti string, expires time.Time) (bool, error) {
				calls.Add(1)
				return inner.Replay(ctx, jti, expires)
			},
		}
	})
	return ts, calls
}

func TestAnUnlistedCallerIsRefusedBeforeTheProofOrEnrollmentStore(t *testing.T) {
	t.Parallel()
	refusedWithoutACall := func(t *testing.T, ts *testServer, calls *atomic.Int64, caller, name string) (path, p string) {
		t.Helper()
		pod := ts.enrolWorkerPod(t)
		path = harnessPath(harnessClaim, newHarnessNonce(t))
		p = ts.harnessProof(t, pod, path, time.Now())
		before := calls.Load()
		status, body := ts.askHarness(t, caller, path, p)
		harnessRefused(t, name, status, body, http.StatusForbidden, "HARNESS_VERIFIER_NOT_LISTED")
		if n := calls.Load() - before; n != 0 {
			t.Errorf("%s: the refusal made %d proof or enrollment store calls, want none", name, n)
		}
		return path, p
	}

	listed, calls := newCountedHarnessServer(t, api.HarnessVerifiers{daemonAccount: {}, harnessAccount: {}})
	path, p := refusedWithoutACall(t, listed, calls, otherDaemonAccount, "a logged-in service the list does not name")
	// The counter sees the store calls of a call the list admits, so the zero above is not blind.
	before := calls.Load()
	listed.askVerified(t, "a listed verifier's call with the same proof", harnessAccount, path, p)
	if calls.Load() == before {
		t.Fatal("a listed verifier's call made no counted store call, so the counter cannot see the route's calls")
	}

	unset, unsetCalls := newCountedHarnessServer(t, nil)
	refusedWithoutACall(t, unset, unsetCalls, daemonAccount, "a logged-in service on a broker with the setting unset")
	refusedWithoutACall(t, unset, unsetCalls, harnessAccount, "the harness's own login on a broker with the setting unset")
}

func TestAHarnessEnrollmentRequestWithABodyIsRefused(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	p := ts.harnessProof(t, pod, path, time.Now())
	headers := map[string]string{"Authorization": "Bearer " + ts.accountToken(t, harnessAccount, "", time.Hour), "Proof": p}
	status, body := ts.req(t, http.MethodPost, path, headers, map[string]any{})
	harnessRefused(t, "a request with a JSON body", status, body, http.StatusBadRequest, "REQUEST_INVALID")
	chunked := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+path, io.MultiReader(strings.NewReader("x")), headers))
	harnessRefused(t, "a request with a body of no stated length", chunked.status, chunked.body, http.StatusBadRequest, "REQUEST_INVALID")
	ts.askVerified(t, "the same proof with no body", harnessAccount, path, p)
}

func TestAHarnessEnrollmentNeedsExactlyOneProof(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))
	status, body := ts.askHarness(t, harnessAccount, path, "")
	harnessRefused(t, "a request with no Proof header", status, body, http.StatusBadRequest, "REQUEST_INVALID")
	req := request(t, http.MethodPost, ts.URL+path, nil, map[string]string{"Authorization": "Bearer " + ts.accountToken(t, harnessAccount, "", time.Hour)})
	req.Header.Add("Proof", ts.harnessProof(t, pod, path, time.Now()))
	req.Header.Add("Proof", ts.harnessProof(t, pod, path, time.Now()))
	two := send(t, http.DefaultClient, req)
	harnessRefused(t, "a request with two Proof headers", two.status, two.body, http.StatusBadRequest, "REQUEST_INVALID")
}

func TestAHarnessEnrollmentPathOfAnotherShapeIsRefused(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	pod := ts.enrolWorkerPod(t)
	nonce := newHarnessNonce(t)
	zeros := strings.Repeat("A", 43)
	for _, c := range []struct{ name, claim, nonce string }{
		{"a claim with a capital", "Issue-4821", nonce},
		{"a claim that starts with a digit", "4821-implementer", nonce},
		{"a claim of 129 characters", "a" + strings.Repeat("b", 128), nonce},
		{"a nonce of 31 bytes", harnessClaim, zeros[:42]},
		{"a padded nonce", harnessClaim, zeros + "="},
		{"a nonce of 33 bytes", harnessClaim, zeros + "AA"},
		{"a nonce in standard base64", harnessClaim, "+" + zeros[1:]},
		{"a nonce whose spare bits are set", harnessClaim, zeros[:42] + "B"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := harnessPath(c.claim, c.nonce)
			status, body := ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, pod, path, time.Now()))
			harnessRefused(t, "a valid proof of "+path, status, body, http.StatusBadRequest, "REQUEST_INVALID")
		})
	}
	// The broker checks a proof's htu against the decoded path alone, so the route refuses any
	// other spelling of the URL the proof names.
	path := harnessPath(harnessClaim, nonce)
	for _, c := range []struct{ name, target string }{
		{"a query", path + "?claim=other"},
		{"an empty query", path + "?"},
		{"an escaped letter in the claim", harnessPath("issue-4821-impl%65menter", nonce)},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := ts.askHarness(t, harnessAccount, c.target, ts.harnessProof(t, pod, path, time.Now()))
			harnessRefused(t, "a valid proof of "+path+" sent as "+c.target, status, body, http.StatusBadRequest, "REQUEST_INVALID")
		})
	}
}

func TestOnlyAPodsVerifiedEnrollmentIsAHarnessEnrollment(t *testing.T) {
	t.Parallel()
	ts := newHarnessVerifierServer(t)
	path := harnessPath(harnessClaim, newHarnessNonce(t))

	sessionID, sessionKey := ts.newSessionEnrollment(t, "harness-session", testApprover)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update enrollments set subject=$2, issuer=$3 where id=$1`,
		sessionID, workerAccount, ts.podIssuer.URL()); err != nil {
		t.Fatal(err)
	}
	status, body := ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, enrolledPod{enrollmentID: sessionID, key: sessionKey}, path, time.Now()))
	harnessRefused(t, "a session's enrollment that records an account and issuer", status, body, http.StatusGone, "ENROLLMENT_NOT_A_POD")

	unverified := ts.enrolWorkerPod(t)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update enrollments set issuer=null where id=$1`, unverified.enrollmentID); err != nil {
		t.Fatal(err)
	}
	status, body = ts.askHarness(t, harnessAccount, path, ts.harnessProof(t, unverified, path, time.Now()))
	harnessRefused(t, "a pod's enrollment that records no issuer", status, body, http.StatusGone, "ENROLLMENT_NOT_A_POD")

	harness := ts.enrolHarnessPod(t)
	launcherProof, err := proof.SignLauncher(harness.launcherKey, harness.launcherID, http.MethodPost, ts.URL+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body = ts.askHarness(t, daemonAccount, path, launcherProof)
	harnessRefused(t, "the proof of the launcher login that enrolled the pod", status, body, http.StatusBadRequest, "PROOF_INVALID")
}

// TestAPodEndedBetweenItsProofAndItsIdentityReadIsNotLive stores the end of a pod after the proof
// verifier read its enrollment as live and before the route reads the pod's identity. An end is
// stored before it cuts the enrollment's lease, so only an identity read that checks stored ends
// refuses the pod.
func TestAPodEndedBetweenItsProofAndItsIdentityReadIsNotLive(t *testing.T) {
	t.Parallel()
	var ts *testServer
	var endAfterTheProof atomic.Pointer[string]
	stored := make(chan error, 1)
	ts = newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.ServiceLogins[harnessAccount] = enroll.ServiceLogin{Service: "legion-harness"}
		d.HarnessVerifiers = api.HarnessVerifiers{daemonAccount: {}, harnessAccount: {}}
		inner := d.Proof
		d.Proof = &proof.Verifier{
			Skew:           inner.Skew,
			Lookup:         inner.Lookup,
			LookupLauncher: inner.LookupLauncher,
			// The verifier calls Replay after it read the enrollment as live.
			Replay: func(ctx context.Context, jti string, expires time.Time) (bool, error) {
				fresh, err := inner.Replay(ctx, jti, expires)
				if pod := endAfterTheProof.Swap(nil); pod != nil {
					stored <- pgx.BeginFunc(ctx, ts.Store.Pool, func(tx pgx.Tx) error {
						_, err := serviceends.StoreEnd(ctx, tx, serviceends.End{Kind: serviceends.KindPod, Record: *pod, Reason: "its token leaked", By: "operator@example.com"})
						return err
					})
				}
				return fresh, err
			},
		}
	})
	ending, other := ts.enrolWorkerPod(t), ts.enrolWorkerPod(t)

	path := harnessPath(harnessClaim, newHarnessNonce(t))
	if got := ts.askVerified(t, "the pod's proof with no end stored", harnessAccount, path, ts.harnessProof(t, ending, path, time.Now())); got.PodUID != ending.uid {
		t.Fatalf("the pod's proof with no end stored answered pod %s, want %s", got.PodUID, ending.uid)
	}

	path = harnessPath(harnessClaim, newHarnessNonce(t))
	p := ts.harnessProof(t, ending, path, time.Now())
	endAfterTheProof.Store(&ending.uid)
	status, body := ts.askHarness(t, harnessAccount, path, p)
	select {
	case err := <-stored:
		if err != nil {
			t.Fatalf("store the pod's end after its proof check: %v", err)
		}
	default:
		t.Fatal("the route made no Replay call, so no end was stored between the proof check and the identity read")
	}
	var leased int
	if err := ts.Store.Pool.QueryRow(context.Background(), `select count(*) from enrollments
		where id=$1 and revoked_at is null and enrollment_lease_live(lease_expires_at)`, ending.enrollmentID).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 1 {
		t.Fatalf("the stored end cut the pod's lease (%d leased rows), so the test cannot see whether the identity read checks stored ends", leased)
	}
	harnessRefused(t, "a proof of a pod whose end was stored after the proof check", status, body, http.StatusGone, "ENROLLMENT_NOT_LIVE")

	path = harnessPath(harnessClaim, newHarnessNonce(t))
	got := ts.askVerified(t, "another pod's proof after the end", harnessAccount, path, ts.harnessProof(t, other, path, time.Now()))
	if got.PodUID != other.uid || got.EnrollmentID != other.enrollmentID {
		t.Fatalf("another pod's proof after the end answered pod %s enrollment %s, want pod %s enrollment %s", got.PodUID, got.EnrollmentID, other.uid, other.enrollmentID)
	}
}
