package admit

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// keepSignalFacts stores signal inputs carried by fact in the fact's own transaction, before its
// admission pass (Apply), so the pass reads what the fact kept and both commit or roll back
// together. Duplicate delivery is guarded by intake's processed mark (except facts intake's
// keepsMark skips) and by each table's source key.
//
// Dispatch by fact type:
//   - intake.MemoryGuardKill -> record.Store.KeepMemoryKill (regardless of workflow outcome;
//     intake.ControllerMemoryGuardKill is ignored).
//   - intake.PullRequestEnqueued/Dequeued/Merged -> queueTimelineOf/queueTimelineRead.
//   - intake.QueueTimeline -> record.Store.KeepQueueEvents or ForgetQueuePull when Gone.
//   - intake.QueueBootStatus -> record.Store.SetSignalInputReadError.
//   - intake.AskTurnOf facts -> record.Store.KeepAskEvent.
//   - intake.DispatchIssue (with assignee) -> record.Store.KeepIssueAssignee.
//   - intake.DispatchDefaultAssignee -> record.Store.KeepDefaultAssignee.
//   - intake.ApprovalsBootRead -> record.Store.KeepApprovalsRead and SetSignalInputReadError.
//   - intake.DaemonBooted -> record.Store.BeginSignalInput (kills, queue, provider, approvals) and
//     KeepTokenLimit.
//   - intake.ModelRequests -> record.Store.KeepModelRequests, gated by signalFactMoved.
//   - intake.TurnEdge -> gated by signalFactMoved when the claim's issue holds a slot.
//   - intake.SignalSettingChanged -> handled in Apply via keepSignalSetting.
//
// Other keeps mark RecordsWritten when they modify a row (Apply's pass rule).
func (a *Admission) keepSignalFacts(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	if turn, seq, ok := intake.AskTurnOf(fact); ok {
		return a.store.KeepAskEvent(ctx, tx, a.project, turn, seq)
	}
	switch fact := fact.(type) {
	case intake.MemoryGuardKill:
		return a.store.KeepMemoryKill(ctx, tx, a.project, fact.Report, a.now())
	case intake.PullRequestEnqueued:
		return a.queueTimelineRead(ctx, tx, fact.Repo, fact.Number, fact.Branch, record.QueueEnqueued)
	case intake.PullRequestDequeued:
		return a.queueTimelineOf(ctx, tx, fact.Repo, fact.Number, record.QueueDequeued)
	case intake.PullRequestMerged:
		return a.queueTimelineOf(ctx, tx, fact.Repo, fact.Number, record.QueueMerged)
	case intake.QueueTimeline:
		if fact.Gone {
			return a.store.ForgetQueuePull(ctx, tx, a.project, a.queueRepos(fact.Repo), fact.Number)
		}
		return a.store.KeepQueueEvents(ctx, tx, a.project, fact.Events, a.now())
	case intake.QueueBootStatus:
		return a.store.SetSignalInputReadError(ctx, tx, a.project, signals.Queue, fact.ReadError, a.now())
	case intake.DispatchIssue:
		// A view of another project's issue (a child release_children reads) carries an assignee
		// no ask of this project waits on.
		if !fact.AssigneeKnown || fact.Seq < 1 || !claim.KeyOfProject(a.project, fact.Key) {
			return nil
		}
		return a.store.KeepIssueAssignee(ctx, tx, a.project, record.IssueAssignee{Issue: fact.Key, Assignee: fact.Assignee, Seq: fact.Seq})
	case intake.DispatchDefaultAssignee:
		return a.store.KeepDefaultAssignee(ctx, tx, a.project, fact.Assignee, fact.Seq, fact.At)
	case intake.ApprovalsBootRead:
		if fact.ReadError == "" {
			if err := a.store.KeepApprovalsRead(ctx, tx, a.project, fact.Read); err != nil {
				return err
			}
		}
		return a.store.SetSignalInputReadError(ctx, tx, a.project, signals.Approvals, fact.ReadError, a.now())
	case intake.ModelRequests:
		report := record.ModelRequestsReport{Token: fact.Claim, Generation: fact.Generation, Requests: fact.Requests}
		if err := a.store.KeepModelRequests(ctx, tx, a.project, report, a.countsTokens, a.now()); err != nil {
			return err
		}
		return a.signalFactMoved(ctx, tx, signals.Provider, nil)
	case intake.TurnEdge:
		slots, err := a.store.Slots(ctx, tx)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == fact.Issue }) {
			return nil
		}
		return a.signalFactMoved(ctx, tx, signals.Idle, func(at time.Time) (SeriesReading, error) {
			idle, err := a.live.idle(ctx, tx, at, nil)
			if err != nil {
				return SeriesReading{}, fmt.Errorf("read the idle share at a turn edge: %w", err)
			}
			return idle, nil
		})
	case intake.DaemonBooted:
		for _, input := range []string{signals.Kills, signals.Queue, signals.Provider} {
			if err := a.store.BeginSignalInput(ctx, tx, a.project, input, a.now()); err != nil {
				return err
			}
		}
		if err := a.store.KeepTokenLimit(ctx, tx, a.project, a.tokenLimit, a.now()); err != nil {
			return err
		}
		return a.beginApprovals(ctx, tx)
	}
	return nil
}

