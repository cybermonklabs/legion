// packages/envoy/internal/cipher/helper/session_identity_test.go
//go:build linux

// A session's broker identity outliving its process (dispatch://INFRA-1167).
//
// A credential request and a grant are bound to the enrollment id alone, and ending an
// enrollment cancels every request still pending under it and revokes its grants (the broker's
// enroll.endEnrollment). Until this change a host session's runtime id was
// <hostname>:<pid>:<start ticks since boot> and its key lived only in the helper's memory, so a
// reboot — that id names a process only within the boot that made it, and the recorded process
// is gone — could only
// ever enrol the session afresh, and the grant a human had approved before the reboot answered
// NOT_YOURS. These tests pin the three parts of the fix: a session named by its launcher, a key
// and an enrollment that survive the helper, and revocation that still happens for a session
// that does not come back.
package helper

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testSessionID = "11111111-2222-4333-8444-555555555555"

// seedEnrollment tells the fake broker it already holds id for this key under runtimeID, as the
// real broker does for an enrollment made before the helper restarted. Without it the fake has
// no memory of an enrollment this process did not make, and the idempotent-enroll answer the
// test is about could not happen.
func seedEnrollment(f *fakeBroker, id, thumbprint, runtimeID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enrolled[id], f.byTP[thumbprint], f.runtimeIDToID[runtimeID] = thumbprint, id, id
	f.leaseExpiry[id] = time.Now().Add(15 * time.Minute)
}

// recordNamed writes the records file a helper would have left for a named session enrolled as
// id: pid and its start ticks (0 and an impossible pid for one whose process is gone), the
// session id, and the key, which is what makes the identity recoverable. It returns the key.
func recordNamed(t *testing.T, state string, pid int, ticks uint64, sessionID, id string) *ecdsa.PrivateKey {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	prior := NewRegistry(state)
	sess, err := newSession(pid, ticks, SessionRuntimeID(sessionID), sessionID, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess.setEnrolledAt(id, sess.identity().Generation)
	prior.Add(sess)
	if err := prior.Save(); err != nil {
		t.Fatal(err)
	}
	return key
}

// writeRecords puts recs back at state, for a test that damages one.
func writeRecords(t *testing.T, state string, recs []Record) {
	t.Helper()
	data, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func thumbprintOf(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	tp, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return tp
}

func (r *rig) revokes(t *testing.T) []string {
	t.Helper()
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	return slices.Clone(r.fake.deletes)
}

// TestANamedSessionEnrolsUnderItsSessionID: `register --session-id` names the session, so the
// runtime id is the same string on any machine, at any pid, after any reboot — which is the one
// thing that lets the broker hand the same enrollment back.
func TestANamedSessionEnrolsUnderItsSessionID(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	id := testSessionID
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
	if !resp.OK || resp.State != "enrolled" {
		t.Fatalf("register --session-id: %+v", resp)
	}
	if resp.RuntimeID != "session-"+testSessionID {
		t.Fatalf("runtime_id %q, want session-%s", resp.RuntimeID, testSessionID)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if sess == nil || sess.SessionID() != testSessionID {
		t.Fatalf("the registered session does not carry its session id: %+v", sess)
	}
}

// TestTheEnrolmentOfANamedSessionStatesItsSessionID: the name has to reach the BROKER, not just
// the helper's registry. The broker carries a grant and a pending request from one enrollment of
// a session name to the next under the same principal, and what it keys that on is the
// enrolment's own session_id (enroll.Service.Create), so a session named at register states it
// and a session with none states nothing and follows nothing.
func TestTheEnrolmentOfANamedSessionStatesItsSessionID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sessionID string
		want      any
	}{
		{"named by its launcher", testSessionID, testSessionID},
		{"no name at all", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := startRig(t, "")
			// The peer is pinned by pid rather than read off the socket: a kernel without
			// SO_PEERPIDFD (gVisor) identifies no peer at all, and what is under test here is
			// the enrolment body, not how the helper learns who called it.
			r.callerPID.Store(int64(os.Getpid()))
			req := Request{Op: "register", WaitSeconds: 10}
			if tc.sessionID != "" {
				id := tc.sessionID
				req.SessionID = &id
			}
			resp := r.call(t, req)
			r.callerPID.Store(0)
			if !resp.OK || resp.State != "enrolled" {
				t.Fatalf("register: %+v", resp)
			}
			posts, _, _ := r.fake.snapshot()
			i := slices.IndexFunc(posts, func(post map[string]any) bool { return post["runtime_id"] == resp.RuntimeID })
			if i < 0 {
				t.Fatalf("no enrolment for runtime id %q: %+v", resp.RuntimeID, posts)
			}
			if got := posts[i]["session_id"]; got != tc.want {
				t.Fatalf("the enrolment body states session_id %v, want %v: %+v", got, tc.want, posts[i])
			}
		})
	}
}

