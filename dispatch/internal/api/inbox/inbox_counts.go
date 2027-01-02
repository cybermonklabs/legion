package inbox

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	askrows "github.com/cybermonklabs/legion/dispatch/internal/asks/rows"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type sessionAskCount struct {
	SessionID string `json:"session_id"`
	AskCounts
}

type AskCounts struct {
	WaitingOnYou   int      `json:"waiting_on_you"`
	WaitingOnAgent int      `json:"waiting_on_agent"`
	IssueKeys      []string `json:"issue_keys"`
}

func sessionAskCounts(rows []core.InboxCountRow, viewer string, now time.Time) []sessionAskCount {
	counts := []sessionAskCount{}
	entries := map[string]int{}
	for _, ask := range rows {
		if ask.Author.Kind != "session" {
			continue
		}
		index, listed := entries[ask.Author.ID]
		if !listed {
			index = len(counts)
			entries[ask.Author.ID] = index
			counts = append(counts, sessionAskCount{SessionID: ask.Author.ID, AskCounts: AskCounts{IssueKeys: []string{}}})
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
	slices.SortFunc(counts, func(left, right sessionAskCount) int { return strings.Compare(left.SessionID, right.SessionID) })
	return counts
}

var (
	inboxCountRowsOfSessions = InboxCountRowsStatement + `
		  and a.author->>'kind' = 'session'`
	inboxCountRowsOfNamedSessions = inboxCountRowsOfSessions + `
		  and a.author->>'id' = any($4::text[])`
)

type sessionAskCountsRead struct {
	Sessions []sessionAskCount `json:"sessions"`
}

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

func (s *Server) getSessionAskCounts(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	counts, err := s.sessionAskCountsOf(r, caller, inboxCountRowsOfSessions)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, sessionAskCountsRead{Sessions: counts})
}

// SessionAskCounts counts, for person, the open asks that each of sessions wrote. One that wrote none has no entry.
func (s *Server) SessionAskCounts(r *http.Request, person model.Actor, sessions []string) ([]sessionAskCount, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	return s.sessionAskCountsOf(r, person, inboxCountRowsOfNamedSessions, sessions)
}

func (s *Server) sessionAskCountsOf(r *http.Request, person model.Actor, statement string, named ...any) ([]sessionAskCount, error) {
	login := model.CanonicalLogin(person.ID)
	asks, err := s.ReadInboxCountRows(r, statement, "", login, named...)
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

func (s *Server) ReadInboxCountRows(r *http.Request, statement, project, login string, more ...any) ([]core.InboxCountRow, error) {
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), statement, append([]any{project, login, credential}, more...)...)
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
	asks, err := s.ReadInboxCountRows(r, inboxCountRowsOfCaller, project, login)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, AsksWaitingCount{Count: asksWaitingOn(asks, login, s.Clock().Now())})
}
