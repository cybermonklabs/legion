package apicode

import "net/http"

// CheckInInput refuses a check-in request: the check-in request is not valid: an interval other than 1, 2, 4, 12 or 24 hours, a prompt that is empty or over 4000 characters, a state other than active or paused, a create with no session, or a prompt or an interval sent to a check-in that exists.
var CheckInInput = v2Only("CHECK_IN_INPUT", http.StatusBadRequest, "The check-in request is not valid: an interval other than 1, 2, 4, 12 or 24 hours, a prompt that is empty or over 4000 characters, a state other than active or paused, a create with no session, or a prompt or an interval sent to a check-in that exists.")

// CheckInRequestInvalid is a check-in or settings body the route does not take.
var CheckInRequestInvalid = Condition{"a check-in request that is not valid"}
