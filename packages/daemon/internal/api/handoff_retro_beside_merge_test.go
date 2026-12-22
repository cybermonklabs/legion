package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// runRetroRow is the run_retros row of key's run, which the test fails without.
func runRetroRow(t *testing.T, h *harness, key string, run uint64) record.RunRetro {
	t.Helper()
	var row *record.RunRetro
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = record.NewStore().RunRetro(ctx, tx, key, run)
		return err
	}); err != nil {
		t.Fatalf("read the record of %s run %d: %v", key, run, err)
	}
	if row == nil {
		t.Fatalf("the record holds no row of %s run %d", key, run)
	}
	return *row
}

// newRetroBesideMergeClaim records LEGION-208 in merging at generation 1, on an owner's plan of one
// task whose task stands at its merge, with the retro beside the merge open on its run's record,
// the implementer's: what the pass of the task's last step leaves on a run that walks the retro
// beside the merge (workflow's giveRetroBesideMerge), which opens the retro on the records the
// retro after a close opens on (seedRetroAfterClose). It answers the implementer's live claim
// working that retro's task, a task of no phase carrying the run (worksRetro), and the run.
func newRetroBesideMergeClaim(t *testing.T, h *harness) (liveClaim, uint64) {
	t.Helper()
	implementer, run := seedRetroBesideMergeClaim(t, h)
	implementer.worksRetro(t, run)
	return implementer, run
}

// seedRetroBesideMergeClaim is newRetroBesideMergeClaim's setup before the claim takes the retro's
// task, so a test can first give it the implementation entry that a task of no phase preserves.
func seedRetroBesideMergeClaim(t *testing.T, h *harness) (liveClaim, uint64) {
	t.Helper()
	const key = "LEGION-208"
	seedTaskPlan(t, h, key, taskStanding{task: "a"})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("stand the task of %s at its merge: %v", key, err)
	}
	// The issue is seeded over the plan's rows, which say where it stands (recordtest.SeedAt).
	seedIssueAt(t, h, key, phase.Merging)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	run := seedRetroAfterClose(t, h, key, implementer.token, 0)
	if retro := runRetroRow(t, h, key, run); !retro.Open() || !retro.RetroBesideMerge {
		t.Fatalf("the record of %s run %d = %+v, want the retro open on a run of the retro beside the merge: this case proves nothing", key, run, retro)
	}
	return implementer, run
}

