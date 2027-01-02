package inbox

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchops/askcounts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func sessionAskCounts(rows []core.InboxCountRow, viewer string, now time.Time) []askcounts.SessionAskCount {
	counts := []askcounts.SessionAskCount{}
	entries := map[string]int{}
	for _, ask := range rows {
		if ask.Author.Kind != "session" {
			continue
		}
		index, listed := entries[ask.Author.ID]
		if !listed {
			index = len(counts)
			entries[ask.Author.ID] = index
			counts = append(counts, askcounts.SessionAskCount{SessionID: ask.Author.ID, AskCounts: askcounts.AskCounts{IssueKeys: []string{}}})
		}
		entry := &counts[index]
		if ask.WaitsOn(viewer, now) {
			entry.WaitingOnYou++
		}
		if ask.WaitingOn == "agent" {
			entry.WaitingOnAgent++
		}
		if ask.IssueKey != nil {
			entry.IssueKeys = append(entry.IssueKeys, *ask.IssueKey)
		}
	}
	for index := range counts {
		slices.Sort(counts[index].IssueKeys)
		counts[index].IssueKeys = slices.Compact(counts[index].IssueKeys)
	}
	slices.SortFunc(counts, func(left, right askcounts.SessionAskCount) int {
		return strings.Compare(left.SessionID, right.SessionID)
	})
	return counts
}

var (
	inboxCountRowsOfSessions = InboxCountRowsStatement + `
		  and a.author->>'kind' = 'session'`
	inboxCountRowsOfNamedSessions = inboxCountRowsOfSessions + `
		  and a.author->>'id' = any($4::text[])`
)

func (s *Server) getAsksWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.AnswerAsksWaitingCount(w, r, caller, "")
}

func (s *Server) getProjectAsksWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.AnswerAsksWaitingCount(w, r, caller, key)
}

// SessionAskCounts counts, for person, the open asks that each of sessions wrote. One that wrote none has no entry.
func (s *Server) SessionAskCounts(r *http.Request, person model.Actor, sessions []string) ([]askcounts.SessionAskCount, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	return s.sessionAskCountsOf(r.Context(), person, inboxCountRowsOfNamedSessions, sessions)
}

func (s *Server) sessionAskCountsOf(ctx context.Context, person model.Actor, statement string, named ...any) ([]askcounts.SessionAskCount, error) {
	login := model.CanonicalLogin(person.ID)
	asks, err := s.ReadInboxCountRows(ctx, statement, "", login, named...)
	if err != nil {
		return nil, err
	}
	return sessionAskCounts(asks, login, s.Clock().Now()), nil
}

func asksWaitingOn(rows []core.InboxCountRow, viewer string, now time.Time) int {
	count := 0
	for _, ask := range rows {
		if ask.WaitsOn(viewer, now) {
			count++
		}
	}
	return count
}

var InboxCountRowsStatement = `
		with ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
		select coalesce(a.author->>'kind', ''), coalesce(a.author->>'id', ''), a.issue_key,
		       a.turn, a.person, sn.snoozed_until
		from ` + askrows.Seen(InboxViewer, askrows.ID, askrows.AskedOf, askrows.Author, askrows.IssueKey, askrows.ProjectKey, askrows.Open, askrows.IssueOpen,
	askrows.Turn, askrows.Person) + ` a
		left join ` + askrows.SnoozedUnchecked + ` sn on sn.ask_id = a.id and sn.login = $2
		where a.open and a.issue_open and ($1 = '' or a.project_key = $1)`

var (
	inboxCountRowsOfCaller = InboxCountRowsStatement + `
		  and ` + askrows.WaitsOn("$2")
)

func (s *Server) ReadInboxCountRows(ctx context.Context, statement, project, login string, more ...any) ([]core.InboxCountRow, error) {
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, append([]any{project, login, credential}, more...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var asks []core.InboxCountRow
	for rows.Next() {
		var ask core.InboxCountRow
		var person *string
		if err := rows.Scan(&ask.Author.Kind, &ask.Author.ID, &ask.IssueKey, &ask.WaitingOn, &person, &ask.SnoozedUntil); err != nil {
			return nil, err
		}
		if person != nil {
			ask.WaitingOnPerson = *person
		}
		asks = append(asks, ask)
	}
	return asks, rows.Err()
}

type AsksWaitingCount struct {
	Count int `json:"count"`
}

func (s *Server) AnswerAsksWaitingCount(w http.ResponseWriter, r *http.Request, caller model.Actor, project string) {
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.ReadInboxCountRows(r.Context(), inboxCountRowsOfCaller, project, login)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, AsksWaitingCount{Count: asksWaitingOn(asks, login, s.Clock().Now())})
}
