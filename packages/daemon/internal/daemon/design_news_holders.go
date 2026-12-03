package daemon

// design_news_holders.go is the one rule for who holds an agent's news of the approved design: the
// claim of the member's running step that agent works (newsClaims.holderOf), how that holder is
// told (holderTold), and whether a news-only start reaches it (newsClaimTakes), so the rule reads
// in one file.

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// newsHolder is the claim that holds one agent's step of a member now, as the reconcile, the start,
// the send and the root architect's summary all name it (newsClaims.holderOf): the claim of the
// role of the member's running step that agent works, or, for a member in accepting, the architect
// that owns it. issue is the issue whose role that claim holds, the member itself or the issue the
// owning architect's token names, and role and token are the claim's.
type newsHolder struct {
	issue record.Issue
	role  claim.Role
	token claim.Token
}

// phaseHolder is the holder of agent's step of member where a phase worker holds it: in the
// project whose token is project, the claim of the role of member's running step whose agent is
// agent (record.Issue.Running, RunningStep.Agent), one of the steps that take work (not held, not
// the architect's). An agent that runs no such step, accepting, which the owning architect holds
// (newsClaims.holderOf), and a token that cannot be built name none.
func phaseHolder(project string, member record.Issue, agent claim.Agent) (newsHolder, bool) {
	open := workflow.OpenStepsOf(member)
	at := slices.IndexFunc(open, func(step record.RunningStep) bool {
		return step.Agent == agent
	})
	if at < 0 {
		return newsHolder{}, false
	}
	role := open[at].Role
	token, err := claim.NewToken(project, member.Key, role)
	if err != nil {
		return newsHolder{}, false
	}
	return newsHolder{issue: member, role: role, token: token}, true
}

// newsClaims names the holder of each member of one tree (holderOf). project is the tree's project
// token, read from its gate root's record as notice routing reads it (readNoticeRoute), "" where
// that project names none. chains is the reading of the Dispatch chains the caller's transaction
// made (record.ReadChains, record.TreeNewsFacts), from the gate root or an issue under it: the
// tree's issues are the gate root's tree on it (Chains.GateTree), and every reader takes a member's
// issue from the record it holds (member), which errs on a key the reading holds no record of, so
// none mistakes such a key for an issue in no phase. No stored tree is read. runs is the outbox's
// live view of whether an architect's claim holds its role, which the outbox's start weighs the
// owner walk by (withLiveView), nil for a reader that weighs the claims the store records. owner is
// that walk, built the first time an owner is asked (owningIssue), and nil until then.
type newsClaims struct {
	project string
	root    record.Issue
	chains  *record.Chains
	runs    func(claim.Token) bool
	owner   func(string) string
}

// newNewsClaims names the holders of the tree of the gate root root on chains, the reading the
// caller made in its transaction.
func newNewsClaims(root record.Issue, chains *record.Chains) *newsClaims {
	claims := &newsClaims{root: root, chains: chains}
	claims.project, _ = claim.ProjectToken(root.Project)
	return claims
}

// member is the issue whose key is key as c's reading of the chains holds its record: a member of
// c's tree, or an architect's issue the owner walk reached above it. A key the reading holds no
// record of is an error: the zero issue stands in no phase, names no holder, and would read as told
// at its next start.
func (c *newsClaims) member(key string) (record.Issue, error) {
	issue, recorded := c.chains.Record(key)
	if !recorded {
		return record.Issue{}, fmt.Errorf("the record holds no issue %s on the Dispatch chains of the tree of %s", key, c.root.Key)
	}
	return issue, nil
}

// holderOf names the claim for an agent's step. For acceptance it follows the Dispatch
// owner walk, which stops at the nearest architect holding its role. An unknown chain
// names no architect. Reconcile, start, send and summaries all use this answer.
func (c *newsClaims) holderOf(ctx context.Context, tx pgx.Tx, records record.Store, member record.Issue, agent claim.Agent) (newsHolder, bool, error) {
	switch {
	case c.project == "":
		return newsHolder{}, false, nil
	case member.Phase != phase.Accepting:
		holder, held := phaseHolder(c.project, member, agent)
		return holder, held, nil
	}
	key, err := c.owningIssue(ctx, tx, records, member)
	if err != nil || key == "" {
		return newsHolder{}, false, err
	}
	owner, err := c.member(key)
	if err != nil {
		return newsHolder{}, false, err
	}
	token, err := claim.NewToken(c.project, owner.Key, claim.RoleArchitect)
	if err != nil {
		return newsHolder{}, false, nil
	}
	return newsHolder{issue: owner, role: claim.RoleArchitect, token: token}, true, nil
}

