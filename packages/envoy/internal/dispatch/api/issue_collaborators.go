package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type collaboratorReason uint8

const (
	reasonAssignee collaboratorReason = 1 << iota
	reasonClaimed
	reasonPosted
	reasonAnswered
)

var collaboratorReasons = []struct {
	reason collaboratorReason
	name   string
}{
	{reasonAssignee, "assignee"},
	{reasonClaimed, "claimed"},
	{reasonPosted, "posted"},
	{reasonAnswered, "answered"},
}

var collaboratorEventReasons = map[string]collaboratorReason{
	"issue.claimed":    reasonClaimed,
	"comment.created":  reasonPosted,
	"message.created":  reasonPosted,
	"ask.opened":       reasonPosted,
	"artifact.version": reasonPosted,
	"comment.answered": reasonPosted,
	"message.answered": reasonPosted,
	"ask.answered":     reasonAnswered,
}

var collaboratorEventTypes = slices.Sorted(maps.Keys(collaboratorEventReasons))

const legionRegistryOK = "ok"

type issueCollaborators struct {
	IssueKey       string               `json:"issue_key"`
	People         []collaboratorPerson `json:"people"`
	Agents         []collaboratorAgent  `json:"agents"`
	LegionRegistry string               `json:"legion_registry" enum:"ok,unavailable"`
}

type collaboratorPerson struct {
	Kind    string   `json:"kind" enum:"user"`
	Login   string   `json:"login"`
	Reasons []string `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt  *string  `json:"last_at"`
}

type collaboratorAgent struct {
	Kind      string              `json:"kind" enum:"session"`
	SessionID string              `json:"session_id"`
	Title     *string             `json:"title"`
	Reasons   []string            `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string             `json:"last_at"`
	Legion    *collaboratorLegion `json:"legion"`
}

type collaboratorLegion struct {
	Role       string  `json:"role"`
	RoleToken  string  `json:"role_token"`
	StartedAt  string  `json:"started_at"`
	ReplacedBy *string `json:"replaced_by"`
	ReplacedAt *string `json:"replaced_at"`
}

type collaboratorLegionAgent struct {
	sessionID string
	collaboratorRoleHolderRecord
	legion collaboratorLegion
}

type collaboratorTally struct {
	reasons collaboratorReason
	lastAt  *time.Time
}

func (t *collaboratorTally) add(reason collaboratorReason, at *time.Time) {
	t.reasons |= reason
	if at != nil && (t.lastAt == nil || at.After(*t.lastAt)) {
		t.lastAt = at
	}
}

func (t *collaboratorTally) reasonNames() []string {
	names := []string{}
	for _, known := range collaboratorReasons {
		if t.reasons&known.reason != 0 {
			names = append(names, known.name)
		}
	}
	return names
}

func tallyOf(tallies map[string]*collaboratorTally, id string) *collaboratorTally {
	tally, ok := tallies[id]
	if !ok {
		tally = &collaboratorTally{}
		tallies[id] = tally
	}
	return tally
}

func (s *server) getIssueCollaborators(w http.ResponseWriter, r *http.Request) {
	collaborators, err := s.issueCollaboratorsOf(r.Context(), r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, collaborators)
}

func (s *server) issueCollaboratorsOf(ctx context.Context, key string) (issueCollaborators, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issueCollaborators{}, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return issueCollaborators{}, err
	}
	var assignee *string
	if err := tx.QueryRow(ctx, `select assignee from issues where key = $1`, key).Scan(&assignee); err != nil {
		return issueCollaborators{}, err
	}
	people := map[string]*collaboratorTally{}
	sessions := map[string]*collaboratorTally{}
	held := collaboratorRoleHolders{}
	if assignee != nil {
		if login := model.CanonicalLogin(*assignee); login != "" {
			tallyOf(people, login).add(reasonAssignee, nil)
		}
	}
	if err := tallyCollaboratorEvents(ctx, tx, key, people, sessions, held); err != nil {
		return issueCollaborators{}, err
	}
	stored, _, err := readIssueRoleHolderSet(ctx, tx, key)
	if err != nil {
		return issueCollaborators{}, fmt.Errorf("read issue role holders by session: %w", err)
	}
	held.addStored(stored.Holders...)
	if err := tx.Commit(ctx); err != nil {
		return issueCollaborators{}, err
	}
	if err := s.dropHiddenCollaborators(ctx, viewer, sessions, held); err != nil {
		return issueCollaborators{}, err
	}
	agents, err := s.collaboratorAgents(ctx, s.deps.Store.Pool, viewer, sessions, roleHolderAgentsOf(key, held))
	if err != nil {
		return issueCollaborators{}, err
	}
	return issueCollaborators{
		IssueKey:       key,
		People:         collaboratorPeople(people),
		Agents:         agents,
		LegionRegistry: legionRegistryOK,
	}, nil
}

