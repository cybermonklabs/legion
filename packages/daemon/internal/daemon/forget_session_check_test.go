package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestACheckStartAfterAForgetSpawnsANewSession(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records, root := record.NewStore(), checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, token := queuedImplementer(t, sup, root)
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
	spawned := rt.CallsOf("Spawn")[0].Spec
	got := machine.Claim()
	if got.LastStartRow != 57 || got.Pending == nil || got.Pending.LookID != checkLookID {
		t.Fatalf("after the check start the claim's last start is %d and its task %+v, want row 57 and the look's task", got.LastStartRow, got.Pending)
	}
	if got.Session != "" || got.Abandoned.Session != "ses_implementer" || !got.Abandoned.NoHandover {
		t.Fatalf("after the check start the claim records %q, abandoned %+v; want no session yet and the old one with no handover", got.Session, got.Abandoned)
	}

	addressing, err := AddressingFragment("legion", got, spawned.Repository, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	readyClaimAs(t, sup, token, claim.RoleImplementer, "ses_replacement")
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	prompts := conn.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, "Production check of "+root.Key) {
		t.Fatalf("the new session was sent %+v, want the look's task", prompts)
	}
	for channel, text := range map[string]string{"launch's addressing": addressing, "first task": prompts[0].Message} {
		if strings.Contains(text, "ses_implementer") || strings.Contains(text, "handoff-read") {
			t.Errorf("the %s after the forget leads to the session left behind:\n%s", channel, text)
		}
	}
}
