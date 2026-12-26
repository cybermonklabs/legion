package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type TaskWorkflowRollback struct {
	Project string `json:"project"`
	Issues  int    `json:"issues_checked"`
	Reports int    `json:"reports_projected"`
}

type rollbackTaskReport struct {
	launch  record.ReportLaunch
	receipt report.Receipt
}

// PrepareTaskWorkflowRollback holds the daemon's ownership lock without starting any executor.
func PrepareTaskWorkflowRollback(ctx context.Context, cfg config.Config, log *slog.Logger) (TaskWorkflowRollback, error) {
	result := TaskWorkflowRollback{Project: cfg.Project}
	st, err := store.OpenGated(ctx, cfg.PostgresDSN, pg.Gate{Project: cfg.Project}, nil)
	if err != nil {
		return result, err
	}
	defer st.Close()
	held, err := st.TakeProject(ctx, cfg.Project, store.ProjectLockOptions{IdleBound: projectIdleBound, Log: log})
	if err != nil {
		return result, err
	}
	defer held.Release(context.WithoutCancel(ctx))
	if _, paused, err := st.OpenPause(ctx, cfg.Project); err != nil {
		return result, err
	} else if !paused {
		return result, fmt.Errorf("pause %s before projecting task receipts for rollback", cfg.Project)
	}
	client, err := taskRollbackDispatch(ctx, cfg, log)
	if err != nil {
		return result, err
	}
	if err := client.CheckProjectRead(ctx, cfg.Project); err != nil {
		return result, err
	}
	reports, err := taskReportsForRollback(ctx, st.Pool(), client, &result)
	if err != nil || len(reports) == 0 {
		return result, err
	}
	tokens := appauth.New(cfg.GitHubApps, appauth.Options{})
	defer tokens.Close()
	login, err := appLoginsAtBoot(ctx, tokens, cfg.GitHubApps.OneAppForBothRoles, newStartWaits(productionAppCalls()), log)
	if err != nil {
		return result, err
	}
	records := record.NewStore()
	w := &workflowRuntime{records: records, pool: st.Pool()}
	engineCfg := engineConfig(cfg, login, nil)
	if engineCfg.Pods, err = st.PodRecordsOf(cfg.Project); err != nil {
		return result, err
	}
	_, _, handlers := composeWorkflow(records, cfg, engineCfg, w.workflowCore, time.Now, log)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return result, err
	}
	if _, err := st.PG().TakeEpoch(ctx); err != nil {
		return result, err
	}
	apply := api.NewReportCompleter(api.Options{Project: project, Pool: st.Pool(), Record: records, Handlers: handlers,
		Completions: w.runner, Tokens: tokens, RepositoryRenames: cfg.RepositoryRenames, Log: log})
	for _, row := range reports {
		// The same completion key applies receipts already acknowledged to Dispatch and receipts not yet acknowledged.
		row.receipt.Status = report.Accepted
		status, reason, err := apply(ctx, row.launch, row.receipt)
		if err != nil {
			return result, fmt.Errorf("project %s run %s receipt %s: %w", row.receipt.Issue, row.receipt.Run, row.receipt.ID, err)
		}
		if status != report.Applied {
			return result, fmt.Errorf("%s cannot roll back receipt %s for run %s: the original completion writer returned %q %s",
				row.receipt.Issue, row.receipt.ID, row.receipt.Run, status, reason)
		}
		result.Reports++
	}
	return result, nil
}

func taskRollbackDispatch(ctx context.Context, cfg config.Config, log *slog.Logger) (*dispatch.HTTPClient, error) {
	if cfg.DispatchURL == "" {
		return nil, fmt.Errorf("%s has no Dispatch URL for rollback", cfg.Project)
	}
	if cfg.DispatchTokenBroker {
		broker, _, err := tradeBrokerCredential(ctx, cfg, os.Getenv, log)
		if err != nil {
			return nil, err
		}
		return daemonDispatchClient(cfg, cipherclient.NewTokenTransport(broker, http.DefaultTransport), "", log), nil
	}
	token, err := config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile)
	if err != nil {
		return nil, err
	}
	return daemonDispatchClient(cfg, dispatch.BearerTransport(token, nil), "", log), nil
}

func taskReportsForRollback(ctx context.Context, pool store.TxPool, client *dispatch.HTTPClient, result *TaskWorkflowRollback) ([]rollbackTaskReport, error) {
	issues, err := client.ListIssues(ctx, result.Project, nil)
	if err != nil {
		return nil, err
	}
	var reports []rollbackTaskReport
	for _, issue := range issues {
		snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
		if err != nil {
			return nil, err
		}
		result.Issues++
		pending, err := store.ReadTaskWorkflowReports(ctx, pool, issue.Key)
		if err != nil {
			return nil, err
		}
		if snapshot.Plan == nil || !snapshot.Open {
			if len(pending) != 0 {
				return nil, fmt.Errorf("%s cannot roll back while %d original reports still owe a Dispatch receipt", issue.Key, len(pending))
			}
			continue
		}
		stage, err := store.ReadTaskWorkflowImport(ctx, pool, issue.Key)
		if err != nil {
			return nil, err
		}
		mapped, err := retainedReportsForRollback(snapshot, stage)
		if err != nil {
			return nil, err
		}
		for _, queued := range pending {
			if !slices.ContainsFunc(mapped, func(row rollbackTaskReport) bool {
				return row.receipt.ForLaunch(issue.Key, queued.Attempt, queued.Launch, queued.Session) && row.receipt.Facts.SameAs(queued.Facts)
			}) {
				return nil, fmt.Errorf("%s cannot roll back while report for %s launch %d is awaiting its Dispatch receipt", issue.Key, queued.Attempt, queued.Launch)
			}
		}
		reports = append(reports, mapped...)
	}
	return reports, nil
}

