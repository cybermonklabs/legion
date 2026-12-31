package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var goingRowsWithheldBody = []byte(`{"code":"NOT_FOUND","error":"the read answered a record of a project its person may not read, so the agent is given none of it"}`)

func goingRowsWithheld() agentwire.CallAnswer {
	return agentwire.CallAnswer{Status: http.StatusNotFound, Body: goingRowsWithheldBody, ContentType: "application/json"}
}

func (s *Server) withholdUnseenRows(ctx context.Context, reader model.Actor, path string, answer agentwire.CallAnswer) (agentwire.CallAnswer, error) {
	if answer.Status/100 != 2 || s.AgentReadRoutes == nil {
		return answer, nil
	}
	asked, err := url.Parse(path)
	if err != nil {
		return goingRowsWithheld(), nil
	}
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Deps.Origins.Canonical()+path, nil)
	if err != nil {
		return goingRowsWithheld(), nil
	}
	_, pattern := s.AgentReadRoutes.Handler(probe)
	pattern = strings.TrimPrefix(pattern, http.MethodGet+" ")
	if rows := s.GoingReadSources[pattern]; !rows.open {
		return answer, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(answer.Body))
	decoder.UseNumber()
	var body any
	if decoder.Decode(&body) != nil {
		return goingRowsWithheld(), nil
	}
	addressed := []any{asked.Path, asked.Query().Encode()}
	segments, named := strings.Split(pattern, "/"), strings.Split(asked.Path, "/")
	sessions := goingSessionsIn(body, nil)
	for at, segment := range segments {
		if segment == "{"+goingSessionKey+"}" && at < len(named) {
			sessions = append(sessions, named[at])
			addressed = append(addressed, named[at])
		}
	}
	ofSessions, err := s.projectsBySession(ctx, sessions)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	_, _, lost, err := s.namesSeen(ctx, reader, slices.Concat(goingRowNames(body, ofSessions), goingRowNames(addressed, ofSessions)))
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	// A read open to all answers each reader the rows of public projects: only a private project's are withheld.
	if lost, err = s.privateNames(ctx, lost); err != nil {
		return agentwire.CallAnswer{}, err
	}
	if len(lost) == 0 {
		return answer, nil
	}
	hidden := func(value any) bool {
		return slices.ContainsFunc(goingRowNames(value, ofSessions), func(name string) bool {
			_, found := slices.BinarySearch(lost, name)
			return found
		})
	}
	if hidden(addressed) {
		return goingRowsWithheld(), nil
	}
	kept := body
	switch answered := body.(type) {
	case []any:
		kept = goingKeepRows(answered, hidden)
	case map[string]any:
		frame := make(map[string]any, len(answered))
		for member, each := range answered {
			if rows, listed := each.([]any); listed {
				frame[member] = goingKeepRows(rows, hidden)
			} else if !hidden(member) {
				frame[member] = goingKeepEntries(each, hidden)
			}
		}
		kept = frame
	}
	if hidden(kept) {
		return goingRowsWithheld(), nil
	}
	if page, isPage := kept.(map[string]any); isPage {
		before, _ := body.(map[string]any)["items"].([]any)
		after, _ := page["items"].([]any)
		if total, counted := page["total"].(json.Number); counted && len(after) < len(before) {
			if n, err := total.Int64(); err == nil {
				page["total"] = n - int64(len(before)-len(after))
			}
		}
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("write the rows its person may read: %w", err)
	}
	answer.Body, answer.ETag = encoded, ""
	return answer, nil
}

func goingKeepRows(rows []any, hidden func(any) bool) []any {
	return slices.DeleteFunc(slices.Clone(rows), hidden)
}

func goingKeepEntries(value any, hidden func(any) bool) any {
	switch value := value.(type) {
	case map[string]any:
		kept := make(map[string]any, len(value))
		for member, each := range value {
			if !hidden(member) {
				kept[member] = goingKeepEntries(each, hidden)
			}
		}
		return kept
	case []any:
		kept := make([]any, len(value))
		for at, each := range value {
			kept[at] = goingKeepEntries(each, hidden)
		}
		return kept
	}
	return value
}

func goingRowNames(value any, ofSessions map[string][]string) []string {
	var names []string
	var walk func(any)
	name := func(word string) {
		for _, each := range goingNamesIn(word) {
			names = append(names, each)
			if text.IsIssueKey(each) {
				project, _, _ := strings.Cut(each, "-")
				names = append(names, project)
			}
		}
		names = append(names, ofSessions[word]...)
	}
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			name(value)
		case map[string]any:
			for member, each := range value {
				name(member)
				walk(each)
			}
		case []any:
			for _, each := range value {
				walk(each)
			}
		}
	}
	walk(value)
	slices.Sort(names)
	return slices.Compact(names)
}

func goingSessionsIn(value any, sessions []string) []string {
	switch value := value.(type) {
	case map[string]any:
		for member, each := range value {
			if session, isText := each.(string); isText && (member == goingSessionKey || member == "session") && session != "" {
				sessions = append(sessions, session)
			}
			sessions = goingSessionsIn(each, sessions)
		}
	case []any:
		for _, each := range value {
			sessions = goingSessionsIn(each, sessions)
		}
	}
	return sessions
}

func (s *Server) projectsBySession(ctx context.Context, sessions []string) (map[string][]string, error) {
	projects := make(map[string][]string)
	if len(sessions) == 0 {
		return projects, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `select session_id, project_key from session_projects where session_id = any($1::text[])
		union select session_id, project_key from session_reached_projects where session_id = any($1::text[])
		union select named.key, listed.key from route_roster_session_projects listener
			cross join jsonb_each(listener.projects) named cross join jsonb_array_elements_text(named.value) listed(key)
			where listener.id = true and named.key = any($1::text[])`, sessions)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the sessions a read names: %w", err)
	}
	var session, project string
	if _, err := pgx.ForEachRow(rows, []any{&session, &project}, func() error {
		projects[session] = append(projects[session], project)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the projects of the sessions a read names: %w", err)
	}
	return projects, nil
}

func (s *Server) privateNames(ctx context.Context, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	projects := make([]string, len(names))
	for at, name := range names {
		projects[at], _, _ = strings.Cut(name, "-")
	}
	var private []string
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select coalesce(array_agg(key::text), '{}') from projects where key = any($1::text[]) and visibility = $2`,
		projects, model.ProjectPrivate).Scan(&private); err != nil {
		return nil, fmt.Errorf("read which projects that a read names are private: %w", err)
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		project, _, _ := strings.Cut(name, "-")
		return !slices.Contains(private, project)
	}), nil
}
