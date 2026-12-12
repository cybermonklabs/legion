package record

// news_holders.go is the one rule for who holds an agent's news of the approved design: the claim
// of the member's running step that agent works (NewsClaims.HolderOf), what the record holds of
// that claim (ReadOwedHolders), and whether a news-only start reaches it (NewsClaimTakes), so the
// daemon's reconcile, its start and its send read the rule from one place.

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ToldKey names one told row: an audience of one issue, and for the holder audience the agent
// whose record it is (DesignTold.Agent).
type ToldKey struct {
	Issue    string
	Audience DesignAudience
	Agent    claim.Agent
}

// OwedNewsItem is one item of a tree's owed news with the told row it is owed to.
type OwedNewsItem struct {
	Told ToldKey
	Item NewsItem
}

// OwedNewsItems is every item news owes, each with its told row: each member agent's to its own
// record, and the architect's to the tree root's architect row.
func OwedNewsItems(news TreeNews, root string) []OwedNewsItem {
	var items []OwedNewsItem
	for _, member := range news.Members {
		for _, item := range member.Items {
			items = append(items, OwedNewsItem{Told: ToldKey{member.Issue, AudienceHolder, member.Agent}, Item: item})
		}
	}
	for _, item := range news.Architect {
		items = append(items, OwedNewsItem{Told: ToldKey{root, AudienceArchitect, ""}, Item: item})
	}
	return items
}

// NewsHolder is the claim that holds one agent's step of a member now, as the reconcile, the start,
// the send and the root architect's summary all name it (NewsClaims.HolderOf): the claim of the
// role of the member's step that takes work and that agent works (PhaseHolder), or, for a member
// in accepting, the architect that owns it. Issue is the issue whose role that claim holds, the
// member itself or the issue the owning architect's token names, Phase is the phase of that
// running step (empty for an architect), and Role and Token are the claim's. A phase holder also
// keeps the entry and the plan task of the one row its claim was read from (PhaseHolder), which
// ReadOwedHolders reads it at. An architect keeps neither.
type NewsHolder struct {
	Issue    Issue
	Role     claim.Role
	Phase    phase.Phase
	Token    claim.Token
	entry    int64
	planTask string
}

// PhaseHolder is the holder of agent's step of member where a phase worker holds it: in the
// project whose token is c.project, the claim that works the role of member's running step whose
// agent is agent (Issue.Running, by RunningStep.RunsAsAgent), one of the steps that take work
// (Issue.TakesWork: not held, not the architect's). The claim and the row it is read from are that
// step's (stepWorker), so where two tasks each stand at a step of one role, each agent's holder is
// the claim of its own step, at the entry and the plan task of that step's row. An agent with no
// step that takes work, or a role whose own token cannot be built, has no phase holder and causes
// no read.
func PhaseHolder(ctx context.Context, tx pgx.Tx, c *NewsClaims, records Store, member Issue, agent claim.Agent) (NewsHolder, bool, error) {
	running := member.Running
	at := slices.IndexFunc(running, func(step RunningStep) bool {
		return member.TakesWork(step) && step.RunsAsAgent == agent
	})
	if at < 0 {
		return NewsHolder{}, false, nil
	}
	step := running[at]
	row, token, held, err := c.stepWorker(ctx, tx, records, member, step)
	if err != nil || !held {
		return NewsHolder{}, false, err
	}
	return NewsHolder{Issue: member, Role: step.Role, Phase: step.Phase, Token: token, entry: row.Entry, planTask: row.StepTask}, true, nil
}

