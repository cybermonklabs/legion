package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type Pods interface {
	ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error)
	ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error)
	MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error)
	VolumeNoticeCounts(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int) (store.VolumeNoticeCounts, error)
	RecordVolumeNotice(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int, at time.Time) (int, error)
}

func wakeRow(issue record.Issue, role claim.Role, kind, detail, task string) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.GenerationOf("start", role), Task: task,
		WakeKind: kind, WakeDetail: detail}
}

func (e *Engine) listenerWake(ctx context.Context, tx pgx.Tx, fact intake.ListenerWake) (intake.Result, error) {
	unknown := intake.Result{Unspent: fact.NamesSession()}
	if e.cfg.Pods == nil {
		return unknown, nil
	}
	name, readNamed := fact.Role, e.cfg.Pods.ClaimByToken
	switch fact.Kind {
	case intake.ListenerWakeAgent, intake.ListenerWakeFollowed:
		name, readNamed = fact.Session, e.cfg.Pods.ClaimBySession
	case intake.ListenerWakeRole:
	default:
		return intake.Result{}, nil
	}
	named, found, err := readNamed(ctx, tx, name)
	if err != nil {
		return intake.Result{}, err
	}
	if !found {
		return unknown, nil
	}
	if err := e.markMessage(ctx, tx, named.Token, fact.At); err != nil {
		return intake.Result{}, err
	}
	// The quiet decision of the agent's actor takes the wake: the wake's transaction writes it into the actor's owner
	// record, so that an actor that sleeps, or is in a transition, resumes, also after the daemon stops. The key is the
	// one that the quiet decision keys the actor by: the issue of an issue role, or the controller's claim token.
	key, ok := runtime.QuietKey(named.Token)
	if ok && e.cfg.IssueWake != nil {
		if err := e.cfg.IssueWake(ctx, tx, key); err != nil {
			return intake.Result{}, err
		}
		// The record of the wake, once its transaction commits: a reader ties the resume of a quiet actor ("actor
		// runtime: a quiet actor is resumed", with the same key) to the listener's wake report that owed it.
		kind, detail := wakeOfReport(fact)
		e.logOnCommit(ctx, QuietWakeRecord, "key", key, "token", string(named.Token), "kind", kind, "detail", detail,
			"report", fact.Report, "at", fact.At, "kept", fact.Kept)
	}
	if woke, err := e.sessionWake(ctx, tx, named, fact); err != nil || woke {
		return intake.Result{}, err
	}
	if fact.Kind == intake.ListenerWakeRole {
		return intake.Result{}, e.retroWake(ctx, tx, named)
	}
	return intake.Result{}, nil
}

// QuietWakeRecord is the log record of a listener's wake that the quiet decision of an actor takes (listenerWake).
const QuietWakeRecord = "wake: a listener wake reaches the quiet decision of an actor"

func (e *Engine) KnowsSession(ctx context.Context, tx pgx.Tx, session string) (bool, error) {
	if e.cfg.Pods == nil {
		return false, nil
	}
	_, found, err := e.cfg.Pods.ClaimBySession(ctx, tx, session)
	return found, err
}

func (e *Engine) sessionWake(ctx context.Context, tx pgx.Tx, held supervise.Claim, fact intake.ListenerWake) (bool, error) {
	if held.Role != claim.RoleArchitect || held.State != supervise.StateQueued || held.Session == "" || held.ProjectReleased() ||
		!claim.IsTreeRoot(held.Issue, held.Tree) {
		return false, nil
	}
	if held.StopHolds() {
		kind, detail := wakeOfReport(fact)
		e.logOnCommit(ctx, "wake: a message to the root architect a person or the controller stopped starts nothing; the stop holds until an asked retry or a new start",
			"issue", held.Issue, "architect", held.Token, "kind", kind, "detail", detail)
		return true, nil
	}
	root, err := e.store.Issue(ctx, tx, held.Issue)
	if err != nil || root == nil {
		return false, err
	}
	if !record.InWorkflow(*root) || root.Lingers() {
		return false, nil
	}
	own, err := stepClaim(*root, root.Key, claim.RoleArchitect)
	if err != nil || own != held.Token {
		return false, err
	}
	run, err := e.store.RoleRun(ctx, tx, held.Token, *root, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	kind, detail := wakeOfReport(fact)
	if run.StartQueued() {
		e.logOnCommit(ctx, "wake: the root architect is coming back on a start already queued; this wake takes nothing",
			"issue", root.Key, "kind", kind, "detail", detail)
		return true, nil
	}
	e.logOnCommit(ctx, "wake: a message to the root architect whose session ended starts it again",
		"issue", root.Key, "architect", held.Token, "kind", kind, "detail", detail)
	return true, e.enqueue(ctx, tx, root.Key, SessionWakeRow(*root, kind, detail))
}

func wakeOfReport(fact intake.ListenerWake) (kind, detail string) {
	switch fact.Kind {
	case intake.ListenerWakeAgent:
		return pods.WakeAgentMessage, fact.Session
	case intake.ListenerWakeFollowed:
		return pods.WakeFollowedTopic, fact.Topic
	}
	return pods.WakeRoleMessage, fact.Role
}

func SessionWakeTask(kind, detail string) string {
	sent := "somebody published a message to your role topic (" + detail + ")"
	switch kind {
	case pods.WakeAgentMessage:
		sent = "somebody sent a message to your session (" + detail + ")"
	case pods.WakeFollowedTopic:
		sent = "somebody published a message on a topic you follow (" + detail + ")"
	}
	return "Your session ended, and " + sent + " while no session held your role: this start is for that message. " +
		"Your session is as you left it. Envoy keeps a role message for one hour: a message kept for your role reaches this " +
		"session as an Envoy card that shows kept_at, possibly before this task."
}

func SessionWakeRow(root record.Issue, kind, detail string) record.SuperviseRequest {
	return wakeRow(root, claim.RoleArchitect, kind, detail, SessionWakeTask(kind, detail))
}

func (e *Engine) markMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) error {
	mark, err := e.cfg.Pods.MarkMessage(ctx, tx, token, at)
	if err != nil {
		return err
	}
	if notify := e.cfg.MessageMarked; notify != nil && !mark.IsZero() {
		pg.OnCommit(ctx, func() { notify(token, mark) })
	}
	return nil
}

func OpenStepsOf(issue record.Issue) []record.RunningStep {
	var open []record.RunningStep
	for _, step := range issue.Running {
		if issue.TakesWork(step) {
			open = append(open, step)
		}
	}
	return open
}

func RetroWakeOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, now time.Time) (retro *record.RunRetro, architect bool, err error) {
	open, err := records.OpenRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, false, err
	}
	for i := range open {
		if open[i].Agent == token {
			return &open[i], false, nil
		}
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil, false, nil
	}
	own, err := stepClaim(issue, issue.Key, claim.RoleArchitect)
	if err != nil || own != token {
		return nil, false, err
	}
	architect, err = records.TreeTakesRetroWake(ctx, tx, issue.Tree, now)
	return nil, architect, err
}
