package documents

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type blockSchemaRead struct {
	Version    int                        `json:"version"`
	Nodes      installedSchemaElements    `json:"nodes,omitempty"`
	Marks      installedSchemaElements    `json:"marks,omitempty"`
	Types      installedSchemaElements    `json:"types"`
	StoreTypes []storeTypeRead            `json:"store_types,omitzero"`
	LensKinds  []apiMoveCore.LensKindRead `json:"lens_kinds,omitzero"`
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

type storeTypeRead struct {
	Name       string               `json:"name"`
	Attributes []storeAttributeRead `json:"attributes"`
}

type storeAttributeRead struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

func (s *Server) getBlockSchema(w http.ResponseWriter, r *http.Request) {
	var answer blockSchemaRead
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &answer); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the installed block schema: %w", err))
		return
	}
	ctx := r.Context()
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("begin the read of the store's types and the lens catalogue: %w", err))
		return
	}
	defer tx.Rollback(ctx)
	types, err := schemanodes.StoreTypesIn(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer.StoreTypes = make([]storeTypeRead, len(types))
	for index, typ := range types {
		read := storeTypeRead{Name: typ.Name, Attributes: make([]storeAttributeRead, len(typ.Attributes))}
		for at, attribute := range typ.Attributes {
			read.Attributes[at] = storeAttributeRead{Name: attribute.Name, Kind: string(attribute.Kind)}
		}
		answer.StoreTypes[index] = read
	}
	catalogue, err := refs.LensCatalogue(ctx, tx, model.Actor{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	answer.LensKinds = core.ReadLensKinds(catalogue, reader)
	_ = tx.Rollback(ctx)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getBlockSchemaBytes(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(pmdoc.SchemaJSON())
}
