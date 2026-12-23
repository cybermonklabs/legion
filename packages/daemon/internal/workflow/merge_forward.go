package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) mergeForward(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, why record.ConflictWhy, checks []string) error {
	issue, w := s.issue, s.walk
	current, hold := s.standing()
	at := record.StandsAtOf(current, hold)
	place, _ := w.placeIn(record.PlacedAtOf(current, hold))
	if pr.State != record.PullRequestOpen || !mergeForwardStands(w, place) {
		return nil
	}
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	if _, owed := record.OwedMergeForward(*pr, issue, runs, at); owed {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	own := w.atImplementation(at)
	asker := claim.RoleMerger
	if at != phase.Merging {
		asker, _ = implementationAgent(w, at)
	}
	askedBy, err := mergeForwardAskedWorker(s, asker, runs)
	if err != nil {
		return err
	}
	steps := map[claim.Role]record.MergeForwardStep{asker: record.MergeForwardAsk}
	recipients := []roleRecipient{{issue: issue.Key, role: asker, row: issue.Key, worker: askedBy}}
	if worker, held := e.mergeForwardWorker(issue, runs, s.walk.Task, at, record.MergeForwardHold, w.deployment(e.cfg.Deployment)); held && !own && worker != asker {
		to, err := mergeForwardAskedWorker(s, worker, runs)
		if err != nil {
			return err
		}
		steps[worker] = record.MergeForwardHold
		recipients = append(recipients, roleRecipient{issue: issue.Key, role: worker, row: issue.Key, worker: to})
	}
	if before, withdrawn := withdrawnBy(*pr, asker); withdrawn {
		told, err := mergeForwardAskedWorker(s, before, runs)
		if err != nil {
			return err
		}
		steps[before] = record.MergeForwardWithdrawn
		recipients = append(recipients, roleRecipient{issue: issue.Key, role: before, row: issue.Key, worker: told})
	}
	addressed, err := e.addressRoles(ctx, tx, issue.Project, recipients, nil, runs)
	if err != nil {
		return err
	}
	next := &record.MergeForward{Head: pr.HeadSHA, Base: pr.Base, Role: asker, Phase: at, Own: own, Why: why, Checks: checks, AskedAt: e.now()}
	if before := pr.MergeForward; before != nil {
		next.Earlier = before.Earlier
		if before.Landed != "" {
			next.Earlier = append(slices.Clip(before.Earlier), record.LandedMergeForward{Head: before.Head, Landed: before.Landed})
		}
	}
	pr.MergeForward = next
	for _, to := range addressed {
		message, err := mergeForwardMessageOf(issue, at, *pr, to.role, to.token, steps[to.role])
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, to.issue, message); err != nil {
			return err
		}
	}
	if !own {
		stays := "stays in " + string(at)
		if current == phase.Held {
			stays = "stays held from " + string(at)
		}
		reason := fmt.Sprintf("the head %s conflicts with %s (%s): the %s is asked to merge %s forward, and the issue %s",
			pr.HeadSHA, pr.Base, why, asker, pr.Base, stays)
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "checks-red", Role: claim.RoleArchitect, Phase: at, Reason: reason}); err != nil {
			return err
		}
	}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: merge forward asked", "issue", issue.Key, "tree", issue.Tree, "phase", at,
		"pullRequest", pr.Number, "head", pr.HeadSHA, "base", pr.Base, "why", why, "checks", checks)
	return nil
}

func (e *Engine) mergeForwardOnEntry(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	if afterStarts(ctx, s.issue.Key, func(ctx context.Context, tx pgx.Tx) error { return e.mergeForwardOnEntry(ctx, tx, s) }) {
		return nil
	}
	current, hold := s.standing()
	at := record.StandsAtOf(current, hold)
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil || pr == nil {
		return err
	}
	if err := e.withdrawStaleAsk(ctx, tx, s, pr); err != nil {
		return err
	}
	if s.walk.atImplementation(current) {
		if err := e.dropMergeForward(ctx, tx, pr); err != nil {
			return err
		}
		return e.tellConfirmedConflict(ctx, tx, s, pr)
	}
	if classify.ConflictDefersForRound(current, hold) {
		if err := e.withdrawUnowed(ctx, tx, s, pr); err != nil {
			return err
		}
		if classify.ConflictRound(*pr) {
			return e.tellConfirmedConflict(ctx, tx, s, pr)
		}
		return nil
	}
	asked, open := record.OpenMergeForward(*pr)
	if open && record.MergeForwardOwedAt(asked, s.issue, nil, s.walk.Task, at) {
		if asked.Asked() == claim.RoleMerger {
			if err := e.askMergerAtEntry(ctx, tx, s); err != nil {
				return err
			}
		}
		return e.holdStartedWorker(ctx, tx, s, pr, nil)
	}
	if classify.ConflictRound(*pr) && (open || at == phase.Merging) {
		if why := classify.ConflictNeedsMerge(current, hold, s.reviewerRunsAt(current), s.walk.Line, pr, nil, nil, nil); why != "" {
			if err := e.mergeForward(ctx, tx, s, pr, why, nil); err != nil {
				return err
			}
		}
	}
	if err := e.withdrawUnowed(ctx, tx, s, pr); err != nil {
		return err
	}
	return e.tellConfirmedConflict(ctx, tx, s, pr)
}

