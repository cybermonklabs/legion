package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

var errReleaseAdmitCrash = errors.New("daemon discarded after admitting the released claim")

type discardAfterReleaseAdmit struct {
	supervise.Store
	token claim.Token
}

func (s discardAfterReleaseAdmit) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	admitted, err := s.Store.AdmitClaim(ctx, c)
	if err == nil && c.Token == s.token {
		panic(errReleaseAdmitCrash)
	}
	return admitted, err
}

func TestProjectReleaseBootRecoversQueuedClaimAfterAdmitCrash(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	architect := stoppedByRelease(t, claim.RoleArchitect)
	rig := newReleaseDeliveryRig(t, architect)
	issue := record.Issue{Key: architect.Issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: architect.Tree, Title: "Workflow", Phase: phase.Accepting, Generation: 2,
		Status: "in_progress", Rank: "U", HandedOver: true}
	control := issue
	control.Key, control.Tree, control.Phase = "LEGION-209", "LEGION-209", phase.Admitted
	controlToken := mustClaimToken(t, control.Key, claim.RoleArchitect)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		for slot, root := range []record.Issue{issue, control} {
			if _, err := seedIssueAt(ctx, tx, rig.records, root, root.Phase); err != nil {
				return err
			}
			if err := rig.records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: slot, AdmittedAt: rig.clock.Now()}); err != nil {
				return err
			}
		}
		return rig.records.PutPhase(ctx, tx, record.PhaseRow{Issue: control.Key, Role: claim.RoleArchitect,
			Claim: controlToken, Entry: 2, EntryTask: "Take up the admitted root.", EntryRaisedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed the acceptance and the admitted root: %v", err)
	}
	for _, root := range []record.Issue{issue, control} {
		openTree(t, rig.pool, issue.Project, root.Tree)
	}
	cfg := config.Config{Project: issue.Project, AdmissionCap: 2}
	engine, admission, handlers := composeWorkflow(rig.records, cfg, workflow.Config{Project: cfg.Project,
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, workflowtest.Core, rig.clock.Now, quietLogger())
	stop := intake.TaskStopped{Issue: issue.Key, Task: "default", By: architect.Token, Generation: issue.Generation}
	if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", stop, engine); err != nil || result.Refusal != nil {
		t.Fatalf("stop the accepting task: refusal %+v, error %v", result.Refusal, err)
	}
	held, err := store.ReadOnly(ctx, rig.pool, "read the acceptance held for the crash", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return rig.records.Issue(ctx, tx, issue.Key)
	})
	if err != nil || held == nil || !record.HeldAcceptanceArchitect(*held, claim.RoleArchitect) {
		t.Fatalf("read the accepting root after its task stopped: %+v, %v, want the architect held from acceptance", held, err)
	}
	generation := held.GenerationOf("start", claim.RoleArchitect)
	if generation == 0 {
		t.Fatal("the accepting root has no current start generation")
	}
	older := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
		Generation: generation - 1, Task: "An obsolete request"}
	if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("settle the rows from stopping the accepting task: %v", err)
	}
	if stored, err := rig.st.AdmitClaim(ctx, architect); err != nil {
		t.Fatalf("store the claim left by the release: %v", err)
	} else {
		architect = stored
	}
	listed := []dispatch.IssueSummary{
		{Key: issue.Key, Title: issue.Title, Status: issue.Status, Rank: issue.Rank, HandedOver: true,
			Labels: []string{"legion"}, ResolvedRepo: issue.Repo, LastSeq: 1},
		{Key: control.Key, Title: control.Title, Status: control.Status, Rank: control.Rank, HandedOver: true,
			Labels: []string{"legion"}, ResolvedRepo: control.Repo, LastSeq: 1},
	}
	board := releaseBootDispatch{bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, listing: listed,
		shown: make(map[string]dispatch.Issue, len(listed))}}
	for _, item := range listed {
		row := item.Issue()
		row.Project = cfg.Project
		board.shown[item.Key] = row
	}
	wire := func() *workflowRuntime {
		boot := &workflowRuntime{pool: rig.pool, records: rig.records, bootStore: rig.st, dispatchProject: cfg.Project,
			engine: engine, admission: admission, handlers: handlers, log: quietLogger(), gatedSteps: engine.GatedSteps(),
			dispatch: board, taskIssues: &taskIssueQueue{client: board}, now: rig.clock.Now,
			caughtUp: map[string]struct{}{caughtUpKey(control): {}}}
		onTheClaimsStore(rig.sup, rig.st, false)
		rig.sup.deps.CheckProcessStart = boot.checkArchitectProcessStart
		rig.runner.dispatch = board
		return boot
	}
	wire()
	rig.sup.deps.Store = discardAfterReleaseAdmit{Store: rig.st, token: architect.Token}
	if _, err := rig.sup.restore(ctx, []supervise.Claim{architect}); err != nil {
		t.Fatalf("restore the claim the release stopped: %v", err)
	}
	var ids [2]int64
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		for i := range ids {
			var err error
			ids[i], err = rig.records.EnqueueID(ctx, tx, mustOutboxRow(t, issue.Key, older, rig.clock.Now()))
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("queue the two older starts: %v", err)
	}
	first := claimedRow(t, rig.runner, ids[0])
	var interrupted any
	var executeErr error
	func() {
		defer func() { interrupted = recover() }()
		executeErr = rig.runner.execute(ctx, first)
	}()
	if interrupted != errReleaseAdmitCrash {
		if interrupted != nil {
			panic(interrupted)
		}
		t.Fatalf("the original row returned %v before reaching the committed admission", executeErr)
	}
	rig.sup.stop()

	rig.st = outboxTreeStore(t, rig.pool)
	claims, err := snapshotClaims(ctx, rig.st, architect.Project)
	if err != nil || len(claims) != 1 || claims[0].Token != architect.Token {
		t.Fatalf("read the reopened claim store: %+v, %v, want only %s", claims, err, architect.Token)
	}
	before := claims[0]
	if before.State != supervise.StateQueued || before.Generation != architect.Generation || before.LastStartRow != first.ID ||
		before.Locator != nil || len(before.BootTokenHash) != 0 {
		t.Fatalf("after the interruption: state=%s generation=%d last start=%d locator=%+v boot token recorded=%t, want queued generation %d for row %d without launch intent",
			before.State, before.Generation, before.LastStartRow, before.Locator, len(before.BootTokenHash) != 0, architect.Generation, first.ID)
	}
	if !before.ProjectReleaseStopped {
		t.Errorf("the committed queued admission of %s lost its release stop before the launch write", before.Token)
	}

	rig.boot(t, claims...)
	boot := wire()
	unfinished, err := rig.sup.restore(ctx, claims)
	if err != nil || len(unfinished) != 0 {
		t.Fatalf("restore after the interruption: unfinished launches %v, %v, want the queued claim", unfinished, err)
	}
	admission.UseTaskAdmission(board.WorkflowSnapshot, func(string) {})
	if err := boot.reconcileTaskAdmissionAtBoot(ctx); err != nil {
		t.Fatalf("reconcile admission at boot: %v", err)
	}
	if err := boot.catchUpAwaiting(ctx); err != nil {
		t.Fatalf("catch up at boot: %v", err)
	}
	if err := boot.booted(ctx, 2); err != nil {
		t.Fatalf("apply the next daemon boot: %v", err)
	}
	if err := boot.repairOwnersAcceptances(ctx); err != nil {
		t.Fatalf("repair owner acceptances: %v", err)
	}
	if starts := startRequestsOf(t, rig.pool, control.Key); len(starts) != 1 || starts[0].Entry != 2 {
		t.Errorf("boot queued %+v for %s, want one start at entry 2", starts, controlToken)
	}
	if starts := startRequestsOf(t, rig.pool, issue.Key); len(starts) != 2 ||
		starts[0].Generation != older.Generation || starts[1].Generation != older.Generation || starts[0].RuleResume || starts[1].RuleResume {
		t.Fatalf("boot queued %+v for %s, want the two original older requests", starts, architect.Token)
	}

	rig.sup.deps.Conns.(*fake.Conns).Register(architect.Token, fake.NewConn())
	rig.clock.advance(outboxLease + time.Microsecond)
	for _, id := range ids {
		row, found := outboxRowOf(t, rig.pool, id)
		if !found {
			t.Fatalf("original outbox row %d disappeared before replay", id)
		}
		if err := rig.runner.runRow(ctx, row); err != nil {
			t.Fatalf("replay original outbox row %d: %v", id, err)
		}
		if _, found := outboxRowOf(t, rig.pool, id); found {
			t.Errorf("original outbox row %d did not settle after replay", id)
		}
	}
	launches := 0
	for _, call := range rig.sup.deps.Runtime.(*fake.Runtime).Calls() {
		if call.Spec.Claim == architect.Token && (call.Method == "Spawn" || call.Method == "Resume") {
			launches++
		}
	}
	if launches != 1 {
		t.Errorf("boot started %s %d times, want one runtime start", architect.Token, launches)
	}
	after, found, err := rig.st.ReadClaim(ctx, architect.Token)
	if err != nil || !found || after.State != supervise.StateLaunching || after.Generation != architect.Generation+1 ||
		after.LastStartRow != first.ID || after.Locator == nil || after.ProjectReleaseStopped || after.Pending != nil {
		t.Errorf("after replay: state=%s generation=%d last start=%d locator=%+v release stop=%t pending=%+v found=%t error=%v, want one launch from row %d carrying no obsolete task",
			after.State, after.Generation, after.LastStartRow, after.Locator, after.ProjectReleaseStopped, after.Pending, found, err, first.ID)
	}
}
