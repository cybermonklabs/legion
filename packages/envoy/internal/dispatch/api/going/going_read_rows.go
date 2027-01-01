package going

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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	if rows := s.GoingReadSources[pattern]; !rows.Open {
		return answer, nil
	}
	body, readable := goingReadBody(answer)
	if !readable {
		// No open read answers anything but one JSON value, and a list cut where no whole row can
		// be told apart may hold a row whose session the filter cannot find: the person is given
		// the answer only while they see every project.
		viewer, err := s.goingReadViewer(ctx, reader)
		if err != nil || access.SeesEveryRow(viewer) {
			return answer, err
		}
		if _, seesEveryProject, err := s.goingHiddenNames(ctx, viewer, nil, nil); err != nil || seesEveryProject {
			return answer, err
		}
		return goingRowsWithheld(), nil
	}
	if answer.Cut {
		// The whole rows before the cut stand for the answer, which stays marked cut: its broken last
		// row reaches nobody.
		if answer.Body, err = json.Marshal(body); err != nil {
			return agentwire.CallAnswer{}, fmt.Errorf("write the whole rows before the cut: %w", err)
		}
		answer.ETag = ""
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
	names := slices.Concat(goingRowNames(body, nil), goingRowNames(addressed, nil))
	// A page that holds only some of the read's rows counts, in its total, rows of other pages that
	// the filter never sees.
	page, _ := body.(map[string]any)
	before, _ := page["items"].([]any)
	total, counted := goingPageNumber(page, "total")
	offset, _ := goingPageNumber(page, "offset")
	partial := counted && total > int64(len(before))
	if len(names) == 0 && len(sessions) == 0 && !partial {
		return answer, nil
	}
	viewer, err := s.goingReadViewer(ctx, reader)
	if err != nil || access.SeesEveryRow(viewer) {
		return answer, err
	}
	lost, seesEveryProject, err := s.goingHiddenNames(ctx, viewer, names, sessions)
	if err != nil || seesEveryProject || len(lost) == 0 && !partial {
		return answer, err
	}
	ofSessions := make(map[string][]string)
	for _, session := range sessions {
		if _, found := slices.BinarySearch(lost, session); found {
			ofSessions[session] = []string{session}
		}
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
	if page, isPage := kept.(map[string]any); isPage && counted {
		after, _ := page["items"].([]any)
		switch {
		case partial:
			// The person's count is unknown: the answer may say how many rows it holds, and that more
			// may follow, never a total.
			delete(page, "total")
			page["has_more"] = offset+int64(len(before)) < total
		case len(after) < len(before):
			page["total"] = total - int64(len(before)-len(after))
		}
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("write the rows its person may read: %w", err)
	}
	answer.Body, answer.ETag = encoded, ""
	return answer, nil
}

func (s *Server) goingReadViewer(ctx context.Context, reader model.Actor) (model.Viewer, error) {
	if viewer, carried := ctx.Value(goingReadViewerKey{}).(model.Viewer); carried {
		return viewer, nil
	}
	return s.ViewerOf(ctx, reader)
}

func goingReadBody(answer agentwire.CallAnswer) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(answer.Body))
	decoder.UseNumber()
	var body any
	if err := decoder.Decode(&body); err == nil {
		// A second value after the first would reach the agent unjudged.
		return body, len(bytes.TrimSpace(answer.Body[decoder.InputOffset():])) == 0
	}
	if !answer.Cut {
		return nil, false
	}
	return goingRowsBeforeCut(answer.Body)
}

func goingRowsBeforeCut(cut []byte) (any, bool) {
	// A list the body limit cut is read row by row: a list, or a frame whose rows are its "items".
	// Each row before the cut is whole, the broken last one is dropped, and a cut that falls
	// anywhere else leaves nothing that can be told whole.
	decoder := json.NewDecoder(bytes.NewReader(cut))
	decoder.UseNumber()
	opened, err := decoder.Token()
	if err != nil {
		return nil, false
	}
	if opened == json.Delim('[') {
		return goingWholeRows(decoder), true
	}
	if opened != json.Delim('{') {
		return nil, false
	}
	frame := make(map[string]any)
	for decoder.More() {
		key, err := decoder.Token()
		member, named := key.(string)
		if err != nil || !named {
			return nil, false
		}
		if member != "items" {
			var value any
			if decoder.Decode(&value) != nil {
				return nil, false
			}
			frame[member] = value
			continue
		}
		if rows, err := decoder.Token(); err != nil || rows != json.Delim('[') {
			return nil, false
		}
		frame[member] = goingWholeRows(decoder)
		return frame, true
	}
	return nil, false
}

func goingWholeRows(decoder *json.Decoder) []any {
	rows := []any{}
	for decoder.More() {
		var row any
		if decoder.Decode(&row) != nil {
			break
		}
		rows = append(rows, row)
	}
	return rows
}

func goingPageNumber(page map[string]any, member string) (int64, bool) {
	number, isNumber := page[member].(json.Number)
	if !isNumber {
		return 0, false
	}
	n, err := number.Int64()
	return n, err == nil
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

type goingReadViewerKey struct{}

func withGoingReadViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return context.WithValue(ctx, goingReadViewerKey{}, viewer)
}

var goingHiddenRowNamesSQL = `/* going rows hidden */ with pairs as (
		select session_id, project_key from session_projects where session_id = any($2::text[])
		union select session_id, project_key from session_reached_projects where session_id = any($2::text[])
		union select named.key, listed.key from route_roster_session_projects listener
			cross join jsonb_each(listener.projects) named cross join jsonb_array_elements_text(named.value) listed(key)
			where listener.id = true and named.key = any($2::text[])
	), hidden as (
		select p.key::text as key from projects p
		where p.visibility = 'private' and not ` + access.ProjectClause("p.key", "$3") + `
	)
	select key from hidden where key = any($1::text[])
	union select pairs.session_id from pairs join hidden on hidden.key = pairs.project_key
	union select '' from hidden`

func (s *Server) goingHiddenNames(ctx context.Context, viewer model.Viewer, names, sessions []string) ([]string, bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := s.Deps.Store.Pool.Query(ctx, goingHiddenRowNamesSQL, names, sessions, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, false, fmt.Errorf("read which projects and sessions of a read its person may not see: %w", err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, fmt.Errorf("read which projects and sessions of a read its person may not see: %w", err)
	}
	slices.Sort(hidden)
	hidden = slices.Compact(hidden)
	// The statement answers "" while the person may not see some private project.
	if len(hidden) == 0 || hidden[0] != "" {
		return nil, true, nil
	}
	return hidden[1:], false, nil
}