func (e *Engine) withdrawStaleAsk(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	asked, open := agentsOpenAsk(*pr)
	if !open || s.walk.implements(asked.Asked()) {
		return nil
	}
	return e.withdraw(ctx, tx, s, pr, asked)
}

func agentsOpenAsk(pr record.PullRequest) (record.MergeForward, bool) {
	asked, open := record.OpenMergeForward(pr)
	return asked, open && !asked.Withdrawn && asked.Asked() != claim.RoleMerger
}

func (e *Engine) withdraw(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, asked record.MergeForward) error {
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	to, err := e.mergeForwardAskedWorkerOf(ctx, tx, s, asked.Asked())
	if err != nil {
		return err
	}
	if err := e.tellRole(ctx, tx, s, pr, asked.Asked(), to, record.MergeForwardWithdrawn, nil); err != nil {
		return err
	}
	withdrawn := asked
	withdrawn.Withdrawn = true
	pr.MergeForward = &withdrawn
	return e.putPullRequest(ctx, tx, *pr)
}

func heldWorker(issue record.Issue, runs []record.Run, pr record.PullRequest, at phase.Phase) (claim.Role, bool) {
	worker, _ := record.MergeForwardWorker(record.MergeForwardHold, issue, runs, pr.Task, at)
	if !record.MergeForwardHolds(&pr, issue, runs, at, worker) {
		return "", false
	}
	return worker, true
}

func withdrawnBy(pr record.PullRequest, asker claim.Role) (claim.Role, bool) {
	before, open := agentsOpenAsk(pr)
	if asker != claim.RoleMerger || !open {
		return "", false
	}
	return before.Asked(), true
}

func (e *Engine) withdrawUnowed(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	asked, open := agentsOpenAsk(*pr)
	current, hold := s.standing()
	if !open || (!classify.ConflictDefersForRound(current, hold) && record.MergeForwardOwedAt(asked, s.issue, nil, s.walk.Task, s.standsAt())) {
		return nil
	}
	return e.withdraw(ctx, tx, s, pr, asked)
}

func (e *Engine) askAgainAtLaunch(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, fact intake.ClaimReady, token claim.Token, runs []record.Run) error {
	pr, err := askAgain(ctx, e.store, e.log, tx, issue, stored, fact.Role, token, fact.Launch, e.now(), runs)
	if err != nil || pr == nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a merge forward still owed is asked again at its role's new launch", "issue", issue.Key,
		"tree", issue.Tree, "role", fact.Role, "asked", pr.MergeForward.Asked(), "launch", fact.Launch, "phase", record.StandsAt(issue),
		"pullRequest", pr.Number, "head", pr.MergeForward.Head, "askedIn", pr.MergeForward.Phase)
	return nil
}

const mergerAskedAtEntryLine = "workflow: a merge forward still owed is asked again at the move into merging"

func (e *Engine) askMergerAtEntry(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	issue := s.issue
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	token, err := mergeForwardAskedWorker(s, claim.RoleMerger, runs)
	if err != nil {
		return err
	}
	held, err := e.store.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return err
	}
	var launch uint64
	if merger := held[token]; merger != nil && !supervise.FailedOrRetired(merger.State) {
		launch = merger.Launch
	}
	pr, err := askAgain(ctx, e.store, e.log, tx, issue, s.plan, claim.RoleMerger, token, launch, e.now(), runs)
	if err != nil || pr == nil {
		return err
	}
	e.logOnCommit(ctx, mergerAskedAtEntryLine, "issue", issue.Key, "tree", issue.Tree, "role", claim.RoleMerger,
		"launch", launch, "sentLaunch", pr.MergeForward.SentLaunch, "phase", s.standsAt(), "pullRequest", pr.Number,
		"head", pr.MergeForward.Head, "askedIn", pr.MergeForward.Phase)
	return nil
}

