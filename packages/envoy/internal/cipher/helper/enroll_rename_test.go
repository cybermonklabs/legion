//go:build linux

package helper

import (
	"context"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
// old enrollment of that name is still live, and the broker would answer ALREADY_ENROLLED. Each
// reader reads the identity once before the claim and then reads until it sees the claim's
// generation, so it sees the change; the first identity it reads at that generation must hold
// both the name and the enrollment to revoke.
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
		before := sess.identity().Generation
		name := fmt.Sprintf("%s-%d", testSessionID, i)
		var readOnce, ended sync.WaitGroup
		var stop atomic.Bool
		split := make(chan identity, readers)
		readOnce.Add(readers)
		for range readers {
			ended.Go(func() {
				cur := sess.identity()
				readOnce.Done()
				for cur.Generation == before {
					if stop.Load() {
						return
					}
					cur = sess.identity()
				}
				if cur.SessionID != name || cur.LapsedID != "enr-blocking" {
					split <- cur
				}
			})
		}
		readOnce.Wait()
		got := r.ClaimName(sess, name, func(Record, bool) reclaimed {
			return reclaimed{RuntimeID: SessionRuntimeID(name), Revoke: []string{"enr-blocking"}, Blocking: true}
		})
		if cur := sess.identity(); !got.Named || len(got.Orphans) != 0 ||
			cur.SessionID != name || cur.Generation != before+1 || cur.LapsedID != "enr-blocking" {
			stop.Store(true)
			ended.Wait()
			t.Fatalf("ClaimName of session %d answered %+v, and the session reads %+v; want it named %q at generation %d, with enr-blocking to revoke first and no enrollment left over",
				i, got, cur, name, before+1)
		}
		ended.Wait()
		select {
		case cur := <-split:
			t.Fatalf("a reader saw the session at generation %d named %q with %q to revoke first, on claim %d; want the name and the enrollment it must revoke first to arrive together",
				cur.Generation, cur.SessionID, cur.LapsedID, i)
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
	requireLastEnrollUnder(t, f, SessionRuntimeID(testSessionID), testSessionID)
	if posts, _, _ := f.snapshot(); len(posts) != 1 {
		t.Fatalf("the broker recorded %d enroll requests past its first answer, want one, under the new name: %v", len(posts), posts)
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

// A session with no name yet asks the broker again if it is named (awaitRename). So where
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

// The line the helper logs for a refusal for good names the identity the broker refused: the one
// the pass asked under, not the one the session has by the time the line is written. A session
// named just after the refusal (here, while the loop saves the records) has its old runtime id and
// no name on that line, and the refusal under its new name follows with the new ones.
func TestARefusalLogsTheIdentityTheBrokerRefused(t *testing.T) {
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

	srv.Registry.saveMu.Lock()
	release := sync.OnceFunc(srv.Registry.saveMu.Unlock)
	loop, _ := startEnrollLoop(t, srv, sess)
	t.Cleanup(release)
	testwait.Until(t, "the enroll loop to save the records once the broker has refused the session", func() (string, bool) {
		trace, live := goroutinetest.Trace(loop)
		return fmt.Sprintf("the session reads %+v; the loop:\n%s", sess.snapshot(), trace),
			live && sess.snapshot().State == "refused" && strings.Contains(trace, "(*Registry).Save(")
	})
	if got := srv.Registry.ClaimName(sess, testSessionID, func(Record, bool) reclaimed {
		return reclaimed{RuntimeID: SessionRuntimeID(testSessionID)}
	}); !got.Named {
		t.Fatalf("ClaimName of the refused session: %+v; want it named", got)
	}
	release()

	refusals := func() string { return logs.Lines("session cannot enroll") }
	testwait.Until(t, "the refusals of the old identity and of the new name to be logged", func() (string, bool) {
		return logs.String(), strings.Count(refusals(), "\n") >= 2
	})
	lines := strings.SplitAfter(refusals(), "\n")
	if !strings.Contains(lines[0], `runtime_id=testhost:1:1 session_id="" `) || strings.Contains(lines[0], testSessionID) ||
		!strings.Contains(lines[1], "session_id="+testSessionID+" ") {
		t.Fatalf("the refusals logged:\n%s\nwant the first under the identity the broker refused, runtime id testhost:1:1 and no name, and the second under %s", refusals(), testSessionID)
	}
}

// A session named for a record that still holds an enrollment to revoke (LapsedEnrollmentID),
// here with no enrollment kept beside it, as when the session retired before its loop revoked it,
// takes that enrollment into its lapsed slot ahead of the one it held before it was named
// (Server.reclaimIdentity). The recorded one can still be live under the runtime id the session
// enrolls under now, so the loop must revoke it before it enrolls, or the broker answers
// ALREADY_ENROLLED. The one the session held was made under another runtime id, so it goes to the
// revoke that runs beside the loop (Server.goRevoke).
func TestTheEnrollmentARecordHadYetToRevokeTakesTheSlotOfTheSessionNamedForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		keyed    bool
		projects []string
	}{
		{"the session takes the record's key", true, nil},
		{"the record has no key", false, nil},
		{"the session names other projects than the record", true, []string{"other-project"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := &Server{Registry: NewRegistry(filepath.Join(t.TempDir(), "sessions.json")), Log: slog.New(slog.DiscardHandler)}
			key, err := proof.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			rec := dormantRecordFor(t, 1000, testSessionID, "", key)
			rec.LapsedEnrollmentID = "enr-recorded"
			if !tc.keyed {
				rec.Key = ""
			}
			if !srv.Registry.Park(rec) {
				t.Fatal("park the record")
			}
			sess, err := newSession(2000, 1, "testhost:2000:1", "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !sess.setEnrolledAt("enr-own", sess.identity().Generation) {
				t.Fatal("enroll the session with no name")
			}
			srv.Registry.Add(sess)

			got := srv.Registry.ClaimName(sess, testSessionID, func(rec Record, kept bool) reclaimed {
				return srv.reclaimIdentity(testSessionID, rec, kept, tc.projects)
			})
			if !got.Named {
				t.Fatalf("ClaimName for the record: %+v; want the session named", got)
			}
			if lapsed := sess.lapsed(); lapsed != "enr-recorded" || !slices.Equal(got.Orphans, []string{"enr-own"}) {
				t.Fatalf("the named session revokes %q before it enrolls and leaves %v to the revoke beside the loop; want enr-recorded first, and enr-own beside the loop", lapsed, got.Orphans)
			}
		})
	}
}

// awaitRename reports false once the session or ctx has ended, even where the session was also
// named: no pass runs for a session that has ended, as Server.retire keeps or revokes what it
// holds, and a pass that ran would revoke what the session holds and log that it starts again
// before it looked whether the session had ended. That holds too for a session that ends while
// the wait reads its identity. For a live session named past the generation it reports true at
// once.
func TestAwaitRenameReportsNoRenameOnceTheSessionOrTheServerHasEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		retire, cancel bool
		want           bool
	}{
		{"a live session", false, false, true},
		{"a session that has ended", true, false, false},
		{"a server that has stopped", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
			sess, err := newSession(os.Getpid(), 1, "testhost:1:1", "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Add(sess)
			before := sess.identity().Generation
			if got := r.ClaimName(sess, testSessionID, func(Record, bool) reclaimed {
				return reclaimed{RuntimeID: SessionRuntimeID(testSessionID)}
			}); !got.Named {
				t.Fatalf("ClaimName: %+v; want the session named", got)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.retire && !r.Remove(sess) {
				t.Fatal("retire the session")
			}
			if tc.cancel {
				cancel()
			}
			if got := awaitRename(ctx, sess, before); got != tc.want {
				t.Fatalf("awaitRename of a session named past generation %d: %t, want %t", before, got, tc.want)
			}
		})
	}

	t.Run("a session that ends while the wait reads its identity", func(t *testing.T) {
		t.Parallel()
		r := NewRegistry(filepath.Join(t.TempDir(), "sessions.json"))
		sess, err := newSession(os.Getpid(), 1, "testhost:1:1", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Add(sess)
		before := sess.identity().Generation
		if got := r.ClaimName(sess, testSessionID, func(Record, bool) reclaimed {
			return reclaimed{RuntimeID: SessionRuntimeID(testSessionID)}
		}); !got.Named {
			t.Fatalf("ClaimName: %+v; want the session named", got)
		}
		sess.mu.Lock()
		unlock := sync.OnceFunc(sess.mu.Unlock)
		t.Cleanup(unlock)
		started := make(chan uint64, 1)
		answered := make(chan bool, 1)
		go func() {
			started <- goroutinetest.ID()
			answered <- awaitRename(context.Background(), sess, before)
		}()
		wait := testwait.Receive(t, "the wait's goroutine to start", started)
		testwait.Until(t, "the wait to block reading the session's identity", func() (string, bool) {
			trace, live := goroutinetest.Trace(wait)
			return trace, live && strings.Contains(trace, "(*Session).identity(")
		})
		if !r.Remove(sess) {
			t.Fatal("retire the session")
		}
		unlock()
		if testwait.Receive(t, "the wait to answer", answered) {
			t.Fatalf("awaitRename of a session named past generation %d that ended while the wait read its identity: true, want false", before)
		}
	})
}

// requireLastEnrollUnder fails t unless the last enroll request f recorded carried runtimeID and
// sessionID: the identity the broker enrolled, which the session's own fields do not show.
func requireLastEnrollUnder(t *testing.T, f *fakeBroker, runtimeID, sessionID string) {
	t.Helper()
	posts, _, _ := f.snapshot()
	if len(posts) == 0 {
		t.Fatal("the broker recorded no enroll request")
	}
	last := posts[len(posts)-1]
	gotRuntime, _ := last["runtime_id"].(string)
	gotSession, _ := last["session_id"].(string)
	if gotRuntime != runtimeID || gotSession != sessionID {
		t.Fatalf("the last enroll request carried runtime_id %q and session_id %q, want %q and %q (requests %v)", gotRuntime, gotSession, runtimeID, sessionID, posts)
	}
}
