package posts

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// Anchor is the document text that an ask or a comment marks, at the named version of its document.
type Anchor struct {
	ArtifactID string  `json:"artifact_id"`
	BlockID    *string `json:"block_id"`
	MarkID     string  `json:"mark_id"`
	Version    int     `json:"version"`
	Quote      string  `json:"quote"`
	Orphaned   bool    `json:"orphaned"`
}

// AskAnswer is the answer a person gave an ask: the options selected and the text, with who answered
// and when. A member whose shape the client does not read keeps its JSON as Dispatch wrote it.
type AskAnswer struct {
	ID            string          `json:"id,omitempty"`
	User          string          `json:"user"`
	Selected      []string        `json:"selected"`
	Text          *string         `json:"text"`
	At            time.Time       `json:"at"`
	Act           json.RawMessage `json:"act,omitempty"`
	TextTree      json.RawMessage `json:"text_tree,omitempty"`
	SelectedTrees json.RawMessage `json:"selected_trees,omitempty"`
}

// Ask is one ask as a read of it answers, with each member Dispatch writes for it. A member whose
// shape the client does not read keeps its JSON as Dispatch wrote it.
type Ask struct {
	ID                string          `json:"id"`
	IssueKey          *string         `json:"issue_key"`
	ArtifactID        *string         `json:"artifact_id"`
	BlockID           *string         `json:"block_id"`
	AnchorArtifact    json.RawMessage `json:"anchor_artifact,omitempty"`
	BlockArtifact     json.RawMessage `json:"block_artifact,omitempty"`
	Author            issues.Actor    `json:"author"`
	Kind              string          `json:"kind"`
	Question          string          `json:"question"`
	QuestionTree      json.RawMessage `json:"question_tree,omitempty"`
	Options           json.RawMessage `json:"options,omitempty"`
	Multiple          bool            `json:"multiple"`
	Urgency           string          `json:"urgency"`
	Anchor            *Anchor         `json:"anchor"`
	AnchorBlock       json.RawMessage `json:"anchor_block,omitempty"`
	AnchorBlockError  string          `json:"anchor_block_error,omitempty"`
	State             string          `json:"state"`
	Answer            *AskAnswer      `json:"answer"`
	Resolution        json.RawMessage `json:"resolution,omitempty"`
	OpenedEventID     *int64          `json:"opened_event_id,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	ReferencedByCount *int            `json:"referenced_by_count,omitempty"`
	Revision          int             `json:"revision,omitempty"`
	EditedAt          *string         `json:"edited_at"`
	Approval          json.RawMessage `json:"approval,omitempty"`
	ApprovalArtifact  json.RawMessage `json:"approval_artifact,omitempty"`
	AskedOf           *string         `json:"asked_of"`
	AskedOfBy         *string         `json:"asked_of_by"`
	AskedOfAt         *time.Time      `json:"asked_of_at"`
	WaitingOn         string          `json:"waiting_on,omitempty"`
	WaitingOnPerson   string          `json:"waiting_on_person,omitempty"`
	Rewrite           json.RawMessage `json:"rewrite,omitempty"`
	QuestionDocument  json.RawMessage `json:"question_document,omitempty"`
}

// AskV2 is one ask as GET /api/v2/asks/{id} and the lists of asks answer it: the ask, where it
// stands and, where the read includes them, its thread and the caller's mark.
type AskV2 struct {
	Ask
	People          []string        `json:"people,omitempty"`
	Ref             string          `json:"ref"`
	Issue           json.RawMessage `json:"issue,omitempty"`
	Document        json.RawMessage `json:"document,omitempty"`
	Priority        *int            `json:"priority"`
	LastReply       json.RawMessage `json:"last_reply,omitempty"`
	QuestionBlockID string          `json:"question_block_id,omitempty"`
	ScopeArtifactID string          `json:"scope_artifact_id,omitempty"`
	Thread          *AskThread      `json:"thread,omitempty"`
	Mark            json.RawMessage `json:"mark,omitempty"`
}

// AskThread is what followed an ask: its replies, edits, answers and followers, and whom its
// issue's claim and route reach.
type AskThread struct {
	Replies           []Comment       `json:"replies"`
	Edits             json.RawMessage `json:"edits,omitempty"`
	Answers           json.RawMessage `json:"answers,omitempty"`
	Followers         json.RawMessage `json:"followers,omitempty"`
	Claimant          *string         `json:"claimant"`
	Route             *string         `json:"route"`
	RouteStatus       *string         `json:"route_status"`
	RouteHolder       *string         `json:"route_holder"`
	RouteStatusReason *string         `json:"route_status_reason"`
}

// AskRead is the answer of GET /api/v1/asks/{id}, which reads an ask at a past time: the ask and
// its thread as they stood then.
type AskRead struct {
	Ask Ask `json:"ask"`
	AskThread
}

// Comment is one comment as Dispatch answers it, with each member it writes for it. A member whose
// shape the client does not read keeps its JSON as Dispatch wrote it.
type Comment struct {
	ID               string          `json:"id"`
	IssueKey         *string         `json:"issue_key"`
	ArtifactID       *string         `json:"artifact_id"`
	DirectSessionID  *string         `json:"direct_session_id"`
	BroadcastID      *string         `json:"broadcast_id"`
	Author           issues.Actor    `json:"author"`
	Body             string          `json:"body"`
	BodyTree         json.RawMessage `json:"body_tree,omitempty"`
	Anchor           *Anchor         `json:"anchor"`
	AnchorBlock      json.RawMessage `json:"anchor_block,omitempty"`
	AnchorBlockError string          `json:"anchor_block_error,omitempty"`
	ReplyTo          *string         `json:"reply_to"`
	Answers          *string         `json:"answers"`
	AskID            *string         `json:"ask_id"`
	Turn             *string         `json:"turn"`
	Resolved         bool            `json:"resolved"`
	ResolvedBy       *issues.Actor   `json:"resolved_by"`
	ResolvedAt       *string         `json:"resolved_at"`
	EditedAt         *string         `json:"edited_at"`
	DeletedAt        *time.Time      `json:"deleted_at"`
	DeletedBy        *issues.Actor   `json:"deleted_by"`
	Suggestion       json.RawMessage `json:"suggestion,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	Mentions         json.RawMessage `json:"mentions,omitempty"`
	Deliveries       json.RawMessage `json:"deliveries,omitempty"`
	ReplyBlock       json.RawMessage `json:"reply_block,omitempty"`
	Moved            bool            `json:"moved,omitempty"`
	Note             bool            `json:"note,omitempty"`
	AddressedTo      string          `json:"addressed_to,omitempty"`
	QuestionDocument json.RawMessage `json:"question_document,omitempty"`
}

