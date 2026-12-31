//go:build linux

package helper

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/testwait"
)

const otherBootID = "00000000-0000-4000-8000-000000000000"

func rootingParent(int) (int, error) { return 1, nil }

func namedSession(t *testing.T, pid int, sessionID string, key *ecdsa.PrivateKey) *Session {
	t.Helper()
	sess, err := newSession(pid, 1, SessionRuntimeID(sessionID), sessionID, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func dormantRecordFor(t *testing.T, pid int, sessionID, enrollmentID string, key *ecdsa.PrivateKey) Record {
	t.Helper()
	gone := time.Now()
	encoded, err := encodeKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return Record{PID: pid, StartTicks: 1, BootID: otherBootID, RuntimeID: SessionRuntimeID(sessionID),
		EnrollmentID: enrollmentID, SessionID: sessionID, Key: encoded, GoneAt: &gone}
}

func TestOnlyARecordOfThisBootRePinsItsProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		bootID   func(this string) string
		rePinned bool
	}{
		{"this boot", func(this string) string { return this }, true},
		{"another boot", func(string) string { return otherBootID }, false},
		{"no boot recorded", func(string) string { return "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "sessions.json")
			live := sleeper(t)
			pid := live.Process.Pid
			ticks, err := StartTicks(pid)
			if err != nil {
				t.Fatal(err)
			}
			recordNamed(t, state, pid, ticks, testSessionID, "enr-before")
			recs, err := LoadRecords(state)
			if err != nil {
				t.Fatal(err)
			}
			if len(recs) != 1 {
				t.Fatalf("one record expected, got %+v", recs)
			}
			if recs[0].BootID == "" {
				t.Fatal("a saved record must name the boot it was written on")
			}
			recs[0].BootID = tc.bootID(recs[0].BootID)
			writeRecords(t, state, recs)

			r := startRig(t, state)
			sess := r.srv.Registry.Get(pid)
			if tc.rePinned {
				if sess == nil {
					t.Fatal("a record of this boot must re-pin the process it names")
				}
				return
			}
			if sess != nil {
				t.Fatal("a record from another boot must never re-pin a process that happens to match its pid and start ticks: that process would be handed the recorded key and enrollment without knowing the session id")
			}
			if _, ok := r.srv.Registry.Dormant(testSessionID); !ok {
				t.Fatal("the identity must be parked for the session itself to reclaim, not re-pinned and not revoked")
			}
		})
	}
}

