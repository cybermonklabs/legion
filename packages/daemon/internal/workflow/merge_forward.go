package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// mergeForward is the daemon's act on a confirmed conflict that R0 found a reason to act on, why
// (dispatch://INFRA-4374 R0, R1; classify.ConflictNeedsMerge), on s, the scope of the task whose
// pull request pr is: the task keeps the phase it stands in (TaskScope.standsAt), no phase entry
// starts and no supervise row is written, so an issue past its review takes no admission slot for
// the merge, and the role asked is asked, on its own role topic, to merge the base forward onto the
// head and push (record.MergeForwardAsk): before merging the agent of the task's step that does its
// implementation work where it stands (implementationAgent: the implementer of today's steps, or a
// role of the type implementation under another name), and in merging the merger, whose merge it
// is. Away from the implementation step it also tells the worker of the step the task stands at
// (mergeForwardWorker, record.MergeForwardWorker: the planner, the tester, the reviewer, the merger
// or, at step, the role of the running step) that is not the role asked to stop writing the
// workspace the roles share while the merge runs (record.MergeForwardHold), and the architect that
// owns the issue one checks-red notice whose phase is the phase the issue
// stays in and whose reason names the head, the base, why, the role asked and that the issue stays
// in its phase; the outbox routes that notice to the owning architect, as every notice of the
// issue is routed. At that step itself (Walk.atImplementation: implementing on today's steps) only
// the ask goes, and the record marks it so (record.MergeForward.Own): the agent's own assignment
// and its completion stand, and the architect is told nothing, since the work the conflict needs
// is already where the task stands.
//
// An owed request is not repeated on another read. Entry to testing or reviewing can withdraw
// it, and a later phase can reconsider the conflict (mergeForwardOnEntry). A merger that still
// owes its request receives it again only if its current launch has not been told. The one
// exception is an ask made at the implementation step, which covers that step alone
// (record.MergeForwardOwedAt): once the task stands past that step at that head - its agent
// completed there without the merge - the step it stands at asks again, with its hold and its
// notice, where a step of the task still runs there before the merge.
//
// So one merge of one head has one asked role at a time, and two roles are never asked to merge
// one base forward onto one head. Where the merger is asked for a head the record holds an ask of
// the implementation step's agent of that has not landed - the ask made at that step, which the
// move into merging does not keep - the merger's ask replaces it on the record, an ask row of that
// agent's still queued is delivered no more (leftMergeForwardAt), and that agent, which may
// already hold that ask, is told once that the merge is no longer its work
// (record.MergeForwardWithdrawn, withdrawnBy). A merge that agent pushes after that is a new head,
// which the merger's ask follows as any landing does (mergeForwardLanded).
//
// The ask replaces the one the record holds, and keeps what that one kept of the merge forwards
// that landed before it in the same stretch of work (record.MergeForward.Earlier), with that ask
// itself added once it landed: when the head a merge left conflicts in its turn and is merged
// forward again, a completion at the head the first merge replaced is still refused
// (mergedForwardRefusal). That holds for an ask of a new head and for the same head asked again
// on a phase entry alike.
//
// The roles are addressed as every role message of the daemon is (addressRoles), each once, and
// a pull request that is not open, an issue where no merge forward stands at the place s's task
// stands at on its line (mergeForwardStands, classify.MergeForwardStands of the place
// TaskScope.placedAt names there, Walk.placeIn: the task's first implementation step or a place
// after it, never a place before it even after a real start), and a tree that lingers
// (record.TreeLingers, where every role is suspended) are asked nothing. Eligibility reads the
// place, since every step of a role the deployment or the plan defines runs as step. The worker
// held is judged by the deployment as the issue's walk reads it (Walk.deployment), so the worker of
// a step of a role the plan in force defines is held. The phase the ask is of is the one s's task
// stands at (TaskScope.standsAt).
//
// checks is the required checks with no pass on the head (classify.RequiredWithNoPass) where why
// is record.ConflictCheckNotGreen, which mergeability gives, and nil for every other why: the
// record's ask keeps them (record.MergeForward.Checks), and the ask and the hold queued here name
// them, as each row of the ask that states its reason does later (mergeForwardMessageOf), so the
// role reads which checks the merge is asked for. The move into a phase decides with no rules,
// which never answers that why, and passes none (mergeForwardOnEntry).
func (e *Engine) mergeForward(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, why record.ConflictWhy, checks []string) error {
	issue, w := s.issue, s.walk
	current, hold := s.standing()
	at := record.StandsAtOf(current, hold)
	place, _ := w.placeIn(record.PlacedAtOf(current, hold))
	if pr.State != record.PullRequestOpen || !mergeForwardStands(w, place) {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue, at); owed {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	// The role asked: the merger in merging, and before merging the agent of the task's
	// implementation step (implementationAgent), which the task has, since a merge forward stands
	// only on a task with a step of that type (mergeForwardStands).
	own := w.atImplementation(at)
	asker := claim.RoleMerger
	if at != phase.Merging {
		asker, _ = implementationAgent(w, at)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	var askedWorker claim.Token
	if at != phase.Merging {
		implementation, _ := w.implementationPlace(place)
		step := w.Steps[implementation.Position-1]
		latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, implementation.StepPlace(w.Task))
		if err != nil {
			return err
		}
		askedWorker, err = latestStepWorker(project, issue, asker, step, latest, ran)
		if err != nil {
			return err
		}
	}
	sends := []mergeForwardSend{{step: record.MergeForwardAsk, to: roleRecipient{issue: issue.Key, role: asker, row: issue.Key, worker: askedWorker}}}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	if worker, held := e.mergeForwardWorker(issue, runs, pr.Task, at, record.MergeForwardHold, w.deployment(e.cfg.Deployment)); held && !own && worker != asker {
		sends = append(sends, mergeForwardSend{step: record.MergeForwardHold, to: roleRecipient{issue: issue.Key, role: worker, row: issue.Key}})
	}
	if before, withdrawn := withdrawnBy(*pr, asker); withdrawn {
		agent, err := withdrawalAgent(issue, *pr.MergeForward)
		if err != nil {
			return err
		}
		sends = append(sends, mergeForwardSend{step: record.MergeForwardWithdrawn, to: roleRecipient{issue: issue.Key, role: before, row: issue.Key, worker: agent}})
	}
	next := &record.MergeForward{Head: pr.HeadSHA, Base: pr.Base, Role: asker, Phase: at, Own: own, Why: why, Checks: checks, AskedAt: e.now()}
	if before := pr.MergeForward; before != nil {
		next.Earlier = before.Earlier
		if before.Landed != "" {
			// Clipped, so the append writes a new array: a copy of the pull request shares the old one.
			next.Earlier = append(slices.Clip(before.Earlier), record.LandedMergeForward{Head: before.Head, Landed: before.Landed})
		}
	}
	pr.MergeForward = next
	template := record.MergeForwardMessage{Head: next.Head, Base: next.Base, Phase: at, Repo: pr.Repo, PullRequest: pr.Number, Why: why, Checks: checks}
	messages, err := e.addressMergeForward(ctx, tx, issue.Project, template, sends, runs)
	if err != nil {
		return err
	}
	for _, message := range messages {
		if message.Step == record.MergeForwardAsk {
			next.Agent = message.Claim
		}
		message.Claim, err = record.SuperviseClaimNamed(project, issue.Key, message.Role, message.Claim)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, message); err != nil {
			return err
		}
	}
	if !own {
		// A held task stands in held, not in the phase its hold came from (TaskScope.standsAt),
		// such as a task held from testing whose conflict a read confirms (mergeability).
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
	// The production check reads the daemon's asks from this line and the outbox rows, so the
	// line names the checks the ask names too.
	e.logOnCommit(ctx, "workflow: merge forward asked", "issue", issue.Key, "tree", issue.Tree, "phase", at,
		"pullRequest", pr.Number, "head", pr.HeadSHA, "base", pr.Base, "why", why, "checks", checks)
	return nil
}

// mergeForwardOnEntry applies the merge policy of the phase the transition of s's task just
// entered, on the pull request of that task (record.Store.PullRequestOfTask), whatever the plan's
// count of tasks. An ask of an agent the plan in force gives no step of the type implementation on
// the task is withdrawn first (withdrawStaleAsk). The task's implementation step
// (Walk.atImplementation: implementing on today's steps, or a step of the type implementation
// under another role's name) owns changes to the branch and clears the old ask. Testing and
// reviewing withdraw an earlier ask of the implementation step's agent before it can hold the new
// round. Other phases keep an ask their role still owes. Without an owed ask, a move into merging
// (record.StandsIn) asks the merger about a recorded conflict, and an ask made at the
// implementation step, which covers that step alone, is asked again where the task now stands. An
// outstanding ask carried to another phase is reconsidered with no fresh rules.
func (e *Engine) mergeForwardOnEntry(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	issue := s.issue
	current, hold := s.standing()
	at := record.StandsAtOf(current, hold)
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil || pr == nil {
		return err
	}
	if err := e.withdrawStaleAsk(ctx, tx, issue, s.walk, pr); err != nil {
		return err
	}
	if s.walk.atImplementation(current) {
		if err := e.dropMergeForward(ctx, tx, pr); err != nil {
			return err
		}
		return e.tellConfirmedConflict(ctx, tx, issue, pr)
	}
	if classify.ConflictDefersForRound(current, hold) {
		if err := e.withdrawUnowed(ctx, tx, s, pr); err != nil {
			return err
		}
		if classify.ConflictRound(*pr) {
			return e.tellConfirmedConflict(ctx, tx, issue, pr)
		}
		return nil
	}
	asked, open := record.OpenMergeForward(*pr)
	if open && record.MergeForwardOwedAt(asked, issue, at) {
		if asked.Asked() == claim.RoleMerger {
			if err := e.askMergerAtEntry(ctx, tx, s); err != nil {
				return err
			}
		}
		return e.holdStartedWorker(ctx, tx, issue, at, pr, nil)
	}
	if classify.ConflictRound(*pr) && (open || at == phase.Merging) {
		// With no rules the decision never answers required-check-not-green, so the ask names no
		// check.
		if why := classify.ConflictNeedsMerge(current, hold, s.walk.Line, pr, nil, nil, nil); why != "" {
			if err := e.mergeForward(ctx, tx, s, pr, why, nil); err != nil {
				return err
			}
		}
	}
	if err := e.withdrawUnowed(ctx, tx, s, pr); err != nil {
		return err
	}
	return e.tellConfirmedConflict(ctx, tx, issue, pr)
}

// withdrawStaleAsk withdraws the record's open ask of an agent of the implementation step whose
// role runs no step of the type implementation on w's task, the walk of the plan in force
// (Walk.implements): a version taken for a stopped task can give the role asked another type, or
// leave it out, and the ask was made of it as the agent of that step (implementationAgent). The
// entry's policy then asks the agent of the implementation step in force at the same head where a
// merge forward stands there (mergeForward), and asks nobody where the task has no such step. A
// withdrawal the entry into the implementation step in force queues is delivered after that entry
// drops the record's ask (withdrawalLeft).
func (e *Engine) withdrawStaleAsk(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, pr *record.PullRequest) error {
	asked, open := agentsOpenAsk(*pr)
	if !open || w.implements(asked.Asked()) {
		return nil
	}
	return e.withdraw(ctx, tx, issue, pr, asked)
}

// agentsOpenAsk is the record's open ask (record.OpenMergeForward) of the agent of the
// implementation step that was never withdrawn, and whether pr holds one: the one ask a withdrawal
// ends. The merger's ask is the merger's wherever the task's steps go.
func agentsOpenAsk(pr record.PullRequest) (record.MergeForward, bool) {
	asked, open := record.OpenMergeForward(pr)
	return asked, open && !asked.Withdrawn && asked.Asked() != claim.RoleMerger
}

// withdraw tells the role asked names that the merge is no longer its work
// (record.MergeForwardWithdrawn) and marks asked, pr's open ask, withdrawn, so it is owed to nobody
// and holds no worker (record.MergeForwardOwedAt), while the record keeps it for the completion
// fence. The withdrawal of an ask of the owner goes to the owner's claim (withdrawalAgent), and
// every other withdrawal to the worker on the asked role's step. It is the one writer that marks
// the record's ask withdrawn (withdrawUnowed, withdrawStaleAsk). The merger's ask ends the ask of
// the agent of the implementation step another way: mergeForward queues that agent's withdrawal
// beside the merger's ask (withdrawnBy), addressed the same way, and writes the merger's ask over
// the one it ends. A tree that lingers tells nobody and keeps the ask as it stands.
func (e *Engine) withdraw(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, asked record.MergeForward) error {
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	agent, err := withdrawalAgent(issue, asked)
	if err != nil {
		return err
	}
	if err := e.tellRole(ctx, tx, issue, pr, asked.Asked(), agent, record.MergeForwardWithdrawn, nil); err != nil {
		return err
	}
	withdrawn := asked
	withdrawn.Withdrawn = true
	pr.MergeForward = &withdrawn
	return e.putPullRequest(ctx, tx, *pr)
}

// withdrawalAgent is the claim a withdrawal of asked is addressed to: the owner's claim where the
// ask reached the owner (record.MergeForward.Agent, record.OwnerClaim). The owner's step runs under
// the architect's claim, so the worker addressRoles reads on the asked role's step once that step
// has ended is the role's own claim, which no agent of the owner's holds. Every other ask gets "",
// and its withdrawal goes to the worker on the asked role's step, read when it is queued.
func withdrawalAgent(issue record.Issue, asked record.MergeForward) (claim.Token, error) {
	if asked.Agent == "" {
		return "", nil
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil || asked.Agent != owner {
		return "", err
	}
	return owner, nil
}

// heldWorker reads the hold's worker from the open run of the pull request's task.
func heldWorker(issue record.Issue, runs []record.Run, pr record.PullRequest, at phase.Phase) (claim.Role, bool) {
	worker, _ := record.MergeForwardWorker(record.MergeForwardHold, issue, runs, pr.Task, at)
	if !record.MergeForwardHolds(&pr, issue, runs, at, worker) {
		return "", false
	}
	return worker, true
}

// withdrawnBy says whether an ask of asker ends the record's open ask, and names the role whose
// ask it ends: the merger asked where the record holds the open ask of the implementation step's
// agent that was never withdrawn, the ask made at that step, which is all that reaches the
// merger's ask (mergeForward asks nobody while a merge is owed). One merge of one head has one
// asked role at a time, so that agent is told that the merge is no longer its work
// (record.MergeForwardWithdrawn).
func withdrawnBy(pr record.PullRequest, asker claim.Role) (claim.Role, bool) {
	before, open := agentsOpenAsk(pr)
	if asker != claim.RoleMerger || !open {
		return "", false
	}
	return before.Asked(), true
}

// withdrawUnowed tells the agent of the implementation step once that its earlier merge request no
// longer applies (withdraw). A move into testing or reviewing withdraws it even if the old request
// would otherwise stand.
func (e *Engine) withdrawUnowed(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	asked, open := agentsOpenAsk(*pr)
	current, hold := s.standing()
	if !open || (!classify.ConflictDefersForRound(current, hold) && record.MergeForwardOwedAt(asked, s.issue, record.StandsAtOf(current, hold))) {
		return nil
	}
	return e.withdraw(ctx, tx, s.issue, pr, asked)
}

// askAgainAtLaunch sends the record's ask again at the ready of a launch of the asked role's claim
// (askAgain). The ready is a fact (intake.ClaimReady) the daemon applies once for each launch of a
// claim (claimReady), and it names the role the claim's step has now. token is the claim of the
// worker on the role the ready names (RoleWorker over runs, the issue's open runs), which
// claimReady reads. askAgain sends the ask only where token is also the claim of the asked role's
// worker, so the ready of a claim no merge forward asks sends nothing.
//
// The asked role's claim can end while the ask is owed: it fails (claimFailed), an operator stops
// it, or its agent reports its own exit (supervise's stop and exit, which write no workflow fact).
// A row of the ask queued for that claim then ends undelivered (the daemon's deliverHeld), and the
// next launch of the role holds no ask, so the ready of every later launch asks again, one rule for
// every cause: the merger's retry in merging, the implementer's next start in its retro, or an
// operator's retry of either. The held workers stay held meanwhile, since the merge stays owed.
// Each launch is told the ask once. While a row of the ask is still queued the ready sends nothing
// and leaves the ask to that row - the row that woke a released role among them, whose wake is
// that launch, and the row the move into merging sent the merger at the launch before it
// (askMergerAtEntry) - and the row's end, delivered or not, settles under the fact lock with the
// claim's launch read again (MergeForwardAskEnded): it records the launch the row reached, so the
// ready of that launch, where it comes after the delivery, sends nothing either, and it sends the
// ask to a later launch the row did not reach, whose ready left the ask to the row. A launch that
// resumes the session an earlier launch was told the ask in is asked once more at its ready: the
// workflow cannot tell that session from a new one, and an owed ask is still true when it is told
// again. An ask that landed or was withdrawn, the ask made at the implementation step away from
// that step and the merger's ask outside merging are owed to nobody, so a ready that comes there
// sends nothing; the merger's launch whose ready came while the issue stood outside merging is
// told at the move back into merging (askMergerAtEntry). A pull request that is not open or a tree
// that lingers tells nobody. stored is the plan of issue's run, which the ready's fact read once
// (claimReady).
func (e *Engine) askAgainAtLaunch(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, fact intake.ClaimReady, token claim.Token, runs []record.Run) error {
	pr, err := askAgain(ctx, e.store, tx, issue, stored, fact.Role, token, fact.Launch, e.now(), runs)
	if err != nil || pr == nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a merge forward still owed is asked again at its role's new launch", "issue", issue.Key,
		"tree", issue.Tree, "role", fact.Role, "asked", pr.MergeForward.Asked(), "launch", fact.Launch, "phase", record.StandsAt(issue),
		"pullRequest", pr.Number, "head", pr.MergeForward.Head, "askedIn", pr.MergeForward.Phase)
	return nil
}

// mergerAskedAtEntryLine is the line askMergerAtEntry logs where the move into merging tells the
// merger's launch the merge forward it owes. The production check of that send (c-production-ask
// of dispatch://INFRA-5792) reads the line whole, so it must not change.
const mergerAskedAtEntryLine = "workflow: a merge forward still owed is asked again at the move into merging"

// askMergerAtEntry sends the record's ask again to the merger's current launch at a move into
// merging where the merger owes it (mergeForwardOnEntry), by the rule a launch's ready and a row's
// end send it by (askAgain): only to a launch later than the one the record names as told
// (record.MergeForward.SentLaunch), and nothing while a row of it is queued. The merger owes its
// ask in merging alone (record.MergeForwardOwedAt), so a row of it that ended while the issue
// stood outside merging sent nothing (MergeForwardAskEnded), and neither did a ready that came there
// (askAgainAtLaunch); a move back at the same launch brings no ready, and this send is what tells
// that launch. The implementer's asks are not sent here: they stay owed in every phase until the
// daemon withdraws them, so their rows do not end for this cause.
//
// The launch is the merger's claim as the claim store holds it (record.RoleClaim.Launch,
// claims.generation), under the claim of the worker on the merger's step (RoleWorker, the claim of
// the merger's open run), the one the daemon addresses the merger by (addressRoles), and it is the
// launch whose session gets the row. The move runs in a fact's transaction, which holds
// the fact lock (intake.SerializeFacts) at READ COMMITTED, so the read sees every claim write
// committed before the move. The claim's machine publishes a launch before it stores it
// (supervise's putClaim) and a claim's generation only grows, so the launch read is never later
// than the one the executor publishes to, which publishes only once the launch its view names
// registered its session and credits that launch (the daemon's deliverHeld): the record never
// names a launch later than one a row reached (recordAskEnd). The machine reports a ready only
// once that ready's claim write landed (supervise's durableWrite), so the launch read is never
// earlier than one whose ready came before the move, the ready that sent nothing outside merging
// among them. A launch whose ready comes after the move finds this row queued and leaves the ask
// to it, and the row's end sends the ask to a later launch the row did not reach
// (MergeForwardAskEnded). Where the launch read is behind the live one - a relaunch in flight, or
// a claim write still owed - the row waits for the later launch's session and is credited to the
// launch it reaches. A claim the store holds failed or retired, and one it holds none of, read as
// launch 0, as the executor reads them (the daemon's claimEnded), so nothing is sent and the ready
// of the next launch asks; a released claim reads as its launch, and the row wakes it.
//
// As with every row of a merge-forward ask (the daemon's deliverHeld), a launch may be told
// twice, never zero times. For example, where the launch read before the publish is behind a
// relaunch in flight and the listener names no holder, the delivery credits the launch it read,
// and the row's end sends the later launch another row. The first ask's row carries no launch
// (record.MergeForwardMessage.SentLaunch), but its delivery also credits the launch read
// before the publish. s is the scope of the move (mergeForwardOnEntry), whose plan the ask's task
// is read on (agentTask), from the one read of the issue's open runs the merger's claim is read
// from here. The move into merging started the merger's run, so the merger works it, and the claim
// is its own where it works none: a merge GitHub made, which no merger runs.
func (e *Engine) askMergerAtEntry(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	issue := s.issue
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	token, err := RoleWorker(project, issue.Key, claim.RoleMerger, runs)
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
	pr, err := askAgain(ctx, e.store, tx, issue, s.plan, claim.RoleMerger, token, launch, e.now(), runs)
	if err != nil || pr == nil {
		return err
	}
	e.logOnCommit(ctx, mergerAskedAtEntryLine, "issue", issue.Key, "tree", issue.Tree, "role", claim.RoleMerger,
		"launch", launch, "sentLaunch", pr.MergeForward.SentLaunch, "phase", s.standsAt(), "pullRequest", pr.Number,
		"head", pr.MergeForward.Head, "askedIn", pr.MergeForward.Phase)
	return nil
}

// holdSentWorker holds role, where it is the worker of the phase issue stands at that the merge of
// the head owed to another role keeps waiting (heldWorker), by the rule that holds a worker a move
// or a retry starts (holdStartedWorker). Its callers are every other way the daemon brings a worker
// back to its phase's work: the ready of each launch of the worker's claim (claimReady), which the
// daemon makes on its own - a process that died and is relaunched within its budgets, a released
// pod a message wakes, a session the runtime cannot resume and replaces with a fresh one in the
// same launch (supervise's startFresh) - and whose fresh session holds none of its predecessor's
// messages, the hold among them; the silence repair's send of the work to a worker up between
// turns with no task (repairSilence), which a held worker that stopped as its hold says is; and
// admission's send of the entry a worker is behind (SendOwedEntry). A worker that already holds
// the hold reads it again, which changes nothing it does: a launch that resumes the session an
// earlier hold reached, and a worker a move starts, which the move's hold (mergeForwardOnEntry) and
// its launch's ready each hold once, both reaching the launch's one session. The asked role is
// never held (heldWorker), and a pull request that is not open holds nobody
// (record.OpenMergeForward). runs is the issue's open runs where the caller read them (the
// ready's, claimReady), nil for none, which the hold then reads: the worker a hold reaches, the
// claim of the worker on role's step (RoleWorker) and the hold (holdStartedWorker) each take that
// one read. The pull request is that of the task of the run that role's worker runs (agentTask,
// over the claim of the worker on role's step, on stored, the plan of issue's run: the plan of the
// scope of the task its caller sends, and claimReady's one read), not that of the task that merges,
// read as its row alone among each task's (record.Store.TaskPullRequestRows), since nothing here
// writes it back.
func (e *Engine) holdSentWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role, runs []record.Run) error {
	if !record.InWorkflow(issue) {
		return nil
	}
	runs, err := openRunsOrRead(ctx, e.store, tx, issue.Key, runs)
	if err != nil {
		return err
	}
	if worker, reaches := e.mergeForwardWorker(issue, runs, "", record.StandsAt(issue), record.MergeForwardHold, deploymentOfPlan(stored, e.cfg.Deployment)); !reaches || worker != role {
		return nil
	}
	var token claim.Token
	if stored != nil {
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return err
		}
		if token, err = RoleWorker(project, issue.Key, role, runs); err != nil {
			return err
		}
	}
	task, err := agentTask(ctx, e.store, tx, issue, stored, role, token)
	if err != nil {
		return err
	}
	prs, err := e.store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	return e.holdStartedWorker(ctx, tx, issue, record.StandsAt(issue), pullRequestOfTaskIn(prs, task), runs)
}

