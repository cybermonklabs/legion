package record

// TaskCancel carries out the workflow core's cancel_task for a task of the row's issue at
// Generation, which has no implementation worker to keep its head (R16 and design row 1 of
// INFRA-3570): the daemon pushes the archival tag ArchivalTag(WorkID, Head) to Repository with its
// own repository credential, reads the tag back from the repository and holds it to Head, refuses a
// tag of that name at another commit without overwriting it, and only then commits the cancellation
// with Reason, the defect's text, as its disposition (Store.CancelTask). A push that fails or a tag
// that conflicts leaves the task uncancelled; the row records why and runs again on its backoff. It
// runs on the documents lane, behind no start or stop of the issue and holding none back.
//
// The workflow core's carrier queues it (workflowcore's cancelTask), with the work id the task holds
// already (Store.CancelWorkID) or one it mints, so a task keeps one work id however often the core
// cancels it. No earlier release decodes it: the way back of store migration
// 20261215212918_task_cancellations deletes its unsent rows.
type TaskCancel struct {
	// Generation is the issue generation of the task's plan.
	Generation uint64 `json:"generation"`
	// Task is the id of the task the core cancelled.
	Task string `json:"task"`
	// WorkID is the task's opaque work id, a random uuid (ValidWorkID), which the archival tag's
	// namespace takes in place of the issue key.
	WorkID string `json:"workId"`
	// Repository is the repository (owner/name) of the task's own pull request, which holds Head.
	Repository string `json:"repository"`
	// Head is the head of the task's own pull request that the tag keeps.
	Head string `json:"head"`
	// Reason is the defect's text the core cancelled the task for (workflow.Defect.Why).
	Reason string `json:"reason"`
}

func (TaskCancel) OutboxKind() OutboxKind { return OutboxKindTaskCancel }
