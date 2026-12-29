//go:build linux

package helper

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func lapseRig(t *testing.T, failRevokes int) (*rig, string, string) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := newRigOn(t, state)
	r.login(t)
	gate, release := testGate(t)
	r.fake.mu.Lock()
	r.fake.clock = r.clock.Now
	r.fake.nextLease = 150 * time.Millisecond
	r.fake.refuseRenewNext = 1
	r.fake.revokeFailFirst = failRevokes
	r.fake.renewGate = gate
	r.fake.mu.Unlock()
	reg := registerEnrolled(t, r)
	fireArmedAt(t, r.clock, r.clock.Now().Add(50*time.Millisecond), "the first enrollment's renew, at MinRenew")
	release()
	testwait.Until(t, "the first revoke of the lapsed id", func() (int, bool) {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.revokeAttempts, r.fake.revokeAttempts >= 1
	})
	if failRevokes != 0 {
		r.clock.AwaitArmedAt(t, "the lapsed id's revoke retry, a second after its first try failed", r.clock.Now().Add(time.Second))
	}
	return r, reg.EnrollmentID, state
}

func revoked(r *rig, id string) bool {
	_, deletes, _ := r.fake.snapshot()
	return slices.Contains(deletes, id)
}

func endSessionThenReleaseRevokes(t *testing.T, r *rig, srv *Server, fake *clocktest.Fake, sess *Session, id string) {
	t.Helper()
	idle := func() (chan struct{}, int) {
		srv.revokesMu.Lock()
		defer srv.revokesMu.Unlock()
		return srv.revokesIdle, srv.revokesInFlight
	}
	before, n := idle()
	if n != 0 {
		t.Fatalf("%d revokes are in flight before the session ends; the session loop's hand-off could not be told apart from them", n)
	}
	srv.Registry.Remove(sess)
	handedOff := testwait.Until(t, "the ended session's revoke loop to hand its lapsed id to the bounded revoke", func() (chan struct{}, bool) {
		if revoked(r, id) {
			t.Fatalf("%s was revoked before the ended session handed it to the bounded revoke, while every revoke was to fail", id)
		}
		now, _ := idle()
		return now, now != before
	})
	at := fake.Now().Add(2 * time.Second)
	fake.AwaitArmedAt(t, "the bounded revoke's retry, two seconds after its first try failed", at)
	r.fake.mu.Lock()
	r.fake.revokeFailFirst = 0
	r.fake.mu.Unlock()
	fake.Set(at)
	var returned <-chan struct{} = handedOff
	testwait.Receive(t, "the bounded revoke the session handed its lapsed id to, to return", returned)
	if _, deletes, _ := r.fake.snapshot(); !slices.Contains(deletes, id) {
		t.Fatalf("the bounded revoke returned without revoking %s (revoked: %q) after the test cleared the fault and fired the retry", id, deletes)
	}
}

func testGate(t *testing.T) (chan struct{}, func()) {
	gate := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(open)
	return gate, open
}

const lapseReason = "the broker refused this session's renew (ENROLLMENT_NOT_LIVE); enrolling again"

func TestAProofInvalidRenewKeepsTheEnrollment(t *testing.T) {
	t.Parallel()
	r := startRig(t, filepath.Join(t.TempDir(), "sessions.json"))
	gate, release := testGate(t)
	r.fake.mu.Lock()
	r.fake.nextLease = 150 * time.Millisecond
	r.fake.refuseRenewNext = 1
	r.fake.renewRefusalCode = "PROOF_INVALID"
	r.fake.renewGate = gate
	r.fake.mu.Unlock()
	id := registerEnrolled(t, r).EnrollmentID
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.renewAttempts == 1
	})
	r.fake.mu.Lock()
	r.fake.leaseExpiry[id] = time.Now().Add(testwait.Remaining(t, 0))
	r.fake.mu.Unlock()
	release()

	sess := r.srv.Registry.Get(os.Getpid())
	testwait.Until(t, "the session to renew again after a PROOF_INVALID renew", func() (int, bool) {
		posts, deletes, renews := r.fake.snapshot()
		if st := sess.snapshot(); st.State != "enrolled" || st.EnrollmentID != id || sess.lapsed() != "" || len(deletes) != 0 || len(posts) != 1 {
			t.Fatalf("after a PROOF_INVALID renew: session %s under %q (lapsed id %q), revokes %q, %d enrolls; want enrolled under %q, no revoke, one enroll",
				st.State, st.EnrollmentID, sess.lapsed(), deletes, len(posts), id)
		}
		return renews, renews == 1
	})
}

