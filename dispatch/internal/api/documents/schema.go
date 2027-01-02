package documents

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/graph/graphkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/platform"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

type schemaRead struct {
	Version   int                     `json:"version"`
	Nodes     installedSchemaElements `json:"nodes" nullable:"false"`
	Marks     installedSchemaElements `json:"marks" nullable:"false"`
	Types     installedSchemaElements `json:"types" nullable:"false"`
	LensKinds []graphkit.LensKindRead `json:"lens_kinds" nullable:"false"`
	Limits    model.DispatchLimitSet  `json:"limits"`
}

type installedSchemaElements json.RawMessage

func (e installedSchemaElements) MarshalJSON() ([]byte, error) {
	return json.RawMessage(e).MarshalJSON()
}

func (e *installedSchemaElements) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(e).UnmarshalJSON(data)
}

func (installedSchemaElements) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type":  "array",
		"items": map[string]any{"type": "object", "additionalProperties": true},
		"description": "elements of the installed block schema, each as packages/contracts/schemas/block-schema.schema.json " +
			"declares it: a node or a mark of the Proof schema, or a typed block",
	})
}

func (installedSchemaElements) InlineJSONSchema() {}

func (s *Server) getSchema(w http.ResponseWriter, r *http.Request) {
	answer := schemaRead{Limits: platform.Of(s.Server).LimitSet()}
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &answer); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the installed block schema: %w", err))
		return
	}
	catalogue, err := refs.LensCatalogue(r.Context(), s.Deps.Store.Pool, model.Actor{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	answer.LensKinds = graphkit.ReadLensKinds(catalogue, reader)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getBlockSchemaBytes(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(pmdoc.SchemaJSON())
}