// TestAnUnnamedSessionIsUnchanged: a launcher that names no session gets exactly what it got
// before — a pid-derived runtime id, and no key in the records file.
func TestAnUnnamedSessionIsUnchanged(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := startRig(t, state)
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10})
	if !resp.OK || resp.State != "enrolled" {
		t.Fatalf("register: %+v", resp)
	}
	if got, want := resp.RuntimeID, "testhost:"+strconv.Itoa(os.Getpid())+":"; len(got) <= len(want) || got[:len(want)] != want {
		t.Fatalf("runtime_id %q, want %s<ticks>", got, want)
	}
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if rec.Key != "" || rec.SessionID != "" {
			t.Fatalf("an unnamed session's record must hold neither a key nor a session id: %+v", rec)
		}
	}
}

// TestARestartKeepsANamedSessionsEnrollment: the helper restarts while the session's process
// lives. The session is re-pinned with the key its record holds, keeps the enrollment it had,
// and nothing is revoked — so the requests it has pending and the grants it has been given are
// still its own. Before this, Recover minted a fresh key and lapsed the old enrollment, which
// cancelled both.
func TestARestartKeepsANamedSessionsEnrollment(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	child := sleeper(t)
	pid := child.Process.Pid
	ticks, err := StartTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	key := recordNamed(t, state, pid, ticks, testSessionID, "enr-before")

	// Seeded between Recover and the login: the enroll loop cannot reach the broker before the
	// credential lands, so the fake knows this key's enrollment by the time it tries.
	r := newRig(t, state)
	seedEnrollment(r.fake, "enr-before", thumbprintOf(t, key), SessionRuntimeID(testSessionID))
	r.login(t)

	sess := r.srv.Registry.Get(pid)
	if sess == nil {
		t.Fatal("the live process must be re-pinned")
	}
	if sess.identity().Thumbprint != thumbprintOf(t, key) {
		t.Fatal("a re-pinned named session must keep the key its record holds, not a fresh one")
	}
	waitFor(t, func() bool { return sess.identity().EnrollmentID == "enr-before" })
	if got := r.revokes(t); len(got) != 0 {
		t.Fatalf("a restart revoked %v; a named session's enrollment is not the restart's to end", got)
	}
}

// TestARebootGivesTheResumedSessionItsIdentityBack: the recorded process is gone — every one of
// them is, after a reboot — so the record is kept dormant, and the session resuming under the same id
// registers with the same key under the same runtime id, which is what makes the broker answer
// with the enrollment it already has. Nothing is revoked in between.
func TestARebootGivesTheResumedSessionItsIdentityBack(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	// A pid that cannot be live: recorded with start ticks no live process of it could match.
	gone := sleeper(t)
	gonePID := gone.Process.Pid
	_ = gone.Process.Kill()
	_, _ = gone.Process.Wait()
	key := recordNamed(t, state, gonePID, 1, testSessionID, "enr-before")

	r := startRig(t, state)
	seedEnrollment(r.fake, "enr-before", thumbprintOf(t, key), SessionRuntimeID(testSessionID))
	if _, ok := r.srv.Registry.Dormant(testSessionID); !ok {
		t.Fatal("a named session whose process is gone must be kept dormant, not revoked")
	}
	if got := r.revokes(t); len(got) != 0 {
		t.Fatalf("the reboot revoked %v before the session had a chance to come back", got)
	}

	id := testSessionID
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
	if !resp.OK || resp.EnrollmentID != "enr-before" {
		t.Fatalf("the resumed session got %+v, want the enrollment it had, enr-before", resp)
	}
	if resp.RuntimeID != SessionRuntimeID(testSessionID) {
		t.Fatalf("runtime_id %q, want %s", resp.RuntimeID, SessionRuntimeID(testSessionID))
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if sess == nil || sess.identity().Thumbprint != thumbprintOf(t, key) {
		t.Fatal("the resumed session must sign with the key its own earlier incarnation used")
	}
	if got := r.revokes(t); len(got) != 0 {
		t.Fatalf("taking the identity back revoked %v", got)
	}
	if _, ok := r.srv.Registry.Dormant(testSessionID); ok {
		t.Fatal("the dormant record must be taken, not left for the sweep to revoke")
	}
}

// TestASessionThatDoesNotComeBackLosesItsGrants: the other half of the bargain. A dormant
// identity is not kept indefinitely — DormantGrace after its process went away, the helper
// revokes its enrollment and forgets the record, so nothing on this box can sign as that
// session again. What the enrollment held is then the broker's to settle: a launcher's revoke
// is an end of the box, not of the session (enroll.endEnrollment's endMayCarry), so a grant or
// a pending request goes dormant for BROKER_SESSION_CARRY_SECONDS and enroll.Service.EndCarried
// is what finally ends it.
func TestASessionThatDoesNotComeBackLosesItsGrants(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	gone := sleeper(t)
	gonePID := gone.Process.Pid
	_ = gone.Process.Kill()
	_, _ = gone.Process.Wait()
	recordNamed(t, state, gonePID, 1, testSessionID, "enr-before")

	r := startRig(t, state)
	if _, ok := r.srv.Registry.Dormant(testSessionID); !ok {
		t.Fatal("the record must be kept dormant first")
	}
	r.srv.SweepDormant(context.Background()) // inside the grace: nothing yet
	if got := r.revokes(t); len(got) != 0 {
		t.Fatalf("a session inside its grace was revoked: %v", got)
	}

	// The grace is the Server's field, not a package variable: a test writing a global that the
	// Server's own goroutines read is a data race, which `go test -race` caught here.
	r.srv.SetDormantGrace(time.Nanosecond)
	r.srv.SweepDormant(context.Background())
	// The sweep fires each revoke off rather than holding its own goroutine on one (SweepDormant),
	// and forgets the record once the revoke has returned, so this waits for that.
	r.srv.waitRevokes(t)
	if got := r.revokes(t); len(got) != 1 || got[0] != "enr-before" {
		t.Fatalf("the sweep revoked %v, want [enr-before]", got)
	}
	if _, ok := r.srv.Registry.Dormant(testSessionID); ok {
		t.Fatal("a swept record must be forgotten")
	}
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("the swept record is still on disk: %+v", recs)
	}
}