func TestALapsedEnrollmentStopsSigningWhileItsRevokeRetries(t *testing.T) {
	t.Parallel()
	r, lapsed, state := lapseRig(t, failAlways)
	sign := Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"}
	want := "this session is not enrolled with the broker yet; last attempt: " + lapseReason
	if resp := r.call(t, sign); resp.OK || resp.Code != CodeNotEnrolled || resp.Error != want {
		t.Fatalf("sign while the lapsed enrollment's revoke retries: %+v; want NOT_ENROLLED %q", resp, want)
	}
	if reg := r.call(t, Request{Op: "register"}); !reg.OK || reg.State != "enrolling" || reg.Error != lapseReason {
		t.Fatalf("register while the lapsed enrollment's revoke retries: %+v; want enrolling, %q", reg, lapseReason)
	}
	if revoked(r, lapsed) {
		t.Fatal("the lapsed enrollment was revoked already; this run never reached the retry window")
	}

	r.srv.save()
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(recs, func(rec Record) bool { return rec.PID == os.Getpid() })
	if i < 0 || recs[i].LapsedEnrollmentID != lapsed {
		t.Fatalf("the record must keep the lapsed id until its revoke succeeds: %+v, want %q", recs, lapsed)
	}
	r.fake.mu.Lock()
	r.fake.revokeFailFirst = 0
	r.fake.mu.Unlock()
	r.clock.Advance(time.Second)
	testwait.Until(t, "the session to enroll afresh once its lapsed id is revoked", func() (string, bool) {
		id := r.srv.Registry.Get(os.Getpid()).identity().EnrollmentID
		return id, id != "" && id != lapsed
	})
	if !revoked(r, lapsed) {
		t.Fatal("the lapsed enrollment must be revoked before the session enrolls again")
	}
	if resp := r.call(t, sign); !resp.OK {
		t.Fatalf("sign after the fresh enrollment: %+v", resp)
	}
}

func TestASessionThatEndsWhileItsLapsedRevokeRetriesStillRevokesIt(t *testing.T) {
	t.Parallel()
	r, lapsed, _ := lapseRig(t, failAlways)
	endSessionThenReleaseRevokes(t, r, r.srv, r.clock, r.srv.Registry.Get(os.Getpid()), lapsed)
}

func TestRegisterWaitWaitsForTheReEnrollmentAfterALapse(t *testing.T) {
	t.Parallel()
	r, lapsed, _ := lapseRig(t, failAlways)
	gate, open := testGate(t)
	r.fake.mu.Lock()
	r.fake.enrollGate = gate
	r.fake.revokeFailFirst = 0
	r.fake.mu.Unlock()
	replies := registerWaitBlocked(t, r, nil)
	r.clock.Advance(time.Second)
	open()
	freshEnrollment(t, replies, lapsed)
}

func TestASecondLapseWaitsAgainAndRevokesBothLapsedIDs(t *testing.T) {
	t.Parallel()
	r, first, state := lapseRig(t, failAlways)
	renewGate, releaseRenew := testGate(t)
	r.fake.mu.Lock()
	r.fake.nextLease = 150 * time.Millisecond
	r.fake.refuseRenewNext = 1
	r.fake.renewGate = renewGate
	r.fake.mu.Unlock()
	replies := registerWaitBlocked(t, r, nil)
	r.fake.mu.Lock()
	r.fake.revokeFailFirst = 0
	r.fake.mu.Unlock()
	r.clock.Advance(time.Second)
	second := freshEnrollment(t, replies, first)

	enrollGate, releaseEnroll := testGate(t)
	r.fake.mu.Lock()
	r.fake.enrollGate = enrollGate
	r.fake.mu.Unlock()
	fireArmedAt(t, r.clock, r.clock.Now().Add(50*time.Millisecond), "the second enrollment's renew")
	releaseRenew()
	testwait.Until(t, "the second lapsed id's revoke", func() ([]string, bool) {
		_, deletes, _ := r.fake.snapshot()
		return deletes, slices.Contains(deletes, second)
	})
	replies = registerWaitBlocked(t, r, nil)
	releaseEnroll()
	third := freshEnrollment(t, replies, first, second)

	if !revoked(r, first) {
		t.Fatalf("the first lapsed id %q was never revoked", first)
	}
	r.fake.mu.Lock()
	live := slices.Collect(maps.Keys(r.fake.enrolled))
	r.fake.mu.Unlock()
	if !slices.Equal(live, []string{third}) {
		t.Fatalf("live enrollments at the fake: %q; want only the third, %q", live, third)
	}
	if sess := r.srv.Registry.Get(os.Getpid()); sess.identity().EnrollmentID != third || sess.lapsed() != "" {
		t.Fatalf("session enrollment %q, lapsed id %q; want %q and none", sess.identity().EnrollmentID, sess.lapsed(), third)
	}
	testwait.Until(t, "the session's record to name the third enrollment", func() (string, bool) {
		id := recordedID(t, state, os.Getpid())
		return id, id == third
	})
}

