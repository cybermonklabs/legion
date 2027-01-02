package nodes

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("nodes", routing.Policy{})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/nodes",
		Description: "The nodes of the graph that one of ref, issue, on and person names, newest first. " +
			"A request that names none of the four, or more than one, is refused. " +
			"ref reads each node by its dispatch:// address, and answers one item for each address sent. " +
			"issue lists the nodes of an issue, and needs kind or state beside it. " +
			"on lists the lenses that stand on a node. " +
			"person lists what a person wrote and what reached a session of theirs. " +
			"An item has the same form however it was asked for, but for a decision. " +
			"Read with issue and kind=decision, which lists the open questions too, it has its text and all that it decided in the object decision, and no object block. Read by ref, it has no object decision.",
	},
	Policy: routing.Policy{
		Resource:    "nodes",
		Kind:        routing.KindCollection,
		Versions:    routing.OnlyV2,
		Caller:      routing.Caller{Kind: routing.CallerSignedIn},
		Authorities: []routing.AuthorityRule{{Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "person"}, Scopes: routing.Scopes{model.ScopePerson}}},
		Sight:       routing.SightFiltered,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: "Writes nothing itself. " +
			"For a caller that sent Dispatch-Trees: 1, the document of a text that calls a footnote is read through the document service. " +
			"The service queues a document with more than one stored update for its own compaction, which changes nothing that a reader reads."},
		CrossProject: true,
		List:         resource.Bounds,
		Orders:       Paging.Orders(),
		Refusals: slices.Concat(resource.ListRefusals, Paging.Refusals(), []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ReferenceQueryInvalid, Code: apicode.InvalidReference},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.QueryProjectMalformed, Code: apicode.InvalidProject},
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
		}),
	},
})

type ListAnswer struct{ Body NodeList }

// NodeList is a page of nodes. Limit and Offset come only to a request that sent offset.
type NodeList struct {
	dispatchwire.List[Node] `dispatch:"private"`

	IndexOwed *displaymodel.IndexOwed `json:"index_owed,omitempty" doc:"With kind=decision alone: the documents whose newest text is not read into the list yet, so that it can lack a decision of theirs."`
	Limit     *int                    `json:"limit,omitempty"`
	Offset    *int                    `json:"offset,omitempty"`
}
