package record

const GoalCheckNotice NoticeKind = "goal-check"

type NoticeGoalCheck struct {
	Opening string `json:"opening"`
}
