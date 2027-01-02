package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/decisions"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DecisionOperations binds the operation that keeps a decision to a handler that runs on the server that
// server answers.
func DecisionOperations(server func() *core.Server) []routing.Binding {
	keep := func(ctx context.Context, in *decisions.KeepInput) (*decisions.KeepAnswer, error) {
		return (&Server{Server: server()}).keepDecision(ctx, in)
	}
	project := func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		s := server()
		return requestkit.Of(s).ProjectOfIssue(ctx, s.Database(), path)
	}
	return []routing.Binding{routing.Bind(decisions.Keep, keep, routing.Hooks{Project: project})}
}

func (s *Server) keepDecision(ctx context.Context, in *decisions.KeepInput) (*decisions.KeepAnswer, error) {
	caller, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	held, err := core.IssueHeld(ctx, s.StoreOf(ctx).Pool, in.Key)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, core.IssueNotFoundOf(pgx.ErrNoRows, in.Key)
	}
	readAt := in.Body.(decisions.KeepDecisionStateInput).TextSHA256
	if readAt == "" {
		return nil, apicode.Refuse(apicode.InvalidKeep, "text_sha256 is the text_sha256 the decision was read at")
	}
	person := caller.(model.Actor)
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (*decisions.KeepAnswer, error) {
		document, decision, err := s.issueDecisionOf(ctx, person, in.Key, in.BlockID)
		if err != nil {
			return nil, err
		}
		if refusal := core.ArtifactDeletedError(document); refusal != nil {
			return nil, refusal
		}
		if decision.TextSHA256 != readAt {
			return nil, apicode.Refuse(apicode.DecisionChanged, "the decision changed since it was read; read it again and keep what it says now")
		}
		keep, err := issuekit.Of(s.Server).WriteDecisionKeep(ctx, person, document, decision, false)
		if err != nil {
			return nil, err
		}
		return &decisions.KeepAnswer{Body: keep}, nil
	})
}
