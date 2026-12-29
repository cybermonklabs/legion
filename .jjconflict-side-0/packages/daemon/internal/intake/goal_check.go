package intake

import (
	"strconv"
	"time"
)

type GoalCheckDue struct {
	Issue   string
	Opening string
	DueAt   time.Time
}

func (f GoalCheckDue) namedIssue() (string, bool) { return f.Issue, true }

func (f GoalCheckDue) ID() string {
	return "goal-check-due:" + f.Opening + ":" + strconv.FormatInt(f.DueAt.UnixMicro(), 10)
}