// stepWorker is the row of step, a running step of member, and the claim that works it: the
// worker of that step (StepWorkerAt) over the step's row among the member's phases rows
// (readPhases), the row of the step's task and its own place (StepRowOf), and for a run with no
// plan rows the role's row now (PhaseRowOf, RowNow), as RoleRowAt reads every role of such a run.
// An ordinary or leading built-in step whose own row stands needs no plan read: StepWorkerAt
// resolves its worker from that row. Other steps read the plan once per issue (readPlan).
// Each step of a join stands at the place of the join's first step (RunningOf), and the plan
// gives a later step of the join its own place (joinedPlace).
// Both the row lookup and StepWorkerAt read that place, so a later step of a join never reads
// the row or the plan step of the join's first step.
// held is false, and nothing is read, where the role's own token cannot be built. A StepWorkerAt
// error after that token check breaks an invariant: it must yield either a stored claim, the claim
// of a plan step, or the role's own token. It is the one reading of a step's worker and row that
// the holder of the step's news (PhaseHolder) and the row of a start (StepRowOfClaim) share.
func (c *NewsClaims) stepWorker(ctx context.Context, tx pgx.Tx, records Store, member Issue, step RunningStep) (PhaseRow, claim.Token, bool, error) {
	if _, err := claim.NewToken(c.project, member.Key, step.Role); err != nil {
		return PhaseRow{}, "", false, nil
	}
	rows, err := c.readPhases(ctx, tx, records, member.Key)
	if err != nil {
		return PhaseRow{}, "", false, err
	}
	place, steps := step.Place, []PlanStep(nil)
	row, found := StepRowOf(rows, step.Role, step.Task, place.Position)
	if step.Role != phase.RoleFor(step.Phase) || found != RowOfTheStep {
		stored, err := c.readPlan(ctx, tx, records, member)
		if err != nil {
			return PhaseRow{}, "", false, err
		}
		if stored != nil {
			steps = stored.Steps[step.Task]
			place = joinedPlace(steps, step)
		}
		row, found = StepRowOf(rows, step.Role, step.Task, place.Position)
		if found != RowOfTheStep && stored == nil {
			row, found = PhaseRowOf(rows, step.Role), RowNow
		}
	}
	token, err := StepWorkerAt(c.project, member.Key, step.Role, row, found, place, steps)
	if err != nil {
		return PhaseRow{}, "", false, fmt.Errorf("resolve the worker claim of %s's %s step: %w", member.Key, step.Role, err)
	}
	return row, token, true, nil
}

// StepRowOfClaim is the phases row that a start of role on member reads its entry from, read in
// the caller's transaction; project is the project's token, as claim.NewToken takes it. It is the
// row of the one running step that the start's own claim runs: a step of role that takes work
// (Issue.TakesWork) whose claim, read as the step's holder is read (stepWorker), is token, and
// whose task is task, the plan task the start names. That task is the step's own task, or the
// task of the row the claim was read from, which a news-only start names (OwedHolder.PlanTask:
// none for a cleared row and for a run with no plan rows). So where two tasks each stand at a
// step of one role, each start reads its own step's row while its claim runs a step of that task. A
// later step of a join reads the row of its own place, and a stored claim that overrides the
// plan's is matched as its row names it. A later entry of that same step's row still refuses an
// earlier start of it.
//
// Where no running step matches, it is the role's row now (PhaseRowOf), because the start then
// names no step to read: an architect works no step that takes work, a held step takes none, and
// a start can outlive the step its claim ran. A run with no plan rows reads that same row through
// its one step (stepWorker, RowNow).
//
// The daemon's start fences its entry on that row, a news-only start weighs its claim at that
// row's entry (NewsClaimTakes), the entry the reconcile weighed the claim at (ReadOwedHolders), and
// the daemon's send holds the claim's queued task of an entry to that row, by the task's own plan
// task (supervise.Delivery.PlanTask), so the task is judged by the start's own rule.
func StepRowOfClaim(ctx context.Context, tx pgx.Tx, records Store, project string, member Issue, role claim.Role, task string,
	token claim.Token) (PhaseRow, error) {
	c := &NewsClaims{project: project}
	for _, step := range member.Running {
		if step.Role != role || !member.TakesWork(step) {
			continue
		}
		row, worker, held, err := c.stepWorker(ctx, tx, records, member, step)
		if err != nil {
			return PhaseRow{}, err
		}
		if held && worker == token && (task == step.Task || task == row.StepTask) {
			return row, nil
		}
	}
	rows, err := c.readPhases(ctx, tx, records, member.Key)
	if err != nil {
		return PhaseRow{}, err
	}
	return PhaseRowOf(rows, role), nil
}

