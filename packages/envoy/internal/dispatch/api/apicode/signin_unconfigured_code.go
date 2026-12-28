package apicode

import "net/http"

// SigninUnconfigured is a sign-in on a server whose sign-in issuer is not configured.
var SigninUnconfigured = server("SIGNIN_UNCONFIGURED", http.StatusServiceUnavailable, "Google sign-in is not configured on this server.")
