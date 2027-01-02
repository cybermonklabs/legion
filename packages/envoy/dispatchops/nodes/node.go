// Package nodes declares the operations on the nodes of the graph, and the form in which each of them
// answers a node.
package nodes

import (
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The kinds that POST /api/v2/nodes writes.
const (
	KindConstraint = "constraint"
	KindLens       = "lens"
	KindRisk       = "risk"
	KindFinding    = "finding"
)

// Node is one node of any kind. What only one kind has stands in the object with that kind's name, and
// every other such object is left out. A decision is a node of the kind ask or block with the object
// decision.
type Node struct {
	Kind       string                   `json:"kind"`
	ID         string                   `json:"id"`
	Address    string                   `json:"address" doc:"The node's dispatch:// address."`
	Title      string                   `json:"title" doc:"The first line of the node's text, or its name. It ends with … where it is cut."`
	TitleTree  displaymodel.DisplayTree `json:"title_tree,omitempty"`
	State      string                   `json:"state" enum:"live,gone,proposed,settled,overtaken" doc:"gone, too, for an address that names nothing."`
	Visibility string                   `json:"visibility,omitempty" enum:"project,author"`
	Author     *Author                  `json:"author" doc:"Who wrote the node, or null where its record names nobody."`
	CreatedAt  *time.Time               `json:"created_at"`
	IssueKey   *string                  `json:"issue_key" doc:"The key of the issue that the node stands under."`
	Document   *Document                `json:"document" doc:"The document that holds the node."`
	Href       string                   `json:"href" doc:"The page that the node opens at."`
	EditedAt   *time.Time               `json:"edited_at,omitempty"`
	DeletedAt  *time.Time               `json:"deleted_at,omitempty"`
	DeletedBy  *model.Actor             `json:"deleted_by,omitempty"`
	MadeBy     *model.Actor             `json:"made_by,omitempty" doc:"With include=made_by alone: who wrote the node, whole. Left out where its record names nobody, and on a node that is gone."`

	Ref       string   `json:"ref,omitempty" doc:"With ref alone: the address as the request sent it."`
	Ambiguous bool     `json:"ambiguous,omitempty" doc:"With ref alone: two nodes carry the short id that the address names."`
	Relations []string `json:"relations,omitempty" enum:"authored_by,delivered_to" doc:"With person alone: how the person is tied to the node."`

	QuestionDocument TextScope `json:"question_document,omitzero" doc:"With person alone, on a comment: the id of the document that an address such as #q1 in its text is of, or null where it is of none."`

	Constraint *Constraint `json:"constraint,omitempty"`
	Lens       *Lens       `json:"lens,omitempty"`
	Risk       *Risk       `json:"risk,omitempty"`
	Finding    *Finding    `json:"finding,omitempty"`
	Decision   *Decision   `json:"decision,omitempty"`
	Issue      *Issue      `json:"issue,omitempty"`
	Block      *Block      `json:"block,omitempty"`
	Ask        *Ask        `json:"ask,omitempty"`
}

// TextScope is the id of the document that the bare addresses of a text are of, null where they are of
// none, and left out where no read named it.
type TextScope struct{ model.TextScope }

// Schema states the JSON that the scope is written as.
func (TextScope) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Nullable: true}
}

// Author is the person or the agent session that wrote a node.
type Author struct {
	Kind string `json:"kind" enum:"person,session"`
	ID   string `json:"id"`
}

// Document is the document that holds a node, with the block that is the node where it is one.
type Document struct {
	ArtifactID string `json:"artifact_id"`
	Address    string `json:"address" doc:"The document's dispatch:// address."`
	Name       string `json:"name"`
	BlockID    string `json:"block_id,omitempty"`
}

// Constraint is a standard with its reference, or a measurement with its value and where it was taken.
type Constraint struct {
	Standard        *string                  `json:"standard"`
	StandardTree    displaymodel.DisplayTree `json:"standard_tree,omitempty"`
	Reference       *string                  `json:"reference"`
	ReferenceTree   displaymodel.DisplayTree `json:"reference_tree,omitempty"`
	Measurement     *string                  `json:"measurement"`
	MeasurementTree displaymodel.DisplayTree `json:"measurement_tree,omitempty"`
	Value           *string                  `json:"value"`
	ValueTree       displaymodel.DisplayTree `json:"value_tree,omitempty"`
	TakenWhere      *string                  `json:"taken_where"`
	TakenWhereTree  displaymodel.DisplayTree `json:"taken_where_tree,omitempty"`
}

// Lens is a lens with what it found.
type Lens struct {
	Kind        *LensKind                `json:"kind"`
	On          *string                  `json:"on" doc:"The address of the node that the lens stands on."`
	Verdict     *string                  `json:"verdict"`
	VerdictTree displaymodel.DisplayTree `json:"verdict_tree,omitempty"`
	TriggeredBy []string                 `json:"triggered_by" nullable:"false" doc:"The addresses of the lenses that led to this one."`
	Triggered   []string                 `json:"triggered" nullable:"false" doc:"The addresses of the lenses that this one led to."`
	Findings    []LensFinding            `json:"findings" nullable:"false"`
	Risks       []LensRisk               `json:"risks" nullable:"false"`
}

