package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheReleaseLeavesAClaimOnAStoppedTasksStepToTheTasksRestartAndNoDeliveryWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		role      claim.Role
		at        phase.Phase
		stops     func(issue record.Issue, architect claim.Token) intake.Fact
		lostModel string
	}{
		{name: "a task its architect stopped", role: claim.RoleTester, at: phase.Testing,
			stops: func(issue record.Issue, architect claim.Token) intake.Fact {
				return intake.TaskStopped{Issue: issue.Key, Task: "a", By: architect, Generation: issue.Generation}
			}},
		{name: "a task the boot stopped for a role whose model the deployment no longer lists", role: "checker", at: phase.Step, lostModel: "m-b",
			stops: func(record.Issue, claim.Token) intake.Fact { return intake.DaemonBooted{Boot: 1} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			left, started := stoppedByRelease(t, tc.role), stoppedByRelease(t, claim.RoleImplementer)
			rig := newReleaseDeliveryRig(t, left, started)
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: tc.at, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: architect, GivenAt: rig.clock.Now()}
				task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
					State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: string(tc.role), Type: "testing"},
				}
				if err := rig.records.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
					return err
				}
				if err := rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
					return err
				}
				if tc.lostModel != "" {
					if err := rig.records.PutPlanRoles(ctx, tx, issue.Key, 1, 2, []record.PlanRole{{Issue: issue.Key, Generation: 1,
						Role: string(tc.role), PlanVersion: 2, Type: stepplan.TypeTesting, Model: tc.lostModel}}); err != nil {
						return err
					}
				}
				if _, err := seedIssueAt(ctx, tx, rig.records, issue, tc.at); err != nil {
					return err
				}
				return rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()})
			}); err != nil {
				t.Fatalf("seed %s at step 2 of task a: %v", issue.Key, err)
			}
			openTree(t, rig.pool, "LEGION", issue.Tree)
			engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", tc.stops(issue, architect), engine); err != nil || result.Refusal != nil {
				t.Fatalf("the stop of task a = %+v, %v; want it taken", result.Refusal, err)
			}
			var held *record.Issue
			var stopped claim.Role
			if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
					return err
				}
				stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held, "a")
				return err
			}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || stopped != tc.role {
				t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held for its stopped task, whose step is the %s's",
					issue.Key, held, stopped, err, tc.role)
			}
			if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("deliver the stop's rows: %v", err)
			}

			var stop []store.ProjectReleaseClaim
			for _, c := range []supervise.Claim{left, started} {
				rig.supervise(t, c)
				stop = append(stop, store.ProjectReleaseClaim{Token: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Session: c.Session,
					State: supervise.StateWorking})
			}
			saysEach := func(t *testing.T, lines []api.ReleasedClaim) {
				t.Helper()
				if len(lines) != len(stop) {
					t.Fatalf("the claim lines are %+v, want one for each of the %d claims stopped", lines, len(stop))
				}
				for _, line := range lines {
					if starts := line.Token == started.Token; line.Ended != api.ReleasedClaimStopped || line.BootStarts != starts {
						t.Errorf("the line of the %s is %+v, want it ended project_release, which the next boot starts: %t", line.Role, line, starts)
					}
				}
			}
			t.Run("the dry run", func(t *testing.T) {
				r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}}, rig.sup,
					&releasePods{})
				r.bootLeaves = rig.runner.bootLeaves
				view, dry, err := r.Start(ctx, time.Second, true)
				if err != nil || dry || !view.DryRun {
					t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
				}
				saysEach(t, view.Result.Claims)
			})
			t.Run("the release", func(t *testing.T) {
				released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
				saysEach(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
			})

			rig.publisher.setAbsent(notify.RoleTopicPrefix + string(left.Token))
			rig.enqueue(t, record.RoleMessage{Role: string(left.Token), Body: "CI settled at the head"})
			rig.endsUndelivered(t, "for a claim left to its stopped task's restart", 0, 0)
		})
	}
}

