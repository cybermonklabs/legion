package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

const toldColumns = `issue, audience, agent, session, versions, opening_owed, opening_seq, opening_mark, told_at`

// scanTold reads a design_news_told row in the shape the writers below keep it.
func scanTold(row scanner) (DesignTold, error) {
	var told DesignTold
	var audience, agent string
	var versions []byte
	var at *time.Time
	if err := row.Scan(&told.Issue, &audience, &agent, &told.Session, &versions, &told.OpeningOwed, &told.Opening, &told.OpeningMark, &at); err != nil {
		return DesignTold{}, err
	}
	told.Audience, told.Agent = DesignAudience(audience), claim.Agent(agent)
	if err := json.Unmarshal(versions, &told.Versions); err != nil {
		return DesignTold{}, fmt.Errorf("decode the versions %s's %s %s took: %w", told.Issue, audience, agent, err)
	}
	if at != nil {
		told.ToldAt = at.UTC()
	}
	return told, nil
}

// TreeTold is every told row of the issues of tree, by issue, audience and agent, as each audience
// took it: what OwedNews weighs the tree's gate against, in one read. It reads the rows through
// the SQL function design_news_told_in, which counts beside each row's own versions the credit of
// every confirmed delivery whose turn's result has not yet made it final (the claim store's
// carried_news), each item and opening of it on the record of the agent it names, and the copy of
// such a credit a fresh agent's record inherited while that confirmation stands (BaselineAgentTold),
// only while the record still holds the run it was rendered in (DeliveryNewsItem.Generation and
// TreeGeneration), so every reader of a told row — OwedNews, the reconcile's settlement and raise,
// a start and a send — weighs the same answer, and the give-back of a credit needs no write here.
func (s *Postgres) TreeTold(ctx context.Context, tx pgx.Tx, tree string) ([]DesignTold, error) {
	rows, err := tx.Query(ctx, `select `+toldColumns+` from design_news_told_in($1)`, tree)
	if err != nil {
		return nil, fmt.Errorf("read what the holders of tree %s took: %w", tree, err)
	}
	told, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DesignTold, error) { return scanTold(row) })
	if err != nil {
		return nil, fmt.Errorf("read what the holders of tree %s took: %w", tree, err)
	}
	return told, nil
}

// ToldAgent is the agent whose holder record an entry writes (Store.BaselineAgentTold): its name in
// the issue's generation (RunningStep.RunsAsAgent), the session of its claim the entry runs it in
// (Session, "" where no session is known yet or the claim's session is another agent's), and
// BeforeOf, which reads the agent of the step of its task that ran last before it ("" where the
// task ran none), only when the agent is fresh, so a returning agent skips reading the task's step
// records. A nil BeforeOf names none.
type ToldAgent struct {
	Name     claim.Agent
	Session  string
	BeforeOf func() (claim.Agent, error)
}

func newsApprovalRows(root, cited string) string {
	return `select approval.issue, step, document, max(version) as version,
		case when approval.issue = ` + root + ` and exists (
			select 1 from design_approvals a
			where (a.issue, a.step, a.document) = (approval.issue, approval.step, approval.document)
				and a.legacy_news_key
		) then step else step || ':' || document end as credit
		from (` + standingDesignApprovals + `) approval join issues i on i.key = approval.issue
		where i.tree = ` + root + cited + ` group by approval.issue, step, document`
}

func newsBaseline(root, cited string) string {
	return `select coalesce(jsonb_object_agg(credit, version), '{}'::jsonb) from (` + newsApprovalRows(root, cited) + `) approvals`
}