// askAgain sends the record's ask of issue's pull request again at launch, a launch of the claim
// token later than the one the ask was last told (record.MergeForward.SentLaunch), while the merge
// of the head is still owed to the asked role where issue stands (record.OwedMergeForward) and no
// row of that ask is queued for that role and head (queueAsk). token is
// the claim of role's worker. Where role is the role asked, that is the claim the ask goes to.
// Where role is another, the ask goes only where token is also the claim of the worker on the
// asked role's step (RoleWorker, the claim of the open run the asked role works): one agent works
// both steps, so a launch of that claim is a launch of the asked role's. The row names the asked
// role and carries launch (record.MergeForwardMessage.SentLaunch), and the record's ask is left as
// it is: the launch is recorded only once a row of the ask is delivered (MergeForwardAskEnded), and
// while the row is queued no second one is written. It answers the pull request of the task of the
// run role's worker runs (agentTask, on stored, the plan of issue's run) as its row alone among each
// task's (record.Store.TaskPullRequestRows), which no caller writes back, nil where it sent nothing.
// Launch 0 is no launch: a claim that failed or retired, or one the daemon holds none of, is asked
// at the ready of its next launch. A pull request that is not open and a tree that lingers tell
// nobody. Its callers are a launch's ready (askAgainAtLaunch) and the move into merging
// (askMergerAtEntry), each with the claim of the worker on role's step (RoleWorker) and the issue's
// open runs that claim was read from (runs), which the asked role's worker is read from too, and
// the end of a row of the ask (MergeForwardAskEnded), with the row's role and the claim the
// executor's row reached and no runs, which askAgain then reads where it needs them; the executor
// makes that end without an engine, so askAgain writes the row through store (queueAsk, queuedRow).
func askAgain(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role, token claim.Token,
	launch uint64, now time.Time, runs []record.Run) (*record.PullRequest, error) {
	if launch == 0 || !record.InWorkflow(issue) {
		return nil, nil
	}
	task, err := agentTask(ctx, store, tx, issue, stored, role, token)
	if err != nil {
		return nil, err
	}
	prs, err := store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	pr := pullRequestOfTaskIn(prs, task)
	if pr == nil {
		return nil, nil
	}
	asked, owed := record.OwedMergeForward(*pr, issue, record.StandsAt(issue))
	if !owed || launch <= asked.SentLaunch {
		return nil, nil
	}
	if asked.Asked() != role {
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return nil, err
		}
		if runs, err = openRunsOrRead(ctx, store, tx, issue.Key, runs); err != nil {
			return nil, err
		}
		if owner, err := RoleWorker(project, issue.Key, asked.Asked(), runs); err != nil || owner != token {
			return nil, err
		}
	}
	if queued, err := queueAsk(ctx, store, tx, issue, *pr, asked, token, launch, now, runs); err != nil || !queued {
		return nil, err
	}
	return pr, nil
}

