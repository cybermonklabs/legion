package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/inbox", Auth: authAny, Versions: onlyV2,
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the read answers the ask " +
			"entries open at the cut, by the rule GET /api/v1/inbox applies at a cut, and the ask counts at the cut. It " +
			"answers no thread entry and no agent conversation: user_threads and the agent marks keep no history."},
		Description: "The caller's whole Inbox (the person scope) in one read: each open ask that waits on them, with " +
			"its thread, as GET /api/v1/inbox answers it (kind ask); each thread they take part in and each " +
			"conversation of theirs with an agent, as GET /api/v2/me/threads answers it (kind thread); and the counts " +
			"of the Inbox number, which are the caller's whole Inbox whatever the query narrows: asks_waiting (the asks " +
			"waiting on them whose turn it is and that they have not snoozed past now), threads_unread (agent " +
			"conversations included), needs_you (their sum) and by_type. state is inbox (the default), every thread in " +
			"the Inbox, or unread; it narrows the thread entries and keeps every ask entry. waiting_on decides whose " +
			"asks: me (the default), one person's email (400 ASSIGNEE_NOT_ALLOWED where nobody signed in with it), or " +
			"anyone. type keeps the entries of the types it names (question, decision, approval, thread), project the " +
			"entries of the projects it names, and issue=<key> or artifact=<document id> one owner's entries, an " +
			"agent conversation then in no answer; both are 400 INVALID_QUERY. With no limit the answer holds every " +
			"entry; limit 1 to 200 with offset pages them, and limit 0 answers the counts and total alone. Each entry " +
			"names its kind, its type (an ask's thread keeps the ask's type, every other thread is thread), at (the " +
			"time it is ordered by), and priority_rank, the highest-ranked live priority its issue advances, own or " +
			"inherited, or null. Entries are newest first by at, ids breaking ties; total counts the entries the " +
			"query keeps. Dispatch-As-Of gives the time of the answer.",
		Handler:  s.listMyInboxV2,
		Resource: "inbox", Kind: kindLog,
		Query:    meInboxQuery{},
		List:     listBounds{Default: maxInboxPage, Max: maxInboxPage, Counts: true},
		Shape: routeShape{
			Status: http.StatusOK, Response: meInbox{},
		},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		Refusals:    listRefusals(assigneeNotSignedInRefusal),
	}
})

// maxInboxPage is the most entries a page of GET /api/v2/me/inbox names; a request that names no
// limit is answered with every entry (listMyInboxV2).
const maxInboxPage = 200