// BaselineTold never replaces a recorded baseline: a later approval would conceal owed news.
func (s *Postgres) BaselineTold(ctx context.Context, tx pgx.Tx, issue, root string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, versions, opening_owed, told_at)
		select $1::text, 'architect', (`+newsBaseline("$2::text", "")+`), false, $3::timestamptz
		on conflict (issue, audience, agent) do nothing`, issue, root, at); err != nil {
		return fmt.Errorf("write the baseline %s's architect takes from %s's approvals: %w", issue, root, err)
	}
	return nil
}

// BaselineAgentTold writes the record a holder agent's entry starts from, by the fresh agent's
// rule, at the entry of a step of agent (workflow's Engine.enter and the start of an accepting
// step). An agent whose record was written for its session, or before its session was known, keeps
// its record, which then names agent.Session where it named none: an agent that comes back to its
// task is owed what its own record lacks. An agent is fresh when it has no record, or its record was
// written for another session (a name NameAgents gives to a new session; a keyed agent whose session
// was lost), and its record is then written, replaced where it stands, from the record of the agent
// of its task's step that ran last before it (agent.BeforeOf); where its task ran none, or that
// agent has no record, from the issue's own record (agent "", DesignTold.Agent); and where there is
// none either, from the trusted approved versions available at the new entry.
//
// A caller names no session for a claim whose session is another agent's than the entering step's
// (workflow's baselineTold, supervise.Claim.SessionOfAnotherAgent): two agents can run in one claim
// in turn, and the step's start leaves that session behind for one of its agent's own. A record
// written for that session is then the other agent's, which this agent never took, so the agent is
// fresh, and its record names no session until a write names its own (DesignTold.Session).
//
// The record it starts from is taken as it stands: its versions, the credits it keeps waiting and
// its opening with the mark of that opening's last write (DesignTold.OpeningMark), as stored, and
// each credit of a confirmed delivery whose turn has not run that counts on it (TreeTold), copied
// onto the fresh agent's record and bound to that delivery's confirmation (the store table
// design_news_inherited), so it clears the opening at that delivery's mark as the credit does. The
// copy counts while the confirmation stands, is made final with the delivery's credit when its
// turn's result comes, and ends with it where the confirmation is taken back, so the fresh agent
// is owed again what the take-back leaves the agent before it owed, and is told nothing twice where
// the credit becomes final. The entry writes no opening of its own: a record written from the gate
// owes none, at mark 0.
func (s *Postgres) BaselineAgentTold(ctx context.Context, tx pgx.Tx, issue string, agent ToldAgent, root string, at time.Time) error {
	var session string
	err := tx.QueryRow(ctx, `select session from design_news_told where issue = $1 and audience = 'holder' and agent = $2 for update`,
		issue, string(agent.Name)).Scan(&session)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read the record of %s's agent %s: %w", issue, agent.Name, err)
	case session == agent.Session:
		return nil
	case session == "":
		if _, err := tx.Exec(ctx, `update design_news_told set session = $3 where issue = $1 and audience = 'holder' and agent = $2`,
			issue, string(agent.Name), agent.Session); err != nil {
			return fmt.Errorf("name the session of the record of %s's agent %s: %w", issue, agent.Name, err)
		}
		return nil
	}
	// design_news_inherited's rows reference the agent's record and go with it, so an agent with no
	// record has none to delete.
	recorded := err == nil
	var beforeAgent claim.Agent
	if agent.BeforeOf != nil {
		if beforeAgent, err = agent.BeforeOf(); err != nil {
			return err
		}
	}
	before := ""
	if beforeAgent != agent.Name {
		before = string(beforeAgent)
	}
	// The first of the record of the agent before it and the issue's own record that is stored.
	var source *string
	switch err := tx.QueryRow(ctx, `select agent from design_news_told where issue = $1::text and audience = 'holder'
			and ((agent = $2::text and $2::text <> '') or (agent = '' and $3::text <> '')) order by agent = '' limit 1`,
		issue, before, string(agent.Name)).Scan(&source); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read the record %s's fresh agent %s starts from: %w", issue, agent.Name, err)
	}
	if recorded {
		if _, err := tx.Exec(ctx, `delete from design_news_inherited where issue = $1 and audience = 'holder' and agent = $2`,
			issue, string(agent.Name)); err != nil {
			return fmt.Errorf("delete what the earlier record of %s's agent %s inherited: %w", issue, agent.Name, err)
		}
	}
	if source == nil {
		cited := ` or approval.issue in (select citation.ref->>'issue' from plan_tasks t
			join issues owner on (owner.key, owner.generation) = (t.issue, t.generation)
			cross join lateral jsonb_array_elements(t.requirements) as citation(ref)
			where t.issue = $1::text and coalesce(citation.ref->>'slug', '') = '')`
		if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, agent, session, versions, opening_owed, opening_seq, told_at)
			select $1::text, 'holder', $2::text, $3::text, (`+newsBaseline("$5::text", cited)+`), false, 0, $4::timestamptz
			on conflict (issue, audience, agent) do update set session = excluded.session, versions = excluded.versions,
				unreached = '[]'::jsonb, opening_owed = excluded.opening_owed, opening_seq = excluded.opening_seq,
				opening_mark = 0, told_at = excluded.told_at`,
			issue, string(agent.Name), agent.Session, at, root); err != nil {
			return fmt.Errorf("write the record %s's fresh agent %s starts from %s's approvals: %w", issue, agent.Name, root, err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, agent, session, versions, unreached, opening_owed,
			opening_seq, opening_mark, told_at)
		select issue, audience, $2::text, $3::text, versions, unreached, opening_owed, opening_seq, opening_mark, $4::timestamptz
		from design_news_told where issue = $1::text and audience = 'holder' and agent = $5::text
		on conflict (issue, audience, agent) do update set session = excluded.session, versions = excluded.versions,
			unreached = excluded.unreached, opening_owed = excluded.opening_owed, opening_seq = excluded.opening_seq,
			opening_mark = excluded.opening_mark, told_at = excluded.told_at`,
		issue, string(agent.Name), agent.Session, at, *source); err != nil {
		return fmt.Errorf("write the record %s's fresh agent %s starts from %q's: %w", issue, agent.Name, *source, err)
	}
	// Each item and opening of a copy the source record inherited names the source record, so the
	// copy is among them.
	if _, err := tx.Exec(ctx, `insert into design_news_inherited (issue, audience, agent, claim_token, confirmed_at, carried)
		select $1::text, 'holder', $2::text, standing.claim_token, standing.confirmed_at,
			jsonb_build_object(
				'items', coalesce(jsonb_agg(said.value || jsonb_build_object('agent', $2::text)) filter (where said.kind = 'items'), '[]'::jsonb),
				'openings', coalesce(jsonb_agg(said.value || jsonb_build_object('agent', $2::text)) filter (where said.kind = 'openings'), '[]'::jsonb))
		from design_news_standing() standing
		cross join lateral (
			select 'items' as kind, each.value from jsonb_array_elements(coalesce(standing.carried -> 'items', '[]'::jsonb)) each
			union all
			select 'openings', each.value from jsonb_array_elements(coalesce(standing.carried -> 'openings', '[]'::jsonb)) each) said
		where said.value ->> 'issue' = $1::text and said.value ->> 'audience' = 'holder'
			and design_news_recipient($1::text, 'holder', coalesce(said.value ->> 'agent', '')) = $3::text
			and design_news_current($1::text, 'holder', (said.value ->> 'generation')::bigint, (said.value ->> 'tree_generation')::bigint)
		group by standing.claim_token, standing.confirmed_at`,
		issue, string(agent.Name), *source); err != nil {
		return fmt.Errorf("copy the standing credits of %q's record onto the record of %s's fresh agent %s: %w", *source, issue, agent.Name, err)
	}
	return nil
}

// RaiseTold raises the record of agent of issue's audience past each of items, which names the pair
// it is raised over (From, nil for none) and the version it is raised to (To), writing the record
// when there is none; a holder agent with no record of its own raises the issue's
// (design_news_recipient). Each is folded as a final credit counted from its From (the SQL function
// design_news_folded, which the claim store's fold of a delivery whose turn ran calls too): a step
// the record takes at or above From rises to To, or keeps a greater version, and a step the record
// does not reach From of yet keeps the credit waiting until it does. So a raise read off a version
// an unfinal delivery's credit gave the record (TreeTold) reaches nothing if that credit is given
// back, and the news of the pair before it stays owed. An item with no From raises the step
// whatever the record holds. A raise never lowers a version and never forgets one, and a step items
// do not name keeps what the record holds. The owed opening is left as it stands, and so is the
// session the record names.
func (s *Postgres) RaiseTold(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, items []NewsItem, at time.Time) error {
	links := make([]toldCredit, len(items))
	for i, item := range items {
		links[i] = toldCredit{Step: item.Step, From: item.From, To: item.To}
	}
	encoded, err := json.Marshal(links)
	if err != nil {
		return fmt.Errorf("encode the versions %s's %s %s took: %w", issue, audience, agent, err)
	}
	if _, err := tx.Exec(ctx, `select design_news_folded($1, $2, $3, '', $4, $5)`, issue, string(audience), string(agent), encoded, at); err != nil {
		return fmt.Errorf("raise the versions %s's %s %s took: %w", issue, audience, agent, err)
	}
	return nil
}

// toldCredit is one credit as the SQL functions design_news_known and design_news_folded read it:
// the step, the version it counts from (null for none), and the version it tells.
type toldCredit struct {
	Step DesignStep `json:"step"`
	From *int       `json:"from"`
	To   int        `json:"to"`
}

// SettleOpening settles the gate's opening on the record of agent of issue's audience as the
// opening reaches it now: owed, where the gate opened while the agent is owed news, so the task that
// carries that news leads with the opening (writing a record that knows no version where there is
// none); or not owed, where the opened role message told it. Either way the record takes its next
// opening number (DesignTold.Opening) and the next mark (DesignTold.OpeningMark), so a
// delivery that carried an earlier opening neither clears this one when its credit is folded nor
// owes it again where that credit is given back. The rule is
// the SQL function design_news_opening_settled, the gate's settlement, which the close calls too
// (CloseOpenings); a delivery settles the opening it carried through design_news_opening_told
// alone (the claim store's settleDesignNews). Outside tests it has two callers, both the opening's
// own, in workflow: tellGateMoved, for the agent of each open step and the root's architect it
// addresses, and settleChildArchitectOpenings, as owed, for the accepting step's agent of each
// member in accepting below the root that a child's architect holds.
func (s *Postgres) SettleOpening(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, owed bool) error {
	if _, err := tx.Exec(ctx, `select design_news_opening_settled($1, $2, $3, $4)`, issue, string(audience), string(agent), owed); err != nil {
		return fmt.Errorf("settle the opening on %s's %s %s: %w", issue, audience, agent, err)
	}
	return nil
}

// CloseOpenings settles the gate's close on every told row of tree's issues, the record of each
// agent among them: no audience is owed an opening once the gate has closed, since each holder is
// told the close and the next opening decides afresh how each is told that one (workflow's
// openingDelivery). Each row takes its next opening number and its own next mark, as at
// SettleOpening, through the same function, so a task that carried the opening before the close
// says closed when it is sent after it, and its credit clears nothing of a reopening that follows.
func (s *Postgres) CloseOpenings(ctx context.Context, tx pgx.Tx, tree string) error {
	if _, err := tx.Exec(ctx, `select design_news_opening_settled(told.issue, told.audience, told.agent, false)
		from design_news_told told join issues owner on owner.key = told.issue where owner.tree = $1`, tree); err != nil {
		return fmt.Errorf("settle the close of tree %s's gate on its told rows: %w", tree, err)
	}
	return nil
}

// FillTold writes each step of versions on the record of agent of issue's audience where the
// record knows no version of that step, writing the record when there is none, and leaves every
// step the record knows as it stands: a known version is never lowered or overwritten, and a step
// versions does not name keeps what the record holds. A holder agent with no record of its own
// fills the issue's (design_news_recipient). It is how a version the record did not know is
// resolved into it — the reconcile reads it from Dispatch's review history
// (dispatch.Client.ApprovedVersionBefore) — so that every later reader of the record names the same
// pair of versions, where a version read again at each send could name another. Only a read that
// answered fills: a history that could not be read is recorded as such (DesignHistoryUnread),
// never as a version. A record already there keeps its owed opening, its session and its ToldAt.
func (s *Postgres) FillTold(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, versions map[DesignStep]int, at time.Time) error {
	if len(versions) == 0 {
		return nil
	}
	encoded, err := json.Marshal(versions)
	if err != nil {
		return fmt.Errorf("encode the versions %s's %s %s is taken to have worked from: %w", issue, audience, agent, err)
	}
	if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, agent, versions, opening_owed, told_at)
		values ($1, $2, design_news_recipient($1, $2, $3), $4, false, $5)
		on conflict (issue, audience, agent) do update set versions = excluded.versions || design_news_told.versions`,
		issue, string(audience), string(agent), encoded, at); err != nil {
		return fmt.Errorf("write the versions %s's %s %s is taken to have worked from: %w", issue, audience, agent, err)
	}
	return nil
}