// queueAsk queues a row of asked, the record's ask of pr's head, to its asked role
// (mergeForwardMessageOf), unless a row of that ask is still queued for that role and head
// (record.Store.QueuedMergeForwardAsk), which reaches the role by its own delivery, or issue's tree
// lingers (record.TreeLingers), where every role is suspended. It answers whether it queued one.
// The row names the asked role, whichever role's launch brought the send (askAgain), and token,
// the claim of the worker on the asked role's step, where that claim is not the role's own token
// (record.SuperviseClaimNamed), and carries launch (record.MergeForwardMessage.SentLaunch), and its
// delivery tells no launch below that one. Its callers are askAgain, which sends at a known launch
// of token, the claim of the worker on the asked role's step, and askAtReopen, which reads that
// claim from the issue's open runs (RoleWorker) and sends at the launch after the one last told.
// It writes through store, as askAgain must. runs is the issue's open runs where the caller read
// them, nil for none (askAgainCover).
func queueAsk(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, pr record.PullRequest, asked record.MergeForward, token claim.Token,
	launch uint64, now time.Time, runs []record.Run) (bool, error) {
	role := asked.Asked()
	if queued, err := store.QueuedMergeForwardAsk(ctx, tx, issue.Key, role, asked.Head); err != nil || queued {
		return false, err
	}
	if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
		return false, err
	}
	ask, err := mergeForwardMessageOf(issue, pr, role, token, record.MergeForwardAsk)
	if err != nil {
		return false, err
	}
	ask.SentLaunch = launch
	if ask.Covers, err = askAgainCover(ctx, store, tx, issue, pr, asked, token, runs); err != nil {
		return false, err
	}
	row, err := queuedRow(ctx, tx, store, issue.Key, ask, now)
	if err != nil {
		return false, err
	}
	if err := store.Enqueue(ctx, tx, row); err != nil {
		return false, err
	}
	return true, nil
}

