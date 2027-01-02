package apicode

import "net/http"

// NotListed is a passkey sign-in for an address no project lists directly.
var NotListed = server("NOT_LISTED", http.StatusForbidden)
