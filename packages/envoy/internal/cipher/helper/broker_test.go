// packages/envoy/internal/cipher/helper/broker_test.go
//go:build linux

package helper

import (
	"context"
	"crypto"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testwait"
)

// failAlways, set as a failure count (failFirst, revokeFailFirst), fails every such call a test
// can make.
const failAlways = 1 << 30

// fakeBroker records enrollment traffic. It answers 201 for a new thumbprint, 200 for a repeat
// (the contract's idempotent enroll), 401 LAUNCHER_INVALID for a missing or forced-invalid Proof
// header, and verifies renew proofs against the thumbprint it enrolled. leaseExpiry models the
// real broker's enrollment row surviving its own lease: Renew refuses (401) once the current time
// is past the enrollment's stored expiry, WITHOUT deleting anything, and a repeat Enroll for that
// same thumbprint (the idempotent-enroll conflict path) answers with the SAME enrollment id and
// the SAME stored (possibly already-expired) lease rather than a freshly computed one — the real
// bug C2's fix works around. runtimeIDToID additionally models the real broker's OTHER
// idempotent-enroll conflict key, (launcher_credential_id, runtime_id) rather than thumbprint
// (a review finding on Recover's ordering): an Enroll whose runtime_id already
// has a different, still-live enrollment id refuses with 409 ALREADY_ENROLLED, whatever
// thumbprint it carries — exactly the conflict a fresh Recover enroll racing ahead of the old
// row's revoke can hit for real, which byTP alone (keyed on the NEW session's fresh thumbprint)
// can never reproduce. conflicts counts how many times that 409 fired, so a test can assert none
// ever did. revokeFirstGate, when set, holds the FIRST DELETE this fake receives (dropped for
// every later one) until the test closes it, so a test can hold an old row "live" and prove the
// helper never calls Enroll for that runtime_id before the held DELETE actually clears it —
// without holding f.mu while it waits, which would just serialize the racing Enroll behind
// the DELETE instead of letting a genuinely concurrent (buggy) caller collide with it.
// revokeFailFirst, when set, answers the next N DELETEs with 503 before any of them touches the
// row — an unreachable broker, as opposed to revokeFirstGate's merely slow one — so a revoke
// stuck retrying with backoff can be observed and torn down mid-retry. revokeAttempts counts
// every DELETE this fake received, whether it failed or actually deleted the row, independent of
// revokeFailFirst, so a test can poll for exactly when an attempt has been answered instead of
// guessing with a raw sleep. revokeForbidden answers a DELETE of each id it names with 403
// OPERATOR_MISMATCH, as the broker does for an enrollment made under another operator's launcher
// credential, and revokeNotEnrolling with 403 NOT_ENROLLING_CREDENTIAL, as it does for one made
// under another credential of no operator — a machine whose credential was replaced.
//
// The launcher half (Enroll, Revoke) now authenticates with a Proof header carrying an "lid"
// claim instead of a bearer token: enrollUnauthorizedNext simulates an
// expired or revoked credential (401 LAUNCHER_INVALID) independent of failFirst's unrelated 503.
// The fake also serves the OAuth device grant a Broker.Login talks to: POST
// /v1/oauth/device_authorization verifies the posted request object with
// record.VerifyRequestObject and that dpop_jkt is its key, and mints a device code and user code;
// POST /v1/oauth/token requires a DPoP proof of that key on every call and answers the device code
// grant with loginOutcome ("issued" by default, or "denied"/"expired" when a test sets it before
// Login, or "pending" to hold the login undecided until the test sets "issued"), minting a fresh
// credential id on "issued". It answers each code at the status the real broker's OAuth library,
// authelia.com/provider/oauth2, gives it: access_denied 403, the others 400. It answers the
// refresh grant with refreshOutcome ("" rotates the refresh
// token and moves the expiry, "invalid_grant" refuses it, "unavailable" answers 503,
// "rate_limited" answers the broker's 429 invalid_request with Retry-After 1).
type fakeBroker struct {
	mu                 sync.Mutex
	srv                *httptest.Server
	enrolled           map[string]string    // enrollment id -> thumbprint
	byTP               map[string]string    // thumbprint -> enrollment id
	runtimeIDToID      map[string]string    // runtime_id -> the currently live enrollment id for it
	leaseExpiry        map[string]time.Time // enrollment id -> its current lease expiry
	posts              []map[string]any
	deletes            []string
	renews             int
	conflicts          int           // 409 ALREADY_ENROLLED answers from the runtime_id-keyed conflict path
	failFirst          int           // 503 this many enroll calls first
	revokeFirstGate    chan struct{} // the first DELETE waits for this to close before it removes its row
	revokeFailFirst    int           // 503 this many DELETE calls first, row untouched (an unreachable broker)
	revokeAttempts     int           // every DELETE this fake received, failed or not
	lease              time.Duration // lease length the fake grants; 900 s unless a test shortens it
	seen               map[string]bool
	revokeForbidden    map[string]bool
	revokeNotEnrolling map[string]bool
	next               int // ids are minted, never derived from the key, like the broker's uuids

	lastAuthorization      string // the Authorization header the most recent Enroll call carried; must stay empty
	enrollUnauthorizedNext int    // fail the next N Enroll calls with 401 LAUNCHER_INVALID (an expired/revoked credential)
	lastProof              string // the Proof header the most recent Enroll call carried
	lastProofURL           string // the exact URL that Proof header was signed for

	enrollHeldFor string
	// enrollRestricted answers every enroll 403 RESTRICTED_MEMBER_ENROLLS_NOTHING, as the broker
	// answers an enrollment under a machine login whose person Dispatch calls a restricted member
	// (enroll.ErrRestrictedMember).
	enrollRestricted bool
	// enrollUncheckable answers every enroll 503 MEMBER_KIND_UNCHECKABLE, as the broker answers an
	// enrollment while it cannot learn whether Dispatch calls the login's person a restricted
	// member (projectaccess.MemberKindUncheckable), having written nothing.
	enrollUncheckable bool
	// enrollPage answers every enroll with this status and a front door's HTML page, as a proxy
	// in front of the broker answers in its place; zero answers none.
	enrollPage int

	lastLoginRequest   string // the compact request object the most recent device authorization carried
	pendingThumbprint  string // the embedded key's thumbprint from that request object
	deviceCode         string // the device code minted for the most recent login
	pendingCode        string // the user code minted for the most recent login
	loginOutcome       string // what the device code grant answers: "issued", "pending", "denied", or "expired"
	issuedCredentialID string // the launcher credential id minted for the most recent "issued" login
	// loginLifetime is how long an issued or refreshed credential lives: the token answer names
	// credential_expires_at that far past it, a week unless a test shortens it; zero names none, a
	// token answer the helper cannot keep.
	loginLifetime  time.Duration
	refreshTokens  map[string]string // live refresh token -> the credential it refreshes
	refreshOutcome string            // what the refresh grant answers: "" (rotate), "invalid_grant", "unavailable", "rate_limited" or "no_refresh_token" (a 200 naming none)
	refreshWords   string            // the error_description of a refresh refused invalid_grant, none when empty
	retired        []string          // credential ids POST /v1/operator/machines/{id}/retire was asked for
	refreshes      int               // refresh grants answered
	tokens         int               // tokens minted, for unique values
	// refreshGate, when set, holds every refresh grant until the test closes it, and
	// refreshArrivals counts every refresh grant on arrival, before the gate, so a test can hold a
	// refresh in flight for exactly as long as it needs.
	refreshGate     chan struct{}
	refreshArrivals int

	// refuseRenewNext answers the next N renews 401. renewRefusalCode defaults to
	// ENROLLMENT_NOT_LIVE, the current broker's terminal renewal verdict; a test names
	// PROOF_INVALID to model a retryable proof-skew failure. A renew that renewFail also covers
	// gets its 503 first.
	refuseRenewNext  int
	renewRefusalCode string
	// enrollGate, when set, holds every enroll POST until the test closes it, so a test can keep a
	// session enrolling for exactly as long as it needs.
	enrollGate chan struct{}
	// enrollArrivals counts every enroll POST this fake received, on arrival and before any gate, so
	// a test can tell that an enroll is waiting at the gate.
	enrollArrivals int
	// heldSessions are omp session ids this broker keeps for ANOTHER principal: an enroll
	// stating one is refused 403 SESSION_HELD, as the real broker refuses a name whose carry
	// principal is not the enrolling one (enroll.ErrSessionHeld). Set before the helper runs.
	heldSessions map[string]bool
	// renewGate, when set, holds every renew until the test closes it. A renew reads the gate as it
	// arrives, so a test can hold one renew, swap in another gate for the next, and release them
	// one at a time.
	renewGate chan struct{}
	// renewAttempts counts every renew this fake received, on arrival and before any gate, so a
	// test can tell that a renew is waiting at the gate.
	renewAttempts int
	// renewFail answers the next N renews 503 without touching the lease: an outage, not a
	// refusal. It is checked before refuseRenewNext, so with both set the 503s come first.
	renewFail int
	// nextLease, when set, is the lease the next new enrollment gets, and that enrollment clears
	// it, so every later one gets lease. A test gives one enrollment a lease short enough that it
	// renews soon, and nothing it re-enrolls can lapse under the test however the steps interleave.
	nextLease time.Duration
	// clock, when set, is the clock the fake's leases and credential lifetimes run on: the end it
	// gives an enrollment or a renew, the moment it reads a renew's lease at, and the expiry it
	// names for an issued or refreshed credential. Nil is the wall clock. A test that fires the
	// helper's renews or refreshes on a fake clock sets the same clock here, so no lease or
	// credential can end while the test holds that clock still, however slow the host is, and a
	// refresh the test fires names a later expiry than the one it replaces.
	clock func() time.Time
	// refuseKinds answers an enroll naming one of these kinds 400 INVALID_KIND, as a broker before
	// the session kind refuses "session".
	refuseKinds map[string]bool
	// deviceAuthFail answers the next N device authorizations 503 without reading them: an outage
	// of the broker's OAuth front door, whose 503 can come after the broker acted.
	deviceAuthFail int
	// deviceAuthHold, when set, holds every device authorization until its request's context ends
	// (the client has given up on it). deviceAuthHeld counts each such request once the hold has
	// read it, so a test can tell the request reached the broker before it ends it, and
	// deviceAuthEnded counts each end, so a test can tell that the helper ended the request rather
	// than left it running.
	deviceAuthHold  bool
	deviceAuthHeld  int
	deviceAuthEnded int
	// revokeGate, when set, holds every DELETE until the test closes it, after revokeAttempts has
	// counted it, so a test can keep a revoke in flight for exactly as long as it needs.
	revokeGate chan struct{}
	// enrollEmpty2xx answers every enroll 200 with {} — no enrollment_id — a 2xx the helper cannot
	// read, so the outcome is unknown. deviceAuthEmpty2xx does the same for the device
	// authorization, answering 200 with no device_code or user_code.
	enrollEmpty2xx     bool
	deviceAuthEmpty2xx bool
	// enrollEchoProof answers the next N enrolls 201 with an enrollment_id that echoes the Proof
	// header the enrol carried, as whatever answers in the broker's place can, and echoed is each
	// proof such an answer echoed.
	enrollEchoProof int
	echoed          []string
	// deviceAuthFields, when set, replaces the device authorization answer's own pairs with its
	// own, a nil value removing its pair: a broker naming another interval or lifetime, or none.
	deviceAuthFields map[string]any
	// oauthErrorStatus, when set, is the status of every OAuth error the token endpoint answers, in
	// place of its own: a broker, or a proxy before it, answering 5xx, 408 or 429 with a body that
	// still names access_denied, expired_token or invalid_grant, or another refusal status.
	// devicePolls counts every device code grant the token endpoint receives, whatever it answers.
	oauthErrorStatus int
	devicePolls      int
	// devicePollAnswer, when set, is handed each device code grant with a known code and a valid
	// proof, by its count among devicePolls, and answers it where it returns true. It runs under mu.
	devicePollAnswer func(poll int, w http.ResponseWriter) bool
}

