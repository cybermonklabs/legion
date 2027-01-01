package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const goingListReads = 3

// GoingPages reads a whole list through read, which sends the query of one page. A row can move or
// leave between two pages, as a session does at a heartbeat or its end, so a reading of the list counts
// only where nothing moved in it, and is made again otherwise. The rows come with the last answer, and
// only where that is a whole 200.
func GoingPages[T any](query url.Values, key func(T) string, read func(url.Values) (agentwire.CallAnswer, error)) ([]T, agentwire.CallAnswer, error) {
	for range goingListReads {
		rows, answer, err := readGoingPages(query, key, read)
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return nil, answer, err
		}
		if rows != nil {
			answer.Body, answer.ETag = nil, ""
			return rows, answer, nil
		}
	}
	return nil, agentwire.CallAnswer{}, fmt.Errorf("a list changed in each of the %d times that it was read", goingListReads)
}

// readGoingPages reads the list once. Each page after the first starts at the last row of the page
// before it, which shows that no row moved over that edge. It answers no rows where the list changed.
func readGoingPages[T any](query url.Values, key func(T) string, read func(url.Values) (agentwire.CallAnswer, error)) ([]T, agentwire.CallAnswer, error) {
	asked := url.Values{"limit": {strconv.Itoa(routing.MaxListLimit)}}
	maps.Copy(asked, query)
	rows, seen, total := []T{}, make(map[string]bool), 0
	for {
		asked.Set("offset", strconv.Itoa(max(len(rows)-1, 0)))
		answer, err := read(asked)
		if answer.Cut {
			answer.Body = nil
		}
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return nil, answer, err
		}
		var page Page[T]
		if err := json.Unmarshal(answer.Body, &page); err != nil {
			return nil, agentwire.CallAnswer{}, fmt.Errorf("decode a page of a list: %w", err)
		}
		added := page.Items
		if len(rows) == 0 {
			total = page.Total
		} else {
			if len(added) == 0 || key(added[0]) != key(rows[len(rows)-1]) {
				return nil, answer, nil
			}
			added = added[1:]
		}
		for _, row := range added {
			seen[key(row)] = true
		}
		rows = append(rows, added...)
		switch {
		case page.Total != total || len(seen) != len(rows) || len(rows) > total:
			return nil, answer, nil
		case len(rows) == total:
			return rows, answer, nil
		case len(added) == 0:
			return nil, answer, nil
		}
	}
}

func GoingPeople(read func(url.Values) (agentwire.CallAnswer, error)) ([]DirectoryPerson, agentwire.CallAnswer, error) {
	type user struct {
		Login string  `json:"login"`
		Name  *string `json:"name"`
	}
	users, answer, err := GoingPages(nil, func(row user) string { return row.Login }, read)
	people := make([]DirectoryPerson, len(users))
	for i, row := range users {
		people[i] = DirectoryPerson{Name: row.Name, Email: row.Login}
	}
	return people, answer, err
}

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

func (s *Server) goingRosterTold(ctx context.Context, reader model.Actor, listed []AgentResponse, answer agentwire.CallAnswer) (agentwire.CallAnswer, error) {
	viewer, err := s.ViewerOf(ctx, reader)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	ids := make([]string, len(listed))
	for i := range listed {
		ids[i] = listed[i].SessionID
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		with claims as (
			select i.claimed_by->>'id' as holder, i.key, i.claimed_at from issues i
			where i.closed_at is null and i.claimed_at is not null and i.claimed_by->>'kind' = 'session'
			  and coalesce(i.claimed_by->>'id', '') <> ''
			  and `+refs.VisibleKind("issue", "i.key", "$1")+`
			  and `+access.ProjectClause("i.project_key", "$2")+`
		), sessions as (
			select unnest($3::text[]) as id
			union select holder from claims
		)
		select s.id, c.key, c.claimed_at from sessions s left join claims c on c.holder = s.id
		where `+access.SessionClause("s.id", "$2")+`
		order by c.claimed_at desc nulls last, c.key`, refs.VisibilityArg(reader), access.VisibilityArgument(viewer), ids)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	defer rows.Close()
	claims := make(map[string][]goingRosterClaim)
	visible := make(map[string]bool, len(listed))
	var holders []string
	for rows.Next() {
		var id string
		var issue *string
		var at *time.Time
		if err := rows.Scan(&id, &issue, &at); err != nil {
			return agentwire.CallAnswer{}, err
		}
		visible[id] = true
		if issue == nil {
			continue
		}
		if _, found := claims[id]; !found {
			holders = append(holders, id)
		}
		claims[id] = append(claims[id], goingRosterClaim{Issue: *issue, At: *at})
	}
	if err := rows.Err(); err != nil {
		return agentwire.CallAnswer{}, err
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
	titles, err := delivery.ResolveSessionTitles(ctx, s.Deps.Store.Pool, kept)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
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
		result.Sessions = append(result.Sessions, goingRosterRow{AgentResponse: AgentResponse{Session: envoy.Session{SessionID: id, Title: titles[id], State: envoy.StateGone}}, Claims: claims[id]})
	}
	answer.Body, err = json.Marshal(result)
	if len(answer.Body) > agentwire.CallBodyLimit {
		answer.Body, answer.Cut = answer.Body[:agentwire.CallBodyLimit], true
	}
	return answer, err
}
