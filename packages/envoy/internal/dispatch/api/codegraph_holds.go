package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

type codegraphHoldInput struct {
	codegraphsched.HoldScope
	Seconds    int  `json:"seconds" required:"true" min:"1"`
	Disposable bool `json:"disposable,omitempty"`
}

type codegraphHoldQuery struct {
	Kind         string `query:"kind" required:"true" enum:"hold-replacement,hold-retirement"`
	Test         bool   `query:"test" required:"true"`
	RepositoryID int64  `query:"repository_id"`
	EngineHash   string `query:"engine_hash" required:"true"`
}

var codegraphTestBucketsRefusal = apicode.Refusal{Condition: apicode.CodegraphTestBucketsUnverified, Code: apicode.CodegraphTestBucketsUnavailable}

func (s *server) verifyCodegraphTestBuckets(w http.ResponseWriter, r *http.Request) bool {
	if s.Deps.CodegraphTestGuard == nil {
		core.WriteError(w, r, apicode.CodegraphTestBucketsUnavailable, "CodeGraph test bucket verification is not configured")
		return false
	}
	if err := s.Deps.CodegraphTestGuard(r.Context()); err != nil {
		core.WriteError(w, r, apicode.CodegraphTestBucketsUnavailable, "Could not verify the CodeGraph test buckets: "+err.Error())
		return false
	}
	return true
}

func (s *server) changeCodegraphHold(w http.ResponseWriter, r *http.Request, scope codegraphsched.HoldScope, change func(context.Context, *codegraphsched.Admin) error) {
	if err := scope.Validate(); err != nil {
		s.writeCodegraphError(w, r, err)
		return
	}
	if s.verifyCodegraphTestBuckets(w, r) {
		s.mutateCodegraph(w, r, change)
	}
}

func (s *server) setCodegraphHold(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[codegraphHoldInput](r)
	s.changeCodegraphHold(w, r, input.HoldScope, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.SetHold(ctx, input.HoldScope, input.Seconds, input.Disposable)
	})
}

func (s *server) clearCodegraphHold(w http.ResponseWriter, r *http.Request) {
	scope := core.V2Body[codegraphsched.HoldScope](r)
	s.changeCodegraphHold(w, r, scope, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.ClearHold(ctx, scope)
	})
}

func (s *server) inspectCodegraphHold(w http.ResponseWriter, r *http.Request) {
	input := core.V2Query[codegraphHoldQuery](r)
	scope := codegraphsched.HoldScope{Kind: input.Kind, Test: input.Test, RepositoryID: input.RepositoryID, EngineHash: input.EngineHash}
	if err := scope.Validate(); err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	if !s.verifyCodegraphTestBuckets(w, r) {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	status, err := codegraphsched.NewAdmin(pool, s.Clock().Now).InspectHold(r.Context(), scope)
	if err != nil {
		s.writeCodegraphError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, status)
}
