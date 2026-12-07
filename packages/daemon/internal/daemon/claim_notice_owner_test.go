package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Each notice the daemon writes about a claim's step, or about a task, names the owner of that
// step's task where it is a part's, the sub-owner of the task the part is a part of
// (workflow.ClaimNoticeTo, workflow.NoticeTo, read in the transaction that writes the row), and
// names none for a task of the top level, whose notice goes to the issue's architect by the owner
// walk as before parts: the stall backstop's worker-stalled (enqueueStallNotice), the background
// work that holds a phase task's adoption (adoptionBackgroundStalled), the refused start of a next
// change's working copy (startAtRefused), a run of provider errors (providerErrorRunReached), a
// hook's prompt that ended undelivered (tellHookPromptUndelivered) and a join of a task's needs
// that cannot end (joinCannotEnd). Task f names a sub-owner and its part f1 runs its tester, and
// the task top, of the top level, runs its implementer, on LEGION-2.
//
// The control is each writer naming no claim, as before this change (the plan's enqueue, and each
// row built before its transaction with no owner read): every notice of the tester's case names
// none, and that case fails.
func TestEachDaemonNoticeAboutAPartsStepNamesItsTasksSubOwner(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-1", "LEGION-2"
	for _, tc := range []struct {
		name string
		role claim.Role
		task string
		want claim.Token
	}{
		{name: "the tester of the part f1", role: claim.RoleTester, task: "f1", want: "legion-legion-legion-2-sub-owner-f"},
		{name: "the implementer of the task top", role: claim.RoleImplementer, task: "top"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := seedPartOwnerTree(t, pool, records, root, child)
			log := quietLogger()
			projected := projectRecords{Store: records, project: "LEGION", log: log}
			engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log)
			admission := admit.New(projected, engine, 1, "LEGION", log)
			w := &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine,
				handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", log: log}
			c := supervise.Claim{Token: mustClaimToken(t, child, tc.role), Project: "legion", Tree: root, Issue: child, Role: tc.role, Generation: 1}

			s := &supervision{log: log, plan: plan{clock: stillClock{}, enqueueAbout: w.enqueueOutboxAbout}}
			if written, err := s.enqueueStallNotice(ctx, c, supervise.StallBackstopStop{}, "the agent stopped stepping"); err != nil || !written {
				t.Fatalf("the stall notice: written %t, %v; want it written", written, err)
			}
			if written, err := (plan{enqueueAbout: w.enqueueOutboxAbout}).adoptionBackgroundStalled(ctx, c, supervise.AdoptionBackgroundStall{
				AdoptionBackgroundHold: supervise.AdoptionBackgroundHold{Holder: mustClaimToken(t, child, claim.RoleReviewer), HolderGeneration: 1,
					Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
				DeliveryID: "outbox:1", Phase: phase.Testing, Age: 4 * time.Hour,
			}); err != nil || !written {
				t.Fatalf("the adoption notice: written %t, %v; want it written", written, err)
			}
			if err := w.startAtRefused(ctx, c, startAtRefusedTask, startAtRefusal); err != nil {
				t.Fatalf("the refused start's notice: %v", err)
			}
			w.providerErrorRunReached(c, "6 turns in a row ended in a provider error")
			testwait.Eventually(t, "the provider-errors notice to commit", func() bool {
				return len(noticesOfKind(t, pool, child, record.ProviderErrorsNotice)) == 1
			})
			r := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: projected, project: "legion", now: time.Now}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.tellHookPromptUndelivered(ctx, tx, child, record.HookPrompt{Hook: "work-back", Role: tc.role, From: phase.Testing,
					To: phase.Implementing, Count: 1, Prompt: "Look again.", Claim: c.Token}, "its claim failed")
				return err
			}); err != nil {
				t.Fatalf("the undelivered hook prompt: %v", err)
			}
			if err := r.joinCannotEnd(ctx, record.OutboxRow{}, issue, record.PlanTask{Task: tc.task},
				&needBranchMissing{need: "need", branch: "legion/LEGION-2.need", err: errors.New("404")}); err == nil {
				t.Fatal("the join that cannot end answered nil, want its row's failure")
			}

			for _, kind := range []record.NoticeKind{"worker-stalled", record.WorkerBackgroundStalledNotice, "next-change-workspace",
				record.ProviderErrorsNotice, record.HookPromptUndeliveredNotice, record.TaskJoinFailedNotice} {
				if got := noticesOfKind(t, pool, child, kind); len(got) != 1 || got[0].To != tc.want {
					t.Errorf("the %s notices of %s are %+v, want one naming %q", kind, child, got, tc.want)
				}
			}
		})
	}
}

// seedPartOwnerTree records root and its child child, both in testing, and the child's plan: task f
// names a sub-owner and stands waiting, its part f1 runs its tester, and the task top, of the top
// level, runs its implementer. It answers the child as it was recorded.
func seedPartOwnerTree(t *testing.T, pool *store.Pool, records record.Store, root, child string) record.Issue {
	t.Helper()
	var recorded record.Issue
	for _, member := range []struct{ key, parent string }{{root, ""}, {child, root}} {
		issue := record.Issue{Key: member.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root,
			Title: member.key, Phase: phase.Testing, Generation: 1, Status: "in_progress"}
		if member.parent != "" {
			issue.Parent = new(member.parent)
		}
		putOutboxIssue(t, pool, records, issue)
		recorded = issue
	}
	v := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, child, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	atStep1 := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	tasks := []record.PlanTask{
		{Issue: child, Generation: 1, Task: "f", PlanVersion: 1, BlockText: "Do f.", OwnerRole: "architect", State: record.TaskWaiting},
		{Issue: child, Generation: 1, Task: "f1", PlanVersion: 1, BlockText: "Do f1.", PartOf: "f", State: record.TaskRunning, Place: atStep1},
		{Issue: child, Generation: 1, Task: "top", PlanVersion: 1, BlockText: "Do top.", State: record.TaskRunning, Place: atStep1},
	}
	steps := []record.PlanStep{
		{Issue: child, Generation: 1, Task: "f1", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		{Issue: child, Generation: 1, Task: "top", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error { return records.PutPlan(ctx, tx, v, tasks, steps) }); err != nil {
		t.Fatalf("record the plan of %s: %v", child, err)
	}
	return recorded
}
