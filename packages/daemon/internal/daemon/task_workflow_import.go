package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) prepareTaskWorkflow(ctx context.Context, issue string) error {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.pool, issue)
	if err != nil || stage.ID == "" {
		return err
	}
	for stage.PendingRun != "" {
		if err := w.continueImportedRun(ctx, issue, stage); err != nil {
			return err
		}
		stage, err = store.ReadTaskWorkflowImport(ctx, w.pool, issue)
		if err != nil {
			return err
		}
	}
	if stage.Imported {
		return w.forwardTaskWorkflowReports(ctx, issue, stage.Payload)
	}
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		return err
	}
	if stage.Payload == nil {
		team, err := store.ReserveImportedTaskTeam(ctx, w.pool, issue)
		if err != nil {
			return err
		}
		input, gaps, err := w.convertStagedTasks(ctx, issue, team, &stage, source, true)
		for _, gap := range gaps {
			w.log.Warn(uncountedRunGapLine, "issue", issue, "task", gap.Task, "step", gap.Place, "reason", gap.Reason)
		}
		if err != nil {
			return err
		}
		body, err := json.Marshal(input)
		if err != nil {
			return err
		}
		stage.Payload, err = store.KeepTaskWorkflowImport(ctx, w.pool, issue, stage, body)
		if err != nil {
			return err
		}
	}
	input, err := stagedTaskImportInput(ctx, w.pool, issue, stage, source, "")
	if err != nil {
		return err
	}
	processes := source.processes(issue, input)
	if err := w.checkTaskImportArchitect(ctx, issue, processes); err != nil {
		return err
	}
	var receiptBody json.RawMessage
	if input.Plan != nil || input.PersonWait != nil {
		client, ok := w.dispatch.(dispatch.TaskWorkflowImportClient)
		if !ok {
			return fmt.Errorf("task workflow import unavailable for %s", issue)
		}
		receipt, err := client.ImportTaskWorkflow(ctx, issue, stage.Payload)
		if err != nil {
			return err
		}
		var planID string
		if input.Plan != nil {
			planID = input.Plan.ID
		}
		if receipt.ID != stage.ID || receipt.Plan != planID {
			return fmt.Errorf("Dispatch returned another import receipt for %s", issue)
		}
		if err := w.verifyImportedTaskEvidence(ctx, issue, input); err != nil {
			return err
		}
		receiptBody, err = json.Marshal(receipt)
		if err != nil {
			return err
		}
	}
	if err := w.completeTaskImportArchitect(ctx, issue, processes, func(classified []store.ImportedTaskProcess) ([]store.CapturedProcessCustody, error) {
		return store.CompleteTaskWorkflowImportCustody(ctx, w.pool, issue, stage.ID, receiptBody, classified, source.openedUncountedRuns(issue, input)...)
	}); err != nil {
		return err
	}
	return w.forwardTaskWorkflowReports(ctx, issue, stage.Payload)
}

func (w *workflowRuntime) taskImportArchitect(ctx context.Context, issue string, processes []store.ImportedTaskProcess) (*supervise.Machine, func(), bool, error) {
	sup := w.overSupervisor.Load()
	if sup == nil || len(processes) == 0 {
		return nil, nil, false, nil
	}
	architect, err := claim.NewToken(sup.project, issue, claim.RoleArchitect)
	if err != nil {
		return nil, nil, false, err
	}
	if !slices.ContainsFunc(processes, func(p store.ImportedTaskProcess) bool { return p.Claim == string(architect) }) {
		return nil, nil, false, nil
	}
	return sup.MachineOf(ctx, architect)
}

func (w *workflowRuntime) classifyTaskImport(ctx context.Context, c supervise.Claim, processes []store.ImportedTaskProcess) ([]store.ImportedTaskProcess, error) {
	classified := slices.Clone(processes)
	held := store.CapturedClaimOf(c)
	for i := range classified {
		p := &classified[i]
		if p.Claim != string(c.Token) || p.Issue != c.Issue || !held.TreeArchitect {
			continue
		}
		p.ReleaseEnd = store.ReleaseEnd{}
		if held.Answers(*p) && held.ReadsReleaseEnd() {
			end, err := w.releaseEnd(ctx, c, p.Generation)
			if err != nil {
				return nil, err
			}
			p.ReleaseEnd = end
		}
		if held.Custody(*p, p.ReleaseEnd) == store.CapturedProcessWaits {
			return nil, fmt.Errorf("task import of %s waits for the end of released claim %s generation %d: %w", c.Issue, c.Token,
				p.Generation, errReleasedImportWaits)
		}
	}
	return classified, nil
}

func (w *workflowRuntime) checkTaskImportArchitect(ctx context.Context, issue string, processes []store.ImportedTaskProcess) error {
	return w.completeTaskImportArchitect(ctx, issue, processes, func([]store.ImportedTaskProcess) ([]store.CapturedProcessCustody, error) {
		return nil, nil
	})
}

func (w *workflowRuntime) completeTaskImportArchitect(ctx context.Context, issue string, processes []store.ImportedTaskProcess,
	complete func([]store.ImportedTaskProcess) ([]store.CapturedProcessCustody, error)) error {
	machine, unpin, found, err := w.taskImportArchitect(ctx, issue, processes)
	if err != nil {
		return err
	}
	if !found {
		_, err := complete(processes)
		return err
	}
	defer unpin()
	return machine.ImportTaskClaim(func(c supervise.Claim) ([]supervise.ImportedDelivery, error) {
		classified, err := w.classifyTaskImport(ctx, c, processes)
		if err != nil {
			return nil, err
		}
		written, err := complete(classified)
		if err != nil {
			return nil, err
		}
		var bound []supervise.ImportedDelivery
		for i, custody := range written {
			if p := classified[i]; custody == store.CapturedProcessEnded && p.DeliveryID != "" && p.Claim == string(c.Token) && p.Issue == c.Issue {
				bound = append(bound, supervise.ImportedDelivery{ID: p.DeliveryID, Launch: p.TaskLaunch, Proof: p.TaskLaunchProof})
			}
		}
		return bound, nil
	})
}

var errReleasedImportWaits = errors.New("the task import waits for the end of a released claim's process")

func (w *workflowRuntime) releaseEnd(ctx context.Context, c supervise.Claim, generation uint64) (store.ReleaseEnd, error) {
	return store.ReadOnly(ctx, w.pool, "read end evidence for the released task process", func(ctx context.Context, tx pgx.Tx) (store.ReleaseEnd, error) {
		var end store.ReleaseEnd
		releases, err := store.ProjectReleasesAfterLaunchTx(ctx, tx, c.Project, terminalSource, launchEventID(c.Token, generation))
		if err != nil {
			return end, err
		}
		var listing store.ProjectRelease
		var listingView api.ProjectReleaseResponse
		for _, release := range releases {
			view, err := api.ProjectReleaseResponseOf(release)
			if err != nil {
				return end, err
			}
			if end.Stop == store.ReleaseStopNone || end.Stop == store.ReleaseStopOther {
				held := slices.IndexFunc(view.Result.Claims, func(held api.ReleasedClaim) bool {
					return held.Token == c.Token && held.Issue == c.Issue && held.Role == c.Role && held.Session == c.Session
				})
				if held < 0 {
					continue
				}
				end.Stop, listing, listingView = releaseStopOf(view.Result.Claims[held].Ended), release, view
				if end.Stop == store.ReleaseStopOther {
					continue
				}
			}
			if release.EndedBy != store.ProjectReleaseEndedByBoot || release.EndedAt.IsZero() ||
				!slices.ContainsFunc(view.Result.Sandboxes, func(pod api.ReleasedSandbox) bool {
					return pod.Kind == runtime.ProjectSandboxIssue && pod.Issue == c.Issue && pod.Deleted()
				}) {
				continue
			}
			if release.ID != listing.ID && !sameReleaseCluster(listing, listingView, release, c.Issue) {
				if otherReleaseCluster(listing, listingView, release, c.Issue) {
					continue
				}
				started, err := store.IssueStartedAfterTx(ctx, tx, c.Issue, terminalSource, listing.StartedAt)
				if err != nil {
					return end, err
				}
				if started {
					continue
				}
			}
			at := release.FinishedAt
			if at.IsZero() {
				at = release.EndedAt
			}
			end.At = &at
			return end, nil
		}
		return end, nil
	})
}

