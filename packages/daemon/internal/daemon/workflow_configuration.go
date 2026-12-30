package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) configureTaskWorkflow(cfg config.Config, client *dispatch.HTTPClient) error {
	deployment := cfg.Deployment()
	project := cfg.Projects[cfg.Project]
	var defaults []taskgraph.Role
	for _, step := range project.RunsByDefault() {
		role := deployment.Roles[step.Role]
		together := step.Together || project.DefaultSteps == nil && step.Role == "reviewer"
		defaults = append(defaults, taskgraph.Role{
			Name: step.Role, Agent: step.Key, Type: string(role.Type), Model: role.Model, Together: together,
		})
	}
	w.taskReady = make(chan struct{})
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if err := w.recordEventPriorities(ctx, snapshot, hint); err != nil {
			return err
		}
		return w.applyTaskSnapshot(ctx, snapshot, client, defaults)
	})
	if err != nil {
		return err
	}
	queue.prepare = w.prepareTaskWorkflow
	queue.offerClosedChildCheckNotice = w.offerClosedChildCheckNotice
	queue.lifecycleHandlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	queue.retained = func(ctx context.Context, project string) ([]string, error) {
		importing, err := w.bootStore.PendingTaskWorkflowImports(ctx, project)
		if err != nil {
			return nil, err
		}
		held, err := w.bootStore.HeldTaskIssues(ctx, project)
		if err != nil {
			return nil, err
		}
		slotted, err := store.ReadOnly(ctx, w.pool, "read the project's admitted task issues", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			rows, err := tx.Query(ctx, `select s.issue from slots s join issues i on i.key = s.issue
				where i.project = $1 order by s.index, s.issue`, project)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		})
		return append(append(importing, held...), slotted...), err
	}
	queue.life = w.life
	queue.ready = w.taskReady
	queue.bootPass = w.bootRecord
	w.taskIssues = queue
	w.useTaskAdmission(client)
	return nil
}

// taskAdmissionClient is the part of the Dispatch client that admission's task wiring reads: the
// workflow of an issue and the admission check of a reserved slot.
type taskAdmissionClient interface {
	WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error)
	CheckIssueAdmission(ctx context.Context, key string, revision int64, reservation string, moveToActive bool) (int64, error)
}

var _ taskAdmissionClient = (*dispatch.HTTPClient)(nil)

// useTaskAdmission wires admission to the issue worker and to Dispatch: admission asks the issue
// worker to read each issue it admits, reads Dispatch's workflow of each issue it decides on and
// whether its task work needs a slot, and checks each reserved slot with Dispatch before it grants it.
func (w *workflowRuntime) useTaskAdmission(client taskAdmissionClient) {
	w.admission.UseTaskReader(func(issue string) {
		w.readAdmittedTask(issue)
		w.wakeAdmittedArchitect(issue)
	})
	w.admission.UseTaskAdmission(client.WorkflowSnapshot, w.wakeIssueReconcile)
	w.admission.UseTaskWorkReadiness(w.taskWorkNeedsSlot)
	w.admission.UseTaskWaitOwnership(w.ownsStandingAdmissionWait)
	w.admission.UseTaskGrantFence(func(ctx context.Context, r record.SlotReservation) (int64, error) {
		check := func() (int64, error) {
			return client.CheckIssueAdmission(ctx, r.Issue, r.Revision, r.ID, r.MoveToActive)
		}
		if !r.MoveToActive || r.LocalRevision > r.Revision {
			return check()
		}
		var revision int64
		var cleanupErr error
		err := intake.WriteOwnStatus(ctx, w.pool, w.records, intake.OwnWrite{
			Asker: record.OwnWriteAsker{Issue: r.Issue, ReadingSeq: r.Revision, Status: "in_progress",
				Operation: "legion:admission:" + r.ID},
			RetakesSameWrite: true,
			Send: func(_ record.OwnWriteAsker, _ bool) (bool, error) {
				var err error
				revision, err = check()
				return revision == 0 && err == nil, err
			},
			DropFailed: func(_ record.OwnWriteAsker, err error) { cleanupErr = err },
		})
		return revision, errors.Join(err, cleanupErr)
	})
}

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
	admission.UseStalledTreeNotice(cfg.StalledTreeNotice)
	admission.UseExperiments(cfg.ExperimentsDeclared())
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