func retainedReportsForRollback(snapshot dispatch.WorkflowSnapshot, stage store.TaskWorkflowImportStage) ([]rollbackTaskReport, error) {
	var imported dispatch.TaskWorkflowImport
	if stage.Payload != nil {
		if err := json.Unmarshal(stage.Payload, &imported); err != nil {
			return nil, err
		}
	}
	if !stage.Imported || !sameRollbackPlan(imported.Plan, snapshot.Plan) {
		return nil, fmt.Errorf("%s cannot roll back selected task plan %s: no matching original positional plan; its task workflow remains in Dispatch", snapshot.Issue, snapshot.Plan.ID)
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return nil, err
	}
	var reports []rollbackTaskReport
	for _, current := range snapshot.Attempts {
		attempt := findImportAttempt(imported.Attempts, current.ID)
		if attempt == nil || attempt.Task != current.Task || attempt.TeamRun != current.TeamRun {
			return nil, fmt.Errorf("%s cannot roll back task attempt %s: it has no original positional attempt; its work remains in Dispatch", snapshot.Issue, current.ID)
		}
		for _, l := range current.Launches {
			if !slices.ContainsFunc(attempt.Launches, func(original dispatch.TaskImportLaunch) bool {
				return original.Number == l.Number && original.Session == l.Session
			}) {
				return nil, fmt.Errorf("%s cannot roll back task attempt %s launch %d: it has no original positional launch", snapshot.Issue, current.ID, l.Number)
			}
		}
		if current.Report == nil || attempt.Report != nil || current.Report.Status == report.Historical || current.Report.Status == report.Returned {
			continue
		}
		if current.Report.Status != report.Accepted && current.Report.Status != report.Applied || current.Decision != "pass" && current.Decision != "fail" {
			return nil, fmt.Errorf("%s cannot roll back undecided report %s for attempt %s", snapshot.Issue, current.Report.ID, current.ID)
		}
		i := slices.IndexFunc(source.Runs, func(run store.LegacyTaskRun) bool { return run.ID(snapshot.Issue) == current.ID && run.State == "open" })
		if i < 0 || !slices.ContainsFunc(attempt.Launches, func(original dispatch.TaskImportLaunch) bool {
			return current.Report.ForLaunch(snapshot.Issue, current.ID, original.Number, original.Session)
		}) {
			return nil, fmt.Errorf("%s cannot roll back report %s: it does not match an original launch", snapshot.Issue, current.Report.ID)
		}
		run := source.Runs[i]
		receipt := *current.Report
		if err := verifyImportedReviewInputs(snapshot.Issue, source, stage.Tasks, run, *attempt, receipt.Commit); err != nil {
			return nil, fmt.Errorf("%s cannot roll back receipt %s: %w", snapshot.Issue, receipt.ID, err)
		}
		if err := positionalRollbackFacts(&receipt.Facts, imported.Attempts, *attempt); err != nil {
			return nil, fmt.Errorf("%s report %s: %w", snapshot.Issue, receipt.ID, err)
		}
		reports = append(reports, rollbackTaskReport{
			launch: record.ReportLaunch{Issue: snapshot.Issue, Run: current.ID, Launch: receipt.Launch,
				Claim: run.Claim, Role: run.Role, Session: receipt.Session},
			receipt: receipt,
		})
	}
	return reports, nil
}

func sameRollbackPlan(original *dispatch.TaskImportPlan, current *dispatch.WorkflowPlan) bool {
	if original == nil || current == nil || original.ID != current.ID || original.Generation != current.Generation ||
		original.Source != current.Source || original.Group != current.Group ||
		!sameRollbackValue(original.Version, current.Version) || !sameRollbackValue(original.ArtifactID, current.ArtifactID) ||
		len(original.Tasks) != len(current.Tasks) {
		return false
	}
	for _, task := range original.Tasks {
		i := slices.IndexFunc(current.Tasks, func(other dispatch.WorkflowTask) bool { return other.ID == task.ID })
		if i < 0 {
			return false
		}
		live := current.Tasks[i]
		if task.Role != live.Role || task.BlockID != live.BlockID || task.Type != live.Type ||
			!sameRollbackValue(task.Merges, live.Merges) || !slices.Equal(task.Needs, live.Needs) || !slices.Equal(task.Attests, live.Attests) {
			return false
		}
	}
	return true
}

func sameRollbackValue[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func positionalRollbackFacts(facts *report.Facts, attempts []dispatch.TaskImportAttempt, attempt dispatch.TaskImportAttempt) error {
	if len(facts.FailedTasks) == 0 {
		return nil
	}
	if len(facts.FailedTasks) != 1 || facts.ReturnTo != nil {
		return fmt.Errorf("its named return does not identify one original step")
	}
	var place int
	for _, input := range attempt.Inputs {
		source := findImportAttempt(attempts, input.Attempt)
		if input.Attests && source != nil && source.Task == facts.FailedTasks[0] && source.LegacyTask == attempt.LegacyTask && source.LegacyPlace > 0 {
			if place != 0 {
				return fmt.Errorf("its named return matches several original inputs")
			}
			place = source.LegacyPlace
		}
	}
	if place == 0 {
		return fmt.Errorf("its named return does not match an original input")
	}
	facts.ReturnTo, facts.FailedTasks = &place, nil
	return nil
}