func sameReleaseCluster(listing store.ProjectRelease, listingView api.ProjectReleaseResponse, later store.ProjectRelease, issue string) bool {
	return listing.Cluster != "" && later.Cluster == listing.Cluster && readIssueSandbox(listingView, issue)
}

func otherReleaseCluster(listing store.ProjectRelease, listingView api.ProjectReleaseResponse, later store.ProjectRelease, issue string) bool {
	return listing.Cluster != "" && later.Cluster != "" && later.Cluster != listing.Cluster && readIssueSandbox(listingView, issue)
}

func readIssueSandbox(view api.ProjectReleaseResponse, issue string) bool {
	return slices.ContainsFunc(view.Result.Sandboxes, func(pod api.ReleasedSandbox) bool {
		return pod.Kind == runtime.ProjectSandboxIssue && pod.Issue == issue
	})
}

func releaseStopOf(ended api.ReleasedClaimEnd) store.ReleaseStop {
	switch ended {
	case "", api.ReleasedClaimStopped:
		return store.ReleaseStopRelease
	case api.ReleasedClaimEnd(supervise.StateQueued):
		return store.ReleaseStopQueued
	}
	return store.ReleaseStopOther
}

func pendingArchitectTaskImport(ctx context.Context, st *store.Store, c supervise.Claim) (bool, error) {
	held := store.CapturedClaimOf(c)
	if !held.TreeArchitect {
		return false, nil
	}
	stages, err := store.PendingTaskImportsForClaim(ctx, st.Pool(), c.Issue, c.Token, c.Session)
	if err != nil {
		return false, err
	}
	for _, stage := range stages {
		processes, err := pendingImportProcesses(ctx, st, c, stage)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(processes, func(p store.ImportedTaskProcess) bool {
			return p.Issue == c.Issue && p.Claim == string(c.Token) && held.Answers(p)
		}) {
			return true, nil
		}
	}
	return false, nil
}

func pendingImportProcesses(ctx context.Context, st *store.Store, c supervise.Claim, stage store.TaskWorkflowImportStage) ([]store.ImportedTaskProcess, error) {
	issue := c.Issue
	var source legacyTaskWorkflow
	var err error
	if stage.Imported {
		err = json.Unmarshal(stage.Legacy, &source)
	} else {
		source, err = decodeTaskImportSource(issue, stage)
	}
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(source.Runs, func(run store.LegacyTaskRun) bool {
		return run.Claim == string(c.Token) && run.State == "open" &&
			(stage.PendingRun == "" || run.ID(issue) == stage.PendingRun)
	}) {
		return nil, nil
	}
	if stage.Imported {
		next, input, err := readTaskImportContinuation(ctx, st, issue, source, stage)
		if err != nil {
			return nil, err
		}
		return continuedTaskProcesses(issue, source, input, next)
	}
	team, err := st.TaskTeamRun(ctx, issue)
	if err != nil {
		return nil, err
	}
	input, err := stagedTaskImportInput(ctx, st.Pool(), issue, stage, source, team)
	if err != nil {
		return nil, err
	}
	return source.processes(issue, input), nil
}

func stagedTaskImportInput(ctx context.Context, pool store.TxPool, issue string, stage store.TaskWorkflowImportStage, source legacyTaskWorkflow,
	team string) (dispatch.TaskWorkflowImport, error) {
	var input dispatch.TaskWorkflowImport
	if stage.Payload != nil {
		if err := json.Unmarshal(stage.Payload, &input); err != nil {
			return input, fmt.Errorf("decode saved import of %s: %w", issue, err)
		}
		return input, nil
	}
	bindings, err := store.ReadLegacyTaskBindings(ctx, pool, issue)
	if err != nil {
		return input, err
	}
	return convertTaskWorkflowReadingSteps(issue, stage, team, source, bindings, nil, nil)
}

const uncountedRunGapLine = "legion task import opened no run of a step the release before left running; the import gives the step no attempt"

// convertStagedTasks works out the import of the issue's staged tasks and writes nothing. Without
// askDispatch it checks a prepared branch only against the store, and leaves its pull request out.
func (w *workflowRuntime) convertStagedTasks(ctx context.Context, issue, team string, stage *store.TaskWorkflowImportStage,
	source legacyTaskWorkflow, askDispatch bool,
) (dispatch.TaskWorkflowImport, []store.UncountedRunGap, error) {
	bindings, err := store.ReadLegacyTaskBindings(ctx, w.pool, issue)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, nil, err
	}
	var readSteps func() ([]report.StepRecord, error)
	if reader, ok := w.dispatch.(dispatch.TaskImportStepReader); askDispatch && ok {
		readSteps = func() ([]report.StepRecord, error) {
			steps, err := reader.ReadTaskImportSteps(ctx, issue)
			if err != nil {
				return nil, fmt.Errorf("read original completed Steps of %s: %w", issue, err)
			}
			return steps, nil
		}
	}
	input, err := convertTaskWorkflowReadingSteps(issue, *stage, team, source, bindings, readSteps, func(from, to string) bool {
		repo, err := ghrepo.Parse("legacy Step repository", from)
		if err != nil {
			return false
		}
		moved, configured := w.renames().MovedTo(repo)
		return configured && strings.EqualFold(moved.String(), to) &&
			strings.EqualFold(w.currentRepository(ctx, repo).String(), to)
	})
	if err != nil {
		return dispatch.TaskWorkflowImport{}, nil, err
	}
	gaps, err := source.UncountedRunGaps(issue, stage.Generation, stage.Tasks)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, nil, err
	}
	err = w.keepPreparedTaskBranches(ctx, issue, team, stage, &input, askDispatch)
	return input, gaps, err
}

// StagedTaskImport is the import that this release makes of an issue's staged tasks.
type StagedTaskImport struct {
	Generation int64
	Source     store.LegacyTaskSource
	Import     dispatch.TaskWorkflowImport
	Gaps       []store.UncountedRunGap
}

// ReadStagedTaskImport converts an issue's staged tasks with the daemon's own functions, as far as the
// store alone decides, and writes nothing. cmd/legion-store-check judges a copy of a store by it.
func ReadStagedTaskImport(ctx context.Context, pool *store.Pool, issue string) (StagedTaskImport, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil || stage.ID == "" || stage.Imported {
		return StagedTaskImport{}, err
	}
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		return StagedTaskImport{}, err
	}
	w := &workflowRuntime{pool: pool}
	input, gaps, err := w.convertStagedTasks(ctx, issue, stage.ID, &stage, source, false)
	return StagedTaskImport{Generation: stage.Generation, Source: source.LegacyTaskSource, Import: input, Gaps: gaps}, err
}

// decodeTaskImportSource reads the retained source of the issue's import, with the run of each step
// the earlier release left running uncounted. The boot of that release opened such a run before this
// release's task workflow existed, so the import keeps the identity that boot gave it.
func decodeTaskImportSource(issue string, stage store.TaskWorkflowImportStage) (legacyTaskWorkflow, error) {
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return legacyTaskWorkflow{}, fmt.Errorf("decode task import source of %s: %w", issue, err)
	}
	opened, err := source.LegacyTaskSource.WithUncountedRuns(issue, stage.Generation, stage.Tasks)
	if err != nil {
		return legacyTaskWorkflow{}, err
	}
	if opened, err = opened.WithFinishedUncountedSteps(issue, stage.Generation, stage.Tasks); err != nil {
		return legacyTaskWorkflow{}, err
	}
	source.LegacyTaskSource = opened.WithUncountedRunStarts()
	for i, run := range source.Runs {
		if run.StartCommit == "" && run.Uncounted && run.Kind == "step" &&
			(run.Role == string(claim.RoleReviewer) || run.Record.Type == "review") {
			source.Runs[i].StartCommit = source.reviewEntryHead(issue, run)
		}
	}
	return source, nil
}

