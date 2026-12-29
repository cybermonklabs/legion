package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func setReturnFacts(facts *taskgraph.Issue, snapshot dispatch.WorkflowSnapshot) {
	for _, observed := range snapshot.CIObservations {
		if attempt, found := taskAttemptOf(snapshot, observed.Attempt); found {
			if attempt.Report == nil {
				facts.LiveCI = append(facts.LiveCI, attempt.ID)
			}
			if attempt.Report != nil && observed.Round != "" || attempt.Report == nil && attempt.FixCheck != "" {
				facts.FailedCI = append(facts.FailedCI, attempt.ID)
			}
		}
	}
	if len(snapshot.FailureRounds) == 0 {
		return
	}
	for _, attempt := range snapshot.Attempts {
		observed := taskgraph.ReturnAttempt{ID: attempt.ID, Task: attempt.Task, TaskKey: attempt.TaskKey,
			Current: attempt.Current, Decision: attempt.Decision, Delivered: attempt.Delivered,
			Cancelled: attempt.SlotCancelled, LeftHead: attempt.ReviewHeadLeft, Superseded: attempt.InputsSuperseded}
		served := ""
		if _, rest, generated := strings.Cut(attempt.TaskKey, "generated/merger/"); generated {
			_, served, _ = strings.Cut(rest, "/")
		}
		for _, input := range attempt.Inputs {
			if input.Attests {
				observed.Attested = append(observed.Attested, input.Attempt)
			}
			if served != "" {
				if source, found := taskAttemptOf(snapshot, input.Attempt); found && source.TaskKey == served {
					observed.Attested = append(observed.Attested, input.Attempt)
				}
			}
		}
		if attempt.Report != nil {
			observed.Receipt, observed.FailedTasks = attempt.Report.ID, attempt.Report.FailedTasks
			observed.FailedInputs = attempt.FailedInputs
			observed.ContinuingFailures = attempt.ContinuingFailures
		}
		facts.ReturnAttempts = append(facts.ReturnAttempts, observed)
	}
	for _, round := range snapshot.FailureRounds {
		state := taskgraph.FailureRound{
			ID: round.ID, Inputs: round.Inputs, Members: round.Members, Reports: round.Reports,
			Released: round.Released, Failed: round.Failed,
		}
		for _, failure := range snapshot.CIFailures {
			if failure.Round == round.ID {
				state.Fixes = append(state.Fixes, taskgraph.CIFix{Source: failure.Source, Fix: failure.Fix})
			}
		}
		for _, observed := range snapshot.CIObservations {
			if observed.Round == round.ID && slices.Contains(facts.FailedCI, observed.Attempt) {
				state.CITargets = append(state.CITargets, observed.Attempt)
			}
		}
		facts.FailureRounds = append(facts.FailureRounds, state)
	}
}