func TestARenewThatFailsTransientlyKeepsTheLease(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	first, releaseFirst := testGate(t)
	r.fake.mu.Lock()
	r.fake.nextLease = 150 * time.Millisecond
	r.fake.renewFail = 1
	r.fake.renewGate = first
	r.fake.mu.Unlock()
	id := registerEnrolled(t, r).EnrollmentID
	renews := func() int {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.renewAttempts
	}
	waitFor(t, func() bool { return renews() == 1 })
	retry, releaseRetry := testGate(t)
	past := testwait.Remaining(t, 0)
	r.fake.mu.Lock()
	stored := time.Now().Add(past)
	r.fake.leaseExpiry[id] = stored
	r.fake.lease = 2 * past
	r.fake.renewGate = retry
	r.fake.mu.Unlock()
	releaseFirst()

	sess := r.srv.Registry.Get(os.Getpid())
	kept := func(when string) {
		t.Helper()
		posts, deletes, _ := r.fake.snapshot()
		enrolls := len(posts)
		if st := sess.snapshot(); st.State != "enrolled" || st.EnrollmentID != id || sess.lapsed() != "" || len(deletes) != 0 || enrolls != 1 {
			t.Fatalf("%s: session %s under %q (lapsed id %q), revokes %q, %d enrolls; want enrolled under %q, no revoke, one enroll",
				when, st.State, st.EnrollmentID, sess.lapsed(), deletes, enrolls, id)
		}
	}
	testwait.Until(t, "the session to renew again after a renew that failed with 503", func() (int, bool) {
		kept("until the retry arrives")
		n := renews()
		return n, n >= 2
	})
	kept("with the retry waiting")
	if resp := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"}); !resp.OK {
		t.Fatalf("sign while the retry waits: %+v", resp)
	}
	releaseRetry()
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.renews == 1
	})
	kept("after the retry")
	r.fake.mu.Lock()
	renewed := r.fake.leaseExpiry[id]
	r.fake.mu.Unlock()
	if !renewed.After(stored) {
		t.Fatalf("the retry must renew the lease: expiry %v, want after %v", renewed, stored)
	}
}

func registerEnrolled(t *testing.T, r *rig) Response {
	t.Helper()
	got := testwait.Receive(t, "the session's register to answer once the session enrolled", startRegister(t, r, nil))
	if got.err != nil || !got.resp.OK || got.resp.State != "enrolled" {
		t.Fatalf("register: %+v (%v)", got.resp, got.err)
	}
	return got.resp
}

func startRegister(t *testing.T, r *rig, sessionID *string) <-chan callAnswer {
	t.Helper()
	seconds := int((testwait.Remaining(t, 0) + time.Second - 1) / time.Second)
	return sendCall(t, r.sock, Request{Op: "register", WaitSeconds: seconds, SessionID: sessionID})
}

func registerWaitBlocked(t *testing.T, r *rig, sessionID *string) <-chan callAnswer {
	t.Helper()
	waiting := registerWaiting(t, r.srv)
	replies := startRegister(t, r, sessionID)
	testwait.Until(t, "the register call to wait on the session's ready channel", func() (bool, bool) {
		select {
		case <-waiting:
			return true, true
		default:
		}
		select {
		case got := <-replies:
			t.Fatalf("register --wait answered before the enrollment it must wait for had reached the session: %+v (%v)", got.resp, got.err)
		default:
		}
		return false, false
	})
	return replies
}

func registerWaiting(t *testing.T, srv *Server) <-chan struct{} {
	t.Helper()
	waiting := make(chan struct{}, 1)
	signal := func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	srv.testRegisterWaiting.Store(&signal)
	t.Cleanup(func() { srv.testRegisterWaiting.CompareAndSwap(&signal, nil) })
	return waiting
}

func freshEnrollment(t *testing.T, replies <-chan callAnswer, stale ...string) string {
	t.Helper()
	got := testwait.Receive(t, "register --wait to answer once the re-enrollment was released", replies)
	if got.err != nil || !got.resp.OK || got.resp.State != "enrolled" || got.resp.EnrollmentID == "" || slices.Contains(stale, got.resp.EnrollmentID) {
		t.Fatalf("register --wait in a lapsed session: %+v (%v); want a fresh enrollment, none of %q", got.resp, got.err, stale)
	}
	return got.resp.EnrollmentID
}

