package apicode

import "net/http"

// CheckInDueMoved refuses a report that names a due time the check-in has left: the check-in is due at another time now, the answer's due_at holds it, and GET /api/v2/issues/{key}/check-in/report-form gives the present form.
var CheckInDueMoved = v2Only("CHECK_IN_DUE_MOVED", http.StatusConflict, "The report names in due_at a due time that is not the one the check-in is due at now; the answer's due_at holds the present one, and GET /api/v2/issues/{key}/check-in/report-form gives the present form.")

// CheckInReportOfAnotherDueTime is a report whose due_at is not the due time the check-in is at now.
var CheckInReportOfAnotherDueTime = Condition{"a report for a due time the check-in has left"}
