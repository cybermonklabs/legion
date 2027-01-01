//go:build linux

package helper

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const noCredentialMsg = "no machine credential; run: agent-secrets machine login, and have a human approve it"

func TestNoCredentialReasonNamesWhyTheHelperHoldsNone(t *testing.T) {
	t.Parallel()
	const refusal = "the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch)"
	const unreached = "the broker was unreachable or busy for the last 2 polls"
	for _, tc := range []struct {
		name, state, reason string
		refused             bool
		dropped             string
		want                string
	}{
		{"never logged in since the start", "", "", false, "", "no machine login since the helper started, and none kept on this machine"},
		{"a login waiting for approval", "pending", "", false, "", "a machine login is waiting for a human to approve it"},
		{"a login waiting for approval beside a dropped credential", "pending", "", true, dropExpired, "a machine login is waiting for a human to approve it"},
		{"a denied login", "denied", "", false, "", "the most recent machine login was denied"},
		{"a login nobody approved in time", "expired", "", false, "", "the most recent machine login expired before anyone approved it"},
		{"a login that lapsed while the broker was down", "expired", unreached, false, "", "the most recent machine login expired before anyone approved it; " + unreached},
		{"dropped at its expiry", "expired", "", true, dropExpired, "the launcher credential reached its expiry"},
		{"dropped when the broker refused its refresh", "expired", "", true, dropRefreshRefused, dropRefreshRefused},
		{"dropped when the broker refused it", "expired", "", true, dropRefused, refusal},
		{"refused, from a helper before credential_dropped", "expired", "", true, "", refusal},
		{"a state from a newer helper", "revoked", "", false, "", "the most recent machine login is revoked"},
	} {
		if got := NoCredentialReason(tc.state, tc.reason, tc.refused, tc.dropped); got != tc.want {
			t.Errorf("%s: NoCredentialReason(%q, %q, %v, %q) = %q; want %q", tc.name, tc.state, tc.reason, tc.refused, tc.dropped, got, tc.want)
		}
	}
}

func waitForRecord(t *testing.T, out *syncBuffer, msg string) map[string]any {
	t.Helper()
	return testwait.Until(t, "the log line "+msg, func() (map[string]any, bool) {
		records := logRecords(t, out)
		if i := slices.IndexFunc(records, func(rec map[string]any) bool { return rec["msg"] == msg }); i >= 0 {
			return records[i], true
		}
		return nil, false
	})
}

func TestASessionKeyTheHelperCannotEnrollIsAnError(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	r := newLoggedRig(t, "", slog.New(slog.NewJSONHandler(&out, nil)))
	if key := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-1", Thumbprint: "tp-1"}); key.OK || key.Code != CodeEnrollFailed || key.Error != noCredentialMsg {
		t.Fatalf("enroll-session-key with no credential: %+v; want %s naming %q", key, CodeEnrollFailed, noCredentialMsg)
	}
	line := waitForRecord(t, &out, "session cannot enroll: the helper holds no launcher credential; run: agent-secrets machine login, and have a human approve it")
	for k, v := range map[string]any{
		"level": "ERROR", "runtime_id": "box-1",
		"why": "no machine login since the helper started, and none kept on this machine",
	} {
		if line[k] != v {
			t.Fatalf("the line for the session key: %s = %v; want %v (line %v)", k, line[k], v, line)
		}
	}
}

func noErrors(t *testing.T, out *syncBuffer, dropMsg string) {
	t.Helper()
	for _, rec := range logRecords(t, out) {
		if rec["level"] == "ERROR" && rec["msg"] != dropMsg {
			t.Fatalf("an ERROR while the helper held a credential: %v (log:\n%s)", rec, out.String())
		}
	}
}

func TestARefusalOfAReplacedCredentialIsAnOrdinaryRetry(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	r := newLoggedRig(t, "", slog.New(slog.NewJSONHandler(&out, nil)))
	r.login(t)
	b := r.srv.Broker
	old := b.cred.Load()
	gate, open := testGate(t)
	r.fake.mu.Lock()
	r.fake.enrollGate, r.fake.enrollUnauthorizedNext = gate, 1
	r.fake.mu.Unlock()
	if reg := r.call(t, Request{Op: "register"}); !reg.OK {
		t.Fatalf("register: %+v", reg)
	}
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.enrollArrivals == 1
	})
	if _, err := b.Login(context.Background(), r.srv.Hostname); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.cred.Load() != old })
	fresh := b.cred.Load()
	open()

	sess := r.srv.Registry.Get(os.Getpid())
	waitFor(t, func() bool { return sess.identity().EnrollmentID != "" })
	if b.cred.Load() != fresh {
		t.Fatal("a refusal of the replaced credential must leave the new one in place")
	}
	retry := waitForRecord(t, &out, "enroll failed; retrying")
	if retry["level"] != "WARN" || !strings.HasPrefix(retry["error"].(string), "broker 401 LAUNCHER_INVALID") {
		t.Fatalf("the failed enroll: %v; want a WARN naming the broker's refusal", retry)
	}
	noErrors(t, &out, "")
}

