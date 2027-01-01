package apicode

import "net/http"

// CheckInThreadKind refuses a check-in request: a check-in belongs only to a comment thread of its issue: thread_id names no comment of the issue, a comment in an ask's thread, or a comment whose thread reaches no first comment or one that is deleted.
var CheckInThreadKind = v2Only("CHECK_IN_THREAD_KIND", http.StatusBadRequest, "A check-in belongs only to a comment thread of its issue: thread_id names no comment of the issue, a comment in an ask's thread, or a comment whose thread reaches no first comment or one that is deleted.")

// CheckInOnAnAskThread is a check-in asked for on a comment in an ask's thread.
var CheckInOnAnAskThread = Condition{"a check-in on an ask's thread"}

// CheckInOffAnIssue is a thread_id that names no comment of the issue, or a comment whose thread reaches no first comment.
var CheckInOffAnIssue = Condition{"a check-in on no comment thread of the issue"}
