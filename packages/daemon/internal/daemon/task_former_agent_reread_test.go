package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// issueReads gives each read of an issue to a test, and a workflow that has nothing to apply.
type issueReads struct {
	dispatch.TaskIssueClient
	read chan string
}

func (c issueReads) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	c.read <- issue
	return dispatch.WorkflowSnapshot{Issue: issue, Project: "OTHER"}, nil
}

// readsOfStates has a queue of issues whose reads come from the states of launchers alone. The token is of an agent of
// custodyTestIssue.
func readsOfStates(t *testing.T) (*taskwayRuns, *taskIssueQueue, issueReads, claim.Token) {
	t.Helper()
	p, sup, w, st, token := decideRig(t)
	w.log, w.issueReconcileWake = quietLogger(), make(chan struct{}, 1)
	client := issueReads{read: make(chan string, 4)}
	queue, err := newTaskIssueQueue(w, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	queue.life = t.Context()
	w.taskIssues = queue
	if err := decideAgentRuns(t.Context(), p, sup, w, st); err != nil {
		t.Fatal(err)
	}
	return p.agentRuns, queue, client, token
}

func TestTheStateOfTheControllerReadsNoIssue(t *testing.T) {
	t.Parallel()
	_, _, w, _, _ := decideRig(t)
	logs := &syncBuffer{}
	w.log = slog.New(slog.NewTextHandler(logs, nil))
	queue, err := newTaskIssueQueue(w, issueReads{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	queue.life, w.taskIssues = t.Context(), queue
	w.wakeTaskClaimSlot(t.Context(), supervise.Claim{Token: claim.ControllerToken(w.projectID), Role: claim.RoleController})
	if logs.String() != "" {
		t.Errorf("the controller has no issue, and the log says:\n%s", logs)
	}
}

// The issue of a task whose former agent is busy is owed a read on a timer that grows to ten minutes. The
// launcher tells its state at each turn's end and on a new connection, and the daemon reads then, also
// when the launcher holds no agent any more.
func TestTheStateOfAnAgentReadsTheIssueThatWaitsForItsEndAgain(t *testing.T) {
	t.Parallel()
	runs, queue, client, token := readsOfStates(t)
	other, err := claim.AgentToken(queue.work.projectID, "LEGION-999", "agent-one")
	if err != nil {
		t.Fatal(err)
	}
	queue.deferRead(intake.IssueHint{Issue: custodyTestIssue})

	runs.AgentStateTold(other, "pod-2", 1, agentChild(1, ""))
	runs.AgentStateTold(token, "pod-1", 1, shimwire.LauncherChild{})
	if issue := testwait.Receive(t, "the read of the issue", client.read); issue != custodyTestIssue {
		t.Fatalf("the daemon read %s, want %s, the one that waits", issue, custodyTestIssue)
	}
	testwait.Eventually(t, "the read to be owed no more", func() bool { return !queue.owesRetry() })

	queue.deferRead(intake.IssueHint{Issue: custodyTestIssue})
	runs.AgentStateTold(token, "pod-1", 1, agentChild(1, ""))
	testwait.Receive(t, "the read of the issue after the state of a running agent", client.read)
	testwait.Eventually(t, "the second read to be owed no more", func() bool { return !queue.owesRetry() })

	runs.AgentStateTold(token, "pod-1", 1, agentChild(1, "turn-1"))
	select {
	case issue := <-client.read:
		t.Fatalf("the daemon read %s again, and no read was owed", issue)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestTheStateOfAnAgentReadsTheIssueOfAnotherTeamWhoseTaskItDoes(t *testing.T) {
	t.Parallel()
	runs, queue, client, token := readsOfStates(t)
	const source = "LEGION-999"
	queue.trackOutsideIssue(source, custodyTestIssue)
	queue.deferRead(intake.IssueHint{Issue: source})
	runs.AgentStateTold(token, "pod-1", 1, shimwire.LauncherChild{})
	if issue := testwait.Receive(t, "the read of the issue that has the task", client.read); issue != source {
		t.Fatalf("the daemon read %s, want %s", issue, source)
	}
}
