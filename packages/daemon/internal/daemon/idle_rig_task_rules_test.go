package daemon

import (
	"fmt"
	"slices"
	"time"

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
