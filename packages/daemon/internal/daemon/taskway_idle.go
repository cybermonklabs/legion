package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	idleBeforeQuestion = 30 * time.Second
	modelErrorRepeat   = time.Hour
)

var errNoLongerIdle = errors.New("the agent is no longer idle")

type taskwayTurnEnds interface {
	TurnEndOf(ctx context.Context, session, turn string) (shimwire.LauncherTurnEnded, bool, error)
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
	fails bool
}

func (r agentRest) had(row store.SavedTaskLaunch) bool {
	return r.fails || r.end.Launch != nil && r.end.Launch.BindingID == row.BindingID && r.end.Reason != launcherwire.EndReasonInterrupted
}

func (n *taskwayNotices) restOf(ctx context.Context, token claim.Token, run taskway.Run) (agentRest, error) {
	state, _ := n.agents.State(token)
	if state.Session == "" || state.Generation != run.Generation {
		n.atRest(token, "")
		return agentRest{}, nil
	}
	ended, saved, err := n.idle.ends.TurnEndOf(ctx, state.Session, state.Ended)
	if err != nil {
		return agentRest{}, fmt.Errorf("read the last ended turn of %s: %w", token, err)
	}
	end, present := ended.End, n.stands(token, state)
	failed := end.Reason == launcherwire.EndReasonFailed
	rest := agentRest{state: state, end: end, known: present && (saved || state.Ended == ""),
		fails: failed && len(end.Saved) == 0 && ended.Generation == run.Generation}
	itself := end.Reason == launcherwire.EndReasonCompleted || end.Reason == launcherwire.EndReasonInterrupted ||
		failed && !end.NextTry.After(n.now())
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
	snapshot, err := n.idle.snapshot(ctx, row.Issue)
	switch {
	case dispatch.Missing(err):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read whether %s owes the report of attempt %s: %w", token, row.Attempt, err)
	case !owesReport(snapshot, row):
		return true, nil
	case hasOpenWait(snapshot, token, row, n.now()):
		return false, nil
	case rest.fails:
		return n.tellOfModelError(ctx, token, row, rest)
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
	slot, _ := token.Slot()
	if err := n.idle.tellArchitect(ctx, issue, fmt.Sprintf("idle/%s/%s/%d", row.Issue, row.Attempt, row.Launch), fmt.Sprintf("The %s of %s is idle, and its task %s "+
		"(%s, attempt %s, launch %d) has no report and no declared wait. Legion asks for that only once in an attempt, and that was after an earlier turn. "+
		"Send the agent a message, or start the task again.", slot, issue, row.Task, row.Issue, row.Attempt, row.Launch)); err != nil {
		return false, fmt.Errorf("save the notice about an idle agent: %w", err)
	}
	return true, nil
}

func (n *taskwayNotices) tellOfModelError(ctx context.Context, token claim.Token, row store.SavedTaskLaunch, rest agentRest) (settled bool, err error) {
	issue, held := token.IssueKey()
	if !held {
		return true, nil
	}
	now, early := n.now(), false
	n.update(token, row.TaskLaunch, func(s *taskNoticeState) { early = now.Before(s.failed.Add(modelErrorRepeat)) })
	if early || !n.stands(token, rest.state) {
		return false, nil
	}
	task := fmt.Sprintf("%s (%s, attempt %s, launch %d)", row.Task, row.Issue, row.Attempt, row.Launch)
	slot, _ := token.Slot()
	text := fmt.Sprintf("The last turn of the %s of %s ended in a model error, and Legion starts no new turn for it. Its task %s has no report and no declared wait. "+
		"When the model works again, send the agent a message, or start the task again.", slot, issue, task)
	if slot == claim.Agent(claim.RoleArchitect) {
		text = fmt.Sprintf("Your last turn ended in a model error, and your task %s has no report and no declared wait. "+
			"Look at what that turn already did, and go on with the work.", task)
	}
	if failure := rest.end.Error; failure != nil {
		text += " The error: " + storetext.FarSideError(strings.TrimSpace(failure.Code+" "+failure.Message))
	}
	if err := n.idle.tellArchitect(ctx, issue, fmt.Sprintf("model-error/%s/%s/%d/%s", row.Issue, row.Attempt, row.Launch, rest.end.Turn), text); err != nil {
		return false, fmt.Errorf("save the notice about a model error: %w", err)
	}
	n.update(token, row.TaskLaunch, func(s *taskNoticeState) { s.failed = now })
	return true, nil
}

func owesReport(snapshot dispatch.WorkflowSnapshot, row store.SavedTaskLaunch) bool {
	attempt, found := taskAttemptOf(snapshot, row.Attempt)
	return found && attempt.Current && attempt.TeamRun == row.TeamRun && (attempt.Report == nil || attempt.Report.Status == report.Returned) &&
		!slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number > row.Launch || launch.Number == row.Launch && (launch.Retired || launch.EndedAt != nil)
		})
}

func hasOpenWait(snapshot dispatch.WorkflowSnapshot, token claim.Token, row store.SavedTaskLaunch, now time.Time) bool {
	if slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool { return standsFor(wait, row) }) {
		return true
	}
	slot, _ := token.Slot()
	return slot == claim.Agent(claim.RoleArchitect) &&
		slices.ContainsFunc(personWaits(snapshot, now), func(wait personWait) bool { return wait.source == 0 })
}

func (n *taskwayNotices) askOnce(ctx context.Context, row store.SavedTaskLaunch) error {
	return n.say(ctx, row, "report-missing", "legion-task-report/"+row.Issue+"/"+row.Attempt,
		fmt.Sprintf("You are idle, and your task %s of %s (attempt %s, launch %d) has no report and no declared wait.\n"+
			"If the work is done, run `dispatch start-task` first, and then report as the end of that text says. "+
			"If you wait for something, declare the wait as your role's instructions say. Otherwise go on with the work.\n"+
			"Legion asks this once. When you are idle again without a report or a declared wait, the architect of %s hears of it.",
			row.Task, row.Issue, row.Attempt, row.Launch, row.Issue))
}

func (n *taskwayNotices) say(ctx context.Context, row store.SavedTaskLaunch, kind, key, text string) error {
	if n.send == nil {
		return fmt.Errorf("the daemon cannot send %s a message without a session sender", row.Session)
	}
	payload, err := json.Marshal(taskWaitingNotice{Kind: kind, Issue: row.Issue, Task: row.Task, Attempt: row.Attempt, Launch: row.Launch})
	if err != nil {
		return err
	}
	return n.send(ctx, notify.Message{Target: row.Session, SourceSession: dispatch.DaemonSession(n.project), Payload: string(payload),
		IdempotencyKey: key, LiveOnly: true, Text: text})
}
