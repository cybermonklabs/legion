package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// goingPageArguments supplies the saved page only when the tool names no target.
// The chosen route still checks whether the run's caller can read that target.
func (s *server) goingPageArguments(ctx context.Context, run, tool string, args *goingrun.Context) error {
	args.Issue = strings.TrimSpace(args.Issue)
	args.Project = strings.TrimSpace(args.Project)
	if args.Project != "" || tool == "read_progress" && args.Issue != "" {
		return nil
	}
	var raw []byte
	if err := s.deps.Store.Pool.QueryRow(ctx, `select context from going_runs where id = $1::uuid`, run).Scan(&raw); err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	var page goingrun.Context
	if err := json.Unmarshal(raw, &page); err != nil {
		return err
	}
	if tool == "read_progress" && page.Issue != "" {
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
	agentResponse
	Claims []goingRosterClaim `json:"claims,omitempty"`
}

func (s *server) goingRosterTold(ctx context.Context, reader model.Actor, answer agentwire.CallAnswer) (agentwire.CallAnswer, error) {
	if answer.Status != http.StatusOK || answer.Cut {
		return answer, nil
	}
	var listed []agentResponse
	if err := json.Unmarshal(answer.Body, &listed); err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("decode the agent roster: %w", err)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select i.claimed_by->>'id', i.key, i.claimed_at from issues i
		where i.closed_at is null and i.claimed_at is not null and i.claimed_by->>'kind' = 'session'
		  and coalesce(i.claimed_by->>'id', '') <> '' and `+refs.VisibleKind("issue", "i.key", "$1")+`
		order by i.claimed_at desc, i.key`, refs.VisibilityArg(reader))
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	defer rows.Close()
	claims := make(map[string][]goingRosterClaim)
	var holders []string
	for rows.Next() {
		var id string
		var claim goingRosterClaim
		if err := rows.Scan(&id, &claim.Issue, &claim.At); err != nil {
			return agentwire.CallAnswer{}, err
		}
		if _, found := claims[id]; !found {
			holders = append(holders, id)
		}
		claims[id] = append(claims[id], claim)
	}
	if err := rows.Err(); err != nil {
		return agentwire.CallAnswer{}, err
	}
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
	titles, err := delivery.ResolveSessionTitles(ctx, s.deps.Store.Pool, kept)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	result := struct {
		Total    int              `json:"total"`
		Sessions []goingRosterRow `json:"sessions"`
	}{Total: len(listed) + len(gone), Sessions: make([]goingRosterRow, 0, min(maxSessions, len(listed)+len(gone)))}
	for _, agent := range listed[:min(len(listed), maxSessions-len(kept))] {
		result.Sessions = append(result.Sessions, goingRosterRow{agentResponse: agent, Claims: claims[agent.SessionID]})
	}
	for _, id := range kept {
		result.Sessions = append(result.Sessions, goingRosterRow{agentResponse: agentResponse{Session: envoy.Session{SessionID: id, Title: titles[id], State: envoy.StateGone}}, Claims: claims[id]})
	}
	answer.Body, err = json.Marshal(result)
	if len(answer.Body) > agentwire.CallBodyLimit {
		answer.Body, answer.Cut = answer.Body[:agentwire.CallBodyLimit], true
	}
	return answer, err
}
