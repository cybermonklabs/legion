// Package schema declares the read of what a write to this server may hold: the block schema, the lens
// kinds and the limits. It belongs to no project.
package schema

import (
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("schema", routing.Policy{})

var Read = routing.Declare(Operations, routing.Operation[struct{}, Answer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/schema",
		Description: "What a write to this server may hold, in one answer: version, nodes, marks and types, the typed document block schema " +
			"this process installed; lens_kinds, the lens catalogue by id, each kind with its address, its words and its sources; and limits, " +
			"the bounds a write is held to. lens_kinds is read from the store on every request, so a new lens kind needs no restart and " +
			"does not move version. Dispatch-Trees: 1 adds words_tree to each lens kind, and standard_tree and " +
			"reference_tree to each of its sources.",
	},
	Policy: routing.Policy{
		Resource: "schema",
		Kind:     routing.KindSingleton,
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightDeployment,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	},
})

type Answer struct{ Body SchemaRead }

type SchemaRead struct {
	Version   int                         `json:"version"`
	Nodes     Elements                    `json:"nodes" nullable:"false"`
	Marks     Elements                    `json:"marks" nullable:"false"`
	Types     Elements                    `json:"types" nullable:"false"`
	LensKinds []displaymodel.LensKindRead `json:"lens_kinds" nullable:"false"`
	Limits    model.DispatchLimitSet      `json:"limits"`
}

// Elements is a list of the installed block schema as its own file writes it, so the order of each
// element's members stays.
type Elements json.RawMessage

func (elements Elements) MarshalJSON() ([]byte, error) {
	return json.RawMessage(elements).MarshalJSON()
}

func (elements *Elements) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(elements).UnmarshalJSON(data)
}

func (Elements) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":  "array",
		"items": map[string]any{"type": "object", "additionalProperties": true},
		"description": "elements of the installed block schema, each as packages/contracts/schemas/block-schema.schema.json " +
			"declares it: a node or a mark of the Proof schema, or a typed block",
	})
}

func (Elements) InlineJSONSchema() {}