func (w *workflowRuntime) applyTaskRetry(ctx context.Context, source dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, action taskgraph.Action) error {
	attempt, found := taskAttemptOf(source, action.Attempt)
	client, supported := w.dispatch.(dispatch.TaskWorkflowClient)
	if !supported || !found || attempt.TeamRun != slot.TeamRun || attempt.ID != slot.Attempt || action.Return == nil {
		return errors.New("cannot apply a task retry without its current grant and failure evidence")
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = source.Issue
	}
	if allowed, err := w.taskLaunchAllowed(ctx, teamIssue); err != nil || !allowed {
		return err
	}
	architect, err := claim.NewToken(w.projectID, teamIssue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	session, err := store.ReadOnly(ctx, w.pool, "read the retry team's architect", func(ctx context.Context, tx pgx.Tx) (string, error) {
		holders, err := w.records.RoleHolders(ctx, tx, teamIssue)
		for _, holder := range holders {
			if holder.Role == claim.RoleArchitect && holder.Claim == architect {
				return holder.Session, err
			}
		}
		return "", err
	})
	if err != nil || session == "" {
		return err
	}
	inputs := make([]report.AttemptInput, 0, len(attempt.Inputs))
	for _, input := range attempt.Inputs {
		inputs = append(inputs, report.AttemptInput{Attempt: input.Attempt, Attests: input.Attests})
	}
	take := dispatch.TaskTake{
		TeamRun: slot.TeamRun, ReadinessRevision: slot.ReadinessRevision, ArchitectSession: session,
		DependencyInputs: slot.DependencyInputs,
		Retry: &report.TaskRetry{Attempt: attempt.ID, ExpectedRevision: source.Revision, Round: action.Return.Round,
			Reports: action.Return.Reports, Inputs: inputs},
	}
	if action.Return.CI {
		index := slices.IndexFunc(source.CIObservations, func(observed report.TaskCIObservation) bool {
			return observed.Attempt == attempt.ID
		})
		if index < 0 {
			return errors.New("the selected CI repair has no check evidence")
		}
		take.Retry.CI = &source.CIObservations[index].Failure
	}
	if teamIssue != source.Issue {
		_, task, found := outsideTaskSlot(source, slot.Key)
		if !found {
			return store.ErrTaskCustodyChanged
		}
		repository, err := outsideTaskRepository(source, task)
		if err != nil {
			return err
		}
		take.TeamIssue = teamIssue
		take.Capability = &dispatch.TaskCapability{Repository: repository.String(), Role: task.Role}
	}
	basis, err := json.Marshal(take)
	if err != nil {
		return err
	}
	take.RequestID = uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "task retry/%s/%s/%s", source.Issue, slot.Key, basis)).String()
	if _, err := client.TakeTask(ctx, source.Issue, slot.Key, take); err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status >= http.StatusBadRequest && refusal.Status < http.StatusInternalServerError {
			return w.tellTaskRetryRefusal(ctx, teamIssue, architect, source.Issue, slot.Key, take.RequestID, refusal)
		}
		return err
	}
	if w.life != nil {
		go w.wakeTaskObservation(w.life, source.Issue)
	}
	return nil
}

func (w *workflowRuntime) tellTaskRetryRefusal(ctx context.Context, team string, architect claim.Token, issue, task, request string, refusal error) error {
	queued := false
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = w.records.MarkProcessed(ctx, tx, "task retry refusal", request)
		if err != nil || !queued {
			return err
		}
		row, err := record.NewOutboxRow(team, record.RoleMessage{Role: string(architect),
			Body: fmt.Sprintf("Dispatch refused retry of %s task %s: %s", issue, task, refusal)}, w.clockNow())
		if err != nil {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	})
	if err == nil && queued {
		w.wakeOutbox(team, record.OutboxKindRoleMessage)
	}
	return err
}

func (w *workflowRuntime) notifyTaskCI(ctx context.Context, source dispatch.WorkflowSnapshot, id string) error {
	attempt, found := taskAttemptOf(source, id)
	if !found || len(attempt.Launches) == 0 || w.bootStore == nil {
		return nil
	}
	bound := attempt.Launches[len(attempt.Launches)-1]
	launch, found, err := w.bootStore.LatestTaskLaunch(ctx, source.Issue, attempt.TaskKey, id)
	if err != nil || !found || launch.Launch != bound.Number || launch.BindingID != bound.BindingID ||
		launch.Session == "" || launch.Session != bound.Session || launch.Claim == "" ||
		launch.EndedAt != nil || launch.ExecutionEndedAt != nil || launch.ScopeEnd != nil {
		return err
	}
	team := attempt.TeamIssue
	if team == "" {
		team = source.Issue
	}
	index := slices.IndexFunc(source.CIObservations, func(observed report.TaskCIObservation) bool {
		return observed.Attempt == id
	})
	if index < 0 {
		return nil
	}
	failure := source.CIObservations[index].Failure
	pull := dispatch.WorkflowPull{Repository: failure.Repository, Number: failure.Number, Head: failure.Head}
	queued := false
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, check := range failure.Checks {
			sent, err := w.queueTaskCheckFailureFor(ctx, tx, team, source.Issue, pull, check, claim.Role(attempt.Definition.Role), launch.Claim)
			if err != nil {
				return err
			}
			queued = queued || sent
		}
		return nil
	})
	if err == nil && queued {
		w.wakeOutbox(team, record.OutboxKindRoleMessage)
	}
	return err
}
