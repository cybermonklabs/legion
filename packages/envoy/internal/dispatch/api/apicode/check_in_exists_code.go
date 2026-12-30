package apicode

import "net/http"

// CheckInExists refuses a check-in request: the thread has a check-in already; a thread has one at a time, and its owner changes it.
var CheckInExists = v2Only("CHECK_IN_EXISTS", http.StatusConflict, "The thread has a check-in already; a thread has one at a time, and its owner changes it.")

// CheckInAlreadyOnTheThread is a create on a thread that has a check-in that is not removed.
var CheckInAlreadyOnTheThread = Condition{"a second check-in on a thread"}