// joinedPlace is the place of step's own plan step among steps, the steps of its task by place
// from 1. A step of a join stands at the place of the join's first step (RunningOf).
// That place is the first step's own.
// A later step of the join is the step joined to it (PlanStep.Together) whose role and claim agent
// are step's, read by the rule stepOfRow reads a running step by.
// The search stays inside the join: a step of the same role before the join's first step or after
// its last step is no step of it.
// A place that holds no join, the retro and the merge are step's own place.
func joinedPlace(steps []PlanStep, step RunningStep) TaskPlace {
	if step.Place.Kind != PlaceStep {
		return step.Place
	}
	for at := step.Place.Position + 1; at > 1 && at <= len(steps) && steps[at-1].Together; at++ {
		joined := steps[at-1]
		_, agent := PlaceAgents(joined, true, step.Phase)
		if agent == step.RunsAsAgent && roleAt(plan.RunsAs(joined.Role), claim.Role(joined.Role)) == step.Role {
			return TaskPlace{Kind: PlaceStep, Position: at}
		}
	}
	return step.Place
}

// NewsClaims names the holder of each member of one tree (HolderOf). project is the tree's project
// token, read from its root's record as the daemon's notice routing reads it, "" where that
// project names none. members is the tree's issues by key, none of them or every one: a caller
// hands over the facts it read of the tree in its own transaction, whole (NewsFacts:
// NewNewsClaims, Seed), and Member reads the tree whole on a miss. So the owner walk, which climbs
// through a member's parents, reads every issue of the tree (owningIssue). Every reader takes a
// member's issue from the record, through Member or, at the daemon's send, through Store.Issue,
// which skips a key the record holds no issue of. So none mistakes such a key for an issue in no
// phase. runs is the daemon's outbox's live view of whether an architect's claim holds its role,
// which the outbox's start weighs the owner walk by (WithLiveView), nil for a reader that weighs
// the claims the store records. owner is that walk, built the first time an owner is asked
// (owningIssue), and nil until then. phaseRows and plans are each issue's phases rows and the plan
// of its run, each read once (readPhases, readPlan).
type NewsClaims struct {
	project   string
	root      Issue
	members   map[string]Issue
	phaseRows map[string][]PhaseRow
	plans     map[string]*StoredPlan
	runs      func(claim.Token) bool
	owner     func(Issue) string
}

// NewNewsClaims names the holders of root's tree. facts is what the caller read of the tree in its
// transaction (TreeNewsFacts), every issue of the tree among it, or nil for a caller that read
// none: Member then reads the tree's issues the first time it is asked, or a later reader of the
// facts hands them over (Seed). It takes the facts, never a list of issues, so c holds every issue
// of the tree or none.
func NewNewsClaims(root Issue, facts *NewsFacts) *NewsClaims {
	claims := &NewsClaims{root: root}
	claims.project, _ = claim.ProjectToken(root.Project)
	if facts == nil {
		claims.members = map[string]Issue{}
		return claims
	}
	claims.members = make(map[string]Issue, len(facts.Members))
	claims.Seed(facts)
	return claims
}

// Root is the tree root whose tree c names the holders of.
func (c *NewsClaims) Root() Issue { return c.root }

// Seed holds each issue of the tree, as facts its caller read in its transaction name it, under
// its key where c holds no issue of that key yet, so Member reads the tree's issues again only for
// a key of no issue of the tree. An issue c already holds was read in the same transaction, and is
// kept.
func (c *NewsClaims) Seed(facts *NewsFacts) {
	for _, member := range facts.Members {
		if _, held := c.members[member.Key]; !held {
			c.members[member.Key] = member
		}
	}
}

// Member is the issue of c's tree whose key is key. Where c holds no issue of key, it holds none
// of the tree's (NewsClaims) or key is of no issue of the tree, and the tree's issues are read
// again, whole (Store.TreeIssues), in the caller's transaction, so a member no caller handed over
// is still named by its real phase. A key the record holds no issue of in the tree is an error: the
// zero issue stands in no phase, names no holder, and would read as told at its next start.
func (c *NewsClaims) Member(ctx context.Context, tx pgx.Tx, records Store, key string) (Issue, error) {
	if issue, held := c.members[key]; held {
		return issue, nil
	}
	issues, err := records.TreeIssues(ctx, tx, c.root.Tree)
	if err != nil {
		return Issue{}, err
	}
	for _, issue := range issues {
		c.members[issue.Key] = issue
	}
	issue, held := c.members[key]
	if !held {
		return Issue{}, fmt.Errorf("the record holds no issue %s in the tree of %s", key, c.root.Key)
	}
	return issue, nil
}

