package issues

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

// IssueTreeQuery selects one page of an issue's tree: a branch or a kind of row, the page after a
// cursor, the comments before a time, and the plan or the conversation view.
type IssueTreeQuery struct {
	Branch         string `query:"branch"`
	Kind           string `query:"kind" enum:"issue"`
	Cursor         string `query:"cursor"`
	CommentsBefore string `query:"comments_before"`
	View           string `query:"view" enum:"plan,conversation"`
}

// Values encodes each parameter that is set.
func (q IssueTreeQuery) Values() url.Values {
	values := make(url.Values)
	for _, parameter := range []struct{ name, value string }{
		{"branch", q.Branch}, {"kind", q.Kind}, {"cursor", q.Cursor}, {"comments_before", q.CommentsBefore}, {"view", q.View},
	} {
		if parameter.value != "" {
			values.Set(parameter.name, parameter.value)
		}
	}
	return values
}

// IssueTreeRead is the answer of GET /api/v2/issues/{key}/tree: one page of the issue's rows, with
// the cursor of the next page, null on the last. A member whose shape the client does not read
// keeps its JSON as Dispatch wrote it.
type IssueTreeRead struct {
	Issue          string          `json:"issue"`
	View           string          `json:"view,omitempty"`
	Converted      bool            `json:"converted"`
	Documents      json.RawMessage `json:"documents,omitempty"`
	Nodes          []IssueTreeNode `json:"nodes"`
	DocumentNodes  json.RawMessage `json:"document_nodes,omitempty"`
	Tuples         json.RawMessage `json:"tuples,omitempty"`
	Cursor         *string         `json:"cursor"`
	Remaining      *int            `json:"remaining"`
	CommentsBefore *string         `json:"comments_before"`
	MayWrite       *bool           `json:"may_write,omitempty"`
	MaySettle      *bool           `json:"may_settle,omitempty"`
	IndexOwed      json.RawMessage `json:"index_owed,omitempty"`
}

// IssueTreeNode is one row of an issue's tree, with each member Dispatch writes for it. A member
// whose shape the client does not read keeps its JSON as Dispatch wrote it.
type IssueTreeNode struct {
	ChildCount        int               `json:"child_count"`
	ChildrenCursor    *string           `json:"children_cursor,omitempty"`
	Child             json.RawMessage   `json:"child,omitempty"`
	Kind              string            `json:"kind"`
	ID                string            `json:"id"`
	BlockID           string            `json:"block_id,omitempty"`
	Supertag          string            `json:"supertag"`
	Role              string            `json:"role"`
	Parent            *IssueTreeParent  `json:"parent"`
	RepliesToBlock    json.RawMessage   `json:"replies_to_block,omitempty"`
	Rank              *string           `json:"rank"`
	Author            []Actor           `json:"author"`
	State             string            `json:"state"`
	Visibility        string            `json:"visibility"`
	MadeAt            *time.Time        `json:"made_at"`
	PlacementSeq      *int64            `json:"placement_seq,omitempty"`
	EditedAt          *time.Time        `json:"edited_at,omitempty"`
	DeletedAt         *time.Time        `json:"deleted_at,omitempty"`
	DeletedBy         *Actor            `json:"deleted_by,omitempty"`
	RejectedAt        *time.Time        `json:"rejected_at,omitempty"`
	RejectedBy        *Actor            `json:"rejected_by,omitempty"`
	WithdrawnAt       *time.Time        `json:"withdrawn_at,omitempty"`
	WithdrawnBy       *Actor            `json:"withdrawn_by,omitempty"`
	Attributes        map[string]string `json:"attributes"`
	AttributeTrees    json.RawMessage   `json:"attribute_trees,omitempty"`
	Text              string            `json:"text"`
	TextTree          json.RawMessage   `json:"text_tree,omitempty"`
	Document          json.RawMessage   `json:"document,omitempty"`
	Issue             string            `json:"issue,omitempty"`
	PlanPosition      *int              `json:"plan_position,omitempty"`
	PlanStart         *int              `json:"plan_start,omitempty"`
	PlanDone          *int              `json:"plan_done,omitempty"`
	PlanCycle         []string          `json:"plan_cycle,omitempty"`
	Converted         *bool             `json:"converted,omitempty"`
	Documents         json.RawMessage   `json:"documents,omitempty"`
	Answer            json.RawMessage   `json:"answer,omitempty"`
	Resolution        json.RawMessage   `json:"resolution,omitempty"`
	Revision          string            `json:"revision,omitempty"`
	WordsRevision     string            `json:"words_revision,omitempty"`
	Serves            []string          `json:"serves,omitempty"`
	InformedBy        []string          `json:"informed_by,omitempty"`
	On                json.RawMessage   `json:"on,omitempty"`
	Under             string            `json:"under,omitempty"`
	RespondsTo        string            `json:"responds_to,omitempty"`
	FailedDeliveries  json.RawMessage   `json:"failed_deliveries,omitempty"`
	Supersession      json.RawMessage   `json:"supersession,omitempty"`
	Superseded        json.RawMessage   `json:"superseded,omitempty"`
	SupersededAnswers json.RawMessage   `json:"superseded_answers,omitempty"`
}

// IssueTreeParent names the row that a row of an issue's tree stands under.
type IssueTreeParent struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Supertag  string `json:"supertag"`
	FirstLine string `json:"first_line"`
}

// IssueReferencesV2Query selects one page of the references of an issue, by relation.
type IssueReferencesV2Query struct {
	dispatchwire.PageQuery `dispatch:"private"`
	Relation               []string `query:"relation,comma" enum:"members,links,linked_from,mentions_out,mentions_in"`
}

// Values encodes the page and the relations, each where it is set.
func (q IssueReferencesV2Query) Values() url.Values {
	values := q.PageQuery.Values()
	if len(q.Relation) != 0 {
		values.Set("relation", strings.Join(q.Relation, ","))
	}
	return values
}

// IssueFieldPresence holds the members of an issue's read that a Dispatch server of an older
// release leaves out, each as the JSON the answer gives it, or nil where the answer has no such
// member.
type IssueFieldPresence struct {
	ResolvedPriority json.RawMessage `json:"resolved_priority"`
	Advances         json.RawMessage `json:"advances"`
	ResolvedRepo     json.RawMessage `json:"resolved_repo"`
	DueDate          json.RawMessage `json:"due_date"`
}
