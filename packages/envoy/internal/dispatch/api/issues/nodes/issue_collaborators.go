package nodes

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	People         []CollaboratorPerson `json:"people"`
	Agents         []CollaboratorAgent  `json:"agents"`
	LegionRegistry string               `json:"legion_registry" enum:"ok,unavailable"`
}

type collaboratorLegionAgent struct {
	sessionID string
	collaboratorRoleHolderRecord
	legion CollaboratorLegion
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

func (s *Server) getIssueCollaborators(w http.ResponseWriter, r *http.Request) {
	collaborators, err := s.issueCollaboratorsOf(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, collaborators)
}

func (s *Server) issueCollaboratorsOf(ctx context.Context, key string) (issueCollaborators, error) {
	pool := s.StoreOf(ctx).Pool
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return issueCollaborators{}, err
	}
	defer tx.Rollback(ctx)
	var assignee *string
	if err := tx.QueryRow(ctx, issuekit.AssigneeQuery, key).Scan(&assignee); err != nil {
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
	if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsIssueActors, func(q store.Queryer) error {
		return tallyCollaboratorEvents(ctx, q, key, people, sessions, held)
	}); err != nil {
		return issueCollaborators{}, err
	}
	stored, _, err := legionkit.ReadIssueRoleHolderSet(ctx, tx, key)
	if err != nil {
		return issueCollaborators{}, fmt.Errorf("read issue role holders by session: %w", err)
	}
	held.addStored(stored.Holders...)
	if err := tx.Commit(ctx); err != nil {
		return issueCollaborators{}, err
	}
	if err := s.leaveOutHiddenHolders(ctx, pool, held); err != nil {
		return issueCollaborators{}, err
	}
	agents, err := s.collaboratorAgents(ctx, pool, sessions, roleHolderAgentsOf(key, held))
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

func tallyCollaboratorEvents(
	ctx context.Context, q store.Queryer, key string, people, sessions map[string]*collaboratorTally, held collaboratorRoleHolders,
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
		var changes []model.IssueRoleHoldersChangedEventPayload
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

type collaboratorRoleHolders map[issuekit.IssueRoleHolder]collaboratorRoleHolderRecord

func (held collaboratorRoleHolders) add(pairs ...model.IssueRoleHolderRecord) {
	for _, pair := range pairs {
		held.keep(issuekit.IssueRoleHolder{Role: pair.Role, Session: pair.Session}, pair.RecordedAt, false)
	}
}

func (held collaboratorRoleHolders) addStored(holders ...legionkit.IssueRoleHolderSetRecord) {
	for _, holder := range holders {
		held.keep(issuekit.IssueRoleHolder{Role: holder.Role, Session: holder.Session}, holder.RecordedAt, true)
	}
}

func (held collaboratorRoleHolders) keep(pair issuekit.IssueRoleHolder, at time.Time, current bool) {
	record := held[pair]
	if index, found := slices.BinarySearchFunc(record.times, at, time.Time.Compare); !found {
		record.times = slices.Insert(record.times, index, at)
	}
	record.current = record.current || current
	held[pair] = record
}

func (s *Server) leaveOutHiddenHolders(ctx context.Context, q core.Queryer, held collaboratorRoleHolders) error {
	sessions := make([]string, 0, len(held))
	for pair := range held {
		sessions = append(sessions, pair.Session)
	}
	hidden, err := s.SessionHidden(ctx, q, sessions)
	if err != nil {
		return fmt.Errorf("read which role holders the caller sees: %w", err)
	}
	maps.DeleteFunc(held, func(pair issuekit.IssueRoleHolder, _ collaboratorRoleHolderRecord) bool { return hidden(pair.Session) })
	return nil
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
				core.BoolOrder(left.current, right.current),
				left.newest().Compare(right.newest()),
				strings.Compare(left.session, right.session),
			)
		})
		token := legionkit.LegionRoleTokenOf(key, role)
		for index := len(holders) - 1; index >= 0; index-- {
			holder := &holders[index]
			agent := collaboratorLegionAgent{
				sessionID:                    holder.session,
				collaboratorRoleHolderRecord: holder.collaboratorRoleHolderRecord,
				legion: CollaboratorLegion{
					Role:      role,
					RoleToken: token,
					StartedAt: apiform.Timestamp(holder.first()),
				},
			}
			if index+1 < len(holders) && !holder.current {
				next := &holders[index+1]
				replacedAt := apiform.Timestamp(next.takenAfter(holder.newest()))
				agent.legion.ReplacedBy, agent.legion.ReplacedAt = &next.session, &replacedAt
			}
			agents = append(agents, agent)
		}
	}
	return agents
}

func (s *Server) collaboratorAgents(
	ctx context.Context, q core.Queryer, sessions map[string]*collaboratorTally, roleHolderAgents []collaboratorLegionAgent,
) ([]CollaboratorAgent, error) {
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
	agents := make([]CollaboratorAgent, 0, len(sessions)+len(chosen))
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
	var titles map[string]string
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsIssueActors, func(q store.Queryer) (err error) {
		titles, err = s.SeenSessionTitles(ctx, q, ids)
		return err
	}); err != nil {
		return nil, fmt.Errorf("resolve collaborator titles: %w", err)
	}
	for index := range agents {
		if title, ok := titles[agents[index].SessionID]; ok {
			agents[index].Title = &title
		}
	}
	return agents, nil
}

func newCollaboratorAgent(id string, tally *collaboratorTally) CollaboratorAgent {
	if tally == nil {
		tally = &collaboratorTally{}
	}
	return CollaboratorAgent{
		Kind:      "session",
		SessionID: id,
		Reasons:   tally.reasonNames(),
		LastAt:    apiform.TimestampPtr(tally.lastAt),
	}
}

func collaboratorPeople(people map[string]*collaboratorTally) []CollaboratorPerson {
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
	rows := make([]CollaboratorPerson, 0, len(logins))
	for _, login := range logins {
		rows = append(rows, CollaboratorPerson{
			Kind:    "user",
			Login:   login,
			Reasons: people[login].reasonNames(),
			LastAt:  apiform.TimestampPtr(people[login].lastAt),
		})
	}
	return rows
}

type CollaboratorPerson struct {
	Kind    string   `json:"kind" enum:"user"`
	Login   string   `json:"login"`
	Reasons []string `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt  *string  `json:"last_at"`
}

type CollaboratorAgent struct {
	Kind      string              `json:"kind" enum:"session"`
	SessionID string              `json:"session_id"`
	Title     *string             `json:"title"`
	Reasons   []string            `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string             `json:"last_at"`
	Legion    *CollaboratorLegion `json:"legion"`
}

type CollaboratorLegion struct {
	Role       string  `json:"role"`
	RoleToken  string  `json:"role_token"`
	StartedAt  string  `json:"started_at"`
	ReplacedBy *string `json:"replaced_by"`
	ReplacedAt *string `json:"replaced_at"`
}