func newFakeBroker(t *testing.T) *fakeBroker {
	f := &fakeBroker{
		enrolled: map[string]string{}, byTP: map[string]string{}, runtimeIDToID: map[string]string{},
		leaseExpiry: map[string]time.Time{}, seen: map[string]bool{}, lease: 900 * time.Second,
		loginOutcome: "issued", loginLifetime: 7 * 24 * time.Hour, refreshTokens: map[string]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enrollments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.enrollArrivals++
		gate := f.enrollGate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lastAuthorization = r.Header.Get("Authorization")
		f.lastProof, f.lastProofURL = r.Header.Get("Proof"), f.srv.URL+"/v1/enrollments"
		if f.lastProof == "" || f.enrollUnauthorizedNext > 0 {
			if f.enrollUnauthorizedNext > 0 {
				f.enrollUnauthorizedNext--
			}
			writeJSON(w, 401, map[string]string{"code": "LAUNCHER_INVALID", "error": "the launcher credential is not valid"})
			return
		}
		if f.enrollHeldFor != "" {
			writeJSON(w, 403, map[string]string{"code": "MEMBERSHIP_HELD",
				"error": f.enrollHeldFor + "'s credentials are held by Dispatch; they work again when " + f.enrollHeldFor + " signs in to Dispatch, or when Dispatch can confirm " + f.enrollHeldFor + " with Google again"})
			return
		}
		if f.enrollRestricted {
			writeJSON(w, 403, map[string]string{"code": "RESTRICTED_MEMBER_ENROLLS_NOTHING",
				"error": "a restricted member's machine login enrolls no session, and the broker releases no secret to that person's agents: ada@example.com is a restricted member"})
			return
		}
		if f.enrollUncheckable {
			writeJSON(w, 503, map[string]string{"code": "MEMBER_KIND_UNCHECKABLE",
				"error": "whether Dispatch calls ada@example.com a restricted member cannot be read: the broker could not ask Dispatch"})
			return
		}
		if f.enrollPage != 0 {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(f.enrollPage)
			_, _ = fmt.Fprintf(w, "<html><body><h1>%d %s</h1></body></html>", f.enrollPage, http.StatusText(f.enrollPage))
			return
		}
		if f.failFirst > 0 {
			f.failFirst--
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		if f.enrollEmpty2xx {
			writeJSON(w, 200, map[string]string{})
			return
		}
		if f.enrollEchoProof > 0 {
			f.enrollEchoProof--
			f.echoed = append(f.echoed, f.lastProof)
			writeJSON(w, 201, map[string]string{"enrollment_id": "Proof " + f.lastProof, "lease_expires_at": time.Now().Add(f.lease).UTC().Format(time.RFC3339Nano)})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.posts = append(f.posts, body)
		if kind, _ := body["kind"].(string); f.refuseKinds[kind] {
			writeJSON(w, 400, map[string]string{"code": "INVALID_KIND", "error": `kind must be "box", "host", or "pod"`})
			return
		}
		if sid, _ := body["session_id"].(string); f.heldSessions[sid] {
			writeJSON(w, 403, map[string]string{"code": "SESSION_HELD",
				"error": "the session " + sid + " belongs to another principal; enrol under a name of your own"})
			return
		}
		tp, _ := body["thumbprint"].(string)
		if id, ok := f.byTP[tp]; ok {
			// The idempotent-enroll conflict path: the real broker answers with the SAME id and
			// its CURRENT stored lease, which may already be in the past — it does not refresh
			// it, which is exactly what lets a lapsed id keep coming back forever until it is
			// explicitly revoked.
			writeJSON(w, 200, map[string]string{"enrollment_id": id, "lease_expires_at": f.leaseExpiry[id].UTC().Format(time.RFC3339Nano)})
			return
		}
		rid, _ := body["runtime_id"].(string)
		if existingID, ok := f.runtimeIDToID[rid]; ok {
			if _, live := f.enrolled[existingID]; live {
				// The runtime_id-keyed conflict path (enroll.go's recoverConflict): a different
				// key for a runtime that already has a live row is refused outright, not handed
				// a fresh enrollment.
				f.conflicts++
				writeJSON(w, 409, map[string]string{"code": "ALREADY_ENROLLED", "error": "this runtime is already enrolled and live"})
				return
			}
		}
		f.next++
		id := fmt.Sprintf("enr-%d", f.next)
		d := f.lease
		if f.nextLease > 0 {
			d, f.nextLease = f.nextLease, 0
		}
		lease := f.now().Add(d)
		f.enrolled[id], f.byTP[tp] = tp, id
		f.leaseExpiry[id] = lease
		f.runtimeIDToID[rid] = id
		writeJSON(w, 201, map[string]string{"enrollment_id": id, "lease_expires_at": lease.UTC().Format(time.RFC3339Nano)})
	})
	mux.HandleFunc("DELETE /v1/enrollments/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proof") == "" {
			writeJSON(w, 401, map[string]string{"code": "LAUNCHER_INVALID", "error": "no proof presented"})
			return
		}
		f.mu.Lock()
		f.revokeAttempts++
		gate := f.revokeGate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		if f.revokeForbidden[r.PathValue("id")] {
			f.mu.Unlock()
			writeJSON(w, 403, map[string]string{"code": "OPERATOR_MISMATCH", "error": "the enrollment belongs to another operator"})
			return
		}
		if f.revokeNotEnrolling[r.PathValue("id")] {
			f.mu.Unlock()
			writeJSON(w, 403, map[string]string{"code": "NOT_ENROLLING_CREDENTIAL", "error": "only the launcher credential that created this enrollment may revoke it"})
			return
		}
		if f.revokeFailFirst > 0 {
			f.revokeFailFirst--
			f.mu.Unlock()
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		firstGate := f.revokeFirstGate
		f.revokeFirstGate = nil
		f.mu.Unlock()
		if firstGate != nil {
			// Deliberately outside the lock: a held DELETE must let a concurrent (buggy)
			// Enroll for the same runtime_id observe the row as still live while it waits,
			// which holding f.mu here would instead serialize away.
			<-firstGate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		f.deletes = append(f.deletes, id)
		if tp, ok := f.enrolled[id]; ok {
			delete(f.byTP, tp)
			delete(f.enrolled, id)
			delete(f.leaseExpiry, id)
			w.WriteHeader(204)
			return
		}
		w.WriteHeader(404)
	})
	mux.HandleFunc("POST /v1/enrollments/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.renewAttempts++
		gate := f.renewGate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		if f.renewFail > 0 {
			f.renewFail--
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		if f.refuseRenewNext > 0 {
			f.refuseRenewNext--
			code := f.renewRefusalCode
			if code == "" {
				code = "ENROLLMENT_NOT_LIVE"
			}
			message := "enrollment is not live"
			if code == "PROOF_INVALID" {
				message = "iat outside the proof skew"
			}
			writeJSON(w, 401, map[string]string{"code": code, "error": message})
			return
		}
		v := &proof.Verifier{
			Skew: time.Minute,
			Lookup: func(_ context.Context, eid string) (string, bool, error) {
				tp, ok := f.enrolled[eid]
				return tp, ok, nil
			},
			Replay: func(_ context.Context, jti string, _ time.Time) (bool, error) {
				if f.seen[jti] {
					return false, nil
				}
				f.seen[jti] = true
				return true, nil
			},
		}
		sub, err := v.Verify(r.Context(), r.Header.Get("Proof"), "POST", f.srv.URL+"/v1/enrollments/"+id+"/renew", time.Now())
		switch {
		case errors.Is(err, proof.ErrNotLive):
			// As the broker's renew route answers a proof naming an enrollment it no longer holds.
			writeJSON(w, 401, map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
			return
		case err != nil || sub.EnrollmentID != id:
			writeJSON(w, 401, map[string]string{"code": "PROOF_INVALID", "error": "proof invalid"})
			return
		}
		// The enrollment row itself survives its own lease — a renew past that stored expiry is
		// refused, but nothing about the enrollment is deleted; only Revoke deletes it.
		if exp, ok := f.leaseExpiry[id]; ok && !f.now().Before(exp) {
			writeJSON(w, 401, map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
			return
		}
		f.renews++
		lease := f.now().Add(f.lease)
		f.leaseExpiry[id] = lease
		writeJSON(w, 200, map[string]string{"lease_expires_at": lease.UTC().Format(time.RFC3339Nano)})
	})
	mux.HandleFunc("POST /v1/oauth/device_authorization", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if f.deviceAuthHold {
			f.mu.Unlock()
			// The server watches the connection for the client's close, which is what ends the
			// request's context, only once the request's body is read.
			_ = r.ParseForm()
			f.mu.Lock()
			f.deviceAuthHeld++
			f.mu.Unlock()
			<-r.Context().Done()
			f.mu.Lock()
			f.deviceAuthEnded++
			f.mu.Unlock()
			return
		}
		defer f.mu.Unlock()
		if f.deviceAuthFail > 0 {
			f.deviceAuthFail--
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		if f.deviceAuthEmpty2xx {
			writeJSON(w, 200, map[string]any{})
			return
		}
		_ = r.ParseForm()
		f.lastLoginRequest = r.PostForm.Get("request")
		ro, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
		if err != nil || r.PostForm.Get("client_id") != oauthwire.ClientID || r.PostForm.Get("dpop_jkt") != ro.Thumbprint {
			writeJSON(w, 400, map[string]string{"error": "invalid_request", "error_description": fmt.Sprintf("REQUEST_INVALID: %v", err)})
			return
		}
		f.pendingThumbprint = ro.Thumbprint
		f.next++
		f.deviceCode = fmt.Sprintf("device-%d", f.next)
		f.pendingCode = fakeConfirmationCode()
		answer := map[string]any{"device_code": f.deviceCode, "user_code": f.pendingCode, "verification_uri": f.srv.URL, "expires_in": 900, "interval": 1}
		for name, value := range f.deviceAuthFields {
			if value == nil {
				delete(answer, name)
			} else {
				answer[name] = value
			}
		}
		writeJSON(w, 200, answer)
	})
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		gate := f.refreshGate
		if r.PostForm.Get("grant_type") == "refresh_token" {
			f.refreshArrivals++
		} else {
			gate = nil
		}
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		oauthError := func(status int, code string) {
			if f.oauthErrorStatus != 0 {
				status = f.oauthErrorStatus
			}
			writeJSON(w, status, map[string]string{"error": code})
		}
		if r.PostForm.Get("client_id") != oauthwire.ClientID {
			oauthError(401, "invalid_client")
			return
		}
		switch r.PostForm.Get("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code":
			f.devicePolls++
			if r.PostForm.Get("device_code") != f.deviceCode {
				oauthError(400, "invalid_grant")
				return
			}
			if !dpopProves(r, f.srv.URL+"/v1/oauth/token", f.pendingThumbprint) {
				oauthError(400, "invalid_dpop_proof")
				return
			}
			if f.devicePollAnswer != nil && f.devicePollAnswer(f.devicePolls, w) {
				return
			}
			switch f.loginOutcome {
			case "pending":
				oauthError(400, "authorization_pending")
				return
			case "denied":
				oauthError(http.StatusForbidden, "access_denied")
				return
			case "expired":
				oauthError(400, "expired_token")
				return
			}
			f.next++
			f.issuedCredentialID = fmt.Sprintf("lcred-%d", f.next)
			f.deviceCode = "" // a device code is spent by the grant it issues
			f.writeTokens(w, f.issuedCredentialID)
		case "refresh_token":
			id, ok := f.refreshTokens[r.PostForm.Get("refresh_token")]
			if !ok || !dpopProves(r, f.srv.URL+"/v1/oauth/token", f.pendingThumbprint) {
				oauthError(400, "invalid_grant")
				return
			}
			f.refreshes++
			switch f.refreshOutcome {
			case "invalid_grant":
				if f.refreshWords != "" {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": f.refreshWords})
					return
				}
				oauthError(400, "invalid_grant")
				return
			case "unavailable":
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case "rate_limited":
				w.Header().Set("Retry-After", "1")
				oauthError(http.StatusTooManyRequests, "invalid_request")
				return
			case "no_refresh_token":
				answer := map[string]any{"acc" + "ess_token": "access-bare", "token_type": "DPoP", "expires_in": 900,
					"credential_id": id, "credential_expires_at": f.now().Add(f.loginLifetime).UTC().Format(time.RFC3339)}
				writeJSON(w, 200, answer)
				return
			}
			delete(f.refreshTokens, r.PostForm.Get("refresh_token"))
			f.writeTokens(w, id)
		default:
			oauthError(400, "unsupported_grant_type")
		}
	})
	mux.HandleFunc("POST /v1/operator/machines/{id}/retire", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Proof") == "" {
			writeJSON(w, 401, map[string]string{"code": "LAUNCHER_INVALID", "error": "no proof presented"})
			return
		}
		f.retired = append(f.retired, r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	// The handlers read f.srv on the server's goroutines, so it is set before the server serves:
	// built unstarted, assigned, then started.
	f.srv = httptest.NewUnstartedServer(mux)
	f.srv.Start()
	t.Cleanup(f.srv.Close)
	return f
}

// writeTokens answers a token grant for credentialID with a fresh access and refresh token and
// the credential's extras, keeping the refresh token as the one that credential's next refresh
// spends. With loginLifetime zero it names no expiry. The caller holds f.mu.
func (f *fakeBroker) writeTokens(w http.ResponseWriter, credentialID string) {
	f.tokens++
	refresh := fmt.Sprintf("refresh-%d", f.tokens)
	f.refreshTokens[refresh] = credentialID
	answer := map[string]any{
		"access_token": fmt.Sprintf("access-%d", f.tokens), "token_type": "DPoP", "expires_in": 900,
		"refresh_token": refresh, "credential_id": credentialID,
	}
	if f.loginLifetime != 0 {
		answer["credential_expires_at"] = f.now().Add(f.loginLifetime).UTC().Format(time.RFC3339)
	}
	writeJSON(w, 200, answer)
}

// dpopProves reports whether r carries a DPoP proof for POST htu signed by the key whose
// thumbprint is thumbprint.
func dpopProves(r *http.Request, htu, thumbprint string) bool {
	sig, err := jose.ParseSigned(r.Header.Get("DPoP"), []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || sig.Signatures[0].Protected.JSONWebKey == nil {
		return false
	}
	jwk := sig.Signatures[0].Protected.JSONWebKey
	payload, err := sig.Verify(jwk)
	if err != nil {
		return false
	}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil || base64.RawURLEncoding.EncodeToString(sum) != thumbprint {
		return false
	}
	var c struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
	}
	return json.Unmarshal(payload, &c) == nil && c.HTM == http.MethodPost && c.HTU == htu
}

// fakeConfirmationCode mints an 8-symbol confirmation code as XXXX-XXXX, matching the shape (if
// not the exact alphabet) the real broker's machine.Service mints.
func fakeConfirmationCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	code := make([]byte, 8)
	for i, v := range raw {
		code[i] = alphabet[int(v)%len(alphabet)]
	}
	return string(code[:4]) + "-" + string(code[4:])
}

// lastProofSubject verifies the Proof header the fake's most recent Enroll call carried against
// the thumbprint of the key that logged in for the credential this fake issued — exactly as the
// real broker's AuthenticateLauncher would, via proof.Verifier.LookupLauncher — and returns its
// Subject. It fails the test on any verification error.
func (f *fakeBroker) lastProofSubject(t *testing.T) proof.Subject {
	t.Helper()
	f.mu.Lock()
	compact, url, launcherID, thumbprint := f.lastProof, f.lastProofURL, f.issuedCredentialID, f.pendingThumbprint
	f.mu.Unlock()
	if compact == "" {
		t.Fatal("no Proof header was recorded")
	}
	v := &proof.Verifier{
		Skew: time.Minute,
		LookupLauncher: func(_ context.Context, id string) (string, bool, error) {
			if id != launcherID {
				return "", false, nil
			}
			return thumbprint, true, nil
		},
		Replay: func(_ context.Context, _ string, _ time.Time) (bool, error) { return true, nil },
	}
	sub, err := v.Verify(context.Background(), compact, http.MethodPost, url, time.Now())
	if err != nil {
		t.Fatalf("verify proof: %v", err)
	}
	return sub
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// snapshot copies what the fake recorded, under its lock: tests read it from another goroutine
// than the handlers write it, and -race sees no happens-before across a socket.
func (f *fakeBroker) snapshot() (posts []map[string]any, deletes []string, renews int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.posts...), append([]string(nil), f.deletes...), f.renews
}

// now is the moment the fake's leases and credential lifetimes are read at: clock's when a test
// set one, the wall clock's otherwise. The caller holds f.mu.
func (f *fakeBroker) now() time.Time {
	if f.clock != nil {
		return f.clock()
	}
	return time.Now()
}

func operatorFile(t *testing.T, operator string) string {
	t.Helper()
	dir := t.TempDir()
	of := filepath.Join(dir, "operator")
	if err := os.WriteFile(of, []byte(operator+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return of
}

// machineFilePath is a machine file path in a fresh temp directory, for a test Broker's MachineFile.
func machineFilePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "agent-secrets", "machine.json")
}

// loggedInBroker builds a Broker against f, logs it in against the fake's default "issued"
// outcome, and waits for the credential to install, so a test can exercise Enroll/Renew/Revoke
// without exercising Login itself. Each tune runs on the Broker before it logs in, so a field
// it sets — a clock of the row's own, say — is set before any goroutine of the broker reads it.
// Where no tune sets a clock, the Broker runs on a fake of its own that starts at the wall
// clock's now. The login's first poll waits on that clock, and this moves it there once the
// login has armed it (fireFirstPoll).
func loggedInBroker(t *testing.T, f *fakeBroker, operator string, tune ...func(*Broker)) *Broker {
	t.Helper()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, operator), MachineFile: machineFilePath(t), HTTP: f.srv.Client()}
	for _, apply := range tune {
		apply(b)
	}
	if b.Clock == nil {
		b.Clock = clocktest.New(time.Now())
	}
	t.Cleanup(b.Close)
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatalf("login: %v", err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	return b
}

