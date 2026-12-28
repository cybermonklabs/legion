package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryInputs is what decides, beside its reader's own rights, what a scoped body may name. The other rows that a
// body is made from log a delivery change or an event of their own.
type deliveryInputs struct {
	projects string
	members  string
	sessions map[string]string
}

// A group is left out for one hidden member, so each member counts, also of a group that the body does not show. The
// columns are those that decide who sees a session or its title: the others, such as the projects that the session has
// used, change with its ordinary work.
const deliveryInputsSQL = `
	select coalesce((select string_agg(key, ' ' order by key) from projects), ''),
		coalesce((select string_agg(group_id::text || ' ' || session_id, ' ' order by group_id, session_id) from delivery_session_group_members), ''),
		coalesce((
			select jsonb_object_agg(named.id, jsonb_build_array(
				held.project_key, held.person, held.owner, held.parties, titled.project_key, titled.owner, titled.parties)::text)
			from (select unnest($1::text[]) as id union select session_id from delivery_session_group_members) named
			left join agent_sessions held on held.id = named.id
			left join session_titles titled on titled.session_id = named.id), '{}')`

func (s *server) readDeliveryInputs(ctx context.Context, sessions []string) (deliveryInputs, error) {
	var inputs deliveryInputs
	err := s.deps.Store.Pool.QueryRow(store.WithSystemWork(ctx), deliveryInputsSQL, sessions).Scan(&inputs.projects, &inputs.members, &inputs.sessions)
	return inputs, err
}

func (kept deliveryInputs) sameIn(now deliveryInputs) bool {
	for id, keys := range kept.sessions {
		if now.sessions[id] != keys {
			return false
		}
	}
	return kept.projects == now.projects && kept.members == now.members
}

func (p deliveryPopulation) rowSessions() []string {
	var sessions []string
	for _, rows := range [][]delivery.DeliveryPullRequest{p.prs, p.waiting} {
		for _, row := range rows {
			sessions = append(sessions, row.Sessions...)
		}
	}
	return sessions
}

func (s *server) projectDeliveryRows(ctx context.Context, pop *deliveryPopulation) error {
	viewer, err := s.currentViewer(ctx)
	if err != nil || viewerSeesEveryRow(viewer) {
		return err
	}
	var issues []string
	for _, rows := range [][]delivery.DeliveryPullRequest{pop.prs, pop.waiting} {
		for _, row := range rows {
			if row.IssueKey != nil {
				issues = append(issues, *row.IssueKey)
			}
		}
	}
	hidden, err := hiddenIssueKeys(ctx, s.deps.Store.Pool, issues)
	if err != nil {
		return err
	}
	visibleSessions, err := s.projectVisibleSessions(ctx, pop.rowSessions(), viewer)
	if err != nil {
		return err
	}
	project := func(rows []delivery.DeliveryPullRequest) []delivery.DeliveryPullRequest {
		rows = slices.DeleteFunc(rows, func(row delivery.DeliveryPullRequest) bool {
			return row.IssueKey != nil && hidden[*row.IssueKey]
		})
		for i := range rows {
			if len(rows[i].Sessions) > 0 && !visibleSessions[rows[i].Sessions[0]] {
				if pop.hiddenParent == nil {
					pop.hiddenParent = make(map[delivery.PullRequestKey]bool)
				}
				pop.hiddenParent[delivery.PullRequestKey{Repo: rows[i].Repo, Number: rows[i].Number}] = true
			}
			if slices.ContainsFunc(rows[i].Sessions, func(id string) bool { return !visibleSessions[id] }) {
				rows[i].Sessions = slices.DeleteFunc(slices.Clone(rows[i].Sessions), func(id string) bool { return !visibleSessions[id] })
			}
		}
		return rows
	}
	pop.prs, pop.waiting = project(pop.prs), project(pop.waiting)
	if len(pop.unownedP0) > 0 {
		unownedKeys := make([]string, len(pop.unownedP0))
		for i, issue := range pop.unownedP0 {
			unownedKeys[i] = issue.Key
		}
		seen, err := seenIssueKeys(ctx, s.deps.Store.Pool, unownedKeys)
		if err != nil {
			return err
		}
		allowed := make(map[string]bool, len(seen))
		for _, key := range seen {
			allowed[key] = true
		}
		pop.unownedP0 = slices.DeleteFunc(pop.unownedP0, func(issue delivery.UnownedIssue) bool {
			return !allowed[issue.Key]
		})
	}
	return nil
}

func (s *server) countVisibleUnfetchablePullRequests(ctx context.Context) (int, error) {
	pool := s.deps.Store.Pool
	viewer, err := s.currentViewer(ctx)
	if err != nil {
		return 0, err
	}
	if viewerSeesEveryRow(viewer) {
		return delivery.CountUnfetchablePullRequests(ctx, pool)
	}
	rows, err := pool.Query(ctx, `select issue_key from delivery_pull_requests where unfetchable_at is not null`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total, withoutIssue int
	var issues []string
	for rows.Next() {
		var key *string
		if err := rows.Scan(&key); err != nil {
			return 0, err
		}
		total++
		if key == nil {
			withoutIssue++
		} else {
			issues = append(issues, *key)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if total == 0 {
		return 0, nil
	}
	visible := 0
	if viewer.Open {
		visible = withoutIssue
	}
	if len(issues) == 0 {
		return visible, nil
	}
	hidden, err := hiddenIssueKeys(ctx, pool, issues)
	if err != nil {
		return 0, err
	}
	for _, key := range issues {
		if !hidden[key] {
			visible++
		}
	}
	return visible, nil
}

func (s *server) projectDeliveryCheckRuns(ctx context.Context, repo string, checks delivery.RunsWithJobs) (delivery.RunsWithJobs, error) {
	if !viewerHidesRows(ctx) {
		return checks, nil
	}
	var numbers []int32
	for _, run := range checks.Runs {
		if run.PRNumber != nil {
			numbers = append(numbers, int32(*run.PRNumber))
		}
	}
	if len(numbers) == 0 {
		return checks, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select number, issue_key from pull_request_heads
		where lower(repo) = lower($1) and number = any($2::int[]) and issue_key is not null`, repo, numbers)
	if err != nil {
		return delivery.RunsWithJobs{}, err
	}
	defer rows.Close()
	type attribution struct {
		number int
		issue  string
	}
	var attributions []attribution
	var keys []string
	for rows.Next() {
		var linked attribution
		if err := rows.Scan(&linked.number, &linked.issue); err != nil {
			return delivery.RunsWithJobs{}, err
		}
		attributions = append(attributions, linked)
		keys = append(keys, linked.issue)
	}
	if err := rows.Err(); err != nil {
		return delivery.RunsWithJobs{}, err
	}
	rows.Close()
	hidden, err := hiddenIssueKeys(ctx, s.deps.Store.Pool, keys)
	if err != nil {
		return delivery.RunsWithJobs{}, err
	}
	if len(hidden) == 0 {
		return checks, nil
	}
	hiddenNumbers := make(map[int]bool, len(hidden))
	for _, linked := range attributions {
		if hidden[linked.issue] {
			hiddenNumbers[linked.number] = true
		}
	}
	checks.Runs, checks.Jobs = runsWhere(checks.Runs, checks.Jobs, func(run delivery.DeliveryRun) bool {
		return run.PRNumber == nil || !hiddenNumbers[*run.PRNumber]
	})
	return checks, nil
}
