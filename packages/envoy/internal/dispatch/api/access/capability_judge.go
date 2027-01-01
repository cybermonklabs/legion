package access

import (
	"context"
	"encoding/json"
	"errors"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var JudgeReadsTargets = core.JudgeOption{ReadsTargets: true}

func MissingRowAtCall(err error, atCall *core.RuleAtCall) (*core.RuleAtCall, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return atCall, nil
	}
	return nil, err
}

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