// openedUncountedRuns are the runs decodeTaskImportSource opened that the import gives an attempt.
// Their step_starts rows are written with the import's completion.
func (s legacyTaskWorkflow) openedUncountedRuns(issue string, input dispatch.TaskWorkflowImport) []store.LegacyTaskRun {
	var opened []store.LegacyTaskRun
	for _, run := range s.Runs {
		if run.Uncounted && findImportAttempt(input.Attempts, run.ID(issue)) != nil {
			opened = append(opened, run)
		}
	}
	return opened
}

func (w *workflowRuntime) forwardTaskWorkflowReports(ctx context.Context, issue string, payload json.RawMessage) error {
	pending, err := store.ReadTaskWorkflowReports(ctx, w.pool, issue)
	if err != nil || len(pending) == 0 {
		return err
	}
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return fmt.Errorf("task report submission unavailable for %s", issue)
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(payload, &input); err != nil {
		return fmt.Errorf("read imported launches of %s: %w", issue, err)
	}
	for _, queued := range pending {
		attempt := findImportAttempt(input.Attempts, queued.Attempt)
		if attempt == nil {
			return fmt.Errorf("report of %s has no imported attempt %s", issue, queued.Attempt)
		}
		launch := slices.IndexFunc(attempt.Launches, func(l dispatch.TaskImportLaunch) bool {
			return l.Number == queued.Launch && l.Session == queued.Session
		})
		if launch < 0 {
			return fmt.Errorf("report of %s attempt %s has no imported launch %d", issue, queued.Attempt, queued.Launch)
		}
		facts, err := importedLegacyReportFacts(input.Attempts, *attempt, queued.Facts)
		if err != nil {
			return err
		}
		write := report.Submission{
			Launch: queued.Launch, BindingID: attempt.Launches[launch].BindingID, Session: queued.Session, Facts: facts,
		}
		receipt, err := client.SubmitRunReport(ctx, issue, queued.Attempt, write)
		if err != nil {
			receipt, err = existingLegacyReport(ctx, client, issue, queued, facts, err)
			if err != nil {
				if noticeErr := api.KeepForwardReportRefusal(context.WithoutCancel(ctx), w.pool, w.records, issue, queued.Attempt, write, err, w.clockNow().UTC()); noticeErr != nil {
					return errors.Join(err, fmt.Errorf("queue the report refusal for the architect: %w", noticeErr))
				}
				return err
			}
		}
		if !receipt.Facts.SameAs(facts) && !receipt.Facts.SameAs(queued.Facts) {
			return fmt.Errorf("Dispatch returned different report facts for %s launch %d", queued.Attempt, queued.Launch)
		}
		if err := store.CompleteTaskWorkflowReport(ctx, w.pool, issue, queued, receipt); err != nil {
			return err
		}
	}
	return nil
}

func importedLegacyReportFacts(attempts []dispatch.TaskImportAttempt, attempt dispatch.TaskImportAttempt, facts report.Facts) (report.Facts, error) {
	if facts.ReturnTo == nil {
		return facts, nil
	}
	place := *facts.ReturnTo
	facts.ReturnTo = nil
	var target *dispatch.TaskImportAttempt
	for _, input := range attempt.Inputs {
		if !input.Attests {
			continue
		}
		source := findImportAttempt(attempts, input.Attempt)
		if source == nil {
			return facts, fmt.Errorf("legacy report of attempt %s names missing input attempt %s", attempt.ID, input.Attempt)
		}
		if source.LegacyTask != attempt.LegacyTask || source.LegacyPlace != place {
			continue
		}
		if target != nil {
			return facts, fmt.Errorf("legacy report of attempt %s has more than one input at step %d", attempt.ID, place)
		}
		target = source
	}
	if target == nil {
		return facts, fmt.Errorf("legacy report of attempt %s sent work to an unmapped step %d", attempt.ID, place)
	}
	facts.FailedTasks = []string{target.Task}
	return facts, nil
}

func existingLegacyReport(ctx context.Context, client dispatch.RunReports, issue string, queued store.StagedTaskWorkflowReport, submitted report.Facts, submitErr error) (report.Receipt, error) {
	var httpErr *dispatch.Error
	if !errors.As(submitErr, &httpErr) || httpErr.Status != http.StatusConflict {
		return report.Receipt{}, submitErr
	}
	held, err := client.RunReport(ctx, issue, queued.Attempt)
	if err != nil || !held.ForLaunch(issue, queued.Attempt, queued.Launch, queued.Session) ||
		(!held.Facts.SameAs(submitted) && !held.Facts.SameAs(queued.Facts)) {
		return report.Receipt{}, submitErr
	}
	return held, nil
}

type legacyTaskWorkflow struct {
	store.LegacyTaskSource
	Issue struct {
		Repo       string `json:"repo"`
		GitHubRepo string `json:"github_repo"`
	} `json:"issue"`
	PersonWait   *dispatch.TaskImportPersonWait `json:"person_wait"`
	PlanVersions []struct {
		Generation int64     `json:"generation"`
		Version    int       `json:"version"`
		Source     string    `json:"source"`
		Artifact   string    `json:"artifact_id"`
		GivenAt    time.Time `json:"given_at"`
	} `json:"plan_versions"`
	Experiments  []record.Assignment `json:"experiments"`
	Attestations []struct {
		Generation int64  `json:"generation"`
		Task       string `json:"task"`
		Attester   string `json:"attester"`
		Position   int    `json:"position"`
		Entry      int64  `json:"entry"`
		SourceHead string `json:"source_head"`
	} `json:"attestations"`
	PullRequests []legacyPullRequest `json:"pull_requests"`
}

// legacyPullRequest is a pull_requests row the release before kept for the issue.
type legacyPullRequest struct {
	Repo          string     `json:"repo"`
	Number        int        `json:"number"`
	Branch        string     `json:"branch"`
	HeadSHA       string     `json:"head_sha"`
	HeadUpdatedAt *time.Time `json:"head_updated_at"`
	State         string     `json:"state"`
}

type legacyTaskDefinition struct {
	dispatch.WorkflowTask
	Body       string `json:"body"`
	Generation int64  `json:"generation"`
	LegacyTask string `json:"legacy_task"`
	Place      int    `json:"legacy_place"`
	Kind       string `json:"legacy_kind"`
	Stopped    bool   `json:"stopped"`
}

type importedTaskRun struct {
	run        store.LegacyTaskRun
	task       legacyTaskDefinition
	historical bool
}

