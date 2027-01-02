package checkkit

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type runningBuild struct {
	program    string
	deploy     *displaymodel.CheckDeploy
	commitRepo *string
	reason     string
}

func (c *ComparisonReader) runningBuildOf(ctx context.Context, check displaymodel.CheckBlock) runningBuild {
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return runningBuild{reason: "read_failed"}
	}
	var build runningBuild
	if scope := CiRepoScope(check); scope != "" {
		repo, build.commitRepo = &scope, &scope
	}
	if c.Deploys == nil {
		c.Deploys = map[string]CurrentDeploysAnswer{}
	}
	answer, held := c.Deploys[*repo]
	if !held {
		answer.Deploys, answer.Err = delivery.CurrentDeploys(ctx, c.server.Deps.Store.Pool, *repo)
		c.Deploys[*repo] = answer
	}
	if answer.Err != nil {
		build.reason = "read_failed"
		return build
	}
	if build.program, build.reason = programOf(check, answer.Deploys); build.reason != "" {
		return build
	}
	at := slices.IndexFunc(answer.Deploys, func(deploy model.Deploy) bool { return deploy.Program == build.program })
	if at < 0 {
		build.reason = "no_deploy"
		return build
	}
	deploy := answer.Deploys[at]
	build.deploy = &displaymodel.CheckDeploy{Program: deploy.Program, Commit: deploy.Commit, DeployedAt: deploy.DeployedAt}
	return build
}

func (b runningBuild) asResult(issueKey string) displaymodel.CheckResult {
	return displaymodel.CheckResult{CommitSHA: b.deploy.Commit, CheckIssueKey: issueKey, CommitRepo: b.commitRepo}
}

func (c *ComparisonReader) withLiveDeploy(ctx context.Context, check displaymodel.CheckBlock, compared comparison) comparison {
	build := c.runningBuildOf(ctx, check)
	compared.program, compared.deploy, compared.deployReason = build.program, build.deploy, build.reason
	if build.deploy != nil {
		compared.deployHolds = c.commitStands(ctx, check, compared, build.asResult(check.IssueKey))
	}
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
