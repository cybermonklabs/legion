// This state table tests how testServerOptions.documentClock holds, runs and drains
// document settlements, and how awaitSettledOn and the shared quiet waits drive it.

package api

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fakeDocumentClockChildEnv = "DISPATCH_FAKE_DOCUMENT_CLOCK_CHILD"

// fakeDocumentClockChildGuard is the child's hang guard, not its verdict. The whole child run,
// including process startup, took 183 ms under -race in a two-CPU gVisor pod. One minute is
// more than 300 times that span and leaves the shared wait's 30 s margin.
const fakeDocumentClockChildGuard = time.Minute

func TestTheFakeDocumentClock(t *testing.T) {
	t.Parallel()
	child := os.Getenv(fakeDocumentClockChildEnv) == "1"
	start := time.Now()
	due := start.Add(docs.DefaultSettle)
	seed := fakeDocumentVersion{Number: 1, Markdown: "before\n"}

	run := func(name string, parallel bool, row func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			if child && !strings.HasPrefix(name, "C7 ") {
				t.Skip("only C7 runs in the child")
			}
			if parallel {
				t.Parallel()
			}
			row(t)
		})
	}
	create := func(t *testing.T, handler http.Handler, fake *clocktest.Fake) string {
		t.Helper()
		issue := createInteractionIssue(t, handler, "CLOCK", "Issue with a spec", "before")
		fake.AwaitArmedAt(t, "the spec's settlement", due)
		return issue.PrimaryArtifactID
	}

	// C1 proves an armed settlement cannot run while the fake stands still.
	run("C1 an unmoved clock leaves the settlement pending", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := newTestServer(t, testServerOptions{documentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		requireFakeDocumentTime(t, fake, start)
		if armed := fake.Armed(); !slices.ContainsFunc(armed, due.Equal) {
			t.Errorf("armed deadlines = %v, want settlement due at %s", armed, due)
		}
	})

	// C2 proves the wait reaches a settlement exactly one production settle delay ahead.
	run("C2 the wait moves to the settlement deadline", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := newTestServer(t, testServerOptions{documentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		state := awaitFakeDocumentSettlement(t, database, artifact, fake)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, state, false, seed)
	})

	// C3 proves an idle clock does not move or make a holding read repeat.
	run("C3 a holding read returns at once without a settlement", true, func(t *testing.T) {
		fake := clocktest.New(start)
		newTestServer(t, testServerOptions{documentClock: fake})
		reads := 0
		value := awaitSettledOn(t, "a holding read on an idle server", func() (int, bool) {
			reads++
			return reads, true
		}, fake)
		if reads != 1 || value != 1 {
			t.Errorf("read %d times and returned %d, want one read returning 1", reads, value)
		}
		requireFakeDocumentTime(t, fake, start)
	})

	// C4 proves two writes before the deadline start one settlement and keep the edit's version.
	run("C4 two writes before the deadline settle once", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, deps := newTestServer(t, testServerOptions{documentClock: fake})
		var starts atomic.Int32
		deps.Docs.(*docs.Service).BeforeSettleStartForTest(func(string) { starts.Add(1) })
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("edit the spec: status=%d body=%s", response.Code, response.Body.String())
		}
		// The edit route snapshots the changed text before it answers. The later settlement
		// deletes the pending row without writing another copy of that version.
		edit := fakeDocumentVersion{Number: 2, Markdown: "after\n"}
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed, edit)
		if got := starts.Load(); got != 0 {
			t.Fatalf("settlement started %d times before the clock moved, want none", got)
		}
		state := awaitFakeDocumentSettlement(t, database, artifact, fake)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, state, false, seed, edit)
		if got := starts.Load(); got != 1 {
			t.Errorf("settlement started %d times for the two writes, want once", got)
		}
	})

	// C5 proves the settled-documents wait drives the fake clock registered on the database.
	run("C5 the settled documents wait moves the registered clock", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := newTestServer(t, testServerOptions{documentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		awaitSettledDocuments(t, database)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), false, seed)
	})

	// C6 proves the quiet wait drives a registered clock even when it does not require every pending row to clear.
	run("C6 the quiet wait moves the clock without requiring settlements", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := newTestServer(t, testServerOptions{documentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		awaitQuietDatabase(t, database, false)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), false, seed)
	})

	// C7 proves a build with both options fails by name, rather than returning or panicking.
	run("C7 the build refuses both clock and settle options", false, func(t *testing.T) {
		if child {
			newTestServer(t, testServerOptions{documentClock: clocktest.New(start), settle: time.Second})
			t.Fatal("the server build returned despite both options being set")
		}
		began := time.Now()
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], fakeDocumentClockChildGuard, "^TestTheFakeDocumentClock$/^C7", fakeDocumentClockChildEnv+"=1")
		t.Logf("C7 child whole run: %v", time.Since(began))
		output := stdout + stderr
		if err == nil || strings.Contains(output, "panic:") {
			t.Fatalf("child should fail without panicking, got %v:\n%s", err, output)
		}
		for _, want := range []string{
			"testServerOptions: settle (1s) and documentClock are both set:",
			"--- FAIL: TestTheFakeDocumentClock/C7",
		} {
			if !strings.Contains(output, want) {
				t.Errorf("child output lacks %q:\n%s", want, output)
			}
		}
	})

	// C8 proves a second wait does not move a settled clock or leave another deadline in reach.
	run("C8 another wait leaves the settled clock still", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := newTestServer(t, testServerOptions{documentClock: fake})
		artifact := create(t, handler, fake)
		state := awaitFakeDocumentSettlement(t, database, artifact, fake)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, state, false, seed)
		now := fake.Now()
		awaitSettledOn(t, "the settled clock to have no deadline in reach", func() (bool, bool) { return true, true }, fake)
		requireFakeDocumentTime(t, fake, now)
		for _, at := range fake.Armed() {
			if ahead := at.Sub(now); ahead <= documentSettleReach {
				t.Errorf("deadline %s is %v ahead, want none within %v", at, ahead, documentSettleReach)
			}
		}
	})

	// C9 proves cleanup returns without moving the clock and either settles the spec or leaves it owed.
	run("C9 shutdown finishes with the clock held still", false, func(t *testing.T) {
		database := storetest.Open(t)
		fake := clocktest.New(start)
		var artifact string
		if !t.Run("server and its cleanups", func(t *testing.T) {
			handler, _, _ := newTestServer(t, testServerOptions{store: database, documentClock: fake})
			artifact = create(t, handler, fake)
			requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		}) {
			t.Fatal("the inner server test and its cleanups did not pass")
		}
		requireFakeDocumentTime(t, fake, start)
		// Settling unchanged text and leaving its settlement owed both preserve version 1.
		state := readFakeDocumentState(t, database, artifact)
		if !slices.Equal(state.Versions, []fakeDocumentVersion{seed}) {
			t.Errorf("after shutdown: %+v, want only the seeded version whether or not settlement is pending", state)
		}
	})
}

