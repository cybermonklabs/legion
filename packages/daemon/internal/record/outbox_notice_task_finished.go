package record

const TaskFinishedNotice NoticeKind = "task-finished"

// NoticeTaskFinished identifies the task even after a plan version removes it. CloseFreed is set
// once the notice's delivery has failed past its bound (FreeTaskFinishedClose): the row stays
// queued for delivery, and it no longer holds its issue's close (taskFinishedHoldsClose).
// Cancellation names the plan write that cancelled the task. It is set on a cancelled end and on no
// other. Mark is the key of the processed mark (source dispatch-task-finished) that the commit
// queueing the notice spent for this end. Every copy carries it, as it carries the rest of the end,
// so a copy reads the freed mark of its end (taskEndCloseFreed in internal/daemon), and the way back
// of the release that added task ends names it for each end it parks undelivered; that way back
// leaves the mark spent, so the roll-forward, which puts the end back, does not tell it again.
type NoticeTaskFinished struct {
	Task         string              `json:"task"`
	Generation   uint64              `json:"generation"`
	Ended        string              `json:"ended"`
	CloseFreed   bool                `json:"closeFreed,omitempty"`
	Cancellation *NoticeCancellation `json:"cancellation,omitempty"`
	Mark         string              `json:"mark,omitempty"`
}

// NoticeCancellation is the committed plan write that cancelled a task: the plan's ID, a UUID, and
// the version of that plan the write made. Version zero is a default plan's and is as real as any
// other, so it is always written: only a missing object says that no write is named.
type NoticeCancellation struct {
	PlanID  string `json:"planId"`
	Version int64  `json:"version"`
}