func TestNotEnrolledNamesTheLastAttemptOnlyWhenThereIsOne(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	sess, _ := newSession(1, 1, "h:1:1", "", nil, nil)
	if got := r.srv.notEnrolled(sess.snapshot()); got.Code != CodeNotEnrolled || got.Error != "this session is not enrolled with the broker yet" {
		t.Fatalf("no attempt yet: %+v", got)
	}
	sess.setError("broker 503 DATABASE: postgres unreachable")
	if got := r.srv.notEnrolled(sess.snapshot()); got.Error != "this session is not enrolled with the broker yet; last attempt: broker 503 DATABASE: postgres unreachable" {
		t.Fatalf("after a failed attempt: %+v", got)
	}
}

func TestAPriorEnrollmentOfAnotherOperatorDoesNotStrandTheSession(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	pid := recordPrior(t, state, "enr-other-operator")

	r := newRig(t, state)
	r.fake.mu.Lock()
	r.fake.revokeForbidden = map[string]bool{"enr-other-operator": true}
	r.fake.mu.Unlock()
	r.login(t)
	waitFor(t, func() bool {
		sess := r.srv.Registry.Get(pid)
		return sess != nil && sess.identity().EnrollmentID != ""
	})
	r.fake.mu.Lock()
	attempts := r.fake.revokeAttempts
	r.fake.mu.Unlock()
	if attempts != 1 {
		t.Fatalf("a revoke refused for another operator is final, not retried: %d attempts", attempts)
	}
}

func TestAPriorEnrollmentOfAReplacedCredentialDoesNotStrandTheSession(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	pid := recordPrior(t, state, "enr-other-credential")

	r := newRig(t, state)
	r.fake.mu.Lock()
	r.fake.revokeNotEnrolling = map[string]bool{"enr-other-credential": true}
	r.fake.mu.Unlock()
	r.login(t)
	waitFor(t, func() bool {
		sess := r.srv.Registry.Get(pid)
		return sess != nil && sess.identity().EnrollmentID != ""
	})
	r.fake.mu.Lock()
	attempts := r.fake.revokeAttempts
	r.fake.mu.Unlock()
	if attempts != 1 {
		t.Fatalf("a revoke refused as another credential's is final, not retried: %d attempts", attempts)
	}
}

func recordPrior(t *testing.T, state, id string) int {
	t.Helper()
	child := sleeper(t)
	pid := child.Process.Pid
	ticks, err := StartTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	prior := NewRegistry(state)
	old, _ := newSession(pid, ticks, fmt.Sprintf("testhost:%d:%d", pid, ticks), "", nil, nil)
	old.setEnrolledAt(id, old.identity().Generation)
	prior.Add(old)
	if err := prior.Save(); err != nil {
		t.Fatal(err)
	}
	return pid
}

func recordedID(t *testing.T, state string, pid int) string {
	t.Helper()
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(recs, func(rec Record) bool { return rec.PID == pid }); i >= 0 {
		if ids := recs[i].enrollments(); len(ids) > 0 {
			return ids[0]
		}
	}
	return ""
}

func TestARestartWithNoLoginKeepsThePriorEnrollmentOnDisk(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	pid := recordPrior(t, state, "enr-prior")
	r := newRig(t, state)
	if r.srv.Registry.Get(pid) == nil {
		t.Fatal("the live process must be re-pinned")
	}
	if got := recordedID(t, state, pid); got != "enr-prior" {
		t.Fatalf("the saved record after a restart with no login names %q, want the prior enrollment enr-prior", got)
	}
}

func TestASecondRestartBeforeTheLoginStillRevokesThePriorEnrollment(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	pid := recordPrior(t, state, "enr-prior")

	first := &Server{Registry: NewRegistry(state), Broker: &Broker{URL: cipheraddr.New("http://" + testport.Refused(t)), OperatorFile: operatorFile(t, "ada@example.com")},
		Hostname: "testhost", PeerOf: PeerOf, Log: slog.New(slog.NewTextHandler(os.Stderr, nil)), MinRenew: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	first.Recover(ctx)
	cancel()
	if sess := first.Registry.Get(pid); sess != nil {
		first.Registry.Remove(sess)
	}

	r := newRig(t, state)
	r.login(t)
	waitFor(t, func() bool {
		sess := r.srv.Registry.Get(pid)
		return sess != nil && sess.identity().EnrollmentID != ""
	})
	if !revoked(r, "enr-prior") {
		t.Fatal("the prior enrollment must be revoked before the session enrolls again")
	}
	waitFor(t, func() bool {
		got := recordedID(t, state, pid)
		return got != "" && got != "enr-prior"
	})
}
