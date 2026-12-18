package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// progressOf is Envoy's progress of #42 at head naming checks and statuses.
func progressOf(head string, checks []intake.ProgressCheck, statuses ...intake.ProgressStatus) intake.PullRequestChecksProgress {
	return intake.PullRequestChecksProgress{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, Snapshot: "snapshot", Checks: checks, Statuses: statuses}
}

// checkRun is one check's observation in a progress: run id, GitHub's status and conclusion, and
// observed after the first read.
func checkRun(name string, id int64, status, conclusion string, after time.Duration) intake.ProgressCheck {
	failed := status == "completed" && conclusion == "failure"
	return intake.ProgressCheck{Name: name, ID: id, Status: status, Conclusion: conclusion, ObservedAt: firstConflictRead.Add(after),
		URL: "https://github.com/sjawhar/legion/runs/" + name, Failed: failed}
}

// otherRoleMessages is how many role messages the outbox holds for LEGION-208 that are no stall
// notice: the ordinary reports a settlement writes.
func otherRoleMessages(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and issue = 'LEGION-208' and not payload ? 'stall'`,
		string(record.OutboxKindRoleMessage)).Scan(&n); err != nil {
		t.Fatalf("count the role messages: %v", err)
	}
	return n
}

// rowsOfKind is how many rows of kind the outbox holds.
func rowsOfKind(t *testing.T, pool *pgxpool.Pool, kind record.OutboxKind) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1`, string(kind)).Scan(&n); err != nil {
		t.Fatalf("count the %s rows: %v", kind, err)
	}
	return n
}

// A check that failed while another still runs is told to the phase owner at once, as a held stall
// of that check: no settlement is recorded, no round ends, nobody is woken and the phase stays, so
// a failure beside a check that never finishes is not left untold behind the settlement it waits on.
func TestAFailedCheckBesideARunningOneIsToldWithoutASettlement(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "testing"
		if held {
			name = "held from testing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
			if held {
				holdFrom(t, pool, "LEGION-208", phase.Testing)
			}
			starts := rowsOfKind(t, pool, record.OutboxKindSupervise)
			applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{
				checkRun("lint", 74, "in_progress", "", 0), checkRun("unit", 73, "completed", "failure", time.Minute)}))
			row := onlyStallRow(t, pool)
			if row.Role != treeRoleToken(t, "LEGION-208", claim.RoleTester) || row.Stall.Cause != record.StallChecksFailed ||
				row.Stall.Detail != "unit" || !strings.Contains(row.Body, "unit") || !strings.Contains(row.Body, "failure") {
				t.Fatalf("stall notice = %+v, want the failed unit check told to the tester", row)
			}
			pr := recordedPR(t, pool, "LEGION-208")
			if pr.CheckedHead != "" || len(pr.Failing) != 0 || pr.Run != nil {
				t.Fatalf("after the progress the record checked %q, failing %v, run %+v; want no settlement", pr.CheckedHead, pr.Failing, pr.Run)
			}
			if got := otherRoleMessages(t, pool); got != 0 {
				t.Fatalf("%d ordinary role messages after the progress, want none", got)
			}
			if got := rowsOfKind(t, pool, record.OutboxKindSupervise); got != starts {
				t.Fatalf("supervise rows %d after the progress, want %d: the progress wakes and starts nobody", got, starts)
			}
			want := phase.Testing
			if held {
				want = phase.Held
			}
			if got := issuePhase(t, pool); got != want {
				t.Fatalf("phase after the progress = %s, want %s", got, want)
			}
		})
	}
}

// A newer run of a failed check that has not failed resolves its stall: a rerun starting, and a
// pass. The failure of a later run is a new episode.
func TestANewerRunResolvesAFailedCheck(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", 73, "completed", "failure", time.Minute)}))
	first := onlyStallRow(t, pool)
	// Omission is not repair: a sibling's progress must leave unit's failure deliverable.
	applyRefusingNothing(t, pool, readsAfter(90*time.Second), progressOf(conflictHead, []intake.ProgressCheck{checkRun("lint", 74, "in_progress", "", 90*time.Second)}))
	if !stallStillOwed(t, pool, readsAfter(90*time.Second), first) {
		t.Fatal("a payload omitting unit cancelled its failure")
	}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", 75, "queued", "", 2*time.Minute)}))
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
		t.Fatalf("stalls after a rerun started = %+v, want none", notices)
	}
	if stallStillOwed(t, pool, readsAfter(2*time.Minute), first) {
		t.Fatal("the first run's failure is still owed after its rerun started")
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", 75, "completed", "failure", 3*time.Minute)}))
	// The first episode's row is still queued until the executor's fence ends it undelivered.
	rows := stallRows(t, pool)
	if len(rows) != 2 || rows[1].Stall.Since.Equal(first.Stall.Since) || !stallStillOwed(t, pool, readsAfter(3*time.Minute), rows[1]) {
		t.Fatalf("stall notices after the rerun failed = %+v, want the first episode's row and an owed row of a new episode", rows)
	}
}

