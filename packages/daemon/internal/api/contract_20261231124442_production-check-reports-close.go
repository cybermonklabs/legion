package api

// 20261231124442 production-check-reports-close: the daemon opens no production check and starts,
// resumes and reopens no look of one (SAMI-1), so no check waits for a wake. A production check's
// report on `POST /legion/v1/handoff/complete` (one that gives `checkOpenedAt`) closes the check
// whatever its verdict: `pass` as recorded, `fail` as a defect, and `pending` as not run, at any
// look. A pending report needs no `wakeAt`, and `400 CHECK_WAKE_REQUIRED` is no longer answered;
// a report that gives `wakeAt` answers `400 CHECK_WAKE_UNEXPECTED` whatever its verdict, where
// before only a pass, a fail or a pending on the last look did. Only a fail report reads the
// issue's Dispatch event-log position (entry check-report-result-prefix): a pending report on the
// last look of a reassessment read it too, and no look is the last now. `POST
// /legion/v1/checks/reschedule` and `POST /legion/v1/operator/checks/reschedule` answer each
// well-formed request `409 CHECK_NOT_WAITING` and change nothing: the other refusals and the `200`
// of entry check-reschedule are no longer answered. A fresh session of a claim whose pending task is
// a production check's look owes no task, and restarts the claim's phase as a claim's with no task
// does. The settings and state answers give `production_check_hours` as the default, 336, whatever
// legion.yaml sets, since the key sets nothing and adds a warning at the boot. No route, request
// key or answer key moves, so this entry adds no table row. Why: the owner asked to delete what held
// issues open for days with production checks; a look of a check an earlier release opened gets no
// new wake from any path, and each such check closes as not run at the boot.
const productionCheckReportsCloseContract = 20261231124442

func init() {
	registerEntry(contractEntry{id: productionCheckReportsCloseContract, slug: "production-check-reports-close"})
}
