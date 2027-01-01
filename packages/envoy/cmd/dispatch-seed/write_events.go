package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var eventTurns = []eventTurn{
	{eventType: "child.added", bySession: true},
	{eventType: "child.status", bySession: true},
	{eventType: "comment.resolved", bySession: true},
	{eventType: "message.accepted"},
	{eventType: "artifact.version.created"},
}

type eventTurn struct {
	eventType string
	bySession bool
}

const (
	issueUpdateTurn   = 1
	personMessageTurn = 3
)

var sessionTurnsPerCycle, sessionTurnsBefore = countSessionTurns()

func countSessionTurns() (int, []int) {
	if !eventTurns[issueUpdateTurn].bySession {
		panic("dispatch-seed: issueUpdateTurn is a turn of eventTurns the seed's person writes, not a session")
	}
	if eventTurns[personMessageTurn].bySession {
		panic("dispatch-seed: personMessageTurn is a turn of eventTurns a session writes, not the seed's person")
	}
	before := make([]int, len(eventTurns))
	sessions := 0
	for turn, each := range eventTurns {
		before[turn] = sessions
		if each.bySession {
			sessions++
		}
	}
	return sessions, before
}

func fillerTurn(position int) int {
	return position % len(eventTurns)
}

func fillerActor(position int, sessions []string) string {
	turn := fillerTurn(position)
	if !eventTurns[turn].bySession {
		return seedActor
	}
	before := position/len(eventTurns)*sessionTurnsPerCycle + sessionTurnsBefore[turn]
	return sessionActor(sessions[before%len(sessions)])
}

var eventColumns = []string{
	"id", "issue_key", "artifact_id", "project_key", "seq", "type", "actor",
	"payload", "notify", "created_at",
}

