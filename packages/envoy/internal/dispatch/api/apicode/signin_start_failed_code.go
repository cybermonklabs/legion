package apicode

import "net/http"

// SigninStartFailed is a sign-in /auth/start could not open: no random state or nonce, or a state
// cookie that could not be signed.
var SigninStartFailed = server("SIGNIN_START_FAILED", http.StatusInternalServerError)
