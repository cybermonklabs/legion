package apicode

import "net/http"

// CheckInReported refuses a second report for one due time: the check-in has its report for that due time, which the answer's comment_id names; PATCH /api/v2/comments/{id} changes it.
var CheckInReported = v2Only("CHECK_IN_REPORTED", http.StatusConflict, "The check-in has its report for this due time, which the answer's comment_id names; PATCH /api/v2/comments/{id} changes it.")

// CheckInReportedAlready is a report for a due time that has one.
var CheckInReportedAlready = Condition{"a second report for one due time"}

// CheckInReportOfAnotherSession is a report from a caller that is not the session the check-in names.
var CheckInReportOfAnotherSession = Condition{"a report from a session the check-in does not name"}

// CheckInReportOfRemoved is a report for a removed check-in.
var CheckInReportOfRemoved = Condition{"a report for a removed check-in"}
