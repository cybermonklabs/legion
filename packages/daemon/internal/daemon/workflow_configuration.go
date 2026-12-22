package daemon

import (
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// useRankWake lets a committed admission ask wake the reader without blocking the pass.
func (w *workflowRuntime) useRankWake() {
	w.rankWake = make(chan struct{}, 1)
	w.admission.UseRankReads(func() {
		select {
		case w.rankWake <- struct{}{}:
		default:
		}
	})
}

// The boot reads hook prompts before the workflow starts, so the engine needs no file paths.
func engineConfig(cfg config.Config, hookPrompts map[string]string) workflow.Config {
	project := cfg.Projects[cfg.Project]
	return workflow.Config{
		Project: cfg.Project, Steps: cfg.Gates.Steps(),
		Linger: cfg.Linger, ProductionCheckBound: cfg.ProductionCheckBound, WorkerSilence: cfg.WorkerSilence,
		LaunchFailureLimit:  cfg.LaunchFailureLimit,
		ProductionCheckRole: project.ProductionCheck,
		DefaultSteps:        project.RunsByDefault(),
		Deployment:          cfg.Deployment(),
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

// composeWorkflow is the workflow engine over records from engineCfg and the workflow core core
// builds over it (workflow.CoreDoor), its admission from cfg on the daemon's one clock
// (workflowAdmission), and the chain every fact applies through (admit.Handlers): the composition
// openWorkflow boots with. The runtime rig of the kept-facts tests composes its handlers with it
// too, so it runs the daemon's own chain.
func composeWorkflow(records record.Store, cfg config.Config, engineCfg workflow.Config, core workflow.CoreDoor, clock func() time.Time, log *slog.Logger) (*workflow.Engine, *admit.Admission, []intake.Handler) {
	engine := workflow.New(records, engineCfg, log, core)
	admission := workflowAdmission(records, engine, cfg, clock, log)
	return engine, admission, admit.Handlers(records, cfg.Project, engine, admission)
}

// workflowAdmission is the workflow's admission over records and engine, as openWorkflow builds it
// from cfg, on the daemon's one clock. The state's architect-stalled arms are this admission's
// reading (source.architectStalls), so the state fixtures build theirs with it too
// (TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds).
func workflowAdmission(records record.Store, engine *workflow.Engine, cfg config.Config, clock func() time.Time, log *slog.Logger) *admit.Admission {
	admission := admit.New(records, engine, cfg.AdmissionCap, cfg.Project, log)
	// The admission stamps and measures on the same one clock as the engine, so the
	// architect-stalled arms the state serves are judged at the state's own instant.
	admission.UseClock(clock)
	// The project's declared experiments decide what each unit admission records is drawn for.
	// A project whose file writes neither the `memory` block nor an `experiments` key declares
	// the memory experiment all the same, at mode off, whose draw records each new tree at no
	// variant (config.Project.ExperimentsDeclared).
	admission.UseExperiments(cfg.ExperimentsDeclared())
	// `stalled_tree_notice_hours` is the bound the admission pass tells the controller a tree
	// has stopped at: the loader gives six hours to a file that names no key, so the pass
	// always runs under a number somebody chose.
	admission.UseStalledTreeNotice(cfg.StalledTreeNotice)
	// The bounds `worker_silence_minutes` and `worker_background_hours` set are what the tick's
	// silent list is read against (admit's UseWorkerSilence, config.Config.WorkerSilence and
	// config.Config.WorkerBackground).
	admission.UseWorkerSilence(cfg.WorkerSilence, cfg.WorkerBackground)
	// legion.yaml's P0 bound is the bound every pass admits under while no value set while the
	// daemon runs stands (admit's UseP0Bound, config.Config.AdmissionP0Bound).
	admission.UseP0Bound(cfg.AdmissionP0Bound)
	return admission
}

// engineHooks is the deployment's hooks as the engine runs them (workflow.Hook): each hook's own
// words, from the key where it wrote them and from prompts where it named a file instead, so the
// engine reads no file and holds no path. A deployment that configures no hook gets none.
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

// deploymentApps is each role the deployment defines with the App its github_app names: the
// implement App for `implement`, the review App otherwise, review being the setting's default.
// It is the map every reader of a role's App hands appauth.AppRoleFor, which stays the one
// decision.
func deploymentApps(roles []config.Role) appauth.DeploymentApps {
	apps := make(appauth.DeploymentApps, len(roles))
	for _, role := range roles {
		app := appauth.Review
		if role.GitHubApp == config.RoleAppImplement {
			app = appauth.Implement
		}
		apps[role.Name] = app
	}
	return apps
}