// The report of the retro beside the merge, which the implementer does as a task of no phase while
// its issue stands in merging. The claim whose worker took that retro's task completes with the
// rating of the plan and its reason and no verdict: the route answers 200 and applies the one fact
// of that report, and the workflow ends the retro passed by its report on the run's record, writes
// the rating on the retro's step record and moves the issue nowhere. The same report that carries
// a commit, as a plugin of the release before sends it (its `legion` tool reads the implementer in
// merging as in its retro and attaches `@-`), is taken too: the fact carries no commit, no phases
// row and no outbox row records it, and the retro ends with its rating as before. The retro goes on
// while the merger's failed claim holds the issue from merging, and its report is taken there in the
// same way, with no commit. A report that carries a handoff report, as a plugin of the release
// before attaches there (it reads the implementer held from merging as in implementing), is refused
// HANDOFF_REPORT_UNEXPECTED, since no retro ends with a handoff, with nothing applied. The retro
// goes on, too, once the pull request's merge, applied through the workflow, stands the issue in
// verifying to wait for its close, and its report is taken there in the same way, with no commit,
// or with the commit a plugin of the release before attaches there (it reads the implementer in
// verifying as in its retro, as in merging), which is recorded nowhere, and the issue stays in
// verifying. Each case is an issue of its own. The report of a retro after a close, whose issue is
// done, is still refused RETRO_COMMIT_UNEXPECTED for a commit, with nothing applied and the retro
// left open. An issue in merging that a person parks in Dispatch backlog while its retro beside the
// merge runs stays in the workflow (record.InWorkflow), so a report that lands then, with the
// commit a plugin of the release before sends, is the report of the retro beside the merge, taken
// as in merging, and no retro after a close.
func TestTheReportOfARetroBesideTheMergeIsTaken(t *testing.T) {
	const key = "LEGION-208"
	const handoffID = "00000000-0000-0000-0000-000000000001"
	for _, tc := range []struct {
		name    string
		held    bool
		merged  bool
		parked  bool
		commit  string
		handoff bool
	}{
		{name: "the rating and no commit"},
		{name: "the rating and the commit a plugin of the release before sends", commit: headSHA},
		{name: "held from merging after the merger's claim failed: the rating and no commit", held: true},
		{name: "held from merging after the merger's claim failed: the rating, the commit and a report, refused",
			held: true, commit: headSHA, handoff: true},
		{name: "in verifying after its merge: the rating and no commit", merged: true},
		{name: "in verifying after its merge: the rating and the commit a plugin of the release before sends", merged: true, commit: headSHA},
		{name: "parked in Dispatch backlog in merging: the rating and the commit a plugin of the release before sends", parked: true, commit: headSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, facts := newEntryHarness(t)
			implementer, run := newRetroBesideMergeClaim(t, h)
			stands := phase.Merging
			if tc.held {
				applyEntryFact(t, h, engine, "merger-failed", intake.ClaimFailed{Issue: key, Role: claim.RoleMerger, Reason: "the merger's process died"})
				issue := readIssue(t, h, key)
				if issue == nil {
					t.Fatalf("the record holds no issue %s after its merger's claim failed", key)
				}
				if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Merging {
					t.Fatalf("%s after its merger's claim failed stands in %s with hold %+v, want held from merging", key, issue.Phase, issue.Hold)
				}
				stands = phase.Held
			}
			if tc.merged {
				recordPullRequest(t, h, record.PullRequestOpen)
				applyEntryFact(t, h, engine, "merged-42", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: strings.Repeat("c", 40),
					HeadSHA: headSHA, MergedAt: retroStepStartedAt.Add(30 * time.Minute)})
				assertIssuePhase(t, h, phase.Verifying)
				if retro := runRetroRow(t, h, key, run); !retro.Open() {
					t.Fatalf("the record of %s run %d after its merge = %+v, want the retro beside the merge still open: this case proves nothing", key, run, retro)
				}
				stands = phase.Verifying
			}
			if tc.parked {
				// What the workflow's backlog observation and the effect of its stop leave on the record
				// (workflow's ObserveBacklog, the daemon's stopForBacklog): Dispatch shows backlog, the
				// episode's writers stopped, and the record keeps the issue's phase and status.
				if _, err := h.store.Pool().Exec(context.Background(), `update issues set dispatch_status = 'backlog',
					backlog_at = now(), backlog_stopped = true where key = $1`, key); err != nil {
					t.Fatalf("park %s in Dispatch backlog: %v", key, err)
				}
				if issue := readIssue(t, h, key); issue == nil || issue.Phase != phase.Merging || !issue.WantsBacklogStop() {
					t.Fatalf("%s once parked = %+v, want it in merging and parked in backlog: this case proves nothing", key, issue)
				}
			}

			req := retroReportBy(implementer.grant(t))
			req.Commit = tc.commit
			if tc.handoff {
				req.Report = handoffID
				refused(t, h.complete(req), http.StatusBadRequest, "HANDOFF_REPORT_UNEXPECTED")
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("facts = %#v, want none: the refused report applies nothing", got)
				}
				if retro := runRetroRow(t, h, key, run); retro.EndedAt != nil {
					t.Fatalf("the record of %s run %d after the refused report = %+v, want the retro still open", key, run, retro)
				}
				return
			}
			completion(t, h.complete(req))
			want := intake.RetroReport{Issue: key, Claim: implementer.token, Generation: run,
				PlanRating: record.PlanRating{Rating: retroRating, Reason: retroReason}}
			if got := facts.recorded(); len(got) != 1 || got[0] != want {
				t.Fatalf("facts = %#v, want the one report %#v", got, want)
			}
			if retro := runRetroRow(t, h, key, run); retro.EndedAt == nil || retro.Outcome != record.RetroOutcomePassed || retro.EndedBy != record.RetroEndReport {
				t.Fatalf("the record of %s run %d after the report = %+v, want the retro ended passed by its report", key, run, retro)
			}
			if got := ratedStepRecords(t, h, key); got != 1 {
				t.Fatalf("%s has %d rated step records after the report, want the retro's one: %v", key, got, stepRecordPayloads(t, h, key))
			}
			assertIssuePhase(t, h, stands)
			if row := phaseRowOf(t, h, key, claim.RoleImplementer); row != nil && (row.Completed() || row.HandoffCommit != "" || row.HandoffRecord != "") {
				t.Fatalf("the implementer's row after the report = %+v, want no completion, no commit and no handoff record: the report moves nothing", *row)
			}
			if tc.commit != "" {
				var recorded int
				if err := h.store.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and position($2 in payload::text) > 0",
					key, tc.commit).Scan(&recorded); err != nil {
					t.Fatalf("read the outbox of %s: %v", key, err)
				}
				if recorded != 0 {
					t.Fatalf("%d outbox rows of %s carry the report's commit %s, want none: it is recorded nowhere", recorded, key, tc.commit)
				}
			}
		})
	}

	t.Run("a retro beside the merge stopped by the merger's return", func(t *testing.T) {
		h, _, facts := newEntryHarness(t)
		implementer, run := newRetroBesideMergeClaim(t, h)
		// The retro's own step run, of task a at the retro place, which the merger's return ended,
		// is the run whose task the refusal's log line names (record.RetroTaskOf).
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			retroRun, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, run, "a"), record.TaskPlace{Kind: record.PlaceRetro},
				record.RunStart{Claim: implementer.token, StartedAt: retroStepStartedAt, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(implementer.token),
						Generation: run, StartedAt: &retroStepStartedAt}
				}})
			if err != nil {
				return err
			}
			if _, _, err := records.EndRun(ctx, tx, retroRun.Ref, ""); err != nil {
				return err
			}
			_, _, err = records.EndRetroAfterClose(ctx, tx, key, run, retroStepStartedAt.Add(time.Hour),
				record.RetroOutcomeStopped, record.RetroEndReturn)
			return err
		}); err != nil {
			t.Fatalf("end the retro beside the merge and its run by the merger's return: %v", err)
		}

		message := refused(t, h.complete(retroReportBy(implementer.grant(t))), http.StatusConflict, "RETRO_NOT_OPEN")
		if !strings.Contains(message, "stopped when the merger sent the work back") {
			t.Fatalf("the RETRO_NOT_OPEN refusal is %q, want it to name the merger's return stop", message)
		}
		if lines := h.serverLog.lines("api: a report of a retro that is not open is refused", "issue="+key, "task=a",
			fmt.Sprintf("run=%d", run), "ended_by=return"); len(lines) != 1 {
			t.Fatalf("the log lines of the refused late report = %q, want one naming %s, task a, run %d and its end by the return:\n%s",
				lines, key, run, h.serverLog.String())
		}
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("facts = %#v, want none: the refusal is written before any fact is applied", got)
		}
		if retro := runRetroRow(t, h, key, run); retro.Open() || retro.Outcome != record.RetroOutcomeStopped || retro.EndedBy != record.RetroEndReturn {
			t.Fatalf("the record of %s run %d after the refusal = %+v, want it unchanged", key, run, retro)
		}
	})
}