// TestASecondProcessMayNotTakeALiveSessionsIdentity: the identity is handed back to a session
// that has come BACK, never shared with a second process while the first is signing with it.
func TestASecondProcessMayNotTakeALiveSessionsIdentity(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	// The session root is a child process, and every other register here comes from a sibling
	// of it: a register from there is a second root asking for the same name, not the session
	// itself asking again. Not from this test process, which is the root's parent and so a root
	// no register may take while that session lives (Registry.AdmitRoot), whatever its name.
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	id := testSessionID
	first := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
	if !first.OK {
		t.Fatalf("first register: %+v", first)
	}
	held := fmt.Sprintf(sessionHeldMsg, id, child.Process.Pid)
	second := sleeper(t)
	r.callerPID.Store(int64(second.Process.Pid))
	resp := r.call(t, Request{Op: "register", SessionID: &id})
	if resp.OK || resp.Code != CodeBadRequest || resp.Error != held {
		t.Fatalf("a second process taking a live session's identity: %+v, want BAD_REQUEST %q", resp, held)
	}
	// And the same refusal for a second root that registered unnamed and then asks for the name.
	third := sleeper(t)
	r.callerPID.Store(int64(third.Process.Pid))
	unnamed := r.call(t, Request{Op: "register", WaitSeconds: 10})
	if !unnamed.OK {
		t.Fatalf("second root register: %+v", unnamed)
	}
	if resp := r.call(t, Request{Op: "register", SessionID: &id}); resp.OK || resp.Code != CodeBadRequest {
		t.Fatalf("a second root taking the name later: %+v, want BAD_REQUEST", resp)
	}
	r.callerPID.Store(0)
}

// TestASessionNamedAfterItStartedEnrolsUnderThatName: omp opens its transcript seconds after it
// starts, so a launcher can name only a RESUMED session before the exec. A fresh one registers
// unnamed and is named from inside, which must move it to the session-scoped runtime id — ending
// the pid-derived enrollment it held for those few seconds, before any grant exists to lose.
func TestASessionNamedAfterItStartedEnrolsUnderThatName(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	first := r.call(t, Request{Op: "register", WaitSeconds: 10})
	if !first.OK || first.EnrollmentID == "" {
		t.Fatalf("register: %+v", first)
	}
	id := testSessionID
	// No WaitSeconds: naming the session revokes its old enrollment before it enrols under the
	// new name, two broker round trips, and a register's wait is a span the helper ends by its own
	// timer, which a loaded host can outlast. Poll instead.
	named := r.call(t, Request{Op: "register", SessionID: &id})
	if !named.OK || named.RuntimeID != SessionRuntimeID(testSessionID) {
		t.Fatalf("naming the session: %+v", named)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if sess == nil || sess.SessionID() != testSessionID {
		t.Fatalf("the session did not take its name: %+v", sess)
	}
	// The enrollment it held for those few seconds is revoked, never carried over, and the
	// session enrols afresh under its name.
	waitFor(t, func() bool { return slices.Contains(r.revokes(t), first.EnrollmentID) })
	waitFor(t, func() bool {
		cur := sess.identity().EnrollmentID
		return cur != "" && cur != first.EnrollmentID
	})
	// And a session that is already named is not another caller's to rename.
	otherID := "99999999-2222-4333-8444-555555555555"
	if resp := r.call(t, Request{Op: "register", SessionID: &otherID}); resp.OK || resp.Code != CodeBadRequest {
		t.Fatalf("renaming a named session: %+v, want BAD_REQUEST", resp)
	}
}

// TestAnUnnamedSessionIsStillRevokedWhenItEnds: a session with no id cannot be claimed by
// anything, so its enrollment ends the moment its process does, exactly as before.
func TestAnUnnamedSessionIsStillRevokedWhenItEnds(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	pid := child.Process.Pid
	r.callerPID.Store(int64(pid))
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10})
	r.callerPID.Store(0)
	if !resp.OK || resp.EnrollmentID == "" {
		t.Fatalf("register: %+v", resp)
	}
	_ = child.Process.Kill()
	_, _ = child.Process.Wait()
	waitFor(t, func() bool { return slices.Contains(r.revokes(t), resp.EnrollmentID) })
}

