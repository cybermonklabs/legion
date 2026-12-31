package daemon

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type idleRigTaskSlot struct {
	closed    bool
	releaseID string
	closedAt  *time.Time
}

// taskFakeBindRefusal holds the launch numbering of an attempt with no downgrade: each launch comes
// after the one before it retires, with the next number. Dispatch lets a launch skip the numbers a
// downgrade seal accounts for; the fake seals none, so it refuses each skip.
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

func taskFakeTakeRefusal(slot idleRigTaskSlot, held string, revision, asked int64) string {
	switch {
	case slot.closed:
		return "the task's release is closed"
	case held != "":
		return fmt.Sprintf("the task holds the attempt %s", held)
	case asked != revision:
		return fmt.Sprintf("the take names the readiness revision %d, and the task's is %d", asked, revision)
	}
	return ""
}

// idleRigTaskOwed is an end an open must prove: an unretired launch under its binding, and whether the
// daemon recorded the launch's end time.
type idleRigTaskOwed struct {
	dispatch.TaskLaunchEnd
	ended bool
}

func taskFakeUnretired(attempt string, rows []dispatch.WorkflowLaunch) []idleRigTaskOwed {
	owed := []idleRigTaskOwed{}
	for _, row := range rows {
		if row.Retired {
			continue
		}
		owed = append(owed, idleRigTaskOwed{TaskLaunchEnd: dispatch.TaskLaunchEnd{Attempt: attempt, Number: row.Number, BindingID: row.BindingID},
			ended: row.EndedAt != nil})
	}
	return owed
}

// taskFakeOpenRefusal holds Dispatch's end proof of an open: it names each owed launch once, under its
// binding, or bare where the daemon recorded the launch's end time.
func taskFakeOpenRefusal(slot idleRigTaskSlot, asked string, ended []dispatch.TaskLaunchEnd, owed []idleRigTaskOwed) string {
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
		bare := dispatch.TaskLaunchEnd{Attempt: end.Attempt, Number: end.Number}
		if end.BindingID != "" && end.ended && slices.Contains(ended, bare) {
			continue
		}
		if end.BindingID == "" || !slices.Contains(ended, end.TaskLaunchEnd) {
			return fmt.Sprintf("the open proves no end of launch %d of attempt %s under its binding %q", end.Number, end.Attempt, end.BindingID)
		}
	}
	return ""
}

// taskFakeUUID refuses an identifier Dispatch reads as a UUID that is none.
func taskFakeUUID(name, value string) string {
	if _, err := uuid.Parse(value); err != nil {
		return fmt.Sprintf("%s must be a UUID, not %q", name, value)
	}
	return ""
}

// taskFakeTakeInput refuses a take Dispatch cannot read: it names its team run and its request as
// UUIDs and a positive readiness revision.
func taskFakeTakeInput(take dispatch.TaskTake) string {
	if refused := cmp.Or(taskFakeUUID("team_run", take.TeamRun), taskFakeUUID("request_id", take.RequestID)); refused != "" {
		return refused
	}
	if take.ReadinessRevision < 1 {
		return "readiness_revision must be positive"
	}
	return ""
}

// taskFakeReleaseInput refuses a release Dispatch cannot read. Each identifier it names is a UUID, an
// open names its release, and a close of a held task names both its team run and its attempt; a close
// that names neither releases a task no attempt holds, and names no release.
func taskFakeReleaseInput(operation, team, attempt, release string) string {
	for _, id := range []struct{ name, value string }{{"team_run", team}, {"attempt", attempt}, {"release_id", release}} {
		if refused := taskFakeUUID(id.name, id.value); refused != "" && (id.value != "" || operation == "open" && id.name == "release_id") {
			return refused
		}
	}
	switch {
	case operation == "close" && team == "" && attempt == "" && release != "":
		return "release_id requires a held task attempt"
	case operation == "close" && (team == "") != (attempt == ""):
		return "a close of a held task names its team run and its attempt"
	}
	return ""
}

// taskFakeReleaseHolder refuses a release by a caller that does not hold the task, as Dispatch's
// release routes do: a release that names a team run comes from the team of the attempt that holds
// the task, and a close names that attempt; a release that names no team finds no attempt holding it.
func taskFakeReleaseHolder(given idleRigTaskGiven, slot idleRigTaskSlot, team, attempt, operation string) string {
	switch {
	case team == "" && given.attempt != "":
		return fmt.Sprintf("the %s task holds the attempt %s, so its release names that attempt's team run", given.key, given.attempt)
	case team == "":
	case given.attempt == "":
		return fmt.Sprintf("the %s task holds no attempt, closed %t, so no team run releases it", given.key, slot.closed)
	case team != given.team:
		return fmt.Sprintf("the release names the team run %s, and the attempt %s of the %s task is the team run %s's", team, given.attempt, given.key, given.team)
	case operation == "close" && attempt != given.attempt:
		return fmt.Sprintf("the close names the attempt %s, and the %s task holds the attempt %s", attempt, given.key, given.attempt)
	}
	return ""
}

// taskFakeExecutionInput refuses an execution observation Dispatch cannot read: it names the launch's
// binding and team run as UUIDs and holds a model name, a nonzero end time or valid scope evidence.
func taskFakeExecutionInput(observed report.LaunchExecution) string {
	if refused := cmp.Or(taskFakeUUID("binding_id", observed.BindingID), taskFakeUUID("team_run", observed.TeamRun)); refused != "" {
		return refused
	}
	switch {
	case observed.ExecutionModel == nil && observed.EndedAt == nil && observed.ScopeEnd == nil,
		observed.ExecutionModel != nil && strings.TrimSpace(*observed.ExecutionModel) == "",
		observed.EndedAt != nil && observed.EndedAt.IsZero():
		return "an execution observation requires a model name, a nonzero end time, or scope evidence"
	case observed.ScopeEnd != nil && !observed.ScopeEnd.Valid():
		return fmt.Sprintf("the scope evidence %+v is not valid", *observed.ScopeEnd)
	}
	return ""
}
