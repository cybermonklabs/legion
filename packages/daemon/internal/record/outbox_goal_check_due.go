package record

import "time"

type GoalCheckDue struct {
	Opening string    `json:"opening"`
	DueAt   time.Time `json:"dueAt"`
}

func (GoalCheckDue) OutboxKind() OutboxKind { return OutboxKindGoalCheckDue }
