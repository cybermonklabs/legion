package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DeployRecorderRow struct {
	Repo, Program string `json:"-" dispatch:"private"`
}

type DeployRecorderOwner struct {
	Service, Session string `json:"-" dispatch:"private"`
}

// DeployRecorderRows names the one verified workflow and session allowed to write each row.
// Its zero value grants nothing.
type DeployRecorderRows map[DeployRecorderRow]DeployRecorderOwner

func (rows DeployRecorderRows) allows(actor model.Actor, repo, program string) bool {
	owner, ok := rows[DeployRecorderRow{repo, program}]
	return ok && actor.Proven && actor.Service != nil && *actor.Service == owner.Service && actor.ID == owner.Session
}

func (rows DeployRecorderRows) Refusal(actor model.Actor, repo, program string) error {
	if actor.Credential != nil && actor.Credential.DeploysOnly && !rows.allows(actor, repo, program) {
		return Errorf(apicode.DeploysOnlyToken, "the deploy token cannot record this repository and program")
	}
	return nil
}

func (rows DeployRecorderRows) ReceiptRefusal(actor model.Actor, repo, program string) error {
	if !rows.allows(actor, repo, program) {
		return Errorf(apicode.DeployReceiptForbidden,
			"only this repository and program's configured deploy recorder records an Apply receipt")
	}
	return nil
}

type currentDeploysAnswer struct {
	deploys []displaymodel.Deploy
	err     error
}

func programOf(check displaymodel.CheckBlock, deploys []displaymodel.Deploy) (string, string) {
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

func readsTheLiveDeploy(check displaymodel.CheckBlock) bool {
	return (check.Subject == "production" || check.Subject == "graph") &&
		(check.When == CheckWhenAfterMerge || check.When == CheckWhenDefaultBranch)
}

func (c *ComparisonReader) withLiveDeploy(ctx context.Context, check displaymodel.CheckBlock, compared comparison) comparison {
	if !readsTheLiveDeploy(check) {
		return compared
	}
	compared.live = true
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		compared.deployReason = "read_failed"
		return compared
	}
	var commitRepo *string
	if scope := ciRepoScope(check); scope != "" {
		repo, commitRepo = &scope, &scope
	}
	if c.deploys == nil {
		c.deploys = map[string]currentDeploysAnswer{}
	}
	answer, held := c.deploys[*repo]
	if !held {
		answer.deploys, answer.err = delivery.CurrentDeploys(ctx, c.server.Deps.Store.Pool, *repo)
		c.deploys[*repo] = answer
	}
	if answer.err != nil {
		compared.deployReason = "read_failed"
		return compared
	}
	compared.program, compared.deployReason = programOf(check, answer.deploys)
	if compared.deployReason != "" {
		return compared
	}
	for _, deploy := range answer.deploys {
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
