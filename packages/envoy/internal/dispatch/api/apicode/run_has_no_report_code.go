package apicode

import "net/http"

// RunHasNoReport refuses a read of the newest report of a run that has none. RunReportMissing stays
// the answer for a receipt that the run does not hold.
var RunHasNoReport = internalOnly("RUN_HAS_NO_REPORT", http.StatusNotFound, "The run that the request names has no report: none was accepted yet, or the issue has no such run.")

// RunWithoutReport is a read of the newest report of a run that has none.
var RunWithoutReport = Condition{"the run has no report"}
