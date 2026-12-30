package apicode

import "net/http"

// CheckInThreadKind refuses a check-in request: a check-in belongs only to a comment thread of an issue: the comment is in an ask's thread, on a document, or in a thread that reaches no first comment.
var CheckInThreadKind = v2Only("CHECK_IN_THREAD_KIND", http.StatusBadRequest, "A check-in belongs only to a comment thread of an issue: the comment is in an ask's thread, on a document, or in a thread that reaches no first comment.")

// CheckInOnAnAskThread is a check-in asked for on a comment in an ask's thread.
var CheckInOnAnAskThread = Condition{"a check-in on an ask's thread"}

// CheckInOffAnIssue is a check-in asked for on a comment of a document, or a thread that reaches no first comment.
var CheckInOffAnIssue = Condition{"a check-in on a thread of no issue"}
