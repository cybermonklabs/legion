package apicode

import "net/http"

// CheckInNotFound refuses a check-in request: the thread has no check-in that is not removed, or no check-in has the id.
var CheckInNotFound = v2Only("CHECK_IN_NOT_FOUND", http.StatusNotFound, "The thread has no check-in that is not removed, or no check-in has the id.")

// CheckInMissing is a change or removal of a thread that has no check-in that is not removed.
var CheckInMissing = Condition{"no check-in on the thread"}

// CheckInIDUnknown is a reminder for an id that no check-in has.
var CheckInIDUnknown = Condition{"no check-in has the id"}