func (e *Engine) holdSentWorker(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, token claim.Token, runs []record.Run) error {
	issue := s.issue
	if !record.InWorkflow(issue) {
		return nil
	}
	runs, err := latestRunsOrRead(ctx, e.store, tx, issue.Key, runs)
	if err != nil {
		return err
	}
	if token == "" {
		if token, err = mergeForwardAskedWorker(s, role, runs); err != nil {
			return err
		}
	}
	task, err := agentTask(ctx, e.store, tx, issue, s.plan, role, token)
	if err != nil {
		return err
	}
	held, ok := scopeOrNoPlan(issue, s.plan, task)
	if !ok {
		logTaskLeftPlan(ctx, e.log, issue, role, token, task, "held no worker for a merge forward")
		return nil
	}
	at := held.standsAt()
	if worker, reaches := e.mergeForwardWorker(issue, runs, task, at, record.MergeForwardHold, held.walk.deployment(e.cfg.Deployment)); !reaches || worker != role {
		return nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, held)
	if err != nil {
		return err
	}
	return e.holdStartedWorker(ctx, tx, held, pr, runs)
}

func askAgain(ctx context.Context, store record.Store, log *slog.Logger, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role,
	token claim.Token, launch uint64, now time.Time, runs []record.Run) (*record.PullRequest, error) {
	if launch == 0 || !record.InWorkflow(issue) {
		return nil, nil
	}
	task, run, ran, err := agentRun(ctx, store, tx, issue, stored, role, token)
	if err != nil {
		return nil, err
	}
	s, ok := scopeOrNoPlan(issue, stored, task)
	if !ok {
		logTaskLeftPlan(ctx, log, issue, role, token, task, "asked no merge forward again")
		return nil, nil
	}
	at := s.standsAt()
	var pr *record.PullRequest
	if ran {
		pr, err = store.PullRequestRowOfRun(ctx, tx, run.Ref)
	} else {
		var prs []record.PullRequest
		if prs, err = store.TaskPullRequestRows(ctx, tx, issue.Key); err == nil {
			pr = pullRequestOfTaskIn(prs, task)
		}
	}
	if err != nil {
		return nil, err
	}
	if pr == nil {
		return nil, nil
	}
	asked, owed := record.OwedMergeForward(*pr, issue, runs, at)
	if !owed || launch <= asked.SentLaunch {
		return nil, nil
	}
	if asked.Asked() != role {
		if runs, err = latestRunsOrRead(ctx, store, tx, issue.Key, runs); err != nil {
			return nil, err
		}
		if owner, err := mergeForwardAskedWorker(s, asked.Asked(), runs); err != nil || owner != token {
			return nil, err
		}
	}
	if queued, err := queueAsk(ctx, store, tx, s, *pr, asked, token, launch, now); err != nil || !queued {
		return nil, err
	}
	return pr, nil
}

func queueAsk(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope, pr record.PullRequest, asked record.MergeForward, token claim.Token,
	launch uint64, now time.Time) (bool, error) {
	issue := s.issue
	role := asked.Asked()
	if queued, err := store.QueuedMergeForwardAsk(ctx, tx, issue.Key, role, asked.Head); err != nil || queued {
		return false, err
	}
	if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
		return false, err
	}
	ask, err := mergeForwardMessageOf(issue, s.standsAt(), pr, role, token, record.MergeForwardAsk)
	if err != nil {
		return false, err
	}
	ask.SentLaunch = launch
	row, err := queuedRow(ctx, tx, store, issue.Key, ask, now)
	if err != nil {
		return false, err
	}
	if err := store.Enqueue(ctx, tx, row); err != nil {
		return false, err
	}
	return true, nil
}

func (e *Engine) askAtReopen(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) error {
	issue := s.issue
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	asked, owed := record.OwedMergeForward(pr, issue, runs, s.standsAt())
	if !owed || !record.MergeForwardReaches(record.MergeForwardAsk, asked.Asked()) || !record.InWorkflow(issue) {
		return nil
	}
	token, err := mergeForwardAskedWorker(s, asked.Asked(), runs)
	if err != nil {
		return err
	}
	queued, err := queueAsk(ctx, e.store, tx, s, pr, asked, token, asked.SentLaunch+1, e.now())
	if err != nil {
		return err
	}
	if err := e.holdStartedWorker(ctx, tx, s, &pr, runs); err != nil {
		return err
	}
	if queued {
		e.logOnCommit(ctx, "workflow: a merge forward still owed is asked again at the reopen of its pull request", "issue", issue.Key,
			"tree", issue.Tree, "role", asked.Asked(), "phase", record.StandsAt(issue), "pullRequest", pr.Number, "head", asked.Head,
			"askedIn", asked.Phase, "sentLaunch", asked.SentLaunch)
	}
	return nil
}