// TestANamedSessionThatEndsIsKeptForTheGraceThenRevoked: the same end, for a named session, is
// kept dormant — an omp restarted in its pane, a box move and a reboot all look exactly like this —
// and revoked only when the grace passes without it.
func TestANamedSessionThatEndsIsKeptForTheGraceThenRevoked(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	pid := child.Process.Pid
	r.callerPID.Store(int64(pid))
	id := testSessionID
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
	r.callerPID.Store(0)
	if !resp.OK || resp.EnrollmentID == "" {
		t.Fatalf("register: %+v", resp)
	}
	_ = child.Process.Kill()
	_, _ = child.Process.Wait()
	waitFor(t, func() bool { _, ok := r.srv.Registry.Dormant(testSessionID); return ok })
	if got := r.revokes(t); len(got) != 0 {
		t.Fatalf("a named session's exit revoked %v straight away", got)
	}
	r.srv.SetDormantGrace(time.Nanosecond)
	r.srv.SweepDormant(context.Background())
	// The sweep fires its revokes off (SweepDormant), so this waits for the one it must make.
	waitFor(t, func() bool { return len(r.revokes(t)) > 0 })
	if got := r.revokes(t); !slices.Contains(got, resp.EnrollmentID) {
		t.Fatalf("the sweep revoked %v, want %s among them", got, resp.EnrollmentID)
	}
}

// TestTheRecordsFileIsOwnerOnlyUnderAnOwnerOnlyDirectory: it holds a named session's signing
// key, so nothing but this user may read it or list the directory it is in.
func TestTheRecordsFileIsOwnerOnlyUnderAnOwnerOnlyDirectory(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "state")
	state := filepath.Join(dir, "sessions.json")
	r := startRig(t, state)
	id := testSessionID
	if resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id}); !resp.OK {
		t.Fatalf("register: %+v", resp)
	}
	waitFor(t, func() bool { _, err := os.Stat(state); return err == nil })
	file, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	if perm := file.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("the records file is mode %04o; it holds a session key", perm)
	}
	parent, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := parent.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("the records directory is mode %04o; it holds a session key", perm)
	}
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(recs, func(rec Record) bool { return rec.SessionID == testSessionID })
	if i < 0 || recs[i].Key == "" {
		t.Fatalf("a named session's record must carry its key: %+v", recs)
	}
	key, err := recs[i].PrivateKey()
	if err != nil || key == nil {
		t.Fatalf("the recorded key does not read back: %v", err)
	}
}

// TestARecordWhoseKeyWillNotReadStillGivesTheSessionAnIdentity: a records file edited or
// truncated must cost a session its continuity, never its ability to run.
func TestARecordWhoseKeyWillNotReadStillGivesTheSessionAnIdentity(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	gone := sleeper(t)
	gonePID := gone.Process.Pid
	_ = gone.Process.Kill()
	_, _ = gone.Process.Wait()
	recordNamed(t, state, gonePID, 1, testSessionID, "enr-before")
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	recs[0].Key = "not base64 at all"
	writeRecords(t, state, recs)

	r := startRig(t, state)
	id := testSessionID
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
	if !resp.OK || resp.State != "enrolled" || resp.EnrollmentID == "" {
		t.Fatalf("a session whose recorded key will not read must still enrol: %+v", resp)
	}
	if resp.EnrollmentID == "enr-before" {
		t.Fatal("it cannot have been handed the old enrollment: it does not hold that key")
	}
}

// tenDaysBehind is the moment the dormant rows start the server's clock at: ten days before the
// wall clock, so a stamp, a cutoff or a tick that reads the wall clock where the server's own is
// meant lands days away from the one the row reads. It carries no monotonic reading, as a moment
// read back from the records file carries none.
func tenDaysBehind() time.Time { return time.Now().Add(-10 * 24 * time.Hour).Round(0) }

