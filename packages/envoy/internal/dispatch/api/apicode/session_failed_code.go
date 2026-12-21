package apicode

import "net/http"

// SessionFailed is a session generation that could not be ensured or revoked.
var SessionFailed = server("SESSION_FAILED", http.StatusInternalServerError)