// MergeForwardAskEnded settles the end of ask, a row of the merge-forward ask of its head to its
// role on issue key, which the daemon's executor deletes in tx under the project barrier tx holds,
// so the end is ordered with every fact, the ready of each launch of the
// role's claim among them (askAgainAtLaunch). token is the claim the executor's row reached: the
// claim of the worker on the row's role's step as the executor read it when the row ran (the
// daemon's workerToken). delivered says whether the row was delivered; told is the launch of that
// claim the delivery reached, which the executor reads before the publish, and 0 for a row that
// ends undelivered; launch is the claim's launch as the executor reads it in tx, 0 where the claim
// has failed or retired or the daemon holds none. It answers whether it sent the ask again.
//
// Where the record's ask is the row's own - of its head, naming its role, not landed - a delivered
// row records on it (record.MergeForward.SentLaunch) the latest of the launch it names, told, and
// the launch the row was sent at (record.MergeForwardMessage.SentLaunch), so the ready of told,
// which can come after the delivery, sends nothing again. A delivered row whose end names no
// launch told is still taken as told to the launch it was sent at, or the ask would be sent to
// that launch at every end. A row that ends undelivered records nothing, a row a close of the pull
// request refused among them. No launch is recorded before a row reaches it, so the row a reopen
// queues can tell the launch the refused row did not reach (askAtReopen).
// A newer ask, of another head or to another role, is not the row's own and is left as it is; one
// of the same head and role takes the row's delivery as its own, since the row tells the same merge
// of the same head.
//
// Then, delivered or not, the ask is sent again at launch (askAgain): a launch whose ready came
// while the row was still queued sent nothing and left the ask to the row, which reached an earlier
// launch or none. So each launch is told the ask once, whichever of the row's end and the launch's
// ready comes first. told is the launch the executor read before the publish: the listener stored
// the message for that launch's own session, or named no holder, which names no other session
// either. The executor publishes the ask only once the launch it reads has registered its session,
// and does not end the row as delivered where the listener stored it for another session (the
// daemon's deliverHeld), so a copy an earlier launch's session took credits no later launch, and a
// launch that came up and took the publish between that read and the publish is told the ask again
// here. No launch is left untold. log takes askAgain's Warn lines.
func MergeForwardAskEnded(ctx context.Context, store record.Store, log *slog.Logger, tx pgx.Tx, key string, ask record.MergeForwardMessage,
	token claim.Token, delivered bool, told, launch uint64, now time.Time) (bool, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return false, err
	}
	if err := recordAskEnd(ctx, store, tx, *issue, ask, delivered, told); err != nil {
		return false, err
	}
	stored, err := store.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return false, err
	}
	pr, err := askAgain(ctx, store, log, tx, *issue, stored, ask.Role, token, launch, now, nil)
	return pr != nil, err
}

func launchReached(delivered bool, told, targeted uint64) uint64 {
	if !delivered {
		return 0
	}
	return max(told, targeted)
}

func recordAskEnd(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, ask record.MergeForwardMessage, delivered bool, told uint64) error {
	reached := launchReached(delivered, told, ask.SentLaunch)
	if reached == 0 {
		return nil
	}
	pr, err := mergeForwardNamedPullRequest(ctx, tx, store.PullRequestByNumber, issue, ask)
	if err != nil || pr == nil || pr.MergeForward == nil {
		return err
	}
	own := *pr.MergeForward
	if own.Head != ask.Head || own.Landed != "" || own.Asked() != ask.Role {
		return nil
	}
	if reached <= own.SentLaunch {
		return nil
	}
	own.SentLaunch = reached
	pr.MergeForward = &own
	return store.PutPullRequest(ctx, tx, *pr)
}

func (e *Engine) owedAskClause(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, token claim.Token) (string, error) {
	issue := s.issue
	task, err := agentTask(ctx, e.store, tx, issue, s.plan, role, token)
	if err != nil {
		return "", err
	}
	target, ok := scopeOrNoPlan(issue, s.plan, task)
	if !ok {
		logTaskLeftPlan(ctx, e.log, issue, role, token, task, "named no merge owed")
		return "", nil
	}
	s = target
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil || pr == nil {
		return "", err
	}
	asked, owed := record.OwedMergeForward(*pr, issue, nil, s.standsAt())
	if !owed || asked.Asked() != role {
		return "", nil
	}
	clause := fmt.Sprintf(". The merge of %s forward onto head %s is owed to the %s, and its ask is sent again when the %s starts again",
		asked.Base, asked.Head, role, role)
	hold, err := e.holdOf(ctx, tx, s, *pr, nil)
	switch {
	case err != nil:
		return "", err
	case hold.own:
		clause += fmt.Sprintf("; the %s's step is that agent's too, so the merge is its own to make and no worker is held for it", hold.worker)
	case hold.holds():
		clause += fmt.Sprintf("; the %s is held for it", hold.worker)
	}
	return clause, nil
}

type mergeHold struct {
	worker claim.Role
	own    bool
	claim  claim.Token
}

func (h mergeHold) holds() bool { return h.worker != "" && !h.own }

