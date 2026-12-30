package daemon

import (
	"fmt"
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