type onDrop struct {
	slog.Handler
	do atomic.Pointer[func()]
}

func (h *onDrop) Handle(ctx context.Context, rec slog.Record) error {
	if strings.HasPrefix(rec.Message, dropRefused) {
		if do := h.do.Swap(nil); do != nil {
			(*do)()
		}
	}
	return h.Handler.Handle(ctx, rec)
}

func TestALoginBetweenARefusalAndItsLineIsAnOrdinaryRetry(t *testing.T) {
	t.Parallel()
	var out syncBuffer
	hook := &onDrop{Handler: slog.NewJSONHandler(&out, nil)}
	r := newLoggedRig(t, "", slog.New(hook))
	r.login(t)
	b := r.srv.Broker
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	fresh := &machineCredential{key: key, id: "lcred-fresh", expiresAt: time.Now().Add(7 * 24 * time.Hour), gone: make(chan struct{})}
	install := func() { b.installCredential(fresh, &loginState{State: "issued"}) }
	hook.do.Store(&install)
	r.fake.mu.Lock()
	r.fake.enrollUnauthorizedNext = 1
	r.fake.mu.Unlock()
	if reg := r.call(t, Request{Op: "register"}); !reg.OK {
		t.Fatalf("register: %+v", reg)
	}

	sess := r.srv.Registry.Get(os.Getpid())
	waitFor(t, func() bool { return sess.identity().EnrollmentID != "" })
	if b.cred.Load() != fresh {
		t.Fatal("the session enrolled, but not with the credential the login installed")
	}
	if retry := waitForRecord(t, &out, "enroll failed; retrying"); retry["level"] != "WARN" {
		t.Fatalf("the failed enroll: %v; want a WARN", retry)
	}
	noErrors(t, &out, dropRefused+"; cleared: no session can enroll under this machine's credential; run: agent-secrets machine login, and have a human approve it")
}

func TestALoginWakesTheEnrollmentOfASessionRegisteredWithoutACredential(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.callerPID.Store(int64(os.Getpid()))
	if reg := r.call(t, Request{Op: "register"}); !reg.OK || reg.Code != CodeNoCredential {
		t.Fatalf("register with no credential: %+v", reg)
	}
	r.clock.AwaitArmedAt(t, "the enroll retry's first wait", r.clock.Now().Add(time.Second))
	r.login(t)
	testwait.Until(t, "the session to sign once the login woke its enrollment", func() (Response, bool) {
		signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
		return signed, signed.OK
	})
}

func TestSignAnswersNoCredentialWhileTheHelperHoldsNone(t *testing.T) {
	t.Parallel()
	r := newRig(t, "")
	r.fake.mu.Lock()
	r.fake.failFirst = failAlways
	r.fake.mu.Unlock()
	if reg := r.call(t, Request{Op: "register"}); !reg.OK {
		t.Fatalf("register: %+v", reg)
	}
	signs := []Request{
		{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"},
		{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "x"},
	}
	expect := func(when, code string) {
		t.Helper()
		for _, req := range signs {
			resp := r.call(t, req)
			if resp.OK || resp.Code != code {
				t.Fatalf("%s, %s: %+v; want %s", when, req.Op, resp, code)
			}
			if code == CodeNoCredential && resp.Error != noCredentialMsg {
				t.Fatalf("%s, %s: error %q; want %q", when, req.Op, resp.Error, noCredentialMsg)
			}
		}
		regCode := ""
		if code == CodeNoCredential {
			regCode = CodeNoCredential
		}
		reg := r.call(t, Request{Op: "register"})
		if !reg.OK || reg.State != "enrolling" || reg.Code != regCode || (regCode != "" && reg.Error != noCredentialMsg) {
			t.Fatalf("%s, register: %+v; want OK, enrolling, code %q", when, reg, regCode)
		}
	}

	expect("before any login", CodeNoCredential)
	r.login(t)
	expect("logged in, still enrolling", CodeNotEnrolled)

	r.fake.mu.Lock()
	r.fake.enrollUnauthorizedNext = 1
	r.fake.mu.Unlock()
	if key := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-1", Thumbprint: "tp-1"}); key.OK {
		t.Fatalf("enroll-session-key with a refused credential: %+v", key)
	}
	testwait.Until(t, "the clear of the credential the broker refused with 401 LAUNCHER_INVALID", func() (bool, bool) {
		held := r.srv.Broker.HasCredential()
		return held, !held
	})
	expect("after the broker refused the credential", CodeNoCredential)
}