// dormantRig is a rig with the machine login held, whose server runs on a fake clock standing at
// start, set before Recover (newLoggedRig's tune). The Broker keeps the fake of its own that
// newLoggedRig gives it, so no move of the server's clock fires a timer of the Broker's.
func dormantRig(t *testing.T, state string, start time.Time) (*rig, *clocktest.Fake) {
	t.Helper()
	return dormantRigLogging(t, state, start, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

// dormantRigLogging is dormantRig with its lines going to log.
func dormantRigLogging(t *testing.T, state string, start time.Time, log *slog.Logger) (*rig, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(start)
	r := newLoggedRig(t, state, log, func(s *Server) { s.Clock = fake })
	r.login(t)
	return r, fake
}

// requireTheGraceRunsOnTheServersClock moves r's server clock across the default grace of the
// dormant record the rig holds for testSessionID, kept dormant at goneAt, and sweeps at each step: the
// record stays, with no DELETE, up to the grace itself (the cutoff is strictly before it), and
// one nanosecond past it the sweep revokes enrollmentID and forgets the record, in memory and on
// disk. Every sweep runs under a context the row's cleanup cancels, so a DELETE that fails
// leaves no retry waiting on the fake when the rig shuts down.
func requireTheGraceRunsOnTheServersClock(t *testing.T, r *rig, fake *clocktest.Fake, state string, goneAt time.Time, enrollmentID string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if rec, ok := r.srv.Registry.Dormant(testSessionID); !ok || rec.GoneAt == nil || !rec.GoneAt.Equal(goneAt) {
		t.Fatalf("the dormant record: %+v (held %v); want it gone at %s, the server's clock when it went dormant", rec, ok, goneAt)
	}
	for _, step := range []struct {
		at   time.Time
		when string
	}{
		{goneAt.Add(DefaultDormantGrace - time.Nanosecond), "just before its grace ends"},
		{goneAt.Add(DefaultDormantGrace), "when its grace ends"},
	} {
		fake.Set(step.at)
		r.srv.SweepDormant(ctx)
		if _, ok := r.srv.Registry.Dormant(testSessionID); !ok {
			t.Fatalf("the sweep forgot the record %s (server clock %s, gone at %s)", step.when, step.at, goneAt)
		}
		if got := r.revokes(t); len(got) != 0 {
			t.Fatalf("the sweep revoked %v %s", got, step.when)
		}
	}
	fake.Set(goneAt.Add(DefaultDormantGrace + time.Nanosecond))
	r.srv.SweepDormant(ctx)
	// SweepDormant counts each revoke it fires off before it returns, so waiting for the count to
	// fall to zero waits for the DELETE too.
	r.srv.waitRevokes(t)
	if got := r.revokes(t); len(got) != 1 || got[0] != enrollmentID {
		t.Fatalf("the sweep just past the grace revoked %v, want [%s]", got, enrollmentID)
	}
	if _, ok := r.srv.Registry.Dormant(testSessionID); ok {
		t.Fatal("a swept record must be forgotten")
	}
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("the swept record is still on disk: %+v", recs)
	}
}

// TestADormantSessionsGraceIsMeasuredOnTheServersClock: the moment a session goes dormant and
// the cutoff the sweep measures its grace against are both read on the server's clock
// (Server.Clock), whichever way the session went dormant: a recorded process found gone when the
// helper starts (Recover), and a registered process that exits (retire). The server's clock
// stands ten days behind the wall clock, so a wall-clock stamp or cutoff keeps the record for
// ever or forgets it at once. The grace is the default.
func TestADormantSessionsGraceIsMeasuredOnTheServersClock(t *testing.T) {
	t.Parallel()
	t.Run("recovered", func(t *testing.T) {
		t.Parallel()
		state := filepath.Join(t.TempDir(), "sessions.json")
		gone := sleeper(t)
		gonePID := gone.Process.Pid
		_ = gone.Process.Kill()
		_, _ = gone.Process.Wait()
		recordNamed(t, state, gonePID, 1, testSessionID, "enr-before")

		start := tenDaysBehind()
		r, fake := dormantRig(t, state, start)
		requireTheGraceRunsOnTheServersClock(t, r, fake, state, start, "enr-before")
	})
	t.Run("retired", func(t *testing.T) {
		t.Parallel()
		state := filepath.Join(t.TempDir(), "sessions.json")
		start := tenDaysBehind()
		r, fake := dormantRig(t, state, start)
		child := sleeper(t)
		r.callerPID.Store(int64(child.Process.Pid))
		id := testSessionID
		resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
		r.callerPID.Store(0)
		if !resp.OK || resp.EnrollmentID == "" {
			t.Fatalf("register: %+v", resp)
		}
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
		waitFor(t, func() bool { _, ok := r.srv.Registry.Dormant(testSessionID); return ok })
		requireTheGraceRunsOnTheServersClock(t, r, fake, state, start, resp.EnrollmentID)
	})
}

// TestDormantSweepLoopRunsOnTheServersClock: SweepLoop ticks on the server's clock. The record it
// sweeps was kept dormant an hour before the server's clock starts, so it is past its grace on the
// server's clock and, with that clock ten days behind the wall clock, on the wall clock too: the
// only thing that holds the sweep back is a tick that never comes. The first tick is armed a
// whole interval on, the test moves the fake there, and the next tick's arm, which the loop makes
// only once that sweep has returned (clock.Ticker), says the sweep fired its revoke. The row then
// waits for that revoke, which forgets the record once the broker has taken it, before it reads
// the registry and the records file.
func TestDormantSweepLoopRunsOnTheServersClock(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	start := tenDaysBehind()
	goneAt := start.Add(-time.Hour)
	// The record's process is nobody's: Recover keeps a record that is dormant already as it is.
	recordNamed(t, state, 1<<22+1, 1, testSessionID, "enr-before")
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	recs[0].GoneAt = &goneAt
	writeRecords(t, state, recs)

	r, fake := dormantRig(t, state, start)
	if rec, ok := r.srv.Registry.Dormant(testSessionID); !ok || rec.GoneAt == nil || !rec.GoneAt.Equal(goneAt) {
		t.Fatalf("the persisted dormant record: %+v (held %v); want it kept as it was, gone at %s", rec, ok, goneAt)
	}

	const every = 24 * time.Hour
	t0 := fake.Now()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	// Registered after the rig, so it runs before the rig's own cleanups: the loop and the revoke
	// it fired off end under ctx, and the loop has returned, before the rig stops the server.
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		r.srv.SweepLoop(ctx, every)
	}()

	fireArmedAt(t, fake, t0.Add(every), "the sweep loop's first tick, an interval after it started")
	fake.AwaitArmedAt(t, "the sweep loop's next tick, armed once its first sweep and save returned", t0.Add(2*every))

	r.srv.waitRevokes(t)
	if got := r.revokes(t); len(got) != 1 || got[0] != "enr-before" {
		t.Fatalf("the sweep loop revoked %v, want [enr-before]", got)
	}
	if _, ok := r.srv.Registry.Dormant(testSessionID); ok {
		t.Fatal("the sweep loop left the expired record in memory")
	}
	recs, err = LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("the sweep loop left the expired record on disk: %+v", recs)
	}
}