func (e *Engine) holdOf(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest, runs []record.Run) (mergeHold, error) {
	at := s.standsAt()
	runs, err := latestRunsOrRead(ctx, e.store, tx, s.issue.Key, runs)
	if err != nil {
		return mergeHold{}, err
	}
	if _, owed := record.OwedMergeForward(pr, s.issue, runs, at); !owed {
		return mergeHold{}, nil
	}
	worker, held := heldWorker(s.issue, runs, pr, at)
	if !held || lostRole(worker, s.walk.deployment(e.cfg.Deployment)) {
		return mergeHold{}, nil
	}
	to, err := mergeForwardAskedWorker(s, worker, runs)
	if err != nil {
		return mergeHold{}, err
	}
	own, err := oneAgent(s, runs, worker, pr.MergeForward.Asked())
	return mergeHold{worker: worker, own: own, claim: to}, err
}

func (e *Engine) tellRole(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, role claim.Role, to claim.Token, step record.MergeForwardStep,
	runs []record.Run) error {
	issue := s.issue
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: issue.Key, role: role, row: issue.Key, worker: to}}, nil, runs)
	if err != nil {
		return err
	}
	for _, to := range addressed {
		message, err := mergeForwardMessageOf(issue, s.standsAt(), *pr, role, to.token, step)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, to.issue, message); err != nil {
			return err
		}
	}
	return nil
}

func mergeForwardMessageOf(issue record.Issue, at phase.Phase, pr record.PullRequest, role claim.Role, token claim.Token, step record.MergeForwardStep) (record.MergeForwardMessage, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return record.MergeForwardMessage{}, err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, token)
	if err != nil {
		return record.MergeForwardMessage{}, err
	}
	asked := pr.MergeForward
	message := record.MergeForwardMessage{Role: role, Claim: named, Step: step, Head: asked.Head, Base: asked.Base,
		Phase: at, Repo: pr.Repo, PullRequest: pr.Number, Why: asked.Why}
	if step == record.MergeForwardAsk || step == record.MergeForwardHold {
		message.Checks = asked.Checks
	}
	return message, nil
}

func (e *Engine) holdStartedWorker(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, runs []record.Run) error {
	issue, at := s.issue, s.standsAt()
	if pr == nil {
		return nil
	}
	runs, err := latestRunsOrRead(ctx, e.store, tx, issue.Key, runs)
	if err != nil {
		return err
	}
	if _, owed := record.OwedMergeForward(*pr, issue, runs, at); !owed {
		return nil
	}
	if _, held := heldWorker(issue, runs, *pr, at); !held {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	asked := pr.MergeForward
	hold, err := e.holdOf(ctx, tx, s, *pr, runs)
	if err != nil || !hold.holds() {
		return err
	}
	message, err := mergeForwardMessageOf(issue, at, *pr, hold.worker, hold.claim, record.MergeForwardHold)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, message); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a worker waits for a merge forward another role was asked", "issue", issue.Key, "tree", issue.Tree,
		"role", hold.worker, "phase", at, "pullRequest", pr.Number, "head", asked.Head, "asked", asked.Asked(), "askedIn", asked.Phase)
	return nil
}

func (e *Engine) mergeForwardAskedWorkerOf(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) (claim.Token, error) {
	runs, err := e.store.Runs(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return "", err
	}
	if s.walk.Stored && !taskWorks(s.walk, role) && !slices.ContainsFunc(runs, func(run record.Run) bool {
		return run.Ref.Task() == s.taskID && run.Role == role
	}) {
		last, found, err := e.store.LastRunOfRole(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, role)
		if err != nil {
			return "", err
		}
		if found {
			return mergeForwardAskedWorker(s, role, []record.Run{last})
		}
	}
	return mergeForwardAskedWorker(s, role, runs)
}

func mergeForwardAskedWorker(s TaskScope, role claim.Role, runs []record.Run) (claim.Token, error) {
	if !recordsSteps(s.issue) {
		return "", nil
	}
	var last record.Run
	found := false
	for _, run := range runs {
		if run.Ref.Task() != s.taskID || run.Role != role {
			continue
		}
		if run.Mark == record.RunOpen {
			last, found = run, true
			break
		}
		if !found || run.StartedAt.After(last.StartedAt) {
			last, found = run, true
		}
	}
	if found {
		project, err := claim.ProjectToken(s.issue.Project)
		if err != nil {
			return "", err
		}
		if worker, ours := last.ClaimOf(project); ours {
			return worker, nil
		}
		return "", fmt.Errorf("read the %s worker asked for task %s of %s: its stored run names no claim of project %s", role, s.walk.Task, s.issue.Key, project)
	}
	if s.walk.Stored && !taskWorks(s.walk, role) {
		return "", fmt.Errorf("read the %s worker asked for task %s of %s: the plan removed its step and no stored run names its worker", role, s.walk.Task, s.issue.Key)
	}
	return entryWorker(s, role, record.Run{})
}

