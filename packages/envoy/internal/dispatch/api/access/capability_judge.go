package access

import (
	"context"
	"encoding/json"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var JudgeReadsTargets = core.JudgeOption{ReadsTargets: true}

type StepTargetRead uint8

const (
	TargetsRead StepTargetRead = iota
	TargetUnread
	TargetUnreadInHandler
)

func ReadBodyProject(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (StepTargetRead, error) {
	if step.Route.Scope != routing.ScopeProjectInBody || step.Decoded == nil {
		return TargetsRead, nil
	}
	var body struct {
		Project string `json:"project"`
	}
	if json.Unmarshal(step.Decoded.Raw, &body) != nil {
		return TargetsRead, nil
	}
	project := strings.TrimSpace(body.Project)
	if project == "" {
		return TargetsRead, nil
	}
	found, sees, err := core.ReadCallerRow(ctx, q, routing.ProjectPathProject, core.StepPath{"key": project}, caller.Viewer)
	if err != nil || !found || !sees {
		return TargetUnread, err
	}
	return TargetsRead, nil
}
