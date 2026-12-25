package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func seedRunningRootAt(t *testing.T, store *Store, generation int, at phase.Phase) {
	t.Helper()
	putRunIssue(t, store, record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: at,
		Generation: uint64(generation), Status: "in_progress", Rank: "A", LastDispatchSeq: 1})
}

func openRunningTree(t *testing.T, store *Store) {
	t.Helper()
	openRunningTreeAt(t, store, phase.Implementing)
}

func openRunningTreeAt(t *testing.T, store *Store, at phase.Phase) {
	t.Helper()
	if _, err := store.OpenTreeLifecycle(context.Background(), "legion", rootIssue, "workflow"); err != nil {
		t.Fatalf("open lifecycle of %s: %v", rootIssue, err)
	}
	seedRunningRootAt(t, store, 1, at)
}

func TestAClaimWriteAfterAReportLeavesTheReportStanding(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	token := claim.Token("legion-legion-legion-208-implementer")
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateWorking}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	reported := claim.SessionActivity{At: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)}
	if _, err := st.PutClaimActivity(ctx, token, c.Generation, reported); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateIdle
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, found, err := st.ClaimActivity(ctx, token, c.Generation)
	if err != nil || !found || !got.At.Equal(reported.At) {
		t.Fatalf("activity after the machine's write = %+v, found=%t, error=%v; want the original report at %s", got, found, err, reported.At)
	}
}

func TestAnOutboxWriteCannotQueueForAnotherProject(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	const theirs = "OTHERPROJECT-9"
	queue := func(issue string) error {
		return Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			payload := []byte(`{"tree":"` + issue + `","generation":1,"treeGeneration":1}`)
			_, err := insertOutboxRow(ctx, tx, "legion", issue, "issue_suspend", payload)
			return err
		})
	}
	if err := queue(theirs); !errors.Is(err, claim.ErrKeyOfAnotherProject) {
		t.Fatalf("queue the close of %s for LEGION: %v; want refusal", theirs, err)
	}
	const ours = "LEGION-208"
	if err := queue(ours); err != nil {
		t.Fatalf("queue the close of %s for LEGION: %v", ours, err)
	}
	var issue string
	var count int
	if err := st.Pool().QueryRow(ctx, `select min(issue), count(*) from outbox where issue = any($1)`, []string{theirs, ours}).
		Scan(&issue, &count); err != nil || count != 1 || issue != ours {
		t.Fatalf("the outbox holds %d rows for %q (%v), want just the row for %s", count, issue, err, ours)
	}
}

type rootRun struct {
	task     string
	position int
	claim    claim.Token
	open     bool
}

func (r rootRun) place() record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: max(r.position, 1)}
}

func seedRootRuns(t *testing.T, st *Store, role claim.Role, runs ...rootRun) {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	records := record.NewStore()
	stepType := record.BuiltinDeployment.Roles[string(role)].Type
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: rootIssue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: at}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, r := range runs {
			if slices.ContainsFunc(tasks, func(task record.PlanTask) bool { return task.Task == r.task }) {
				continue
			}
			tasks = append(tasks, record.PlanTask{Issue: rootIssue, Generation: 1, Task: r.task, PlanVersion: 1, BlockText: "Build the widget.",
				State: record.TaskRunning, Place: r.place()})
			for position := range r.place().Position {
				steps = append(steps, record.PlanStep{Issue: rootIssue, Generation: 1, Task: r.task, Position: position + 1, Role: string(role), Type: stepType})
			}
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, rootIssue, 1)
		if err != nil {
			return err
		}
		for _, r := range runs {
			task, _ := stored.TaskOf(r.task)
			place := r.place()
			started, err := records.StartRun(ctx, tx, task.ID, place, record.RunStart{Claim: r.claim, StartedAt: at,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: r.task, Step: place.Position, Kind: record.PlaceStep, Agent: string(r.claim), Generation: 1, StartedAt: &at}
				}})
			if err != nil {
				return err
			}
			if !r.open {
				if _, _, err := records.EndRun(ctx, tx, started.Ref, ""); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan and the runs of %s: %v", rootIssue, err)
	}
}