func TestProjectReleaseBootStartsTheArchitectOfATaskStoppedAtItsAcceptance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	architect := stoppedByRelease(t, claim.RoleArchitect)
	rig := newReleaseDeliveryRig(t, architect)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Accepting, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.records, issue, phase.Accepting); err != nil {
			return err
		}
		return rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed %s at the owner acceptance: %v", issue.Key, err)
	}
	openTree(t, rig.pool, "LEGION", issue.Tree)
	cfg := config.Config{Project: "LEGION", AdmissionCap: 2}
	engine, admission, handlers := composeWorkflow(rig.records, cfg, workflow.Config{Project: cfg.Project,
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, workflowtest.Core, rig.clock.Now, quietLogger())
	const task = "default"
	stop := intake.TaskStopped{Issue: issue.Key, Task: task, By: architect.Token, Generation: issue.Generation}
	if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", stop, engine); err != nil || result.Refusal != nil {
		t.Fatalf("the stop of the owner acceptance = %+v, %v; want it taken", result.Refusal, err)
	}
	var held *record.Issue
	var stopped claim.Role
	if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
			return err
		}
		stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held, task)
		return err
	}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || held.Hold.From != phase.Accepting || stopped != "" {
		t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held from accepting for its stopped task, at no role's step",
			issue.Key, held, stopped, err)
	}
	if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("deliver the stop's rows: %v", err)
	}

	machine := rig.supervise(t, architect)
	// The rig's supervisor keeps its claims in memory (outboxClaimStore), where the release reads them, while the
	// forecast and the boot read the claims table. In the daemon both are the one claims table, and the release's stop
	// set is read from it (store.projectReleaseStopSet), so the claim is there before the release: store the same claim
	// in the table too before the release.
	if _, err := rig.st.PutClaim(ctx, architect); err != nil {
		t.Fatalf("store the architect's claim as the release left it: %v", err)
	}
	// The daemon's outbox reads Dispatch through the client its boot lists issues with; the rig's outbox has none. Its
	// reads get the issue's row from the listing the boot reads below, and are recorded.
	subjectRow := dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.Status, Rank: issue.Rank, HandedOver: true,
		Labels: []string{"legion"}, ResolvedRepo: issue.Repo, LastSeq: 1}
	issueReads := &listedIssueReads{outboxDispatch: &outboxDispatch{}, project: issue.Project, rows: []dispatch.IssueSummary{subjectRow}}
	rig.runner.dispatch = issueReads
	stopSet := []store.ProjectReleaseClaim{{Token: architect.Token, Tree: architect.Tree, Issue: architect.Issue, Role: architect.Role,
		Session: architect.Session, State: supervise.StateWorking}}
	startsIt := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != 1 || lines[0].Token != architect.Token || lines[0].Ended != api.ReleasedClaimStopped || !lines[0].BootStarts {
			t.Errorf("the claim lines are %+v, want the architect's alone, ended project_release, which the next boot starts", lines)
		}
	}
	t.Run("the dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stopSet}}, rig.sup,
			&releasePods{})
		r.bootLeaves = rig.runner.bootLeaves
		view, dry, err := r.Start(ctx, time.Second, true)
		if err != nil || dry || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
		}
		startsIt(t, view.Result.Claims)
	})
	t.Run("the release", func(t *testing.T) {
		released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stopSet}
		startsIt(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
	})

	control := issue
	control.Key, control.Tree, control.Phase = "LEGION-209", "LEGION-209", phase.Admitted
	controlToken := mustClaimToken(t, control.Key, claim.RoleArchitect)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.records, control, control.Phase); err != nil {
			return err
		}
		if err := rig.records.PutSlot(ctx, tx, record.Slot{Issue: control.Key, Index: 1, AdmittedAt: rig.clock.Now()}); err != nil {
			return err
		}
		return rig.records.PutPhase(ctx, tx, record.PhaseRow{Issue: control.Key, Role: claim.RoleArchitect,
			Claim: controlToken, Entry: 2, EntryTask: "Take up the admitted root.", EntryRaisedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed the admitted root whose architect is owed an entry: %v", err)
	}
	openTree(t, rig.pool, cfg.Project, control.Tree)
	stoppedClaims, err := store.ReadOnly(ctx, rig.pool, "read batch of project-release-stopped claims", func(ctx context.Context, tx pgx.Tx) ([]record.SuspendedClaim, error) {
		return rig.records.ProjectReleasedClaims(ctx, tx, architect.Project)
	})
	if err != nil || len(stoppedClaims) != 1 || stoppedClaims[0].Token != architect.Token {
		t.Fatalf("release-stopped census = %+v, %v; want the accepting root architect", stoppedClaims, err)
	}
	for _, key := range []string{issue.Key, control.Key} {
		if before := startRequestsOf(t, rig.pool, key); len(before) != 0 {
			t.Fatalf("%s has a start before boot: %+v", key, before)
		}
	}
	boot := &workflowRuntime{pool: rig.pool, records: rig.records, bootStore: rig.st, dispatchProject: cfg.Project,
		engine: engine, admission: admission, handlers: handlers, log: quietLogger()}
	listed := []dispatch.IssueSummary{
		subjectRow,
		{Key: control.Key, Title: control.Title, Status: control.Status, Rank: control.Rank, HandedOver: true,
			Labels: []string{"legion"}, ResolvedRepo: control.Repo, LastSeq: 1},
	}
	boot.dispatch = &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, listing: listed}
	issueReads.listed(listed)
	boot.gatedSteps = engine.GatedSteps()
	boot.caughtUp = map[string]struct{}{caughtUpKey(control): {}}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		for _, item := range listed {
			if item.Key == key {
				return dispatch.WorkflowSnapshot{Issue: key, Project: cfg.Project, Revision: item.LastSeq,
					Status: item.Status, Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
			}
		}
		t.Errorf("native admission unexpectedly read %s", key)
		return dispatch.WorkflowSnapshot{}, nil
	}, func(string) {})
	if err := boot.reconcileTaskAdmissionAtBoot(ctx); err != nil {
		t.Fatalf("native startup admission: %v", err)
	}
	nativeControl := startRequestsOf(t, rig.pool, control.Key)
	nativeSubject := startRequestsOf(t, rig.pool, issue.Key)
	t.Logf("native startup listing included %d issues, produced %d admitted-root starts and %d accepting-root starts", len(listed), len(nativeControl), len(nativeSubject))
	if len(nativeControl) != 1 || nativeControl[0].Entry != 2 {
		t.Fatalf("native startup did not produce the admitted architect control at entry 2: %+v", nativeControl)
	}
	if err := boot.booted(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := boot.repairOwnersAcceptances(ctx); err != nil {
		t.Fatalf("repair owner acceptances: %v", err)
	}
	controlStarts := startRequestsOf(t, rig.pool, control.Key)
	starts := startRequestsOf(t, rig.pool, issue.Key)
	t.Logf("release-stopped claims: %+v; starts of the admitted root: %+v; starts of the accepting root: %+v",
		stoppedClaims, controlStarts, starts)
	if len(controlStarts) != 1 || controlStarts[0].Entry != 2 {
		t.Fatalf("the boot's starts of the admitted root = %+v, want one start for architect entry 2", controlStarts)
	}
	if of, err := controlStarts[0].ClaimOf(architect.Project, control.Key); err != nil || of != controlToken {
		t.Fatalf("the admitted root's start resolves to %s, %v, want %s", of, err, controlToken)
	}
	if len(starts) != 1 || !starts[0].RuleResume {
		t.Fatalf("the boot's starts of the accepting root = %+v, want one architect start resumed by rule", starts)
	}
	if of, err := starts[0].ClaimOf(architect.Project, issue.Key); err != nil || of != architect.Token {
		t.Fatalf("the accepting root's start resolves to %s, %v, want %s", of, err, architect.Token)
	}

	topic := notify.RoleTopicPrefix + string(architect.Token)
	rig.publisher.setAbsent(topic)
	readsBefore := issueReads.readsOf(issue.Key)
	rig.enqueue(t, record.RoleMessage{Role: string(architect.Token), Body: "CI settled at the head"})
	rig.sup.deps.Conns.(*fake.Conns).Register(architect.Token, fake.NewConn())
	rig.waits(t, "while the boot's start brings the architect back")
	if got := machine.Claim(); got.State != supervise.StateLaunching {
		t.Fatalf("after the boot's start the architect is %s, want it launching", got.State)
	}
	if reads := issueReads.readsOf(issue.Key); reads <= readsBefore {
		t.Fatalf("the outbox launched the architect with %d reads of %s from Dispatch since the boot, want the reads its start makes",
			reads-readsBefore, issue.Key)
	}
	rig.register(t, machine, architect)
	rig.ready(t, machine, architect)
	rig.publisher.setAbsent()
	rig.run(t)
	if attempts, delivered := rig.publisher.snapshot(); attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
		t.Fatalf("once the architect is back: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
	}
	if left := outboxRows(t, rig.pool); left != 0 {
		t.Fatalf("once the architect is back: outbox rows left = %d, want the row finished", left)
	}
}
