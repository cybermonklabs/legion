package apicode

// PlanDocumentGrantStale is a write to an issue's plan document while the issue's plan task holds
// it, under a task grant that is closed, cancelled or revoked, or for a holding team whose current
// plan grant is no longer the one the task records, answered RUN_REPORT_CONFLICT.
var PlanDocumentGrantStale = Condition{"plan document written under a plan grant that is not current"}