func convertTaskWorkflowReadingSteps(issue string, stage store.TaskWorkflowImportStage, team string, source legacyTaskWorkflow,
	bindings []store.LegacyTaskBinding, readSteps func() ([]report.StepRecord, error), confirmedRename func(from, to string) bool,
) (dispatch.TaskWorkflowImport, error) {
	var all []legacyTaskDefinition
	if err := json.Unmarshal(stage.Tasks, &all); err != nil {
		return dispatch.TaskWorkflowImport{}, fmt.Errorf("decode staged tasks of %s: %w", issue, err)
	}
	generation := int64(0)
	for _, task := range all {
		generation = max(generation, task.Generation)
	}
	plan := dispatch.TaskImportPlan{WorkflowPlan: dispatch.WorkflowPlan{
		ID: importUUID(stage.ID, "plan"), Generation: max(stage.Generation, 1), Source: "default",
	}}
	for _, version := range source.PlanVersions {
		if version.Generation == generation && version.Source == "owner" {
			plan.Source, plan.ArtifactID, plan.Version = version.Source, new(version.Artifact), new(version.Version)
		}
	}
	assigned := experiment.GroupOf(source.Experiments)
	if assigned.Plan != "owner-alone" || assigned.OwnerAlone() {
		plan.Group = assigned.Plan
	}
	definitions := make(map[legacyTaskPlace]legacyTaskDefinition)
	selected := make(map[string]legacyTaskDefinition)
	selectedByBlock := make(map[string]string)
	input := dispatch.TaskWorkflowImport{ID: stage.ID, TeamRun: team, Attempts: []dispatch.TaskImportAttempt{}, PersonWait: source.PersonWait}
	if input.PersonWait != nil {
		input.PersonWait.ID = importUUID(stage.ID, "person wait/"+input.PersonWait.AskID)
	}
	for _, task := range all {
		if task.Generation != generation {
			continue
		}
		task.Kind = "step"
		definitions[legacyTaskPlace{task.LegacyTask, task.Kind, task.Place}] = task
		selected[task.ID] = task
		if task.ID == task.LegacyTask && task.BlockID != "" {
			selectedByBlock[task.BlockID] = task.ID
		}
		plan.Tasks = append(plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: task.WorkflowTask, Text: task.Body})
		if task.Stopped {
			input.Stopped = append(input.Stopped, task.ID)
		}
	}
	input.Plan = &plan
	selectedWork := func(task, block string) string {
		if block != "" {
			return selectedByBlock[block]
		}
		if definition, found := selected[task]; found && definition.LegacyTask == task && definition.BlockID == "" &&
			plan.Source == "default" && task == stepplan.DefaultTask {
			return definition.ID
		}
		return ""
	}
	normalized, err := source.WithDeliveredWork(issue, stage.Generation, selectedWork, readSteps, bindings, confirmedRename)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	source.LegacyTaskSource = normalized
	source.Runs = source.walkedStepResults(stage.Generation, all)
	live, err := source.LiveTaskLaunches(issue, stage.Generation, bindings)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	queued, err := source.QueuedTaskRuns(issue)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	latest := make(map[string]int)
	current := make(map[string]int)
	owned := make(map[string]string)
	var converted []importedTaskRun
	for _, run := range source.Runs {
		id := run.ID(issue)
		binding, serves := live[id]
		_, waits := queued[id]
		historical := run.Generation < stage.Generation && !serves && !waits && hasEarlierWorkReport(run)
		if !run.Counted() || run.Generation != stage.Generation && !serves && !waits && !historical {
			continue
		}
		key := legacyTaskPlace{run.Task, run.Kind, run.Place}
		task, found := definitions[key]
		if run.Kind == "step" && (serves || waits) {
			selectedID, stopped, err := source.SelectedTaskForRun(issue, stage.Tasks, stage.Generation, run)
			if err != nil {
				return dispatch.TaskWorkflowImport{}, err
			}
			if stopped {
				continue
			}
			task, found = selected[selectedID]
		}
		if historical {
			task, found = selected[selectedWork(run.Task, run.BlockID)]
			if !found {
				continue
			}
		}
		if task.Stopped && run.State == "open" {
			continue
		}
		if !found {
			switch run.Kind {
			case "retro", "merge":
				role := "retro"
				if run.Kind == "merge" {
					role = "merger"
				}
				task = legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{
					ID: "converted-" + importUUID(stage.ID, run.Kind+"/"+run.Task), Role: role, Needs: []string{}, Merges: new(false),
				}, LegacyTask: run.Task, Kind: run.Kind, Place: run.Place}
				definitions[key] = task
				input.Plan.Tasks = append(input.Plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: task.WorkflowTask})
			default:
				continue
			}
		}
		attempt := dispatch.TaskImportAttempt{
			ID: id, Task: task.ID, TeamRun: team, StartedAt: run.StartedAt,
			PlanVersion: run.PlanVersion, Type: run.Record.Type, Model: run.Record.Model,
			LegacyTask: run.Task, LegacyPlace: run.Place,
		}
		if _, err := uuid.Parse(attempt.ID); err != nil {
			return dispatch.TaskWorkflowImport{}, fmt.Errorf("the retained run of %s has invalid identity %q: %w", issue, attempt.ID, err)
		}
		if run.Kind == "step" && run.Role != string(claim.RoleArchitect) {
			attempt.Role = run.Role
		}
		if previous, found := latest[task.ID]; found && !historical {
			attempt.Previous = input.Attempts[previous].ID
		}
		if serves || waits {
			if other := owned[task.ID]; other != "" && other != id {
				return dispatch.TaskWorkflowImport{}, fmt.Errorf("%w: selected task %s of %s owns runs %s and %s", store.ErrRetainedTaskInput, task.ID, issue, other, id)
			}
			owned[task.ID] = id
		}
		if owner := owned[task.ID]; !historical && (owner == "" || owner == id) {
			if previous, found := current[task.ID]; found {
				input.Attempts[previous].Current = false
			}
			attempt.Current = true
			current[task.ID] = len(input.Attempts)
		}
		attempt.Launches = source.launches(attempt.ID, issue, task, run, bindings, binding)
		attempt.Report, attempt.Decision = legacyResult(issue, attempt, run)
		if historical && (attempt.Report == nil || attempt.Report.Session != run.Record.Session) {
			continue
		}
		if attempt.Report == nil && run.State == "open" {
			attempt.Report, attempt.Decision = source.partialGroupReport(issue, run, attempt)
			if attempt.Report == nil && attempt.Current && run.Generation == stage.Generation {
				source.keepApprovedReview(issue, task, run, &attempt)
			}
		}
		if run.Wait != nil && run.Wait.EndedAt == nil && serves {
			input.Waits = append(input.Waits, dispatch.TaskImportWait{
				ID: run.Wait.ID, Attempt: attempt.ID, Session: run.Wait.Session, WakeAt: run.Wait.WakeAt, WaitingOn: run.Wait.WaitingOn,
			})
		}
		if !historical {
			latest[task.ID] = len(input.Attempts)
		}
		input.Attempts = append(input.Attempts, attempt)
		converted = append(converted, importedTaskRun{run: run, task: task, historical: historical})
	}
	completed := make(map[string]bool)
	for _, task := range source.Tasks {
		if task.Generation == generation && task.EndedUnmerged && task.State == "done" && task.PassedHead == "" {
			completed[task.Task] = true
		}
	}
	for _, task := range all {
		if _, hasAttempt := latest[task.ID]; task.Generation == generation && completed[task.LegacyTask] && !hasAttempt {
			input.CompletedWithoutCommit = append(input.CompletedWithoutCommit, task.ID)
		}
	}
	for i, row := range converted {
		attempt := &input.Attempts[i]
		if attempt.Current && attempt.Report == nil && row.run.Generation == stage.Generation {
			source.keepCompletedPlanner(issue, plan.Version, row, attempt, bindings)
		}
		if !row.historical {
			attempt.Inputs = source.inputs(i, row, converted, input.Attempts)
		}
		if row.run.Kind == "merge" && row.run.State == "open" && input.Attempts[i].Current {
			for p := range input.Plan.Tasks {
				task := &input.Plan.Tasks[p]
				if task.ID == row.task.ID {
					task.Repository, task.PullRequest = row.run.PRRepo, row.run.PRNumber
					break
				}
			}
		}
	}
	source.selectEarlierImportResults(converted, input.Attempts, source.latestTaskWork(stage.Generation, selectedWork))
	if len(input.Plan.Tasks) == 0 {
		input.Plan = nil
	}
	return input, nil
}

