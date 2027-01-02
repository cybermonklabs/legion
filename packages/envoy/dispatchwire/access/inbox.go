package access

import (
	"encoding/json"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire"
)

// InboxQuery selects what GET /api/v2/me/inbox answers: State is inbox or unread and narrows
// the thread entries, and AsOf reads the Inbox as it stood at a past time.
type InboxQuery struct {
	dispatchwire.AsOfQuery
	State string `query:"state"`
}

// Values encodes the query, and leaves out each member that is empty.
func (q InboxQuery) Values() url.Values {
	values := url.Values{}
	if q.State != "" {
		values.Set("state", q.State)
	}
	if q.AsOf != "" {
		values.Set("as_of", q.AsOf)
	}
	return values
}

// InboxV2 is the answer to GET /api/v2/me/inbox: its entries, the counts of the Inbox number and
// how many entries the query keeps. Items is []InboxEntry for a reader of the entries, or
// json.RawMessage for a reader that passes the entries on as Dispatch sent them. At a cut the
// answer holds no counts and no total.
type InboxV2[Items any] struct {
	Items  Items           `json:"items"`
	Counts json.RawMessage `json:"counts"`
	Total  json.RawMessage `json:"total"`
}

// InboxEntry is one entry of the Inbox: an ask that waits on the caller (kind ask) or a thread
// the caller takes part in (kind thread). Actor is the type of the actors it names.
type InboxEntry[Actor any] struct {
	Kind   string              `json:"kind"`
	Ask    *InboxAsk           `json:"ask"`
	Thread *InboxThread[Actor] `json:"thread"`
}

// InboxAsk is the part of an ask entry that names the ask, its owner, whom it waits on and its
// priority. ResolvedPriority is kept as Dispatch sent it, so a reader tells an absent member,
// which an older Dispatch leaves out, from null. SnoozedUntil is an RFC 3339 time.
type InboxAsk struct {
	ID               string          `json:"id"`
	Kind             string          `json:"kind"`
	Question         *string         `json:"question"`
	Issue            *InboxIssue     `json:"issue"`
	IssueKey         *string         `json:"issue_key"`
	Document         *InboxDocument  `json:"document"`
	WaitingOn        *string         `json:"waiting_on"`
	SnoozedUntil     *string         `json:"snoozed_until"`
	Priority         *int64          `json:"priority"`
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
	PriorityFrom     *string         `json:"priority_from"`
}

// InboxIssue names the issue that an Inbox entry belongs to.
type InboxIssue struct {
	Key string `json:"key"`
}

// InboxDocument names the project document that an Inbox entry belongs to.
type InboxDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
}

// InboxThread is the part of a thread entry that names the thread, its owner, its subject and
// its newest reply. EditedAt and DeletedAt are RFC 3339 times, kept as Dispatch sent them.
type InboxThread[Actor any] struct {
	Kind      string            `json:"kind"`
	ThreadID  string            `json:"thread_id"`
	Subject   string            `json:"subject"`
	EditedAt  *string           `json:"edited_at"`
	DeletedAt *string           `json:"deleted_at"`
	DeletedBy *Actor            `json:"deleted_by"`
	Issue     *InboxIssue       `json:"issue"`
	Document  *InboxDocument    `json:"document"`
	Session   *InboxSession     `json:"session"`
	Reply     InboxReply[Actor] `json:"reply"`
	Ref       string            `json:"ref"`
}

// InboxSession names the agent session of a conversation entry.
type InboxSession struct {
	Name string `json:"name"`
}

// InboxReply is the newest reply of an Inbox thread: its author and when it was written, an
// RFC 3339 time kept as Dispatch sent it.
type InboxReply[Actor any] struct {
	Author    Actor  `json:"author"`
	CreatedAt string `json:"created_at"`
}
