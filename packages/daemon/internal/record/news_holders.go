package record

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type ToldKey struct {
	Issue    string
	Audience DesignAudience
	Agent    claim.Agent
}

type OwedNewsItem struct {
	Told ToldKey
	Item NewsItem
}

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

type NewsHolder struct {
	Issue Issue
	Role  claim.Role
	Phase phase.Phase
	Task  string
	Token claim.Token
}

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

func newsAgent(step RunningStep, run Run, open bool) claim.Agent {
	if step.RunsAsAgent != "" && open {
		_, agent, _ := run.Claim.Cut()
		return agent
	}
	return step.RunsAsAgent
}

type NewsClaims struct {
	project   string
	root      Issue
	members   map[string]Issue
	openRuns  map[string][]Run
	ownerRuns OwnerRuns
	owner     func(Issue) string
}

type OwnerRuns func(ctx context.Context, tx pgx.Tx, project string, tree map[string]Issue) (func(claim.Token) bool, error)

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

func (c *NewsClaims) Root() Issue { return c.root }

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

func (c *NewsClaims) HoldsStep(ctx context.Context, tx pgx.Tx, records Store, member Issue, token claim.Token, at phase.Phase,
	task string) (bool, error) {
	runs, err := c.readRuns(ctx, tx, records, member.Key)
	if err != nil {
		return false, err
	}
	for _, step := range member.Running {
		if step.Held || step.Phase != at || task != "" && step.Task != task {
			continue
		}
		run, open := RunOfStep(runs, member.Key, step)
		holder, held, err := PhaseHolder(ctx, tx, c, records, member, newsAgent(step, run, open))
		if err != nil {
			return false, err
		}
		if held && holder.Token == token && holder.Phase == step.Phase && holder.Task == step.Task {
			return true, nil
		}
	}
	return false, nil
}

func (c *NewsClaims) owningIssue(ctx context.Context, tx pgx.Tx, records Store, member Issue) (string, error) {
	if c.owner != nil {
		return c.owner(member), nil
	}
	if _, err := c.Member(ctx, tx, records, c.root.Key); err != nil {
		return "", err
	}
	tree := TreeByKey(slices.Collect(maps.Values(c.members)))
	read := c.ownerRuns
	if read == nil {
		read = func(ctx context.Context, tx pgx.Tx, project string, tree map[string]Issue) (func(claim.Token) bool, error) {
			return ArchitectRuns(ctx, records, tx, project, tree)
		}
	}
	runs, err := read(ctx, tx, c.project, tree)
	if err != nil {
		return "", err
	}
	c.owner = func(issue Issue) string { return OwningIssue(c.project, tree, issue, false, runs) }
	return c.owner(member), nil
}

func (c *NewsClaims) WithOwnerRuns(read OwnerRuns) *NewsClaims {
	c.ownerRuns = read
	return c
}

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

type OwedHolder struct {
	NewsHolder
	Entry    int64
	PlanTask string
	Run      RoleRun
}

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

// NewsStartWaits says that a start of news waits for the agent that has not begun: it reads the news when it begins, so
// a look may leave the agent to it. A start that has begun read the news already, or reads none, so a look does not
// wait for it, as QueueDesignNews waits for no look that has begun.
func NewsStartWaits(run RoleRun) bool {
	return slices.ContainsFunc(run.Queued, func(queued QueuedSupervise) bool {
		return queued.Request.Op == "start" && queued.Request.News && !queued.Running
	})
}

func HoldsUntakenTask(held *RoleClaim) bool {
	return held != nil && supervise.HoldsTask(held.Pending) && held.Pending.ConfirmedAt.IsZero()
}

func NewsClaimTakes(given, entry int64, state supervise.ClaimState) bool {
	return given == entry && !ClaimEnded(state)
}

func RecordedClaimTakesNews(held *RoleClaim, role claim.Role, entry int64) bool {
	if held == nil {
		return false
	}
	return NewsClaimTakes(held.GivenEntryOf(role), entry, held.State)
}
