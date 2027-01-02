package apicode

import "net/http"

// CheckInPaused refuses a reminder: the check-in is paused, and takes none until its owner resumes it.
var CheckInPaused = v2Only("CHECK_IN_PAUSED", http.StatusConflict, "The check-in is paused, and takes no reminder until its owner resumes it.")

// CheckInPausedNow is a reminder of a paused check-in.
var CheckInPausedNow = Condition{"a reminder of a paused check-in"}
