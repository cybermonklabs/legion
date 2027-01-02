package apicode

import "net/http"

// CheckInNotOwner refuses a check-in request: only the person who turned on the issue's check-in changes, moves, pauses, resumes or removes it.
var CheckInNotOwner = v2Only("CHECK_IN_NOT_OWNER", http.StatusForbidden, "Only the person who turned on the issue's check-in changes, moves, pauses, resumes or removes it.")

// CheckInOfAnotherPerson is a write of the issue's check-in by a person who did not turn it on, also a turn-on that another person's turn-on at the same moment beat.
var CheckInOfAnotherPerson = Condition{"a change of another person's check-in"}
