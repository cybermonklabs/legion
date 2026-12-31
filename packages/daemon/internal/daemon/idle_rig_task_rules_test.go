package daemon

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type idleRigTaskSlot struct {
	closed    bool
	releaseID string
	closedAt  *time.Time
}

type idleRigTaskExecution struct {
	model *string
	ended *time.Time
	scope *report.TaskScopeEnd
}

func taskFakeBindRefusal(rows []dispatch.WorkflowLaunch, number uint64) string {
	var latest *dispatch.WorkflowLaunch
	for i := range rows {
		if latest == nil || rows[i].Number > latest.Number {
			latest = &rows[i]
		}
	}
	switch {
	case latest == nil:
		if number != 1 {
			return fmt.Sprintf("launch %d is not the attempt's first launch", number)
		}
	case number > latest.Number:
		if !latest.Retired {
			return fmt.Sprintf("launch %d comes while launch %d is not retired", number, latest.Number)
		}
		if number != latest.Number+1 {
			return fmt.Sprintf("launch %d is not the number after the attempt's launch %d", number, latest.Number)
		}
	case number < latest.Number:
		return fmt.Sprintf("launch %d is older than the attempt's launch %d", number, latest.Number)
	case latest.Retired:
		return fmt.Sprintf("launch %d is retired", number)
	}
	return ""
}

func taskFakeBindStale(given idleRigTaskGiven, attempt string, binding report.Binding) string {
	switch {
	case given.attempt != attempt:
		return fmt.Sprintf("the attempt %s is not the current attempt of its %s task", attempt, given.key)
	case binding.TeamRun != given.team:
		return fmt.Sprintf("the bind names the team run %q, and the attempt %s is the team run %q's", binding.TeamRun, attempt, given.team)
	case binding.ReadinessRevision != given.revision:
		return fmt.Sprintf("the bind names the readiness revision %d, and the %s task's is %d", binding.ReadinessRevision, given.key, given.revision)
	}
	return ""
}

func taskFakeRebindStale(row dispatch.WorkflowLaunch, binding report.Binding) string {
	p := row.Placement
	switch {
	case p == nil:
		return fmt.Sprintf("launch %d has no placement, so a bind of it again is stale", row.Number)
	case binding.Repository != "" && !strings.EqualFold(binding.Repository, p.Repository),
		binding.Revision != "" && binding.Revision != p.Revision,
		binding.PullRequest != 0 && binding.PullRequest != p.PullRequest:
		return fmt.Sprintf("launch %d is placed in %s at %q for the pull request %d, so a bind of it in %s at %q for %d is stale",
			row.Number, p.Repository, p.Revision, p.PullRequest, binding.Repository, binding.Revision, binding.PullRequest)
	}
	return ""
}

func taskFakeCheckoutMismatchRefusal(row dispatch.WorkflowLaunch, result string) string {
	switch {
	case result == "":
	case row.Session != "":
		return fmt.Sprintf("launch %d has the session %q, so it is no checkout mismatch", row.Number, row.Session)
	case row.Placement == nil || !commitid.Valid(row.Placement.Revision):
		return fmt.Sprintf("launch %d is placed at no revision, so it is no checkout mismatch", row.Number)
	}
	return ""
}

func taskFakeTakeRefusal(slot idleRigTaskSlot, held string, revision, asked int64, dependencies, sent []dispatch.WorkflowDependencyInput) string {
	switch {
	case slot.closed:
		return "the task's release is closed"
	case held != "":
		return fmt.Sprintf("the task holds the attempt %s", held)
	case asked != revision:
		return fmt.Sprintf("the take names the readiness revision %d, and the task's is %d", asked, revision)
	case !slices.Equal(dependencies, sent):
		return fmt.Sprintf("the take names the dependency inputs %+v, and the task's are %+v", sent, dependencies)
	}
	return ""
}

func taskFakeReleaseRefusal(operation string, given idleRigTaskGiven, slot idleRigTaskSlot, team, attempt, release string) (int, string) {
	if team == "" && (operation == "open" || attempt == "") {
		if operation == "close" && release != "" {
			return http.StatusBadRequest, "release_id requires a held task attempt"
		}
		if given.attempt != "" {
			return http.StatusConflict, fmt.Sprintf("the %s task holds the attempt %s, and a %s that names no team run releases a task no team holds", given.key, given.attempt, operation)
		}
		return 0, ""
	}
	if given.attempt == "" && (slot.closed || len(given.earlier) == 0) || given.team != team {
		return http.StatusConflict, fmt.Sprintf("the %s names the team run %q, and the release of the %s task is the team run %q's", operation, team, given.key, given.team)
	}
	if operation == "close" && attempt != given.attempt {
		return http.StatusConflict, fmt.Sprintf("the close names the attempt %q, and the %s task holds the attempt %q", attempt, given.key, given.attempt)
	}
	return 0, ""
}

func taskFakeMissingTaskRefusal(operation, task string, asked idleRigTaskRelease) (int, string) {
	if operation == "close" && asked.TeamRun == "" && asked.Attempt == "" && asked.ReleaseID != "" {
		return http.StatusBadRequest, "release_id requires a held task attempt"
	}
	if operation == "close" && asked.TeamRun == "" && asked.Attempt != "" {
		return http.StatusBadRequest, "team_run is required with attempt"
	}
	return http.StatusNotFound, fmt.Sprintf("the workflow has no task %s, so it has no release of it", task)
}