// waitFor waits until cond is true, through the shared wait (testwait.Until), whose one bound is
// testwait's margin before the test binary's deadline, so a host too loaded to reach cond within a
// fixed span is not a failure: with a span of 5 s, a test process frozen 12 s at a time failed
// TestASecondLapseWaitsAgainAndRevokesBothLapsedIDs here, though the helper did what the test
// waited for. A login's first token poll waits the interval the fake names on the Broker's clock,
// so a row that waits here for an issued login of a Broker on a fake clock moves that clock to the
// poll first (fireFirstPoll).
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	waitUpTo(t, cond, "the condition the row waits on")
}

// fireArmedAt waits for a timer of fake armed for at (clocktest.Fake.AwaitArmedAt) and moves fake
// there, which fires it. It waits for that one deadline rather than taking the earliest armed:
// other timers (a credential's expiry watch, the refresh or renew loop's own) can stand armed
// beside it, and the code arms the one the row means only once what came before it has run.
func fireArmedAt(t *testing.T, fake *clocktest.Fake, at time.Time, what string) {
	t.Helper()
	fake.AwaitArmedAt(t, what, at)
	fake.Set(at)
}

// moveTo moves fake to at, firing every timer due by then, and returns the deadlines that were
// pending as the move began and lie after at: the ones the move leaves pending, which awaitOnFake
// compares a later reading with. The reading and the start of the move are one hold of the fake's
// lock (clocktest.Fake.SetWhen), so no timer is armed between the two.
func moveTo(fake *clocktest.Fake, at time.Time) []time.Time {
	armed, _ := fake.SetWhen(func(time.Time, []time.Time) (time.Time, bool) { return at, true })
	var left []time.Time
	for _, deadline := range armed {
		if deadline.After(at) {
			left = append(left, deadline)
		}
	}
	return left
}

