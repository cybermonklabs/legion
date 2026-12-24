package conversation

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type InboxCountRow struct {
	Author          inboxCountsAuthor `json:"author"`
	IssueKey        *string           `json:"issue_key"`
	WaitingOn       string            `json:"waiting_on"`
	WaitingOnPerson string            `json:"waiting_on_person"`
	SnoozedUntil    *time.Time        `json:"snoozed_until"`
}

type inboxCountsAuthor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (ask InboxCountRow) waitsOn(viewer string, now time.Time) bool {
	return ask.WaitingOn == "human" && (ask.SnoozedUntil == nil || !ask.SnoozedUntil.After(now)) &&
		viewer != "" && ask.WaitingOnPerson == viewer
}

func AsksWaitingOn(rows []InboxCountRow, viewer string, now time.Time) int {
	count := 0
	for _, ask := range rows {
		if ask.waitsOn(viewer, now) {
			count++
		}
	}
	return count
}

type SessionAskCount struct {
	SessionID      string   `json:"session_id"`
	WaitingOnYou   int      `json:"waiting_on_you"`
	WaitingOnAgent int      `json:"waiting_on_agent"`
	IssueKeys      []string `json:"issue_keys"`
}

func SessionAskCounts(rows []InboxCountRow, viewer string, now time.Time) []SessionAskCount {
	counts := []SessionAskCount{}
	entries := map[string]int{}
	for _, ask := range rows {
		if ask.Author.Kind != "session" {
			continue
		}
		index, listed := entries[ask.Author.ID]
		if !listed {
			index = len(counts)
			entries[ask.Author.ID] = index
			counts = append(counts, SessionAskCount{SessionID: ask.Author.ID, IssueKeys: []string{}})
		}
		entry := &counts[index]
		if ask.waitsOn(viewer, now) {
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
	slices.SortFunc(counts, func(left, right SessionAskCount) int { return strings.Compare(left.SessionID, right.SessionID) })
	return counts
}

var inboxCountRowsStatement = `
		with ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
		select coalesce(a.author->>'kind', ''), coalesce(a.author->>'id', ''), a.issue_key,
		       ` + inboxsql.WaitingOnExpression + `, ` + inboxsql.AskedOfPersonExpression + `, sn.snoozed_until
		` + inboxsql.AskReadFrom + `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $2
		where ` + inboxsql.InboxListedAsks("$1", inboxsql.InboxViewer)

var (
	inboxCountRowsOfCaller = inboxCountRowsStatement + `
		  and ` + inboxsql.AskedOfPersonExpression + ` = $2`
	inboxCountRowsOfSessions = inboxCountRowsStatement + `
		  and a.author->>'kind' = 'session'`
)

func (s *InboxCounts) readInboxCountRows(r *http.Request, statement, project, login string) ([]InboxCountRow, error) {
	credential, err := s.deps.RequestCredentialArgument(r)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), statement, project, login, credential)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var asks []InboxCountRow
	for rows.Next() {
		var ask InboxCountRow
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

type SessionAskCountsRead struct {
	Sessions []SessionAskCount `json:"sessions"`
}

func (s *InboxCounts) WaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.deps.ActingPerson(w, r)
	if !ok {
		return
	}
	s.answerAsksWaitingCount(w, r, caller, "")
}

func (s *InboxCounts) ProjectWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.deps.ActingPerson(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if err := s.deps.RequireProject(r.Context(), key); err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.answerAsksWaitingCount(w, r, caller, key)
}

func (s *InboxCounts) answerAsksWaitingCount(w http.ResponseWriter, r *http.Request, caller model.Actor, project string) {
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.readInboxCountRows(r, inboxCountRowsOfCaller, project, login)
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, AsksWaitingCount{Count: AsksWaitingOn(asks, login, s.deps.Now())})
}

func (s *InboxCounts) SessionCounts(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.deps.ActingPerson(w, r)
	if !ok {
		return
	}
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.readInboxCountRows(r, inboxCountRowsOfSessions, "", login)
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, SessionAskCountsRead{Sessions: SessionAskCounts(asks, login, s.deps.Now())})
}

type InboxCountsDeps struct {
	Store                     *store.Store
	ActingPerson               func(http.ResponseWriter, *http.Request) (model.Actor, bool)
	RequestCredentialArgument func(*http.Request) ([]byte, error)
	RequireProject             func(context.Context, string) error
	Now                        func() time.Time
	WriteHandlerError          apiroute.WriteHandlerError
	WriteJSON                  apiroute.WriteJSON
}

type InboxCounts struct {
	deps InboxCountsDeps
}

func NewInboxCounts(deps InboxCountsDeps) InboxCounts { return InboxCounts{deps: deps} }
