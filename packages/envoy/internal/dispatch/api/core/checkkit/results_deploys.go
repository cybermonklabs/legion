package checkkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type CurrentDeploysAnswer struct {
	Deploys []model.Deploy `json:"-" dispatch:"private"`
	Err     error          `json:"-" dispatch:"private"`
}

func programOf(check displaymodel.CheckBlock, deploys []model.Deploy) (string, string) {
	if check.Program != "" {
		return check.Program, ""
	}
	switch len(deploys) {
	case 0:
		return "", "no_deploy"
	case 1:
		return deploys[0].Program, ""
	default:
		return "", "program_not_named"
	}
}

func ReadsTheLiveDeploy(check displaymodel.CheckBlock) bool {
	return (check.Subject == "production" || check.Subject == "graph") &&
		(check.When == CheckWhenAfterMerge || check.When == CheckWhenDefaultBranch)
}

func (c *ComparisonReader) withLiveDeploy(ctx context.Context, check displaymodel.CheckBlock, compared comparison) comparison {
	if !ReadsTheLiveDeploy(check) {
		return compared
	}
	compared.live = true
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		compared.deployReason = "read_failed"
		return compared
	}
	var commitRepo *string
	if scope := CiRepoScope(check); scope != "" {
		repo, commitRepo = &scope, &scope
	}
	if c.Deploys == nil {
		c.Deploys = map[string]CurrentDeploysAnswer{}
	}
	answer, held := c.Deploys[*repo]
	if !held {
		answer.Err = store.AsOwnerIn(ctx, c.server.StoreOf(ctx).Pool, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
			answer.Deploys, err = delivery.CurrentDeploys(ctx, q, *repo)
			return err
		})
		c.Deploys[*repo] = answer
	}
	if answer.Err != nil {
		compared.deployReason = "read_failed"
		return compared
	}
	compared.program, compared.deployReason = programOf(check, answer.Deploys)
	if compared.deployReason != "" {
		return compared
	}
	for _, deploy := range answer.Deploys {
		if deploy.Program == compared.program {
			compared.deploy = &displaymodel.CheckDeploy{Program: deploy.Program, Commit: deploy.Commit, DeployedAt: deploy.DeployedAt}
			compared.deployHolds = c.commitStands(ctx, check, compared, displaymodel.CheckResult{
				CommitSHA: deploy.Commit, CheckIssueKey: check.IssueKey, CommitRepo: commitRepo,
			})
			return compared
		}
	}
	compared.deployReason = "no_deploy"
	return compared
}

func markNotCounted(check *displaymodel.CheckBlock, compared comparison) {
	if !compared.live || compared.deploy == nil {
		return
	}
	for index := range check.Results {
		result := &check.Results[index]
		switch {
		case result.CommitSHA != compared.deploy.Commit:
			result.NotCounted = "it names a commit that the current deploy of the program this check reads does not run"
		case result.CreatedAt.Before(compared.deploy.DeployedAt):
			result.NotCounted = "it was recorded before the current deploy of the program this check reads"
		}
	}
}
