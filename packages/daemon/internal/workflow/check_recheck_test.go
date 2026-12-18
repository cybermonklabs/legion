package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The review's interleaving, using unseen run 74 to owe the in-flight recheck and run 75
// arriving during it. Completion deletes only the row actually read, as the executor does.
func TestAppRecheckKeepsAConcurrentStartOwed(t *testing.T) {
	t.Parallel()
	for _, concurrent := range []bool{false, true} {
		name := "start after prior read finished control"
		if concurrent {
			name = "start during recheck"
		}
		t.Run(name, func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
			since := armedSeed(t, pool)
			missing := intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since, Required: []string{"build"}, Missing: []intake.MissingCheck{{Context: "build", App: 99, Runs: []int64{73}}}}
			applyRefusingNothing(t, pool, readsAfter(15*time.Minute), missing)
			applyRefusingNothing(t, pool, readsAfter(16*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 74, "queued", "", 16*time.Minute)}))
			var oldRow int64
			if err := pool.QueryRow(t.Context(), `select id from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&oldRow); err != nil {
				t.Fatal(err)
			}
			recheck := missing
			recheck.Recheck = true
			recheck.Missing = []intake.MissingCheck{{Context: "build", App: 99, Runs: []int64{73, 74}}}
			started := progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 75, "queued", "", 17*time.Minute)})
			if concurrent {
				applyRefusingNothing(t, pool, readsAfter(17*time.Minute), started)
			}
			applyRefusingNothing(t, pool, readsAfter(18*time.Minute), recheck)
			if _, err := pool.Exec(t.Context(), `delete from outbox where id=$1`, oldRow); err != nil {
				t.Fatal(err)
			}
			if !concurrent {
				applyRefusingNothing(t, pool, readsAfter(19*time.Minute), started)
			}
			if len(checkRechecks(t, pool)) != 1 {
				t.Fatalf("new run 75 unseen by the completed read owes %d rechecks, want one", len(checkRechecks(t, pool)))
			}
			if held := recordedPR(t, pool, "LEGION-208").StallNotices; len(held) != 1 {
				t.Fatalf("App-less progress falsely resolved missing debt: %+v", held)
			}
			// A fresh engine and persisted row retain the obligation; the read that sees App 99 resolves it.
			applyRefusingNothing(t, pool, readsAfter(20*time.Minute), intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since, Recheck: true, Required: []string{"build"}, Checks: []intake.ProgressCheck{checkRun("build", 75, "queued", "", 17*time.Minute)}})
			if held := recordedPR(t, pool, "LEGION-208").StallNotices; len(held) != 0 {
				t.Fatalf("authoritative start did not resolve debt: %+v", held)
			}
		})
	}
}

func TestUnchangedWrongAppRunDoesNotOweAnotherRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	since := armedSeed(t, pool)
	wrong := checkRun("build", 73, "queued", "", time.Minute)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{wrong}))
	missing := intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since, Required: []string{"build"}, Missing: []intake.MissingCheck{{Context: "build", App: 99, Runs: []int64{73}}}}
	applyRefusingNothing(t, pool, readsAfter(15*time.Minute), missing)
	if got := len(checkRechecks(t, pool)); got != 0 {
		t.Fatalf("initial authoritative wrong-App evidence owes %d unnecessary rechecks", got)
	}
	for i := range 3 {
		if i == 2 {
			wrong = checkRun("build", 73, "completed", "success", 18*time.Minute)
		}
		applyRefusingNothing(t, pool, readsAfter(time.Duration(16+i)*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{wrong, checkRun("unrelated", int64(74+i), "queued", "", time.Duration(16+i)*time.Minute)}))
		if got := len(checkRechecks(t, pool)); got != 0 {
			t.Fatalf("known wrong-App run plus changed sibling owes %d full reads", got)
		}
	}
}

// A successful but lagging list must not consume the read owed by a run it still omits.
func TestReview3RecheckWithoutItsTriggerRun(t *testing.T) {
	t.Parallel()
	for _, seenByRead := range []bool{true, false} {
		name := "read-sees-trigger-run-control"
		if !seenByRead {
			name = "read-misses-trigger-run"
		}
		t.Run(name, func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
			since := armedSeed(t, pool)
			missing := intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since,
				Required: []string{"build"}, Missing: []intake.MissingCheck{{Context: "build", App: 99, Runs: []int64{73}}}}
			applyRefusingNothing(t, pool, readsAfter(15*time.Minute), missing)
			applyRefusingNothing(t, pool, readsAfter(16*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 74, "queued", "", 16*time.Minute)}))
			var oldRow int64
			if err := pool.QueryRow(t.Context(), `select id from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&oldRow); err != nil {
				t.Fatal(err)
			}
			recheck := missing
			recheck.Recheck = true
			// The executor identifies the row it will finish and supplies its ordinary retry time.
			recheck.RowID = oldRow
			recheck.RetryAt = firstConflictRead.Add(17*time.Minute + 30*time.Second)
			if seenByRead {
				recheck.Missing = nil
				recheck.Checks = []intake.ProgressCheck{checkRun("build", 74, "queued", "", 16*time.Minute)}
			}
			applyRefusingNothing(t, pool, readsAfter(17*time.Minute), recheck)
			if _, err := pool.Exec(t.Context(), `delete from outbox where id=$1`, oldRow); err != nil {
				t.Fatal(err)
			}
			debt := recordedPR(t, pool, "LEGION-208").StallNotices
			if seenByRead {
				if len(debt) != 0 {
					t.Fatalf("authoritative start did not resolve: %+v", debt)
				}
				if got := len(checkRechecks(t, pool)); got != 0 {
					t.Fatalf("resolved run still owes %d rechecks", got)
				}
				return
			}
			if len(debt) == 0 {
				t.Fatal("App-less observation falsely cleared missing debt")
			}
			if got := len(checkRechecks(t, pool)); got != 1 {
				t.Fatalf("read omitted its trigger run 74; missing debt has %d durable rechecks, want one", got)
			}
			var next time.Time
			var basis string
			if err := pool.QueryRow(t.Context(), `select next_at, payload->>'basis' from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&next, &basis); err != nil {
				t.Fatal(err)
			}
			if !next.Equal(recheck.RetryAt) || basis != "build:74" {
				t.Fatalf("successor at %s on basis %q, want %s on build:74", next, basis, recheck.RetryAt)
			}
		})
	}
}
