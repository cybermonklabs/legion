package apicode

import "net/http"

// EventHeadReadFailed is the event log's head that could not be read at all, which the page
// retries on its bounded rule.
var EventHeadReadFailed = server("EVENT_HEAD_READ_FAILED", http.StatusServiceUnavailable)
