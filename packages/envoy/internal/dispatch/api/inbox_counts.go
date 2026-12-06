package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The count reads answer, from the asks GET /api/v1/inbox lists, the numbers the pages that show
// no Inbox list draw, so none of them reads the Inbox's rows (dispatch://INFRA-8052, R2):
// GET /me/asks/waiting-count, the asks waiting on the caller that the sidebar's number adds up;
// GET /projects/{key}/asks/waiting-count, the same for one project, which the project page's
// "Blocked on you" pill draws; and GET /me/asks/by-session, each session's counts and issue keys,
// which the Agents page and a machine page draw. Each reads the asks the Inbox lists to the caller
// in one statement (readInboxCountRows), built from the fragments listInbox reads them with, and
// applies the count rules to those rows in Go (asksWaitingOn, sessionAskCounts).
// testdata/inbox-counts.json holds them to the same answers as the browser-side statement of each
// rule: waitingOnYou, which the web app applies, and tallyBySession and sessionIssueKeys, which
// state the by-session read's rule in the browser. The server's clock decides a snooze at each
// read, so a snooze that ends moves the count at the next read; the answer carries no field for
// the moment it ends.

// inboxCountRow is one ask GET /api/v1/inbox lists, as far as the count rules read it: its id, its
// author, its issue's key (nil on a project document's ask), whose turn it is (waiting_on), the
// person it waits on (waiting_on_person, empty where the read reaches none) and the caller's snooze
// of it (snoozed_until, nil where they hold none). Its JSON names are the Inbox row's own, so the
// shared table's asks decode into it.
type inboxCountRow struct {
	ID              string            `json:"id"`
	Author          inboxCountsAuthor `json:"author"`
	IssueKey        *string           `json:"issue_key"`
	WaitingOn       string            `json:"waiting_on"`
	WaitingOnPerson string            `json:"waiting_on_person"`
	SnoozedUntil    *time.Time        `json:"snoozed_until"`
}

// inboxCountsAuthor is who wrote an ask, as far as the count rules read it: a session or a person,
// and its id.
type inboxCountsAuthor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// waitsOn is the web app's waitingOnYou (features/inbox/BlockedOnYou.tsx) for one ask: its turn is
// a person's, viewer has not snoozed it past now (isSnoozed counts a snooze only while its moment is
// after now), and the person it waits on is viewer. Nobody is waited on by an ask that names no
// person.
func (ask inboxCountRow) waitsOn(viewer string, now time.Time) bool {
	return ask.WaitingOn == "human" && (ask.SnoozedUntil == nil || !ask.SnoozedUntil.After(now)) &&
		viewer != "" && ask.WaitingOnPerson == viewer
}

// asksWaitingOn is the number of rows waiting on viewer at now, waitingOnYou(asks, viewer).length.
func asksWaitingOn(rows []inboxCountRow, viewer string, now time.Time) int {
	count := 0
	for _, ask := range rows {
		if ask.waitsOn(viewer, now) {
			count++
		}
	}
	return count
}

// sessionAskCount is one session's entry of GET /me/asks/by-session.
type sessionAskCount struct {
	SessionID string `json:"session_id"`
	// WaitingOnYou is the session's asks waiting on the caller (asksWaitingOn's rule).
	WaitingOnYou int `json:"waiting_on_you"`
	// WaitingOnAgent is the session's asks whose turn is the agent's, whoever they wait on and
	// whatever the caller snoozed.
	WaitingOnAgent int `json:"waiting_on_agent"`
	// IssueKeys are the distinct keys of the issues of the session's asks, ascending; an ask on a
	// project document names none.
	IssueKeys []string `json:"issue_keys"`
}

// sessionAskCounts is one entry for each session that wrote at least one of rows, ordered by its
// id, at now: the rules whose browser-side statement is tallyBySession(waitingOnYou(asks, viewer)),
// tallyBySession(asks, ask => ask.waiting_on === "agent") and sessionIssueKeys(asks)
// (features/agents). An ask a person wrote is in no entry.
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