func TreeNewsFacts(ctx context.Context, store Store, tx pgx.Tx, _ []DesignStep, tree string) (NewsFacts, error) {
	members, err := store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return NewsFacts{}, err
	}
	told, err := store.TreeTold(ctx, tx, tree)
	if err != nil {
		return NewsFacts{}, err
	}
	keys := make([]string, len(members))
	for i, member := range members {
		keys[i] = member.Key
	}
	requests, err := store.PullRequestsOf(ctx, tx, keys)
	if err != nil {
		return NewsFacts{}, err
	}
	runs, err := store.OpenRuns(ctx, tx, keys)
	if err != nil {
		return NewsFacts{}, err
	}
	merged := make(map[string]bool, len(members))
	for _, member := range members {
		pr := requests[member.Key]
		merged[member.Key] = IssueMerged(&pr)
	}
	var scopes map[StepRef][]plan.RequirementRef
	cited := map[string]bool{}
	if len(runs) > 0 {
		scopes, err = runningNewsScopes(ctx, tx, keys, runs)
		if err != nil {
			return NewsFacts{}, err
		}
		for _, refs := range scopes {
			for _, ref := range refs {
				if ref.Slug == "" {
					cited[ref.Issue] = true
				}
			}
		}
	}
	approvals, err := approvedNews(ctx, tx, tree, slices.Collect(maps.Keys(cited)))
	if err != nil {
		return NewsFacts{}, err
	}
	return NewsFacts{Approvals: approvals, Members: members, Told: told, Merged: merged, Runs: runs, Scopes: scopes}, nil
}

