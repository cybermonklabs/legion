package api

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type inboxCountRow struct {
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

func (ask inboxCountRow) waitsOn(viewer string, now time.Time) bool {
	return ask.WaitingOn == "human" && (ask.SnoozedUntil == nil || !ask.SnoozedUntil.After(now)) &&
		viewer != "" && ask.WaitingOnPerson == viewer
}

func asksWaitingOn(rows []inboxCountRow, viewer string, now time.Time) int {
	count := 0
	for _, ask := range rows {
		if ask.waitsOn(viewer, now) {
			count++
		}
	}
	return count
}

type sessionAskCount struct {
	SessionID      string   `json:"session_id"`
	WaitingOnYou   int      `json:"waiting_on_you"`
	WaitingOnAgent int      `json:"waiting_on_agent"`
	IssueKeys      []string `json:"issue_keys"`
}

func sessionAskCounts(rows []inboxCountRow, viewer string, now time.Time) []sessionAskCount {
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
			counts = append(counts, sessionAskCount{SessionID: ask.Author.ID, IssueKeys: []string{}})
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
	slices.SortFunc(counts, func(left, right sessionAskCount) int { return strings.Compare(left.SessionID, right.SessionID) })
	return counts
}

var inboxCountRowsStatement = `
		with ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
		select coalesce(a.author->>'kind', ''), coalesce(a.author->>'id', ''), a.issue_key,
		       ` + inboxsql.WaitingOnExpression + `, ` + inboxsql.AskedOfPersonExpression + `, sn.snoozed_until,
		       a.author,
		       array(select jsonb_array_elements_text(` + inboxViewer + `::jsonb->'sees')),
		       ` + access.ViewerFlag(inboxViewer, "open") + `, ` + access.ViewerFlag(inboxViewer, "private") + `
		` + inboxsql.AskReadFrom + `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $2
		where ` + inboxsql.InboxListedAsks("$1", inboxViewer)

var (
	inboxCountRowsOfCaller = inboxCountRowsStatement + `
		  and ` + inboxsql.AskedOfPersonExpression + ` = $2`
	inboxCountRowsOfSessions = inboxCountRowsStatement + `
		  and a.author->>'kind' = 'session'`
)

func (s *server) readInboxCountRows(r *http.Request, statement, project, login string) ([]inboxCountRow, error) {
	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), statement, project, login, credential)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var asks []inboxCountRow
	var authors []model.Actor
	var viewer model.Viewer
	for rows.Next() {
		var ask inboxCountRow
		var person *string
		var author model.Actor
		if err := rows.Scan(&ask.Author.Kind, &ask.Author.ID, &ask.IssueKey, &ask.WaitingOn, &person, &ask.SnoozedUntil,
			&author, &viewer.Sees, &viewer.Open, &viewer.AnyPrivate); err != nil {
			return nil, err
		}
		if person != nil {
			ask.WaitingOnPerson = *person
		}
		asks, authors = append(asks, ask), append(authors, author)
	}
	if err := rows.Err(); err != nil || len(asks) == 0 {
		return asks, err
	}
	rows.Close()
	identity := projectionViewer(r.Context())
	viewer.Person, viewer.Session, viewer.HeldTo = identity.Person, identity.Session, identity.HeldTo
	hides, err := hiddenActorsOf(withHeldViewer(r.Context(), viewer), s.deps.Store.Pool, authors...)
	if err != nil {
		return nil, err
	}
	for index, author := range authors {
		if hides(author) {
			asks[index].Author = inboxCountsAuthor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		}
	}
	return asks, nil
}

type asksWaitingCount struct {
	Count int `json:"count"`
}

type sessionAskCountsRead struct {
	Sessions []sessionAskCount `json:"sessions"`
}

func (s *server) getAsksWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.answerAsksWaitingCount(w, r, caller, "")
}

func (s *server) getProjectAsksWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerAsksWaitingCount(w, r, caller, key)
}

func (s *server) answerAsksWaitingCount(w http.ResponseWriter, r *http.Request, caller model.Actor, project string) {
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.readInboxCountRows(r, inboxCountRowsOfCaller, project, login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, asksWaitingCount{Count: asksWaitingOn(asks, login, s.clock().Now())})
}

func (s *server) getSessionAskCounts(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.readInboxCountRows(r, inboxCountRowsOfSessions, "", login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	counts := sessionAskCounts(asks, login, s.clock().Now())
	ids := make([]string, len(counts))
	for index, count := range counts {
		ids[index] = count.SessionID
	}
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	seen, err := s.projectVisibleSessions(r.Context(), ids, viewer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	counts = slices.DeleteFunc(counts, func(count sessionAskCount) bool { return !seen[count.SessionID] })
	WriteJSON(w, http.StatusOK, sessionAskCountsRead{Sessions: counts})
}
