package access

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// hiddenSessionPairs are what a session's rows of session_projects say about the projects the
// viewer bound at $2 sees, folded over the rows the statement's left join brings: whether the
// session has a pair at all (a session that has acted in a project), whether one of its pairs names
// a project the viewer sees, whether one names a project it does not, and whether one of those is
// private. session_projects has no unique key - two transactions can record the same pair - so each
// is read with bool_or and never counted, and a session with no row answers each false.
var hiddenSessionPairs = struct{ any, seen, unseen, unseenPrivate string }{
	any:    `coalesce(bool_or(acted.session_id is not null), false)`,
	seen:   `coalesce(bool_or(seen.key is not null), false)`,
	unseen: `coalesce(bool_or(acted.session_id is not null and seen.key is null), false)`,
	unseenPrivate: `coalesce(bool_or(acted.session_id is not null and seen.key is null and exists (
		select from public.projects hidden where hidden.key = acted.project_key and hidden.visibility = 'private')), false)`,
}

// hiddenSessionListener is the projects the listener record names for the session named.id, the
// projection of the stored listener answer that SessionClause reads (route_roster_session_projects,
// read through its primary key), and null for a session it does not hold.
const hiddenSessionListener = `(select listener.projects from public.route_roster_session_projects listener where listener.id = true) -> named.id`

// HiddenSessionsStatement answers which of the sessions $1, each by its id, the viewer bound at $2
// does not see: each session SessionClause fails, for a whole list at once. It is the same rule,
// written over a list rather than a row.
//
// SessionClause calls session_clause_visible once per session, and each call plans and runs its own
// reads of the pairs, the marker and the listener record: 600 sessions, which one page of the event
// log names, cost 6.9 ms of the 8.07 ms a held page took. This reads each session's pairs through
// one range of session_projects_pair, folds them by session in one grouping
// (hiddenSessionPairs), and reads the marker and the listener record once for the statement.
//
// Each project of a pair is matched against the viewer's own projects through the join of
// jsonb_array_elements_text, which hashes them once, rather than `?` per pair, which searches the
// whole list again for every pair.
//
// TestHiddenSessionsAreWhatSessionClauseFails holds its answers equal to SessionClause's for every
// session of the access seed and every shape of viewer, with the fill finished and unfinished and
// with and without a listener record, under a custom plan and a generic one; the api package's
// TestTheNamePassHidesTheSessionsSessionClauseFails holds the name pass that sends it equal on the
// sight fixture.
var HiddenSessionsStatement = fragment("HiddenSessionsStatement", fmt.Sprintf(`select named.id
	from unnest($1::text[]) as named (id)
	left join public.session_projects acted on acted.session_id = named.id
	left join jsonb_array_elements_text($2::jsonb->'sees') as seen (key) on seen.key = acted.project_key
	group by named.id
	having not coalesce(%[1]s or named.id = $2::jsonb->>'session' or (%[2]s and not %[3]s) or case
		when %[3]s and not exists (select from public.session_projects_filled) then false
		when %[2]s then not %[6]s and (%[4]s or coalesce((%[8]s) <@ ($2::jsonb->'sees'), false))
		when %[5]s then not %[3]s or not %[7]s
		when %[3]s and not %[4]s then
			coalesce((%[8]s) <> '[]'::jsonb and (%[8]s) <@ ($2::jsonb->'sees'), false)
		else false
	end, false)`,
	ViewerFlag("$2", "all"), ViewerFlag("$2", "open"), ViewerFlag("$2", "private"),
	hiddenSessionPairs.any, hiddenSessionPairs.seen, hiddenSessionPairs.unseen, hiddenSessionPairs.unseenPrivate,
	hiddenSessionListener))

// HiddenSessions is the statement that answers, as HiddenSessionsStatement does, which of the
// sessions $1 viewer, bound at $2, does not see, written for viewer's kind; ok is false where
// SessionClause passes every session to viewer, so nothing need be read: the server's viewer, and
// an open viewer of a deployment that holds no private project.
//
// A statement that tests the visibility argument's flags for each session reads them out of the
// jsonb once per session under a generic plan; the open viewer's statement holds no flag.
func HiddenSessions(viewer model.Viewer) (statement string, ok bool) {
	switch {
	case viewer.All || (viewer.Open && !viewer.AnyPrivate):
		return "", false
	case viewer.Open:
		return hiddenSessionsOfOpenViewer, true
	}
	return HiddenSessionsStatement, true
}

// hiddenSessionsOfOpenViewer is SessionClause's rule for an open viewer of a deployment that holds
// a private project, over the list $1: a session that is not the viewer's own is hidden until the
// fill has written its marker, then when it has a pair in a project the viewer does not see, or no
// pair at all and no listener record naming only projects the viewer sees.
//
// The named sessions' pairs are read once, in one range of session_projects_session_c (migration
// 20261216121238) over the ids the list names, and folded by session (`bool_or`, since
// session_projects has no unique key), so the statement reads no pair of a session the list does
// not name and probes no index once per session. Reading them twice, once for an unseen pair and
// once for any pair, cost that range twice: 2.355 ms against 0.593 for one at the seventh
// execution of a page naming 600 placed sessions.
//
// The range compares the ids in byte order (`collate "C"`), the index's, which costs less per
// comparison than the database's collation: over 600 ids, 0.22 ms against 0.34 through
// session_projects_pair. The database's collation is deterministic, so both hold the same ids
// equal. The caller sends the ids sorted in byte order (api's sortedNames), the order the index is
// walked in: in the order a page names them, 600 ids cost 1.115 ms against 0.338 sorted.
//
// The list is read as a value Postgres reads once (`(select $1::text[])`), so a fresh plan does not
// price each of its ids against the column's statistics: with the ids as constants, planning the
// statement for 600 of them took 0.86 ms of its 1.27 at a page's first execution, the cell over its
// bound. The planner then counts the list the same for any list, and
// TestHiddenSessionsOfAnOpenViewerReadTheCIndexAlone holds the statement to reading
// session_projects_session_c alone under a custom plan and a generic one.
var hiddenSessionsOfOpenViewer = fragment("HiddenSessions, an open viewer", fmt.Sprintf(`select named.id
	from unnest($1::text[]) as named (id)
	left join (
		select acted.session_id, bool_or(not (($2::jsonb->'sees') ? acted.project_key)) as unseen
		from public.session_projects acted where (acted.session_id collate "C") = any((select $1::text[])::text[])
		group by acted.session_id) pairs on pairs.session_id = named.id
	where named.id is distinct from $2::jsonb->>'session' and (not exists (select from public.session_projects_filled)
		or coalesce(pairs.unseen, not coalesce((%s) <@ ($2::jsonb->'sees'), false)))`, hiddenSessionListener))
