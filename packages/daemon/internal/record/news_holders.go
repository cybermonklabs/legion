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
// role of the member's step that takes work and that agent works (PhaseHolder), or, for the
// agent's step at accepting, the architect that owns the member. Issue is the issue whose role that
// claim holds, the member itself or the issue the owning architect's token names, Role is that
// role, Phase is the phase of that running step (accepting for the owning architect, empty for the
// tree root's architect row), Task is the task of that step, whose line a holder at accepting
// answers a move back on (empty for the root's architect row), and Token is the claim's.
type NewsHolder struct {
	Issue Issue
	Role  claim.Role
	Phase phase.Phase
	Task  string
	Token claim.Token
}

// PhaseHolder reads the claim of the stored run that works agent's open step.
// A step that has not started uses the assigned claim name until its run exists.
// Each step's run is read at the step's own place (RunOfStep, RunningStep.At), so where two tasks
// each stand at a step of one role, each agent's holder is the claim of its own step, and a later
// step of a join is held by the run at its own place, not by the run of the join's first step.
func PhaseHolder(ctx context.Context, tx pgx.Tx, c *NewsClaims, records Store, member Issue, agent claim.Agent) (NewsHolder, bool, error) {
	if len(member.Running) == 0 {
		return NewsHolder{}, false, nil
	}
	runs, err := c.readRuns(ctx, tx, records, member.Key)
	if err != nil {
		return NewsHolder{}, false, err
	}
	for _, step := range member.Running {
		if !member.TakesWork(step) {
			continue
		}
		var token claim.Token
		run, open := RunOfStep(runs, member.Key, step)
		if open {
			var ours bool
			token, ours = run.ClaimOf(c.project)
			if !ours {
				continue
			}
		} else {
			if step.Place.Kind == PlaceRetro && step.RunsAsAgent == "" {
				token, err = OwnerClaim(member)
			} else {
				token, err = claim.AgentToken(c.project, member.Key, step.RunsAsAgent)
			}
			if err != nil {
				return NewsHolder{}, false, err
			}
		}
		if newsAgent(step, run, open) == agent {
			return NewsHolder{Issue: member, Role: step.Role, Phase: step.Phase, Task: step.Task, Token: token}, true, nil
		}
	}
	return NewsHolder{}, false, nil
}

