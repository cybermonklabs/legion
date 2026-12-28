package apicode

import "net/http"

// SigninStartFailed is a sign-in /auth/start could not open: a state cookie that could not be
// signed.
var SigninStartFailed = server("SIGNIN_START_FAILED", http.StatusInternalServerError, "The server could not sign the state cookie of a new sign-in, so /auth/start does not start it.")
