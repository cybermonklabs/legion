package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func wakeRow(issue record.Issue, role claim.Role, kind, detail, task string, deliveries ...string) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.GenerationOf("start", role), Task: task,
		WakeKind: kind, WakeDetail: detail, Deliveries: record.StartDeliveries(deliveries...)}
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
	if named.Role == claim.RoleArchitect && claim.IsTreeRoot(named.Issue, named.Tree) {
		if err := record.LockArchitectStartCauses(ctx, tx, named.Token); err != nil {
			return intake.Result{}, err
		}
		if fact.Kept && len(fact.Messages) > 0 {
			fact.Messages, err = record.UnlinkedStartDeliveries(ctx, tx, named.Token, fact.Messages)
			if err != nil || len(fact.Messages) == 0 {
				return intake.Result{}, err
			}
		}
	}
	if err := e.markMessage(ctx, tx, named.Token, fact.At); err != nil {
		return intake.Result{}, err
	}
	if !fact.Kept {
		fact.Messages = nil
	}
	if woke, err := e.sessionWake(ctx, tx, named, fact); err != nil || woke {
		return intake.Result{}, err
	}
	if fact.Kind == intake.ListenerWakeRole {
		return intake.Result{}, e.retroWake(ctx, tx, named, fact.Messages...)
	}
	return intake.Result{}, nil
}

func (e *Engine) KnowsSession(ctx context.Context, tx pgx.Tx, session string) (bool, error) {
	if e.cfg.Pods == nil {
		return false, nil
	}
	_, found, err := e.cfg.Pods.ClaimBySession(ctx, tx, session)
	return found, err
}

func (e *Engine) sessionWake(ctx context.Context, tx pgx.Tx, held supervise.Claim, fact intake.ListenerWake) (bool, error) {
	if held.Role != claim.RoleArchitect || held.Session == "" || held.ProjectReleased() ||
		!claim.IsTreeRoot(held.Issue, held.Tree) {
		return false, nil
	}
	if held.State != supervise.StateQueued && (held.LastStartRow == 0 || len(fact.Messages) == 0) {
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
	if held.State != supervise.StateQueued {
		run.Queued = slices.DeleteFunc(run.Queued, func(start record.QueuedSupervise) bool {
			return start.ID != held.LastStartRow
		})
		if !run.StartQueued() {
			return false, nil
		}
	}
	kind, detail := wakeOfReport(fact)
	if run.StartQueued() {
		joined, err := e.joinQueuedStart(ctx, tx, root.Key, held.Token, run, kind, detail, fact.Messages...)
		if err != nil || joined {
			return true, err
		}
		current, found, err := e.cfg.Pods.ClaimByToken(ctx, tx, string(held.Token))
		if err != nil || !found {
			return found, err
		}
		run, err = e.store.RoleRun(ctx, tx, held.Token, *root, claim.RoleArchitect)
		if err != nil {
			return true, err
		}
		if current.State != supervise.StateQueued {
			run.Queued = slices.DeleteFunc(run.Queued, func(start record.QueuedSupervise) bool {
				return start.ID != current.LastStartRow
			})
		}
		if current.StopHolds() || current.ProjectReleased() || current.Session != held.Session {
			return true, nil
		}
		if run.StartQueued() {
			joined, err := e.joinQueuedStart(ctx, tx, root.Key, held.Token, run, kind, detail, fact.Messages...)
			if err != nil || joined {
				return true, err
			}
		} else if current.State != supervise.StateQueued {
			return false, nil
		}
	}
	e.logOnCommit(ctx, "wake: a message to the root architect whose session ended starts it again",
		"issue", root.Key, "architect", held.Token, "kind", kind, "detail", detail, "deliveries", record.StartDeliveries(fact.Messages...).IDs())
	return true, e.enqueueWake(ctx, tx, root.Key, held.Token, SessionWakeRow(*root, kind, detail, fact.Messages...))
}

func (e *Engine) enqueueWake(ctx context.Context, tx pgx.Tx, issue string, architect claim.Token, wake record.SuperviseRequest) error {
	request, err := e.outboxRowAt(ctx, tx, issue, wake, e.now())
	if err != nil {
		return err
	}
	row, err := e.store.EnqueueID(ctx, tx, request)
	if err != nil {
		return err
	}
	return record.RememberArchitectStartCauses(ctx, tx, architect, row, record.DeliveryStartCause, wake.Deliveries.IDs()...)
}

func (e *Engine) joinQueuedStart(ctx context.Context, tx pgx.Tx, issue string, architect claim.Token, run record.RoleRun, kind, detail string, deliveries ...string) (bool, error) {
	joining := record.StartDeliveries(deliveries...).IDs()
	if len(joining) == 0 {
		e.logOnCommit(ctx, "wake: the root architect already has a start; this wake takes nothing",
			"issue", issue, "kind", kind, "detail", detail)
		return true, nil
	}
	row, err := JoinQueuedStart(ctx, tx, e.store, run, joining...)
	if err != nil || row == 0 {
		return false, err
	}
	if err := record.RememberArchitectStartCauses(ctx, tx, architect, row, record.DeliveryStartCause, joining...); err != nil {
		return false, err
	}
	e.logOnCommit(ctx, "wake: the root architect already has a start; this wake joins its deliveries to that start",
		"issue", issue, "kind", kind, "detail", detail, "row", row, "deliveries", joining)
	return true, nil
}

// JoinQueuedStart adds kept message and notice IDs to the first start, including one already running.
// It returns zero if the start has finished or has no room for all the IDs.
func JoinQueuedStart(ctx context.Context, tx pgx.Tx, records record.Store, run record.RoleRun, deliveries ...string) (int64, error) {
	for _, queued := range run.Queued {
		if !queued.Request.StartsWork() {
			continue
		}
		joined, err := records.JoinStartDeliveries(ctx, tx, queued.ID, deliveries)
		if err != nil {
			return 0, err
		}
		if joined {
			return queued.ID, nil
		}
	}
	return 0, nil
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

func SessionWakeRow(root record.Issue, kind, detail string, deliveries ...string) record.SuperviseRequest {
	return wakeRow(root, claim.RoleArchitect, kind, detail, SessionWakeTask(kind, detail), deliveries...)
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
