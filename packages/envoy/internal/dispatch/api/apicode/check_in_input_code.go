package apicode

import "net/http"

// CheckInInput refuses a check-in request: the check-in request is not valid: an interval other than 1, 2, 4, 12 or 24 hours, a prompt that is empty or over 4000 characters, a state other than active or paused, a session_id that names no session Dispatch knows, a turn-on with no thread_id or no session_id, a check_in that names nothing to change, or a check_in_reminder without check_in_id or due_at.
var CheckInInput = v2Only("CHECK_IN_INPUT", http.StatusBadRequest, "The check-in request is not valid: an interval other than 1, 2, 4, 12 or 24 hours, a prompt that is empty or over 4000 characters, a state other than active or paused, a session_id that names no session Dispatch knows, a turn-on with no thread_id or no session_id, a check_in that names nothing to change, or a check_in_reminder without check_in_id or due_at.")

// CheckInRequestInvalid is a check-in body the route does not take.
var CheckInRequestInvalid = Condition{"a check-in request that is not valid"}