// awaitOnFake waits through the shared wait (testwait.Until) until done reports true, and returns
// what done read then. It is for a row that waits for a fact the code reaches while fake stands
// still. before is the deadlines pending on fake when the row last read or moved it: moveTo's
// result, or a reading of fake.Armed(). Where the code does not reach that fact and arms another
// wait on fake instead, a retry, nothing in the row moves fake, and the row would wait until the
// test binary's deadline. So while done reads false, a deadline pending on fake that before does
// not hold, each deadline counted as often as it is pending, and that expected does not accept
// fails the row at once. expected accepts the waits the row knows the code arms on fake and leaves
// to run out, such as a register's own; a nil expected accepts none.
//
// Each reading takes fake's deadlines first and done's reading second. The code arms its later
// waits only once the fact done reads holds: installCredential records the issued login before
// watchExpiry arms its timers, and setEnrolledAt sets a session enrolled
// before renewLoop arms its renew. So a wait the
// reading finds armed before done is read is one whose fact done then reads. done runs on the
// test goroutine (testwait.Until), so it may fail the row itself.
func awaitOnFake(t *testing.T, fake *clocktest.Fake, what string, before []time.Time, expected func(at time.Time) bool, done func() (string, bool)) string {
	t.Helper()
	left := make(map[int64]int, len(before))
	for _, at := range before {
		left[at.UnixNano()]++
	}
	return testwait.Until(t, what, func() (string, bool) {
		armed := fake.Armed()
		reading, held := done()
		if held {
			return reading, true
		}
		seen := make(map[int64]int, len(armed))
		var unfired []time.Time
		for _, at := range armed {
			key := at.UnixNano()
			seen[key]++
			if seen[key] > left[key] && (expected == nil || !expected(at)) {
				unfired = append(unfired, at)
			}
		}
		if len(unfired) > 0 {
			t.Fatalf("waiting for %s: the code armed a wait on the fake clock, due at %v, that nothing in this row fires, while %s; pending on the fake: %v; the fake at %v",
				what, unfired, reading, armed, fake.Now())
		}
		return reading, false
	})
}

