package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// phaseRowsRecords is records whose Phases answers rows for every issue, so a reader of an
// issue's phases rows can be handed several rows of one role in any order. Every other read is
// the embedded store's.
type phaseRowsRecords struct {
	record.Store
	rows []record.PhaseRow
}

func (r phaseRowsRecords) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return r.rows, nil
}

// The legacy missing-pull-request observation reads the default task's own report, not a
// different step's report or a stale row of no step.
func TestTheStartupMissingObservationReadsItsOwnImplementerReport(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "row-now-head")
	w := &workflowRuntime{pool: pool,
		records: phaseRowsRecords{Store: record.NewStore(), rows: []record.PhaseRow{
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: "step-1-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "default", StepPlace: 2, HandoffCommit: "row-now-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, HandoffCommit: "no-step-head"},
		}}}
	recorded, err := issueRecord(context.Background(), pool, record.NewStore(), "CAPTURE-1", "default")
	if err != nil {
		t.Fatal(err)
	}
	step, implementing := recorded.implementing()
	if !implementing {
		t.Fatal("the task does not stand in implementing")
	}
	row, err := w.implementationReport(t.Context(), "CAPTURE-1", step)
	if err != nil || row.HandoffCommit != "row-now-head" {
		t.Fatalf("the report is %+v, %v; want the default task's own implementer report", row, err)
	}
}

// Task b's implementer completed with no pull request recorded. A newer implementer row belongs
// to task a. Startup discovers only a's pull request and restores b's own held report for the
// outbox, without mistaking a's newer implementer row for b's.
func TestStartupQueuesItsOwnTasksReportDespiteAnotherTasksNewerRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		read   func(w *workflowRuntime) error
		listed []string
	}{
		{"the read after b's completion", func(w *workflowRuntime) error {
			return w.readCompletedTaskPullRequest(context.Background(), taskRead{issue: "CAPTURE-1", task: "b"})
		}, nil},
		{"the start read", func(w *workflowRuntime) error {
			w.readIssuesAtStart(context.Background())
			return nil
		}, []string{"acme:legion/CAPTURE-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedTasks(t, pool, []string{"a", "b"}, "")
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: "implement-claim-a",
					StepTask: "a", StepPlace: 1})
			}); err != nil {
				t.Fatalf("seed the row of a's implementer's step above b's: %v", err)
			}
			if run := seedEntryRun(t, pool, "CAPTURE-1", claim.RoleImplementer, record.RunEntry{Entry: 1}, time.Time{}); run.Ref.Task().String() != "a" {
				t.Fatalf("the implementer's entry 1 was raised on %+v, want the run of a's step: the case's own premise", run.Ref)
			}
			server, listed := listingStandIn(t)
			w := readRuntime(pool, server.URL, quietLogger())

			err := tc.read(w)
			if tc.name == "the start read" {
				var task, commit string
				if err := pool.QueryRow(t.Context(), `select payload->>'task', payload->>'commit' from outbox
					where issue = 'CAPTURE-1' and kind = $1`, heldReadTestKind).Scan(&task, &commit); err != nil {
					t.Fatalf("read the startup's queued report: %v", err)
				}
				if task != "b" || commit != "handoff-b" {
					t.Fatalf("startup queued task %q at commit %q; want b at handoff-b", task, commit)
				}
				runHeldPullRequestReads(t, w)
			}
			if got := listed(); err != nil || strings.Join(got, " ") != strings.Join(tc.listed, " ") {
				t.Fatalf("the read listed the open pull requests on %v, %v; want %v, no error", got, err, tc.listed)
			}
			if reasons := noticeReasons(t, pool, "pull-request-missing"); len(reasons) != 0 {
				t.Fatalf("%s told the architect %q; want no legacy notice for b's held report", tc.name, reasons)
			}
		})
	}
}