// expiredDormantRig is a dormantRig, its lines going to log (nil for stderr), holding one dormant
// record, for testSessionID and naming enr-before, kept dormant an hour before the server's clock starts
// and so past its grace already. It returns the rig, its server's clock and the records file.
func expiredDormantRig(t *testing.T, log *slog.Logger) (*rig, *clocktest.Fake, string) {
	t.Helper()
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	state := filepath.Join(t.TempDir(), "sessions.json")
	start := tenDaysBehind()
	goneAt := start.Add(-time.Hour)
	// The record's process is nobody's: Recover keeps a record that is dormant already as it is.
	recordNamed(t, state, 1<<22+1, 1, testSessionID, "enr-before")
	recs, err := LoadRecords(state)
	if err != nil {
		t.Fatal(err)
	}
	recs[0].GoneAt = &goneAt
	writeRecords(t, state, recs)
	r, fake := dormantRigLogging(t, state, start, log)
	return r, fake, state
}

// dormantNames reports whether the dormant record reg keeps for sessionID names enrollment id.
func dormantNames(reg *Registry, sessionID, id string) bool {
	rec, ok := reg.Dormant(sessionID)
	return ok && slices.Contains(rec.enrollments(), id)
}

// TestAStoppedSweepLoopSweepsNothing: a sweep loop takes no tick once it is stopped, so it takes
// no record past its grace under a context that can no longer revoke the record's enrollment. A
// sweep that outlasts its interval leaves the next tick due at once (clock.Ticker's Next), and
// select chooses at random between that tick and the stop. In each trial the loop's first sweep
// takes one record past its grace, with its key, and then holds at the save that removes the key,
// on the registry's save lock, which the test holds until it has moved the server's clock to the
// next tick, at which a second record is past its grace, and has stopped the loop. A trial swept
// after its stop when the second record is no longer kept as it was kept dormant, key included, and lost
// the second record's enrollment when the broker had no DELETE for it and no dormant record names
// it.
//
// Controls: take the tick without reading the loop's context, and about half of the trials
// sweep after the stop; with the sweep also forgetting a record before its revoke returns, those
// trials lose the enrollment too.
func TestAStoppedSweepLoopSweepsNothing(t *testing.T) {
	t.Parallel()
	const (
		every  = 10 * time.Minute
		trials = 64
	)
	r, fake := dormantRig(t, filepath.Join(t.TempDir(), "sessions.json"), tenDaysBehind())
	grace := r.srv.dormantGrace()
	stoppedTrial := func(trial int) (swept, lost bool) {
		t0 := fake.Now()
		// The first record is past its grace at the loop's first tick, the second only at the next.
		firstGone, secondGone := t0.Add(every-grace-time.Nanosecond), t0.Add(every-grace)
		first := Record{RuntimeID: fmt.Sprintf("session-first-%d", trial), SessionID: fmt.Sprintf("first-%d", trial),
			EnrollmentID: fmt.Sprintf("enr-first-%d", trial), Key: fmt.Sprintf("key-first-%d", trial), GoneAt: &firstGone}
		second := Record{RuntimeID: fmt.Sprintf("session-second-%d", trial), SessionID: fmt.Sprintf("second-%d", trial),
			EnrollmentID: fmt.Sprintf("enr-second-%d", trial), Key: fmt.Sprintf("key-second-%d", trial), GoneAt: &secondGone}
		r.srv.Registry.KeepDormant(first)
		r.srv.Registry.KeepDormant(second)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.srv.Registry.saveMu.Lock()
		release := sync.OnceFunc(r.srv.Registry.saveMu.Unlock)
		defer release()
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.srv.SweepLoop(ctx, every)
		}()
		fireArmedAt(t, fake, t0.Add(every), "the sweep loop's first tick, an interval after it started")
		// The broker's DELETE for the first record says the first sweep has read its cutoff, so the
		// clock moved now leaves the second record to the next tick.
		waitFor(t, func() bool { return slices.Contains(r.revokes(t), first.EnrollmentID) })
		fake.Set(t0.Add(2 * every))
		cancel()
		release()
		testwait.Receive(t, "the stopped sweep loop to return", done)
		r.srv.waitRevokes(t)
		kept, ok := r.srv.Registry.Dormant(second.SessionID)
		swept = !ok || kept.Key != second.Key || kept.EnrollmentID != second.EnrollmentID
		lost = !slices.Contains(r.revokes(t), second.EnrollmentID) && !dormantNames(r.srv.Registry, second.SessionID, second.EnrollmentID)
		// The next trial starts with neither record of this one left.
		r.srv.SweepDormant(context.Background())
		r.srv.waitRevokes(t)
		return swept, lost
	}
	swept, lost := 0, 0
	for trial := range trials {
		s, l := stoppedTrial(trial)
		if s {
			swept++
		}
		if l {
			lost++
		}
	}
	if swept > 0 || lost > 0 {
		t.Errorf("of %d sweep loops stopped while their next tick was due, %d took a record past its grace after the stop, and %d lost its enrollment: the broker had no DELETE for it, and no dormant record names it", trials, swept, lost)
	}
}

