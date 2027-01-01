//go:build linux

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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const testSessionID = "11111111-2222-4333-8444-555555555555"

func seedEnrollment(f *fakeBroker, id, thumbprint, runtimeID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enrolled[id], f.byTP[thumbprint], f.runtimeIDToID[runtimeID] = thumbprint, id, id
	f.leaseExpiry[id] = time.Now().Add(15 * time.Minute)
}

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

func TestARebootGivesTheResumedSessionItsIdentityBack(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	gone := sleeper(t)
	gonePID := gone.Process.Pid
	_ = gone.Process.Kill()
	_, _ = gone.Process.Wait()
	key := recordNamed(t, state, gonePID, 1, testSessionID, "enr-before")

	r := startRig(t, state)
	seedEnrollment(r.fake, "enr-before", thumbprintOf(t, key), SessionRuntimeID(testSessionID))
	if _, ok := r.srv.Registry.Dormant(testSessionID); !ok {
		t.Fatal("a named session whose process is gone must be parked, not revoked")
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
		t.Fatal("the record must be parked first")
	}
	r.srv.SweepDormant(context.Background())
	if got := r.revokes(t); len(got) != 0 {
		t.Fatalf("a session inside its grace was revoked: %v", got)
	}

	r.srv.SetDormantGrace(time.Nanosecond)
	r.srv.SweepDormant(context.Background())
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

func TestASecondProcessMayNotTakeALiveSessionsIdentity(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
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

// A name the helper refuses to give a session is quoted in its refusal, which agent-secrets
// register prints as it came: a name with a newline in it prints on one line that shows the
// newline, and writes no line of its own.
func TestARefusedSessionNamePrintsQuoted(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	forged := testSessionID + "\nagent-secrets register: enrolled"
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	if first := r.call(t, Request{Op: "register", SessionID: &forged}); !first.OK {
		t.Fatalf("register: %+v", first)
	}
	other := testSessionID
	renamed := r.call(t, Request{Op: "register", SessionID: &other})
	second := sleeper(t)
	r.callerPID.Store(int64(second.Process.Pid))
	held := r.call(t, Request{Op: "register", SessionID: &forged})
	r.callerPID.Store(0)
	for _, row := range []struct {
		name string
		resp Response
		want string
	}{
		{"renaming the session", renamed, fmt.Sprintf("this process is in session %q, which cannot become session %q", forged, other)},
		{"a second process taking the name", held, fmt.Sprintf("session %q is already registered as pid %d; a second process may not take its broker identity", forged, child.Process.Pid)},
	} {
		if row.resp.OK || row.resp.Code != CodeBadRequest || row.resp.Error != row.want {
			t.Errorf("%s: %+v; want BAD_REQUEST %q", row.name, row.resp, row.want)
		}
	}
}

func TestASessionNamedAfterItStartedEnrolsUnderThatName(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	first := r.call(t, Request{Op: "register", WaitSeconds: 10})
	if !first.OK || first.EnrollmentID == "" {
		t.Fatalf("register: %+v", first)
	}
	id := testSessionID
	named := r.call(t, Request{Op: "register", SessionID: &id})
	if !named.OK || named.RuntimeID != SessionRuntimeID(testSessionID) {
		t.Fatalf("naming the session: %+v", named)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if sess == nil || sess.SessionID() != testSessionID {
		t.Fatalf("the session did not take its name: %+v", sess)
	}
	waitFor(t, func() bool { return slices.Contains(r.revokes(t), first.EnrollmentID) })
	waitFor(t, func() bool {
		cur := sess.identity().EnrollmentID
		return cur != "" && cur != first.EnrollmentID
	})
	otherID := "99999999-2222-4333-8444-555555555555"
	if resp := r.call(t, Request{Op: "register", SessionID: &otherID}); resp.OK || resp.Code != CodeBadRequest {
		t.Fatalf("renaming a named session: %+v, want BAD_REQUEST", resp)
	}
}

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
	waitFor(t, func() bool { return len(r.revokes(t)) > 0 })
	if got := r.revokes(t); !slices.Contains(got, resp.EnrollmentID) {
		t.Fatalf("the sweep revoked %v, want %s among them", got, resp.EnrollmentID)
	}
}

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

func tenDaysBehind() time.Time { return time.Now().Add(-10 * 24 * time.Hour).Round(0) }

func dormantRig(t *testing.T, state string, start time.Time) (*rig, *clocktest.Fake) {
	t.Helper()
	return dormantRigLogging(t, state, start, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

func dormantRigLogging(t *testing.T, state string, start time.Time, log *slog.Logger) (*rig, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(start)
	r := newLoggedRig(t, state, log, func(s *Server) { s.Clock = fake })
	r.login(t)
	return r, fake
}

func requireTheGraceRunsOnTheServersClock(t *testing.T, r *rig, fake *clocktest.Fake, state string, goneAt time.Time, enrollmentID string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if rec, ok := r.srv.Registry.Dormant(testSessionID); !ok || rec.GoneAt == nil || !rec.GoneAt.Equal(goneAt) {
		t.Fatalf("the parked record: %+v (held %v); want it gone at %s, the server's clock when it was parked", rec, ok, goneAt)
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

func TestDormantSweepLoopRunsOnTheServersClock(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	start := tenDaysBehind()
	goneAt := start.Add(-time.Hour)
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

func expiredDormantRig(t *testing.T, log *slog.Logger) (*rig, *clocktest.Fake, string) {
	t.Helper()
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	state := filepath.Join(t.TempDir(), "sessions.json")
	start := tenDaysBehind()
	goneAt := start.Add(-time.Hour)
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

func dormantNames(reg *Registry, sessionID, id string) bool {
	rec, ok := reg.Dormant(sessionID)
	return ok && slices.Contains(rec.enrollments(), id)
}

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
		firstGone, secondGone := t0.Add(every-grace-time.Nanosecond), t0.Add(every-grace)
		first := Record{RuntimeID: fmt.Sprintf("session-first-%d", trial), SessionID: fmt.Sprintf("first-%d", trial),
			EnrollmentID: fmt.Sprintf("enr-first-%d", trial), Key: fmt.Sprintf("key-first-%d", trial), GoneAt: &firstGone}
		second := Record{RuntimeID: fmt.Sprintf("session-second-%d", trial), SessionID: fmt.Sprintf("second-%d", trial),
			EnrollmentID: fmt.Sprintf("enr-second-%d", trial), Key: fmt.Sprintf("key-second-%d", trial), GoneAt: &secondGone}
		r.srv.Registry.Park(first)
		r.srv.Registry.Park(second)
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
		waitFor(t, func() bool { return slices.Contains(r.revokes(t), first.EnrollmentID) })
		fake.Set(t0.Add(2 * every))
		cancel()
		release()
		testwait.Receive(t, "the stopped sweep loop to return", done)
		r.srv.waitRevokes(t)
		kept, ok := r.srv.Registry.Dormant(second.SessionID)
		swept = !ok || kept.Key != second.Key || kept.EnrollmentID != second.EnrollmentID
		lost = !slices.Contains(r.revokes(t), second.EnrollmentID) && !dormantNames(r.srv.Registry, second.SessionID, second.EnrollmentID)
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

func refuseEveryRevoke(r *rig) {
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	r.fake.revokeFailFirst = failAlways
}

func sweepWhileRevokesFail(t *testing.T, ctx context.Context, r *rig, fake *clocktest.Fake) {
	t.Helper()
	r.srv.SweepDormant(ctx)
	fireArmedAt(t, fake, fake.Now().Add(2*time.Second), "the revoke's second try")
	fireArmedAt(t, fake, fake.Now().Add(2*time.Second), "the revoke's third try")
	r.srv.waitRevokes(t)
}

func revokesInFlight(s *Server) int {
	s.revokesMu.Lock()
	defer s.revokesMu.Unlock()
	return s.revokesInFlight
}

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
	before, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}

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