// A conflicting head's read reads the head's checks wherever the decision on the conflict reads
// them (classify.ConflictReadsHeadChecks), on the issue as it stands for
// the pull request's task (workflow.StandingOfPullRequest): in implementing whatever the
// reviewer's rows hold, and in an open review round where the reviewer's own row reviewed the
// head, and not where only another row of the role did or the round has no technical handoff. A
// review round is open in reviewing and at a joined review in testing (tester+reviewer). In testing
// with no review step running it reads none, whatever the reviewer's rows hold. The reviewer's own
// row is the row of its step on the pull request's task (workflow.ConflictReviewer): the seed walks
// the default task of today's line (seedCapture, record.TodaysSteps), so the row is that task's at
// the reviewer's place, and at the joined review the row of the joined task's reviewer step; its
// entry, the highest of the role's rows, makes it the reviewer's row now too. The other rows are
// the role's row of no step, which a release before steps wrote, and a row of a task the plan does
// not hold, at the same place: neither is the reviewer's own row, whatever its entry.
func TestAConflictingHeadIsWeighedAgainstTheReviewersRowNow(t *testing.T) {
	t.Parallel()
	own := record.TodaysSteps[slices.IndexFunc(record.TodaysSteps, func(step record.PlanStep) bool { return step.Role == string(claim.RoleReviewer) })]
	reviewer := func(task string, place int, entry int64, head string) record.PhaseRow {
		return record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, StepTask: task, StepPlace: place, Entry: entry,
			HandoffRecord: "review", HandoffVersion: 1, HandoffCommit: head}
	}
	// reviewedRows is the reviewer's rows where its own step stands at place of task: its own row,
	// the role's row of no step and a row of a task the plan does not hold at the same place, where
	// its own row reviewed the head (rowNow) and where only the other rows did (another).
	reviewedRows := func(task string, place int) (rowNow, another []record.PhaseRow) {
		return []record.PhaseRow{reviewer("", 0, 1, "earlier"), reviewer(task, place, 3, "conflicting"), reviewer("other", place, 2, "older")},
			[]record.PhaseRow{reviewer("", 0, 1, "conflicting"), reviewer(task, place, 3, "earlier"), reviewer("other", place, 2, "conflicting")}
	}
	pr := record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: "conflicting"}
	for _, standing := range []struct {
		name   string
		from   phase.Phase
		status string
		joined bool
	}{
		{"sequential review", phase.Reviewing, "needs_review", false},
		{"joined review", phase.Testing, "testing", true},
		{"testing alone", phase.Testing, "testing", false},
		{"implementing", phase.Implementing, "in_progress", false},
	} {
		t.Run(standing.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			task, place := own.Task, own.Position
			if standing.joined {
				task, place = "a", 2
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().PutPlan(ctx, tx, record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Source: record.PlanSourceDefault},
						[]record.PlanTask{{Issue: "CAPTURE-1", Generation: 1, Task: "a", State: record.TaskWaiting}},
						[]record.PlanStep{
							{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 1, Role: "tester"},
							{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 2, Role: "reviewer", Together: true},
						})
				}); err != nil {
					t.Fatalf("seed the joined review: %v", err)
				}
			}
			seedCapture(t, pool, standing.from, standing.status)
			rowNowReviewed, anotherReviewed := reviewedRows(task, place)
			for _, tc := range []struct {
				name     string
				rows     []record.PhaseRow
				reviewed bool
			}{
				{"the row now reviewed the head", rowNowReviewed, true},
				{"only another row reviewed the head", anotherReviewed, false},
				{"the active round has no technical handoff", nil, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					w := &workflowRuntime{pool: pool, records: phaseRowsRecords{Store: record.NewStore(), rows: tc.rows}}
					reads, err := w.conflictReadsHeadChecks(context.Background(), pr)
					if err != nil {
						t.Fatalf("weigh the conflicting head: %v", err)
					}
					want := standing.from == phase.Implementing || tc.reviewed && (standing.from == phase.Reviewing || standing.joined)
					if reads != want {
						t.Fatalf("the read reads the head's checks: %t, want %t", reads, want)
					}
				})
			}
		})
	}
}