// newsAgent is the name whose record keeps the news of step: the agent of its stored run's claim,
// or the assigned name before a run starts. A step with no assigned issue agent keeps the issue's
// own record, including the key owner's acceptance and retro.
func newsAgent(step RunningStep, run Run, open bool) claim.Agent {
	if step.RunsAsAgent != "" && open {
		_, agent, _ := run.Claim.Cut()
		return agent
	}
	return step.RunsAsAgent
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
// (owningIssue), and nil until then. openRuns caches each member's open runs for this read.
type NewsClaims struct {
	project  string
	root     Issue
	members  map[string]Issue
	openRuns map[string][]Run
	runs     func(claim.Token) bool
	owner    func(Issue) string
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

// Seed holds each issue and its open runs from facts where c has not read that key yet.
// Members with no runs are cached too. Facts and any cached values were read in the same
// transaction, so Member and readRuns need not read them again.
func (c *NewsClaims) Seed(facts *NewsFacts) {
	var unread map[string][]Run
	for _, member := range facts.Members {
		if _, held := c.members[member.Key]; !held {
			c.members[member.Key] = member
		}
		if _, read := c.openRuns[member.Key]; !read {
			if unread == nil {
				unread = make(map[string][]Run, len(facts.Members))
			}
			unread[member.Key] = nil
		}
	}
	for _, run := range facts.Runs {
		if runs, needed := unread[run.Ref.Issue()]; needed {
			unread[run.Ref.Issue()] = append(runs, run)
		}
	}
	if c.openRuns == nil {
		c.openRuns = unread
	} else {
		for issue, runs := range unread {
			c.openRuns[issue] = runs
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

// readRuns reads a member's open runs once for every agent whose news is being read.
func (c *NewsClaims) readRuns(ctx context.Context, tx pgx.Tx, records Store, issue string) ([]Run, error) {
	if runs, read := c.openRuns[issue]; read {
		return runs, nil
	}
	runs, err := records.OpenRuns(ctx, tx, []string{issue})
	if err != nil {
		return nil, fmt.Errorf("read the open runs of %s: %w", issue, err)
	}
	if c.openRuns == nil {
		c.openRuns = make(map[string][]Run)
	}
	c.openRuns[issue] = runs
	return runs, nil
}

// HolderOf is the one answer to which claim holds agent's step of member now, and whether one does:
// for the agent's step at accepting (a running step of member that runs as accepting, that neither
// the member's hold nor its own task's holds, and whose news agent, newsAgent, is agent, as OwedNews
// names the agent of each step's news), the architect that owns member (owningIssue: the owner walk
// from the member itself, as the reviewer's approval notice that moved it there was routed and as
// sign_off accepts it, which ends at its own architect while that claim holds its role, else at the
// nearest one above it whose claim does, else at the tree root's), told on the record of agent, its
// accepting step's; for any other step, the claim that works the role of the agent's step that
// takes work, read from the member's stored runs (PhaseHolder). It reads the agent's own step,
// never the member's phase, which names the least finished task of a plan of several, so the
// acceptance of one task is held while another task works behind it. The daemon's reconcile hands
// an agent's news to it, a start carries the news of the agents it holds, a send tells an agent
// only while the claim it is held for is it, and the root architect's summary says how it is told.
//
// An agent it names no holder of is held by no claim, in every one of those readers alike: an
// agent that works no step that takes work, the agent of a held acceptance, and a token that cannot
// be built, the owning architect's among them. No news-only start is queued for such an agent, no
// start attaches its news, a send drops it, and the summary says that the next start of its phase
// tells it, as it says of a member whose holder has no claim. The walk is read in the caller's
// transaction, once.
func (c *NewsClaims) HolderOf(ctx context.Context, tx pgx.Tx, records Store, member Issue, agent claim.Agent) (NewsHolder, bool, error) {
	if c.project == "" {
		return NewsHolder{}, false, nil
	}
	accepting, at, err := c.acceptingStepOf(ctx, tx, records, member, agent)
	if err != nil {
		return NewsHolder{}, false, err
	}
	if !at {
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
	return NewsHolder{Issue: owner, Role: claim.RoleArchitect, Phase: phase.Accepting, Task: accepting.Task, Token: token}, true, nil
}

// acceptingStepOf is the running step of member at accepting whose news agent is agent (newsAgent
// over member's open runs), and whether member runs one. A step that the member's hold or its own
// task's holds is none, as such a step of a phase worker takes no work (TakesWork): no claim holds
// it until the hold ends.
func (c *NewsClaims) acceptingStepOf(ctx context.Context, tx pgx.Tx, records Store, member Issue, agent claim.Agent) (RunningStep, bool, error) {
	steps := member.RunningAt(phase.Accepting)
	if member.Hold != nil || len(steps) == 0 {
		return RunningStep{}, false, nil
	}
	runs, err := c.readRuns(ctx, tx, records, member.Key)
	if err != nil {
		return RunningStep{}, false, err
	}
	for _, step := range steps {
		if step.Held {
			continue
		}
		if run, open := RunOfStep(runs, member.Key, step); newsAgent(step, run, open) == agent {
			return step, true, nil
		}
	}
	return RunningStep{}, false, nil
}

// HoldsRecord is the holder of the step of an agent of member whose record is the one a delivery
// names (agent, DeliveryNewsItem.Agent: the record ToldRow answers for that step's agent over told,
// the agent's own, or the issue's own, "", where it has none), as HolderOf names that step's
// holder, where token's claim is that holder, and whether it is. The daemon's send tells a holder's
// item or opening only while its reader holds such a step: the record says what that step's agent
// took, and a claim that holds no step whose agent reads it is told nothing of it. The holder names
// the phase and the task of that step, which the send's holder form answers by.
func (c *NewsClaims) HoldsRecord(ctx context.Context, tx pgx.Tx, records Store, member Issue, told []DesignTold,
	agent claim.Agent, token claim.Token) (NewsHolder, bool, error) {
	runs, err := c.readRuns(ctx, tx, records, member.Key)
	if err != nil {
		return NewsHolder{}, false, err
	}
	for _, step := range member.Running {
		run, open := RunOfStep(runs, member.Key, step)
		name := newsAgent(step, run, open)
		if ToldRow(told, member.Key, AudienceHolder, name).Agent != agent {
			continue
		}
		holder, held, err := c.HolderOf(ctx, tx, records, member, name)
		if err != nil {
			return NewsHolder{}, false, err
		}
		if held && holder.Token == token {
			return holder, true, nil
		}
	}
	return NewsHolder{}, false, nil
}

// owningIssue is the key of the issue whose architect owns member now: the owner walk from the
// member itself (OwningIssue), built once for c's tree in the caller's transaction. The walk climbs
// through the member's parents, so it reads every issue of the tree: c holds every one or none
// (NewsClaims), and where it holds none, Member reads them, once, with the root's key. A reader in
// a transaction weighs the architect claims the store records (ArchitectRuns); the daemon's
// outbox's start weighs the machine's live view (runs, WithLiveView), as the outbox routes a
// notice, but for a child architect a silence report stands on, which a notice alone passes over.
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
// a member's news to an architect that a notice of the member would pass, but one: a child
// architect a silence report stands on, which a notice passes over (the daemon's
// routesToArchitect) and a start's news does not.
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

// OwedHolder records the holder, its run's entry and task, and its queued and claimed work.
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
// Worker entries come from their own stored runs (EntryRuns, by the holder's claim and role), so
// two claims of one role on steps of two tasks each read their own step's entry and task, never
// another step's of their role. The architect retains its own phase row.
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
	issues := make([]string, 0, len(holders))
	seen := make(map[string]struct{}, len(holders))
	for _, holder := range holders {
		if holder.Role == claim.RoleArchitect {
			continue
		}
		if _, read := seen[holder.Issue.Key]; !read {
			seen[holder.Issue.Key] = struct{}{}
			issues = append(issues, holder.Issue.Key)
		}
	}
	entries, err := records.EntryRuns(ctx, tx, issues)
	if err != nil {
		return nil, err
	}
	architects := make(map[string]int64)
	for key, holder := range holders {
		if holder.Role == claim.RoleArchitect {
			entry, read := architects[holder.Issue.Key]
			if !read {
				rows, err := records.Phases(ctx, tx, holder.Issue.Key)
				if err != nil {
					return nil, err
				}
				entry = ArchitectRow(rows).Entry
				architects[holder.Issue.Key] = entry
			}
			holder.Entry = entry
		} else {
			var latest Run
			found := false
			for _, run := range entries {
				if run.Claim == holder.Token && run.Role == holder.Role &&
					(!found || run.Entry.Entry > latest.Entry.Entry) {
					latest, found = run, true
				}
			}
			if found {
				holder.Entry, holder.PlanTask = latest.Entry.Entry, latest.Ref.Task().String()
			}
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
// caller holds, over what says it: it was given the entry of its own step's run (entry, 0 where
// it names none), since a claim behind that entry is owed its phase start, which
// carries the news — a root's architect among them, whose start of an entry carries its summary
// as a phase worker's carries its news; it has not ended (ClaimEnded), since a failed or retired
// claim is revived by its phase's own repair, whose start carries the news; and no suspension that
// holds is over its agent (suspensionHolds): the operator's or the controller's
// (supervise.SuspendSource.Holds), which no start the daemon queues gets past. A claim an idle pod
// release suspended takes the news, and the start that carries it wakes the claim as any start
// wakes one. A phase worker's entry is the entry of its own step's run, the run its claim works
// (ReadOwedHolders, EntryRuns), so where two claims of one role work steps of two tasks, each is
// weighed at its own step's entry; an architect's is its own phases row. Both readers state it
// through this: the reconcile and the architect's summary over the claim the record holds
// (RecordedClaimTakesNews, at OwedHolder.Entry), and the daemon's start over the claim its machine
// holds, at the entry of the run that claim runs (Store.RunOfClaim).
func NewsClaimTakes(given, entry int64, state supervise.ClaimState, suspensionHolds bool) bool {
	return given == entry && !ClaimEnded(state) && !suspensionHolds
}

// RecordedClaimTakesNews is NewsClaimTakes over a claim as the record holds it (RoleClaim), nil
// for a role the record holds no claim of, which takes no news. role is the role of the holder's
// step, whose entry the claim's given entry of that same role is weighed against
// (RoleClaim.GivenEntryOf): a claim whose agent works steps of two roles was given each role's
// entries apart.
func RecordedClaimTakesNews(held *RoleClaim, role claim.Role, entry int64) bool {
	if held == nil {
		return false
	}
	holds := held.State == supervise.StateSuspended && held.SuspendedBy.Holds()
	return NewsClaimTakes(held.GivenEntryOf(role), entry, held.State, holds)
}