// askAtReopen tells again, at a reopen of pr (pullRequestOpened), which keeps the record's ask,
// what the close may have kept from the roles while the merge of the head is still owed
// (record.OwedMergeForward). While the pull request was closed the ask may have reached no live
// launch of the asked role: the re-send at a launch's ready sends nothing to a pull request that
// is not open (askAgain), and the delivery of a row of the ask refuses one (leftMergeForwardAt).
// So the ask is queued once for the asked role (queueAsk), naming the claim of the worker on its
// step as the issue's open runs give it (RoleWorker). The workflow knows no launch of that
// claim, so the row is sent at the launch after the one the record's ask was last delivered
// to (record.MergeForward.SentLaunch): the first launch it may tell. Its delivery, which reads the
// launch, tells no launch below it (the daemon's mergeForwardMessage). A live launch told before
// the close is told nothing again, and a launch the close kept the ask from is told. A row of the
// ask still queued for the role and head is not doubled (queueAsk), and a ready that comes while
// this row is queued leaves the ask to it (askAgainAtLaunch). The worker of the phase the merge
// keeps waiting is held again (holdStartedWorker, addressed from the same read of the runs), since
// no hold reached a worker while the pull request was closed, unless its claim is the asked
// role's, one agent on both steps, whom the ask covers (holdOf). A worker its hold already reached
// reads it again, which changes nothing it does. An ask made at the implementation step and
// reopened away from it is owed to nobody and gets neither message. An issue out of the workflow
// and a tree that lingers tell nobody.
func (e *Engine) askAtReopen(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) error {
	asked, owed := record.OwedMergeForward(pr, issue, record.StandsAt(issue))
	if !owed || !record.MergeForwardReaches(record.MergeForwardAsk, asked.Asked()) || !record.InWorkflow(issue) {
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	token, err := RoleWorker(project, issue.Key, asked.Asked(), runs)
	if err != nil {
		return err
	}
	queued, err := queueAsk(ctx, e.store, tx, issue, pr, asked, token, asked.SentLaunch+1, e.now(), runs)
	if err != nil {
		return err
	}
	if err := e.holdStartedWorker(ctx, tx, issue, record.StandsAt(issue), &pr, runs); err != nil {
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
// role on issue key, which the daemon's executor deletes in tx under the fact lock tx holds
// (intake.SerializeFacts), so the end is ordered with every fact, the ready of each launch of the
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
// here. No launch is left untold.
func MergeForwardAskEnded(ctx context.Context, store record.Store, tx pgx.Tx, key string, ask record.MergeForwardMessage, token claim.Token,
	delivered bool, told, launch uint64, now time.Time) (bool, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return false, err
	}
	if err := recordAskEnd(ctx, store, tx, key, ask, delivered, told); err != nil {
		return false, err
	}
	stored, err := store.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return false, err
	}
	pr, err := askAgain(ctx, store, tx, *issue, stored, ask.Role, token, launch, now, nil)
	return pr != nil, err
}

// launchReached is the shared accounting rule for a merge request and a conflict notice.
// If the listener named no holder, use the launch the row targeted. A first row targets
// no launch, so it leaves the current launch eligible for replay. An undelivered row never
// credits a launch.
func launchReached(delivered bool, told, targeted uint64) uint64 {
	if !delivered {
		return 0
	}
	return max(told, targeted)
}

// recordAskEnd records the launch a delivered row reached if the request is still for the
// same head and role (MergeForwardAskEnded). The ask is the one on the pull request the row names
// (mergeForwardPullRequest), so the end of an ask of one task's pull request writes that row and
// no other task's, whose head may be the same commit.
func recordAskEnd(ctx context.Context, store record.Store, tx pgx.Tx, key string, ask record.MergeForwardMessage, delivered bool, told uint64) error {
	reached := launchReached(delivered, told, ask.SentLaunch)
	if reached == 0 {
		return nil
	}
	pr, err := mergeForwardPullRequest(ctx, tx, store.TaskPullRequests, key, ask.PullRequest)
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

// owedAskClause is the clause the notice of role's failed claim names the merge owed to role with
// (claimFailed): the merge of the head, owed to role, which is asked again at the ready of role's
// next launch (askAgainAtLaunch), and the worker held for it, which stays held, since the head
// still conflicts and the merge is still owed; "" where no merge is owed to role. So the
// architect, who can start the role again, is told once, in that notice. The hold it names is the
// hold decision every start makes (holdOf): where the claim of the worker held is role's own, one
// agent on both steps, nobody is held (holdStartedWorker), and the clause says the merge is that
// agent's own to make. The pull request is that of the task of the run role's own claim runs
// (agentTask, on the plan of s, the scope the failure is read on), not that of the task that
// merges.
func (e *Engine) owedAskClause(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) (string, error) {
	issue := s.issue
	task, err := agentTask(ctx, e.store, tx, issue, s.plan, role, "")
	if err != nil {
		return "", err
	}
	target, ok := scopeOrNoPlan(issue, s.plan, task)
	if !ok {
		return "", fmt.Errorf("read the merge owed by task %s of %s: the plan holds no such task", task, issue.Key)
	}
	pr, err := e.scopePullRequest(ctx, tx, target)
	if err != nil || pr == nil {
		return "", err
	}
	asked, owed := record.OwedMergeForward(*pr, issue, s.standsAt())
	if !owed || asked.Asked() != role {
		return "", nil
	}
	clause := fmt.Sprintf(". The merge of %s forward onto head %s is owed to the %s, and its ask is sent again when the %s starts again",
		asked.Base, asked.Head, role, role)
	hold, err := e.holdOf(ctx, tx, issue, s.standsAt(), *pr, nil)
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

// mergeHold is the hold decision of a merge forward where an issue stands (holdOf): worker is the
// worker of that phase a hold of the record's ask reaches (heldWorker), "" for none, and own
// whether that worker's claim is the asked role's (oneAgent), one agent on both steps, whose merge
// is its own to make, so nobody is held.
type mergeHold struct {
	worker claim.Role
	own    bool
}

// holds is whether the decision holds a worker.
func (h mergeHold) holds() bool { return h.worker != "" && !h.own }

// holdOf is the hold decision of pr's merge forward at the explicit task phase at, the one the
// start's hold (holdStartedWorker) and the notice of the asked role's failure (owedAskClause) use.
// A step whose role nobody defines for the issue - neither the engine's deployment nor the plan in
// force of the issue, read only where the deployment alone loses the role (lostRole, lostOn) -
// holds nobody, as mergeForwardWorker tells it nothing. runs is the issue's open runs where the
// caller read them in this fact, nil for none, which it then reads only where the merge is owed.
func (e *Engine) holdOf(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, pr record.PullRequest, runs []record.Run) (mergeHold, error) {
	if _, owed := record.OwedMergeForward(pr, issue, at); !owed {
		return mergeHold{}, nil
	}
	runs, err := openRunsOrRead(ctx, e.store, tx, issue.Key, runs)
	if err != nil {
		return mergeHold{}, err
	}
	worker, held := heldWorker(issue, runs, pr, at)
	if !held {
		return mergeHold{}, nil
	}
	if lost, err := lostOn(ctx, e.store, tx, issue, e.cfg.Deployment, worker); err != nil || lost {
		return mergeHold{}, err
	}
	own, err := oneAgent(issue, runs, worker, pr.MergeForward.Asked())
	return mergeHold{worker: worker, own: own}, err
}

// tellRole queues the merge-forward message of step to role about the record's ask of pr's head
// (mergeForwardMessageOf), to worker where the caller names the claim it is for, else to the claim
// of the worker on role's step (addressRoles), naming the claim it reaches, over runs, the issue's
// open runs where the caller read them in tx, nil for none.
func (e *Engine) tellRole(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, role claim.Role, worker claim.Token,
	step record.MergeForwardStep, runs []record.Run) error {
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: issue.Key, role: role, row: issue.Key, worker: worker}}, nil, runs)
	if err != nil {
		return err
	}
	for _, to := range addressed {
		message, err := mergeForwardMessageOf(issue, *pr, role, to.token, step)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, to.issue, message); err != nil {
			return err
		}
	}
	return nil
}

// mergeForwardMessageOf is the merge-forward message of step to role about the record's ask of pr's
// head (record.PullRequest.MergeForward), naming the phase issue stands at, the pull request by its
// repository and number, the ask's why, and token, the claim of the worker on role's step it is
// for, where that claim is not role's own token (record.SuperviseClaimNamed under issue's project
// token): what mergeForward, tellRole and queueAsk queue. The ask and the hold, which state the
// reason (record.MergeForwardMessage.Message), name the checks the record's ask names
// (record.MergeForward.Checks: the required checks with no pass on the head, for
// required-check-not-green), so an ask sent again and a hold at a later start name what the first
// ask named, and an ask a release before the checks made names none. A withdrawal states no
// reason and names none.
func mergeForwardMessageOf(issue record.Issue, pr record.PullRequest, role claim.Role, token claim.Token, step record.MergeForwardStep) (record.MergeForwardMessage, error) {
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
		Phase: record.StandsAt(issue), Repo: pr.Repo, PullRequest: pr.Number, Why: asked.Why}
	if step == record.MergeForwardAsk || step == record.MergeForwardHold {
		message.Checks = asked.Checks
	}
	return message, nil
}