// UseModelRequests configures the project's model provider (config.Project.Provider): limit
// (uncached input tokens per minute, 0 for none) and models (compiled selector, nil for all).
// Setter (see UseExperiments).
func (a *Admission) UseModelRequests(limit int64, models *regexp.Regexp) {
	a.tokenLimit, a.tokenModels = limit, models
}

// countsTokens is whether a request of model counts its tokens against the project's limit: every
// model where no selector is configured.
func (a *Admission) countsTokens(model string) bool {
	return a.tokenModels == nil || a.tokenModels.MatchString(model)
}

// beginApprovals records, at the first boot of the release that keeps the approvals' inputs, that
// the daemon keeps them from now on, and that the boot's read of Dispatch has not succeeded yet
// (record.ApprovalsNotRead): no ask, issue assignee or default assignee was kept before it, so a
// count made before that read would leave out every ask open since before the boot. The read's
// own fact clears the reason (intake.ApprovalsBootRead). A later boot reads over what the earlier
// run kept, which the stream kept current, so it records nothing here.
func (a *Admission) beginApprovals(ctx context.Context, tx pgx.Tx) error {
	_, began, _, err := a.store.SignalInputStatus(ctx, tx, a.project, signals.Approvals)
	if err != nil || began {
		return err
	}
	return a.store.SetSignalInputReadError(ctx, tx, a.project, signals.Approvals, record.ApprovalsNotRead, a.now())
}

// queueTimelineOf queues the timeline read of a dequeued or merged pull request, which names no
// branch, for the pull request the record holds under repo or the name a configured rename pairs
// with it (ghrepo.Under): the record knows the pull request's branch, and the read is queued only
// where that branch is an issue's of this project. A pull request the record does not hold is
// none of this project's to keep, since the project's own is recorded when it opens.
func (a *Admission) queueTimelineOf(ctx context.Context, tx pgx.Tx, repo string, number int, move record.QueueMove) error {
	pr, err := ghrepo.Under(a.renames(), repo, func(name string) (*record.PullRequest, error) {
		return a.store.PullRequestRowByNumber(ctx, tx, name, number)
	})
	if err != nil || pr == nil {
		return err
	}
	return a.queueTimelineRead(ctx, tx, repo, number, pr.Branch, move)
}

// queueTimelineRead enqueues a record.QueueTimelineRead when branch names an issue of this project
// (intake.ProjectBranchIssue), deriving MinCount and Unkept from record.Store.QueueProgressOf
// (see record.QueueProgress.Needs and record.QueueTimelineRead).
func (a *Admission) queueTimelineRead(ctx context.Context, tx pgx.Tx, repo string, number int, branch string, move record.QueueMove) error {
	issue, ok := intake.ProjectBranchIssue(branch, a.project)
	if !ok || repo == "" || number < 1 {
		return nil
	}
	progress, err := a.store.QueueProgressOf(ctx, tx, a.project, a.queueRepos(repo), number)
	if err != nil {
		return err
	}
	row, err := record.NewOutboxRow(issue, record.QueueTimelineRead{
		Repo: repo, Number: number, Move: move, MinCount: progress.Needs(move == record.QueueEnqueued), Unkept: !progress.Kept,
	}, a.now())
	if err != nil {
		return err
	}
	return a.store.Enqueue(ctx, tx, row)
}

// queueRepos is repo and the name a configured rename pairs with it, the names the store's queue
// events and counts of a pull request are read under: a notification and a read name the
// repository as the record spells it, and a kept event names the one GitHub's event url does.
func (a *Admission) queueRepos(repo string) []string {
	if partner, paired := a.renames().Partner(repo); paired {
		return []string{repo, partner.String()}
	}
	return []string{repo}
}

// renames is the deployment's repository equivalence, which the engine holds; none where an
// admission is built with no engine.
func (a *Admission) renames() ghrepo.Renames {
	if a.engine == nil {
		return ghrepo.Renames{}
	}
	return a.engine.RepositoryRenames()
}