// A late or repeated progress whose observation of a check is no newer than the one applied
// changes nothing: an older failure after a pass does not come back, and a redelivered failure is
// told once.
func TestAnOlderObservationOfACheckChangesNothing(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	failed := progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", 73, "completed", "failure", time.Minute)})
	applyRefusingNothing(t, pool, readsAfter(time.Minute), failed, failed)
	onlyStallRow(t, pool)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", 75, "completed", "success", 2*time.Minute)}))
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), failed)
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
		t.Fatalf("stalls after a late older failure = %+v, want none", notices)
	}
}

// A run's completion is newer than its start at the same second, and with no clock on either, as
// Envoy's record orders two observations of one run (cistore's observationMayReplace, which ranks
// a completed run over a queued or running one at an equal time): a run that fails in the second it
// started is told although a sibling never finishes. A start at the same second, or with no clock,
// that arrives after the completion is no newer than it and brings back no running run.
func TestARunsCompletionIsNewerThanItsStartAtTheSameSecond(t *testing.T) {
	t.Parallel()
	noClock := func(check intake.ProgressCheck) intake.ProgressCheck { check.ObservedAt = time.Time{}; return check }
	for _, tc := range []struct {
		name            string
		started, failed intake.ProgressCheck
	}{
		{"completion one second later", checkRun("required", 73, "in_progress", "", time.Minute), checkRun("required", 73, "completed", "failure", time.Minute+time.Second)},
		{"completion in the same second", checkRun("required", 73, "in_progress", "", time.Minute), checkRun("required", 73, "completed", "failure", time.Minute)},
		{"neither with a clock", noClock(checkRun("required", 73, "in_progress", "", 0)), noClock(checkRun("required", 73, "completed", "failure", 0))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sibling := checkRun("never-finishes", 74, "in_progress", "", time.Minute)
			pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
			applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{tc.started, sibling}))
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{tc.failed, sibling}))
			if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 1 || got[0].Cause != record.StallChecksFailed || got[0].Detail != "required" {
				t.Fatalf("stall notices after the run completed failed = %+v, want the failure of required", got)
			}
			// The start delivered again after the completion is older than it.
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{tc.started, sibling}))
			if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 1 || got[0].Cause != record.StallChecksFailed {
				t.Fatalf("stall notices after the start came again = %+v, want the failure still owed", got)
			}
		})
	}
	t.Run("the start delivered only after the completion", func(t *testing.T) {
		t.Parallel()
		sibling := checkRun("never-finishes", 74, "in_progress", "", time.Minute)
		pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
		applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("required", 73, "completed", "failure", time.Minute), sibling}))
		applyRefusingNothing(t, pool, readsAfter(2*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("required", 73, "in_progress", "", time.Minute), sibling}))
		if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 1 || got[0].Cause != record.StallChecksFailed {
			t.Fatalf("stall notices after a late start of the failed run = %+v, want the failure still owed", got)
		}
	})
}

// Two failed checks are two stalls: each is told, and a pass of one leaves the other owed. A
// progress that leaves a check out says nothing of it, and one that names none resolves nothing.
func TestTwoFailedChecksAreToldAndResolvedApart(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{})
	applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{
		checkRun("lint", 74, "completed", "failure", time.Minute), checkRun("unit", 73, "completed", "failure", time.Minute)}))
	if rows := stallRows(t, pool); len(rows) != 2 {
		t.Fatalf("stall notices = %+v, want one for each failed check", rows)
	}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("lint", 76, "completed", "success", 2*time.Minute)}))
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), progressOf(conflictHead, nil))
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 1 || notices[0].Detail != "unit" {
		t.Fatalf("stalls after lint passed = %+v, want unit alone", notices)
	}
}

// A commit status that failed is a stall of its own kind, apart from a check run of its name, and
// a newer status of that context that did not fail resolves it. A failure of that context after
// the pass is a new episode, told again: Envoy publishes it under an event id of its own (cistore's
// TestAStatusThatFailsPassesAndFailsAgainIsPublishedEachTime), so it reaches this fact.
func TestAFailedCommitStatusIsToldAndResolved(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	errored := intake.ProgressStatus{Context: "unit", State: "error", CreatedAt: firstConflictRead.Add(time.Minute), Failed: true}
	applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("unit", 73, "completed", "success", time.Minute)}, errored))
	row := onlyStallRow(t, pool)
	if row.Stall.Cause != record.StallStatusFailed || row.Stall.Detail != "unit" {
		t.Fatalf("stall notice = %+v, want the errored status unit", row)
	}
	passed := intake.ProgressStatus{Context: "unit", State: "success", CreatedAt: firstConflictRead.Add(2 * time.Minute)}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), progressOf(conflictHead, nil, passed))
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
		t.Fatalf("stalls after the status passed = %+v, want none", notices)
	}
	again := intake.ProgressStatus{Context: "unit", State: "failure", CreatedAt: firstConflictRead.Add(3 * time.Minute), Failed: true}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), progressOf(conflictHead, nil, again))
	if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 1 || notices[0].Cause != record.StallStatusFailed ||
		notices[0].Since.Equal(row.Stall.Since) {
		t.Fatalf("stalls after the status failed again = %+v, want a new episode of unit", notices)
	}
}

