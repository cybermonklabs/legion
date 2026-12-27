package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestACheckStartAfterAForgetSpawnsANewSession(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records, root := record.NewStore(), checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}
	if _, err := machine.ForgetSession(t.Context(), supervise.AskedByController, "ses_implementer"); err != nil {
		t.Fatal(err)
	}
	if calls := rt.Calls(); len(calls) != 0 {
		t.Fatalf("the forget made the runtime calls %+v, want none", calls)
	}

	if err := runner.execute(t.Context(), checkStart(t, root, 1)); err != nil {
		t.Fatalf("check start after the forget = %v, want the implementer started", err)
	}

	if spawns, resumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")); spawns != 1 || resumes != 0 {
		t.Fatalf("the check start made %d spawns and %d resumes, want one spawn and no resume", spawns, resumes)
	}
	got := machine.Claim()
	if got.LastStartRow != 57 || got.Pending == nil || got.Pending.LookID != checkLookID {
		t.Fatalf("after the check start the claim's last start is %d and its task %+v, want row 57 and the look's task", got.LastStartRow, got.Pending)
	}
	if got.Session != "" || got.Abandoned.Session != "ses_implementer" || !got.Abandoned.NoHandover {
		t.Fatalf("after the check start the claim records %q, abandoned %+v; want no session yet and the old one with no handover", got.Session, got.Abandoned)
	}
}