// readPhases reads each issue's phases rows once in the caller's transaction. A phase holder's
// claim, entry and plan task come from one row of that read (stepWorker). An architect's entry
// comes from its issue's rows (ReadOwedHolders).
func (c *NewsClaims) readPhases(ctx context.Context, tx pgx.Tx, phases PhaseReader, issue string) ([]PhaseRow, error) {
	if rows, read := c.phaseRows[issue]; read {
		return rows, nil
	}
	rows, err := phases.Phases(ctx, tx, issue)
	if err != nil {
		return nil, fmt.Errorf("read the phases rows of %s: %w", issue, err)
	}
	if c.phaseRows == nil {
		c.phaseRows = make(map[string][]PhaseRow)
	}
	c.phaseRows[issue] = rows
	return rows, nil
}

// readPlan is the plan of member's run (Store.Plan at its generation, which the read of its running
// steps reads, pods.RunningColumn), nil for a run with no plan rows, reading each issue's plan once
// in the caller's transaction: what a step's worker is read over for the place of its step and for
// the claim of a step whose own row does not stand (stepWorker).
func (c *NewsClaims) readPlan(ctx context.Context, tx pgx.Tx, records Store, member Issue) (*StoredPlan, error) {
	if stored, read := c.plans[member.Key]; read {
		return stored, nil
	}
	stored, err := records.Plan(ctx, tx, member.Key, member.Generation)
	if err != nil {
		return nil, fmt.Errorf("read the plan of %s: %w", member.Key, err)
	}
	if c.plans == nil {
		c.plans = make(map[string]*StoredPlan)
	}
	c.plans[member.Key] = stored
	return stored, nil
}

// HolderOf is the one answer to which claim holds agent's step of member now, and whether one does:
// for a member in accepting, the architect that owns it (owningIssue: the owner walk from the
// member itself, as the reviewer's approval notice that moved it there was routed and as sign_off
// accepts it, which ends at its own architect while that claim holds its role, else at the nearest
// one above it whose claim does, else at the tree root's), told on the record of agent, its
// accepting step's; for a member in any other phase, the claim of the role of the agent's step
// that takes work (PhaseHolder). The daemon's reconcile hands an agent's news to it, a start
// carries the news of the agents it holds, a send tells an agent only while the claim it is held
// for is it, and the root architect's summary says how it is told.
//
// An agent it names no holder of is held by no claim, in every one of those readers alike: an
// agent that works no step that takes work, and a token that cannot be built, the owning
// architect's among them. No news-only start is queued for such an agent, no start attaches its
// news, a send drops it, and the summary says that the next start of its phase tells it, as it
// says of a member whose holder has no claim. The walk is read in the caller's transaction, once.
func (c *NewsClaims) HolderOf(ctx context.Context, tx pgx.Tx, records Store, member Issue, agent claim.Agent) (NewsHolder, bool, error) {
	switch {
	case c.project == "":
		return NewsHolder{}, false, nil
	case member.Phase != phase.Accepting:
		return PhaseHolder(ctx, tx, c, records, member, agent)
	}
	key, err := c.owningIssue(ctx, tx, records, member)
	if err != nil {
		return NewsHolder{}, false, err
	}
	owner, err := c.Member(ctx, tx, records, key)
	if err != nil {
		return NewsHolder{}, false, err
	}
	token, err := claim.NewToken(c.project, owner.Key, claim.RoleArchitect)
	if err != nil {
		return NewsHolder{}, false, nil
	}
	return NewsHolder{Issue: owner, Role: claim.RoleArchitect, Token: token}, true, nil
}

// HoldsRecord says whether token's claim holds the step of an agent of member whose record is the
// one a delivery names (agent, DeliveryNewsItem.Agent: the record ToldRow answers for that step's
// agent over told, the agent's own, or the issue's own, "", where it has none), as HolderOf names
// that step's holder. The daemon's send tells a holder's item or opening only while its reader
// holds such a step: the record says what that step's agent took, and a claim that holds no step
// whose agent reads it is told nothing of it.
func (c *NewsClaims) HoldsRecord(ctx context.Context, tx pgx.Tx, records Store, member Issue, told []DesignTold,
	agent claim.Agent, token claim.Token) (bool, error) {
	for _, step := range member.Running {
		if ToldRow(told, member.Key, AudienceHolder, step.RunsAsAgent).Agent != agent {
			continue
		}
		holder, held, err := c.HolderOf(ctx, tx, records, member, step.RunsAsAgent)
		if err != nil {
			return false, err
		}
		if held && holder.Token == token {
			return true, nil
		}
	}
	return false, nil
}