// CommentReadV2 is the answer of GET /api/v2/comments/{id}: the comment's own members, the replies
// below it, oldest first, and, where the read includes them, its blocks and the decision on its
// suggestion.
type CommentReadV2 struct {
	Comment
	Replies            []Comment       `json:"replies"`
	Blocks             json.RawMessage `json:"blocks,omitempty"`
	SuggestionDecision json.RawMessage `json:"suggestion_decision,omitempty"`
}

// CommentRead is the answer of GET /api/v1/comments/{id}, which reads a comment at a past time: the
// comment and its thread as they stood then.
type CommentRead struct {
	Comment         Comment   `json:"comment"`
	Replies         []Comment `json:"replies"`
	ReplacedSession string    `json:"replaced_session,omitempty"`
}

// CommentReadQuery selects the past time of GET /api/v1/comments/{id}, and for a session's
// confirmed role handover the delivery whose handover it reads.
type CommentReadQuery struct {
	AsOf            string `query:"as_of"`
	DeliverySession string `query:"delivery_session"`
	DeliveryTarget  string `query:"delivery_target"`
	DeliveryAttempt int    `query:"delivery_attempt"`
}

// Values encodes each parameter that is set.
func (q CommentReadQuery) Values() url.Values {
	values := dispatchwire.AsOfQuery{AsOf: q.AsOf}.Values()
	if q.DeliverySession != "" {
		values.Set("delivery_session", q.DeliverySession)
	}
	if q.DeliveryTarget != "" {
		values.Set("delivery_target", q.DeliveryTarget)
	}
	if q.DeliveryAttempt != 0 {
		values.Set("delivery_attempt", strconv.Itoa(q.DeliveryAttempt))
	}
	return values
}

