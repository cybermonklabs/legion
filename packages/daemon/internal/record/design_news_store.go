package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

const toldColumns = `issue, audience, agent, session, versions, opening_owed, opening_seq, opening_mark, told_at`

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

func (s *Postgres) TreeTold(ctx context.Context, tx pgx.Tx, tree string) ([]DesignTold, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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

type ToldAgent struct {
	Name     claim.Agent
	Session  string
	BeforeOf func() (claim.Agent, error)
}

const gateApprovals = `coalesce(jsonb_object_agg(step, approved_version) filter (where approved_version is not null), '{}'::jsonb)`

func (s *Postgres) BaselineTold(ctx context.Context, tx pgx.Tx, issue, root string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, versions, opening_owed, told_at)
		select $1::text, 'architect', `+gateApprovals+`, false, $3::timestamptz
		from design_gates where issue = $2::text
		  and step = any($4::text[]) -- kept for one release: design-gate-rows
		on conflict (issue, audience, agent) do nothing`, issue, root, at, StepNames(DesignSteps())); err != nil {
		return fmt.Errorf("write the baseline %s's architect takes from %s's gate: %w", issue, root, err)
	}
	return nil
}

func (s *Postgres) BaselineAgentTold(ctx context.Context, tx pgx.Tx, issue string, agent ToldAgent, root string, at time.Time) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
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
		if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, agent, session, versions, opening_owed, opening_seq, told_at)
			select $1::text, 'holder', $2::text, $3::text, `+gateApprovals+`, false, 0, $4::timestamptz
			from design_gates where issue = $5::text
			  and step = any($6::text[]) -- kept for one release: design-gate-rows
			on conflict (issue, audience, agent) do update set session = excluded.session, versions = excluded.versions,
				unreached = '[]'::jsonb, opening_owed = excluded.opening_owed, opening_seq = excluded.opening_seq,
				opening_mark = 0, told_at = excluded.told_at`,
			issue, string(agent.Name), agent.Session, at, root, StepNames(DesignSteps())); err != nil {
			return fmt.Errorf("write the record %s's fresh agent %s starts from %s's gate: %w", issue, agent.Name, root, err)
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

type toldCredit struct {
	Step DesignStep `json:"step"`
	From *int       `json:"from"`
	To   int        `json:"to"`
}

func (s *Postgres) SettleOpening(ctx context.Context, tx pgx.Tx, issue string, audience DesignAudience, agent claim.Agent, owed bool) error {
	if _, err := tx.Exec(ctx, `select design_news_opening_settled($1, $2, $3, $4)`, issue, string(audience), string(agent), owed); err != nil {
		return fmt.Errorf("settle the opening on %s's %s %s: %w", issue, audience, agent, err)
	}
	return nil
}

func (s *Postgres) CloseOpenings(ctx context.Context, tx pgx.Tx, tree string) error {
	if _, err := tx.Exec(ctx, `select design_news_opening_settled(told.issue, told.audience, told.agent, false)
		from design_news_told told join issues owner on owner.key = told.issue where owner.tree = $1`, tree); err != nil {
		return fmt.Errorf("settle the close of tree %s's gate on its told rows: %w", tree, err)
	}
	return nil
}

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

func TreeNewsFacts(ctx context.Context, store Store, tx pgx.Tx, steps []DesignStep, tree string) (NewsFacts, error) {
	gates, err := store.GatesOf(ctx, tx, tree)
	if err != nil {
		return NewsFacts{}, err
	}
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
	return NewsFacts{Steps: steps, Gates: gates, Members: members, Told: told, Merged: merged, Runs: runs}, nil
}

const designNewsNotBegun = `kind = $1 and issue = $2 and (lease_until is null or lease_until <= $3)`

func (s *Postgres) DesignNewsPending(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where `+designNewsNotBegun+`)`,
		string(OutboxKindDesignChanges), tree, now).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether the news of tree %s is queued for its reconcile: %w", tree, err)
	}
	return pending, nil
}

// DesignNewsWaiting says whether a look at the news of the tree waits to run, and keeps that look from beginning until tx
// ends, so that it reads what tx writes. It passes by a look that another transaction holds: a claim's write asks here
// with its claim locked, and the other transaction may ask for that claim next. The caller then queues a look of its own.
func (s *Postgres) DesignNewsWaiting(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var id int64
	err := tx.QueryRow(ctx, `select id from outbox where `+designNewsNotBegun+`
		order by next_at, id limit 1 for update skip locked`, string(OutboxKindDesignChanges), tree, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the reconcile of the news of tree %s that waits to run: %w", tree, err)
	}
	return true, nil
}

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

func (s *Postgres) ClearDesignHistoryUnread(ctx context.Context, tx pgx.Tx, question DesignHistoryQuestion) error {
	if _, err := tx.Exec(ctx, `delete from design_history_unread where artifact_id = $1 and to_version = $2`,
		question.ArtifactID, question.To); err != nil {
		return fmt.Errorf("clear the unread review history of %+v: %w", question, err)
	}
	return nil
}