func openRunningTreeOnRuns(t *testing.T, st *Store, role claim.Role, runs ...rootRun) {
	t.Helper()
	seedRootRuns(t, st, role, runs...)
	openRunningTreeAt(t, st, plan.RunsAs(string(role)))
}

func TestOpenRunsKeepTaskOrder(t *testing.T) {
	t.Parallel()
	own := claim.Token("legion-legion-legion-208-implementer")
	keyed := claim.Token("legion-legion-legion-208-implementer-2")
	for _, tc := range []struct {
		name    string
		runs    []rootRun
		carried claim.Token
	}{
		{name: "the open run's claim decides over an ended run of the failed own claim",
			runs: []rootRun{{task: "a", claim: own}, {task: "b", claim: keyed, open: true}}, carried: keyed},
		{name: "two open runs: the first in task order decides",
			runs: []rootRun{{task: "a", claim: own, open: true}, {task: "b", claim: keyed, open: true}}, carried: own},
		{name: "two open runs at different steps: the first in task order decides, not the earlier step",
			runs: []rootRun{{task: "a", position: 2, claim: keyed, open: true}, {task: "b", claim: own, open: true}}, carried: keyed},
		{name: "no open run: none is carried",
			runs: []rootRun{{task: "a", claim: keyed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTreeOnRuns(t, st, claim.RoleImplementer, tc.runs...)
			for _, c := range []supervise.Claim{
				{Token: claim.Token("legion-legion-legion-208-architect"), Role: claim.RoleArchitect, State: supervise.StateIdle},
				{Token: own, Role: claim.RoleImplementer, State: supervise.StateFailed},
				{Token: keyed, Role: claim.RoleImplementer, State: supervise.StateIdle},
			} {
				c.Project, c.Tree, c.Issue, c.TreeEpoch, c.Generation, c.ServingGeneration = "legion", rootIssue, rootIssue, 1, 1, 1
				if _, err := st.PutClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			first, err := ReadOnly(ctx, st.Pool(), "read the open runs of "+rootIssue, func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
				open, err := record.NewStore().OpenRuns(ctx, tx, []string{rootIssue})
				run, _ := recordtest.RunOfRole(open, rootIssue, claim.RoleImplementer)
				return run.Claim, err
			})
			if err != nil || first != tc.carried {
				t.Fatalf("the first stored implementer run names %q (%v), want %q in canonical task order", first, err, tc.carried)
			}
		})
	}
}

func TestAStartThatNeedsItsSlotIsNotDueBeforeAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		needsSlot bool
	}{
		{name: "a start marked to wait for its slot", needsSlot: true},
		{name: "an ordinary start", needsSlot: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			row, err := record.NewOutboxRow(rootIssue, record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleImplementer,
				Generation: 1, Phase: phase.Implementing, Task: "Continue.", NeedsSlot: tc.needsSlot}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
				id, err = record.NewStore().EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the start: %v", err)
			}
			check := func(slot bool) {
				t.Helper()
				var due bool
				if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
					rows, err := record.NewStore().DueRows(ctx, tx, "LEGION", rootIssue, []record.OutboxKind{record.OutboxKindSupervise}, time.Now().Add(time.Minute))
					if err != nil {
						return err
					}
					due = slices.ContainsFunc(rows, func(r record.OutboxRow) bool { return r.ID == id })
					return nil
				}); err != nil {
					t.Fatalf("read the outbox: %v", err)
				}
				held := tc.needsSlot && !slot
				if due == held {
					t.Fatalf("with a slot %t: due %t, want %t", slot, due, !held)
				}
			}

			check(false)
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, rootIssue); err != nil {
				t.Fatal(err)
			}
			check(true)
		})
	}
}

