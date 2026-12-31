package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	idleBeforeQuestion = 30 * time.Second
	longestModelError  = 500
)

var errNoLongerIdle = errors.New("the agent is no longer idle")

type taskwayTurnEnds interface {
	TurnEndOf(ctx context.Context, session, turn string) (shimwire.LauncherTurnEnd, bool, error)
	AskedForReport(ctx context.Context, launch claim.TaskLaunch, turn string, still func() error) (bool, error)
	TakenWaits(ctx context.Context, session string) (map[string]store.TakenWait, error)
	PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error)
}

type idleAgents struct {
	connection    func(claim.Token) (sequence uint64, connected bool)
	ends          taskwayTurnEnds
	snapshot      func(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error)
	endWait       func(ctx context.Context, issue, id string, proof report.TaskWaitProof) (report.TaskWait, error)
	tellArchitect func(ctx context.Context, issue, key, reason string) error
	tellOfModel   func(ctx context.Context, issue string, role claim.Role, key, reason string) error
}

type restSince struct {
	turn string
	at   time.Time
}

type agentRest struct {
	state taskway.AgentState
	end   shimwire.LauncherTurnEnd
	known bool
	idle  bool
}

func (r agentRest) had(row store.SavedTaskLaunch) bool {
	return r.end.Launch != nil && r.end.Launch.BindingID == row.BindingID && r.end.Reason != launcherwire.EndReasonInterrupted
}

func (r agentRest) failed() bool {
	return r.end.Reason == launcherwire.EndReasonFailed && r.end.NextTry.IsZero()
}

func (n *taskwayNotices) restOf(ctx context.Context, token claim.Token, run taskway.Run) (agentRest, error) {
	state, _ := n.agents.State(token)
	if state.Session == "" || state.Generation != run.Generation {
		n.atRest(token, "")
		return agentRest{}, nil
	}
	end, saved, err := n.idle.ends.TurnEndOf(ctx, state.Session, state.Ended)
	if err != nil {
		return agentRest{}, fmt.Errorf("read the last ended turn of %s: %w", token, err)
	}
	present := n.stands(token, state)
	rest := agentRest{state: state, end: end, known: present && (saved || state.Ended == "")}
	itself := end.Reason == launcherwire.EndReasonCompleted || end.Reason == launcherwire.EndReasonInterrupted || rest.failed()
	if !saved || !itself || state.Turn != "" || !present {
		n.atRest(token, "")
		return rest, nil
	}
	rest.idle = n.atRest(token, end.Turn) >= idleBeforeQuestion
	return rest, nil
}

func (n *taskwayNotices) stands(token claim.Token, state taskway.AgentState) bool {
	now, _ := n.agents.State(token)
	connection, connected := n.idle.connection(token)
	return now == state && connected && connection == state.Connection
}

func (n *taskwayNotices) atRest(token claim.Token, after string) time.Duration {
	now := n.now()
	n.mu.Lock()
	defer n.mu.Unlock()
	switch since, held := n.rests[token]; {
	case after == "":
		delete(n.rests, token)
	case held && since.turn == after:
		return now.Sub(since.at)
	default:
		n.rests[token] = restSince{turn: after, at: now}
	}
	return 0
}

func (n *taskwayNotices) askForReport(ctx context.Context, token claim.Token, row store.SavedTaskLaunch, rest agentRest) error {
	if !rest.idle {
		return nil
	}
	settled, err := n.tellOfNoReport(ctx, token, row, rest)
	now := n.now()
	n.update(token, row.TaskLaunch, func(s *taskNoticeState) {
		switch {
		case err != nil:
			s.nextAt = now.Add(taskNoticeFirstRepeat)
		case settled:
			s.settled = rest.end.Turn
		default:
			s.later(now)
		}
	})
	return err
}

