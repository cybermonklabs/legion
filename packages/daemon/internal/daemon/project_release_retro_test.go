package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func retroRecordsOf(t *testing.T, pool *store.Pool, records record.Store) *retroOutboxRig {
	return &retroOutboxRig{t: t, ctx: context.Background(), pool: pool, records: records}
}

type stoppedRecord struct{ *releaseRecord }

func (s stoppedRecord) ProjectReleaseStopSet(context.Context, string) ([]store.ProjectReleaseClaim, error) {
	return s.stop, nil
}

func TestAProjectReleaseSaysTheNextBootStartsAClaimOnlyWhereTheBootDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root, retro, closed := retroRunningTree(), retroClosedChild(), retroClosedChild()
	closed.Key, closed.Title = "LEGION-210", "another child"
	until := time.Now().Add(time.Hour)
	queued := record.Issue{Key: "LEGION-211", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-211", Title: "a root re-admitted inside its linger", Phase: phase.Admitted, Generation: 2, Status: "todo", Rank: "W",
		HandedOver: true}
	lingering := record.Issue{Key: "LEGION-212", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-212", Title: "a closed root that lingers", Phase: phase.Done, Generation: 1, Status: "done", Rank: "X",
		LingerUntil: &until}
	member := record.Issue{Key: "LEGION-213", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: lingering.Key, Parent: record.ParentOf(lingering.Key), Title: "a member of the root that lingers", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "Y"}
	orphan := record.Issue{Key: "LEGION-215", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-214", Parent: record.ParentOf("LEGION-214"), Title: "a member of a root the daemon keeps no record of",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "Z"}
	looked := checkRoot()
	looked.Key, looked.Tree, looked.Title, looked.Rank = "LEGION-216", "LEGION-216", "a closed root whose production check look is open", "V"
	parked := looked
	parked.Key, parked.Tree, parked.Title, parked.Rank = "LEGION-217", "LEGION-217", "a root parked in verification whose production check look is open", "T"
	parked.Phase, parked.Status, parked.LingerUntil = phase.Verifying, "backlog", nil
	halted := looked
	halted.Key, halted.Tree, halted.Title, halted.Rank = "LEGION-218", "LEGION-218", "a stopped closed root whose production check look is open", "S"
	haltedOpen := halted
	haltedOpen.Key, haltedOpen.Tree, haltedOpen.Title, haltedOpen.Rank = "LEGION-219", "LEGION-219", "a stopped root still open whose production check look is open", "R"
	haltedOpen.Status, haltedOpen.DispatchStatus = "in_progress", "in_progress"
	putOutboxIssue(t, pool, records, lingering)
	seeded := map[string]bool{}
	for _, issue := range []record.Issue{looked, parked, halted, haltedOpen} {
		putOutboxIssue(t, pool, records, issue)
		putProductionCheck(t, pool, records, openCheck(issue, "a1b2c3d4"))
		seeded[issue.Key] = true
	}
	for _, issue := range []record.Issue{halted, haltedOpen} {
		if _, err := pool.Exec(ctx, `update issues set stopped_by = $1 where key = $1`, issue.Key); err != nil {
			t.Fatalf("stop %s: %v", issue.Key, err)
		}
	}
	for _, tree := range []string{root.Tree, queued.Tree, lingering.Tree, looked.Tree, parked.Tree, halted.Tree, haltedOpen.Tree} {
		openTree(t, pool, "LEGION", tree)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", now: time.Now, log: quietLogger()}
	var stop []store.ProjectReleaseClaim
	starts, of := map[claim.Token]bool{}, map[claim.Token]string{}
	for _, stopped := range []struct {
		issue  record.Issue
		second bool
		starts bool
	}{{issue: root, starts: true}, {issue: retro, starts: true}, {issue: closed}, {issue: queued}, {issue: member}, {issue: orphan},
		{issue: looked, starts: true}, {issue: looked, second: true}, {issue: parked}, {issue: halted, starts: true}, {issue: haltedOpen}} {
		issue := stopped.issue
		token, session, what := mustClaimToken(t, issue.Key, claim.RoleImplementer), "ses_implementer_"+issue.Key, issue.Title
		if stopped.second {
			token, session, what = secondAgentToken(t, issue.Key, claim.RoleImplementer), session+"_second", "a second implementer of "+what+", not its look's worker"
		} else if !seeded[issue.Key] {
			putOutboxIssue(t, pool, records, issue)
		}
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleImplementer, Generation: 1, Session: session, State: supervise.StateQueued, ProjectReleaseStopped: true}); err != nil {
			t.Fatal(err)
		}
		stop = append(stop, store.ProjectReleaseClaim{Token: token, Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
			Session: session, State: supervise.StateWorking})
		starts[token], of[token] = stopped.starts, what
	}
	retroRecordsOf(t, pool, records).openRetroAfterClose(retro, mustClaimToken(t, retro.Key, claim.RoleImplementer))

	leaves, err := runner.bootLeaves(ctx, stop)
	if err != nil {
		t.Fatalf("read which claims the next boot leaves: %v", err)
	}
	for _, c := range stop {
		if leaves[c.Token] == starts[c.Token] {
			t.Errorf("bootLeaves leaves the claim of %s (%s): %t, want %t", c.Token, of[c.Token], leaves[c.Token], !starts[c.Token])
		}
	}
	saysEach := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != len(stop) {
			t.Fatalf("the claim lines are %+v, want one for each of the %d claims stopped", lines, len(stop))
		}
		for _, line := range lines {
			if line.Ended != api.ReleasedClaimStopped || line.BootStarts != starts[line.Token] {
				t.Errorf("the line of %s (%s) is %+v, want it ended project_release, which the next boot starts: %t", line.Token, of[line.Token], line,
					starts[line.Token])
			}
		}
	}
	t.Run("the dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), stop: stop}}, sup,
			&releasePods{})
		r.bootLeaves = runner.bootLeaves
		view, started, err := r.Start(ctx, time.Second, true)
		if err != nil || started || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
		}
		saysEach(t, view.Result.Claims)
	})
	t.Run("the release", func(t *testing.T) {
		released := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
		saysEach(t, runRelease(t, released, sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = runner.bootLeaves }).Claims)
	})
}