// fakeBrokerPollInterval is the device authorization's interval the fake broker names
// ("interval": 1): the wait before each token poll of a login (loginWait).
const fakeBrokerPollInterval = time.Second

// fireFirstPoll is fireFirstPollAfter for a login against the fake broker, at the interval the
// fake names (fakeBrokerPollInterval): it moves the Broker's fake to the login's first token poll
// and returns once that poll has settled the login.
func fireFirstPoll(t *testing.T, b *Broker) {
	t.Helper()
	fireFirstPollAfter(t, b, fakeBrokerPollInterval)
}

// fireFirstPollAfter moves b's own clock (Broker.Clock), where it is a fake, to the first token
// poll of the login b has begun, which loginWait arms on that clock interval after the moment the
// fake stands at, interval being the one the login's broker names, and returns once that poll has
// settled the login: its state is no longer pending. A row calls it after Login, since nothing
// else moves that wait on a fake. A poll that leaves the login pending (a transport error, an
// outage, authorization_pending, slow_down) makes pollLogin wait again on the same fake
// (loginWait), and nothing in the row fires that wait, so the row fails at once, naming it
// (awaitOnFake). Another login wait lasts at most what is left of the code's lifetime
// (pollLogin's min(wait, left)), less than deviceCodeLifetimeBound, so a deadline that far or
// farther past the poll is no login wait: the refresh loop's first wait, which a Broker that
// Start ran arms from a goroutine of its own (Broker.Start's refreshLoop), a day out by default
// (defaultRefreshEvery) and an hour where a row sets it. Where b's clock is not a fake, the wait
// runs out by itself and this returns at once.
func fireFirstPollAfter(t *testing.T, b *Broker, interval time.Duration) {
	t.Helper()
	fake, ok := b.Clock.(*clocktest.Fake)
	if !ok {
		return
	}
	at := fake.Now().Add(interval)
	fake.AwaitArmedAt(t, "the login's first token poll, the "+interval.String()+" interval its broker names", at)
	before := moveTo(fake, at)
	noLoginWait := func(deadline time.Time) bool { return !deadline.Before(at.Add(deviceCodeLifetimeBound)) }
	awaitOnFake(t, fake, "the login's first token poll to settle the login", before, noLoginWait, func() (string, bool) {
		ls := b.login.Load()
		return fmt.Sprintf("the login reads %q, reason %q", ls.State, ls.Reason), ls.State != "pending"
	})
}

