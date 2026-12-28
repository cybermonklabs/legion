package daemon

import (
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func (w *workflowRuntime) useRankWake() {
	w.rankWake = make(chan struct{}, 1)
	w.admission.UseRankReads(func() {
		select {
		case w.rankWake <- struct{}{}:
		default:
		}
	})
}

func engineConfig(cfg config.Config, reviewAppLogin string, hookPrompts map[string]string) workflow.Config {
	project := cfg.Projects[cfg.Project]
	return workflow.Config{
		Project: cfg.Project, Steps: cfg.Gates.Steps(),
		Linger: cfg.Linger, ProductionCheckBound: cfg.ProductionCheckBound,
		GoalCheckInterval:   cfg.GoalCheckInterval,
		TaskPluginFloor:     api.TaskPluginFloor(),
		LaunchFailureLimit:  cfg.LaunchFailureLimit,
		ProductionCheckRole: project.ProductionCheck,
		DefaultSteps:        project.RunsByDefault(),
		Deployment:          cfg.Deployment(),
		ReviewAppLogin:      reviewAppLogin,
		CommentReviews:      project.CommentReviews,
		RepositoryRenames:   cfg.RepositoryRenames, Hooks: engineHooks(cfg.Hooks, hookPrompts),
		Experiments:  cfg.ExperimentsDeclared(),
		WorkspaceDir: engineWorkspaceDir(cfg),
	}
}

func promptReview(cfg config.Config) prompts.Review {
	if cfg.Projects[cfg.Project].CommentReviews {
		return prompts.ReviewComment
	}
	return prompts.ReviewApprove
}

func composeWorkflow(records record.Store, cfg config.Config, engineCfg workflow.Config, core workflow.CoreDoor, clock func() time.Time, log *slog.Logger) (*workflow.Engine, *admit.Admission, []intake.Handler) {
	if len(cfg.CodexIssues) != 0 {
		records = codexAdmissionRecords{Store: records, cfg: cfg}
	}
	engine := workflow.New(records, engineCfg, log, core)
	admission := workflowAdmission(records, engine, cfg, clock, log)
	return engine, admission, admit.Handlers(records, cfg.Project, engine, admission)
}

func workflowAdmission(records record.Store, engine *workflow.Engine, cfg config.Config, clock func() time.Time, log *slog.Logger) *admit.Admission {
	admission := admit.New(records, engine, cfg.AdmissionCap, cfg.Project, log)
	admission.UseClock(clock)
	admission.UseExperiments(cfg.ExperimentsDeclared())
	admission.UseStalledTreeNotice(cfg.StalledTreeNotice)
	admission.UseWorkerSilence(cfg.WorkerSilence, cfg.WorkerBackground)
	admission.UseP0Bound(cfg.AdmissionP0Bound)
	return admission
}

func engineHooks(hooks []config.Hook, prompts map[string]string) []workflow.Hook {
	if len(hooks) == 0 {
		return nil
	}
	running := make([]workflow.Hook, 0, len(hooks))
	for _, hook := range hooks {
		words := hook.Prompt
		if hook.PromptFile != "" {
			words = prompts[hook.Name]
		}
		running = append(running, workflow.Hook{
			Name: hook.Name, On: hook.On, Moves: hook.Moves, Every: hook.Every,
			Roles: hook.Roles, Prompt: words,
		})
	}
	return running
}