func taskFakeLatestLaunch(rows []dispatch.WorkflowLaunch) *dispatch.WorkflowLaunch {
	var latest *dispatch.WorkflowLaunch
	for i := range rows {
		if latest == nil || rows[i].Number > latest.Number {
			latest = &rows[i]
		}
	}
	return latest
}

func taskFakeLaunchMissing(of, task string) string {
	if of != task {
		return fmt.Sprintf("the launch is no launch of the task %q", task)
	}
	return ""
}

func taskFakeLaunchStale(given idleRigTaskGiven, slot idleRigTaskSlot, attempt string, rows []dispatch.WorkflowLaunch, number uint64) string {
	latest := taskFakeLatestLaunch(rows)
	if given.attempt != attempt || slot.closed || latest == nil || latest.Number != number || latest.Retired || latest.ScopeEndedAt != nil {
		return fmt.Sprintf("launch %d of the attempt %s is not the latest unretired launch of the current attempt of the open %s task", number, attempt, given.key)
	}
	return ""
}

func taskFakeLaunchSessionRefusal(team string, rows []dispatch.WorkflowLaunch, headers http.Header) string {
	latest := dispatch.WorkflowLaunch{}
	if held := taskFakeLatestLaunch(rows); held != nil {
		latest = *held
	}
	session, asked, binding := headers.Get("X-Dispatch-Task-Session"), headers.Get("X-Dispatch-Task-Team"), headers.Get("X-Dispatch-Task-Binding")
	if asked == "" || asked != team || session == "" || session != latest.Session || binding == "" || binding != latest.BindingID {
		return fmt.Sprintf("the ask names the team run %q, the session %q and the binding %q, and launch %d is the team run %q's, bound as %q for the session %q",
			asked, session, binding, latest.Number, team, latest.BindingID, latest.Session)
	}
	return ""
}

var taskFakeModelText = regexp.MustCompile(`^[!-~]{1,128}$`)

func taskFakeExecutionInput(observed report.LaunchExecution) string {
	if observed.ExecutionModel == nil && observed.EndedAt == nil && observed.ScopeEnd == nil ||
		observed.ExecutionModel != nil && !taskFakeModelText.MatchString(*observed.ExecutionModel) ||
		observed.EndedAt != nil && observed.EndedAt.IsZero() {
		return "an execution observation requires a model name, a nonzero end time, or scope evidence"
	}
	return ""
}

func taskFakeLaunchAt(rows []dispatch.WorkflowLaunch, number uint64) (dispatch.WorkflowLaunch, int) {
	at := slices.IndexFunc(rows, func(row dispatch.WorkflowLaunch) bool { return row.Number == number })
	if at < 0 {
		return dispatch.WorkflowLaunch{}, at
	}
	return rows[at], at
}

func taskFakeExecutionStale(team string, row dispatch.WorkflowLaunch, observed report.LaunchExecution) string {
	if observed.TeamRun != team || observed.BindingID != row.BindingID {
		return fmt.Sprintf("the observation names the team run %q and the binding %q, and launch %d is the team run %q's, bound as %q",
			observed.TeamRun, observed.BindingID, row.Number, team, row.BindingID)
	}
	return ""
}

func taskFakeExecutionScopeRefusal(session string, proof *report.TaskScopeEnd) (int, string) {
	switch {
	case proof == nil:
	case !proof.Valid():
		return http.StatusBadRequest, "scope evidence requires a stopped generation or a launch that never started"
	case proof.Session != session && (proof.Kind != report.TaskScopeStopped || proof.Session != ""):
		return http.StatusConflict, fmt.Sprintf("the scope evidence names the session %q, and the launch's is %q", proof.Session, session)
	}
	return 0, ""
}

func taskFakeExecutionConflict(held idleRigTaskExecution, observed report.LaunchExecution) string {
	scope, prior := observed.ScopeEnd, held.scope
	if scope != nil && prior != nil && (prior.Kind != scope.Kind || prior.Session != scope.Session || prior.Generation != scope.Generation || !prior.At.Equal(scope.At)) ||
		observed.ExecutionModel != nil && held.model != nil && *observed.ExecutionModel != *held.model ||
		observed.EndedAt != nil && held.ended != nil && !observed.EndedAt.Equal(*held.ended) {
		return "the launch already holds a different execution observation"
	}
	return ""
}

func taskFakeUnretired(attempt string, rows []dispatch.WorkflowLaunch, bound bool) []dispatch.TaskLaunchEnd {
	ends := []dispatch.TaskLaunchEnd{}
	for _, row := range rows {
		if row.Retired {
			continue
		}
		end := dispatch.TaskLaunchEnd{Attempt: attempt, Number: row.Number}
		if bound {
			end.BindingID = row.BindingID
		}
		ends = append(ends, end)
	}
	return ends
}

func taskFakeOpenRefusal(slot idleRigTaskSlot, asked string, ended, owed []dispatch.TaskLaunchEnd) string {
	if asked != slot.releaseID {
		return fmt.Sprintf("the open names the release %q, and this task's release is %q", asked, slot.releaseID)
	}
	if !slot.closed {
		return ""
	}
	if ended == nil || len(ended) != len(owed) {
		return fmt.Sprintf("the open proves the ends %+v, and the close named the launches %+v to end", ended, owed)
	}
	for _, end := range owed {
		if end.BindingID == "" || !slices.Contains(ended, end) {
			return fmt.Sprintf("the open proves no end of launch %d of attempt %s under its binding %q", end.Number, end.Attempt, end.BindingID)
		}
	}
	return ""
}