// holdStartedWorker holds the worker that has just started at the explicit task phase at, where
// the merge of the head pr stands at is owed to another role (heldWorker). It is the one rule of
// every start of a phase's worker: a move's (mergeForwardOnEntry), the
// architect's retry of a held phase and the operator's restart of a phase's worker (retryPhase),
// and every other way the daemon brings that worker back to its phase's work (holdSentWorker), whose
// worker the first hold may never have reached, since a hold to a claim that failed ends
// undelivered, or reached in a session the new launch does not keep. The hold
// (record.MergeForwardHold) names the phase the issue stands at and has the worker stop writing
// the workspace, merge nothing where it is the merger, and wait for the landed message, which
// mergeForwardLanded sends it as the worker of that phase. The record's ask is left as it is. A
// tree that lingers tells nobody, and neither does a step whose role the engine's deployment no
// longer defines (lostRole, which the hold decision reads: holdOf), as mergeForwardWorker tells
// it nothing. Nor is a worker held whose claim is the asked role's, one agent on both steps
// (oneAgent): the ask covers the hold, which would tell that agent to wait for a merge that is
// its own to make, as mergeForward names that claim once, with the ask (addressRoles), and the
// ready of each launch of that claim asks it again (askAgainAtLaunch). runs is the issue's open
// runs where the caller read them, nil for none, which the hold then reads only where the merge is
// owed (holdOf), and addresses the worker from.
func (e *Engine) holdStartedWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, pr *record.PullRequest, runs []record.Run) error {
	if pr == nil {
		return nil
	}
	if _, owed := record.OwedMergeForward(*pr, issue, at); !owed {
		return nil
	}
	runs, err := openRunsOrRead(ctx, e.store, tx, issue.Key, runs)
	if err != nil {
		return err
	}
	if _, held := heldWorker(issue, runs, *pr, at); !held {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	asked := pr.MergeForward
	hold, err := e.holdOf(ctx, tx, issue, at, *pr, runs)
	if err != nil || !hold.holds() {
		return err
	}
	worker := hold.worker
	if err := e.tellRole(ctx, tx, issue, pr, worker, "", record.MergeForwardHold, runs); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a worker waits for a merge forward another role was asked", "issue", issue.Key, "tree", issue.Tree,
		"role", worker, "phase", at, "pullRequest", pr.Number, "head", asked.Head, "asked", asked.Asked(), "askedIn", asked.Phase)
	return nil
}

// oneAgent says whether one agent works the steps of the roles a and b of issue now: the claim of
// the worker on each one's step (RoleWorker, over runs, one read of the issue's open runs, under the
// project's token) is one claim. A role that works no open run is its own claim's, so two roles
// none of whose steps runs are two agents. Three readers of a merge forward's hold decide by it, as
// the ask does (askAgain): the hold decision of a start and of the asked role's failure notice
// (holdOf, which holdStartedWorker and owedAskClause read) and the completion's fence
// (mergedForwardRefusalOf). The owed answer (api's owedBy) and the idle view's record of each claim
// (record.FillIdleClaims) still read the hold by role (record.MergeForwardHolds).
func oneAgent(issue record.Issue, runs []record.Run, a, b claim.Role) (bool, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, err
	}
	first, err := RoleWorker(project, issue.Key, a, runs)
	if err != nil {
		return false, err
	}
	second, err := RoleWorker(project, issue.Key, b, runs)
	return err == nil && first == second, err
}

// openRunsOrRead keeps a caller's snapshot, including its order, or reads it at the caller's
// existing read point where none was supplied.
func openRunsOrRead(ctx context.Context, store record.Store, tx pgx.Tx, issue string, runs []record.Run) ([]record.Run, error) {
	if runs != nil {
		return runs, nil
	}
	return store.OpenRuns(ctx, tx, []string{issue})
}

