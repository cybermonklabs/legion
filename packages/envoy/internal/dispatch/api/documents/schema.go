package documents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/schema"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// SchemaOperations binds the read of the schema to a handler that runs on the server that server
// answers.
func SchemaOperations(server func() *core.Server) []routing.Binding {
	read := func(ctx context.Context, _ *struct{}) (*schema.Answer, error) {
		return (&Server{Server: server()}).readSchema(ctx)
	}
	return []routing.Binding{routing.Bind(schema.Read, read, routing.Hooks{})}
}

func (s *Server) readSchema(ctx context.Context) (*schema.Answer, error) {
	body := schema.SchemaRead{Limits: platform.Of(s.Server).LimitSet()}
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &body); err != nil {
		return nil, fmt.Errorf("read the installed block schema: %w", err)
	}
	catalogue, err := refs.LensCatalogue(ctx, s.Deps.Store.Pool, model.Actor{})
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	reader := s.ReadDisplayTrees(ctx, request.Headers.Get(texttrees.Header) == "1")
	body.LensKinds = graphkit.ReadLensKinds(catalogue, reader)
	reader.Resolve()
	body.Nodes, body.Marks = body.Marks, body.Nodes
	return &schema.Answer{Body: body}, nil
}

func (s *Server) getBlockSchemaBytes(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(pmdoc.SchemaJSON())
}