func approvedNews(ctx context.Context, tx pgx.Tx, tree string, cited []string) (map[DesignStep]NewsApproval, error) {
	rows, err := tx.Query(ctx, newsApprovalRows("$1::text", ` or approval.issue = any($2::text[])`), tree, cited)
	if err != nil {
		return nil, fmt.Errorf("read approved design news of %s: %w", tree, err)
	}
	result := make(map[DesignStep]NewsApproval)
	var approval NewsApproval
	var key DesignStep
	if _, err := pgx.ForEachRow(rows, []any{&approval.Issue, &approval.Step, &approval.Artifact, &approval.Version, &key}, func() error {
		result[key] = approval
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read approved design news of %s: %w", tree, err)
	}
	return result, nil
}

// A task can retain its citations through a plan revision that changed other tasks. A task
// revised after a run started cannot retroactively change which requirements that run serves.
func runningNewsScopes(ctx context.Context, tx pgx.Tx, issues []string, runs []Run) (map[StepRef][]plan.RequirementRef, error) {
	rows, err := tx.Query(ctx, `select t.issue, t.generation, t.task, p.artifact_id, t.plan_version, t.requirements
		from plan_tasks t join issue_plans p on (p.issue, p.generation, p.version) = (t.issue, t.generation, t.plan_version)
		join issues i on (i.key, i.generation) = (t.issue, t.generation)
		where t.issue = any($1) and t.requirements is not null and exists (
			select 1 from step_starts r where (r.issue, r.generation, r.task) = (t.issue, t.generation, t.task)
				and r.run = 'open' and r.plan_artifact = p.artifact_id and r.plan_version >= t.plan_version)`, issues)
	if err != nil {
		return nil, fmt.Errorf("read running design news scopes: %w", err)
	}
	type scopedTask struct {
		issue, task string
		generation  int64
	}
	type projection struct {
		artifact string
		version  int
		refs     []plan.RequirementRef
	}
	byTask := make(map[scopedTask]projection)
	var key scopedTask
	var scope projection
	var raw []byte
	if _, err := pgx.ForEachRow(rows, []any{&key.issue, &key.generation, &key.task, &scope.artifact, &scope.version, &raw}, func() error {
		scope.refs = nil
		if err := json.Unmarshal(raw, &scope.refs); err != nil {
			return fmt.Errorf("read requirements of %s's task %s: %w", key.issue, key.task, err)
		}
		byTask[key] = scope
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read running design news scopes: %w", err)
	}
	result := make(map[StepRef][]plan.RequirementRef)
	for _, run := range runs {
		key := scopedTask{run.Ref.Issue(), run.Ref.Task().String(), int64(run.Ref.Generation())}
		scope := byTask[key]
		if len(scope.refs) > 0 && scope.artifact == run.PlanArtifact && scope.version <= run.PlanVersion {
			result[run.Ref] = scope.refs
		}
	}
	return result, nil
}

const citingNewsRuns = `select i.tree, citation.ref->>'issue' as source
	from issues i
	join step_starts r on r.issue = i.key and r.generation = i.generation and r.run = 'open'
	join plan_tasks t on (t.issue, t.generation, t.task) = (r.issue, r.generation, r.task) and t.plan_version <= r.plan_version
	join issue_plans p on (p.issue, p.generation, p.version, p.artifact_id) = (r.issue, r.generation, t.plan_version, r.plan_artifact)
	cross join lateral jsonb_array_elements(t.requirements) as citation(ref)
	where i.project = $1 and i.tree <> '' and coalesce(citation.ref->>'slug', '') = ''`

func TreesCitingDesign(ctx context.Context, tx pgx.Tx, project, sourceIssue string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct tree from (`+citingNewsRuns+`) cited where source = $2 order by tree`, project, sourceIssue)
	if err != nil {
		return nil, fmt.Errorf("read trees citing %s's approved design: %w", sourceIssue, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func ApprovedNewsTrees(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	rows, err := tx.Query(ctx, `with standing as not materialized (`+standingDesignApprovals+`)
		select i.tree from issues i
		where i.project = $1 and i.tree <> '' and (exists (select 1 from standing a where a.issue = i.key)
			or exists (select 1 from design_news_told t where t.issue = i.key and t.opening_owed))
		union select tree from (`+citingNewsRuns+`) cited
		where exists (select 1 from standing a where a.issue = cited.source)
		order by tree`, project)
	if err != nil {
		return nil, fmt.Errorf("read trees with approved design news: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// designNewsNotBegun is the rule of a reconcile of tree $2's news (kind $1) that has not begun to
// run at $3: one due, backing off or retrying, under no live lease.
const designNewsNotBegun = `kind = $1 and issue = $2 and (lease_until is null or lease_until <= $3)`

// DesignNewsPending says whether the outbox holds a reconcile of tree's news (DesignNewsReconcile)
// that has not begun to run at now: one due, backing off or retrying, under no live lease. A row a
// lane runs now is not counted, since it may have read the record before the caller's write.
func (s *Postgres) DesignNewsPending(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where `+designNewsNotBegun+`)`,
		string(OutboxKindDesignChanges), tree, now).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether the news of tree %s is queued for its reconcile: %w", tree, err)
	}
	return pending, nil
}