func oneAgent(s TaskScope, runs []record.Run, a, b claim.Role) (bool, error) {
	if !recordsSteps(s.issue) {
		return false, nil
	}
	first, err := mergeForwardAskedWorker(s, a, runs)
	if err != nil {
		return false, err
	}
	second, err := mergeForwardAskedWorker(s, b, runs)
	return err == nil && first == second, err
}

func latestRunsOrRead(ctx context.Context, store record.Store, tx pgx.Tx, issue string, runs []record.Run) ([]record.Run, error) {
	if runs != nil {
		return runs, nil
	}
	return store.Runs(ctx, tx, []string{issue})
}

func (e *Engine) clearMergeForward(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequest, error) {
	return e.clearMergeForwardWhere(ctx, tx, issue, func(record.PullRequest) bool { return true })
}

func (e *Engine) clearMergeForwardWhere(ctx context.Context, tx pgx.Tx, issue string, clears func(record.PullRequest) bool) ([]record.PullRequest, error) {
	prs, err := e.store.TaskPullRequests(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	var cleared []record.PullRequest
	for _, pr := range prs {
		if (pr.MergeForward == nil && pr.ForwardRead == nil) || !clears(pr) {
			continue
		}
		before := pr
		if err := e.dropMergeForward(ctx, tx, &pr); err != nil {
			return nil, err
		}
		if before.MergeForward != nil {
			cleared = append(cleared, before)
		}
	}
	return cleared, nil
}

func (e *Engine) dropMergeForward(ctx context.Context, tx pgx.Tx, pr *record.PullRequest) error {
	if pr.MergeForward == nil && pr.ForwardRead == nil {
		return nil
	}
	pr.MergeForward, pr.ForwardRead = nil, nil
	return e.putPullRequest(ctx, tx, *pr)
}

func (e *Engine) mergeForwardLanded(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	issue := s.issue
	asked := pr.MergeForward
	if asked == nil || asked.Landed != "" || asked.Head == pr.HeadSHA {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	at := s.standsAt()
	var recipients []roleRecipient
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	worker, told := e.mergeForwardWorker(issue, runs, pr.Task, at, record.MergeForwardLanded, s.walk.deployment(e.cfg.Deployment))
	if told && record.MergeForwardOwedAt(*asked, issue, runs, pr.Task, at) {
		pushed, err := pushedMerge(s, runs, at, worker)
		if err != nil {
			return err
		}
		if !pushed {
			to, err := mergeForwardAskedWorker(s, worker, runs)
			if err != nil {
				return err
			}
			recipients = append(recipients, roleRecipient{issue: issue.Key, role: worker, row: issue.Key, worker: to})
		}
	}
	addressed, err := e.addressRoles(ctx, tx, issue.Project, recipients, nil, runs)
	if err != nil {
		return err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	for _, to := range addressed {
		named, err := record.SuperviseClaimNamed(project, issue.Key, to.role, to.token)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, to.issue, record.MergeForwardMessage{Role: to.role, Claim: named, Step: record.MergeForwardLanded,
			Head: asked.Head, Landed: pr.HeadSHA, Base: asked.Base, Phase: at, Repo: pr.Repo, PullRequest: pr.Number, Why: asked.Why}); err != nil {
			return err
		}
	}
	landed := *asked
	landed.Landed = pr.HeadSHA
	pr.MergeForward = &landed
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the merge forward landed", "issue", issue.Key, "tree", issue.Tree, "phase", at,
		"pullRequest", pr.Number, "head", asked.Head, "landed", pr.HeadSHA)
	return nil
}

func pushedMerge(s TaskScope, runs []record.Run, at phase.Phase, worker claim.Role) (bool, error) {
	pusher, ok := implementationAgent(s.walk, at)
	switch {
	case !ok:
		return false, nil
	case pusher == worker:
		return true, nil
	case !s.walk.Stored:
		return false, nil
	}
	return oneAgent(s, runs, worker, pusher)
}

func (e *Engine) mergeForwardWorker(issue record.Issue, runs []record.Run, task string, at phase.Phase, step record.MergeForwardStep, d plan.Deployment) (claim.Role, bool) {
	worker, reaches := record.MergeForwardWorker(step, issue, runs, task, at)
	if !reaches || lostRole(worker, d) {
		return "", false
	}
	return worker, true
}

func lostRole(role claim.Role, deployment plan.Deployment) bool {
	return claim.IsDeploymentRole(role) && !deployment.Defines(string(role))
}

func deploymentOf(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, d plan.Deployment) (plan.Deployment, error) {
	roles, err := store.PlanRoleDefinitions(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return d, err
	}
	return planDeployment(roles, d), nil
}

func deploymentOfPlan(stored *record.StoredPlan, d plan.Deployment) plan.Deployment {
	if stored == nil {
		return d
	}
	return planDeployment(record.PlanRoles(stored.Roles), d)
}

// MergeForwardAt reads in tx what a merge-forward message msg (record.MergeForwardMessage) of issue
// key is judged by: the issue, whether its tree lingers (record.TreeLingers) and the pull request
// the message is about (messagePullRequest), and, for a withdrawal of an ask that pull request no
// longer holds, where its task stands on the plan of the issue's generation (withdrawnAtOf). It
// returns the issue and that pull request, with why a message of msg's step to its role about the
// merge forward asked of its head is no longer to be delivered (leftMergeForwardAt), "" while it is.
// deployment is the roles of a step the running engine holds (Engine.Deployment), which the
// daemon's outbox takes from that engine, so a row a daemon wrote before a restart is judged by the
// deployment of the daemon that runs now, and the roles the plan of the issue's generation defines
// are read beside them where deployment alone loses the role (deploymentOf), or from the plan the
// withdrawal's read holds (deploymentOfPlan). An issue the record does not hold is a nil issue, no
// pull request and no reason.
// The daemon's executor is its one caller: it reads the rule in one transaction at each attempt of
// a row, just before it delivers (the daemon's mergeForwardMessage), so the executor judges each
// queued row by this rule, and no row outlives the state it was written for. The workflow calls
// neither this nor leftMergeForwardAt: it writes these rows only in states the rule accepts. The
// rule is kept beside mergeForward and mergeForwardLanded, which write the rows,
// mergeForwardWorker, which picks the worker they tell, and clearMergeForward, which drops the ask
// they are about, since it restates their states for a row already queued. It is exported for that
// executor. The pull request is its row alone (record.Store.PullRequestRowByNumber; for a row that
// names no number, TaskPullRequestRows' row whose ask names msg's head, else MergePullRequestRow):
// the executor names its repository and writes nothing of it.
func MergeForwardAt(ctx context.Context, store record.Store, tx pgx.Tx, deployment plan.Deployment, key string, msg record.MergeForwardMessage) (*record.Issue, *record.PullRequest, string, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, nil, "", err
	}
	lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree)
	if err != nil {
		return nil, nil, "", err
	}
	pr, err := messagePullRequest(ctx, store, tx, *issue, msg)
	if err != nil {
		return nil, nil, "", err
	}
	at := record.StandsAt(*issue)
	var withdrawn withdrawnAt
	if pr != nil {
		stored, err := store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return nil, nil, "", err
		}
		deployment = deploymentOfPlan(stored, deployment)
		s, err := pullRequestScopeIn(*issue, stored, *pr)
		if err != nil {
			return nil, nil, "", err
		}
		if s.walk.State != record.TaskDone && s.walk.State != record.TaskLeft {
			at = s.standsAt()
		}
		if msg.Step == record.MergeForwardWithdrawn && pr.MergeForward == nil {
			if withdrawn, err = withdrawnAtOf(*issue, stored, *pr); err != nil {
				return nil, nil, "", err
			}
		}
	} else if lostRole(msg.Role, deployment) {
		if deployment, err = deploymentOf(ctx, store, tx, *issue, deployment); err != nil {
			return nil, nil, "", err
		}
	}
	return issue, pr, leftMergeForwardAt(*issue, at, lingers, pr, deployment, msg.Role, msg.Step, msg.Head, withdrawn), nil
}