// owningIssue is the key of the issue whose architect owns member now: the owner walk from the
// member itself (OwningIssue), built once for c's tree in the caller's transaction. The walk climbs
// through the member's parents, so it reads every issue of the tree: c holds every one or none
// (NewsClaims), and where it holds none, Member reads them, once, with the root's key. A reader in
// a transaction weighs the architect claims the store records (ArchitectRuns); the daemon's
// outbox's start weighs the machine's live view (runs, WithLiveView), as the outbox routes a
// notice.
func (c *NewsClaims) owningIssue(ctx context.Context, tx pgx.Tx, records Store, member Issue) (string, error) {
	if c.owner != nil {
		return c.owner(member), nil
	}
	if _, err := c.Member(ctx, tx, records, c.root.Key); err != nil {
		return "", err
	}
	tree := TreeByKey(slices.Collect(maps.Values(c.members)))
	runs := c.runs
	if runs == nil {
		var err error
		if runs, err = ArchitectRuns(ctx, records, tx, c.project, tree); err != nil {
			return "", err
		}
	}
	c.owner = func(issue Issue) string { return OwningIssue(c.project, tree, issue, false, runs) }
	return c.owner(member), nil
}

// WithLiveView makes c weigh the owner walk by runs, the daemon's outbox's live view of whether an
// architect's claim holds its role, which also passes over a claim a decision in flight is
// stopping. The outbox's start reads it so, as the outbox routes a notice, so a start never carries
// a member's news to an architect that a notice of the member would pass.
func (c *NewsClaims) WithLiveView(runs func(claim.Token) bool) *NewsClaims {
	c.runs = runs
	return c
}

// RootArchitect is the holder of the tree root's architect row: the root's architect claim, which
// works no phase but holds a phases row of the entries it is handed. A root whose project or key
// names no token has none.
func (c *NewsClaims) RootArchitect() (NewsHolder, bool) {
	if c.project == "" {
		return NewsHolder{}, false
	}
	token, err := claim.NewToken(c.project, c.root.Key, claim.RoleArchitect)
	if err != nil {
		return NewsHolder{}, false
	}
	return NewsHolder{Issue: c.root, Role: claim.RoleArchitect, Token: token}, true
}

// OwedHolder is the holder of one told row news owes (NewsHolder), with what the record holds of
// its claim: the entry of the row its claim was named from, 0 where that row names none, the plan
// task that row runs (PhaseRow.StepTask, empty for a run with no plan rows and for an architect),
// and its run (RoleRun: its queued starts and its claim). A phase worker's row is the row of its
// own step (PhaseHolder), so two claims of one role on steps of two tasks each read their own. The
// PlanTask is what the reconcile's news-only start names, and that start reads its claim's entry
// again from the same step's row when it runs (StepRowOfClaim).
// An architect's entry is its role's row now (PhaseRowOf): a root's architect holds a phases row
// that states the work it is owed, and a child's own architect, which no start hands an entry,
// holds none.
type OwedHolder struct {
	NewsHolder
	Entry    int64
	PlanTask string
	Run      RoleRun
}

