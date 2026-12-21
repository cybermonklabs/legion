package apicode

import "net/http"

// AuthStateInvalid is an /auth/callback with no state cookie, or one that does not verify, has
// lapsed, or names another sign-in's state.
var AuthStateInvalid = server("AUTH_STATE_INVALID", http.StatusBadRequest)