func TestTheNextBootStartsTheRetrosAgentAProjectReleaseStoppedForItsReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ended bool
	}{
		{name: "the retro is open at the boot"},
		{name: "the retro ended before the boot", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := retroClosedChild()
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
			machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
			run := r.openRetroAfterClose(closed, token)
			if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 77)); err != nil {
				t.Fatalf("the retro start = %v, want the implementer resumed", err)
			}
			bringUp(r.ctx, t, machine, token)

			if err := machine.Handle(r.ctx, supervise.RequestEnd{Claim: token, ProjectRelease: true,
				Reason: "the project release stops it to delete its pod"}); err != nil {
				t.Fatalf("the release's stop of the agent: %v", err)
			}
			machine.Wait()
			if got := machine.Claim(); !got.ProjectReleased() {
				t.Fatalf("the agent after the release's stop is %s (release mark %t), want it queued with the project release's mark", got.State, got.ProjectReleaseStopped)
			}
			if tc.ended {
				r.endRetroAfterClose(closed, run, record.RetroOutcomePassed, record.RetroEndReport)
			}

			stored, err := testpg.ClaimSnapshot(r.ctx, r.st, "legion")
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			restarted := newSupervisor(r.ctx, r.st, "legion", "LEGION", t.TempDir(), quietLogger())
			restarted.deps = r.sup.deps
			t.Cleanup(restarted.stop)
			if _, err := restarted.restore(r.ctx, stored); err != nil {
				t.Fatalf("restore the stored claims: %v", err)
			}
			again, found := restarted.Machine(token)
			if !found {
				t.Fatal("the restarted daemon holds no claim of the implementer")
			}
			r.sup, r.runner.supervisor = restarted, restarted
			engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
			if _, err := intake.ApplyFact(r.ctx, r.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			rows, err := r.runner.listDue(r.ctx, closed.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
			if err != nil {
				t.Fatalf("list the closed issue's rows: %v", err)
			}
			if tc.ended {
				if len(rows) != 0 {
					t.Fatalf("the boot queued %+v for the closed issue, want nothing: no retro of it is open", rows)
				}
				if got := again.Claim(); !got.ProjectReleased() {
					t.Fatalf("the agent after the boot is %s (release mark %t), want it left stopped by the project release", got.State, got.ProjectReleaseStopped)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("the boot queued %+v for the closed issue, want the one start of the retro's agent", rows)
			}
			decoded, err := record.DecodeOutboxPayload(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			if start, ok := decoded.(record.SuperviseRequest); !ok || start.Op != "start" || start.Role != claim.RoleImplementer ||
				start.RetroRun != run || start.Task != "" || start.Phase != "" || !start.RuleResume {
				t.Fatalf("the boot's start of the closed issue = %+v, want the implementer's start of retro run %d with no task and no phase, marked ruleResume",
					decoded, run)
			}

			if err := r.runner.execute(r.ctx, rows[0]); err != nil {
				t.Fatalf("the boot's start of the retro's agent = %v, want it resumed", err)
			}
			if got := again.Claim(); got.State == supervise.StateQueued {
				t.Fatalf("the agent after the boot's start = %s (release mark %t), want it started by row %d", got.State, got.ProjectReleaseStopped, rows[0].ID)
			}
			var resumes, spawns int
			for _, call := range r.rt.Calls() {
				switch {
				case call.Method == "Resume" && call.Spec.Claim == token && call.Spec.ResumeSessionFile == retroAgentSessionFile:
					resumes++
				case call.Method == "Spawn" && call.Spec.Claim == token:
					spawns++
				}
			}
			if resumes != 2 || spawns != 0 {
				t.Fatalf("the runtime resumed the agent %d times in its kept session and spawned it %d times, want it resumed there by the retro's start and again by the boot's",
					resumes, spawns)
			}
			bringUp(r.ctx, t, again, token)
			testwait.Eventually(t, "the retro's task sent again to the resumed process", func() bool { return len(r.promptsOf(token)) == 2 })
			if sent := r.promptsOf(token)[1]; sent.DeliveryID != "outbox:77" || !strings.HasPrefix(sent.Message, retroTaskLine(closed)) {
				t.Fatalf("the resumed process was sent %+v, want the retro's task the claim kept, under outbox:77", sent)
			}
			takeHeldTask(r.ctx, t, again, token)
			if status, body := r.completionRoute()(again, retroReport()); status != http.StatusOK {
				t.Fatalf("the retro's report after the boot = %d %s, want 200", status, body)
			}
			want := intake.RetroReport{Issue: closed.Key, Claim: token, Generation: run,
				PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan named the tests the change needed."}}
			if got := r.facts.facts(); len(got) != 1 || !reflect.DeepEqual(got[0], intake.Fact(want)) {
				t.Fatalf("facts after the report = %+v, want the one report %+v", got, want)
			}
		})
	}
}

func TestTheBootsStartOfARetrosAgentNamesTheTaskOfItsOpenRetro(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	machine, token := releaseStoppedClaimOf(r, closed, claim.RoleImplementer)
	run := closed.Generation
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	var ended bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, closed.Key, run, closed.Tree, started.Add(-24*time.Hour), true); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, closed.Key, run, started); err != nil {
			return err
		}
		earlier := record.TaskRetroKey{Issue: closed.Key, Generation: run, Task: "a"}
		if err := r.records.OpenTaskRetro(ctx, tx, earlier, closed.Tree, started, started, token, 1); err != nil {
			return err
		}
		var err error
		if _, ended, err = r.records.EndTaskRetro(ctx, tx, earlier, started.Add(time.Second), record.RetroOutcomePassed, record.RetroEndReport); err != nil {
			return err
		}
		return r.records.OpenTaskRetro(ctx, tx, record.TaskRetroKey{Issue: closed.Key, Generation: run, Task: "b"}, closed.Tree,
			started, started.Add(2*time.Second), token, 1)
	}); err != nil || !ended {
		t.Fatalf("open the agent's retro of task a, end it, and open its retro of task b: a ended %t, %v", ended, err)
	}

	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(r.ctx, r.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	leaves, err := r.runner.bootLeaves(r.ctx, []store.ProjectReleaseClaim{{Token: token, Tree: closed.Tree, Issue: closed.Key,
		Role: claim.RoleImplementer, Session: retroAgentSession, State: supervise.StateWorking}})
	if err != nil {
		t.Fatalf("read which claims the next boot leaves: %v", err)
	}
	if leaves[token] {
		t.Fatal("the release says the next boot leaves the retro's agent stopped, want it started")
	}
	rows, err := r.runner.listDue(r.ctx, closed.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
	if err != nil {
		t.Fatalf("list the closed issue's rows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the boot queued %+v for the closed issue, want the one start of the retro's agent", rows)
	}
	decoded, err := record.DecodeOutboxPayload(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	start, ok := decoded.(record.SuperviseRequest)
	if !ok || start.Op != "start" || start.Role != claim.RoleImplementer || start.RetroRun != run || start.Task != "" ||
		start.Phase != "" || !start.RuleResume {
		t.Fatalf("the boot's start = %+v, want the implementer's start of retro run %d with no task and no phase, marked ruleResume", decoded, run)
	}

	if err := r.runner.execute(r.ctx, rows[0]); err != nil {
		t.Fatalf("the boot's start of the retro's agent = %v, want it started", err)
	}
	machine.Wait()
	if got := machine.Claim(); got.State == supervise.StateQueued || got.LastStartRow != rows[0].ID {
		t.Fatalf("the agent after the boot's start = %s (release mark %t) with last start %d, want it started by row %d",
			got.State, got.ProjectReleaseStopped, got.LastStartRow, rows[0].ID)
	}
	if start.PlanTask != "b" {
		t.Fatalf("the boot's start names task %q, want b, the task of the agent's open retro", start.PlanTask)
	}
}

func TestTheBootStartsAReleaseStoppedClaimPastAQueuedStartItsStopFences(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	token := mustClaimToken(t, closed.Key, claim.RoleImplementer)
	run := r.openRetroAfterClose(closed, token)
	start := record.SuperviseRequest{Op: "start", Tree: closed.Tree, Role: claim.RoleImplementer, Generation: closed.Generation,
		RetroRun: run, RuleResume: true}
	var fenced, ran int64
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if fenced, err = r.records.EnqueueID(ctx, tx, mustOutboxRow(t, closed.Key, start, time.Now())); err != nil {
			return err
		}
		if ran, err = r.records.EnqueueID(ctx, tx, mustOutboxRow(t, closed.Key, start, time.Now())); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `delete from outbox where id = $1`, ran)
		return err
	}); err != nil {
		t.Fatalf("queue the start the stop fences and the start that ran after the stop: %v", err)
	}
	machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: closed.Tree, TreeEpoch: 1,
		Issue: closed.Key, Role: claim.RoleImplementer, Generation: 1, State: supervise.StateQueued, ProjectReleaseStopped: true,
		Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession), StoppedStartRow: fenced, LastStartRow: ran})
	if err != nil {
		t.Fatalf("record the implementer the project release stopped: %v", err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if got := machine.Claim(); got.StopHolds() {
		t.Fatalf("the implementer = %+v, want its stop at row %d lifted by its start at row %d", got, fenced, ran)
	}

	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(r.ctx, r.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	rows, err := r.runner.listDue(r.ctx, closed.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
	if err != nil {
		t.Fatalf("list the closed issue's rows: %v", err)
	}
	var old, boot []record.OutboxRow
	for _, row := range rows {
		switch {
		case row.ID == fenced:
			old = append(old, row)
		case row.ID > ran:
			boot = append(boot, row)
		}
	}
	if len(old) != 1 || len(boot) != 1 {
		t.Fatalf("the closed issue's rows after the boot = %+v, want row %d the stop fences and one new start of the retro's agent", rows, fenced)
	}

	if err := r.runner.execute(r.ctx, old[0]); err != nil {
		t.Fatalf("row %d = %v, want it finished without acting", fenced, err)
	}
	machine.Wait()
	if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != ran {
		t.Fatalf("the implementer after row %d = %s with last start %d, want it left stopped: the stop fences that row", fenced, got.State, got.LastStartRow)
	}
	if err := r.runner.execute(r.ctx, boot[0]); err != nil {
		t.Fatalf("the boot's start of the retro's agent = %v, want it started", err)
	}
	machine.Wait()
	if got := machine.Claim(); got.State == supervise.StateQueued || got.LastStartRow != boot[0].ID {
		t.Fatalf("the implementer after the boot's start = %s (release mark %t) with last start %d, want it started by row %d",
			got.State, got.ProjectReleaseStopped, got.LastStartRow, boot[0].ID)
	}
}

func TestTheNextBootStartsTheCheckerAProjectReleaseStoppedOnAnOpenLookOnlyWhereTheLookCanRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		parked, stops, noLookID bool
		stoppedOpen, starts     bool
	}{
		{name: "a closed issue's open look", starts: true},
		{name: "an open look an older daemon opened with no look id", noLookID: true, starts: true},
		{name: "a look of an issue parked in verification", parked: true},
		{name: "a look of a stopped closed issue", stops: true, starts: true},
		{name: "a look of a stopped issue still open", stops: true, stoppedOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closed := checkRoot()
			if tc.parked {
				closed.Phase, closed.Status, closed.LingerUntil = phase.Verifying, "backlog", nil
			}
			if tc.stoppedOpen {
				closed.Status, closed.DispatchStatus = "in_progress", "in_progress"
			}
			r := newRetroOutboxRig(t, []record.Issue{closed})
			if tc.stops {
				if _, err := r.pool.Exec(r.ctx, `update issues set stopped_by = $1 where key = $1`, closed.Key); err != nil {
					t.Fatalf("stop %s: %v", closed.Key, err)
				}
			}
			check := openCheck(closed, "a1b2c3d4")
			if tc.noLookID {
				check.LookID, check.LookIDLook, check.LookIDOpenedAt = "", 0, time.Time{}
			}
			putProductionCheck(t, r.pool, r.records, check)
			machine, token := releaseStoppedClaimOf(r, closed, claim.RoleImplementer)

			engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
			if _, err := intake.ApplyFact(r.ctx, r.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			rows, err := r.runner.listDue(r.ctx, closed.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
			if err != nil {
				t.Fatalf("list the issue's rows: %v", err)
			}
			leaves, err := r.runner.bootLeaves(r.ctx, []store.ProjectReleaseClaim{{Token: token, Tree: closed.Tree, Issue: closed.Key,
				Role: claim.RoleImplementer, Session: retroAgentSession, State: supervise.StateWorking}})
			if err != nil {
				t.Fatalf("read which claims the next boot leaves: %v", err)
			}
			if leaves[token] == tc.starts {
				t.Fatalf("the release says the next boot leaves the implementer stopped: %t, want %t", leaves[token], !tc.starts)
			}
			if !tc.starts {
				if len(rows) != 0 {
					t.Fatalf("the boot queued %+v, want nothing: the outbox drops a checker start of this issue", rows)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("the boot queued %+v, want the one start of the look's implementer", rows)
			}
			decoded, err := record.DecodeOutboxPayload(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			start, ok := decoded.(record.SuperviseRequest)
			if !ok || start.Op != "start" || start.Role != claim.RoleImplementer || start.CheckLook != check.Looks ||
				!start.CheckOpenedAt.Equal(check.OpenedAt) || !start.RuleResume || start.RetroRun != 0 {
				t.Fatalf("the boot's start = %+v, want the implementer's start of look %d of the check opened at %s, marked ruleResume",
					decoded, check.Looks, check.OpenedAt)
			}
			stored := readProductionCheck(t, r.pool, r.records, closed.Key)
			switch {
			case !tc.noLookID && (start.LookID != checkLookID || start.Task != "" || start.LookReissue):
				t.Fatalf("the boot's start = %+v, want the look's id %s and no new task", start, checkLookID)
			case tc.noLookID && (start.LookID == "" || stored.CurrentLookID() != start.LookID || !start.LookReissue ||
				!strings.Contains(start.Task, intake.LookIDLine(start.LookID))):
				t.Fatalf("the boot's start = %+v with the check's look id %q, want a new look id the check holds, carried by a new task marked lookReissue",
					start, stored.CurrentLookID())
			}

			if err := r.runner.execute(r.ctx, rows[0]); err != nil {
				t.Fatalf("the boot's start of the look's implementer = %v, want it started", err)
			}
			machine.Wait()
			got := machine.Claim()
			if got.State == supervise.StateQueued || got.LastStartRow != rows[0].ID {
				t.Fatalf("the implementer after the boot's start = %s (release mark %t) with last start %d, want it started by row %d",
					got.State, got.ProjectReleaseStopped, got.LastStartRow, rows[0].ID)
			}
			if tc.noLookID && (got.Pending == nil || got.Pending.LookID != start.LookID) {
				t.Fatalf("the implementer's task after the boot's start = %+v, want the new task of look id %s", got.Pending, start.LookID)
			}
			if tc.stops {
				if issue := readIssue(t, r.pool, closed.Key); issue.StoppedBy != closed.Key {
					t.Fatalf("checker start left %s stopped by %q, want the original stop", closed.Key, issue.StoppedBy)
				}
			}
		})
	}
}

func TestTheBootsStartOfAReleaseStoppedRootArchitectMarksNoMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		ruleResume, marked bool
	}{
		{name: "the boot's start, marked ruleResume", ruleResume: true},
		{name: "the same start without the ruleResume mark", marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			machine, token := releaseStoppedClaimOf(r, root, claim.RoleArchitect)
			r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
			var row record.OutboxRow
			if tc.ruleResume {
				engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
					Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
				if _, err := intake.ApplyFact(r.ctx, r.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				rows, err := r.runner.listDue(r.ctx, root.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
				if err != nil {
					t.Fatalf("list %s's rows: %v", root.Key, err)
				}
				if len(rows) != 1 {
					t.Fatalf("the boot queued %+v for %s, want the one retro wake of its architect", rows, root.Key)
				}
				row = rows[0]
			} else {
				now := time.Now()
				row = mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
					Generation: root.Generation, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), RetroWake: true}, now)
				row.ID, row.CreatedAt = 79, now
			}
			decoded, err := record.DecodeOutboxPayload(row)
			if start, ok := decoded.(record.SuperviseRequest); err != nil || !ok || start.Op != "start" || start.Role != claim.RoleArchitect ||
				!start.RetroWake || start.WakeKind != pods.WakeRoleMessage || start.WakeDetail != string(token) || start.RuleResume != tc.ruleResume {
				t.Fatalf("the start of %s's architect = %+v (%v), want its retro wake for a message to %s, ruleResume %t",
					root.Key, decoded, err, token, tc.ruleResume)
			}

			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the start of %s's architect = %v, want it resumed", root.Key, err)
			}
			machine.Wait()
			if got := machine.Claim(); got.State == supervise.StateQueued || got.LastStartRow != row.ID {
				t.Fatalf("the architect after row %d = %s (release mark %t) with last start %d, want it started by that row",
					row.ID, got.State, got.ProjectReleaseStopped, got.LastStartRow)
			}
			stored, err := testpg.ClaimSnapshot(r.ctx, r.st, "legion")
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			held := map[string]supervise.Claim{"in the machine": machine.Claim()}
			for _, c := range stored {
				if c.Token == token {
					held["in the store"] = c
				}
			}
			if len(held) != 2 {
				t.Fatalf("the store holds no claim %s", token)
			}
			for where, got := range held {
				if got.MessageMarked() != tc.marked {
					t.Fatalf("%s, the architect after row %d is marked for a message at %s, want a mark that stands: %t", where, row.ID, got.MessageMarkAt, tc.marked)
				}
			}
		})
	}
}

func releaseStoppedClaimOf(r *retroOutboxRig, issue record.Issue, role claim.Role) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue.Key, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1,
		Issue: issue.Key, Role: role, Generation: 1, State: supervise.StateQueued, ProjectReleaseStopped: true,
		Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession)})
	if err != nil {
		r.t.Fatalf("record the %s of %s the project release stopped: %v", role, issue.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return machine, token
}