// Message is one message as Dispatch answers it, with each member it writes for it. A member whose
// shape the client does not read keeps its JSON as Dispatch wrote it.
type Message struct {
	ID               string          `json:"id"`
	IssueKey         *string         `json:"issue_key"`
	BroadcastID      *string         `json:"broadcast_id"`
	Author           issues.Actor    `json:"author"`
	Target           *string         `json:"target"`
	Body             string          `json:"body"`
	BodyTree         json.RawMessage `json:"body_tree,omitempty"`
	InReplyTo        *string         `json:"in_reply_to"`
	EditedAt         *string         `json:"edited_at"`
	DeletedAt        *time.Time      `json:"deleted_at"`
	DeletedBy        *issues.Actor   `json:"deleted_by"`
	CreatedAt        time.Time       `json:"created_at"`
	Deliveries       json.RawMessage `json:"deliveries,omitempty"`
	ReplyBlock       json.RawMessage `json:"reply_block,omitempty"`
	QuestionDocument json.RawMessage `json:"question_document,omitempty"`
}

// MessageReadV2 is the answer of GET /api/v2/messages/{id}: the root of the message's conversation
// with its own members, the messages replying to it, oldest first, and, where the read includes
// them, the blocks of the message the id names.
type MessageReadV2 struct {
	Message
	Replies []Message       `json:"replies"`
	Blocks  json.RawMessage `json:"blocks,omitempty"`
}

// MessageRead is the answer of GET /api/v1/messages/{id}, which reads a message's conversation at
// a past time: its root and replies as they stood then.
type MessageRead struct {
	Message         Message   `json:"message"`
	Replies         []Message `json:"replies"`
	ReplacedSession string    `json:"replaced_session,omitempty"`
}

// Correction is one body that an edit or a delete of a comment or a message replaced, with who
// replaced it and when.
type Correction struct {
	ID       int64           `json:"id"`
	Body     string          `json:"body"`
	BodyTree json.RawMessage `json:"body_tree,omitempty"`
	EditedBy issues.Actor    `json:"edited_by"`
	EditedAt time.Time       `json:"edited_at"`
}

// Corrections is the answer of GET /api/v2/comments/{id}/corrections and GET
// /api/v2/messages/{id}/corrections: one page of the corrections, beside the post's own delete
// mark, null on a post that stands.
type Corrections struct {
	DeletedAt *time.Time    `json:"deleted_at"`
	DeletedBy *issues.Actor `json:"deleted_by"`
	dispatchwire.Page[Correction]
}

// IssueAsksV2Query selects one page of the asks of an issue or of a document: those in one state,
// or all of them, and what each holds beside it.
type IssueAsksV2Query struct {
	dispatchwire.PageQuery
	State   string   `query:"state" closedset:"all_or_ask_state" default:"all"`
	Include []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
}

// Values encodes the page, the state and what each ask holds, each where it is set.
func (q IssueAsksV2Query) Values() url.Values {
	values := q.PageQuery.Values()
	if q.State != "" {
		values.Set("state", q.State)
	}
	if len(q.Include) != 0 {
		values.Set("include", strings.Join(q.Include, ","))
	}
	return values
}

// IssueCommentsV2Query selects one page of the comments of an issue, or of one of its documents.
type IssueCommentsV2Query struct {
	dispatchwire.PageQuery `dispatch:"private"`
	Artifact               string `query:"artifact"`
}

// Values encodes the page and the document, each where it is set.
func (q IssueCommentsV2Query) Values() url.Values {
	values := q.PageQuery.Values()
	if q.Artifact != "" {
		values.Set("artifact", q.Artifact)
	}
	return values
}