func TestARegisterWaitWaitsForAConfirmationThatNeedsNoCredential(t *testing.T) {
	t.Parallel()
	r, _, _, release := reclaimedIdentityRig(t)

	id := testSessionID
	first := r.call(t, Request{Op: "register", SessionID: &id})
	if first.Code != CodeNoCredential || first.State == "enrolled" {
		t.Fatalf("register with no wait: %+v; want NO_CREDENTIAL and a state that is not enrolled", first)
	}
	sign := Request{Op: "sign", Method: "GET", URL: r.fake.srv.URL + "/v1/enrollments/self"}
	signRequest := Request{Op: "sign-request", Secrets: []string{"FIXTURE"}}
	signedProof := r.call(t, sign)
	object := r.call(t, signRequest)
	if !signedProof.OK || signedProof.Proof == "" || !object.OK || object.RequestObject == "" {
		t.Fatal("ordinary signing must still work while enrollment confirmation is pending")
	}
	if signedProof.SignerBinding != "" || object.SignerBinding != "" {
		t.Fatal("the helper reported a signer binding before confirming its inherited enrollment")
	}

	replies := registerWaitBlocked(t, r, &id)
	release()
	got := testwait.Receive(t, "register --wait to answer once the confirming renew was released", replies)
	if got.err != nil || !got.resp.OK || got.resp.Code != "" || got.resp.State != "enrolled" || got.resp.EnrollmentID != "enr-before" {
		t.Fatalf("register --wait after the confirmation: %+v (%v); want OK, enrolled, enr-before and no code", got.resp, got.err)
	}
	signedProof = r.call(t, sign)
	object = r.call(t, signRequest)
	if !signedProof.OK || signedProof.SignerBinding == "" || !object.OK || object.SignerBinding != signedProof.SignerBinding {
		t.Fatal("both signing operations must identify the confirmed enrollment")
	}
}

func TestARegisterWaitAnswersAtOnceOnceTheBrokerRefusesTheInheritedEnrollment(t *testing.T) {
	t.Parallel()
	r := reclaimedIdentityRigRefusingRenew(t)

	id := testSessionID
	if first := r.call(t, Request{Op: "register", SessionID: &id}); first.Code != CodeNoCredential {
		t.Fatalf("register with no wait: %+v; want NO_CREDENTIAL", first)
	}
	waitFor(t, func() bool {
		sess := r.srv.Registry.Get(os.Getpid())
		return sess != nil && sess.confirmationInFlight() == nil
	})

	if resp := r.call(t, Request{Op: "register", WaitSeconds: 5, SessionID: &id}); resp.Code != CodeNoCredential {
		t.Fatalf("register --wait 5 answered %+v; want NO_CREDENTIAL without taking the wait, since the broker has refused the inherited enrollment and no confirmation can come", resp)
	}
}

func TestARegisterWaitAnswersAtOnceWhenNoConfirmationIsInFlight(t *testing.T) {
	t.Parallel()
	t.Run("the broker cannot answer the confirming renew", func(t *testing.T) {
		r := reclaimedIdentityRigFailingRenew(t)

		id := testSessionID
		if first := r.call(t, Request{Op: "register", SessionID: &id}); first.Code != CodeNoCredential {
			t.Fatalf("register with no wait: %+v; want NO_CREDENTIAL", first)
		}
		fireArmedAt(t, r.clock, r.clock.Now().Add(time.Second), "the confirming renew's retry, a second after its 503")
		waitFor(t, func() bool {
			r.fake.mu.Lock()
			defer r.fake.mu.Unlock()
			return r.fake.renewAttempts >= 2
		})

		if resp := r.call(t, Request{Op: "register", WaitSeconds: 2, SessionID: &id}); resp.Code != CodeNoCredential {
			t.Fatalf("register --wait 2 answered %+v; want NO_CREDENTIAL without taking the wait, since the confirmation attempt in flight when it arrived has been answered and the enroll loop's retries are not waited on", resp)
		}
	})

	t.Run("a session with no parked record at all", func(t *testing.T) {
		r := newRigOn(t, "")
		r.callerPID.Store(int64(os.Getpid()))

		if resp := r.call(t, Request{Op: "register", WaitSeconds: 2}); resp.Code != CodeNoCredential {
			t.Fatalf("register --wait 2 answered %+v; want NO_CREDENTIAL without taking the wait, since the helper holds no launcher credential and this session inherited no enrollment anything could confirm", resp)
		}
	})
}