func (s legacyTaskWorkflow) latestTaskWork(generation int64, selected func(task, block string) string) map[string]int64 {
	latest := make(map[string]int64)
	remember := func(task, block string, workGeneration int64) {
		if id := selected(task, block); id != "" {
			latest[id] = max(latest[id], workGeneration)
		}
	}
	for _, task := range s.Tasks {
		if task.Generation < generation && task.PassedHead != "" && task.MatchesWorkBlock(task.Task, task.BlockID) {
			remember(task.Task, task.BlockID, task.Generation)
		}
	}
	for _, run := range s.Runs {
		earlierResult := run.Generation < generation && run.CountedWorkStep() &&
			(run.Record.Result == "passed" || run.Record.Result == "failed" || run.AmbiguousCompletion)
		if run.FailedWork || earlierResult && s.HasOriginalWorkBlock(run) {
			remember(run.Task, run.BlockID, run.Generation)
		}
	}
	return latest
}

func (s legacyTaskWorkflow) selectEarlierImportResults(runs []importedTaskRun, attempts []dispatch.TaskImportAttempt, generations map[string]int64) {
	results := make(map[string]int)
	for i, attempt := range attempts {
		if attempt.Current && attempt.Report != nil {
			results[attempt.Task] = -1
			continue
		}
		if !runs[i].historical || runs[i].run.Generation != generations[attempt.Task] || attempt.Current || attempt.Decision != "pass" ||
			attempt.Report == nil || attempt.Report.HandoffID == "" || attempt.Report.PullRequest == nil {
			continue
		}
		run := runs[i].run
		if !slices.ContainsFunc(s.Tasks, func(task store.LegacyTaskState) bool {
			return task.Generation == run.Generation && task.MatchesWorkBlock(run.Task, run.BlockID) &&
				task.State == "done" && task.PassedHead == attempt.Report.Commit
		}) {
			continue
		}
		if _, seen := results[attempt.Task]; seen {
			results[attempt.Task] = -1
		} else {
			results[attempt.Task] = i
		}
	}
	for _, i := range results {
		if i >= 0 {
			attempts[i].Result = true
		}
	}
}

func hasEarlierWorkReport(run store.LegacyTaskRun) bool {
	if !run.CountedWorkStep() || run.State != "closed" && run.State != "ended" ||
		run.Record.Result != "passed" && run.Record.Result != "failed" ||
		run.Record.Session == "" || run.PRRepo == "" || run.PRNumber <= 0 {
		return false
	}
	if run.Record.ReturnTo != nil && (run.Record.Result != "failed" ||
		run.Role != string(claim.RoleImplementer) || *run.Record.ReturnTo != run.Place) {
		return false
	}
	head := cmp.Or(run.EndCommit, run.Record.EndCommit)
	if !commitid.Valid(head) || run.Record.EndCommit != "" && run.Record.EndCommit != head {
		return false
	}
	handoff, err := uuid.Parse(run.Record.Report)
	return err == nil && handoff != uuid.Nil
}

type legacyTaskPlace struct {
	Task  string
	Kind  string
	Place int
}

func importUUID(id, part string) string {
	return uuid.NewSHA1(uuid.MustParse(id), []byte(part)).String()
}

func (s legacyTaskWorkflow) inputs(index int, row importedTaskRun, converted []importedTaskRun, attempts []dispatch.TaskImportAttempt) []dispatch.WorkflowInput {
	var inputs []dispatch.WorkflowInput
	refs := slices.Concat(row.task.Needs, row.task.Attests)
	for _, id := range refs {
		if slices.ContainsFunc(inputs, func(input dispatch.WorkflowInput) bool {
			return findImportAttempt(attempts, input.Attempt).Task == id
		}) {
			continue
		}
		attests := slices.Contains(row.task.Attests, id)
		var best *int
		for j, candidate := range converted {
			if j == index || candidate.historical || candidate.task.ID != id || candidate.run.Record.Result != "passed" || !runPreceded(candidate.run, row.run) {
				continue
			}
			if attests && !s.hasAttestationInput(row.run, candidate.run) {
				continue
			}
			if best == nil || runPreceded(converted[*best].run, candidate.run) {
				best = new(j)
			}
		}
		if best != nil {
			inputs = append(inputs, dispatch.WorkflowInput{Attempt: attempts[*best].ID, Attests: attests})
		}
	}
	return inputs
}

// runPreceded reports whether earlier started no later than later did. A run of a step the release
// before ran before it counted starts kept no start, only the moment its phase row completed and the
// moment that row's entry was raised: it precedes a run that started after it
// completed, and a run that entered after another completed follows that one.
func runPreceded(earlier, later store.LegacyTaskRun) bool {
	at, start := cmp.Or(earlier.StartedAt, earlier.Record.EndedAt), cmp.Or(later.StartedAt, later.EnteredAt)
	return at != nil && start != nil && !at.After(*start)
}

func (s legacyTaskWorkflow) hasAttestationInput(check, input store.LegacyTaskRun) bool {
	for _, a := range s.Attestations {
		if a.Generation == check.Generation && a.Task == input.Task && a.Attester == check.Task && a.Position == check.Place && a.Entry == check.Entry {
			return a.SourceHead != "" && a.SourceHead == cmp.Or(input.EndCommit, input.Record.EndCommit)
		}
	}
	return check.StartCommit != "" && check.StartCommit == cmp.Or(input.EndCommit, input.Record.EndCommit)
}

// reviewEntryHead returns the head an uncounted review entered on, when one open pull request
// of the issue's repository and review branch had already reached that head.
func (s legacyTaskWorkflow) reviewEntryHead(issue string, check store.LegacyTaskRun) string {
	repository := cmp.Or(s.Issue.GitHubRepo, s.Issue.Repo)
	if repository == "" || check.StartedAt == nil ||
		check.PRRepo != "" && !strings.EqualFold(check.PRRepo, repository) {
		return ""
	}
	branch := cmp.Or(check.Branch, claim.IssueBranch(issue))
	var open *legacyPullRequest
	for i, pull := range s.PullRequests {
		if pull.State != "open" || pull.Branch != branch || !strings.EqualFold(pull.Repo, repository) ||
			check.PRNumber != 0 && pull.Number != check.PRNumber {
			continue
		}
		if open != nil {
			return ""
		}
		open = &s.PullRequests[i]
	}
	if open == nil || !commitid.Valid(open.HeadSHA) || open.HeadUpdatedAt == nil ||
		open.HeadUpdatedAt.After(*check.StartedAt) {
		return ""
	}
	return open.HeadSHA
}

func (s legacyTaskWorkflow) placement(issue string, task legacyTaskDefinition, run store.LegacyTaskRun) *report.Placement {
	place := &report.Placement{Workspace: "issue", PlaceKey: run.Branch,
		Repository: cmp.Or(run.PRRepo, s.Issue.GitHubRepo, s.Issue.Repo), Revision: run.StartCommit, PullRequest: run.PRNumber}
	if run.Branch != "" && run.Branch != claim.IssueBranch(issue) {
		place.Workspace = "worktree"
	}
	if place.PlaceKey == "" {
		// The release before kept no branch of a task's own: a run with none worked its issue's own copy,
		// on the issue's branch. That branch is the key Dispatch holds an imported issue launch to
		// (workflowstore.TaskWorkflow.validateContinuingLaunch), and the key issueOwnPlace reads as the
		// issue's copy when the run's session comes back.
		place.PlaceKey = claim.IssueBranch(issue)
	}
	return place
}

func (s legacyTaskWorkflow) launches(id, issue string, task legacyTaskDefinition, run store.LegacyTaskRun, bindings []store.LegacyTaskBinding, serving store.LegacyTaskBinding) []dispatch.TaskImportLaunch {
	place := s.placement(issue, task, run)
	var launches []dispatch.TaskImportLaunch
	for _, b := range bindings {
		if b.Run == id && b.Given && b.Claim == run.Claim && b.ID != serving.ID {
			launches = append(launches, dispatch.TaskImportLaunch{BindingID: b.ID, WorkflowLaunch: dispatch.WorkflowLaunch{
				Number: b.Number, Session: b.Session, Retired: true, Agent: run.Claim, Placement: place,
			}})
		}
	}
	if serving.Run != "" {
		bindingID := serving.ID
		if bindingID == "" {
			bindingID = importUUID(id, fmt.Sprintf("launch/%d", serving.Number))
		}
		launches = append(launches, dispatch.TaskImportLaunch{BindingID: bindingID, WorkflowLaunch: dispatch.WorkflowLaunch{
			Number: serving.Number, Session: serving.Session, Agent: run.Claim, Placement: place,
		}})
	}
	if len(launches) == 0 && (run.Record.Result == "passed" || run.Record.Result == "failed") {
		launches = append(launches, dispatch.TaskImportLaunch{BindingID: importUUID(id, "legacy report"), WorkflowLaunch: dispatch.WorkflowLaunch{
			Number: 1, Session: run.Record.Session, Retired: true, Agent: run.Claim, Placement: place,
		}})
	}
	return launches
}

