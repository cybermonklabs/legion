package workflow

import (
	"context"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// pushHeldLine is the line logged for each send PushHold holds.
const pushHeldLine = "workflow: push held, tree waits on a person"

// PushHold is the rule that holds the daemon's sends to the roles that push to a tree's pull
// requests while the tree waits on a person: a merge-forward ask and the hold that goes with it, a
// conflict notice, a CI message and a CI settlement's wake. Each push reruns the repository's CI,
// and a tree that waits on a person's answer is not changed by a push. A role that pushes nothing
// (pushesTo) is told and woken as ever while the tree waits.
//
// A tree waits on a person while its root holds an open question of the tree on the person's turn,
// or an approval request of the document the root's standing gate is on, on the person's turn:
// the wait admission starts a root on (waitSubject). A root does not wait for this rule in the
// awaiting_person phase alone: an architect that asks a question and goes on working leaves the
// tree waiting on the answer. When the wait ends, resumePushes brings each pull request of the
// tree current once.
//
// Steps are the deployment's gated steps (Config.Steps), and Log is where a held send is logged.
// The workflow holds one for its engine (Engine.pushHold), and the daemon's executor one of its own
// for the rows it fences on delivery (MergeForwardAt, ConflictNoticeAt).
type PushHold struct {
	Steps []record.DesignStep
	Log   *slog.Logger
}

// pushHold is the engine's PushHold.
func (e *Engine) pushHold() PushHold { return PushHold{Steps: e.cfg.Steps, Log: e.log} }

// pushesTo says whether role pushes to its issue's pull requests, which is whom PushHold holds a
// send to. Every role of an issue but two shares its workspace and pushes its branch
// (prompts/go/worker-common.md): the planner its commits, the implementer its work, the tester its
// red tests, the merger a merge of the base forward, and a step role of the deployment, which
// composes that same part. The two are the architect, which works no branch, and the reviewer,
// which creates no commit and pushes nothing (prompts/roles/reviewer.md).
func pushesTo(role claim.Role) bool {
	return role != claim.RoleArchitect && role != claim.RoleReviewer
}

// holds says whether issue's tree waits on a person. Where it does, it logs on the commit of tx
// one pushHeldLine that names send, attributes and what the tree waits on (the question, or the
// document and version of the approval request).
func (h PushHold) holds(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, send string, attributes ...any) (bool, error) {
	waiting, waits, err := treeWait(ctx, records, tx, h.Steps, issue.Tree)
	if err != nil || !waits {
		return false, err
	}
	log := h.Log
	if log == nil {
		log = slog.Default()
	}
	args := append([]any{"issue", issue.Key, "tree", issue.Tree, "send", send}, attributes...)
	args = append(args, waitAttributes(waiting)...)
	store.OnCommit(ctx, func() { log.Info(pushHeldLine, args...) })
	return true, nil
}

// treeWait is what tree waits on a person for, and whether it does (waitSubject), as the record
// holds the root's asks and gates in tx. A tree with no ask on the person's turn waits on nothing,
// whatever its gates (withHuman reads a gate's approval request as one of those asks), so its
// gates are not read.
func treeWait(ctx context.Context, records record.Store, tx pgx.Tx, steps []record.DesignStep, tree string) (record.Awaiting, bool, error) {
	asks, err := records.RootAsks(ctx, tx, []string{tree})
	if err != nil || !slices.ContainsFunc(asks[tree], record.RootAsk.WithHuman) {
		return record.Awaiting{}, false, err
	}
	gates, err := records.GatesOf(ctx, tx, tree)
	if err != nil {
		return record.Awaiting{}, false, err
	}
	waiting, waits := waitSubject(asks[tree], steps, gates, record.EventMark{})
	return waiting, waits, nil
}

// waitAttributes names what a tree waits on: the approval request's document and version, or the
// question.
func waitAttributes(waiting record.Awaiting) []any {
	if waiting.GateVersion != 0 {
		return []any{"artifact", waiting.Artifact, "version", waiting.GateVersion}
	}
	return []any{"ask", waiting.Ask}
}

// askEndsWait says whether writing after over before, the mirror row of one of root's asks as the
// record holds it in tx, ends root's tree's wait on a person: the tree waits with before and does
// not with after. Only a row that was with the person can end the wait. It answers what the wait
// was on.
func (e *Engine) askEndsWait(ctx context.Context, tx pgx.Tx, root record.Issue, before, after record.RootAsk) (record.Awaiting, bool, error) {
	if !before.WithHuman() {
		return record.Awaiting{}, false, nil
	}
	gates, err := e.store.GatesOf(ctx, tx, root.Key)
	if err != nil {
		return record.Awaiting{}, false, err
	}
	read, err := e.store.RootAsks(ctx, tx, []string{root.Key})
	if err != nil {
		return record.Awaiting{}, false, err
	}
	asks := read[root.Key]
	waited, waits := waitSubject(asks, e.cfg.Steps, gates, record.EventMark{})
	if !waits {
		return record.Awaiting{}, false, nil
	}
	asks = slices.Clone(asks)
	for i := range asks {
		if asks[i].Ask == after.Ask {
			asks[i] = after
		}
	}
	_, still := waitSubject(asks, e.cfg.Steps, gates, record.EventMark{})
	return waited, !still, nil
}

// gateEndsWait says whether writing gates over before, the gates of issue key, ends its tree's
// wait on a person: key is a tree root whose tree waits with before and does not with gates. It
// answers the root and what the wait was on. The wait is tested on the asks first, so a gate write
// that ends no wait, as almost every one is, reads no issue.
func (e *Engine) gateEndsWait(ctx context.Context, tx pgx.Tx, key string, before, gates map[record.DesignStep]record.DesignGate) (*record.Issue, record.Awaiting, bool, error) {
	asks, err := e.store.RootAsks(ctx, tx, []string{key})
	if err != nil {
		return nil, record.Awaiting{}, false, err
	}
	waited, waits := waitSubject(asks[key], e.cfg.Steps, before, record.EventMark{})
	if !waits {
		return nil, record.Awaiting{}, false, nil
	}
	if _, still := waitSubject(asks[key], e.cfg.Steps, gates, record.EventMark{}); still {
		return nil, record.Awaiting{}, false, nil
	}
	root, err := e.store.Issue(ctx, tx, key)
	if err != nil || root == nil || !claim.IsTreeRoot(root.Key, root.Tree) {
		return nil, record.Awaiting{}, false, err
	}
	return root, waited, true, nil
}

// resumePushes brings each open pull request of root's tree current once, now that the tree no
// longer waits on a person (waited names what it waited on). It walks each pull request of each
// member's set (record.Store.PullRequestSetsOf): each task's, and each the member links, in any
// repository. Each is read on the copy of its member its task stands at (pullRequestScopeIn), as
// the act that held its sends read it.
//
// The record's merge-forward ask still owed, which the wait recorded unsent (mergeForward), is
// queued to the claim of the worker on the asked role's step of that task (ScopeWorker) at that
// claim's current launch, by the rule every later send of the ask follows (queueAsk): only to a
// launch later than the one the ask was last told, and not beside a row of it still queued. The
// hold of the phase's worker it keeps waiting goes with it where that worker pushes and the ask was
// never sent (holdStartedWorker): the wait held only that hold. A worker an ask sent before the wait
// keeps waiting was held for it as ever, at the ask or at its start, and gets no second hold; the
// reviewer's went when the ask was recorded.
// A conflict notice assigned and not yet delivered is sent to its owner's current launch
// (tellConflictAgain). The wait held each of these, and no ready comes for a launch already up.
// Each role whose CI message the wait held is told the settlement the wait held where it still
// stands for the head (tellHeldChecks), and the wait's mark is cleared on every member's pull
// request, whether or not anyone is told: a member that left the workflow (clearLeftMarks), a pull
// request that is no longer open, an issue awaiting its children and a tree that lingers are told
// nothing, and keep no mark a later wait would read as its own.
//
// GitHub's merge state is read again only for a pull request whose decision the wait could have
// kept: a conflict confirmed at its head (classify.ConflictRound) with no ask owed for it, which is
// a conflict notice the wait held from a role that pushes (tellConfirmedConflict). The read decides
// on it as any read does (mergeability). An issue in merging is read once rather than by a ladder
// (classify.MergeStateReadOnce), in its base's batch (Config.ReadBaseMergeStates), as a base push
// reads it; any other is read by Config.ReadMergeState. A tree that lingers resumes nothing but
// the clearing.
func (e *Engine) resumePushes(ctx context.Context, tx pgx.Tx, root record.Issue, waited record.Awaiting) error {
	lingers, err := record.TreeLingers(ctx, e.store, tx, root.Tree)
	if err != nil {
		return err
	}
	members, err := e.store.TreeIssues(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	if err := e.clearLeftMarks(ctx, tx, members); err != nil {
		return err
	}
	keys := make([]string, 0, len(members))
	for _, issue := range members {
		if record.InWorkflow(issue) {
			keys = append(keys, issue.Key)
		}
	}
	sets, err := e.store.PullRequestSetsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	hold := e.pushHold()
	brought, opened, read := []string{}, []string{}, []string{}
	var ladder []PullRequestKey
	type base struct{ repo, branch string }
	once := map[base][]BaseRead{}
	for _, issue := range members {
		set := sets[issue.Key]
		if len(set) == 0 {
			continue
		}
		var stored *record.StoredPlan
		var workers *stepWorkers
		if !lingers {
			if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
				return err
			}
		}
		member := false
		for at := range set {
			pr := &set[at]
			if lingers || pr.State != record.PullRequestOpen || issue.Phase == phase.AwaitingChildren {
				if _, err := e.clearHeldChecks(ctx, tx, pr); err != nil {
					return err
				}
				continue
			}
			member = true
			opened = append(opened, prName(pr.Repo, pr.Number))
			s, err := pullRequestScopeIn(issue, stored, *pr)
			if err != nil {
				return err
			}
			copied := s.issue
			asked, owed := record.OwedMergeForward(*pr, record.StandsAt(copied))
			if owed {
				if workers == nil {
					read, err := e.workersOf(ctx, tx, issue)
					if err != nil {
						return err
					}
					workers = &read
				}
				if err := e.askAtWaitEnd(ctx, tx, hold, s, pr, asked, workers); err != nil {
					return err
				}
			}
			if state := conflictNoticeOf(pr, copied.Generation); state != nil && !state.Delivered && conflictNoticeOwed(copied, pr) {
				launch, err := e.tokenLaunch(ctx, tx, state.Owner)
				if err != nil {
					return err
				}
				if err := tellConflictAgain(ctx, e.store, tx, hold, copied, pr, state.Owner, launch, e.now()); err != nil {
					return err
				}
			}
			if err := e.tellHeldChecks(ctx, tx, issue, pr); err != nil {
				return err
			}
			if owed || !classify.ConflictRound(*pr) {
				continue
			}
			read = append(read, prName(pr.Repo, pr.Number))
			if classify.MergeStateReadOnce(copied) {
				at := base{pr.Repo, pr.Base}
				once[at] = append(once[at], BaseRead{PullRequestKey: keyOf(*pr), Once: true})
			} else {
				ladder = append(ladder, keyOf(*pr))
			}
		}
		if member {
			brought = append(brought, issue.Key)
		}
	}
	if lingers {
		return nil
	}
	if len(read) > 0 {
		store.OnCommit(ctx, func() {
			if e.cfg.ReadMergeState != nil {
				for _, key := range ladder {
					e.cfg.ReadMergeState(key)
				}
			}
			if e.cfg.ReadBaseMergeStates != nil {
				for at, reads := range once {
					e.cfg.ReadBaseMergeStates(at.repo, at.branch, reads)
				}
			}
		})
	}
	e.logOnCommit(ctx, "workflow: the tree no longer waits on a person, so its pull requests are brought current", append([]any{"issue", root.Key,
		"tree", root.Tree, "pullRequests", brought, "opened", opened, "read", read}, waitAttributes(waited)...)...)
	return nil
}

// askAtWaitEnd sends asked, the merge forward owed on pr, the pull request of s's task, now that
// the tree's wait on a person that held it is over (resumePushes): to the claim of the worker on
// the asked role's step of that task (ScopeWorker over workers, the member's phases rows), at that
// claim's current launch (tokenLaunch), by queueAsk's rule. A claim that failed or retired, or one
// the daemon holds none of, reads as launch 0 and is told nothing: the ready of its next launch
// asks (askAgainAtLaunch). The worker the ask keeps waiting is held with it where it pushes and asked
// was never sent (holdStartedWorker), since the wait held only that hold; asked is the record's ask
// as the wait left it, read before queueAsk clears its mark.
func (e *Engine) askAtWaitEnd(ctx context.Context, tx pgx.Tx, hold PushHold, s TaskScope, pr *record.PullRequest, asked record.MergeForward,
	workers *stepWorkers) error {
	issue := s.issue
	token, err := ScopeWorker(s, asked.Asked(), workers.rows)
	if err != nil {
		return err
	}
	launch, err := e.tokenLaunch(ctx, tx, token)
	if err != nil {
		return err
	}
	if launch > asked.SentLaunch && record.InWorkflow(issue) {
		queued, err := queueAsk(ctx, e.store, tx, hold, issue, *pr, asked, token, launch, e.now())
		if err != nil {
			return err
		}
		if queued {
			e.logOnCommit(ctx, "workflow: a merge forward the person's wait held is asked at its end", "issue", issue.Key,
				"tree", issue.Tree, "role", asked.Asked(), "phase", record.StandsAt(issue), "pullRequest", pr.Number,
				"head", asked.Head, "launch", launch)
		}
	}
	if worker, holds := heldWorker(issue, *pr); holds && asked.Unsent && pushesTo(worker) {
		return e.holdStartedWorker(ctx, tx, issue, pr, workers)
	}
	return nil
}

// clearLeftMarks clears the wait's mark (markHeldChecks) of each pull request of the set of each
// of members out of the workflow (record.InWorkflow), which resumePushes reads none of: a member
// that left the workflow during the wait keeps no mark a later wait would read as its own. It reads
// the sets of those members alone, in one query, and none where every member is in the workflow.
func (e *Engine) clearLeftMarks(ctx context.Context, tx pgx.Tx, members []record.Issue) error {
	var left []string
	for _, issue := range members {
		if !record.InWorkflow(issue) {
			left = append(left, issue.Key)
		}
	}
	sets, err := e.store.PullRequestSetsOf(ctx, tx, left)
	if err != nil {
		return err
	}
	for _, set := range sets {
		for at := range set {
			if _, err := e.clearHeldChecks(ctx, tx, &set[at]); err != nil {
				return err
			}
		}
	}
	return nil
}

// tellMissedWaitEnd tells a held settlement whose wait ended where no hook saw it end. The ends
// resumePushes runs on are the person's close of the question (mirrorAsk) and a gate's move that
// ends an approval wait (putGateTold). Others end it in statements that call nothing: the boot's
// reset of the design gates after an earlier release (record.ResetGatesAfterEarlierRelease), whose
// version mode can read a spec closed that read open on Dispatch's verdict, so an approval request
// of a later step's document no longer counts; a generation clear of the root's gates; and a
// restart with a changed list of gated steps (Config.Steps), which changes the standing gate.
// Where pr carries the wait's mark (PullRequest.HeldChecks) and issue's tree no longer waits on a
// person (treeWait), the held roles are told the settlement standing for the head (tellHeldChecks),
// as the wait's end would have told them. The next settlement at pr calls it before that
// settlement wakes or tells anyone (tellMissedWaitEndAt), and so does the ready of a worker that
// pushes (tellMissedWaitEndAtReady). A mark of a pull request that is not open, of an issue out of
// the workflow or awaiting its children, or of a tree that lingers is cleared, telling nobody. A
// tree that still waits keeps its mark.
func (e *Engine) tellMissedWaitEnd(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest) error {
	if pr == nil || pr.HeldChecks == nil {
		return nil
	}
	if _, waits, err := treeWait(ctx, e.store, tx, e.cfg.Steps, issue.Tree); err != nil || waits {
		return err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return err
	}
	if lingers || pr.State != record.PullRequestOpen || !record.InWorkflow(issue) || issue.Phase == phase.AwaitingChildren {
		_, err := e.clearHeldChecks(ctx, tx, pr)
		return err
	}
	e.logOnCommit(ctx, "workflow: a held settlement whose wait ended unseen is told", "issue", issue.Key, "tree", issue.Tree,
		"pullRequest", pr.Number, "head", pr.HeldChecks.Head)
	return e.tellHeldChecks(ctx, tx, issue, pr)
}

// tellMissedWaitEndAt is tellMissedWaitEnd for the pull request number of repo, which a settlement
// names, and the issue it belongs to. It reads the issue only where the pull request carries a mark.
func (e *Engine) tellMissedWaitEndAt(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	pr, err := e.pullRequest(ctx, tx, repo, number)
	if err != nil || pr == nil || pr.HeldChecks == nil {
		return err
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return err
	}
	return e.tellMissedWaitEnd(ctx, tx, *issue, pr)
}

// tellMissedWaitEndAtReady is tellMissedWaitEnd at the ready of a launch of role's worker, token,
// where role pushes: for the pull request of the task whose running step token's agent holds
// (agentTask, on stored, the plan of issue's run, and workers, its phases rows, which the ready
// read), read as its row alone among each task's (record.Store.TaskPullRequestRows), since the
// mark is written apart from the row (record.Store.PutHeldChecks). A pull request of another
// repository is no task's, so its mark is told at its next settlement.
func (e *Engine) tellMissedWaitEndAtReady(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role,
	token claim.Token, workers *stepWorkers) error {
	if !pushesTo(role) {
		return nil
	}
	task, err := agentTask(ctx, e.store, tx, issue, stored, role, token, workers)
	if err != nil {
		return err
	}
	prs, err := e.store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	return e.tellMissedWaitEnd(ctx, tx, issue, pullRequestOfTaskIn(prs, task))
}

// tokenLaunch is the launch of the claim of token as the claim store holds it
// (record.RoleClaim.Launch), 0 where the claim failed or retired or the store holds none: no
// launch to tell, so the ready of the claim's next launch tells it.
func (e *Engine) tokenLaunch(ctx context.Context, tx pgx.Tx, token claim.Token) (uint64, error) {
	held, err := e.store.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return 0, err
	}
	if held := held[token]; held != nil && !supervise.FailedOrRetired(held.State) {
		return held.Launch, nil
	}
	return 0, nil
}