func TestTwoRootsRacingForOneNameLeaveOneWinner(t *testing.T) {
	t.Parallel()
	for range 100 {
		reg := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
		reg.parent = rootingParent
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		reg.Park(dormantRecordFor(t, 1000, testSessionID, "enr-before", key))

		var wins, took atomic.Int64
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 2 {
			pid := 2000 + i
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				adm := reg.AdmitRoot(pid, testSessionID, func(rec Record, kept bool) (*Session, error) {
					var recovered *ecdsa.PrivateKey
					if kept {
						recovered, _ = rec.PrivateKey()
					}
					return newSession(pid, 1, SessionRuntimeID(testSessionID), testSessionID, recovered, nil)
				}, nil)
				if adm.Won {
					wins.Add(1)
				}
				if adm.Took {
					took.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()

		if wins.Load() != 1 || took.Load() != 1 {
			t.Fatalf("two roots racing for one name: %d admitted and %d took the record, want 1 and 1", wins.Load(), took.Load())
		}
		if live := reg.List(); len(live) != 1 {
			t.Fatalf("%d live sessions hold one name", len(live))
		}
		if _, ok := reg.Dormant(testSessionID); ok {
			t.Fatal("the record must be consumed by the one winner, not left for a second taker")
		}
	}
}

func TestAProcessComingBackWhileItsSessionRetiresFindsTheIdentity(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	want := thumbprintOf(t, key)
	for range 200 {
		reg := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
		reg.parent = rootingParent
		old := namedSession(t, 1000, testSessionID, key)
		old.setEnrolledAt("enr-before", old.identity().Generation)
		reg.Add(old)

		var adm admission
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			reg.Retire(old, func(cur identity) (Record, bool) {
				gone := time.Now()
				rec, err := reg.record(old, cur)
				if err != nil {
					panic(err)
				}
				rec.GoneAt = &gone
				return rec, true
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			adm = reg.AdmitRoot(2000, testSessionID, func(rec Record, kept bool) (*Session, error) {
				var recovered *ecdsa.PrivateKey
				if kept {
					recovered, _ = rec.PrivateKey()
				}
				return newSession(2000, 1, SessionRuntimeID(testSessionID), testSessionID, recovered, nil)
			}, nil)
		}()
		close(start)
		wg.Wait()

		switch {
		case adm.Held:
		case adm.Won:
			if !adm.Took {
				t.Fatal("a process coming back after its session retired was admitted with NO record: the identity it left behind is stranded")
			}
			if got := adm.Session.identity().Thumbprint; got != want {
				t.Fatalf("the returning process signs with %s, want the key its own earlier incarnation used (%s)", got, want)
			}
			if adm.Record.EnrollmentID != "enr-before" {
				t.Fatalf("the reclaimed record carries enrollment %q, want enr-before", adm.Record.EnrollmentID)
			}
		default:
			t.Fatalf("a register that neither won nor found a holder: %+v", adm)
		}
	}
}

func TestAReclaimedIdentityKeepsItsEnrollmentID(t *testing.T) {
	t.Parallel()
	r, key, state, release := reclaimedIdentityRig(t)
	if _, ok := r.srv.Registry.Dormant(testSessionID); !ok {
		t.Fatal("the record must be parked first")
	}
	id := testSessionID
	resp := r.call(t, Request{Op: "register", SessionID: &id})
	if resp.Code != CodeNoCredential {
		t.Fatalf("register on a helper that was never logged in got %+v, want NO_CREDENTIAL", resp)
	}
	if resp.State == "enrolled" {
		t.Fatalf("an inherited enrollment nothing has confirmed must not read enrolled: %+v", resp)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if sess == nil {
		t.Fatal("the resumed session must be registered")
	}
	if got := sess.identity().EnrollmentID; got != "enr-before" {
		t.Fatalf("the reclaimed session holds enrollment %q, want enr-before", got)
	}
	if got := sess.identity().Thumbprint; got != thumbprintOf(t, key) {
		t.Fatal("the reclaimed session must sign with the recorded key")
	}
	if err := r.srv.Registry.Save(); err != nil {
		t.Fatal(err)
	}
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].EnrollmentID != "enr-before" {
		t.Fatalf("the saved record is %+v, want one naming enr-before", recs)
	}
	release()
	waitFor(t, func() bool {
		held := sess.identity()
		return held.EnrollmentID == "enr-before" && held.Confirmed
	})
}

func TestANamedRecordWithNoEnrollmentIsStillParked(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	gone := sleeper(t)
	gonePID := gone.Process.Pid
	_ = gone.Process.Kill()
	_, _ = gone.Process.Wait()
	key := recordNamed(t, state, gonePID, 1, testSessionID, "")
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].EnrollmentID != "" || recs[0].Key == "" {
		t.Fatalf("the record must carry a key and no enrollment: %+v", recs)
	}

	r := startRig(t, state)
	rec, ok := r.srv.Registry.Dormant(testSessionID)
	if !ok {
		t.Fatal("a named record with no enrollment yet must be parked, not dropped")
	}
	kept, err := rec.PrivateKey()
	if err != nil || kept == nil || !kept.Equal(key) {
		t.Fatalf("the parked record must still carry the session's key (%v)", err)
	}
	id := testSessionID
	if resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id}); !resp.OK {
		t.Fatalf("register: %+v", resp)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if sess == nil || sess.identity().Thumbprint != thumbprintOf(t, key) {
		t.Fatal("the session coming back must sign with the key its record kept")
	}
}

func TestARegisterThatFailsLeavesTheIdentityWhereItWas(t *testing.T) {
	t.Parallel()
	t.Run("a draining helper", func(t *testing.T) {
		state := filepath.Join(t.TempDir(), "sessions.json")
		key := parkedRecord(t, state)
		r := startRig(t, state)
		seedEnrollment(r.fake, "enr-before", thumbprintOf(t, key), SessionRuntimeID(testSessionID))
		if d := r.call(t, Request{Op: "drain"}); !d.OK || !r.srv.Registry.Draining() {
			t.Fatalf("drain: %+v", d)
		}
		id := testSessionID
		resp := r.call(t, Request{Op: "register", WaitSeconds: 1, SessionID: &id})
		if resp.OK || resp.Code != CodeDraining {
			t.Fatalf("a register on a draining helper got %+v, want DRAINING", resp)
		}
		requireReclaimable(t, r, key)
	})

	t.Run("a peer whose pid changed", func(t *testing.T) {
		state := filepath.Join(t.TempDir(), "sessions.json")
		key := parkedRecord(t, state)
		r := startRig(t, state)
		seedEnrollment(r.fake, "enr-before", thumbprintOf(t, key), SessionRuntimeID(testSessionID))
		victim := sleeper(t)
		impostor := sleeper(t)
		peer, err := PinPID(impostor.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		resp := r.srv.register(context.Background(), peer, victim.Process.Pid, testSessionID, nil, false, 0, 0)
		if resp.OK || resp.Code != CodeUnidentified {
			t.Fatalf("a peer no longer naming the admitted pid got %+v, want UNIDENTIFIED", resp)
		}
		if r.srv.Registry.Get(victim.Process.Pid) != nil {
			t.Fatal("a refused mismatch must not leave a ghost session in the registry")
		}
		requireReclaimable(t, r, key)
	})

	t.Run("a lost ancestry race", func(t *testing.T) {
		reg := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		reg.Park(dormantRecordFor(t, 1000, testSessionID, "enr-before", key))
		root := namedSession(t, 3000, "other-session", nil)
		reg.Add(root)
		reg.parent = func(pid int) (int, error) {
			if pid == 3001 {
				return 3000, nil
			}
			return 1, nil
		}
		built := false
		adm := reg.AdmitRoot(3001, testSessionID, func(Record, bool) (*Session, error) {
			built = true
			return namedSession(t, 3001, testSessionID, nil), nil
		}, nil)
		if adm.Won || adm.Session != root {
			t.Fatalf("a pid inside a live session must get that session, not an admission: %+v", adm)
		}
		if built {
			t.Fatal("a registration that loses the ancestry race must not build a session at all")
		}
		rec, ok := reg.Dormant(testSessionID)
		if !ok || rec.EnrollmentID != "enr-before" {
			t.Fatalf("the identity must stay reclaimable: %+v, %v", rec, ok)
		}
	})
}

func parkedRecord(t *testing.T, state string) *ecdsa.PrivateKey {
	t.Helper()
	gone := sleeper(t)
	pid := gone.Process.Pid
	_ = gone.Process.Kill()
	_, _ = gone.Process.Wait()
	return recordNamed(t, state, pid, 1, testSessionID, "enr-before")
}

func reclaimedIdentityRig(t *testing.T) (*rig, *ecdsa.PrivateKey, string, func()) {
	t.Helper()
	return reclaimedIdentityRigAmending(t, nil)
}

func reclaimedIdentityRigAmending(t *testing.T, amend func(*Record)) (*rig, *ecdsa.PrivateKey, string, func()) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "sessions.json")
	key := parkedRecord(t, state)
	if amend != nil {
		recs, err := LoadRecords(state)
		if err != nil || len(recs) != 1 {
			t.Fatalf("the parked state must hold exactly one record to amend: %+v (%v)", recs, err)
		}
		amend(&recs[0])
		writeRecords(t, state, recs)
	}
	r := newRigOn(t, state)
	gate, release := testGate(t)
	r.fake.mu.Lock()
	r.fake.renewGate = gate
	r.fake.mu.Unlock()
	r.callerPID.Store(int64(os.Getpid()))
	seedEnrollment(r.fake, "enr-before", thumbprintOf(t, key), SessionRuntimeID(testSessionID))
	return r, key, state, release
}