// walkedStepResults restores the pass of an ended run whose start was counted but whose result
// was sent to Dispatch alone. WithFinishedUncountedSteps handles steps with no counted run.
func (s legacyTaskWorkflow) walkedStepResults(generation int64, steps []legacyTaskDefinition) []store.LegacyTaskRun {
	runs := slices.Clone(s.Runs)
	for _, task := range s.Tasks {
		if task.Generation != generation || task.State != "running" || task.RunningKind != "step" {
			continue
		}
		for place := 1; place < task.Position; place++ {
			i := slices.IndexFunc(steps, func(step legacyTaskDefinition) bool {
				return step.Generation == generation && step.LegacyTask == task.Task && step.Place == place
			})
			if i < 0 || steps[i].Stopped {
				continue
			}
			latest := -1
			for j, run := range runs {
				if run.Kind == "step" && run.Generation == generation && run.Task == task.Task && run.Place == place &&
					(latest < 0 || run.Starts > runs[latest].Starts) {
					latest = j
				}
			}
			if latest < 0 {
				continue
			}
			run := &runs[latest]
			if run.State != "ended" || run.Record.Result != "" || run.StartedAt == nil {
				continue
			}
			role := steps[i].Role
			if steps[i].Agent == "owner" {
				role = string(claim.RoleArchitect)
			}
			if run.Role != role {
				continue
			}
			row, found := s.FinishedPhase(task.Task, place, role)
			if found && row.Claim == run.Claim && row.Commit != "" && !row.CompletedAt.Before(*run.StartedAt) {
				passWalkedStep(run, row)
			}
		}
	}
	return runs
}

// passWalkedStep gives run the pass its step's completed phase row kept: the handoff commit it ended
// at, and the session and the handoff record the row names where the run names none.
func passWalkedStep(run *store.LegacyTaskRun, row store.LegacyTaskPhaseReport) {
	run.Record.Result, run.Record.EndCommit = "passed", row.Commit
	run.Record.Session = cmp.Or(run.Record.Session, row.Session)
	if handoff, err := uuid.Parse(row.Handoff); err == nil && handoff != uuid.Nil && run.Record.Report == "" {
		run.Record.Report = handoff.String()
	}
}

func (s legacyTaskWorkflow) partialGroupReport(issue string, run store.LegacyTaskRun, attempt dispatch.TaskImportAttempt) (*report.Receipt, string) {
	if run.Kind != "step" || run.StartedAt == nil {
		return nil, ""
	}
	inGroup := slices.IndexFunc(s.Tasks, func(task store.LegacyTaskState) bool {
		return task.Generation == run.Generation && task.Task == run.Task && slices.Contains(task.JoinReported, run.Place)
	})
	if inGroup < 0 {
		return nil, ""
	}
	for _, p := range s.Phases {
		if p.Task != run.Task || p.Place != run.Place || p.Claim != run.Claim || p.CompletedAt == nil ||
			p.CompletedAt.Before(*run.StartedAt) || p.Handoff == "" {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Session != p.Session || p.Session == "" {
				continue
			}
			receipt := &report.Receipt{
				ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID, Launch: launch.Number,
				Session: p.Session, HandoffID: p.Handoff, HandoffVersion: p.Version, Status: report.Applied,
				Facts: report.Facts{Summary: p.Summary, Body: p.Body, Verdict: p.Verdict, Commit: p.Commit},
			}
			decision := ""
			if p.Verdict == "fail" && s.Tasks[inGroup].JoinReturnTo > 0 {
				receipt.ReturnTo = new(s.Tasks[inGroup].JoinReturnTo)
			} else if p.Verdict == "" {
				decision = "waiting"
			}
			return receipt, decision
		}
	}
	return nil, ""
}

func (s legacyTaskWorkflow) keepCompletedPlanner(issue string, version *int, row importedTaskRun, attempt *dispatch.TaskImportAttempt, bindings []store.LegacyTaskBinding) {
	run, task := row.run, row.task
	if run.Kind != "step" || run.State != "ended" || run.Role != string(claim.RolePlanner) ||
		task.Role != run.Role || task.Generation != run.Generation || version == nil ||
		run.PlanVersion == nil || *version <= 0 ||
		run.Task == "" || run.Place <= 0 || run.Claim == "" || run.Entry <= 0 ||
		run.StartedAt == nil || run.StartedAt.IsZero() || run.EndCommit != "" ||
		run.Record.EndCommit != "" || run.Record.Result != "" || run.Record.ReturnTo != nil {
		return
	}
	var handoff *store.LegacyTaskPhaseReport
	for i := range s.Phases {
		p := &s.Phases[i]
		if p.Task != run.Task || p.Place != run.Place || p.Role != run.Role || p.Claim != run.Claim ||
			(p.Entry != 0 && p.Entry != run.Entry) || p.CompletedAt == nil || p.CompletedAt.Before(*run.StartedAt) {
			continue
		}
		if handoff != nil {
			return
		}
		handoff = p
	}
	if handoff == nil || handoff.Version <= 0 || handoff.Commit != "" || handoff.Verdict != "" ||
		handoff.Session == "" || strings.TrimSpace(handoff.Summary) == "" || report.ValidateBody(handoff.Body) != nil ||
		run.Record.Session != "" && run.Record.Session != handoff.Session ||
		run.Record.Report != "" && run.Record.Report != handoff.Handoff {
		return
	}
	if *run.PlanVersion != *version && !s.plannerSelectedOwnerPlan(run, *version, *handoff.CompletedAt) {
		return
	}
	handoffID, err := uuid.Parse(handoff.Handoff)
	if err != nil || handoffID == uuid.Nil {
		return
	}
	if slices.ContainsFunc(s.Runs, func(other store.LegacyTaskRun) bool {
		if other.Starts <= 0 || other.Generation != run.Generation || other.Task != run.Task ||
			other.Kind != run.Kind || other.Place != run.Place || other.ID(issue) == attempt.ID {
			return false
		}
		if other.Starts >= run.Starts {
			return true
		}
		return other.Role == run.Role && other.Claim == run.Claim &&
			(other.StartedAt == nil || !other.StartedAt.After(*handoff.CompletedAt)) &&
			(handoff.Entry == 0 || other.Entry == handoff.Entry)
	}) {
		return
	}
	var launch uint64
	for _, held := range attempt.Launches {
		if held.Session != handoff.Session || !held.Retired {
			continue
		}
		if launch != 0 {
			return
		}
		launch = held.Number
	}
	for _, b := range bindings {
		if b.Run == attempt.ID && (launch == 0 || b.Number > launch) {
			return
		}
	}
	if launch == 0 {
		if len(attempt.Launches) != 0 {
			return
		}
		launch = 1
		attempt.Launches = append(attempt.Launches, dispatch.TaskImportLaunch{
			BindingID: importUUID(attempt.ID, "legacy report"),
			WorkflowLaunch: dispatch.WorkflowLaunch{
				Number: launch, Session: handoff.Session, Retired: true, Agent: run.Claim, Placement: s.placement(issue, task, run),
			},
		})
	}
	attempt.Report = &report.Receipt{
		ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID, Launch: launch,
		Session: handoff.Session, HandoffID: handoff.Handoff, HandoffVersion: handoff.Version, Status: report.Applied,
		Facts: report.Facts{Summary: handoff.Summary, Body: handoff.Body},
	}
	attempt.Decision = "pass"
}