func TestAnOwedStartOfTheCustomStepTheTaskHasLeftDoesNotStand(t *testing.T) {
	t.Parallel()
	const checker, linter = claim.Role("checker"), claim.Role("linter")
	const token claim.Token = "legion-legion-legion-208-linter"
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTreeOnRuns(t, st, linter, rootRun{task: "a", claim: token, open: true})
	records := record.NewStore()
	for _, role := range []claim.Role{checker, linter} {
		inTx(t, st, func(tx pgx.Tx) error {
			row, err := record.NewOutboxRow(rootIssue, record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: role,
				Generation: 1, Phase: phase.Step, PlanTask: "a", Task: "Continue.", NeedsSlot: true}, time.Now())
			if err != nil {
				return err
			}
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
			owed, err := records.OwedStarts(ctx, tx, "LEGION")
			if err != nil {
				return err
			}
			at := slices.IndexFunc(owed, func(o record.OwedStart) bool { return o.Role == role })
			if at < 0 {
				t.Fatalf("the owed starts %+v hold none of %s", owed, role)
			}
			if want := role == linter; owed[at].Stands != want {
				t.Fatalf("the owed start of %s at the linter's open run stands %t, want %t", role, owed[at].Stands, want)
			}
			return nil
		})
	}
}

func waitingOnTheSerializer(t *testing.T, st *Store) bool {
	t.Helper()
	var waiting bool
	if err := st.Pool().QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid()
		and `+lockwaittest.WaitingOn("advisory")+`)`).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting
}

func TestStandsForUnstartedClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	if _, err := st.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, linger_until, last_dispatch_seq) values
		('LEGION-301', 'LEGION-301', 'LEGION', 'an issue in the workflow', 'implementing', 1, 'in_progress', 'A', null, 1),
		('LEGION-302', 'LEGION-302', 'LEGION', 'an issue that left the workflow', 'done', 1, 'done', 'B', null, 1),
		('LEGION-300', 'LEGION-300', 'LEGION', 'a root lingering after its close', 'done', 1, 'done', 'C', now() + interval '1 hour', 1),
		('LEGION-303', 'LEGION-300', 'LEGION', 'a member of the lingering tree', 'implementing', 1, 'in_progress', 'D', null, 1),
		('LEGION-304', 'LEGION-304', 'LEGION', 'a closed issue whose production check is open', 'done', 1, 'done', 'E', null, 1),
		('LEGION-305', 'LEGION-305', 'LEGION', 'a closed issue whose retro after its close is open', 'done', 1, 'done', 'F', null, 1)`); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at)
		values ('LEGION-304', 'LEGION', 'LEGION-304', 'acme/widgets', 304, 'abc', now(), now() + interval '336 hours')`); err != nil {
		t.Fatalf("seed the open production check: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into run_retros
		(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by) values
		('LEGION-305', 1, 'LEGION-305', now() - interval '2 hours', now() - interval '1 hour', now() - interval '1 hour', now() + interval '23 hours',
			'legion-legion-legion-305-implementer', null, '', '')`); err != nil {
		t.Fatalf("seed the open retro: %v", err)
	}
	for _, tc := range []struct {
		name   string
		issue  string
		stands bool
	}{
		{name: "an issue in the workflow stands", issue: "LEGION-301", stands: true},
		{name: "an issue that left the workflow does not stand", issue: "LEGION-302", stands: false},
		{name: "a member of a lingering tree does not stand", issue: "LEGION-303", stands: false},
		{name: "a closed issue whose production check is open stands", issue: "LEGION-304", stands: true},
		{name: "a closed issue whose retro after its close is open does not stand", issue: "LEGION-305", stands: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stands bool
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var e error
				stands, e = StandsForUnstartedClaim(ctx, tx, tc.issue, record.OutOfWorkflow)
				return e
			}); err != nil {
				t.Fatalf("read whether %s stands: %v", tc.issue, err)
			}
			if stands != tc.stands {
				t.Fatalf("StandsForUnstartedClaim(%s) = %t, want %t", tc.issue, stands, tc.stands)
			}
		})
	}
}