func reclaimedIdentityRigWithLapsedID(t *testing.T) *rig {
	t.Helper()
	r, _, _, release := reclaimedIdentityRigAmending(t, func(rec *Record) { rec.LapsedEnrollmentID = "enr-lapsed" })
	release()
	return r
}

func reclaimedIdentityRigRefusingRenew(t *testing.T) *rig {
	t.Helper()
	r, _, _, release := reclaimedIdentityRig(t)
	r.fake.mu.Lock()
	r.fake.refuseRenewNext = 1
	r.fake.mu.Unlock()
	release()
	return r
}

func reclaimedIdentityRigFailingRenew(t *testing.T) *rig {
	t.Helper()
	r, _, _, release := reclaimedIdentityRig(t)
	r.fake.mu.Lock()
	r.fake.renewFail = 1000
	r.fake.mu.Unlock()
	release()
	return r
}

func reclaimedIdentityRigNeverAnswering(t *testing.T) *rig {
	t.Helper()
	r, _, _, _ := reclaimedIdentityRig(t)
	return r
}

func reclaimedIdentityRigLoggedInNeverAnswering(t *testing.T) *rig {
	t.Helper()
	r := reclaimedIdentityRigNeverAnswering(t)
	r.login(t)
	return r
}

func requireReclaimable(t *testing.T, r *rig, key *ecdsa.PrivateKey) {
	t.Helper()
	rec, ok := r.srv.Registry.Dormant(testSessionID)
	if !ok {
		t.Fatal("a register that failed consumed the identity: nothing can ever reclaim it now")
	}
	if rec.EnrollmentID != "enr-before" {
		t.Fatalf("the kept record names enrollment %q, want enr-before", rec.EnrollmentID)
	}
	kept, err := rec.PrivateKey()
	if err != nil || kept == nil || !kept.Equal(key) {
		t.Fatalf("the kept record must still carry the session's own key (%v)", err)
	}
	if got := r.revokes(t); len(got) != 0 {
		t.Fatalf("a register that failed revoked %v", got)
	}
}

