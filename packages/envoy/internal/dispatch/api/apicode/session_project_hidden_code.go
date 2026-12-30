package apicode

import "net/http"

// SessionProjectHidden refuses a direct message or a broadcast of a session that has a project
// which its own credential does not see.
var SessionProjectHidden = both("SESSION_PROJECT_HIDDEN", http.StatusForbidden, "The session belongs to a project that its credential no longer sees, so it sends no direct message and no broadcast. Start a new session to send it.")