// DesignNewsWaiting says whether a reconcile of tree's news has not begun to run at now, by
// DesignNewsPending's rule. It holds the earliest such row alone until tx ends (limit 1 for
// update), and that row is enough: a lane's claim of it (ClaimRow) waits for tx to commit, so it
// reads the record after the writer's change, and the writer that finds one waiting queues none.
func (s *Postgres) DesignNewsWaiting(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var id int64
	err := tx.QueryRow(ctx, `select id from outbox where `+designNewsNotBegun+`
		order by next_at, id limit 1 for update`, string(OutboxKindDesignChanges), tree, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the reconcile of the news of tree %s that waits to run: %w", tree, err)
	}
	return true, nil
}

// QueueDesignNews queues the reconcile of tree's news of its approved design, due at now, unless
// one that has not begun to run is queued already (Store.DesignNewsWaiting): the reconcile reads
// the record when it runs, so the row already queued does all a second would. That read holds the
// row until tx ends, so no lane claims it before this write commits. A row on the backoff of a
// failed run keeps its backoff: that backoff rides out a moment's fault of Dispatch over the row's
// bounded attempts (the daemon's designChangesAttempts), and the row carries this write's news at
// its next attempt, at most fault.BackoffMost later. Its writers — the write of a gate row that
// raises an approved version or opens the standing gate (workflow's putGateTold), a phase move that
// leaves its member owed news (workflow's transition), a send that drops an item it carried (the
// daemon's designNews) and the sweep — each take the lock every fact applies under, so no two of
// them can each find none and both queue one.
func QueueDesignNews(ctx context.Context, store Store, tx pgx.Tx, tree string, now time.Time) error {
	waiting, err := store.DesignNewsWaiting(ctx, tx, tree, now)
	if err != nil || waiting {
		return err
	}
	row, err := NewOutboxRow(tree, DesignNewsReconcile{}, now)
	if err != nil {
		return err
	}
	return store.Enqueue(ctx, tx, row)
}