// clearMergeForward drops the merge forward and forward read the record holds for the pull
// request of each task of issue (record.PullRequest.MergeForward and ForwardRead,
// record.Store.TaskPullRequests), on a move into awaiting_children (awaitChildren), where the
// issue waits on its open children, and when the issue leaves the workflow (leave), which ends
// the work of every task. A record that holds neither is not written. It answers only the pull
// requests whose asks it cleared, as the record held them before the clear, in task order, so a
// reader of the dropped asks reads them by the one rule every reader of the record's ask reads
// (record.OpenMergeForward). A pull request holding only a read is cleared but not returned.
func (e *Engine) clearMergeForward(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequest, error) {
	prs, err := e.store.TaskPullRequests(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	var cleared []record.PullRequest
	for _, pr := range prs {
		if pr.MergeForward == nil && pr.ForwardRead == nil {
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

// mergeForwardLanded records that a merge forward landed (dispatch://INFRA-4374 R1): pr's head,
// just moved by a synchronize (pullRequestSynchronized) or by a reopen at a head pushed while the
// pull request was closed (pullRequestOpened), is the first head off the one the merge forward was
// asked of. It runs in whatever phase issue stands in, and once for each ask: the
// record keeps the new head as the one the merge left (record.MergeForward.Landed), which is a
// new value rather than a change of the one the record holds, since a copy of the pull request
// shares it.
//
// The worker of the phase the issue stands in, when the landed reaches it - the planner, the
// tester, the reviewer, the merger or, at step, the role of the running step, a role the
// deployment or the plan defines (mergeForwardWorker, record.MergeForwardWorker) - is told the old
// head and the new one and to read what the merge changed before it goes on
// (record.MergeForwardLanded), unless that worker pushed the merge: for an ask that names its
// agent (record.MergeForward.Agent) of a role other than the merger, the worker this task's own
// runs give it (taskWorker) is that agent; otherwise the worker's claim is the claim of the agent
// of the task's implementation step (pushedMerge), asked for the merge, at its own step or at
// another step its key works. The reviewer is asked for no review of
// the new head: a forward merge after the reviewer's approval needs none. Before the sign-off the
// architect reads the head the merge left, and after it the merger merges that head once the
// checks the repository requires pass, as the landed tells it in merging and its task says
// (task). A reviewer step still to come reviews the head the issue stands at when it runs.
// The architect and the role asked are told nothing more: the architect's checks-red notice
// already said the merge was asked for, and the role asked pushed it; in merging that role is the
// merger, which the landed reaches as the worker of merging. A tree that lingers
// (record.TreeLingers, where every role is suspended) records and tells nothing.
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
	// The landed reaches the role of the open run of pr's task where the issue stands
	// (mergeForwardWorker), and nothing where that role's agent pushed the merge (pushedMerge).
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	worker, told := e.mergeForwardWorker(issue, runs, pr.Task, at, record.MergeForwardLanded, s.walk.deployment(e.cfg.Deployment))
	if told && record.MergeForwardOwedAt(*asked, issue, at) {
		var pushed bool
		if asked.Agent != "" && asked.Asked() != claim.RoleMerger {
			current, err := taskWorker(s, worker, runs)
			if err != nil {
				return err
			}
			pushed = current == asked.Agent
		} else {
			var err error
			pushed, err = e.pushedMerge(ctx, tx, s, at, worker, runs)
			if err != nil {
				return err
			}
		}
		if !pushed {
			recipients = append(recipients, roleRecipient{issue: issue.Key, role: worker, row: issue.Key})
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

// pushedMerge says whether worker, the worker of s's task where its copy stands at at, is the
// agent of the task's implementation step there (implementationAgent): that role itself, or, on a
// stored walk, a role whose step that agent's key works too (oneAgent over runs, the issue's open
// runs). That agent was asked for the merge and pushed it, so the landed tells it nothing
// (mergeForwardLanded). A run with no plan rows has one claim for each role.
func (e *Engine) pushedMerge(ctx context.Context, tx pgx.Tx, s TaskScope, at phase.Phase, worker claim.Role, runs []record.Run) (bool, error) {
	pusher, ok := implementationAgent(s.walk, at)
	switch {
	case !ok:
		return false, nil
	case pusher == worker:
		return true, nil
	case !s.walk.Stored:
		return false, nil
	}
	return oneAgent(s.issue, runs, worker, pusher)
}

// mergeForwardWorker is the worker of the phase issue stands at (at) that a merge forward's
// message of step reaches (record.MergeForwardWorker over runs, the issue's open runs: at step, the
// role of the open run of a step of task there, task the task of the pull request the merge forward
// is of, "" for any task), and false where none does: a phase whose role is told nothing, and a
// step whose role d, the engine's deployment as the issue's walk reads it (Walk.deployment,
// deploymentOfPlan: with each role the plan in force defines), no longer defines (lostRole). Such a
// role's task is stopped (stopLostRole), and the owner's next version of the plan, or a person who
// defines the role again and sets the root back to todo, starts it again; so a hold or a landed
// message to the role is no work of the issue's, and a message held for its released claim would
// bring that claim back (the daemon's deliverHeld). The messages a merge forward sends the step's
// role all read it: its hold when the ask is made (mergeForward) and at each start (holdSentWorker,
// and holdStartedWorker through the same lostRole, which the hold decision reads: holdOf, lostOn),
// and its landed (mergeForwardLanded). A row of such a message already queued ends undelivered
// (leftMergeForwardAt).
func (e *Engine) mergeForwardWorker(issue record.Issue, runs []record.Run, task string, at phase.Phase, step record.MergeForwardStep, d plan.Deployment) (claim.Role, bool) {
	worker, reaches := record.MergeForwardWorker(step, issue, runs, task, at)
	if !reaches || lostRole(worker, d) {
		return "", false
	}
	return worker, true
}

// lostRole says whether deployment lost role: whether role is a role of a deployment's own
// (claim.IsDeploymentRole) that deployment does not define, so no role may start a step of it and
// no message may wake its claim. It is the one rule of a lost role, for a step and a message
// alike. Legion's six roles (claim.Roles) are never lost, whatever deployment is read: the merger
// and the architect, which a merge forward can tell, name no step, so no deployment's table holds
// them, and the other four are in every deployment an engine holds (config.Config.Deployment, and
// New's default). acceptance, the step of Legion's own that the architect works, has the shape of
// a role of a deployment's own, and every such deployment defines it too. A caller that reads a
// role of an issue's plan passes the deployment with the plan's roles (Walk.deployment,
// deploymentOf, deploymentOfPlan), since a role the plan in force defines is no lost role.
func lostRole(role claim.Role, deployment plan.Deployment) bool {
	return claim.IsDeploymentRole(role) && !deployment.Defines(string(role))
}

// deploymentOf is d as issue reads it at its generation: d's roles and each role the plan of that
// generation defines (planDeployment over record.Store.PlanRoleDefinitions, the roles' names, types
// and models alone), so a role of the plan in force is no role the deployment lost (lostRole), as
// a walk of the issue reads it (Walk.deployment). A generation whose plan defines no role is d.
func deploymentOf(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, d plan.Deployment) (plan.Deployment, error) {
	roles, err := store.PlanRoleDefinitions(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return d, err
	}
	return planDeployment(roles, d), nil
}

// deploymentOfPlan is d as the issue whose plan stored is reads it: d's roles and each role stored
// defines (planDeployment), d for a run with no plan rows (stored nil). It is deploymentOf for a
// caller that read the plan already.
func deploymentOfPlan(stored *record.StoredPlan, d plan.Deployment) plan.Deployment {
	if stored == nil {
		return d
	}
	return planDeployment(record.PlanRoles(stored.Roles), d)
}

// lostOn says whether d, as issue reads it (deploymentOf), lost role (lostRole). d is the engine's
// deployment. The plan only adds roles to a deployment, and a role that d keeps every deployment
// with more roles keeps too, so the plan is read only where d alone loses role.
func lostOn(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, d plan.Deployment, role claim.Role) (bool, error) {
	if !lostRole(role, d) {
		return false, nil
	}
	planned, err := deploymentOf(ctx, store, tx, issue, d)
	if err != nil {
		return false, err
	}
	return lostRole(role, planned), nil
}

// MergeForwardAt reads in tx what a merge-forward message (record.MergeForwardMessage) of issue
// key to role about its pull request number is judged by: the issue, whether its tree lingers
// (record.TreeLingers) and the pull request the message is about (mergeForwardPullRequest), and,
// for a withdrawal of an ask that pull request no longer holds, where its task stands on the plan
// of the issue's generation (withdrawnAtOf). It returns the issue and that pull request, with why
// a message of step to role about the merge forward asked of head is no longer to be delivered
// (leftMergeForwardAt), "" while it is. deployment is the roles of a step the running engine holds
// (Engine.Deployment), which the daemon's outbox takes from that engine, so a row a daemon wrote
// before a restart is judged by the deployment of the daemon that runs now, and the roles the plan
// of the issue's generation defines are read beside them where deployment alone loses the role
// (deploymentOf), or from the plan the withdrawal's read holds (deploymentOfPlan). An issue the
// record does not hold is a nil issue, no pull request and no reason.
// The daemon's executor is its one caller: it reads the rule in one transaction at each attempt of
// a row, just before it delivers (the daemon's mergeForwardMessage), so the executor judges each
// queued row by this rule, and no row outlives the state it was written for. The workflow calls
// neither this nor leftMergeForwardAt: it writes these rows only in states the rule accepts. The
// rule is kept beside mergeForward and mergeForwardLanded, which write the rows,
// mergeForwardWorker, which picks the worker they tell, and clearMergeForward, which drops the ask
// they are about, since it restates their states for a row already queued. It is exported for that
// executor. The pull request is its row alone (record.Store.TaskPullRequestRows): the executor
// names its repository and writes nothing of it.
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
	var withdrawn withdrawnAt
	switch {
	case msg.Step == record.MergeForwardWithdrawn && pr != nil && pr.MergeForward == nil:
		stored, err := store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return nil, nil, "", err
		}
		deployment = deploymentOfPlan(stored, deployment)
		if withdrawn, err = withdrawnAtOf(*issue, stored, *pr); err != nil {
			return nil, nil, "", err
		}
	case lostRole(msg.Role, deployment):
		if deployment, err = deploymentOf(ctx, store, tx, *issue, deployment); err != nil {
			return nil, nil, "", err
		}
	}
	return issue, pr, leftMergeForwardAt(*issue, lingers, pr, deployment, msg.Role, msg.Step, msg.Head, withdrawn), nil
}

// messagePullRequest is the pull request of issue the merge-forward message msg is about, as
// MergeForwardAt judges it: the issue's row of the repository and number msg names
// (record.MergeForwardMessage.RepoOf), none where that row is another issue's; for a message that
// names no number, the row of the task whose ask is of msg's head, else the row of the task that
// merges. Each is the pull request's row alone (record.Store.PullRequestRowByNumber,
// TaskPullRequestRows and MergePullRequestRow).
func messagePullRequest(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, msg record.MergeForwardMessage) (*record.PullRequest, error) {
	if msg.PullRequest > 0 {
		pr, err := store.PullRequestRowByNumber(ctx, tx, msg.RepoOf(issue.GitHubRepo), msg.PullRequest)
		if err != nil {
			return nil, err
		}
		if pr != nil && pr.Issue != issue.Key {
			pr = nil
		}
		return pr, nil
	}
	prs, err := store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.MergeForward != nil && pr.MergeForward.Head == msg.Head })
	if at >= 0 {
		return &prs[at], nil
	}
	return store.MergePullRequestRow(ctx, tx, issue.Key)
}

// mergeForwardPullRequest is the pull request of issue key a merge-forward message about pull
// request number is about (record.MergeForwardMessage.PullRequest): the issue's row of that number
// among each task's (rows, pullRequestNumbered), nil for none. A pull request has one head branch,
// so one row of the issue holds its number, while two tasks whose heads are one commit can each
// hold an ask of that head, so the number and not the head finds the row. A reader that writes the
// row back reads the rows whole (record.Store.TaskPullRequests: recordAskEnd); one that only
// judges the message reads them alone (TaskPullRequestRows: MergeForwardAt).
func mergeForwardPullRequest(ctx context.Context, tx pgx.Tx, rows func(context.Context, pgx.Tx, string) ([]record.PullRequest, error),
	key string, number int) (*record.PullRequest, error) {
	prs, err := rows(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	return pullRequestNumbered(prs, number), nil
}

// pullRequestNumbered is the pull request of prs numbered number, nil for none.
func pullRequestNumbered(prs []record.PullRequest, number int) *record.PullRequest {
	if at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.Number == number }); at >= 0 {
		return &prs[at]
	}
	return nil
}

// pullRequestOfTaskIn is the pull request of prs, each task's of an issue in task order
// (record.Store.TaskPullRequests, TaskPullRequestRows), whose task is task
// (record.PullRequest.Task), nil for none: the first, as record.Store.PullRequestOfTask reads it,
// which for the task "" of a run with no plan rows is the row on the issue's own branch.
func pullRequestOfTaskIn(prs []record.PullRequest, task string) *record.PullRequest {
	if at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.Task == task }); at >= 0 {
		return &prs[at]
	}
	return nil
}

// agentTask is the task of issue's run whose pull request a reader of the merge forward owed to or
// holding role's agent reads (holdSentWorker, askAgain, owedAskClause), and the conflict notices a
// phase worker's launch is told (conflictNoticesAtLaunch) are of, as record.PullRequest.Task
// keys it: the task of the run the claim of token runs (claimRunTask, the claim read as factClaim
// reads a fact's claim of role): its open run, a held step's among them, and where it runs none
// open - an implementer whose ask is owed, or whose claim failed, while its task stands at a later
// step - its latest run at the issue's generation; else the task that merges
// (record.StoredPlan.MergingTask). stored is the plan of issue's run, which the caller read: the
// plan of the scope it holds (TaskScope.plan), or its own read where it holds none. A run with no
// plan rows (stored nil) reads "", whose row is the issue's own, and each reading of a plan of one
// task reads its one task, which holds the issue's branch (record.StoredPlan.TaskOfBranch), so
// either reads the issue's own pull request. It reads through store, since askAgain runs in the
// daemon's executor with no engine (MergeForwardAskEnded).
func agentTask(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role, token claim.Token) (string, error) {
	if stored == nil {
		return "", nil
	}
	if task, ran, err := claimRunTask(ctx, store, tx, issue, factClaim(issue, role, token)); err != nil || ran {
		return task, err
	}
	merging, _ := stored.MergingTask()
	return merging, nil
}