// LensKind is a kind of GET /api/v2/lens-kinds.
type LensKind struct {
	ID        string                   `json:"id"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
}

// LensFinding is a finding as its lens lists it.
type LensFinding struct {
	Address    string                   `json:"address"`
	Text       string                   `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Rank       int64                    `json:"rank"`
	State      string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string                   `json:"visibility" enum:"project,author"`
}

// LensRisk is a risk as its lens lists it.
type LensRisk struct {
	Address string `json:"address"`
	Risk
	State      string `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string `json:"visibility" enum:"project,author"`
}

// Risk is a failure that a pre-mortem named.
type Risk struct {
	Heading          string                   `json:"heading"`
	HeadingTree      displaymodel.DisplayTree `json:"heading_tree,omitempty"`
	EarlyWarning     string                   `json:"early_warning"`
	EarlyWarningTree displaymodel.DisplayTree `json:"early_warning_tree,omitempty"`
	Prevention       string                   `json:"prevention"`
	PreventionTree   displaymodel.DisplayTree `json:"prevention_tree,omitempty"`
	PreventedBy      []string                 `json:"prevented_by" nullable:"false" doc:"The addresses of the checks that cover the risk."`
	Lens             string                   `json:"lens" doc:"The address of the lens that the risk stands under."`
}

// Finding is one finding of a lens.
type Finding struct {
	Text     string                   `json:"text"`
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Rank     int64                    `json:"rank" doc:"Orders the findings of one lens: a later one has a higher rank."`
	Lens     string                   `json:"lens" doc:"The address of the lens that the finding stands under."`
}

// Decision is what an answered ask or a decision of a document decided.
type Decision struct {
	Kind       string                   `json:"kind" enum:"person,agent,declined"`
	Text       string                   `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	TextSHA256 string                   `json:"text_sha256"`

	Question      *string                             `json:"question"`
	Options       []displaymodel.AskOptionRead        `json:"options"`
	Urgency       *string                             `json:"urgency" closedset:"urgency"`
	Multiple      *bool                               `json:"multiple"`
	AnswerState   *string                             `json:"answer_state" closedset:"ask_state"`
	Answer        *string                             `json:"answer"`
	AnswerTree    displaymodel.DisplayTree            `json:"answer_tree,omitempty"`
	Selected      []string                            `json:"selected"`
	SelectedTrees []displaymodel.DisplayTree          `json:"selected_trees,omitempty"`
	AnsweredBy    *string                             `json:"answered_by"`
	AnsweredAt    *time.Time                          `json:"answered_at"`
	Resolution    *displaymodel.AskResolutionWithTree `json:"resolution"`
	Declined      bool                                `json:"declined"`
	DeclinedNote  *string                             `json:"declined_note"`

	Uncertainty       *string  `json:"uncertainty"`
	UncertaintyReason *string  `json:"uncertainty_reason"`
	DecidedBy         *Decider `json:"decided_by"`
	KeptBy            *string  `json:"kept_by"`
	KeptTextSum       *string  `json:"kept_text_sum"`

	Replaced       bool                        `json:"replaced"`
	Kept           *model.DecisionKeep         `json:"kept"`
	WaitingReview  bool                        `json:"waiting_review"`
	ChangedVersion int                         `json:"changed_version"`
	ChangedAt      *time.Time                  `json:"changed_at"`
	Shaped         []displaymodel.DecisionLink `json:"shaped"`
	FromAsk        []string                    `json:"from_ask"`
	Readings       []Reading                   `json:"readings"`

	QuestionDocument TextScope `json:"question_document,omitzero"`
}

// Decider is the person or the agent session that decided, with the title that a session gave itself.
type Decider struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
}

// Reading is one reading that a decision closes with.
type Reading struct {
	Node       Named                    `json:"node"`
	State      string                   `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	ArtifactID *string                  `json:"artifact_id"`
	BlockID    string                   `json:"block_id"`
	Text       *string                  `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	AuthoredBy *Named                   `json:"authored_by"`
}

// Named is a node by its kind and id alone.
type Named struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Issue is what an issue adds to its node.
type Issue struct {
	Status string `json:"status" closedset:"issue_status"`
}

// Block is what a block adds to its node, and so does a part of an ask. Pin is its text at the version
// that the address names.
type Block struct {
	Text           string                           `json:"text" doc:"The whole text, empty where the block is gone."`
	TextTree       displaymodel.DisplayTree         `json:"text_tree,omitempty"`
	ChangedVersion int                              `json:"changed_version,omitempty" doc:"The last version of the document, or of the comment, that changed the text."`
	IndexOwed      bool                             `json:"index_owed,omitempty" doc:"The block index does not hold the newest version of the block's document yet, so the title can be of an earlier text."`
	Pin            *displaymodel.ReferenceTargetPin `json:"pin,omitempty"`
}

// Ask is what an address that names a part of an ask adds to its node.
type Ask struct {
	Part string `json:"part,omitempty" enum:"question,option,answer"`
}