const changesColumns = `artifact_id, from_version, to_version, state, decision_only, unchanged, sections, blocks, reason, read_at`

// DesignChangesOf is the recorded change set of each of pairs that has one, by pair, in one read;
// a pair with none recorded has no entry, and no pairs read nothing.
func (s *Postgres) DesignChangesOf(ctx context.Context, tx pgx.Tx, pairs []VersionPair) (map[VersionPair]DesignChanges, error) {
	recorded := make(map[VersionPair]DesignChanges, len(pairs))
	if len(pairs) == 0 {
		return recorded, nil
	}
	artifacts, froms, tos := make([]string, len(pairs)), make([]int, len(pairs)), make([]int, len(pairs))
	for i, pair := range pairs {
		artifacts[i], froms[i], tos[i] = pair.ArtifactID, pair.From, pair.To
	}
	rows, err := tx.Query(ctx, `select `+changesColumns+` from design_changes
		join unnest($1::text[], $2::int[], $3::int[]) as asked (artifact_id, from_version, to_version)
			using (artifact_id, from_version, to_version)`, artifacts, froms, tos)
	if err != nil {
		return nil, fmt.Errorf("read the change sets of %d pairs: %w", len(pairs), err)
	}
	defer rows.Close()
	for rows.Next() {
		var changes DesignChanges
		var state string
		var sections, blocks []byte
		if err := rows.Scan(&changes.ArtifactID, &changes.From, &changes.To, &state, &changes.DecisionOnly, &changes.Unchanged, &sections, &blocks,
			&changes.Reason, &changes.ReadAt); err != nil {
			return nil, fmt.Errorf("read the change sets of %d pairs: %w", len(pairs), err)
		}
		changes.State, changes.ReadAt = DesignChangesState(state), changes.ReadAt.UTC()
		if err := json.Unmarshal(sections, &changes.Sections); err != nil {
			return nil, fmt.Errorf("decode the sections of %+v: %w", changes.VersionPair, err)
		}
		if err := json.Unmarshal(blocks, &changes.Blocks); err != nil {
			return nil, fmt.Errorf("decode the blocks of %+v: %w", changes.VersionPair, err)
		}
		recorded[changes.VersionPair] = changes
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the change sets of %d pairs: %w", len(pairs), err)
	}
	return recorded, nil
}

