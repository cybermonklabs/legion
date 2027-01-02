package apicode

import "net/http"

// CheckInOtherSession refuses a reminder: the check-in names another agent session, and only that session records its reminders and its reports.
var CheckInOtherSession = v2Only("CHECK_IN_OTHER_SESSION", http.StatusForbidden, "The check-in names another agent session, and only that session records its reminders and its reports.")

// CheckInOfAnotherSession is a reminder from a caller that is not the session the check-in names.
var CheckInOfAnotherSession = Condition{"a reminder from a session the check-in does not name"}

// CheckInsNotTheSession is a read of a session's check-ins from a cookie or another session.
var CheckInsNotTheSession = Condition{"check-in read from a cookie or another session"}