// inboxCountRowsStatement reads the asks GET /api/v1/inbox lists to the caller with no ?assignee=,
// through the fragments listInbox reads them with - the filter inboxListedAsks with its project
// clause ($1, the project key, or empty for every project), the joins askReadFrom, the turn rule
// waitingOnExpression, the person rule askedOfPersonExpression and the caller's snooze join ($2,
// their canonical login) - and selects only what the count rules read (inboxCountRow). Each count
// read runs it with a clause of its own appended, which keeps the asks its rule reads.
var inboxCountRowsStatement = `
		select a.id::text, coalesce(a.author->>'kind', ''), coalesce(a.author->>'id', ''), a.issue_key,
		       ` + waitingOnExpression + `, ` + askedOfPersonExpression + `, sn.snoozed_until
		` + askReadFrom + `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $2
		where ` + inboxListedAsks

var (
	// inboxCountRowsOfCaller keeps the asks whose person is the caller, the ?assignee=me clause of
	// listInbox: no other ask can wait on them.
	inboxCountRowsOfCaller = inboxCountRowsStatement + `
		  and ` + askedOfPersonExpression + ` = $2`
	// inboxCountRowsOfSessions keeps the asks a session wrote: no other ask is in a session's entry.
	inboxCountRowsOfSessions = inboxCountRowsStatement + `
		  and a.author->>'kind' = 'session'`
)

// readInboxCountRows is the one read of every count read: statement (inboxCountRowsOfCaller or
// inboxCountRowsOfSessions) over the asks GET /api/v1/inbox lists to the caller whose canonical
// login is login, of project alone where it is not empty.
func (s *server) readInboxCountRows(ctx context.Context, statement, project, login string) ([]inboxCountRow, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, statement, project, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var asks []inboxCountRow
	for rows.Next() {
		var ask inboxCountRow
		var person *string
		if err := rows.Scan(&ask.ID, &ask.Author.Kind, &ask.Author.ID, &ask.IssueKey, &ask.WaitingOn, &person, &ask.SnoozedUntil); err != nil {
			return nil, err
		}
		if person != nil {
			ask.WaitingOnPerson = *person
		}
		asks = append(asks, ask)
	}
	return asks, rows.Err()
}

// asksWaitingCount is the answer of GET /me/asks/waiting-count and of GET
// /projects/{key}/asks/waiting-count: the number alone.
type asksWaitingCount struct {
	Count int `json:"count"`
}

// sessionAskCountsRead is the answer of GET /me/asks/by-session.
type sessionAskCountsRead struct {
	Sessions []sessionAskCount `json:"sessions"`
}

// getAsksWaitingCount answers GET /me/asks/waiting-count: the asks of every project waiting on the
// caller.
func (s *server) getAsksWaitingCount(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.answerAsksWaitingCount(w, r, caller, "")
}

// getProjectAsksWaitingCount answers GET /projects/{key}/asks/waiting-count: the asks of one
// project waiting on the caller. It resolves the project as GET /api/v2/projects/{key}/issues does
// (listProjectIssuesV2): a key no project holds is 404 PROJECT_NOT_FOUND, and the rest is the
// read's own rows.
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

// answerAsksWaitingCount answers the asks of project, or of every project where it is empty,
// waiting on caller at the server's clock.
func (s *server) answerAsksWaitingCount(w http.ResponseWriter, r *http.Request, caller model.Actor, project string) {
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.readInboxCountRows(r.Context(), inboxCountRowsOfCaller, project, login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, asksWaitingCount{Count: asksWaitingOn(asks, login, s.clock().Now())})
}

// getSessionAskCounts answers GET /me/asks/by-session: each session's counts of the asks the
// Inbox lists to the caller, at the server's clock.
func (s *server) getSessionAskCounts(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	login := model.CanonicalLogin(caller.ID)
	asks, err := s.readInboxCountRows(r.Context(), inboxCountRowsOfSessions, "", login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, sessionAskCountsRead{Sessions: sessionAskCounts(asks, login, s.clock().Now())})
}