// ReadOwedHolders is the one read of who is told each told row of keys, rows owed news: the holder
// of the step of a member's agent whose record it is (NewsClaims.HolderOf), and of the tree root's
// architect row (NewsClaims.RootArchitect), each with its entry and run, by told row. A row whose
// holder cannot be named is absent, and a row of an issue the record does not hold in the tree is
// an error (NewsClaims.Member). The daemon's reconcile asks it of the rows it sends news to, and
// the root architect's summary of the record of each agent of a member owed news, to say how each
// is told.
//
// Each holder's entry comes from its issue's one read of phases rows (readPhases), even under the
// reconcile's fact lock. A phase worker's entry and plan task come from the row that named its
// claim (PhaseHolder), never from another step's row of its role. An architect, named without
// phases rows, takes its entry from its role's row now.
func ReadOwedHolders(ctx context.Context, tx pgx.Tx, records Store, claims *NewsClaims, keys []ToldKey) (map[ToldKey]OwedHolder, error) {
	holders := make(map[ToldKey]OwedHolder, len(keys))
	for _, key := range keys {
		if key.Audience == AudienceArchitect {
			if holder, held := claims.RootArchitect(); held {
				holders[key] = OwedHolder{NewsHolder: holder}
			}
			continue
		}
		member, err := claims.Member(ctx, tx, records, key.Issue)
		if err != nil {
			return nil, err
		}
		holder, held, err := claims.HolderOf(ctx, tx, records, member, key.Agent)
		if err != nil {
			return nil, err
		}
		if held {
			holders[key] = OwedHolder{NewsHolder: holder}
		}
	}
	runKeys := make([]RoleRunKey, 0, len(holders))
	for key, holder := range holders {
		if holder.Role == claim.RoleArchitect {
			rows, err := claims.readPhases(ctx, tx, records, holder.Issue.Key)
			if err != nil {
				return nil, err
			}
			holder.Entry = PhaseRowOf(rows, holder.Role).Entry
		} else {
			holder.Entry, holder.PlanTask = holder.entry, holder.planTask
		}
		holders[key] = holder
		runKeys = append(runKeys, RunKey(holder.Token, holder.Issue, holder.Role))
	}
	runs, err := records.RoleRuns(ctx, tx, runKeys)
	if err != nil {
		return nil, err
	}
	for key, holder := range holders {
		holder.Run = runs[holder.Token]
		holders[key] = holder
	}
	return holders, nil
}

// NewsStartQueued says whether run holds a news-only start still to run (SuperviseRequest.News):
// one is all a claim needs, since each reads what it carries when it runs.
func NewsStartQueued(run RoleRun) bool {
	return slices.ContainsFunc(run.Queued, func(queued QueuedSupervise) bool {
		return queued.Request.Op == "start" && queued.Request.News
	})
}

// HoldsUntakenTask says whether held, a claim as the record holds it, holds a task its worker has
// not taken yet: a pending delivery with no confirmation. A role the record holds no claim of (nil)
// holds none. A news-only start queued behind such a task would only wait, since the claim's
// machine takes no second task while one is pending (supervise.ErrDeliveryPending), and its start
// would retry on its backoff until a turn takes the first. So none is queued, and the news stays
// owed: the daemon's sweep queues the reconcile again, which queues the start once that task is
// taken, and the next start of the phase carries the news itself. The root architect's summary
// reads the same rule over the same claim, for a phase holder and for the child's architect that
// owns a member in accepting alike, and says that member's news waits until the task is taken.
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
func HoldsUntakenTask(held *RoleClaim) bool {
	return held != nil && supervise.HoldsTask(held.Pending) && held.Pending.ConfirmedAt.IsZero()
}

// NewsClaimTakes is the one rule for whether a news-only start may hand its news to a claim the
// caller holds, over what says it: it was given the entry of its own step's phases row (entry, 0
// where the row names none), since a claim behind that entry is owed its phase start, which
// carries the news — a root's architect among them, whose start of an entry carries its summary
// as a phase worker's carries its news; it has not ended (ClaimEnded), since a failed or retired
// claim is revived by its phase's own repair, whose start carries the news; and no suspension that
// holds is over its agent (suspensionHolds): the operator's or the controller's
// (supervise.SuspendSource.Holds), which no start the daemon queues gets past. A claim an idle pod
// release suspended takes the news, and the start that carries it wakes the claim as any start
// wakes one. A phase worker's row is the row of the step its claim works, the row its claim was
// named from (PhaseHolder), so where two claims of one role work steps of two tasks, each is
// weighed at its own step's entry; an architect's is its role's row now. Both readers state it
// through this, on that one row: the reconcile and the architect's summary over the claim the
// record holds (RecordedClaimTakesNews, at OwedHolder.Entry), and the daemon's start over the claim
// its machine holds, at the entry of the step that claim runs on the start's plan task
// (StepRowOfClaim).
func NewsClaimTakes(given, entry int64, state supervise.ClaimState, suspensionHolds bool) bool {
	return given == entry && !ClaimEnded(state) && !suspensionHolds
}

// RecordedClaimTakesNews is NewsClaimTakes over a claim as the record holds it (RoleClaim), nil
// for a role the record holds no claim of, which takes no news.
func RecordedClaimTakesNews(held *RoleClaim, entry int64) bool {
	if held == nil {
		return false
	}
	holds := held.State == supervise.StateSuspended && held.SuspendedBy.Holds()
	return NewsClaimTakes(held.GivenEntry, entry, held.State, holds)
}
