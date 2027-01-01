package delivery

import (
	"context"
	apiMoveContext "context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/deploys", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeDeploy(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeDeploy(_ context.Context, _ core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(DeployInput)
	repo, err := DeployRepository(input.Repo)
	if err != nil {
		return nil, err
	}
	if err := DeployBuildRefusal(input.Program, input.Commit); err != nil {
		return nil, err
	}
	if err := s.Deps.DeployRecorderRows.Refusal(caller.Actor, repo, input.Program); err != nil {
		return nil, err
	}
	if err := DeployProvenanceRefusal(input.Generation, input.ImageDigest); err != nil {
		return nil, err
	}
	if err := DeployFingerprintRefusal(input.ConfigFingerprint); err != nil {
		return nil, err
	}
	if _, err := DeployTimeOf(input.DeployedAt, s.Clock().Now().UTC()); err != nil {
		return nil, err
	}
	return core.RuleAtCallOf(apicode.DeployCommitUnknown,
		"GitHub answers whether the repository holds the commit, which only the call asks"), nil
}