func (n *taskwayNotices) tellOfNoReport(ctx context.Context, token claim.Token, row store.SavedTaskLaunch, rest agentRest) (settled bool, err error) {
	slot, _ := token.Slot()
	if slot == claim.Agent(claim.RoleArchitect) && !rest.failed() {
		return true, nil
	}
	snapshot, err := n.idle.snapshot(ctx, row.Issue)
	switch {
	case dispatch.Missing(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read whether %s owes the report of attempt %s: %w", token, row.Attempt, err)
	case !owesReport(snapshot, row):
		return true, nil
	case hasOpenWait(snapshot, row):
		return false, nil
	case rest.failed():
		return true, n.tellOfFailedModel(ctx, token, row, rest, rest.end.Turn, "Legion starts no new turn for it. Send the agent a message, or start the task again.")
	}
	first, err := n.idle.ends.AskedForReport(ctx, row.TaskLaunch, rest.end.Turn, func() error {
		if !n.stands(token, rest.state) {
			return errNoLongerIdle
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoLongerIdle):
		return false, nil
	case err != nil:
		return false, err
	case first:
		return true, n.askOnce(ctx, row)
	}
	issue, held := token.IssueKey()
	if !held {
		return true, nil
	}
	if err := n.idle.tellArchitect(ctx, issue, fmt.Sprintf("idle/%s/%s/%s", row.Issue, row.Attempt, rest.end.Turn), fmt.Sprintf("The %s of %s is idle, and its task %s "+
		"(%s, attempt %s, launch %d) has no report and no declared wait. Legion sends an agent at most one question about that in an attempt, and none from now on. "+
		"Send the agent a message, or start the task again.", slot, issue, row.Task, row.Issue, row.Attempt, row.Launch)); err != nil {
		return false, fmt.Errorf("save the notice about an idle agent: %w", err)
	}
	return true, nil
}

func (n *taskwayNotices) tellOfFailedModel(ctx context.Context, token claim.Token, row store.SavedTaskLaunch, rest agentRest, once, next string) error {
	said := "the agent program named no reason"
	if failure := rest.end.Error; failure != nil && failure.Message != "" {
		said = redact.Runes(storetext.FarSideText(failure.Message), longestModelError)
	}
	n.log.Warn("taskway: the model of an agent failed, and its launcher tries no more", "claim", token, "issue", row.Issue, "task", row.Task,
		"attempt", row.Attempt, "launch", row.Launch, "turn", rest.end.Turn, "error", said)
	slot, _ := token.Slot()
	issue, held := token.IssueKey()
	if !held {
		return nil
	}
	if err := n.idle.tellOfModel(ctx, issue, claim.Role(slot), fmt.Sprintf("%s/%s/%s", row.Issue, row.Attempt, once), fmt.Sprintf("The model of the %s of %s failed, "+
		"and the new tries failed too or cannot help. Its task %s (%s, attempt %s, launch %d) stands still. %s The error: %s",
		slot, issue, row.Task, row.Issue, row.Attempt, row.Launch, next, said)); err != nil {
		return fmt.Errorf("save the notice about a failed model: %w", err)
	}
	return nil
}

func (n *taskwayNotices) heldAfterFailure(ctx context.Context, token claim.Token, row store.SavedTaskLaunch, rest agentRest) (held bool, err error) {
	if rest.end.Reason != launcherwire.EndReasonFailed {
		return false, nil
	}
	now, heard := n.now(), false
	n.update(token, row.TaskLaunch, func(s *taskNoticeState) {
		if tried := rest.end.NextTry.Add(taskNoticeFirstRepeat); !rest.failed() && now.Before(tried) {
			held, s.nextAt = true, tried
		}
		heard = s.settled == rest.end.Turn
	})
	if held || heard || !rest.failed() {
		return held, nil
	}
	if !rest.idle {
		return true, nil
	}
	err = n.tellOfFailedModel(ctx, token, row, rest, fmt.Sprintf("launch-%d", row.Launch), "It has not read that task, and Legion tells it of the task again every few minutes.")
	n.update(token, row.TaskLaunch, func(s *taskNoticeState) {
		if err != nil {
			s.nextAt = now.Add(taskNoticeFirstRepeat)
			return
		}
		s.settled, s.gap, s.nextAt = rest.end.Turn, taskNoticeLongest, now.Add(taskNoticeLongest)
	})
	return true, err
}

func owesReport(snapshot dispatch.WorkflowSnapshot, row store.SavedTaskLaunch) bool {
	attempt, found := taskAttemptOf(snapshot, row.Attempt)
	return found && attempt.Current && attempt.TeamRun == row.TeamRun && (attempt.Report == nil || attempt.Report.Status == report.Returned) &&
		!slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number > row.Launch || launch.Number == row.Launch && (launch.Retired || launch.EndedAt != nil)
		})
}

func hasOpenWait(snapshot dispatch.WorkflowSnapshot, row store.SavedTaskLaunch) bool {
	return slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool { return standsFor(wait, row) })
}

func (n *taskwayNotices) askOnce(ctx context.Context, row store.SavedTaskLaunch) error {
	if n.send == nil {
		return fmt.Errorf("the daemon cannot ask %s for its report without a session sender", row.Session)
	}
	payload, err := json.Marshal(taskWaitingNotice{Kind: "report-missing", Issue: row.Issue, Task: row.Task,
		Attempt: row.Attempt, Launch: row.Launch})
	if err != nil {
		return err
	}
	return n.send(ctx, notify.Message{Target: row.Session, SourceSession: dispatch.DaemonSession(n.project), Payload: string(payload),
		IdempotencyKey: "legion-task-report/" + row.Issue + "/" + row.Attempt, LiveOnly: true,
		Text: fmt.Sprintf("You are idle, and your task %s of %s (attempt %s, launch %d) has no report and no declared wait.\n"+
			"If the work is done, run `dispatch start-task` first, and then report as the end of that text says. "+
			"If you wait for something, declare the wait as your role's instructions say. Otherwise go on with the work.\n"+
			"Legion asks this once. When you are idle again without a report or a declared wait, the architect of %s hears of it.",
			row.Task, row.Issue, row.Attempt, row.Launch, row.Issue)})
}
