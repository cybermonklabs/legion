package apicode

import "net/http"

// CheckInNotDue refuses a reminder: the check-in's next due time has not come by Dispatch's check-in clock; the answer's due_at and now say when to ask again.
var CheckInNotDue = v2Only("CHECK_IN_NOT_DUE", http.StatusConflict, "The check-in's next due time has not come by Dispatch's check-in clock; the answer's due_at and now say when to ask again.")

// CheckInEarly is a reminder asked for before the check-in's next due time.
var CheckInEarly = Condition{"a reminder before its due time"}
