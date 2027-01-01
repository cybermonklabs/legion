package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

func (s *Server) getDeliverySettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.SeenSettings(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, settings)
}

// SeenSettings is the delivery settings as the request's caller is shown them, or nil when none are stored.
func (s *Server) SeenSettings(ctx context.Context) (*delivery.DeliverySettings, error) {
	settings, err := delivery.GetSettings(ctx, s.Deps.Store.Pool)
	if errors.Is(err, delivery.ErrNoSettings) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	missesProject, err := core.MissesProject(ctx, s.Deps.Store.Pool, viewer)
	if err != nil {
		return nil, err
	}
	settings.LastEventAt = core.SeenDeliveryEventAt(missesProject, settings.LastEventAt)
	settings.LastError = core.SeenDeliveryError(missesProject, settings.LastError)
	return &settings, nil
}

type DeliverySettingsInput struct {
	DeployRepo              string   `json:"deploy_repo" required:"true"`
	DeployWorkflowPath      string   `json:"deploy_workflow_path" required:"true"`
	ProductionJobNames      []string `json:"production_job_names" required:"true"`
	ProductionApplyStepName *string  `json:"production_apply_step_name"`
	PRChecksWorkflowPath    string   `json:"pr_checks_workflow_path" required:"true"`
	PopulationAuthors       []string `json:"population_authors" required:"true"`
	ExcludedRepos           []string `json:"excluded_repos"`
	StagingE2EJobName       *string  `json:"staging_e2e_job_name"`
	StagingApplyJobName     *string  `json:"staging_apply_job_name"`
	PRChecksRollupJobName   *string  `json:"pr_checks_rollup_job_name"`
}

type putDeliverySettingsInput struct {
	DeliverySettingsInput
	Actor *model.Actor `json:"actor"`
}

func (s *Server) putDeliverySettings(w http.ResponseWriter, r *http.Request) {
	var input putDeliverySettingsInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	settings, err := s.CheckSettings(r, input.DeliverySettingsInput)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stored, err := delivery.PutSettings(r.Context(), s.Deps.Store.Pool, settings, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, stored)
}

// CheckSettings is input as it is stored: trimmed, and with the repository and both workflows as GitHub names them.
func (s *Server) CheckSettings(r *http.Request, input DeliverySettingsInput) (delivery.DeliverySettings, error) {
	warnDeliverySettingsLoneCR(r, &input)
	repoOwner, repoName, err := checkkit.ParseSourceRepo(input.DeployRepo)
	if err != nil {
		return delivery.DeliverySettings{}, err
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
			return delivery.DeliverySettings{}, core.Errorf(apicode.DeliverySettingsInput, "%s is required", workflow.field)
		}
	}
	if len(input.PopulationAuthors) == 0 {
		return delivery.DeliverySettings{}, core.Errorf(apicode.DeliverySettingsInput, "population_authors must name at least one author")
	}
	productionJobNames, refusal := trimmedProductionJobNames(input.ProductionJobNames)
	if refusal != "" {
		return delivery.DeliverySettings{}, core.Errorf(apicode.DeliverySettingsInput, "%s", refusal)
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
			return delivery.DeliverySettings{}, core.Errorf(apicode.DeliverySettingsAccess, "Dispatch cannot read the deploy repository %s/%s: %s", repoOwner, repoName, words)
		}
		return delivery.DeliverySettings{}, err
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
				return delivery.DeliverySettings{}, refusal
			case ok && status.Status == http.StatusNotFound:
				return delivery.DeliverySettings{}, core.Errorf(apicode.DeliverySettingsInput, "%s %q was not found in %s/%s", workflow.field, *workflow.path, repoOwner, repoName)
			case ok && status.Status == http.StatusForbidden:
				s.Log().Warn("dispatch: the GitHub App cannot read a delivery workflow",
					append([]any{"operation", core.RouteName(r.Context()), "code", apicode.DeliverySettingsAccess.Name(), "repository", repoOwner + "/" + repoName, "field", workflow.field},
						apirefusal.LogFields(err)...)...)
				return delivery.DeliverySettings{}, core.Errorf(apicode.DeliverySettingsAccess, "the GitHub App cannot read the workflows of %s/%s", repoOwner, repoName)
			}
			return delivery.DeliverySettings{}, err
		}
		*workflow.path = path
	}

	return delivery.DeliverySettings{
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
	}, nil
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

func warnDeliverySettingsLoneCR(r *http.Request, input *DeliverySettingsInput) {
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