func TestARegisterWaitAnswersAtOnceWhenALapsedIDBlocksTheConfirmation(t *testing.T) {
	t.Parallel()
	r := reclaimedIdentityRigWithLapsedID(t)

	id := testSessionID
	if first := r.call(t, Request{Op: "register", SessionID: &id}); first.Code != CodeNoCredential {
		t.Fatalf("register with no wait: %+v; want NO_CREDENTIAL", first)
	}

	if resp := r.call(t, Request{Op: "register", WaitSeconds: 3, SessionID: &id}); resp.Code != CodeNoCredential {
		t.Fatalf("register --wait 3 answered %+v; want NO_CREDENTIAL without taking the wait, since the lapsed id is revoked before the confirmation is ever sent and the revoke goes through on a sign-in or a machine credential, neither of which this rig holds, so no renew can be sent", resp)
	}
}

func TestARegisterWaitAnswersWithinTheBoundWhenTheBrokerNeverAnswers(t *testing.T) {
	t.Parallel()
	r := reclaimedIdentityRigNeverAnswering(t)

	id := testSessionID
	if first := r.call(t, Request{Op: "register", SessionID: &id}); first.Code != CodeNoCredential {
		t.Fatalf("register with no wait: %+v; want NO_CREDENTIAL", first)
	}
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.renewAttempts >= 1
	})

	replies := registerWaitBlocked(t, r, &id)
	want := r.clock.Now().Add(DefaultFirstConfirmBound)
	if armed := r.clock.AwaitArmedAt(t, "the first confirming renew's bound, DefaultFirstConfirmBound", want); !armed[0].Equal(want) {
		t.Fatalf("the server armed %v; want the first confirming renew's bound, %s, earliest", armed, want)
	}
	select {
	case got := <-replies:
		t.Fatalf("register --wait answered %+v (%v) before the first renew's bound ended; it waits for the confirmation in flight", got.resp, got.err)
	default:
	}
	r.clock.Advance(DefaultFirstConfirmBound)
	got := testwait.Receive(t, "register --wait to answer once the first confirming renew hit its bound", replies)
	if got.err != nil || got.resp.Code != CodeNoCredential {
		t.Fatalf("register --wait answered %+v (%v); want NO_CREDENTIAL at the bound, well inside the wait it asked for: a broker that never answers must not hold a launcher's gate for the helper's whole client timeout", got.resp, got.err)
	}
}

func TestARegisterWaitAnswersWithinTheBoundWhenTheCredentialWentAwayUnderTheRenew(t *testing.T) {
	t.Parallel()
	r := reclaimedIdentityRigLoggedInNeverAnswering(t)

	id := testSessionID
	if first := r.call(t, Request{Op: "register", SessionID: &id}); !first.OK || first.Code != "" {
		t.Fatalf("register with no wait: %+v; want OK and no code while the helper holds a credential", first)
	}
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.renewAttempts >= 1
	})

	r.fake.mu.Lock()
	r.fake.enrollUnauthorizedNext = 1
	r.fake.mu.Unlock()
	if key := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-1", Thumbprint: "tp-1"}); key.OK {
		t.Fatalf("enroll-session-key with a refused credential: %+v", key)
	}
	if r.srv.Broker.HasCredential() {
		t.Fatal("a refused credential must be cleared")
	}

	replies := registerWaitBlocked(t, r, &id)
	r.clock.AwaitArmedAt(t, "the first confirming renew's bound, DefaultFirstConfirmBound", r.clock.Now().Add(DefaultFirstConfirmBound))
	r.clock.Advance(DefaultFirstConfirmBound)
	got := testwait.Receive(t, "register --wait to answer once the first confirming renew hit its bound", replies)
	if got.err != nil || got.resp.Code != CodeNoCredential {
		t.Fatalf("register --wait answered %+v (%v); want NO_CREDENTIAL at the bound: the renew it waits on began while the helper held a credential, and a bound skipped for that renew leaves this register waiting the whole of a launcher gate's wait", got.resp, got.err)
	}
}

func TestANameTakenDuringAnEnrollRetryConfirmsItsInheritedEnrollmentAtOnce(t *testing.T) {
	t.Parallel()
	r, _, _, release := reclaimedIdentityRig(t)
	release()

	if first := r.call(t, Request{Op: "register"}); first.Code != CodeNoCredential {
		t.Fatalf("register with no name: %+v; want NO_CREDENTIAL", first)
	}

	for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
		fireArmedAt(t, r.clock, r.clock.Now().Add(wait), "the enroll retry's wait of "+wait.String())
	}
	r.clock.AwaitArmedAt(t, "the enroll retry's wait the rename's wake cuts short", r.clock.Now().Add(4*time.Second))

	id := testSessionID
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
	if !resp.OK || resp.State != "enrolled" || resp.EnrollmentID != "enr-before" {
		t.Fatalf("register --session-id --wait 10 answered %+v; want OK, enrolled and enr-before with the clock standing still: the renew that confirms an inherited enrollment needs no launcher credential, so the rename must start it rather than leave it to the enroll retry's backoff", resp)
	}
}