func TestTheSettleWaitNeverMovesAHeldClockBack(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	const delay = 20 * time.Millisecond
	var fired atomic.Bool
	fake.AfterFunc(delay, func() { fired.Store(true) })
	deadline := fake.Armed()[0]

	// Let the timer become overdue by more than the wait's polling interval so the next
	// read does not hide a move back to the deadline.
	testwait.Until(t, "the held clock to pass the armed deadline by another timer delay", func() (time.Time, bool) {
		now := fake.Now()
		return now, now.After(deadline.Add(delay))
	})
	before := fake.Now()
	awaitSettledOn(t, "the overdue timer to fire", func() (bool, bool) { return true, true }, fake)

	if !fired.Load() {
		t.Error("the overdue timer did not fire")
	}
	if after := fake.Now(); after.Before(before) {
		t.Errorf("held clock moved back from %s to %s (%v)", before, after, before.Sub(after))
	}
}

// TestTheSettleWaitNeverSetsAHeldClockBehindWhatItsTimerSaw: a Held fake's Now runs on with the
// wall clock while a timer's function runs, as a settlement's render and write take wall time. Once
// the wait has fired that timer, the fake reads no earlier than the moment the function saw, for a
// deadline still ahead and for one already passed: a stamp the settlement took is never later than
// the document service's clock after the wait.
func TestTheSettleWaitNeverSetsAHeldClockBehindWhatItsTimerSaw(t *testing.T) {
	t.Parallel()
	const delay = 20 * time.Millisecond
	for _, overdue := range []bool{false, true} {
		name := "a deadline ahead"
		if overdue {
			name = "a deadline passed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.Held()
			seen := make(chan time.Time, 1)
			fake.AfterFunc(delay, func() {
				testwait.Span(t, 50*time.Millisecond, "the timer's function takes wall time as a settlement's render and write do, and no event marks how long that work runs")
				seen <- fake.Now()
			})
			if overdue {
				deadline := fake.Armed()[0]
				testwait.Until(t, "the held clock to pass the armed deadline", func() (time.Time, bool) {
					now := fake.Now()
					return now, now.After(deadline.Add(delay))
				})
			}
			awaitSettledOn(t, "the timer to fire", func() (bool, bool) { return true, true }, fake)
			inside := testwait.Receive(t, "the timer's function to report the moment it saw", seen)
			if after := fake.Now(); after.Before(inside) {
				t.Errorf("after the wait the held clock reads %s, %v behind the %s its timer's function saw",
					after.Format(time.RFC3339Nano), inside.Sub(after), inside.Format(time.RFC3339Nano))
			}
		})
	}
}

type fakeDocumentVersion struct {
	Number   int
	Markdown string
}

type fakeDocumentState struct {
	Pending  bool
	Versions []fakeDocumentVersion
}

// readFakeDocumentState reads the pending row and the spec's versions at the same database snapshot.
func readFakeDocumentState(t *testing.T, database *store.Store, artifact string) fakeDocumentState {
	t.Helper()
	var state fakeDocumentState
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from doc_settlements_pending where artifact_id = $1),
		       coalesce(jsonb_agg(jsonb_build_object('Number', number, 'Markdown', markdown) order by number), '[]')
		from artifact_versions where artifact_id = $1
	`, artifact).Scan(&state.Pending, &state.Versions); err != nil {
		t.Fatalf("read pending settlement and versions of spec %s: %v", artifact, err)
	}
	return state
}

func requireFakeDocumentState(t *testing.T, got fakeDocumentState, pending bool, versions ...fakeDocumentVersion) {
	t.Helper()
	if got.Pending != pending || !slices.Equal(got.Versions, versions) {
		t.Fatalf("spec state = %+v, want pending=%t and versions %+v", got, pending, versions)
	}
}

func requireFakeDocumentTime(t *testing.T, fake *clocktest.Fake, want time.Time) {
	t.Helper()
	if now := fake.Now(); !now.Equal(want) {
		t.Errorf("document clock = %s, want %s", now, want)
	}
}

func awaitFakeDocumentSettlement(t *testing.T, database *store.Store, artifact string, fake *clocktest.Fake) fakeDocumentState {
	t.Helper()
	return awaitSettledOn(t, "the spec's pending settlement to clear", func() (fakeDocumentState, bool) {
		state := readFakeDocumentState(t, database, artifact)
		return state, !state.Pending
	}, fake)
}
