package requestkit

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func JudgeTaskSpecCitations(ctx context.Context, q core.Queryer, approved model.Artifact) (*core.RuleAtCall, error) {
	if approved.IssueKey == nil {
		return nil, nil
	}
	plan, err := workflowstore.NewestPlan(ctx, q, *approved.IssueKey)
	if err != nil || !plan.TaskForm() || plan.Document == nil {
		return nil, err
	}
	if _, err = core.ReadTaskSpecCitations(ctx, q, *plan.Document); err == nil {
		return nil, nil
	}
	code, unreadable := docs.RefusalCode(err)
	var refusal *apicode.Refused
	if errors.As(err, &refusal) {
		code, unreadable = refusal.Code, true
	}
	if !unreadable {
		return nil, err
	}
	return core.RuleAtCallOf(code, "an approval that changes which tasks of the issue are ready reads the requirements that its selected plan names, "+
		"and this build of Dispatch cannot read them"), nil
}