func TestTheRefusalOfAnOlderRetroNamesItsTaskAfterTheNextGenerationRuns(t *testing.T) {
	const key = "LEGION-208"
	h, _, facts := newEntryHarness(t)
	implementer, run := newRetroBesideMergeClaim(t, h)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		start := func(generation uint64) (record.Run, error) {
			return records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, generation, "a"), record.TaskPlace{Kind: record.PlaceRetro},
				record.RunStart{Claim: implementer.token, StartedAt: retroStepStartedAt, Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(implementer.token),
						Generation: ref.Generation(), StartedAt: &retroStepStartedAt}
				}})
		}
		old, err := start(run)
		if err != nil {
			return err
		}
		if _, _, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
			return err
		}
		if _, _, err := records.EndRetroAfterClose(ctx, tx, key, run, retroStepStartedAt.Add(time.Hour),
			record.RetroOutcomeStopped, record.RetroEndReturn); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, run, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Implementing}); err != nil {
			return err
		}
		if err := records.CarryPlan(ctx, tx, key, run, run+1, true); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, run+1, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
			return err
		}
		_, err = start(run + 1)
		return err
	}); err != nil {
		t.Fatalf("end the old retro and start the next generation at the same place: %v", err)
	}
	refused(t, h.complete(retroReportBy(implementer.grant(t))), http.StatusConflict, "RETRO_NOT_OPEN")
	if lines := h.serverLog.lines("api: a report of a retro that is not open is refused", "issue="+key, "task=a",
		fmt.Sprintf("run=%d", run), "ended_by=return"); len(lines) != 1 {
		t.Fatalf("the log lines of the refused old report = %q, want one naming %s, task a and run %d:\n%s", lines, key, run, h.serverLog.String())
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none after the refusal", got)
	}
}