// PutDesignChanges records the change set of one pair. A pair already recorded read keeps its
// row, since two stored versions never change and Dispatch's answer for them is final; a pair
// recorded unavailable takes the new row, so a Dispatch that has gained the route since can still
// say what changed. It refuses a set the table's shape does not hold: a state that is neither,
// a pair whose From is not below its To, a reason given or missing against the state, and an
// unchanged pair that is unavailable or ask-only (DecisionOnly).
func (s *Postgres) PutDesignChanges(ctx context.Context, tx pgx.Tx, changes DesignChanges) error {
	switch {
	case changes.State != DesignChangesRead && changes.State != DesignChangesUnavailable:
		return fmt.Errorf("record the change set of %+v: state %q is neither read nor unavailable", changes.VersionPair, changes.State)
	case changes.From < 0 || changes.To <= changes.From:
		return fmt.Errorf("record the change set of %+v: from must be at least 0 and below to", changes.VersionPair)
	case (changes.State == DesignChangesUnavailable) != (changes.Reason != ""):
		return fmt.Errorf("record the change set of %+v: an unavailable pair says why, and a read one has no reason to give", changes.VersionPair)
	case changes.Unchanged && (changes.State != DesignChangesRead || changes.DecisionOnly):
		return fmt.Errorf("record the change set of %+v: only a pair read from Dispatch can be unchanged, and an ask-only one is not", changes.VersionPair)
	}
	sections, err := json.Marshal(append([]SectionChange{}, changes.Sections...))
	if err != nil {
		return fmt.Errorf("encode the sections of %+v: %w", changes.VersionPair, err)
	}
	blocks, err := json.Marshal(append([]BlockChange{}, changes.Blocks...))
	if err != nil {
		return fmt.Errorf("encode the blocks of %+v: %w", changes.VersionPair, err)
	}
	if _, err := tx.Exec(ctx, `insert into design_changes (`+changesColumns+`)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (artifact_id, from_version, to_version) do update set state = excluded.state,
			decision_only = excluded.decision_only, unchanged = excluded.unchanged, sections = excluded.sections,
			blocks = excluded.blocks, reason = excluded.reason, read_at = excluded.read_at
		where design_changes.state <> $11`,
		changes.ArtifactID, changes.From, changes.To, string(changes.State), changes.DecisionOnly, changes.Unchanged, sections, blocks,
		changes.Reason, changes.ReadAt, string(DesignChangesRead)); err != nil {
		return fmt.Errorf("record the change set of %+v: %w", changes.VersionPair, err)
	}
	return nil
}

