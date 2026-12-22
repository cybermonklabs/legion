package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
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

// The upgraded default task's missing pull request is told at its own implementer step's commit,
// not a different step's row or a stale row of no step, in either input order.
func TestAMissingPullRequestOfTheDefaultTaskIgnoresOtherImplementerRows(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "row-now-head")
	collector := &factCollector{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{collector}, dispatchProject: "CAPTURE", log: quietLogger(),
		records: phaseRowsRecords{Store: record.NewStore(), rows: []record.PhaseRow{
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: "step-1-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "default", StepPlace: 2, HandoffCommit: "row-now-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, HandoffCommit: "no-step-head"},
		}}}
	recorded, err := issueRecord(context.Background(), pool, record.NewStore(), "CAPTURE-1", "default")
	if err != nil {
		t.Fatal(err)
	}
	w.tellMissing(context.Background(), recorded, nil)
	if len(collector.facts) != 1 {
		t.Fatalf("the read applied %d facts, want one: %+v", len(collector.facts), collector.facts)
	}
	if missing, ok := collector.facts[0].(intake.PullRequestMissing); !ok || missing.HandoffCommit != "row-now-head" {
		t.Fatalf("the read applied %+v, want the default task's missing pull request told at its own step's commit", collector.facts[0])
	}
}

// Of a plan of several tasks, the missing pull request of a task is told at the commit of that
// task's own implementer's step (record.StepRowOf, on the step tellMissing's implementing found),
// the row the workflow compares the fact's commit with (workflow's pullRequestMissing), whatever
// row of the role stands above it. CAPTURE-1's tasks a and b stand at their implementer's steps:
// b's implementer completed at handoff-b with no pull request recorded on b's branch
// legion/CAPTURE-1.b, where GitHub lists none either, and a's implementer started since, raising
// its entry on the run of a's step, so a's row, which holds no commit, is the implementer's row now
// (record.RoleRowNowRun). The read of b's pull request after b's completion lists b's branch alone;
// the daemon's start read lists it too, after a's, since the start reads the branch of each task
// that has begun with no pull request recorded on it (taskBranchesUnrecorded),
// where a's read tells nothing, a's row holding no commit. Each read
// tells the architect pull-request-missing naming legion/CAPTURE-1.b and handoff-b once.
//
// The faults it catches are the read telling the commit of the implementer's row now, a's, which
// holds none, so no fact is applied and nobody is told that b's pull request is missing (its
// control: pass an empty task and place to StepRowOf in tellMissing, under which neither read
// tells anything); and the start reading the task of the implementer's row now, a's, in b's place
// (its control: the read the start makes of each task that handed off with no task named,
// `startRead{issue: handedOff.Issue.Key}` in issuesInWorkflow in internal/daemon/issue_reads.go,
// under which the start lists a's branch legion/CAPTURE-1.a and tells nothing).
func TestAMissingPullRequestIsToldAtItsOwnTasksImplementerWhileAnotherTasksRowIsNewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		read   func(w *workflowRuntime) error
		listed []string
	}{
		{"the read after b's completion", func(w *workflowRuntime) error {
			_, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", "b")
			return err
		}, []string{"acme:legion/CAPTURE-1.b"}},
		{"the start read", func(w *workflowRuntime) error {
			w.readIssuesAtStart(context.Background())
			return nil
		}, []string{"acme:legion/CAPTURE-1.a", "acme:legion/CAPTURE-1.b"}},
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
			if got := listed(); err != nil || strings.Join(got, " ") != strings.Join(tc.listed, " ") {
				t.Fatalf("the read listed the open pull requests on %v, %v; want %v, no error", got, err, tc.listed)
			}
			reasons := noticeReasons(t, pool, "pull-request-missing")
			if len(reasons) != 1 || !strings.Contains(reasons[0], "legion/CAPTURE-1.b") || !strings.Contains(reasons[0], "handoff-b") {
				t.Fatalf("the read told pull-request-missing %q, want one naming b's branch legion/CAPTURE-1.b and b's handoff commit handoff-b", reasons)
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
				// The joined task implements first, as a task that merges by itself does: its work
				// then reaches the joined review at places 2 and 3.
				task, place = "a", 3
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().PutPlan(ctx, tx, record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Source: record.PlanSourceDefault},
						[]record.PlanTask{{Issue: "CAPTURE-1", Generation: 1, Task: "a", State: record.TaskWaiting}},
						[]record.PlanStep{
							{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
							{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 2, Role: "tester"},
							{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 3, Role: "reviewer", Together: true},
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

// A conflicting head's read reads the head's checks at the acceptance the pull request's task
// stands at (workflow.StandingOfPullRequest), by the rule the decision on the conflict reads them
// by (classify.ConflictReadsHeadChecks): on `implementer acceptance:owner tester acceptance:owner`
// the tester's step follows the acceptance at place 2, where the base's rules decide the conflict
// and a required check still running waits, so the read reads them; no step follows the one at
// place 4, where the merge comes next (classify.MergeComesNext), so it reads none. A rule that
// reads only the line's last step reads none at place 2.
func TestAConflictingHeadIsWeighedAtTheAcceptanceItsTaskStandsAt(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", State: record.PullRequestOpen,
		HeadSHA: "conflicting"}
	for _, tc := range []struct {
		name     string
		position int
		reads    bool
	}{
		{"the earlier acceptance, the tester's step after it", 2, true},
		{"control: the later acceptance, the last step", 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			step := func(position int, role string, typ planwords.Type, agent claim.Agent, key string) record.PlanStep {
				return record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: position, Role: role, Type: typ, Agent: agent, AgentKey: key}
			}
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPlan(ctx, tx, record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Source: record.PlanSourceDefault},
					[]record.PlanTask{{Issue: "CAPTURE-1", Generation: 1, Task: "a", State: record.TaskWaiting}},
					[]record.PlanStep{step(1, "implementer", planwords.TypeImplementation, "implementer", ""), step(2, "acceptance", planwords.TypeReview, "", "owner"),
						step(3, "tester", planwords.TypeTesting, "tester", ""), step(4, "acceptance", planwords.TypeReview, "", "owner")})
			}); err != nil {
				t.Fatalf("seed the plan of two acceptances: %v", err)
			}
			// The seed stands task a at the first place that runs as accepting (recordtest.SeedAt).
			seedCapture(t, pool, phase.Accepting, "needs_review")
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Plan(ctx, tx, "CAPTURE-1", 1)
				if err != nil {
					return err
				}
				if stored == nil {
					return errors.New("the store holds no plan of CAPTURE-1 at generation 1")
				}
				task, ok := stored.TaskOf("a")
				if !ok {
					return errors.New("the plan holds no task a")
				}
				at := record.TaskPlace{Kind: record.PlaceStep, Position: tc.position}
				switch {
				case task.Place != record.TaskPlace{Kind: record.PlaceStep, Position: 2}:
					return fmt.Errorf("the seed stood task a at %+v, want step 2", task.Place)
				case task.Place == at:
					return nil
				}
				return records.MoveTask(ctx, tx, task.ID, at, record.TaskRunning)
			}); err != nil {
				t.Fatalf("stand task a at step %d: %v", tc.position, err)
			}
			w := &workflowRuntime{pool: pool, records: records}
			reads, err := w.conflictReadsHeadChecks(context.Background(), pr)
			if err != nil {
				t.Fatalf("weigh the conflicting head: %v", err)
			}
			if reads != tc.reads {
				t.Fatalf("at step %d the read reads the head's checks: %t, want %t", tc.position, reads, tc.reads)
			}
		})
	}
}