func TestASlotWaitFollowsTheQueuedTasksOwnRunAndClaim(t *testing.T) {
	t.Parallel()
	const reviewer claim.Token = "legion-legion-legion-208-reviewer-2"
	for _, tc := range []struct {
		name string
		vary string
		want bool
	}{
		{name: "b reviewing beside a implementing", want: true},
		{name: "a legacy start naming no task", vary: "legacy", want: true},
		{name: "the queued claim runs a different task", vary: "task"},
		{name: "another claim of the same role", vary: "claim"},
		{name: "an earlier generation", vary: "generation"},
		{name: "another phase", vary: "phase"},
		{name: "the selected run ended", vary: "ended"},
		{name: "the selected task is held", vary: "held"},
		{name: "the selected task is stopped", vary: "stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st := context.Background(), migratedStore(t)
			records := record.NewStore()
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				at := time.Now().UTC()
				version := record.PlanVersion{Issue: rootIssue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: at}
				tasks := []record.PlanTask{
					{Issue: rootIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: rootIssue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Review b.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Needs: []string{"a"}, Merges: true},
				}
				steps := []record.PlanStep{
					{Issue: rootIssue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
					{Issue: rootIssue, Generation: 1, Task: "b", Position: 1, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer-2"},
				}
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				for _, seed := range []struct {
					task  string
					token claim.Token
				}{{"a", "legion-legion-legion-208-implementer"}, {"b", reviewer}} {
					place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
					if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, rootIssue, 1, seed.task), place,
						record.RunStart{Claim: seed.token, StartedAt: at, Record: func(record.StepRef) record.StepRecord {
							return record.StepRecord{Task: seed.task, Step: 1, Kind: record.PlaceStep, Generation: 1, Agent: string(seed.token), StartedAt: &at}
						}}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			openRunningTree(t, st)
			start := record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleReviewer, Claim: reviewer,
				Generation: 1, Phase: phase.Reviewing, PlanTask: "b", Task: "Review b.", NeedsSlot: true}
			switch tc.vary {
			case "legacy":
				start.PlanTask = ""
			case "task":
				start.PlanTask = "a"
			case "claim":
				start.Claim = ""
			case "generation":
				start.Generation = 0
			case "phase":
				start.Phase = phase.Implementing
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, rootIssue, 1, "b")
				switch tc.vary {
				case "ended":
					run, found, err := records.LatestRun(ctx, tx, rootIssue, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1})
					if err != nil || !found {
						t.Fatalf("read b's run: %v, found %t", err, found)
					}
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskDone); err != nil {
						return err
					}
				case "held":
					if err := recordtest.SeedHeldTask(ctx, tx, task, record.HoldEscalated); err != nil {
						return err
					}
				case "stopped":
					if err := records.StopTask(ctx, tx, task, "the owner stopped b"); err != nil {
						return err
					}
				}
				row, err := record.NewOutboxRow(rootIssue, start, time.Now())
				if err != nil {
					return err
				}
				return records.Enqueue(ctx, tx, row)
			}); err != nil {
				t.Fatal(err)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, rootIssue)
				if err != nil || issue == nil || issue.Phase != phase.Implementing {
					t.Fatalf("premise: the issue is %+v (%v), want its aggregate phase implementing", issue, err)
				}
				owed, err := records.OwedStarts(ctx, tx, "LEGION")
				if err != nil {
					return err
				}
				if len(owed) != 1 || owed[0].Stands != tc.want {
					t.Fatalf("the projected owed rows %+v disagree with b's task/run fence %t", owed, tc.want)
				}
				token, err := start.ClaimOf("legion", rootIssue)
				if err != nil || owed[0].Claim != token {
					t.Fatalf("the owed row %+v projects claim %s (%v), want the payload's claim", owed[0], token, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