// holdsRecord says whether token's claim holds the step of an agent of member whose record is the
// one a delivery names (agent, record.DeliveryNewsItem.Agent: the record record.ToldRow answers for
// that step's agent over told, the agent's own, or the issue's own, "", where it has none), as
// holderOf names that step's holder. A send tells a holder's item or opening only while its reader
// holds such a step (readNewsAtSend): the record says what that step's agent took, and a claim that
// holds no step whose agent reads it is told nothing of it.
func (c *newsClaims) holdsRecord(ctx context.Context, tx pgx.Tx, records record.Store, member record.Issue, told []record.DesignTold,
	agent claim.Agent, token claim.Token) (bool, error) {
	for _, step := range member.Running {
		if record.ToldRow(told, member.Key, record.AudienceHolder, step.Agent).Agent != agent {
			continue
		}
		holder, held, err := c.holderOf(ctx, tx, records, member, step.Agent)
		if err != nil {
			return false, err
		}
		if held && holder.token == token {
			return true, nil
		}
	}
	return false, nil
}

// owningIssue is the key of the issue whose architect owns member now: the owner walk from the
// member itself over c's reading of the Dispatch chains (record.OwningIssue), "" where it meets an
// unknown chain, built once for c's tree in the caller's transaction. A reader in a transaction
// weighs the architect claims the store records of every issue of the tree and every link above
// each (record.ArchitectRuns), read once; the outbox's start weighs the machine's live view (runs,
// withLiveView), as the outbox routes a notice (noticeArchitect).
func (c *newsClaims) owningIssue(ctx context.Context, tx pgx.Tx, records record.Store, member record.Issue) (string, error) {
	if c.owner != nil {
		return c.owner(member.Key), nil
	}
	runs := c.runs
	if runs == nil {
		var keys []string
		for _, key := range append(c.chains.GateTree(c.root.Key), member.Key) {
			keys = append(append(keys, key), c.chains.Chain(key).Links...)
		}
		slices.Sort(keys)
		var err error
		if runs, err = record.ArchitectRuns(ctx, records, tx, c.project, slices.Compact(keys)); err != nil {
			return "", err
		}
	}
	c.owner = func(key string) string { return record.OwningIssue(c.project, c.chains, key, false, runs) }
	return c.owner(member.Key), nil
}

// withLiveView makes c weigh the owner walk by runs, the outbox's live view of whether an
// architect's claim holds its role (the outbox's holdsItsRole), which also passes over a claim a
// decision in flight is stopping. The outbox's start reads it so, as the outbox routes a notice, so
// a start never carries a member's news to an architect that a notice of the member would pass.
func (c *newsClaims) withLiveView(runs func(claim.Token) bool) *newsClaims {
	c.runs = runs
	return c
}

// rootArchitect is the holder of the tree root's architect row: the root's architect claim, which
// works no phase but holds a phases row of the entries it is handed (dispatch://INFRA-2614). A root
// whose project or key names no token has none.
func (c *newsClaims) rootArchitect() (newsHolder, bool) {
	if c.project == "" {
		return newsHolder{}, false
	}
	token, err := claim.NewToken(c.project, c.root.Key, claim.RoleArchitect)
	if err != nil {
		return newsHolder{}, false
	}
	return newsHolder{issue: c.root, role: claim.RoleArchitect, token: token}, true
}

// owedHolder is the holder of one told row news owes (newsHolder), with what the record holds of
// its claim: the entry its role's phases row names, 0 where the row names none, and its run
// (record.RoleRun: its queued starts and its claim). An architect's entry is read as a phase
// worker's is: a root's architect holds a phases row that states the work it is owed
// (dispatch://INFRA-2614), and a child's own architect, which no start hands an entry, holds none.
type owedHolder struct {
	newsHolder
	entry int64
	run   record.RoleRun
}