// deviceCodeLifetimeBound is the longest a device code lives: cipherclient.BoundDeviceAuth holds
// a login's code to an hour (internal/cipherclient/device.go, mostDeviceLifetime), and a login's
// poll waits no longer than what is left of it.
const deviceCodeLifetimeBound = time.Hour

func TestLoginHoldsTheKeyAndEnrollSignsLauncherProofs(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t) // records the login request object; issues on the first poll
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)
	code, err := b.Login(context.Background(), "example-host-devbox")
	if err != nil || !regexp.MustCompile(`^[A-Z2-9]{4}-[A-Z2-9]{4}$`).MatchString(code) {
		t.Fatalf("code %q err %v", code, err)
	}
	ro, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
	if err != nil || ro.LoginHint != "ada@example.com" || ro.Details[0].Type != "launcher_credential" || ro.Details[0].Identifier != "example-host-devbox" {
		t.Fatalf("request object: %+v %v", ro, err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	sess, _ := newSession(1234, 77, "h:1234:77", "", nil, nil)
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err != nil {
		t.Fatal(err)
	}
	if f.lastAuthorization != "" {
		t.Fatalf("a bearer header was sent: %q", f.lastAuthorization)
	}
	sub := f.lastProofSubject(t) // fake verifies the Proof JWS with the login request's embedded key
	if sub.LauncherID != f.issuedCredentialID {
		t.Fatalf("proof lid %q, want %q", sub.LauncherID, f.issuedCredentialID)
	}
}

// TestNoCredentialAndExpiredCredentialBothNameTheLoginCommand covers the fail-closed contract:
// Enroll before any Login names the login command; once a broker 401 LAUNCHER_INVALID clears the
// credential (expired or revoked), the very next Enroll names it again, with no auto-relogin. The
// refusal keeps the machine file, since the broker answers it for clock skew or a URL mismatch as
// well, and the next start's refresh settles whether the login still stands; nothing else is
// written under HOME.
func TestNoCredentialAndExpiredCredentialBothNameTheLoginCommand(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	home := t.TempDir()
	t.Setenv("HOME", home)
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)
	sess, _ := newSession(1, 1, "h:1:1", "", nil, nil)

	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err == nil || !strings.Contains(err.Error(), "agent-secrets machine login") {
		t.Fatalf("no credential yet: expected the remedy in the error, got %v", err)
	}

	if _, err := b.Login(context.Background(), "example-host-devbox"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err != nil {
		t.Fatalf("a fresh credential must enroll: %v", err)
	}

	f.mu.Lock()
	f.enrollUnauthorizedNext = 1
	f.mu.Unlock()
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err == nil || !strings.Contains(err.Error(), "agent-secrets machine login") {
		t.Fatalf("expired credential: expected the remedy in the error, got %v", err)
	}
	if b.cred.Load() != nil {
		t.Fatal("a 401 LAUNCHER_INVALID must clear the credential")
	}
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err == nil || !strings.Contains(err.Error(), "agent-secrets machine login") {
		t.Fatalf("cleared credential: expected the remedy again, got %v", err)
	}
	if _, err := LoadMachineFile(b.MachineFile); err != nil {
		t.Fatalf("a 401 LAUNCHER_INVALID must keep the machine file: %v", err)
	}

	files := 0
	if err := filepath.WalkDir(home, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files != 0 {
		t.Fatalf("nothing but the machine file may be written; found %d file(s) under HOME", files)
	}
}

// TestALateRejectionOfAnOldCredentialLeavesTheNewLoginAlone covers a 401 LAUNCHER_INVALID that
// answers a call signed with a credential another login has since replaced (a session's enroll
// retry in flight while the operator logs in again): it clears nothing, since the credential it
// rejects is no longer the one installed, and the new login still reports "issued". The caller
// gets the broker's refusal rather than errNoCredential, since the helper holds a credential and
// its retry can use it.
func TestALateRejectionOfAnOldCredentialLeavesTheNewLoginAlone(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	old := b.cred.Load()
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.cred.Load() != old && b.LoginStatus().State == "issued" })
	fresh := b.cred.Load()

	rejected := newBrokerError(http.StatusUnauthorized, redact.NewRemoteText("LAUNCHER_INVALID"), redact.NewRemoteText("the launcher credential is not valid"), false)
	if err := b.clearOnInvalid(context.Background(), old, rejected); err != rejected {
		t.Fatalf("a rejection of a replaced credential reached its caller as %v; want the broker's refusal as it came", err)
	}
	if b.cred.Load() != fresh || b.LoginStatus().State != "issued" {
		t.Fatalf("a late rejection of the replaced credential changed the new login: cred replaced %v, state %q", b.cred.Load() != fresh, b.LoginStatus().State)
	}

	if err := b.clearOnInvalid(context.Background(), fresh, rejected); !errors.Is(err, errNoCredential) {
		t.Fatal(err)
	}
	if b.cred.Load() != nil || b.LoginStatus().State == "issued" {
		t.Fatalf("rejecting the installed credential must clear it and end its login: state %q", b.LoginStatus().State)
	}
}