func (s legacyTaskWorkflow) plannerSelectedOwnerPlan(run store.LegacyTaskRun, selected int, completed time.Time) bool {
	if *run.PlanVersion != 0 {
		return false
	}
	var defaultAtStart, ownerAtHandoff bool
	for _, plan := range s.PlanVersions {
		if plan.Generation != run.Generation {
			continue
		}
		switch plan.Source {
		case "default":
			if plan.Version == 0 && plan.Artifact == "" && !plan.GivenAt.IsZero() && !plan.GivenAt.After(*run.StartedAt) {
				defaultAtStart = true
			}
		case "owner":
			if plan.GivenAt.After(completed) {
				continue
			}
			if ownerAtHandoff || plan.Version != selected || plan.Artifact == "" || !plan.GivenAt.After(*run.StartedAt) {
				return false
			}
			ownerAtHandoff = true
		}
	}
	return defaultAtStart && ownerAtHandoff
}

func (s legacyTaskWorkflow) keepApprovedReview(issue string, task legacyTaskDefinition, run store.LegacyTaskRun, attempt *dispatch.TaskImportAttempt) {
	if run.Kind != "step" || run.Role != "reviewer" || run.StartedAt == nil || run.Entry <= 0 ||
		run.PRRepo == "" || run.PRNumber <= 0 || !commitid.Valid(run.StartCommit) ||
		!strings.EqualFold(run.PRRepo, cmp.Or(s.Issue.GitHubRepo, s.Issue.Repo)) {
		return
	}
	for _, p := range s.Phases {
		if p.Role != run.Role || p.Task != run.Task || p.Place != run.Place || p.Claim != run.Claim ||
			p.CompletedAt == nil || p.CompletedAt.Before(*run.StartedAt) || p.Handoff == "" ||
			p.Version <= 0 || p.Session == "" || p.Body == "" || p.Verdict != "" || p.Commit != run.StartCommit {
			continue
		}
		if p.Entry != run.Entry && (p.Entry != 0 || slices.ContainsFunc(s.Runs, func(other store.LegacyTaskRun) bool {
			return other.Starts > 0 && other.Generation == run.Generation && other.Task == run.Task &&
				other.Kind == run.Kind && other.Place == run.Place && other.ID(issue) != attempt.ID
		})) {
			continue
		}
		d := p.Decision
		if d == nil || d.State != "approved" || d.Refused != "" || d.ReviewID <= 0 || d.Head != p.Commit ||
			d.PullRequest == nil || !strings.EqualFold(d.PullRequest.Repo, run.PRRepo) || d.PullRequest.Number != run.PRNumber {
			return
		}
		if len(attempt.Launches) == 0 {
			attempt.Launches = append(attempt.Launches, dispatch.TaskImportLaunch{
				BindingID: importUUID(attempt.ID, "legacy report"),
				WorkflowLaunch: dispatch.WorkflowLaunch{
					Number: 1, Session: p.Session, Retired: true, Agent: run.Claim, Placement: s.placement(issue, task, run),
				},
			})
		}
		for i := len(attempt.Launches) - 1; i >= 0; i-- {
			launch := attempt.Launches[i]
			if launch.Session == p.Session {
				attempt.LegacyReviewID = d.ReviewID
				attempt.Report = &report.Receipt{
					ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID, Launch: launch.Number,
					Session: p.Session, HandoffID: p.Handoff, HandoffVersion: p.Version, Status: report.Historical,
					Facts: report.Facts{Summary: p.Summary, Body: p.Body, Verdict: "pass", Commit: p.Commit,
						PullRequest: &report.ResultPullRequest{Repository: run.PRRepo, Number: run.PRNumber}},
				}
				return
			}
		}
		return
	}
}

func legacyResult(issue string, attempt dispatch.TaskImportAttempt, run store.LegacyTaskRun) (*report.Receipt, string) {
	var verdict string
	switch run.Record.Result {
	case "passed":
		verdict = "pass"
	case "failed":
		verdict = "fail"
	default:
		return nil, ""
	}
	if len(attempt.Launches) == 0 {
		return nil, ""
	}
	launch := attempt.Launches[len(attempt.Launches)-1]
	if run.Record.Session != "" {
		for i := len(attempt.Launches) - 1; i >= 0; i-- {
			if attempt.Launches[i].Session == run.Record.Session {
				launch = attempt.Launches[i]
				break
			}
		}
	}
	receipt := &report.Receipt{
		ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID,
		Launch: launch.Number, Session: launch.Session, Status: report.Applied,
		Facts: report.Facts{Verdict: verdict, Commit: cmp.Or(run.EndCommit, run.Record.EndCommit), ReturnTo: run.Record.ReturnTo},
	}
	if handoff, err := uuid.Parse(run.Record.Report); err == nil {
		receipt.HandoffID = handoff.String()
	}
	if run.PRRepo != "" && run.PRNumber > 0 {
		receipt.PullRequest = &report.ResultPullRequest{Repository: run.PRRepo, Number: run.PRNumber}
	}
	return receipt, verdict
}

func importedTaskKey(task dispatch.WorkflowTask) string {
	return cmp.Or(task.BlockID, "default/"+task.ID)
}

func findImportAttempt(attempts []dispatch.TaskImportAttempt, id string) *dispatch.TaskImportAttempt {
	for i := range attempts {
		if attempts[i].ID == id {
			return &attempts[i]
		}
	}
	return nil
}

func (s legacyTaskWorkflow) processes(issue string, input dispatch.TaskWorkflowImport) []store.ImportedTaskProcess {
	if input.Plan == nil {
		return nil
	}
	var processes []store.ImportedTaskProcess
	for _, run := range s.Runs {
		if run.State != "open" {
			continue
		}
		attempt := findImportAttempt(input.Attempts, run.ID(issue))
		if attempt == nil || !attempt.Current {
			continue
		}
		i := slices.IndexFunc(input.Plan.Tasks, func(task dispatch.TaskImportPlanTask) bool { return task.ID == attempt.Task })
		if i < 0 {
			continue
		}
		var deliveryID string
		if delivery := s.DeliveryForRun(run); delivery != nil {
			deliveryID = delivery.ID
		}
		for _, launch := range attempt.Launches {
			for _, worker := range s.Claims {
				if worker.Token != run.Claim || worker.Session != launch.Session || worker.Generation != launch.Number || worker.EndedGeneration == worker.Generation || launch.Retired {
					continue
				}
				processes = append(processes, store.ImportedTaskProcess{
					TaskLaunch:      claim.TaskLaunch{Issue: issue, Task: importedTaskKey(input.Plan.Tasks[i].WorkflowTask), Attempt: attempt.ID, Launch: launch.Number},
					TaskLaunchProof: claim.TaskLaunchProof{TeamRun: attempt.TeamRun, BindingID: launch.BindingID},
					Claim:           worker.Token, Session: worker.Session, Generation: worker.Generation, DeliveryID: deliveryID,
				})
			}
		}
	}
	return processes
}

type taskContinuationClient interface {
	ContinueTaskWorkflow(context.Context, string, json.RawMessage) (dispatch.TaskContinuationReceipt, error)
}