// readOwedHolders is the one read of who is told each told row of keys, rows owed news: the holder
// of the step of a member's agent whose record it is (newsClaims.holderOf), and of the tree root's
// architect row (newsClaims.rootArchitect), each with its entry and run, by told row. A row whose
// holder cannot be named is absent, and a row of an issue the record does not hold in the tree is
// an error (newsClaims.member). The reconcile asks it of the rows it sends news to (settleNews), and
// the root architect's summary of the record of each agent of a member owed news, to say how each
// is told (readMemberClaims).
func readOwedHolders(ctx context.Context, tx pgx.Tx, records record.Store, claims *newsClaims, keys []toldKey) (map[toldKey]owedHolder, error) {
	holders := make(map[toldKey]owedHolder, len(keys))
	for _, key := range keys {
		if key.audience == record.AudienceArchitect {
			if holder, held := claims.rootArchitect(); held {
				holders[key] = owedHolder{newsHolder: holder}
			}
			continue
		}
		member, err := claims.member(key.issue)
		if err != nil {
			return nil, err
		}
		holder, held, err := claims.holderOf(ctx, tx, records, member, key.agent)
		if err != nil {
			return nil, err
		}
		if held {
			holders[key] = owedHolder{newsHolder: holder}
		}
	}
	runKeys := make([]record.RoleRunKey, 0, len(holders))
	for key, holder := range holders {
		rows, err := records.Phases(ctx, tx, holder.issue.Key)
		if err != nil {
			return nil, err
		}
		holder.entry = record.PhaseRowOf(rows, holder.role).Entry
		holders[key] = holder
		runKeys = append(runKeys, record.RoleRunKey{Token: holder.token, Issue: holder.issue.Key, Role: holder.role, Generation: holder.issue.Generation})
	}
	runs, err := records.RoleRuns(ctx, tx, runKeys)
	if err != nil {
		return nil, err
	}
	for key, holder := range holders {
		holder.run = runs[holder.token]
		holders[key] = holder
	}
	return holders, nil
}

// holderTold is how the holder of a member owed news is told, from its claim, a phase worker's or
// that of the child's architect that owns a member in accepting (readMemberClaims): by a task now
// when the reconcile queues a news-only start for the claim, which is when one reaches it
// (recordedClaimTakesNews, the one rule the reconcile queues that start under and the start runs
// under) and it holds no task its worker has not taken yet (holdsUntakenTask, the reconcile's other
// guard). A claim the start reaches that holds such a task gets no start until a turn takes it, so
// its news waits for that turn (workflow.NewsWaitsForTask). Otherwise by the next start of its
// phase: a claim behind its phase's current entry, owed that entry's start, no claim at all, one
// that retired or failed, or one a suspension that holds (the operator's or the controller's) is
// over, since the start that brings its agent back carries the news.
func holderTold(run record.RoleRun, entry int64) workflow.NewsState {
	switch {
	case !recordedClaimTakesNews(run.Claim, entry):
		return workflow.NewsAtNextStart
	case holdsUntakenTask(run.Claim):
		return workflow.NewsWaitsForTask
	}
	return workflow.NewsSentNow
}

// newsStartQueued says whether run holds a news-only start still to run (record.SuperviseRequest.News):
// one is all a claim needs, since each reads what it carries when it runs.
func newsStartQueued(run record.RoleRun) bool {
	return slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
		return queued.Request.Op == "start" && queued.Request.News
	})
}