// copyEvents writes rows, each the eventColumns of an event published at its creation, and destinations, the subjects
// that each went to. A schema from before event_delivery_state keeps both in events itself.
func (r *seedRun) copyEvents(ctx context.Context, tx pgx.Tx, rows [][]any, destinations [][]string) error {
	columns := eventColumns
	if !r.deliveryState {
		columns = append(slices.Clone(eventColumns), "published_at", "published_destinations")
		for index, row := range rows {
			rows[index] = append(row, row[len(row)-1], destinations[index])
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, columns, pgx.CopyFromRows(rows)); err != nil || !r.deliveryState {
		return err
	}
	type sent struct {
		ID           any      `json:"id"`
		Destinations []string `json:"destinations"`
	}
	states := make([]sent, len(rows))
	for index, row := range rows {
		states[index] = sent{ID: row[0], Destinations: destinations[index]}
	}
	encoded, err := json.Marshal(states)
	if err != nil {
		return fmt.Errorf("encode the delivery states: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into event_delivery_state (id, published_at, published_destinations)
		select e.id, e.created_at, sent.destinations
		from jsonb_to_recordset($1::jsonb) as sent(id bigint, destinations text[]) join events e on e.id = sent.id
		order by e.id
		on conflict (id) do update set published_at = excluded.published_at,
			published_destinations = excluded.published_destinations`, string(encoded)); err != nil {
		return fmt.Errorf("delivery states: %w", err)
	}
	return nil
}

const (
	issueEventShare    = 80
	artifactEventShare = 16
	projectEventShare  = 4
)

type eventRow struct {
	owner     string
	index     int
	seq       int
	createdAt time.Time
}

type eventBudget struct {
	owner string
	count int
	over  int
}

func (r *seedRun) eventBudgets() []eventBudget {
	total := r.sizes.Events
	issues := total * issueEventShare / 100
	artifacts := total * artifactEventShare / 100
	return []eventBudget{
		{"issue", issues, len(r.plan.issues)},
		{"artifact", artifacts, len(r.plan.documents)},
		{"project", total - issues - artifacts, len(r.plan.projects)},
	}
}

func (r *seedRun) planEvents() []eventRow {
	rows := make([]eventRow, 0, r.sizes.Events)
	for _, budget := range r.eventBudgets() {
		for index := range budget.over {
			count := share(index, budget.over, budget.count)
			for seq := 1; seq <= count; seq++ {
				rows = append(rows, eventRow{owner: budget.owner, index: index, seq: seq})
			}
		}
	}
	for position := range rows {
		rows[position].createdAt = timeAt(position, len(rows))
	}
	return rows
}

func (r *seedRun) askEventSeqs() []int {
	var issueNext, artifactNext []int
	for _, budget := range r.eventBudgets() {
		if budget.owner != "issue" && budget.owner != "artifact" {
			continue
		}
		next := make([]int, budget.over)
		for index := range next {
			next[index] = share(index, budget.over, budget.count) + 1
		}
		if budget.owner == "issue" {
			issueNext = next
		} else {
			artifactNext = next
		}
	}
	seqs := make([]int, len(r.plan.asks))
	for index, ask := range r.plan.asks {
		next, at := issueNext, ask.Issue
		if ask.Document >= 0 {
			next, at = artifactNext, ask.Document
		}
		seqs[index] = next[at]
		next[at]++
	}
	return seqs
}

func (r *seedRun) askEventIDBase() int64 {
	return int64(r.sizes.Events)
}

func (r *seedRun) askEventIDEnd() int64 {
	return r.askEventIDBase() + int64(len(r.plan.asks))
}

func askOpenedPayload(ask model.Ask, scope string) (string, error) {
	encoded, err := json.Marshal(model.NewAskEventPayload(ask, model.ReferenceChanges{}, scope))
	if err != nil {
		return "", fmt.Errorf("encode the opening event of ask %s: %w", ask.ID, err)
	}
	return string(encoded), nil
}

const statusMoveOneIn = 3

const statusMoveEvent = `e.type = 'issue.updated' and e.payload->'changed' @> '"status"'::jsonb`

type issueUpdate struct {
	changed    string
	status     string
	ranksAfter int
}

func (r *seedRun) planIssueUpdates(events []eventRow) map[int]issueUpdate {
	random := rand.New(rand.NewPCG(randomSeed+5, randomSeed^0xbf58476d1ce4e5b9))
	planned := map[int]issueUpdate{}
	var updates, chosen []int
	candidates := make([]string, 0, len(model.IssueStatuses))
	for position := 0; position < len(events) && events[position].owner == "issue"; {
		issue := events[position].index
		updates = updates[:0]
		for ; position < len(events) && events[position].owner == "issue" && events[position].index == issue; position++ {
			if fillerTurn(position) == issueUpdateTurn {
				if _, filed := r.legion.files(events[position]); !filed {
					updates = append(updates, position)
				}
			}
		}
		status := r.plan.issues[issue].Status
		if status == "done" {
			continue
		}
		chosen = chosen[:0]
		for _, update := range updates {
			if random.IntN(statusMoveOneIn) == 0 {
				chosen = append(chosen, update)
			}
		}
		switch {
		case len(chosen) == 0 && len(updates) > 0 && status != model.IssueStatusTriage:
			chosen = append(chosen, updates[random.IntN(len(updates))])
		case len(chosen) == 1 && status == model.IssueStatusTriage:
			chosen = chosen[:0]
		}
		var reranks []int
		if len(chosen) > 0 && slices.Contains(model.IssueStatusesParked, status) {
			reranks = updates[slices.Index(updates, chosen[len(chosen)-1])+1:]
		}
		from := model.IssueStatusTriage
		for at, update := range chosen {
			into := status
			if at < len(chosen)-1 {
				candidates = candidates[:0]
				for _, candidate := range model.IssueStatuses {
					if candidate != "done" && candidate != from && (at < len(chosen)-2 || candidate != status) {
						candidates = append(candidates, candidate)
					}
				}
				into = candidates[random.IntN(len(candidates))]
			}
			planned[update] = issueUpdate{changed: "status", status: into, ranksAfter: len(reranks)}
			from = into
		}
		for at, update := range reranks {
			planned[update] = issueUpdate{changed: "rank", status: status, ranksAfter: len(reranks) - 1 - at}
		}
	}
	return planned
}

var updatedIssueQuery = `with recursive subjects as (select key from issues), ` + refs.IssueRepoTerms + `
	select i.key, i.project_key, i.number, i.title, i.priority, i.rank, i.labels, i.parent_key,
	       coalesce((select array_agg(l.target_key order by l.target_key) from issue_links l
	                 where l.issue_key = i.key and l.kind = 'blocked_by'), '{}'),
	       i.assignee, i.route, i.created_by, i.created_at, i.closed_at,
	       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary), ''),
	       ` + refs.IssueRepoColumns + `
	from issues i
	` + refs.IssueRepoJoin

func (r *seedRun) issuePayloads(ctx context.Context) (map[string]model.IssueEventPayload, error) {
	rows, err := r.database.Pool.Query(ctx, updatedIssueQuery)
	if err != nil {
		return nil, fmt.Errorf("read the issues the updates carry: %w", err)
	}
	defer rows.Close()
	payloads := make(map[string]model.IssueEventPayload, len(r.plan.issues))
	for rows.Next() {
		var issue model.Issue
		var createdBy []byte
		var tooDeep bool
		if err := rows.Scan(&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Priority,
			&issue.Rank, &issue.Labels, &issue.Parent, &issue.BlockedBy, &issue.Assignee, &issue.Route,
			&createdBy, &issue.CreatedAt, &issue.ClosedAt, &issue.PrimaryArtifactID,
			&issue.Repo, &issue.ResolvedRepo, &tooDeep); err != nil {
			return nil, fmt.Errorf("read the issues the updates carry: %w", err)
		}
		if tooDeep {
			return nil, fmt.Errorf("issue %s has a parent chain deeper than the repository walk reads", issue.Key)
		}
		if err := json.Unmarshal(createdBy, &issue.CreatedBy); err != nil {
			return nil, fmt.Errorf("decode the author of issue %s: %w", issue.Key, err)
		}
		issue.ExternalLinks = []model.ExternalLink{}
		payloads[issue.Key] = model.NewIssueEventPayload(issue, model.ReferenceChanges{})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the issues the updates carry: %w", err)
	}
	for key, payload := range payloads {
		ancestors := []string{}
		for parent := payload.Parent; parent != nil; parent = payloads[*parent].Parent {
			ancestors = append(ancestors, *parent)
		}
		payload.Ancestors = ancestors
		payloads[key] = payload
	}
	return payloads, nil
}

var changedStatus, changedRank = []string{"status"}, []string{"rank"}

func issueUpdatePayload(payload model.IssueEventPayload, update issueUpdate, event eventRow) (string, error) {
	payload.Status = update.status
	payload.Rank = rankBefore(payload.Rank, update.ranksAfter)
	payload.Changed = changedRank
	if update.changed == "status" {
		payload.Changed, payload.ThreadLogins = changedStatus, []string{}
	}
	payload.UpdatedAt = event.createdAt
	encoded, err := json.Marshal(payload.WithOwnerLastSeq(event.seq))
	if err != nil {
		return "", fmt.Errorf("encode the %s update of issue %s at seq %d: %w", update.changed, payload.Key, event.seq, err)
	}
	return string(encoded), nil
}

func rankBefore(row string, steps int) string {
	if steps == 0 {
		return row
	}
	next, key := rank.Between(row, ""), row
	for range steps {
		key = rank.Between(key, next)
	}
	return key
}

func (r *seedRun) fillerEvent(position int, event eventRow, updates map[int]issueUpdate,
	payloads map[string]model.IssueEventPayload) (string, string, error) {
	if _, filed := r.legion.files(event); filed {
		payload, err := issueCreatedPayload(payloads[r.plan.issues[event.index].Key], event)
		return model.IssueCreated.Type(), payload, err
	}
	if update, planned := updates[position]; planned {
		payload, err := issueUpdatePayload(payloads[r.plan.issues[event.index].Key], update, event)
		return model.IssueUpdated.Type(), payload, err
	}
	if fillerTurn(position) == personMessageTurn && event.owner != "issue" {
		return "message.created", fillerMessagePayload(position), nil
	}
	return eventTurns[fillerTurn(position)].eventType, `{"seeded":true}`, nil
}

func fillerMessagePayload(position int) string {
	return fmt.Sprintf(`{"id":%q,"seeded":true}`, uuidFor("filler message", position))
}

func (r *seedRun) writeEvents(ctx context.Context) error {
	events := r.planEvents()
	if len(events) != r.sizes.Events {
		return fmt.Errorf("the event plan holds %d rows, not the %d the asks' events were numbered past",
			len(events), r.sizes.Events)
	}
	sessions := r.plan.sessions
	updates := r.planIssueUpdates(events)
	payloads, err := r.issuePayloads(ctx)
	if err != nil {
		return err
	}
	if err := r.inBatches(ctx, "events", len(events), 10*batchRows,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			rows := make([][]any, 0, to-from)
			for index := from; index < to; index++ {
				event := events[index]
				var issueKey, projectKey, artifactID *string
				switch event.owner {
				case "issue":
					issueKey = &r.plan.issues[event.index].Key
				case "artifact":
					artifactID = &r.plan.documents[event.index].ID
				default:
					projectKey = &r.plan.projects[event.index].Key
				}
				actor := fillerActor(index, sessions)
				if legionActor, named := r.legion.actor(r.plan, index, event); named {
					actor = legionActor
				}
				eventType, payload, err := r.fillerEvent(index, event, updates, payloads)
				if err != nil {
					return err
				}
				rows = append(rows, []any{
					int64(index + 1), issueKey, artifactID, projectKey, event.seq,
					eventType, actor, payload,
					false, event.createdAt,
				})
			}
			return r.copyEvents(ctx, tx, rows, unaddressed(len(rows)))
		}); err != nil {
		return err
	}
	_, err = r.database.Pool.Exec(ctx, `select setval('events_id_seq', $1, true)`, r.askEventIDEnd())
	if err != nil {
		return fmt.Errorf("set the events sequence past the seeded ids: %w", err)
	}
	return nil
}

func unaddressed(events int) [][]string {
	destinations := make([][]string, events)
	for index := range destinations {
		destinations[index] = []string{}
	}
	return destinations
}

func (r *seedRun) settleEventCounters(ctx context.Context) error {
	for _, statement := range []string{
		`update issues i set last_seq = e.seq, last_event_at = e.created_at, last_event_at_seq = e.seq
		   from (select distinct on (issue_key) issue_key, seq, created_at
		           from events where issue_key is not null
		          order by issue_key, seq desc) e
		  where e.issue_key = i.key`,
		`update artifacts a set last_seq = coalesce(e.top, 0)
		   from (select artifact_id, max(seq) as top from events where artifact_id is not null group by artifact_id) e
		  where e.artifact_id = a.id`,
		`update projects p set last_seq = coalesce(e.top, 0)
		   from (select project_key, max(seq) as top from events where project_key is not null group by project_key) e
		  where e.project_key = p.key`,
		`update projects p set next_number = coalesce(i.top, 0) + 1
		   from (select project_key, max(number) as top from issues group by project_key) i
		  where i.project_key = p.key`,
	} {
		if _, err := r.database.Pool.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
