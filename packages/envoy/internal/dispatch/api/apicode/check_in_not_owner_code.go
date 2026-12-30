package apicode

import "net/http"

// CheckInNotOwner refuses a check-in request: only the person who turned on a check-in changes, pauses, resumes or removes it, and only an owner of a check-in on the issue changes the issue's prompt and interval.
var CheckInNotOwner = v2Only("CHECK_IN_NOT_OWNER", http.StatusForbidden, "Only the person who turned on a check-in changes, pauses, resumes or removes it, and only an owner of a check-in on the issue changes the issue's prompt and interval.")

// CheckInOfAnotherPerson is a change of a check-in by a person who does not own it, or of an issue's settings by a person who owns no check-in on it.
var CheckInOfAnotherPerson = Condition{"a change of another person's check-in"}