// holdsUntakenTask says whether held, a claim as the record holds it, holds a task its worker has
// not taken yet: a pending delivery with no confirmation. A role the record holds no claim of (nil)
// holds none. A news-only start queued behind such a task would only wait, since the claim's
// machine takes no second task while one is pending (supervise.ErrDeliveryPending), and its start
// would retry on its backoff until a turn takes the first. So none is queued, and the news stays
// owed: the sweep queues the reconcile again (queueOwedDesignNews), which queues the start once
// that task is taken, and the next start of the phase carries the news itself. The root
// architect's summary reads the same rule over the same claim (holderTold), for a phase holder and
// for the child's architect that owns a member in accepting alike, and says that member's news
// waits until the task is taken (workflow.NewsWaitsForTask).
//
// The daemon's own delivery of a relaunch's record is no task (supervise.HoldsTask), as
// workflow's owed reads it for the same question: it carries only the sentence of what the
// relaunch ended, a newer task takes its place while no prompt of it waits on a result (the
// machine's queue), and that task carries the sentence in front of its own text. So a claim that
// holds it alone is queued its news-only start, and the summary says a task tells the member now.
// Should the start meet a prompt of it still waiting on its result, the machine refuses the start
// as it refuses one behind any untaken task, and the start retries on its backoff until that
// prompt's turn has taken the delivery.
//
// A claim whose turn is working a task it took (a confirmed delivery) is queued its news-only
// start, which does not take that task's place: the machine refuses a task of news alone behind
// any task that holds work (supervise.RequestDeliver.NewsOnly), since retiring the task of a
// running turn would lose it to that turn's provider error, which sends the task again only while
// it is pending. The start waits on its backoff until the turn has ended, and its task is sent
// then. The summary says a task tells such a member now, which is the task that start sends.
func holdsUntakenTask(held *record.RoleClaim) bool {
	return held != nil && supervise.HoldsTask(held.Pending) && held.Pending.ConfirmedAt.IsZero()
}

// newsClaimTakes is the one rule for whether a news-only start may hand its news to a claim the
// caller holds, over what says it: it was given the entry its role's phases row names (entry, 0
// where the row names none), since a claim behind that entry is owed its phase start, which
// carries the news — a root's architect among them, whose start of an entry carries its summary
// as a phase worker's carries its news (dispatch://INFRA-2614); it has not ended (claimEnded),
// since a failed or retired claim is revived by its phase's own repair, whose start carries the
// news; and no suspension that holds is over its agent (suspensionHolds): the operator's or the
// controller's (supervise.SuspendSource.Holds), which no start the daemon queues gets past. A
// claim an idle pod release suspended takes the news, and the start that carries it
// wakes the claim as any start wakes one. Both readers state it through this: the reconcile and
// the architect's summary over the claim the record holds (recordedClaimTakesNews), and the start
// over the claim its machine holds (newsOnlyRefusal).
func newsClaimTakes(given, entry int64, state supervise.ClaimState, suspensionHolds bool) bool {
	return given == entry && !claimEnded(state) && !suspensionHolds
}

// recordedClaimTakesNews is newsClaimTakes over a claim as the record holds it (record.RoleClaim),
// nil for a role the record holds no claim of, which takes no news.
func recordedClaimTakesNews(held *record.RoleClaim, entry int64) bool {
	if held == nil {
		return false
	}
	holds := held.State == supervise.StateSuspended && held.SuspendedBy.Holds()
	return newsClaimTakes(held.GivenEntry, entry, held.State, holds)
}

// newsOnlyRefusal is why a news-only start reaches no claim, as the claim's machine holds it when
// the start runs, and "" when it may: the guards the reconcile queued it under, read again
// (newsClaimTakes), since the claim can have moved since. entry is the entry the role's phases row
// names, 0 where it names none. The start's other guards are the executor's own, read before this:
// an earlier generation, a phase the issue has left, an issue out of the workflow and a lingering
// tree each finish it, as they finish any start.
func newsOnlyRefusal(machine *supervise.Machine, found bool, entry int64) string {
	if !found {
		return "no claim holds the role"
	}
	held := machine.Claim()
	if newsClaimTakes(held.GivenEntry, entry, held.State, held.RuleHolds()) {
		return ""
	}
	switch {
	case held.GivenEntry != entry:
		return fmt.Sprintf("the claim was given entry %d and its role's phases row names %d, so its phase start carries the news", held.GivenEntry, entry)
	case claimEnded(held.State):
		return fmt.Sprintf("the claim is %s, and the start that revives it carries the news", held.State)
	}
	return fmt.Sprintf("the %s's suspension holds the agent, and once a resume lifts it the start that resumes the agent carries the news", held.Holder())
}
