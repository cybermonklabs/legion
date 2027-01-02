package apicode

import "net/http"

// CheckInRemoved refuses a reminder: the check-in is removed, and takes no reminder again.
var CheckInRemoved = v2Only("CHECK_IN_REMOVED", http.StatusConflict, "The check-in is removed, and takes no reminder again.")

// CheckInRemovedNow is a reminder of a removed check-in.
var CheckInRemovedNow = Condition{"a reminder of a removed check-in"}
