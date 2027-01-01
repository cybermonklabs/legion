package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// IssueListAtACutText says what the /api/v2 issue lists answer at a past time and what they refuse there.
const IssueListAtACutText = "At a cut the route lists the issues that existed then, each as it stood then, and the filters, the order " +
	"and total read the same state. ref= follows the links of that time. Each page is a read of its own: send " +
	"the same as_of with every offset, and the pages are parts of one list whatever was written between them. An " +
	"issue made after the cut is in no page. What the reader may read is what they may read now, at every " +
	"cut. A project made after the cut lists nothing. last_event_id " +
	"is absent, since it is the cursor of changed_after, which reads the present alone. Each of these is 400 " +
	"AS_OF_NOT_SERVED at a cut, and the refusal names it: route_status, claim=takeable, pinned, unread, " +
	"changed_after, continuation, page_token, include=steps, include=billing_owner_email, q, open_asks, roots, " +
	"claim=unclaimed and ancestor."

// IssueListAbsentFields are the members of a row that an /api/v2 issue list leaves out at a past time.
func IssueListAbsentFields() []asof.AbsentField {
	return append(asof.StillRequiring(requiredByBoardRow, asof.IssueListingFields("/items/*"),
		"/items/*/route_status", "/items/*/route_holder", "/items/*/route_status_reason",
		"/items/*/components/ids", "/items/*/components/unknown",
	), asof.AbsentField{Pointer: "/items/*/last_event_id", Reason: asof.ReasonPresentCursor})
}

const requiredByBoardRow = "The web app reads each issue of a list as a row of its Board, whose type requires this member, and asks for no past time."

const (
	IssueListV2ChainAtCut = "subjects_chain"
)

// IssueListRowColumns are the columns of an issue's row that a list reads for each issue of its page.
const IssueListRowColumns = `i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       i.repo, i.due_date, i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
		       i.claimed_by, i.claimed_at, i.tasks_done, i.tasks_total, i.closed_at`