func (w *workflowRuntime) continueImportedRun(ctx context.Context, issue string, stage store.TaskWorkflowImportStage) error {
	client, ok := w.dispatch.(taskContinuationClient)
	if !ok {
		return fmt.Errorf("Dispatch cannot continue run %s on %s", stage.PendingRun, issue)
	}
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return err
	}
	next, imported, err := readTaskImportContinuation(ctx, w.bootStore, issue, source, stage)
	if err != nil {
		return err
	}
	if stage.PendingRequest == nil {
		body, err := json.Marshal(next)
		if err != nil {
			return err
		}
		stage.PendingRequest, err = store.KeepTaskContinuation(ctx, w.pool, issue, stage, body)
		if err != nil {
			return err
		}
		if next, err = decodeTaskImportContinuation(stage, imported); err != nil {
			return err
		}
	}
	processes, err := continuedTaskProcesses(issue, source, imported, next)
	if err != nil {
		return err
	}
	if err := w.checkTaskImportArchitect(ctx, issue, processes); err != nil {
		return err
	}
	receipt, err := client.ContinueTaskWorkflow(ctx, issue, stage.PendingRequest)
	if err != nil {
		return err
	}
	if receipt.ID != next.ID || receipt.Plan != next.Plan || receipt.Run != next.Attempt.ID {
		return store.ErrTaskWorkflowImportSourceChanged
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return w.completeTaskImportArchitect(ctx, issue, processes, func(classified []store.ImportedTaskProcess) ([]store.CapturedProcessCustody, error) {
		if len(classified) == 0 {
			_, err := store.CompleteTaskContinuation(ctx, w.pool, issue, stage, nil, body)
			return nil, err
		}
		custody, err := store.CompleteTaskContinuation(ctx, w.pool, issue, stage, &classified[0], body)
		if err != nil {
			return nil, err
		}
		return []store.CapturedProcessCustody{custody}, nil
	})
}

func readTaskImportContinuation(ctx context.Context, st *store.Store, issue string, source legacyTaskWorkflow,
	stage store.TaskWorkflowImportStage) (dispatch.TaskImportContinuation, dispatch.TaskWorkflowImport, error) {
	var next dispatch.TaskImportContinuation
	var imported dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &imported); err != nil {
		return next, imported, err
	}
	if !stage.Imported || imported.ID != stage.ID || imported.Plan == nil || imported.Plan.Generation != stage.Generation {
		return next, imported, store.ErrTaskWorkflowImportSourceChanged
	}
	if stage.PendingRequest != nil {
		next, err := decodeTaskImportContinuation(stage, imported)
		return next, imported, err
	}
	bindings, err := store.ReadLegacyTaskBindings(ctx, st.Pool(), issue)
	if err != nil {
		return next, imported, err
	}
	team, err := st.TaskTeamRun(ctx, issue)
	if err != nil {
		return next, imported, err
	}
	next, err = source.continuation(issue, team, stage, imported, bindings)
	return next, imported, err
}

func decodeTaskImportContinuation(stage store.TaskWorkflowImportStage, imported dispatch.TaskWorkflowImport) (dispatch.TaskImportContinuation, error) {
	var next dispatch.TaskImportContinuation
	if err := json.Unmarshal(stage.PendingRequest, &next); err != nil {
		return next, err
	}
	if next.ID != stage.ID || next.Plan != imported.Plan.ID || next.Attempt.ID != stage.PendingRun || next.Generation != stage.Generation {
		return next, store.ErrTaskWorkflowImportSourceChanged
	}
	return next, nil
}

func continuedTaskProcesses(issue string, source legacyTaskWorkflow, imported dispatch.TaskWorkflowImport, next dispatch.TaskImportContinuation) ([]store.ImportedTaskProcess, error) {
	if next.Attempt.Report != nil {
		return nil, nil
	}
	processes := source.processes(issue, dispatch.TaskWorkflowImport{Plan: imported.Plan, Attempts: []dispatch.TaskImportAttempt{next.Attempt}})
	if len(processes) != 1 {
		return nil, fmt.Errorf("%w: run %s of %s has %d matching processes", store.ErrRetainedTaskInput, next.Attempt.ID, issue, len(processes))
	}
	return processes, nil
}

func (s legacyTaskWorkflow) continuation(issue, team string, stage store.TaskWorkflowImportStage, original dispatch.TaskWorkflowImport, bindings []store.LegacyTaskBinding) (dispatch.TaskImportContinuation, error) {
	var next dispatch.TaskImportContinuation
	normalized, err := s.LegacyTaskSource.WithEndedReports(issue)
	if err != nil {
		return next, err
	}
	s.LegacyTaskSource = normalized
	live, err := s.LiveTaskLaunches(issue, stage.Generation, bindings)
	if err != nil {
		return next, err
	}
	serving, found := live[stage.PendingRun]
	if team == "" || findImportAttempt(original.Attempts, stage.PendingRun) != nil {
		return next, store.ErrRetainedTaskInput
	}
	i := slices.IndexFunc(s.Runs, func(r store.LegacyTaskRun) bool { return r.ID(issue) == stage.PendingRun })
	if i < 0 {
		return next, store.ErrRetainedTaskInput
	}
	run := s.Runs[i]
	id, stopped, err := s.SelectedTaskForRun(issue, stage.Tasks, stage.Generation, run)
	if err != nil {
		return next, err
	}
	j := slices.IndexFunc(original.Plan.Tasks, func(t dispatch.TaskImportPlanTask) bool { return t.ID == id })
	if stopped || j < 0 || run.Kind != "step" || run.Generation != stage.Generation || run.StartedAt == nil {
		return next, store.ErrRetainedTaskInput
	}
	task := original.Plan.Tasks[j].WorkflowTask
	if task.Role != run.Role || task.Type != run.Record.Type {
		return next, store.ErrRetainedTaskInput
	}
	attempt := dispatch.TaskImportAttempt{ID: stage.PendingRun, Task: id, TeamRun: team, Current: true, StartedAt: run.StartedAt,
		LegacyTask: run.Task, LegacyPlace: run.Place, Role: run.Role, Type: task.Type, PlanVersion: run.PlanVersion}
	if run.State == "ended" {
		serving, attempt.Report = s.endedTester(issue, run, bindings)
		if attempt.Report == nil {
			return next, fmt.Errorf("%w: no exact terminal tester report for %s", store.ErrRetainedTaskInput, stage.PendingRun)
		}
	} else if !found || run.Claim != serving.Claim {
		return next, store.ErrRetainedTaskInput
	}
	attempt.Launches = s.launches(attempt.ID, issue, legacyTaskDefinition{WorkflowTask: task}, run, bindings, serving)
	if len(attempt.Launches) != 1 || attempt.Launches[0].Retired {
		return next, store.ErrRetainedTaskInput
	}
	for _, prior := range original.Attempts {
		attests := slices.Contains(task.Attests, prior.Task)
		if prior.Current && (attests || slices.Contains(task.Needs, prior.Task)) {
			attempt.Inputs = append(attempt.Inputs, dispatch.WorkflowInput{Attempt: prior.ID, Attests: attests})
		}
	}
	return dispatch.TaskImportContinuation{ID: stage.ID, Plan: original.Plan.ID, Generation: stage.Generation, Start: run.Starts, Attempt: attempt}, nil
}

func (s legacyTaskWorkflow) endedTester(issue string, run store.LegacyTaskRun, bindings []store.LegacyTaskBinding) (store.LegacyTaskBinding, *report.Receipt) {
	var serving store.LegacyTaskBinding
	if run.StartCommit != run.EndCommit {
		return serving, nil
	}
	for _, b := range bindings {
		if b.Run == run.ID(issue) && b.Given && !b.Retired && b.Session == run.Record.Session && b.Claim == run.Claim {
			serving = b
		}
	}
	if serving.Run == "" {
		for _, c := range s.Claims {
			if c.Token == run.Claim && c.Session == run.Record.Session && c.Generation > 0 {
				serving = store.LegacyTaskBinding{Run: run.ID(issue), Number: c.Generation, Claim: run.Claim, Session: c.Session}
			}
		}
	}
	p := s.ArchivedPhaseReport(issue, run, serving)
	if p == nil {
		return serving, nil
	}
	return serving, &report.Receipt{ID: importUUID(serving.Run, "settled report"), Issue: issue, Run: serving.Run,
		Launch: serving.Number, Session: p.Session, HandoffID: p.Handoff, HandoffVersion: p.Version, Status: report.Applied,
		Facts: p.ReportFacts(run)}
}