// TestLoginStatusReadsARefusalWithTheClearThatCausedIt: a refusal clears the credential and
// records that the broker refused it in one write under stateMu. A login-status read between the
// two would find no credential and no refusal, and report the denied re-login before it as the
// answer, where the answer is the refused credential. The test hook reads login-status between the
// clear and the record, on a goroutine of its own, and holds the drop until that reader is parked
// on stateMu inside LoginStatus (its goroutine's state, read from the goroutine dump): parked
// there, it cannot answer until the drop lets the state go. A read that answers before it parks
// read the state half-written, and fails the row by name.
func TestLoginStatusReadsARefusalWithTheClearThatCausedIt(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	held := b.cred.Load()
	f.mu.Lock()
	f.loginOutcome = "denied"
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "denied" })
	read := make(chan loginState, 1)
	reader := make(chan uint64, 1)
	b.testClearHook = func() {
		go func() {
			reader <- goroutinetest.ID()
			read <- b.LoginStatus()
		}()
		id := testwait.Receive(t, "the login-status reader to start", reader)
		testwait.Until(t, "the login-status read to wait on stateMu while the drop holds the state", func() (string, bool) {
			select {
			case got := <-read:
				t.Fatalf("a login-status read answered while the drop held the state: %+v; it must wait for the drop's record of why", got)
			default:
			}
			trace, state := goroutineState(id)
			return trace, state == "sync.Mutex.Lock" && strings.Contains(trace, ".(*Broker).LoginStatus(")
		})
	}
	rejected := newBrokerError(http.StatusUnauthorized, redact.NewRemoteText("LAUNCHER_INVALID"), redact.NewRemoteText("the launcher credential is not valid"), false)
	if err := b.clearOnInvalid(context.Background(), held, rejected); !errors.Is(err, errNoCredential) {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the login-status read the drop held, once the drop let the state go", read); got.State != "expired" || !got.Refused || got.CredentialHeld {
		t.Fatalf("login-status read as the credential was refused after a denied re-login: %+v, want expired, refused, no credential", got)
	}
}

// TestALoginPendingWhenTheCredentialIsRefusedReportsItsOwnOutcome: a re-login is waiting for
// approval when the broker refuses the credential an earlier login installed. While it waits,
// login-status reads it pending and the credential refused. Once the operator denies it, it reads
// denied and no longer refused: its outcome is newer than the refusal, and `machine login`, which
// reads the same answer, must tell the operator it was denied.
func TestALoginPendingWhenTheCredentialIsRefusedReportsItsOwnOutcome(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	held := b.cred.Load()
	f.mu.Lock()
	f.loginOutcome = "pending"
	pollsBefore := f.devicePolls
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	rejected := newBrokerError(http.StatusUnauthorized, redact.NewRemoteText("LAUNCHER_INVALID"), redact.NewRemoteText("the launcher credential is not valid"), false)
	if err := b.clearOnInvalid(context.Background(), held, rejected); !errors.Is(err, errNoCredential) {
		t.Fatal(err)
	}
	if got := b.LoginStatus(); got.State != "pending" || !got.Refused || got.CredentialHeld {
		t.Fatalf("a re-login pending when the credential was refused: %+v, want pending, refused, no credential", got)
	}
	f.mu.Lock()
	f.loginOutcome = "denied"
	f.mu.Unlock()
	// The re-login's one token poll waits the interval the fake names on the Broker's fake
	// (loginWait), and the row fires it only now, once it has set denied: the pending reads above
	// came before any poll, and the row reads the denial that one poll brings.
	fireFirstPoll(t, b)
	if got := b.LoginStatus(); got.State != "denied" || got.Refused || got.CredentialHeld {
		t.Fatalf("that re-login once denied: %+v, want denied, not refused, no credential", got)
	}
	f.mu.Lock()
	polls := f.devicePolls - pollsBefore
	f.mu.Unlock()
	if polls != 1 {
		t.Fatalf("the re-login polled the token endpoint %d times; want the one poll the row fires once it has set denied", polls)
	}
}