// TestASweptRecordIsKeptUntilItsRevokeSucceeds: the sweep forgets a record only once the broker
// has taken the revoke of every enrollment it names. A revoke that gives up, the broker refusing
// all three tries or the helper stopping under it, leaves the record in the dormant set and in the
// records file, naming the enrollment and without its key, and the next sweep revokes the
// enrollment and forgets the record.
func TestASweptRecordIsKeptUntilItsRevokeSucceeds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		fail func(t *testing.T, r *rig, fake *clocktest.Fake)
	}{
		{"the broker refuses every try", func(t *testing.T, r *rig, fake *clocktest.Fake) {
			refuseEveryRevoke(r)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			sweepWhileRevokesFail(t, ctx, r, fake)
			r.fake.mu.Lock()
			r.fake.revokeFailFirst = 0
			r.fake.mu.Unlock()
		}},
		{"the helper stops under it", func(t *testing.T, r *rig, _ *clocktest.Fake) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			r.srv.SweepDormant(ctx)
			r.srv.waitRevokes(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, state := expiredDormantRig(t, nil)
			row.fail(t, r, fake)
			if got := r.revokes(t); len(got) != 0 {
				t.Fatalf("the broker took a revoke that was to fail: %v", got)
			}
			rec, kept := r.srv.Registry.Dormant(testSessionID)
			if !kept || rec.EnrollmentID != "enr-before" || rec.Key != "" {
				t.Fatalf("the record whose revoke failed: %+v (kept %v); want it kept, naming enr-before, without its key", rec, kept)
			}
			recs, err := LoadRecords(state)
			if err != nil {
				t.Fatal(err)
			}
			if len(recs) != 1 || recs[0].EnrollmentID != "enr-before" || recs[0].Key != "" {
				t.Fatalf("the records file after the failed revoke: %+v; want the record, naming enr-before, without its key", recs)
			}

			r.srv.SweepDormant(context.Background())
			r.srv.waitRevokes(t)
			if got := r.revokes(t); !slices.Equal(got, []string{"enr-before"}) {
				t.Fatalf("the next sweep revoked %v, want [enr-before]", got)
			}
			if _, kept := r.srv.Registry.Dormant(testSessionID); kept {
				t.Fatal("the record is still kept once its revoke succeeded")
			}
			if recs, err = LoadRecords(state); err != nil {
				t.Fatal(err)
			}
			if len(recs) != 0 {
				t.Fatalf("the record is still on disk once its revoke succeeded: %+v", recs)
			}
		})
	}
}

// TestASessionBackAfterItsRecordWasSweptRevokesTheOldEnrollment: once the sweep has taken a
// record, the identity it kept has ended. The session coming back under its name while the
// sweep's revoke has not succeeded gets a fresh identity, and revokes the enrollment the record
// still names before it enrols.
func TestASessionBackAfterItsRecordWasSweptRevokesTheOldEnrollment(t *testing.T) {
	t.Parallel()
	r, _, _ := expiredDormantRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.srv.SweepDormant(ctx)
	r.srv.waitRevokes(t)

	id := testSessionID
	resp := r.call(t, Request{Op: "register", WaitSeconds: 10, SessionID: &id})
	if !resp.OK || resp.State != "enrolled" || resp.EnrollmentID == "" || resp.EnrollmentID == "enr-before" {
		t.Fatalf("the session coming back must enrol afresh: %+v", resp)
	}
	if got := r.revokes(t); !slices.Contains(got, "enr-before") {
		t.Fatalf("the session enrolled afresh and nothing revoked the enrollment its swept record named: %v", got)
	}
	if _, kept := r.srv.Registry.Dormant(testSessionID); kept {
		t.Fatal("the session took its swept record, and the record is still kept")
	}
}

// refuseEveryRevoke has r's broker answer every revoke 503 from now on.
func refuseEveryRevoke(r *rig) {
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	r.fake.revokeFailFirst = failAlways
}

