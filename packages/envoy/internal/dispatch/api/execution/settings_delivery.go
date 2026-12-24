package execution

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *DeliverySettings) Get(w http.ResponseWriter, r *http.Request) {
	if !s.deps.RequireAuthenticated(w, r) {
		return
	}
	settings, err := delivery.GetSettings(r.Context(), s.deps.Store.Pool)
	if err != nil {
		if errors.Is(err, delivery.ErrNoSettings) {
			s.deps.WriteJSON(w, http.StatusOK, nil)
			return
		}
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, settings)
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

func (s *DeliverySettings) Put(w http.ResponseWriter, r *http.Request) {
	var input deliverySettingsInput
	if err := s.deps.DecodeJSON(r, &input); err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.deps.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.warnDeliverySettingsLoneCR(r, &input)
	repoOwner, repoName, err := s.deps.ParseSourceRepo(input.DeployRepo)
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	for name, value := range map[string]string{
		"deploy_workflow_path":    input.DeployWorkflowPath,
		"pr_checks_workflow_path": input.PRChecksWorkflowPath,
	} {
		if strings.TrimSpace(value) == "" {
			s.deps.WriteError(w, r, apicode.DeliverySettingsInput, name+" is required")
			return
		}
	}
	if len(input.PopulationAuthors) == 0 {
		s.deps.WriteError(w, r, apicode.DeliverySettingsInput, "population_authors must name at least one author")
		return
	}
	productionJobNames, refusal := trimmedProductionJobNames(input.ProductionJobNames)
	if refusal != "" {
		s.deps.WriteError(w, r, apicode.DeliverySettingsInput, refusal)
		return
	}

	if _, err := s.deps.GitHub.CheckSource(r.Context(), repoOwner, repoName); err != nil {
		if errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrNoContentsRead) {
			s.deps.WriteError(w, r, apicode.DeliverySettingsAccess, err.Error())
			return
		}
		s.deps.WriteHandlerError(w, r, err)
		return
	}

	settings, err := delivery.PutSettings(r.Context(), s.deps.Store.Pool, delivery.DeliverySettings{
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
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, settings)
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

func (s *DeliverySettings) warnDeliverySettingsLoneCR(r *http.Request, input *deliverySettingsInput) {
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
			s.deps.WarnOfALoneCR(r, text.name, *text.value)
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
		s.deps.WarnOfALoneCR(r, list.name, list.values...)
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

type DeliverySettingsDeps struct {
	Store                *store.Store
	GitHub               *githubapp.Client
	RequireAuthenticated apiroute.RequireAuthenticated
	RequireActor         func(http.ResponseWriter, *http.Request, *model.Actor) (model.Actor, bool)
	DecodeJSON           func(*http.Request, any) error
	ParseSourceRepo      func(string) (string, string, error)
	WarnOfALoneCR        func(*http.Request, string, ...string)
	WriteHandlerError    apiroute.WriteHandlerError
	WriteError           func(http.ResponseWriter, *http.Request, apicode.Code, string)
	WriteJSON            apiroute.WriteJSON
}

type DeliverySettings struct {
	deps DeliverySettingsDeps
}

func NewDeliverySettings(deps DeliverySettingsDeps) DeliverySettings { return DeliverySettings{deps: deps} }
