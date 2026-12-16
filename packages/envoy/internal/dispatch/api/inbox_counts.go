package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Count reads share the Inbox's filters and count rules with the browser, so a page can read
// counts without transferring ask rows. testdata/inbox-counts.json checks both implementations
// against the same cases. Snoozes are evaluated against the server's clock on each read; an
// expired snooze changes the count at the next read, not through an expiry field in the answer.

// inboxCountRow contains only the fields the count rules need. Its JSON names match the Inbox's
// so the shared test cases decode into the same type.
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

// waitsOn must agree with the browser's waitingOnYou rule, including the exclusive snooze bound
// and the requirement that the ask reach a person.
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

// sessionAskCounts includes every session that wrote a listed ask, even when both counts are zero.
// Person-authored asks are excluded. Counts and issue keys must agree with the browser's
// tallyBySession and sessionIssueKeys rules.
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

// inboxCountRowsStatement shares the Inbox's filters, joins and turn/person expressions so the
// counts cannot drift from the listed asks. $1 is the project key, or empty for all projects;
// $2 is the caller's canonical login for the snooze join.
var inboxCountRowsStatement = `
		select coalesce(a.author->>'kind', ''), coalesce(a.author->>'id', ''), a.issue_key,
		       ` + waitingOnExpression + `, ` + askedOfPersonExpression + `, sn.snoozed_until
		` + askReadFrom + `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $2
		where ` + inboxListedAsks

var (
	// inboxCountRowsOfCaller keeps the asks whose person is the caller, the ?assignee=me clause of
	// listInbox: no other ask can wait on them.
	inboxCountRowsOfCaller = inboxCountRowsStatement + `
		  and ` + askedOfPersonExpression + ` = $2`
	inboxCountRowsOfSessions = inboxCountRowsStatement + `
		  and a.author->>'kind' = 'session'`
	// inboxCountRowsOfCallerSeen and inboxCountRowsOfSessionsSeen are the two held to the viewer $3
	// binds, as the Inbox holds a caller that does not see every row (inboxAskSeenBy), so they
	// count the asks that read lists.
	inboxCountRowsOfCallerSeen = inboxCountRowsOfCaller + `
		  and ` + inboxAskSeenBy("$3")
	inboxCountRowsOfSessionsSeen = inboxCountRowsOfSessions + `
		  and ` + inboxAskSeenBy("$3")
)

// readInboxCountRows accepts a count-specific statement over the shared Inbox projection, with the
// arguments it binds: the project ($1, empty for every project), the caller's canonical login ($2)
// and, for a statement held to a viewer, that viewer ($3).
func (s *server) readInboxCountRows(ctx context.Context, statement string, args ...any) ([]inboxCountRow, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var asks []inboxCountRow
	for rows.Next() {
		var ask inboxCountRow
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

// Unknown projects must return PROJECT_NOT_FOUND, not a zero count.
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
	statement, args, err := s.inboxCountStatement(r, inboxCountRowsOfCaller, inboxCountRowsOfCallerSeen, project, login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks, err := s.readInboxCountRows(r.Context(), statement, args...)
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
	statement, args, err := s.inboxCountStatement(r, inboxCountRowsOfSessions, inboxCountRowsOfSessionsSeen, "", login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks, err := s.readInboxCountRows(r.Context(), statement, args...)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, sessionAskCountsRead{Sessions: sessionAskCounts(asks, login, s.clock().Now())})
}

// inboxCountStatement is the count statement r's read binds and its arguments: statement, or seen,
// its form held to a viewer, where r's caller does not see every row (heldViewer).
func (s *server) inboxCountStatement(r *http.Request, statement, seen, project, login string) (string, []any, error) {
	viewer, held, err := s.heldViewer(r)
	if err != nil || !held {
		return statement, []any{project, login}, err
	}
	return seen, []any{project, login, access.VisibilityArgument(viewer)}, nil
}
