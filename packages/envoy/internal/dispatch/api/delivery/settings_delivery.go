package delivery

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

func (s *Server) getDeliverySettings(w http.ResponseWriter, r *http.Request) {
	settings, err := delivery.GetSettings(r.Context(), s.Deps.Store.Pool)
	if err != nil {
		if errors.Is(err, delivery.ErrNoSettings) {
			routing.WriteJSON(w, http.StatusOK, nil)
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	missesProject, err := core.MissesProject(r.Context(), s.Deps.Store.Pool, viewer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if missesProject {
		settings.LastEventAt = nil
		if settings.LastError != nil {
			settings.LastError = new("The last delivery reconcile failed.")
		}
	}
	routing.WriteJSON(w, http.StatusOK, settings)
}

type deliverySettingsInput struct {
	DeployRepo              string       `json:"deploy_repo" required:"true"`
	DeployWorkflowPath      string       `json:"deploy_workflow_path" required:"true"`
	ProductionJobNames      []string     `json:"production_job_names" required:"true"`
	ProductionApplyStepName *string      `json:"production_apply_step_name"`
	PRChecksWorkflowPath    string       `json:"pr_checks_workflow_path" required:"true"`
	PopulationAuthors       []string     `json:"population_authors" required:"true"`
	ExcludedRepos           []string     `json:"excluded_repos"`
	StagingE2EJobName       *string      `json:"staging_e2e_job_name"`
	StagingApplyJobName     *string      `json:"staging_apply_job_name"`
	PRChecksRollupJobName   *string      `json:"pr_checks_rollup_job_name"`
	Actor                   *model.Actor `json:"actor"`
}

func (s *Server) putDeliverySettings(w http.ResponseWriter, r *http.Request) {
	var input deliverySettingsInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	warnDeliverySettingsLoneCR(r, &input)
	repoOwner, repoName, err := checkkit.ParseSourceRepo(input.DeployRepo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	workflows := [...]struct {
		field string
		path  *string
	}{
		{"deploy_workflow_path", &input.DeployWorkflowPath},
		{"pr_checks_workflow_path", &input.PRChecksWorkflowPath},
	}
	for _, workflow := range workflows {
		if strings.TrimSpace(*workflow.path) == "" {
			core.WriteError(w, r, apicode.DeliverySettingsInput, workflow.field+" is required")
			return
		}
	}
	if len(input.PopulationAuthors) == 0 {
		core.WriteError(w, r, apicode.DeliverySettingsInput, "population_authors must name at least one author")
		return
	}
	productionJobNames, refusal := trimmedProductionJobNames(input.ProductionJobNames)
	if refusal != "" {
		core.WriteError(w, r, apicode.DeliverySettingsInput, refusal)
		return
	}

	ctx := r.Context()
	client := s.Deps.GitHub
	source, err := client.CheckSource(ctx, repoOwner, repoName)
	var token string
	if err == nil {
		token, err = client.Token(ctx, source.InstallationID)
	}
	if err != nil {
		if words := architecture.AccessWords(err); words != "" {
			s.Log().Warn("dispatch: GitHub refused the delivery settings' access check",
				append([]any{"operation", core.RouteName(r.Context()), "code", apicode.DeliverySettingsAccess.Name(), "repository", repoOwner + "/" + repoName},
					apirefusal.LogFields(err)...)...)
			core.WriteError(w, r, apicode.DeliverySettingsAccess, fmt.Sprintf("Dispatch cannot read the deploy repository %s/%s: %s", repoOwner, repoName, words))
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}

	for _, workflow := range workflows {
		path, err := client.WorkflowPath(ctx, token, repoOwner, repoName, *workflow.path)
		if err != nil {
			status, ok := errors.AsType[*githubapp.StatusError](err)
			limited, rateLimited := githubapp.AsRateLimit(err)
			switch {
			case rateLimited || (ok && status.Status >= http.StatusInternalServerError):
				s.Log().Warn("dispatch: GitHub did not answer the read of a delivery workflow",
					append([]any{"operation", core.RouteName(r.Context()), "code", apicode.GitHubUnreadable.Name(), "repository", repoOwner + "/" + repoName, "field", workflow.field},
						apirefusal.LogFields(err)...)...)
				refusal := core.Errorf(apicode.GitHubUnreadable, "GitHub did not answer the read of %s %q. Nothing was saved", workflow.field, *workflow.path)
				if rateLimited && limited.Wait > 0 {
					refusal.RetryAfter = ratelimit.RetryAfterSeconds(limited.Wait)
				}
				s.WriteHandlerError(w, r, refusal)
				return
			case ok && status.Status == http.StatusNotFound:
				core.WriteError(w, r, apicode.DeliverySettingsInput, fmt.Sprintf("%s %q was not found in %s/%s", workflow.field, *workflow.path, repoOwner, repoName))
				return
			case ok && status.Status == http.StatusForbidden:
				s.Log().Warn("dispatch: the GitHub App cannot read a delivery workflow",
					append([]any{"operation", core.RouteName(r.Context()), "code", apicode.DeliverySettingsAccess.Name(), "repository", repoOwner + "/" + repoName, "field", workflow.field},
						apirefusal.LogFields(err)...)...)
				core.WriteError(w, r, apicode.DeliverySettingsAccess, fmt.Sprintf("the GitHub App cannot read the workflows of %s/%s", repoOwner, repoName))
				return
			}
			s.WriteHandlerError(w, r, err)
			return
		}
		*workflow.path = path
	}

	settings, err := delivery.PutSettings(ctx, s.Deps.Store.Pool, delivery.DeliverySettings{
		DeployRepo:              repoOwner + "/" + repoName,
		DeployWorkflowPath:      input.DeployWorkflowPath,
		ProductionJobNames:      productionJobNames,
		ProductionApplyStepName: optionalJobName(input.ProductionApplyStepName),
		PRChecksWorkflowPath:    input.PRChecksWorkflowPath,
		PopulationAuthors:       input.PopulationAuthors,
		ExcludedRepos:           input.ExcludedRepos,
		StagingE2EJobName:       optionalJobName(input.StagingE2EJobName),
		StagingApplyJobName:     optionalJobName(input.StagingApplyJobName),
		PRChecksRollupJobName:   optionalJobName(input.PRChecksRollupJobName),
	}, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, settings)
}

func optionalJobName(name *string) *string {
	if name == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*name)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func warnDeliverySettingsLoneCR(r *http.Request, input *deliverySettingsInput) {
	for _, text := range []struct {
		name  string
		value *string
	}{
		{"deploy_workflow_path", &input.DeployWorkflowPath},
		{"production_apply_step_name", input.ProductionApplyStepName},
		{"pr_checks_workflow_path", &input.PRChecksWorkflowPath},
		{"staging_e2e_job_name", input.StagingE2EJobName},
		{"staging_apply_job_name", input.StagingApplyJobName},
		{"pr_checks_rollup_job_name", input.PRChecksRollupJobName},
	} {
		if text.value != nil {
			apiform.WarnLoneCR(r.Context(), text.name, *text.value)
		}
	}
	for _, list := range []struct {
		name   string
		values []string
	}{
		{"production_job_names", input.ProductionJobNames},
		{"population_authors", input.PopulationAuthors},
		{"excluded_repos", input.ExcludedRepos},
	} {
		apiform.WarnLoneCR(r.Context(), list.name, list.values...)
	}
}

func trimmedProductionJobNames(raw []string) ([]string, string) {
	if len(raw) == 0 {
		return nil, "production_job_names must name at least one job"
	}
	names := make([]string, len(raw))
	for i, name := range raw {
		names[i] = strings.TrimSpace(name)
		if names[i] == "" {
			return nil, fmt.Sprintf("production_job_names[%d] is blank", i)
		}
		if slices.Contains(names[:i], names[i]) {
			return nil, fmt.Sprintf("production_job_names names %q twice", names[i])
		}
	}
	return names, ""
}