func messagePullRequest(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, msg record.MergeForwardMessage) (*record.PullRequest, error) {
	if msg.PullRequest > 0 {
		return mergeForwardNamedPullRequest(ctx, tx, store.PullRequestRowByNumber, issue, msg)
	}
	prs, err := store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.MergeForward != nil && pr.MergeForward.Head == msg.Head })
	if at >= 0 {
		return &prs[at], nil
	}
	return store.MergeRunPullRequestRow(ctx, tx, issue.Key)
}

func mergeForwardNamedPullRequest(ctx context.Context, tx pgx.Tx, read func(context.Context, pgx.Tx, string, int) (*record.PullRequest, error),
	issue record.Issue, msg record.MergeForwardMessage) (*record.PullRequest, error) {
	pr, err := read(ctx, tx, msg.RepoOf(issue.GitHubRepo), msg.PullRequest)
	if err != nil || pr == nil || pr.Issue != issue.Key {
		return nil, err
	}
	return pr, nil
}

func pullRequestOfTaskIn(prs []record.PullRequest, task string) *record.PullRequest {
	if at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.Task == task }); at >= 0 {
		return &prs[at]
	}
	return nil
}

func agentTask(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role, token claim.Token) (string, error) {
	task, _, _, err := agentRun(ctx, store, tx, issue, stored, role, token)
	return task, err
}

func agentRun(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role, token claim.Token) (string, record.Run, bool, error) {
	if stored == nil {
		return "", record.Run{}, false, nil
	}
	if run, ran, err := claimRun(ctx, store, tx, issue, factClaim(issue, role, token)); err != nil || ran {
		return run.Ref.Task().String(), run, ran, err
	}
	merging, _ := stored.MergingTask()
	return merging, record.Run{}, false, nil
}

