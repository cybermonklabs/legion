package checkkit

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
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
	if scope := CiRepoScope(check); scope != "" {
		repo = &scope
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
		compared.deployReason = "read_failed"
		return compared
	}
	compared.program, compared.deployReason = programOf(check, answer.Deploys)
	if compared.deployReason != "" {
		return compared
	}
	for _, deploy := range answer.Deploys {
		if deploy.Program == compared.program {
			return c.atLiveDeploy(ctx, check, compared, deploy)
		}
	}
	compared.deployReason = "no_deploy"
	return compared
}

func (c *ComparisonReader) atLiveDeploy(ctx context.Context, check displaymodel.CheckBlock, compared comparison, deploy model.Deploy) comparison {
	var commitRepo *string
	if scope := CiRepoScope(check); scope != "" {
		commitRepo = &scope
	}
	compared.deploy = &displaymodel.CheckDeploy{Program: deploy.Program, Commit: deploy.Commit, DeployedAt: deploy.DeployedAt}
	compared.deployHolds = c.commitStands(ctx, check, compared, displaymodel.CheckResult{
		CommitSHA: deploy.Commit, CheckIssueKey: check.IssueKey, CommitRepo: commitRepo,
	})
	return compared
}

func productionResultIn(check displaymodel.CheckBlock, result displaymodel.CheckResult, repo string) bool {
	recorded := check.Repo
	if result.CommitRepo != nil {
		recorded = *result.CommitRepo
	}
	canonical, valid := checkapply.RepoScope(recorded)
	return valid && canonical != "" && strings.EqualFold(canonical, repo)
}

func MissingProductionResult(check displaymodel.CheckBlock) bool {
	stands := check.PassStands
	if check.Subject != "production" || !ReadsTheLiveDeploy(check) || stands.Answer != model.PassStandsUnknown ||
		stands.Reason != NoResultFromDeploy || stands.Deploy == nil || check.CIUnread {
		return false
	}
	repo := CiRepoScope(check)
	if repo == "" {
		repo = check.Repo
	}
	for _, result := range check.Results {
		if result.CommitSHA == stands.Deploy.Commit && !result.CreatedAt.Before(stands.Deploy.DeployedAt) &&
			result.Retracted == nil && (result.CheckWordsMoved == nil || !*result.CheckWordsMoved) &&
			productionResultIn(check, result, repo) {
			return false
		}
	}
	return true
}

func (c *ComparisonReader) PreviousProductionPass(ctx context.Context, check displaymodel.CheckBlock, results []displaymodel.CheckResult,
	previous, current model.Deploy,
) (displaymodel.CheckPassStands, error) {
	check.Results = nil
	for _, result := range results {
		if result.CommitSHA != previous.Commit || result.CreatedAt.Before(previous.DeployedAt) || result.Retracted != nil ||
			result.CommitRepo != nil && !productionResultIn(check, result, previous.Repo) {
			continue
		}
		if result.CommitRepoID != 0 {
			id := c.repositoryNow(ctx, previous.Repo).facts.ID
			if id != 0 && id != result.CommitRepoID {
				continue
			}
		}
		check.Results = append(check.Results, result)
	}
	if len(check.Results) == 0 {
		return displaymodel.CheckPassStands{}, nil
	}
	compared := c.atLiveDeploy(ctx, check, c.comparisonOf(ctx, &check), previous)
	if err := c.answerComparedResults(ctx, &check, compared); err != nil {
		return displaymodel.CheckPassStands{}, err
	}
	stands := check.PassStands
	if stands.Answer != model.PassStandsYes || len(stands.Results) != 1 {
		return displaymodel.CheckPassStands{}, nil
	}
	passAt := slices.IndexFunc(check.Results, func(result displaymodel.CheckResult) bool { return result.ID == stands.Results[0] })
	if passAt < 0 {
		return displaymodel.CheckPassStands{}, nil
	}
	pass := check.Results[passAt]
	if !pass.CreatedAt.Before(current.DeployedAt) ||
		(pass.CommitRepoID != 0 && c.repositoryNow(ctx, previous.Repo).facts.ID != pass.CommitRepoID) ||
		(pass.CommitRepoID == 0 && pass.CommitRepo == nil) {
		return displaymodel.CheckPassStands{}, nil
	}
	for _, result := range check.Results {
		if result.CheckWordsMoved != nil && *result.CheckWordsMoved {
			continue
		}
		if result.Verdict == "fail" && !result.OrderTime().Before(pass.OrderTime()) ||
			result.Supersession != nil && result.Supersession.Supersedes == pass.ID && IndependentSupersessionActor(result.Supersession.Actor, result) {
			return displaymodel.CheckPassStands{}, nil
		}
	}
	return stands, nil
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
