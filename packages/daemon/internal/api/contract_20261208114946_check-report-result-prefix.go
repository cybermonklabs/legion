package api

// 20261208114946 check-report-result-prefix: a production check's fail report, and a last-look
// pending report that closes a current retained-merge reassessment as not_run, read the check's
// own issue's Dispatch event-log position before applying. A missing Dispatch client refuses
// with 500 DISPATCH_UNAVAILABLE; a failed read or nonpositive position refuses with 502
// DISPATCH_READ_FAILED, records no fact and closes nothing, so the caller can report again.
// Opening, role and current-look fences still apply when the report resumes after the read.
// A successful report carries the positive position internally, without a new request or response
// field. Results at or below the stored floor cannot request another assessment of that retained
// merge across generations. This is a causal prefix, not an atomic cross-store close: a concurrent
// result committed after the read can request one eligible look if consumed after close, or is
// consumed without another look if delivered while the look remains open. Older zero-floor facts
// and rows retain their unfenced trigger behavior. Pass, earlier pending and ordinary final-pending
// reports make no read for this mechanism; ordinary verifying relooks keep their existing rules.
// No refusal code, route, request key or answer key is added, so this entry adds no table row.
const checkReportResultPrefixContract = 20261208114946

func init() {
	registerEntry(contractEntry{id: checkReportResultPrefixContract, slug: "check-report-result-prefix"})
}