// leftMergeForwardAt says why a merge-forward message of step to role about the merge forward
// asked of head is no longer to be delivered, or "" while it is: the issue is in the workflow, its
// tree does not linger (lingers, record.TreeLingers), role is not a role of the deployment that
// deployment no longer defines (lostRole: neither the deployment nor the plan in force of the
// issue, which MergeForwardAt reads beside it), and the pull request the record holds for it (pr,
// nil for none) is open; then a withdrawal is judged by its own rules (withdrawalLeft, which reads
// withdrawn, where the task of pr stands), and every other step goes while pr holds a merge forward
// of head (record.PullRequest.MergeForward) that, for an ask or a hold, has not landed. In each
// other state the message would tell its role of work nobody wants any more. The roles of a tree
// that lingers are suspended. A role the deployment no longer defines is one a restart dropped
// after the row was queued: mergeForwardWorker writes no row to it, the boot stopped its task
// (stopLostRoles), and a delivery would wake its released claim, whose launch then fails for want
// of the role. The workflow drops the ask on a move into the task's implementation step or
// awaiting_children and when the issue leaves the workflow (clearMergeForward), and a merge forward
// of another head is a newer ask, which has its own messages. A pull request that is not open ends
// every step: mergeForward asks nothing for one, and no ask, hold or review is delivered while it
// is closed or merged. A same-head reopen queues the ask and the hold again where the merge is
// still owed (askAtReopen). The ask and the hold end at the landing (record.MergeForward.Landed):
// role-message rows run in no order of the issue's, so a hold still queued would reach the worker
// after its landed and tell it to wait for a head that already came, and an ask would ask for a
// merge already pushed. A message to the merger ends when the issue no longer stands in merging
// (record.StandsIn): a backward move gives the workspace to an earlier phase, where the merger must
// not be woken to write or merge. An ask and a hold end once the merge of their head is owed to
// nobody where the issue stands (record.MergeForwardOwedAt), the one rule the hold at a start, the
// fence and the landed message read too, and an ask ends once the record's ask of its head names
// another role (record.MergeForward.Asked): one merge of one head has one asked role at a time, and
// the merger asked in merging ends the ask of the same head made at the task's implementation step,
// which the withdrawal tells its agent (record.MergeForwardWithdrawn). An ask to a claim that ended
// is the daemon's to end (its deliverHeld), and the ready of the role's next launch asks again
// (askAgainAtLaunch). The record keeps the ask and its earlier landings, so their completion fences
// still stand. The landed is the landing's own message, and it still goes after it while its role
// applies; so does a queued review (record.MergeForwardReview), which nothing writes, since a
// merger task composed with it waits for that review's approval.
func leftMergeForwardAt(issue record.Issue, lingers bool, pr *record.PullRequest, deployment plan.Deployment, role claim.Role, step record.MergeForwardStep, head string,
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
	case role == claim.RoleMerger && !record.StandsIn(issue, phase.Merging):
		return fmt.Sprintf("the issue no longer stands in merging, at phase %s", record.StandsAt(issue))
	case step == record.MergeForwardWithdrawn:
		return withdrawalLeft(issue, *pr, withdrawn, role, head)
	case pr.MergeForward == nil:
		return "the record holds no merge forward"
	case pr.MergeForward.Head != head:
		return fmt.Sprintf("the merge forward the record holds is of head %s", pr.MergeForward.Head)
	case (step == record.MergeForwardAsk || step == record.MergeForwardHold) && pr.MergeForward.Landed != "":
		return fmt.Sprintf("the merge forward landed at head %s", pr.MergeForward.Landed)
	case step == record.MergeForwardAsk && role != pr.MergeForward.Asked():
		return fmt.Sprintf("the merge forward of head %s is asked of the %s", head, pr.MergeForward.Asked())
	case (step == record.MergeForwardAsk || step == record.MergeForwardHold) && !record.MergeForwardOwedAt(*pr.MergeForward, issue, record.StandsAt(issue)):
		return fmt.Sprintf("the merge of head %s is owed to no role while the issue stands at phase %s", head, record.StandsAt(issue))
	}
	return ""
}

// withdrawalLeft says why the withdrawal of role's ask of head (record.MergeForwardWithdrawn), a
// row that passed the checks of every step (leftMergeForwardAt), is no longer to be delivered, or
// "" while it is. pr is the open pull request the record holds for it, and at is where the task of
// pr stands, which MergeForwardAt reads only where pr holds no merge forward (withdrawnAt).
//
// Where pr holds a merge forward, the withdrawal goes while it is of head and its role does not owe
// it again where the issue stands (record.MergeForwardOwedAt): a merge forward of another head is a
// newer ask, which has its own messages, and an ask its role owes again is that role's work once
// more. An ask the merger's ask replaced and one marked withdrawn are owed to the role no more,
// and the withdrawal goes. A landed ask is no exception: while its role still owes it where the
// issue stands, the withdrawal ends.
//
// Where pr holds none, the withdrawal goes only where a merge forward stands where the task stands
// (mergeForwardStands) and role is not the agent of the implementation step the task stands at
// (Walk.atImplementation, implementationAgent). The entry into a step of the type implementation
// drops the ask whose withdrawal the entry queued (withdrawStaleAsk, mergeForwardOnEntry), and the
// role whose ask it was is told to stop merging wherever the task goes from there, a step of that
// role's own among them. A withdrawal to the agent of the implementation step the task stands at
// ends, since that step's own work is the merge: an implementer told in testing that its ask is
// withdrawn and sent back into implementing, whose entry drops the ask, merges there as its own
// work. Where no merge forward stands, the record dropped the ask with a stretch of work that is
// over, and the row ends undelivered: a parent waiting in awaiting_children, all of whose queued
// rows end so (awaitChildren), and the run of a new generation, whose clear dropped the ask
// (record.Store.ClearGeneration), from admitted until it reaches its implementation step.
func withdrawalLeft(issue record.Issue, pr record.PullRequest, at withdrawnAt, role claim.Role, head string) string {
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
	case asked.Asked() == role && record.MergeForwardOwedAt(*asked, issue, record.StandsAt(issue)):
		return fmt.Sprintf("the %s is asked for head %s again", role, head)
	}
	return ""
}

// withdrawnAt is where the task of the pull request a withdrawal is about stands, which the
// withdrawal of an ask the record no longer holds is judged by (withdrawalLeft): whether a merge
// forward stands at the task's place (mergeForwardStands), and the role of the agent that does the
// implementation work of the step the task stands at (implementationAgent), "" where the task
// stands at no such step (Walk.atImplementation). MergeForwardAt reads it for such a withdrawal
// alone (withdrawnAtOf), the one row withdrawalLeft reads it for; every other row is judged with
// the zero value.
type withdrawnAt struct {
	stands bool
	agent  claim.Role
}

// withdrawnAtOf is where the task of pr, a pull request of issue, stands (withdrawnAt), on stored,
// the plan of the issue's run, nil for a run with no plan rows: read on pr's scope
// (pullRequestScopeIn), as every fact of the pull request is. The phase and the place are the ones
// the task's standing names (TaskScope.standsAt, placedAt), as mergeForward reads them, so a parent
// held for its children stands where its task does on the line of the retro beside the merge.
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

// mergedForwardHead says whether pr stands at the head a landed merge forward left
// (mergeForwardLanded): the record's ask landed, and the head is still the one the merge left. The
// merger's task reads it (task), so a merger started at that head is told to merge it once the
// checks the repository requires pass, with no new review.
func mergedForwardHead(pr record.PullRequest) bool {
	asked := pr.MergeForward
	return asked != nil && asked.Landed != "" && asked.Landed == pr.HeadSHA
}

// mergedForwardRefusal is the completion fence of a merge forward: a
// completion of planning, testing, reviewing, step or retro whose commit is the head a merge
// forward was asked of, once that merge landed and the pull request stands at another head,
// reports work on code the issue no longer stands on, and is refused with
// HANDOFF_HEAD_MERGED_FORWARD (handoff), which moves nothing. The workflow keeps that refusal
// under the completion's key (intake.ApplyFact), so a completion at the new head, its handoff
// record naming that head where its phase writes one, is a new key and is applied. The merge
// forward is the record's ask once it landed (landingOf: the landing a synchronize read, or the
// head the pull request merged at past the head asked, where no landing was read) or any that
// landed before it in the same stretch of work (record.MergeForward.Earlier, mergedForwardOf), so
// a head the first merge replaced stays fenced after the head that merge left conflicts in its
// turn and is merged forward again. The refusal names the head that merge replaced, the head it
// left and the head the pull request stands at now, and tells the role to read what the merge
// changed and complete again at that head.
//
// A completion that names no commit is refused the same way once a merge forward of the record's
// stretch of work landed: the tester and the reviewer take their commit from the head their
// handoff record names, and a record that holds no head that parses reports none
// (packages/pi-shared/src/handoff-record.ts), so such a completion says nothing about which head
// its work judged, as the completion route's entry fence holds of a completion behind its entry
// (intake.BehindEntryClause), and the head it judged may be the one the merge replaced. That
// refusal names the head the pull request stands at now and the head the newest merge forward
// that landed left, whose merge the role can read, and tells the role to do the phase's work at
// the head the pull request stands at and complete again at it.
//
// Neither refusal sends the role to the head the pull request stands at while the record's ask of
// that head has not landed and its hold told that role to wait (heldWorker, by
// record.MergeForwardHolds) - the head an earlier merge left conflicts in its turn, its merge
// forward is asked in the phase the completion reports or before the move that started that phase,
// and the hold reaches the role that completes it (record.MergeForwardWorker) - since that hold
// tells the role not to complete at that head (record.MergeForwardHold). At step that role is the
// role of the open run of the pull request's task there (record.MergeForwardWorker), the one
// mergeForwardLanded tells at the landing, whichever role of the deployment the hold first reached.
// Then the refusal names the head the pull request stands at, says its merge forward is asked and
// has not landed, and tells the role to wait for the daemon's landed message
// (record.MergeForwardLanded) and do the phase's work at the head that message names
// (mergedForwardFence.Wait). That wait is told only to a role the ask's hold was sent to: every
// other completion is answered as above, at the head the pull request stands at, since no hold told
// its role not to complete there. The implementer, whose completion of retro is fenced, is sent no
// hold, the merge being its own to make; and an ask made at the implementation step
// (record.MergeForward.Own) sends none, and stands into the next step when the move there does not
// ask again (mergeForwardOnEntry), as at a head the record no longer holds in a confirmed conflict.
// The owed route reads the same rule (api's owedBy), so a role this answers with the wait is one
// that route tells it owes no completion.
//
// A phase that ends with a handoff record is told to write it again, with its `head` set to the
// head the role is told to complete at, since a completion naming the record it already named is
// the one the route answers as received (api/handoff.go) and the commit the completion reports is
// the head the record names.
//
// The fence is the merge forward's alone, not every push's: a completion at the current head, at
// a head no merge forward replaced, naming no commit while no merge forward has landed, or of any
// other phase passes it. handoff asks it only of a completion of the phase the issue stands in,
// so a completion of a phase the issue has left passes it too: that completion moves nothing, and
// its handoff is the report of the work the role did before the move, which the next phase reads
// (leftItsPhase). The reviewer whose approval moved the issue on completes reviewing after the
// move, at the head it reviewed, and a landed merge forward asks it for no new review, so a
// refusal would lose the report of that review for good.
//
// The fence knows a head by its name alone, which leaves one completion it cannot judge. A role of
// the deployment reports the commit its workspace stands on (`@-`, pi-shared's handoff-record.ts),
// so where that role made a commit of its own above a head a merge forward replaced, its
// completion names that commit: neither the replaced head nor the head the pull request stands at,
// it passes. Refusing it would take the commit's ancestry, which the daemon does not hold: the
// record keeps each merge forward's replaced head and the head it left, not a commit graph, and a
// commit the role did not push is on no remote that GitHub could be asked about. Such a
// completion is taken, and the troubleshooting guide's "The work loops or stops" says how an
// operator finds it and sends the task back to the step.
//
// It answers false where it does not refuse.
func mergedForwardRefusal(issue record.Issue, runs []record.Run, role claim.Role, reported phase.Phase, commit string, pr *record.PullRequest) (mergedForwardFence, bool) {
	switch reported {
	case phase.Planning, phase.Testing, phase.Reviewing, phase.Step, phase.Retro:
	default:
		return mergedForwardFence{}, false
	}
	if pr == nil || pr.MergeForward == nil || commit == pr.HeadSHA {
		return mergedForwardFence{}, false
	}
	asked := pr.MergeForward
	fence := mergedForwardFence{Issue: issue.Key, Role: role, Reported: reported, Number: pr.Number, Head: pr.HeadSHA, Base: asked.Base}
	landing := landingOf(pr)
	if commit == "" {
		fence.Landed = landing
		if fence.Landed == "" && len(asked.Earlier) > 0 {
			fence.Landed = asked.Earlier[len(asked.Earlier)-1].Landed
		}
		if fence.Landed == "" {
			return mergedForwardFence{}, false
		}
	} else {
		replaced, ok := mergedForwardOf(asked, landing, commit)
		if !ok {
			return mergedForwardFence{}, false
		}
		fence.Replaced, fence.Landed = replaced.Head, replaced.Landed
	}
	held, holds := heldWorker(issue, runs, *pr, record.StandsAt(issue))
	fence.Wait = holds && held == role
	return fence, true
}

