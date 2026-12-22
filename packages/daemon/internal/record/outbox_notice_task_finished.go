package record

const TaskFinishedNotice NoticeKind = "task-finished"

// NoticeTaskFinished identifies the task even after a plan version removes it.
type NoticeTaskFinished struct {
	Task       string `json:"task"`
	Generation uint64 `json:"generation"`
	Ended      string `json:"ended"`
}
