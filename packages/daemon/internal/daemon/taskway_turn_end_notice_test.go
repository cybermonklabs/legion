package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTheNoticeOfAnUnreadTaskDoesNotGoOutAgainAfterATurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, conn := readyExecutionWorker(t, rig, life.Epoch, "waits")
	c := machine.View().Claim
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(st.BindTaskProcess(ctx, launch, c.Generation), st.RecordTaskSession(ctx, launch, c.Session)); err != nil {
		t.Fatal(err)
	}
	rows, err := st.TaskProcessLaunches(ctx, worker, c.Generation)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the store holds the launches %+v, error %v, want one", rows, err)
	}
	registry := taskway.NewRegistry()
	registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, rig.sup.post, st, time.Now, quietLogger())
	told := func(turn string) {
		conn.SetStreaming(turn != "")
		runs.AgentStateTold(worker, "pod-1", 1, shimwire.LauncherChild{Generation: c.Generation, PID: 42,
			Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session, Turn: turn}})
	}
	told("")
	sent := make(chan notify.Message, 10)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: rig.project, releaseMark: &projectRelease{},
		log: quietLogger(), dispatch: &readTextDispatch{authority: startTaskAuthority{eligible: true, current: rows}},
		outbox: &outbox{supervisor: rig.sup, reportSender: func(_ context.Context, msg notify.Message) error {
			sent <- msg
			return nil
		}}}
	if err := decideAgentRuns(ctx, plan{agentRuns: runs}, rig.sup, w, st); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sent:
	case <-time.After(taskNoticeRetry):
		t.Fatal("a task waits for its agent, and no notice went out")
	}
	told("turn-1")
	if err := runs.TurnEnded(ctx, worker, "pod-1", shimwire.LauncherTurnEnded{ID: "turn-1", Generation: c.Generation, Session: c.Session,
		End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	told("")
	select {
	case msg := <-sent:
		t.Fatalf("the agent ran a turn and ended it with its task unread, and the daemon sent the notice again: %+v", msg)
	case <-time.After(3 * taskNoticePace):
	}
}