// TestDeniedAndExpiredLoginsSurfaceTheirState drives the fake through both terminal non-issued
// outcomes and confirms a later Login, once the prior one is no longer pending, starts completely
// fresh rather than reusing the denied/expired attempt's key.
func TestDeniedAndExpiredLoginsSurfaceTheirState(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)

	f.mu.Lock()
	f.loginOutcome = "denied"
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "host-a"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "denied" })
	ro1, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	f.mu.Lock()
	f.loginOutcome = "expired"
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "host-b"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "expired" })
	if b.LoginStatus().Refused {
		t.Fatal("a pending login nobody approved in time is expired, not a refused credential")
	}
	ro2, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if ro1.Thumbprint == ro2.Thumbprint {
		t.Fatalf("a second login must start with a fresh key: same thumbprint %q", ro1.Thumbprint)
	}
	if b.cred.Load() != nil {
		t.Fatal("a denied or expired login must never install a credential")
	}
}

func TestEnrollSendsKindSessionAndAcceptsBothStatuses(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	// The fake grants its lease on a clock the row holds still, so the lease the helper reads must
	// be exactly the one the fake granted, read against no clock.
	leases := clocktest.New(time.Now())
	f.mu.Lock()
	f.clock = leases.Now
	granted := leases.Now().Add(f.lease)
	f.mu.Unlock()
	sess, _ := newSession(1234, 77, "example-host-devbox:1234:77", "", nil, nil)
	id, lease, err := b.EnrollIdentity(context.Background(), sess.identity())
	if err != nil || id == "" || !lease.Equal(granted) {
		t.Fatalf("enroll: %q %v %v; want the lease the broker granted, %s", id, lease, err, granted)
	}
	posts, _, _ := f.snapshot()
	post := posts[0]
	if post["kind"] != "session" || post["runtime_id"] != "example-host-devbox:1234:77" || post["operator"] != "ada@example.com" ||
		post["thumbprint"] != sess.identity().Thumbprint || post["approver"] != nil ||
		post["session_id"] != nil || post["pod_token"] != nil {
		t.Fatalf("enroll body: %+v", post)
	}
	again, _, err := b.EnrollIdentity(context.Background(), sess.identity())
	if err != nil || again != id {
		t.Fatalf("a repeat enroll must return the same enrollment (200): %q %v", again, err)
	}
}

func TestRenewSignsWithTheSessionKeyAndRevokeIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	sess, _ := newSession(1, 1, "h:1:1", "", nil, nil)
	id, _, err := b.EnrollIdentity(context.Background(), sess.identity())
	if err != nil {
		t.Fatal(err)
	}
	sess.setEnrolledAt(id, sess.identity().Generation)
	if _, _, err := b.Renew(context.Background(), sess); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, _, renews := f.snapshot(); renews != 1 {
		t.Fatalf("renews %d", renews)
	}
	if err := b.Revoke(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := b.Revoke(context.Background(), id); err != nil {
		t.Fatalf("a second revoke (404) is done, not an error: %v", err)
	}
	_, _, err = b.Renew(context.Background(), sess)
	var be *BrokerError
	if !errors.As(err, &be) || be.Status != 401 {
		t.Fatalf("renew after revoke must be 401: %v", err)
	}
}

func TestMissingCredentialNamesTheLoginCommand(t *testing.T) {
	t.Parallel()
	b := &Broker{URL: cipheraddr.New("http://127.0.0.1:1"), OperatorFile: filepath.Join(t.TempDir(), "none"), HTTP: http.DefaultClient}
	sess, _ := newSession(1, 1, "h:1:1", "", nil, nil)
	_, _, err := b.EnrollIdentity(context.Background(), sess.identity())
	if err == nil || !strings.Contains(err.Error(), "agent-secrets machine login") {
		t.Fatalf("expected the remedy in the error, got %v", err)
	}
}

// TestABrokerErrorNamesOnlyTheFieldsItHas pins BrokerError.Error's four shapes: the status alone,
// the status with a code, the status with a message, and the filled form. The filled form is what
// the broker's own refusals carry, and nocredential_test.go matches its "broker 401
// LAUNCHER_INVALID" prefix; each shape with an empty part drops that part, so a front door's 502
// with no JSON body does not read "broker 502 : ".
func TestABrokerErrorNamesOnlyTheFieldsItHas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  *BrokerError
		want string
	}{
		{newBrokerError(502, redact.NewRemoteText(""), redact.NewRemoteText(""), false), "broker 502"},
		{&BrokerError{Status: 502}, "broker 502"},
		{newBrokerError(502, redact.NewRemoteText("DATABASE"), redact.NewRemoteText(""), false), "broker 502 DATABASE"},
		{newBrokerError(502, redact.NewRemoteText(""), redact.NewRemoteText("postgres unreachable"), false), "broker 502: postgres unreachable"},
		{newBrokerError(403, redact.NewRemoteText("SESSION_HELD"), redact.NewRemoteText("the session s belongs to another principal"), false),
			"broker 403 SESSION_HELD: the session s belongs to another principal"},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("BrokerError: %q; want %q", got, tc.want)
		}
	}
}

// TestASaveAfterTheBrokerClosesWritesNothing: once Close returns, no save of the machine login
// writes into its directory, so the caller that closed the broker can remove that directory
// while a refresh or an approved login is still finishing.
func TestASaveAfterTheBrokerClosesWritesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := &Broker{MachineFile: filepath.Join(dir, "machine.json")}
	b.Close()
	if err := b.saveFile(testMachineFile(t, "cred-1", "refresh-1")); err != nil {
		t.Fatalf("a save after Close: %v; want nil, since it writes nothing", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("a save after Close wrote into the directory: %v %v", entries, err)
	}
}