func TestTheAncestryWinnerIsRefusedToAPeerWhosePIDChanged(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	key := parkedRecord(t, state)
	r := startRig(t, state)
	seedEnrollment(r.fake, "enr-before", thumbprintOf(t, key), SessionRuntimeID(testSessionID))
	if root := r.call(t, Request{Op: "register", WaitSeconds: 5}); !root.OK {
		t.Fatalf("register root: %+v", root)
	}
	victim := sleeper(t)
	impostor := sleeper(t)
	peer, err := PinPID(impostor.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	var walks atomic.Int32
	hidden := func(pid int) (int, error) {
		if pid == victim.Process.Pid && walks.Add(1) == 1 {
			return 1, nil
		}
		return procParent(pid)
	}
	r.parentOf.Store(&hidden)
	resp := r.srv.register(context.Background(), peer, victim.Process.Pid, testSessionID, nil, false, 0, 0)
	r.parentOf.Store(nil)
	if resp.OK || resp.Code != CodeUnidentified {
		t.Fatalf("a peer no longer naming the pid the admission's walk resolved got %+v, want UNIDENTIFIED", resp)
	}
	if got := r.srv.Registry.Get(os.Getpid()).SessionID(); got != "" {
		t.Fatalf("an unrelated root was named %q by a registration whose peer had changed", got)
	}
	requireReclaimable(t, r, key)
}

func TestARefusedRenewOfAnOldEnrollmentLeavesTheReclaimedOneAlone(t *testing.T) {
	t.Parallel()
	sess, err := newSession(1000, 1, "testhost:1000:1", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess.setEnrolledAt("enr-old", sess.identity().Generation)
	renewed := sess.identity()
	if renewed.EnrollmentID != "enr-old" || !renewed.Confirmed {
		t.Fatalf("the session must hold enr-old, confirmed: %+v", renewed)
	}

	reclaimedKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sess.rename(testSessionID, "named", reclaimed{RuntimeID: SessionRuntimeID(testSessionID), Key: reclaimedKey, EnrollmentID: "enr-kept"}); !ok {
		t.Fatal("rename")
	}
	if got := sess.identity().EnrollmentID; got != "enr-kept" {
		t.Fatalf("the renamed session holds %q, want the reclaimed enr-kept", got)
	}

	if id, applied := sess.markLapsedAt(renewed, "the broker refused this session's renew"); applied {
		t.Fatalf("a refusal for enr-old lapsed the session's current enrollment as %q", id)
	}
	if got := sess.identity().EnrollmentID; got != "enr-kept" {
		t.Fatalf("the reclaimed enrollment is now %q; a stale refusal must not touch it", got)
	}
	if got := sess.lapsed(); got != "enr-old" {
		t.Fatalf("the lapsed id is %q, want enr-old, the one the rename retired", got)
	}
	if id, applied := sess.markLapsedAt(sess.identity(), "refused"); !applied || id != "enr-kept" {
		t.Fatalf("a refusal for the current enrollment must lapse it: %q %v", id, applied)
	}
}

func TestTheBlockingEnrollmentTakesTheLapsedSlot(t *testing.T) {
	t.Parallel()
	sess := namedSession(t, 1000, testSessionID, nil)
	sess.adoptLapsed("enr-old-pid")
	orphans := takeLapsed(sess, []string{"enr-blocking", "enr-other"}, true)
	if got := sess.lapsed(); got != "enr-blocking" {
		t.Fatalf("the lapsed slot holds %q, want the blocking enr-blocking", got)
	}
	if len(orphans) != 2 || orphans[0] != "enr-old-pid" || orphans[1] != "enr-other" {
		t.Fatalf("orphans %v, want the displaced enr-old-pid and enr-other", orphans)
	}
	other := namedSession(t, 1001, testSessionID, nil)
	other.adoptLapsed("enr-old-pid")
	if got := takeLapsed(other, []string{"enr-spare"}, false); len(got) != 1 || got[0] != "enr-spare" {
		t.Fatalf("orphans %v, want enr-spare left for the bounded revoke", got)
	}
	if got := other.lapsed(); got != "enr-old-pid" {
		t.Fatalf("the slot was taken from %q by an id that blocks nothing", got)
	}
}

func TestNamingASessionThatHasLeftIsNotASuccess(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	sess, err := newSession(4242, 1, "testhost:4242:1", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, refused := r.srv.adoptSessionID(context.Background(), sess, testSessionID)
	if !refused || resp.Code != CodeNotASession {
		t.Fatalf("naming a session that has left the registry got %+v (refused %v), want NOT_A_SESSION", resp, refused)
	}
	if sess.SessionID() != "" {
		t.Fatal("a session that has left the registry must not be renamed")
	}
}

func TestATransientRenewFailureDoesNotCostTheInheritedEnrollment(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	key := parkedRecord(t, state)
	r := newRigOn(t, state)
	r.callerPID.Store(int64(os.Getpid()))
	start := r.clock.Now()
	r.login(t)
	r.fake.mu.Lock()
	r.fake.enrolled["enr-before"] = thumbprintOf(t, key)
	r.fake.runtimeIDToID[SessionRuntimeID(testSessionID)] = "enr-before"
	r.fake.renewFail = 1
	r.fake.mu.Unlock()

	id := testSessionID
	const waitSeconds = 5
	wait := waitSeconds * time.Second
	replies := sendCall(t, r.sock, Request{Op: "register", SessionID: &id, WaitSeconds: waitSeconds})
	retry := start.Add(time.Second)
	r.clock.AwaitArmedAt(t, "the inherited enrollment's confirming renew retried 1 s after the 503", retry)
	before := moveTo(r.clock, retry)
	ownWaits := registerWaits(start, wait)
	awaitOnFake(t, r.clock, "the register's answer, or its session enrolled, once the confirming renew's retry ran", before, func(at time.Time) bool {
		return ownWaits(at) || at.Equal(retry.Add(wait))
	}, func() (string, bool) {
		if len(replies) > 0 {
			return "the register has answered", true
		}
		sess := r.srv.Registry.Get(os.Getpid())
		if sess == nil {
			return "no answer yet, and no session registered", false
		}
		st := sess.snapshot()
		return fmt.Sprintf("no answer yet; the session reads %s (last error %q)", st.State, st.LastError), st.State == "enrolled"
	})
	if resp := replyOf(t, replies, "the helper's answer to the register"); !resp.OK {
		t.Fatalf("register: %+v", resp)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if sess == nil {
		t.Fatal("the resumed session must be registered")
	}
	waitFor(t, func() bool { return sess.snapshot().State == "enrolled" })
	if got := sess.identity().EnrollmentID; got != "enr-before" {
		t.Fatalf("a renew the broker could not answer cost the session its enrollment: %q", got)
	}
	r.fake.mu.Lock()
	conflicts := r.fake.conflicts
	r.fake.mu.Unlock()
	if conflicts != 0 {
		t.Fatalf("the helper enrolled afresh after a renew that only failed to reach the broker (%d conflicts)", conflicts)
	}
}

func TestAWakeRaisedBeforeThisEnrollmentDoesNotEnrollAgain(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)
	sess, err := newSession(1000, 1, "testhost:1000:1", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess.setEnrolledAt("enr-kept", sess.identity().Generation)
	served := sess.identity().Generation
	sess.wakeEnroll()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan bool, 1)
	start := r.clock.Now()
	go func() { done <- r.srv.renewLoop(ctx, sess, start.Add(time.Hour), served) }()
	r.clock.AwaitArmedAt(t, "the renew loop's wait, a third of the way into its lease", start.Add(time.Hour/3))
	r.clock.Advance(time.Minute)
	sess.wakeEnroll()
	r.clock.AwaitArmedAt(t, "the renew loop's wait, armed again after the left-over wake", start.Add(time.Minute+(time.Hour-time.Minute)/3))
	select {
	case <-done:
		t.Fatal("a wake left over from before this enrollment sent the session back to the enroll, abandoning a live enrollment")
	default:
	}

	if _, ok := sess.rename(testSessionID, "named", reclaimed{RuntimeID: SessionRuntimeID(testSessionID)}); !ok {
		t.Fatal("rename")
	}
	sess.wakeEnroll()
	if again := testwait.Receive(t, "a rename's wake to reach the renew loop", done); !again {
		t.Fatal("a rename's wake must send the session to the enroll, not end its loops")
	}
}

func TestARevokeFinishingAfterARenameLeavesTheBlockingID(t *testing.T) {
	t.Parallel()
	sess := namedSession(t, 1000, testSessionID, nil)
	sess.adoptLapsed("enr-old")
	takeLapsed(sess, []string{"enr-blocking"}, true)
	if sess.clearLapsedIf("enr-old") {
		t.Fatal("the finished revoke cleared a slot that no longer held its id")
	}
	if got := sess.lapsed(); got != "enr-blocking" {
		t.Fatalf("the lapsed slot holds %q, want the blocking enr-blocking", got)
	}
	if sess.adoptLapsed("enr-stale") {
		t.Fatal("a stale enroll's id displaced the blocking one")
	}
	if got := sess.lapsed(); got != "enr-blocking" {
		t.Fatalf("the lapsed slot holds %q after a stale enroll, want enr-blocking", got)
	}
	if !sess.clearLapsedIf("enr-blocking") {
		t.Fatal("the revoke of the id the slot does hold must clear it")
	}
}

func TestAStaleEnrollArrivingAfterARenameIsNotKeptOverTheBlocker(t *testing.T) {
	t.Parallel()
	r := startRig(t, filepath.Join(t.TempDir(), "sessions.json"))
	seedEnrollment(r.fake, "enr-blocking", "tp-blocking", SessionRuntimeID(testSessionID))
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := newSession(4242, 1, "testhost:4242:1", "", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.Registry.Add(sess)
	t.Cleanup(func() { r.srv.Registry.Remove(sess) })

	gate, release := testGate(t)
	r.fake.mu.Lock()
	r.fake.enrollGate = gate
	r.fake.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go r.srv.enrollLoop(ctx, sess)

	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.enrollArrivals >= 1
	})
	if _, ok := sess.rename(testSessionID, "named while enrolling",
		reclaimed{RuntimeID: SessionRuntimeID(testSessionID), Key: key, Revoke: []string{"enr-blocking"}, Blocking: true}); !ok {
		t.Fatal("rename")
	}
	release()

	waitFor(t, func() bool { return sess.snapshot().State == "enrolled" })
	if got := sess.RuntimeID(); got != SessionRuntimeID(testSessionID) {
		t.Fatalf("the session enrolled under %q, want its new name's runtime id", got)
	}
	_, deletes, _ := r.fake.snapshot()
	if !slices.Contains(deletes, "enr-blocking") {
		t.Fatalf("the blocking enrollment was never revoked (deletes %v); the stale enroll took its slot", deletes)
	}
	r.fake.mu.Lock()
	conflicts := r.fake.conflicts
	r.fake.mu.Unlock()
	if conflicts != 0 {
		t.Fatalf("the new runtime's enroll hit the live blocker %d time(s): the blocker was dropped from the lapsed slot", conflicts)
	}
}

func TestARenameDuringTheOldRevokeRevokesTheNewBlockerFirst(t *testing.T) {
	t.Parallel()
	r := startRig(t, filepath.Join(t.TempDir(), "sessions.json"))
	seedEnrollment(r.fake, "enr-old", "tp-old", "testhost:4242:1")
	seedEnrollment(r.fake, "enr-blocking", "tp-blocking", SessionRuntimeID(testSessionID))
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := newSession(4242, 1, "testhost:4242:1", "", key, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess.adoptLapsed("enr-old")
	r.srv.Registry.Add(sess)
	t.Cleanup(func() { r.srv.Registry.Remove(sess) })

	gate, open := testGate(t)
	r.fake.mu.Lock()
	r.fake.revokeFirstGate = gate
	r.fake.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go r.srv.enrollLoop(ctx, sess)

	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.revokeAttempts >= 1
	})
	if _, ok := sess.rename(testSessionID, "named while revoking",
		reclaimed{RuntimeID: SessionRuntimeID(testSessionID), Key: key, Revoke: []string{"enr-blocking"}, Blocking: true}); !ok {
		t.Fatal("rename")
	}
	open()

	waitFor(t, func() bool { return sess.snapshot().State == "enrolled" })
	if got := sess.RuntimeID(); got != SessionRuntimeID(testSessionID) {
		t.Fatalf("the session enrolled under %q, want its new name's runtime id", got)
	}
	_, deletes, _ := r.fake.snapshot()
	if !slices.Contains(deletes, "enr-blocking") {
		t.Fatalf("the blocker was never revoked (deletes %v); the loop enrolled over it", deletes)
	}
	r.fake.mu.Lock()
	conflicts := r.fake.conflicts
	r.fake.mu.Unlock()
	if conflicts != 0 {
		t.Fatalf("the new runtime's enroll hit the live blocker %d time(s): the loop did not revoke it first", conflicts)
	}
}

func TestARegisterForASessionTheRegistryNoLongerHoldsIsRefused(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	for _, tc := range []struct {
		name      string
		sessionID string
	}{
		{"the name it already has", testSessionID},
		{"no name at all", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := namedSession(t, 4242, testSessionID, nil)
			sess.setEnrolledAt("enr-kept", sess.identity().Generation)
			resp, refused := r.srv.adoptSessionID(context.Background(), sess, tc.sessionID)
			if !refused || resp.Code != CodeNotASession {
				t.Fatalf("a register for a session the registry no longer holds got %+v (refused %v), want NOT_A_SESSION", resp, refused)
			}
		})
	}
}

func TestARegisterWaitingWhenItsSessionRetiresIsNotASuccess(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)
	sess, err := newSession(4242, 1, "testhost:4242:1", testSessionID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.srv.Registry.Add(sess)
	done := make(chan Response, 1)
	go func() { done <- r.srv.registerReply(sess, 5*time.Second) }()
	r.srv.Registry.Remove(sess)
	if resp := testwait.Receive(t, "registerReply to return once its session retired", done); resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("a register whose session retired mid-wait got %+v, want NOT_A_SESSION", resp)
	}
}