// sweepWhileRevokesFail runs one sweep under ctx while r's broker refuses every revoke, firing
// the bounded revoke's two retries on the server's clock, 2 s after each failed try, and returns
// once the sweep's revokes have returned.
func sweepWhileRevokesFail(t *testing.T, ctx context.Context, r *rig, fake *clocktest.Fake) {
	t.Helper()
	r.srv.SweepDormant(ctx)
	fireArmedAt(t, fake, fake.Now().Add(2*time.Second), "the revoke's second try")
	fireArmedAt(t, fake, fake.Now().Add(2*time.Second), "the revoke's third try")
	r.srv.waitRevokes(t)
}

// revokesInFlight is how many revokes s has fired off that have not returned.
func revokesInFlight(s *Server) int {
	s.revokesMu.Lock()
	defer s.revokesMu.Unlock()
	return s.revokesInFlight
}

// TestAKeptRecordIsRetriedWithOneQuietTryASweep: a record whose revokes failed at the sweep that
// took it stays until a revoke succeeds, however long that takes, since a revoke of an enrollment
// that has ended since still answers as done. Each later sweep retries it with one try of each
// enrollment it names, writes no line, and writes no records file, since the retry changes nothing
// the file holds: the take already said that the session did not come back, and that its revoke
// failed and each sweep tries again. The retry that succeeds says so once, which ends that run of
// failures as the broker's sweeper ends one, and forgets the record.
func TestAKeptRecordIsRetriedWithOneQuietTryASweep(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	r, fake, state := expiredDormantRig(t, slog.New(slog.NewTextHandler(&logs, nil)))
	refuseEveryRevoke(r)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sweepWhileRevokesFail(t, ctx, r, fake)
	taken := logs.String()
	r.fake.mu.Lock()
	attempts := r.fake.revokeAttempts
	r.fake.mu.Unlock()
	// Save writes a new file and renames it into place, so a write shows as another file.
	before, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}

	// A day on, past any lease the broker gives.
	fake.Set(fake.Now().Add(24 * time.Hour))
	r.srv.SweepDormant(ctx)
	secondTry := fake.Now().Add(2 * time.Second)
	outcome := testwait.Until(t, "the retry to return, or to arm a second try", func() (string, bool) {
		switch {
		case revokesInFlight(r.srv) == 0:
			return "returned", true
		case slices.ContainsFunc(fake.Armed(), secondTry.Equal):
			return "armed a second try", true
		}
		return "", false
	})
	if outcome != "returned" {
		t.Fatalf("the retry %s; a kept record gets one try a sweep", outcome)
	}
	if !dormantNames(r.srv.Registry, testSessionID, "enr-before") {
		t.Fatal("the record whose revokes keep failing must stay kept")
	}
	after, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the retry wrote the records file, though it changed nothing the file holds")
	}
	r.fake.mu.Lock()
	retried := r.fake.revokeAttempts - attempts
	r.fake.mu.Unlock()
	if retried != 1 {
		t.Fatalf("the retry sent %d revokes, want 1: one try of the one enrollment the record names", retried)
	}
	if n := strings.Count(taken, "a session did not come back; ending its enrollment"); n != 1 {
		t.Fatalf("the take said %d times that its session did not come back, want once:\n%s", n, taken)
	}
	if n := strings.Count(taken, "revoke failed; the next dormant sweep tries again"); n != 1 {
		t.Fatalf("the take said %d times that its revoke failed, want once:\n%s", n, taken)
	}
	retry := strings.TrimPrefix(logs.String(), taken)
	if strings.Contains(retry, "did not come back") || strings.Contains(retry, "revoke failed") {
		t.Fatalf("the retry logged again:\n%s", retry)
	}

	r.fake.mu.Lock()
	r.fake.revokeFailFirst = 0
	r.fake.mu.Unlock()
	r.srv.SweepDormant(ctx)
	r.srv.waitRevokes(t)
	if _, kept := r.srv.Registry.Dormant(testSessionID); kept {
		t.Fatal("the record is still kept once a retry revoked its enrollment")
	}
	if n := strings.Count(logs.String(), "a dormant sweep's retry revoked an enrollment"); n != 1 {
		t.Fatalf("the retry that revoked the enrollment said so %d times, want once:\n%s", n, logs.String())
	}
}

// TestASweepFiresNoRevokeOfARecordWhoseRevokesAreRunning: a record has one revoke goroutine at a
// time. A sweep that comes while the broker still holds the last sweep's DELETE of the record's
// enrollment fires no second one, so a broker that hangs gets no pile of revokes, one a minute.
func TestASweepFiresNoRevokeOfARecordWhoseRevokesAreRunning(t *testing.T) {
	t.Parallel()
	r, _, _ := expiredDormantRig(t, nil)
	gate := make(chan struct{})
	r.fake.mu.Lock()
	r.fake.revokeGate = gate
	r.fake.mu.Unlock()
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.srv.SweepDormant(ctx)
	r.srv.SweepDormant(ctx)
	if n := revokesInFlight(r.srv); n != 1 {
		t.Fatalf("two sweeps of one record left %d revokes in flight, want 1", n)
	}
	release()
	r.srv.waitRevokes(t)
	if _, kept := r.srv.Registry.Dormant(testSessionID); kept {
		t.Fatal("the record is still kept once its revoke succeeded")
	}
}
