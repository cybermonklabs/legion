package apicode

// PlanDocumentWriterNotHolder is a write to an issue's plan document while the issue's plan task
// holds it, by a caller other than the proven current architect of the team that holds the task,
// or while that team has no active Legion issue or no proven current architect, answered
// RUN_REPORT_FORBIDDEN.
var PlanDocumentWriterNotHolder = Condition{"plan document written by another than its holder's current architect"}
