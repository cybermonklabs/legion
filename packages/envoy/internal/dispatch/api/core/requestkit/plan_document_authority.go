package requestkit

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func JudgePlanSuggestionRemoval(ctx context.Context, q core.Queryer, writer core.IssueWriter, artifact model.Artifact) (*core.RuleAtCall, error) {
	_, err := documentkit.PlanDocumentWriteRefusal(ctx, q, writer, artifact)
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) {
		return nil, err
	}
	return core.RuleAtCallOf(refusal.Code,
		"the live document says whether the suggestion inserts text, and only the plan's own writer takes such text out of a plan: "+refusal.Message), nil
}