func (s *server) dropHiddenCollaborators(
	ctx context.Context, viewer model.Viewer, sessions map[string]*collaboratorTally, held collaboratorRoleHolders,
) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	ids := make([]string, 0, len(sessions)+len(held))
	for id := range sessions {
		ids = append(ids, id)
	}
	for pair := range held {
		if _, tallied := sessions[pair.Session]; !tallied {
			ids = append(ids, pair.Session)
		}
	}
	seen, err := s.sessionsInList(ctx, ids, viewer)
	if err != nil {
		return fmt.Errorf("read which collaborators the caller sees: %w", err)
	}
	maps.DeleteFunc(sessions, func(id string, _ *collaboratorTally) bool { return !seen[id] })
	maps.DeleteFunc(held, func(pair issueRoleHolder, _ collaboratorRoleHolderRecord) bool { return !seen[pair.Session] })
	return nil
}

func tallyCollaboratorEvents(
	ctx context.Context, q queryer, key string, people, sessions map[string]*collaboratorTally, held collaboratorRoleHolders,
) error {
	rows, err := q.Query(ctx, `
		select coalesce(actor->>'kind', ''), coalesce(actor->>'id', ''), type, max(created_at),
			jsonb_agg(payload) filter (where type = 'issue.role_holders_changed')
		from events
		where issue_key = $1 and (type = any($2) or type = 'issue.role_holders_changed')
		group by 1, 2, 3
	`, key, collaboratorEventTypes)
	if err != nil {
		return fmt.Errorf("query issue collaborators: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id, eventType string
		var at time.Time
		var changes []issueRoleHoldersChange
		if err := rows.Scan(&kind, &id, &eventType, &at, &changes); err != nil {
			return fmt.Errorf("scan issue collaborator: %w", err)
		}
		reason, collaborator := collaboratorEventReasons[eventType]
		if !collaborator {
			for _, change := range changes {
				held.add(change.Holders...)
				held.add(change.PreviousHolders...)
			}
			continue
		}
		switch kind {
		case "user":
			if login := model.CanonicalLogin(id); login != "" {
				tallyOf(people, login).add(reason, &at)
			}
		case "session":
			if id != "" && !legion.DaemonSession(id) {
				tallyOf(sessions, id).add(reason, &at)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate issue collaborators: %w", err)
	}
	return nil
}

type collaboratorRoleHolderRecord struct {
	times   []time.Time
	current bool
}

func (record collaboratorRoleHolderRecord) first() time.Time {
	return record.times[0]
}

func (record collaboratorRoleHolderRecord) newest() time.Time {
	return record.times[len(record.times)-1]
}

func (record collaboratorRoleHolderRecord) takenAfter(at time.Time) time.Time {
	index, found := slices.BinarySearchFunc(record.times, at, time.Time.Compare)
	if found {
		index++
	}
	if index == len(record.times) {
		return record.newest()
	}
	return record.times[index]
}

type collaboratorRoleHolders map[issueRoleHolder]collaboratorRoleHolderRecord

func (held collaboratorRoleHolders) add(pairs ...issueRoleHolderRecord) {
	for _, pair := range pairs {
		held.keep(issueRoleHolder{Role: pair.Role, Session: pair.Session}, pair.RecordedAt, false)
	}
}

func (held collaboratorRoleHolders) addStored(holders ...issueRoleHolderSetRecord) {
	for _, holder := range holders {
		held.keep(issueRoleHolder{Role: holder.Role, Session: holder.Session}, holder.RecordedAt, true)
	}
}

func (held collaboratorRoleHolders) keep(pair issueRoleHolder, at time.Time, current bool) {
	record := held[pair]
	if index, found := slices.BinarySearchFunc(record.times, at, time.Time.Compare); !found {
		record.times = slices.Insert(record.times, index, at)
	}
	record.current = record.current || current
	held[pair] = record
}

func roleHolderAgentsOf(key string, held collaboratorRoleHolders) []collaboratorLegionAgent {
	type roleHolder struct {
		session string
		collaboratorRoleHolderRecord
	}
	byRole := map[string][]roleHolder{}
	for pair, record := range held {
		byRole[pair.Role] = append(byRole[pair.Role], roleHolder{session: pair.Session, collaboratorRoleHolderRecord: record})
	}
	roles := slices.SortedFunc(maps.Keys(byRole), legionclaim.CompareRoles)
	agents := make([]collaboratorLegionAgent, 0, len(held))
	for _, role := range roles {
		holders := byRole[role]
		slices.SortFunc(holders, func(left, right roleHolder) int {
			return cmp.Or(
				boolOrder(left.current, right.current),
				left.newest().Compare(right.newest()),
				strings.Compare(left.session, right.session),
			)
		})
		token := legionRoleTokenOf(key, role)
		for index := len(holders) - 1; index >= 0; index-- {
			holder := &holders[index]
			agent := collaboratorLegionAgent{
				sessionID:                    holder.session,
				collaboratorRoleHolderRecord: holder.collaboratorRoleHolderRecord,
				legion: collaboratorLegion{
					Role:      role,
					RoleToken: token,
					StartedAt: timestampValue(holder.first()),
				},
			}
			if index+1 < len(holders) && !holder.current {
				next := &holders[index+1]
				replacedAt := timestampValue(next.takenAfter(holder.newest()))
				agent.legion.ReplacedBy, agent.legion.ReplacedAt = &next.session, &replacedAt
			}
			agents = append(agents, agent)
		}
	}
	return agents
}

func (s *server) collaboratorAgents(
	ctx context.Context, q store.Queryer, viewer model.Viewer,
	sessions map[string]*collaboratorTally, roleHolderAgents []collaboratorLegionAgent,
) ([]collaboratorAgent, error) {
	chosen := make(map[string]int, len(roleHolderAgents))
	for index, entry := range roleHolderAgents {
		prev, seen := chosen[entry.sessionID]
		if !seen {
			chosen[entry.sessionID] = index
			continue
		}
		incumbent := roleHolderAgents[prev]
		if !incumbent.current && (entry.current || entry.newest().After(incumbent.newest())) {
			chosen[entry.sessionID] = index
		}
	}
	agents := make([]collaboratorAgent, 0, len(sessions)+len(chosen))
	for index, entry := range roleHolderAgents {
		if chosen[entry.sessionID] != index {
			continue
		}
		agent := newCollaboratorAgent(entry.sessionID, sessions[entry.sessionID])
		agent.Legion = &roleHolderAgents[index].legion
		agents = append(agents, agent)
	}
	others := make([]string, 0, len(sessions))
	for id := range sessions {
		if _, seen := chosen[id]; !seen {
			others = append(others, id)
		}
	}
	slices.SortFunc(others, func(left, right string) int {
		return cmp.Or(sessions[right].lastAt.Compare(*sessions[left].lastAt), strings.Compare(left, right))
	})
	for _, id := range others {
		agents = append(agents, newCollaboratorAgent(id, sessions[id]))
	}
	ids := make([]string, len(agents))
	for index, agent := range agents {
		ids[index] = agent.SessionID
	}
	titles, err := s.collaboratorTitles(ctx, q, viewer, ids)
	if err != nil {
		return nil, fmt.Errorf("resolve collaborator titles: %w", err)
	}
	for index := range agents {
		if title := titles[agents[index].SessionID]; title != "" {
			agents[index].Title = &title
		}
	}
	return agents, nil
}

func (s *server) collaboratorTitles(ctx context.Context, q store.Queryer, viewer model.Viewer, ids []string) (map[string]string, error) {
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		return delivery.ResolveSessionTitles(ctx, q, ids)
	}
	return s.visibleSessionTitlesOn(ctx, q, ids)
}

func newCollaboratorAgent(id string, tally *collaboratorTally) collaboratorAgent {
	if tally == nil {
		tally = &collaboratorTally{}
	}
	return collaboratorAgent{
		Kind:      "session",
		SessionID: id,
		Reasons:   tally.reasonNames(),
		LastAt:    timestampPtr(tally.lastAt),
	}
}

func collaboratorPeople(people map[string]*collaboratorTally) []collaboratorPerson {
	logins := slices.SortedFunc(maps.Keys(people), func(left, right string) int {
		leftAt, rightAt := people[left].lastAt, people[right].lastAt
		switch {
		case leftAt == nil && rightAt != nil:
			return 1
		case leftAt != nil && rightAt == nil:
			return -1
		case leftAt != nil && rightAt != nil:
			if order := rightAt.Compare(*leftAt); order != 0 {
				return order
			}
		}
		return strings.Compare(left, right)
	})
	rows := make([]collaboratorPerson, 0, len(logins))
	for _, login := range logins {
		rows = append(rows, collaboratorPerson{
			Kind:    "user",
			Login:   login,
			Reasons: people[login].reasonNames(),
			LastAt:  timestampPtr(people[login].lastAt),
		})
	}
	return rows
}
