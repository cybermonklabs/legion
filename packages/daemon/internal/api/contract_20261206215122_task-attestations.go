package api

// 20261206215122 task-attestations: handoff/complete takes optional failedTasks, the distinct
// implementation-task ids a testing or review step failed at its reported commit. Every input
// not named passed that read. Multi-input failures without identities are refused before any
// fact (FAILED_TASKS_REQUIRED); invalid identities, old heads and stale entries change nothing.
// A review failure supplies the identities through its completion and the existing review round.
// The tool calls the field failed_tasks. Old calls omit it and keep their completion identities;
// a call that names it appends the sorted list to its event key. Old request readers are strict,
// so the new tool sends it only when the worker supplies it and otherwise sends the old shape.
// TaskView's state and wait are already open strings: passed and attestation do not break older
// readers, and callers below the tasks entry still receive no tasks field. No value table widens.
// A run's immutable run_retros.task_attestations flag selects the new rules; existing runs keep
// false. Passed tasks start dependents without becoming final done. Per-input evidence and
// the task_branch outbox fence done and the sink's merge on both ancestry directions. The
// migration 20261206214137 documents rollback, including removal of read-only task_branch rows.
const taskAttestationsContract = 20261206215122

func init() {
	registerEntry(contractEntry{id: taskAttestationsContract, slug: "task-attestations"})
}
