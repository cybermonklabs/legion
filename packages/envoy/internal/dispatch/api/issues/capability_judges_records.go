package issues

import (
	"context"
	apiMoveContext "context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/lenses", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeLensInvocation(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeLensInvocation(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(LensInvocationInput)
	if _, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if err := LensInvocationRefusal(input.Kind, input.On, input.Findings, core.ApiV2); err != nil {
		return nil, err
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Actor); err != nil {
		return nil, err
	}
	key, reader := step.Path.PathValue("key"), caller.Reader(ctx)
	invocation, err := ReadLensInvocation(ctx, q, reader, key, input)
	if err != nil {
		return nil, requestkit.MissingNodeUnreadable(err)
	}
	visibility, err := graphstore.VisibilityFor(invocation.Visibility, caller.Actor)
	if err != nil {
		return nil, err
	}
	if err := issuekit.ReasoningWriteRefusal(ctx, q, issuekit.ReasoningWrite{Issue: key, Nodes: invocation.Nodes, FarEnds: invocation.FarEnds}); err != nil {
		return nil, err
	}
	for _, tuple := range invocation.Nodes[0].Tuples {
		if err := graphstore.CheckTupleEnds(tuple); err != nil {
			return nil, err
		}
	}
	if invocation.On.Visibility == graphstore.VisibilityAuthor && visibility != graphstore.VisibilityAuthor {
		return core.RuleAtCallOf(apicode.VisibilityWiderThanParent,
			"the node the lens stands on is reserved for its author, and the store's write refuses a lens wider than it"), nil
	}
	return nil, nil
}
