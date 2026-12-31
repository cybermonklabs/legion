package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) goingPageArguments(ctx context.Context, run, tool string, args *goingrun.Context) error {
	args.Issue = strings.TrimSpace(args.Issue)
	args.Project = strings.TrimSpace(args.Project)
	if args.Project != "" || tool == agentwire.ReadProgress && args.Issue != "" {
		return nil
	}
	var raw []byte
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select context from going_runs where id = $1::uuid`, run).Scan(&raw); err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	var page goingrun.Context
	if err := json.Unmarshal(raw, &page); err != nil {
		return err
	}
	if tool == agentwire.ReadProgress && page.Issue != "" {
		args.Issue = page.Issue
	} else {
		args.Project = page.Project
	}
	return nil
}

type goingRosterClaim struct {
	Issue string    `json:"issue"`
	At    time.Time `json:"at"`
}

type goingRosterRow struct {
	AgentResponse `dispatch:"private"`
	Claims        []goingRosterClaim `json:"claims,omitempty"`
}

type goingRoster struct {
	Total    int              `json:"total"`
	Sessions []goingRosterRow `json:"sessions"`
}

func sameGoingRoster(saved, current []byte) bool {
	if len(saved) == 0 {
		return false
	}
	if bytes.Equal(saved, current) {
		return true
	}
	var prior, now goingRoster
	if json.Unmarshal(saved, &prior) != nil || json.Unmarshal(current, &now) != nil {
		return false
	}
	if encoded, err := json.Marshal(prior); err != nil || !bytes.Equal(encoded, saved) {
		return false
	}
	for _, rows := range [][]goingRosterRow{prior.Sessions, now.Sessions} {
		for i := range rows {
			rows[i].LastSeen = 0
		}
		slices.SortStableFunc(rows, func(a, b goingRosterRow) int { return cmp.Compare(a.SessionID, b.SessionID) })
	}
	return reflect.DeepEqual(prior, now)
}

func (s *Server) goingRosterTold(ctx context.Context, reader model.Actor, answer agentwire.CallAnswer) (agentwire.CallAnswer, error) {
	if answer.Status != http.StatusOK {
		return answer, nil
	}
	if answer.Cut {
		answer.Body = nil
		return answer, nil
	}
	var listed []AgentResponse
	if err := json.Unmarshal(answer.Body, &listed); err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("decode the agent roster: %w", err)
	}
	ctx = store.WithViewerSource(WithRequestViewer(ctx, reader), s.storeViewer)
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	ids := make([]string, len(listed))
	for i := range listed {
		ids[i] = listed[i].SessionID
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		with claims as (
			select i.claimed_by->>'id' as holder, i.claimed_by, i.key, i.project_key, i.claimed_at from issues i
			where i.closed_at is null and i.claimed_at is not null and i.claimed_by->>'kind' = 'session'
			  and coalesce(i.claimed_by->>'id', '') <> ''
			  and `+refs.VisibleKind("issue", "i.key", "$1")+`
			  and `+access.ProjectClause("i.project_key", "$2")+`
		), sessions as (
			select unnest($3::text[]) as id
			union select holder from claims
		)
		select s.id, c.claimed_by, c.key, c.project_key, c.claimed_at from sessions s left join claims c on c.holder = s.id
		where `+access.SessionClause("s.id", "$2")+`
		order by c.claimed_at desc nulls last, c.key`, refs.VisibilityArg(reader), access.VisibilityArgument(viewer), ids)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	type rosterClaim struct {
		session        string
		claimedBy      *model.Actor
		issue, project *string
		at             *time.Time
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rosterClaim, error) {
		var claim rosterClaim
		err := row.Scan(&claim.session, &claim.claimedBy, &claim.issue, &claim.project, &claim.at)
		return claim, err
	})
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	var claimants []model.Actor
	for _, claim := range read {
		if claim.claimedBy != nil {
			claimants = append(claimants, *claim.claimedBy)
		}
	}
	hides, err := HiddenActorsOf(ctx, s.Deps.Store.Pool, claimants...)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	claims := make(map[string][]goingRosterClaim)
	visible := make(map[string]bool, len(listed))
	var holders []string
	claimProjects := make(map[string][]string)
	for _, claim := range read {
		id := claim.session
		visible[id] = true
		if claim.claimedBy == nil || hides(*claim.claimedBy) {
			continue
		}
		if claim.project != nil && *claim.project != "" {
			claimProjects[id] = append(claimProjects[id], *claim.project)
		}
		if _, found := claims[id]; !found {
			holders = append(holders, id)
		}
		claims[id] = append(claims[id], goingRosterClaim{Issue: *claim.issue, At: *claim.at})
	}
	listed = slices.DeleteFunc(listed, func(row AgentResponse) bool { return !visible[row.SessionID] })
	known := make(map[string]bool, len(listed))
	for _, agent := range listed {
		known[agent.SessionID] = true
	}
	gone := holders[:0]
	for _, holder := range holders {
		if !known[holder] {
			gone = append(gone, holder)
		}
	}
	const maxSessions = 50
	kept := gone[:min(len(gone), maxSessions)]
	titles, titleProtection, err := delivery.ResolveSessionTitlesWithProtection(ctx, s.Deps.Store.Pool, kept)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	untitled, err := UntitledAgents(ctx, s.Deps.Store.Pool, viewer, kept)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	maps.DeleteFunc(titles, func(id, _ string) bool { return untitled(id) })
	result := goingRoster{Total: len(listed) + len(gone), Sessions: make([]goingRosterRow, 0, min(maxSessions, len(listed)+len(gone)))}
	slots := maxSessions - len(kept)
	if slots > 0 && len(listed) > slots {
		slices.SortStableFunc(listed, func(a, b AgentResponse) int { return cmp.Compare(a.SessionID, b.SessionID) })
		listed = listed[:slots]
		slices.SortStableFunc(listed, func(a, b AgentResponse) int {
			if byHeartbeat := cmp.Compare(b.LastSeen, a.LastSeen); byHeartbeat != 0 {
				return byHeartbeat
			}
			return cmp.Compare(a.SessionID, b.SessionID)
		})
	}
	for _, agent := range listed[:min(len(listed), slots)] {
		result.Sessions = append(result.Sessions, goingRosterRow{AgentResponse: agent, Claims: claims[agent.SessionID]})
	}
	for _, id := range kept {
		if _, titled := titles[id]; titled {
			CollectContentProtection(ctx, titleProtection[id])
		}
		result.Sessions = append(result.Sessions, goingRosterRow{AgentResponse: AgentResponse{Session: envoy.Session{SessionID: id, Title: titles[id], State: envoy.StateGone}}, Claims: claims[id]})
	}
	for _, row := range result.Sessions {
		showSession(ctx, row.SessionID)
		for _, project := range claimProjects[row.SessionID] {
			CollectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
		}
	}
	answer.Body, err = json.Marshal(result)
	if len(answer.Body) > agentwire.CallBodyLimit {
		answer.Body, answer.Cut = answer.Body[:agentwire.CallBodyLimit], true
	}
	return answer, err
}