// mergedForwardRefusalOf is mergedForwardRefusal as the completion route judges it (handoff), with
// the issue's open runs read in tx, which name the worker a hold reaches (heldWorker): where the
// fence tells role to wait for the open merge of the head the pull request stands at
// (mergedForwardFence.Wait), and the claim of role's worker is the claim the ask reached
// (askedClaimWorks), that merge is the completing agent's own to make, and no hold told it to wait
// (holdStartedWorker holds no such worker): the fence tells it to make the merge
// (mergedForwardFence.Own) in place of the wait. The runs are read only where the pull request
// records a merge forward, the one case the fence reads them.
func (e *Engine) mergedForwardRefusalOf(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, reported phase.Phase, commit string,
	pr *record.PullRequest) (mergedForwardFence, bool, error) {
	var runs []record.Run
	if pr != nil && pr.MergeForward != nil {
		var err error
		if runs, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
			return mergedForwardFence{}, false, err
		}
	}
	fence, fenced := mergedForwardRefusal(issue, runs, role, reported, commit, pr)
	if !fenced || !fence.Wait {
		return fence, fenced, nil
	}
	asked := pr.MergeForward.Asked()
	one, err := askedClaimWorks(issue, runs, role, *pr.MergeForward)
	if err != nil {
		return mergedForwardFence{}, false, err
	}
	if one {
		fence.Wait, fence.Own = false, asked
	}
	return fence, true, nil
}

// askedClaimWorks says whether the claim a merge forward asked reached works role's step of issue
// now (RoleWorker over runs, the issue's open runs): the claim the record holds the ask reached
// (record.MergeForward.Agent), so an ask of the owner, which the owner's claim works whatever the
// role of the step it stands at, is the owner's own merge there; and, for an ask a release before
// recorded with no agent, the worker on the asked role's step, one agent on both steps (oneAgent).
// The landing's pusher is judged apart (mergeForwardLanded), by this task's runs alone.
func askedClaimWorks(issue record.Issue, runs []record.Run, role claim.Role, asked record.MergeForward) (bool, error) {
	if asked.Agent == "" {
		return oneAgent(issue, runs, role, asked.Asked())
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, err
	}
	worker, err := RoleWorker(project, issue.Key, role, runs)
	return err == nil && worker == asked.Agent, err
}

// mergedForwardFence is a refusal of mergedForwardRefusal as the values its sentence is composed
// of (Message), so what the refusal tells its role is a value, not a reading of its words: the role
// whose completion is refused, which the refusal answers; the phase it reported; the pull request
// and the head it stands at; the base of the record's merge forward; the head the completion is
// at, which a merge forward replaced, "" for a completion that names none; the head that merge
// left, or the newest one that landed for a completion naming none, whose merge the role can read;
// and the instruction. Wait is the instruction to wait for the daemon's message that the open
// merge of Base onto Head landed and then do the phase's work at the new head that message names,
// told only to the role the ask's hold told to wait (heldWorker). Own is the role that open merge
// was asked of where the completing agent works that role's step too (mergedForwardRefusalOf),
// "" otherwise: that agent is told to make the merge itself and push it, and do the phase's work
// at the head it leaves. Otherwise the role is told to do the phase's work at Head now.
type mergedForwardFence struct {
	Issue    string
	Role     claim.Role
	Reported phase.Phase
	Number   int
	Head     string
	Base     string
	Replaced string
	Landed   string
	Wait     bool
	Own      claim.Role
}

// Message is the refusal's sentence: what the completion reports, the merge forward that replaced
// that head or the newest that landed, and the instruction Wait or Own names. A phase that ends with a
// handoff record is told to write it again, its `head` set to the head it completes at.
func (f mergedForwardFence) Message() string {
	var clause string
	if f.Replaced == "" {
		clause = fmt.Sprintf("names no head, so it says nothing about which head its work judged, and a merge of %s forward landed at head %s",
			f.Base, f.Landed)
	} else {
		clause = fmt.Sprintf("is at head %s, and a merge of %s forward replaced that head with head %s", f.Replaced, f.Base, f.Landed)
	}
	again := "complete again at that head"
	if word, _, ok := phase.Handoff(f.Reported); ok {
		again = fmt.Sprintf("write this phase's handoff again with `dispatch handoff-write --issue %s --phase %s --body-file <file>`, its `head` set to that head, and complete again naming it",
			f.Issue, word)
	}
	var next string
	switch {
	case f.Wait:
		next = fmt.Sprintf("Pull request #%d stands at head %s now, and the merge of %s forward onto head %s is asked and has not landed. Wait for the daemon's message that this merge landed, do the phase's work at the new head that message names, then %s; this completion changed nothing",
			f.Number, f.Head, f.Base, f.Head, again)
	case f.Own != "":
		next = fmt.Sprintf("Pull request #%d stands at head %s now, and the merge of %s forward onto head %s is asked of you, as the %s, and has not landed: the merge is yours to make. Merge %s forward and push it, do the phase's work at the head that merge leaves, then %s; this completion changed nothing",
			f.Number, f.Head, f.Base, f.Head, f.Own, f.Base, again)
	default:
		next = fmt.Sprintf("Pull request #%d stands at head %s now. Read what the merge changed with `git show --remerge-diff %s`, do the phase's work at head %s, then %s; this completion changed nothing",
			f.Number, f.Head, f.Landed, f.Head, again)
	}
	return fmt.Sprintf("the %s's completion of phase %s of %s %s. %s", f.Role, f.Reported, f.Issue, clause, next)
}

// Result is the refusal as the completion route answers it: HANDOFF_HEAD_MERGED_FORWARD with
// Message.
func (f mergedForwardFence) Result() intake.Result {
	return refused("HANDOFF_HEAD_MERGED_FORWARD", f.Message())
}

// mergedForwardOf is the merge forward of the record's stretch of work that replaced commit: the
// ask the record holds, asked, when it landed at landed (landingOf) and commit is its head, or else
// the newest of the merge forwards that landed before it (record.MergeForward.Earlier) whose head
// commit is. It answers false where no merge forward the record keeps replaced commit.
func mergedForwardOf(asked *record.MergeForward, landed, commit string) (record.LandedMergeForward, bool) {
	if landed != "" && asked.Head == commit {
		return record.LandedMergeForward{Head: asked.Head, Landed: landed}, true
	}
	for i := len(asked.Earlier) - 1; i >= 0; i-- {
		if asked.Earlier[i].Head == commit {
			return asked.Earlier[i], true
		}
	}
	return record.LandedMergeForward{}, false
}

// conflictConfirmDone releases a first conflicting read that no second read confirmed or
// released (intake.ConflictConfirmDone): the second read's row (record.ConflictConfirm) read
// GitHub's UNKNOWN up to its last attempt, or no read of it succeeded (Unread). The first read is
// cleared while the record still holds the row's own, of the fact's head and made at its
// FirstReadAt, so the next read that finds the head conflicting starts the two reads again
// (mergeability), and the release is logged with both reads as a MERGEABLE release is. A record
// that holds no first read of that head and time - a later read already confirmed or released
// it, the head moved and a read of the new head made one of its own, or a MERGEABLE read released
// it and a later CONFLICTING read of the same head made a newer one, whose own row reads it - is
// left as it is. It acts on nothing and moves nothing. The record is the pull request the fact
// names, among each task's of the issue (record.Store.TaskPullRequests), so the release writes
// that row and no other task's.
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
