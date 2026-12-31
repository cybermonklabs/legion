//go:build linux

package helper

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session that ends while the broker refuses the enrollment its record kept makes no enroll
// call: each enroll attempt, not only each pass of the loop, first checks that the session is
// still live. An enrollment made for a session that has ended stays live at the broker until its
// lease ends, and a session that comes back under its name with a new key gets ALREADY_ENROLLED
// until then.
func TestAnEnrollAttemptAsksNothingForASessionThatHasEnded(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	gate, release := testGate(t)
	f.renewGate = gate
	f.refuseRenewNext = 1
	srv := refusingServer(t, f)
	sess, err := newSession(os.Getpid(), 1, SessionRuntimeID(testSessionID), testSessionID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess.inherit("enr-kept")
	srv.Registry.Add(sess)

	_, done := startEnrollLoop(t, srv, sess)
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.renewAttempts >= 1
	})
	if !srv.Registry.Remove(sess) {
		t.Fatal("retire the session")
	}
	release()

	testwait.Receive(t, "the enroll loop of the retired session to return", done)
	f.mu.Lock()
	n := f.enrollArrivals
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("the broker received %d enroll calls for a session that ended while its kept enrollment was refused; want none", n)
	}
}

// Registry.ClaimName names a session and gives it the enrollment it must revoke before it enrolls
// under that name in one critical section (Session.rename), so no reader of the session's
// identity sees the new name without that enrollment. An enroll attempt tells a rename by the
// generation alone: one that read the new name with nothing to revoke would enroll it while the
// old enrollment of that name is still live, and the broker would answer ALREADY_ENROLLED.
func TestANameAndTheEnrollmentItMustRevokeFirstArriveTogether(t *testing.T) {
	t.Parallel()
	r := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
	readers := max(1, runtime.GOMAXPROCS(0)-1)
	for i := range 300 {
		pid := 100000 + i
		sess, err := newSession(pid, 1, fmt.Sprintf("testhost:%d:1", pid), "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Add(sess)
		name := fmt.Sprintf("%s-%d", testSessionID, i)
		var stop atomic.Bool
		var started, ended sync.WaitGroup
		seen := make(chan identity, readers)
		started.Add(readers)
		for range readers {
			ended.Go(func() {
				started.Done()
				for !stop.Load() {
					if cur := sess.identity(); cur.Generation != 0 && cur.LapsedID == "" {
						seen <- cur
						return
					}
				}
			})
		}
		started.Wait()
		got := r.ClaimName(sess, name, func(Record, bool) reclaimed {
			return reclaimed{RuntimeID: SessionRuntimeID(name), Revoke: []string{"enr-blocking"}, Blocking: true}
		})
		stop.Store(true)
		ended.Wait()
		if !got.Named {
			t.Fatalf("ClaimName of session %d: %+v; want it named", i, got)
		}
		select {
		case cur := <-seen:
			t.Fatalf("a reader saw the session named %q (generation %d) with no enrollment to revoke first, on claim %d; want the name and the enrollment it must revoke first to arrive together",
				cur.SessionID, cur.Generation, i)
		default:
		}
	}
}

// A session named while its enroll call runs (Registry.ClaimName), whose new name holds an
// enrollment that must be revoked before the session enrolls under it, starts again under its new
// name once the call fails: it logs once that it was named while it was enrolling, revokes that
// enrollment, and then enrolls under its new name, and no call hits the live enrollment.
func TestASessionNamedWhileItsEnrollCallRunsRevokesWhatItsNameHeldFirst(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	seedEnrollment(f, "enr-blocking", "tp-blocking", SessionRuntimeID(testSessionID))
	f.failFirst = 1
	gate, release := testGate(t)
	f.enrollGate = gate
	srv := refusingServer(t, f)
	var logs logtest.Buffer
	srv.Log = slog.New(slog.NewTextHandler(&logs, nil))
	sess, err := newSession(os.Getpid(), 1, "testhost:1:1", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Registry.Add(sess)

	startEnrollLoop(t, srv, sess)
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.enrollArrivals >= 1
	})
	got := srv.Registry.ClaimName(sess, testSessionID, func(Record, bool) reclaimed {
		return reclaimed{RuntimeID: SessionRuntimeID(testSessionID), Revoke: []string{"enr-blocking"}, Blocking: true}
	})
	if !got.Named || len(got.Orphans) != 0 {
		t.Fatalf("ClaimName of the enrolling session: %+v; want it named, with enr-blocking to revoke first", got)
	}
	release()

	testwait.Until(t, "the session to enroll under its new name", func() (string, bool) {
		st := sess.snapshot()
		return fmt.Sprintf("the session reads %+v", st), st.State == "enrolled"
	})
	if got := sess.RuntimeID(); got != SessionRuntimeID(testSessionID) {
		t.Fatalf("the session enrolled under %q, want its new name's runtime id", got)
	}
	f.mu.Lock()
	conflicts := f.conflicts
	f.mu.Unlock()
	if conflicts != 0 {
		t.Fatalf("the enroll calls hit the live enrollment of the new name %d times; want none, the loop revoking it first", conflicts)
	}
	if _, deletes, _ := f.snapshot(); !slices.Contains(deletes, "enr-blocking") {
		t.Fatalf("the enrollment the new name held was never revoked (revokes %v)", deletes)
	}
	if named := logs.Lines("named while it was enrolling"); strings.Count(named, "\n") != 1 || logs.Lines("named after the broker refused") != "" {
		t.Fatalf("the loop logged:\n%s\nwant one line saying the session was named while it was enrolling, and none saying the broker refused it", logs.String())
	}
}

// A session with no name yet asks the broker once more if it is named (awaitRename). So where
// the broker refuses it as a restricted member's, the line the helper logs says that the helper
// asks again only if the session is named, and only the refusal under its name says that the
// helper asks no more.
func TestARefusedSessionWithNoNameSaysTheHelperAsksAgainOnceNamed(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	f.enrollRestricted = true
	srv := refusingServer(t, f)
	var logs logtest.Buffer
	srv.Log = slog.New(slog.NewTextHandler(&logs, nil))
	sess, err := newSession(os.Getpid(), 1, "testhost:1:1", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.Registry.Add(sess)

	startEnrollLoop(t, srv, sess)
	refusals := func() string { return logs.Lines("session cannot enroll") }
	testwait.Until(t, "the refusal of the session with no name to be logged", func() (string, bool) {
		return logs.String(), strings.Count(refusals(), "\n") >= 1
	})
	if got := srv.Registry.ClaimName(sess, testSessionID, func(Record, bool) reclaimed {
		return reclaimed{RuntimeID: SessionRuntimeID(testSessionID)}
	}); !got.Named {
		t.Fatalf("ClaimName of the refused session: %+v; want it named", got)
	}
	testwait.Until(t, "the refusal of the session under its new name to be logged", func() (string, bool) {
		return logs.String(), strings.Count(refusals(), "\n") >= 2
	})

	lines := strings.SplitAfter(refusals(), "\n")
	if len(lines) != 3 || lines[2] != "" ||
		!strings.Contains(lines[0], "asks again only if this session is named") || strings.Contains(lines[0], "asks no more") ||
		!strings.Contains(lines[1], "asks no more for this session") || !strings.Contains(lines[1], testSessionID) {
		t.Fatalf("the refusals logged:\n%s\nwant two: the first, with no name, saying the helper asks again only if the session is named, and the second, under %s, saying it asks no more", refusals(), testSessionID)
	}
}
