package apicode

import "net/http"

// CheckInNotFound refuses a check-in request: the issue has no check-in that is not removed, or no check-in has the id.
var CheckInNotFound = v2Only("CHECK_IN_NOT_FOUND", http.StatusNotFound, "The issue has no check-in that is not removed, or no check-in has the id.")

// CheckInMissing is a removal on an issue that has no check-in that is not removed.
var CheckInMissing = Condition{"no check-in on the issue"}

// CheckInIDUnknown is a reminder for an id that no check-in has.
var CheckInIDUnknown = Condition{"no check-in has the id"}
