package nodes

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("nodes", routing.Policy{})

var node = resource.Kind{Policy: routing.Policy{
	Resource:   "nodes",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightFiltered,
	Scope:      routing.ScopeProjectInBody,
	KeptAnswer: routing.KeptUnderParent,
}}

var Write = routing.Declare(Operations, routing.Operation[WriteInput, Answer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/nodes",
		DefaultStatus: http.StatusCreated,
		Description: "Write one constraint, lens, risk or finding under the issue that the body names. " +
			"A constraint is a standard with its reference, or a measurement with its value and where it was taken. " +
			"A lens takes on and lens_kind, and can take verdict, findings and triggered_by. " +
			"A risk takes lens, which is a pre-mortem, heading, early_warning and prevention, and can take prevented_by. " +
			"A finding takes lens and text, and stands after every finding that the lens holds. " +
			"A member that belongs to another kind is refused, and a null counts as left out. " +
			"A node that the caller may not see is refused as one that does not exist. " +
			"The write appends no event and sends no delivery, and a refused one stores nothing. " +
			"Dispatch-Trees: 1 adds the display tree of each text.",
	},
	Policy: node.Create(
		apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
		apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
		apicode.Refusal{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
		apicode.Refusal{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
		apicode.Refusal{Condition: apicode.WrittenNodeGone, Code: apicode.NodeGone},
		apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
		apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		apicode.Refusal{Condition: apicode.PointerRuleBroken, Code: apicode.InvalidPointer},
		apicode.Refusal{Condition: apicode.LensPointerAlreadyHeld, Code: apicode.PointerAlreadyAsserted},
		apicode.Refusal{Condition: apicode.VisibilityWiderThanLens, Code: apicode.VisibilityWiderThanParent},
		apicode.Refusal{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody},
	),
})

type WriteInput struct {
	routing.Chain
	Body WriteNodeInput
}

type Answer struct{ Body Node }

type WriteNodeInput struct {
	Issue      string       `json:"issue" required:"true" doc:"The key of the issue that the node stands under."`
	Kind       string       `json:"kind" required:"true" enum:"constraint,lens,risk,finding"`
	Actor      *model.Actor `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
	Visibility string       `json:"visibility" enum:"project,author" doc:"author keeps the node for its author. Without it, a constraint is the project's, a lens takes the visibility of the node in on, and a risk and a finding take their lens's. None can be wider than what it stands under."`

	Standard    *string `json:"standard" doc:"Of a constraint."`
	Reference   *string `json:"reference" doc:"Of a constraint."`
	Measurement *string `json:"measurement" doc:"Of a constraint."`
	Value       *string `json:"value" doc:"Of a constraint."`
	TakenWhere  *string `json:"taken_where" doc:"Of a constraint."`

	On          *string  `json:"on" doc:"Of a lens: the address of the node under the issue that it is invoked on."`
	LensKind    *string  `json:"lens_kind" doc:"Of a lens: the id of a kind in GET /api/v2/lens-kinds."`
	Verdict     *string  `json:"verdict" doc:"Of a lens: what it concluded."`
	Findings    []string `json:"findings" doc:"Of a lens: the texts of its findings, in their order."`
	TriggeredBy *string  `json:"triggered_by" doc:"Of a lens: the address of the lens under the issue that led to it."`

	Lens         *string `json:"lens" doc:"Of a risk and of a finding: the address of the lens that it stands under."`
	Heading      *string `json:"heading" doc:"Of a risk: the failure."`
	EarlyWarning *string `json:"early_warning" doc:"Of a risk: the sign that it is seen coming by."`
	Prevention   *string `json:"prevention" doc:"Of a risk: what keeps it from happening."`
	PreventedBy  *string `json:"prevented_by" doc:"Of a risk: the address of a check of the issue's project that covers it."`
	Text         *string `json:"text" doc:"Of a finding."`
}