func logTaskLeftPlan(ctx context.Context, log *slog.Logger, issue record.Issue, role claim.Role, token claim.Token, task, did string) {
	named := factClaim(issue, role, token)
	pg.OnCommit(ctx, func() {
		log.Warn("workflow: a claim's run names a task its plan no longer holds", "issue", issue.Key, "tree", issue.Tree, "task", task,
			"role", role, "claim", named, "did", did)
	})
}

func leftMergeForwardAt(issue record.Issue, at phase.Phase, lingers bool, pr *record.PullRequest, deployment plan.Deployment, role claim.Role, step record.MergeForwardStep, head string,
	withdrawn withdrawnAt) string {
	switch {
	case !record.InWorkflow(issue):
		return fmt.Sprintf("the issue has left the workflow, at status %s in %s", issue.Status, issue.Phase)
	case lingers:
		return "the issue's tree lingers or has closed"
	case lostRole(role, deployment):
		return fmt.Sprintf("the deployment no longer defines the role %s", role)
	case pr == nil:
		return "the record holds no pull request for the issue"
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case role == claim.RoleMerger && at != phase.Merging:
		return fmt.Sprintf("the issue no longer stands in merging, at phase %s", at)
	case step == record.MergeForwardWithdrawn:
		return withdrawalLeft(issue, at, *pr, withdrawn, role, head)
	case pr.MergeForward == nil:
		return "the record holds no merge forward"
	case pr.MergeForward.Head != head:
		return fmt.Sprintf("the merge forward the record holds is of head %s", pr.MergeForward.Head)
	case (step == record.MergeForwardAsk || step == record.MergeForwardHold) && pr.MergeForward.Landed != "":
		return fmt.Sprintf("the merge forward landed at head %s", pr.MergeForward.Landed)
	case step == record.MergeForwardAsk && role != pr.MergeForward.Asked():
		return fmt.Sprintf("the merge forward of head %s is asked of the %s", head, pr.MergeForward.Asked())
	case (step == record.MergeForwardAsk || step == record.MergeForwardHold) && !record.MergeForwardOwedAt(*pr.MergeForward, issue, nil, pr.Task, at):
		return fmt.Sprintf("the merge of head %s is owed to no role while the issue stands at phase %s", head, at)
	}
	return ""
}

func withdrawalLeft(issue record.Issue, standing phase.Phase, pr record.PullRequest, at withdrawnAt, role claim.Role, head string) string {
	asked := pr.MergeForward
	switch {
	case asked == nil && !at.stands:
		return "the record holds no merge forward, and none stands where the task stands"
	case asked == nil && at.agent == role:
		return fmt.Sprintf("the record holds no merge forward, and the %s does the implementation work of the step the task stands at", role)
	case asked == nil:
		return ""
	case asked.Head != head:
		return fmt.Sprintf("the merge forward the record holds is of head %s", asked.Head)
	case asked.Asked() == role && record.MergeForwardOwedAt(*asked, issue, nil, pr.Task, standing):
		return fmt.Sprintf("the %s is asked for head %s again", role, head)
	}
	return ""
}

type withdrawnAt struct {
	stands bool
	agent  claim.Role
}

func withdrawnAtOf(issue record.Issue, stored *record.StoredPlan, pr record.PullRequest) (withdrawnAt, error) {
	s, err := pullRequestScopeIn(issue, stored, pr)
	if err != nil {
		return withdrawnAt{}, err
	}
	at := s.standsAt()
	place, _ := s.walk.placeIn(s.placedAt())
	if !mergeForwardStands(s.walk, place) {
		return withdrawnAt{}, nil
	}
	standing := withdrawnAt{stands: true}
	if s.walk.atImplementation(at) {
		standing.agent, _ = implementationAgent(s.walk, at)
	}
	return standing, nil
}

func mergedForwardHead(pr record.PullRequest) bool {
	asked := pr.MergeForward
	return pr.State == record.PullRequestOpen && asked != nil && asked.Landed != "" && asked.Landed == pr.HeadSHA
}

func (e *Engine) conflictConfirmDone(ctx context.Context, tx pgx.Tx, fact intake.ConflictConfirmDone) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.Issue != fact.Issue {
		return intake.Result{}, err
	}
	if pr.ConflictRead == nil || pr.ConflictRead.Head != fact.Head || !pr.ConflictRead.At.Equal(fact.FirstReadAt) {
		return intake.Result{}, nil
	}
	first := *pr.ConflictRead
	pr.ConflictRead = nil
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a second read did not confirm the conflict",
		"issue", pr.Issue, "pullRequest", pr.Number, "head", first.Head, "base", first.Base,
		"firstReadAt", first.At, "readAt", e.now(), "unread", fact.Unread)
	return intake.Result{}, nil
}