// A progress of a commit that is not the recorded head tells nobody: a stall is of the head.
func TestProgressOfAnotherCommitTellsNobody(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(forwardHead, []intake.ProgressCheck{checkRun("unit", 73, "completed", "failure", time.Minute)}))
	if rows := stallRows(t, pool); len(rows) != 0 {
		t.Fatalf("stall notices after another commit's progress = %+v, want none", rows)
	}
}

// ordinaryReports is the body of each ordinary role message the outbox holds for LEGION-208, by
// role token, oldest first: the reports a settlement writes (tellChecks).
func ordinaryReports(t *testing.T, pool *pgxpool.Pool) map[string][]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'role', payload->>'body' from outbox where kind = $1 and issue = 'LEGION-208'
		and not payload ? 'stall' order by id`, string(record.OutboxKindRoleMessage))
	if err != nil {
		t.Fatalf("read the role messages: %v", err)
	}
	defer rows.Close()
	reports := map[string][]string{}
	for rows.Next() {
		var role, body string
		if err := rows.Scan(&role, &body); err != nil {
			t.Fatalf("scan a role message: %v", err)
		}
		reports[role] = append(reports[role], body)
	}
	return reports
}

// A failure a held stall already tells the phase owner is told to it once (R4's key that counts
// it once): the settlement's report to that owner leaves the held failure out and says how many
// it left out, while the architect and the implementer, whom no stall tells, read the whole
// settlement. The settlement adds no second stall of the check.
func TestASettlementLeavesOutOfThePhaseOwnersReportWhatAHeldStallTells(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	applyRefusingNothing(t, pool, readsAfter(time.Minute), progressOf(conflictHead, []intake.ProgressCheck{
		checkRun("build", 1, "in_progress", "", 0), checkRun("unit", 1, "completed", "failure", time.Minute)}))
	onlyStallRow(t, pool)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), settledAt(conflictHead, 1, "unit"))
	onlyStallRow(t, pool)
	reports := ordinaryReports(t, pool)
	whole := toldBody("CI settled at " + conflictHead + ": \"build\" succeeded, \"unit\" failed")
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		if got := reports[treeRoleToken(t, "LEGION-208", role)]; len(got) != 1 || got[0] != whole {
			t.Fatalf("the %s's reports = %q, want the whole settlement %q", role, got, whole)
		}
	}
	tester := reports[treeRoleToken(t, "LEGION-208", claim.RoleTester)]
	if len(tester) != 1 || strings.Contains(tester[0], "unit") || !strings.Contains(tester[0], `"build" succeeded`) ||
		!strings.Contains(tester[0], "1 failed check") {
		t.Fatalf("the tester's reports = %q, want the settlement without unit, which its held stall tells, and the count left out", tester)
	}
}

// A settlement with no progress before it, a listener's of an earlier release, holds its failure
// for the phase owner as a progress would: one stall of the check, which the report to that owner
// then leaves out. A report that would name nothing but held failures is not sent to that owner.
func TestASettlementAloneHoldsItsFailureForThePhaseOwner(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{})
	applyRefusingNothing(t, pool, readsAfter(time.Minute), settledRunsAt(conflictHead, 1, []record.AttemptRun{{Name: "unit", ID: 1}}, "unit"))
	row := onlyStallRow(t, pool)
	if row.Role != treeRoleToken(t, "LEGION-208", claim.RoleReviewer) || row.Stall.Cause != record.StallChecksFailed || row.Stall.Detail != "unit" {
		t.Fatalf("stall notice = %+v, want unit held for the reviewer", row)
	}
	reports := ordinaryReports(t, pool)
	if got := reports[treeRoleToken(t, "LEGION-208", claim.RoleReviewer)]; len(got) != 0 {
		t.Fatalf("the reviewer's reports = %q, want none: its held stall tells the one failure the settlement names", got)
	}
	if got := reports[treeRoleToken(t, "LEGION-208", claim.RoleImplementer)]; len(got) != 1 || !strings.Contains(got[0], `"unit" failed`) {
		t.Fatalf("the implementer's reports = %q, want the whole settlement", got)
	}
}
