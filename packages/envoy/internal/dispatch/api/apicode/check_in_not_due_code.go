package apicode

import "net/http"

// CheckInNotDue refuses a reminder: the reminder's due_at is not the check-in's due time now, or that time has not come by Dispatch's check-in clock; a change of the interval or a resume can move the due time, into the past too. Wait the answer's due_at - now and send the reminder again with that due_at, at once where due_at is past.
var CheckInNotDue = v2Only("CHECK_IN_NOT_DUE", http.StatusConflict, "The reminder's due_at is not the check-in's due time now, or that time has not come by Dispatch's check-in clock; a change of the interval or a resume can move the due time, into the past too. Wait the answer's due_at - now and send the reminder again with that due_at, at once where due_at is past.")

// CheckInEarly is a reminder asked for before the check-in's next due time.
var CheckInEarly = Condition{"a reminder before its due time"}