// DesignHistoryUnreadOf is the recorded unread review history of each of questions that has one,
// by question, in one read; a question with none recorded has no entry, and no questions read
// nothing. It reads the rows as they are: whether a row stands, which it does only while no
// reconcile of the tree that asks it is pending (DesignHistoryUnread), is its caller's to weigh.
func (s *Postgres) DesignHistoryUnreadOf(ctx context.Context, tx pgx.Tx, questions []DesignHistoryQuestion) (map[DesignHistoryQuestion]DesignHistoryUnread, error) {
	recorded := make(map[DesignHistoryQuestion]DesignHistoryUnread, len(questions))
	if len(questions) == 0 {
		return recorded, nil
	}
	artifacts, tos := make([]string, len(questions)), make([]int, len(questions))
	for i, question := range questions {
		artifacts[i], tos[i] = question.ArtifactID, question.To
	}
	rows, err := tx.Query(ctx, `select artifact_id, to_version, reason, read_at from design_history_unread
		join unnest($1::text[], $2::int[]) as asked (artifact_id, to_version) using (artifact_id, to_version)`, artifacts, tos)
	if err != nil {
		return nil, fmt.Errorf("read the unread review history of %d questions: %w", len(questions), err)
	}
	defer rows.Close()
	for rows.Next() {
		var unread DesignHistoryUnread
		if err := rows.Scan(&unread.ArtifactID, &unread.To, &unread.Reason, &unread.ReadAt); err != nil {
			return nil, fmt.Errorf("read the unread review history of %d questions: %w", len(questions), err)
		}
		unread.ReadAt = unread.ReadAt.UTC()
		recorded[unread.DesignHistoryQuestion] = unread
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the unread review history of %d questions: %w", len(questions), err)
	}
	return recorded, nil
}

// PutDesignHistoryUnread records that the review history could not answer one question, with the
// reason, replacing what an earlier reconcile recorded of it: the reason and the time are the last
// failure's. It refuses a row the table's shape does not hold: a version To not above 0, and no
// reason.
func (s *Postgres) PutDesignHistoryUnread(ctx context.Context, tx pgx.Tx, unread DesignHistoryUnread) error {
	switch {
	case unread.To <= 0:
		return fmt.Errorf("record the unread review history of %+v: to must be above 0", unread.DesignHistoryQuestion)
	case unread.Reason == "":
		return fmt.Errorf("record the unread review history of %+v: a failed read says why", unread.DesignHistoryQuestion)
	}
	if _, err := tx.Exec(ctx, `insert into design_history_unread (artifact_id, to_version, reason, read_at) values ($1, $2, $3, $4)
		on conflict (artifact_id, to_version) do update set reason = excluded.reason, read_at = excluded.read_at`,
		unread.ArtifactID, unread.To, unread.Reason, unread.ReadAt); err != nil {
		return fmt.Errorf("record the unread review history of %+v: %w", unread.DesignHistoryQuestion, err)
	}
	return nil
}

// ClearDesignHistoryUnread deletes what the record holds of question's unread review history: the
// history has answered it, and the told rows that asked hold the version it gave. A question with
// none recorded deletes nothing.
func (s *Postgres) ClearDesignHistoryUnread(ctx context.Context, tx pgx.Tx, question DesignHistoryQuestion) error {
	if _, err := tx.Exec(ctx, `delete from design_history_unread where artifact_id = $1 and to_version = $2`,
		question.ArtifactID, question.To); err != nil {
		return fmt.Errorf("clear the unread review history of %+v: %w", question, err)
	}
	return nil
}
