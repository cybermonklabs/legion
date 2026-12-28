package apicode

import "net/http"

// AuthParamsInvalid is an /auth/callback that carries the issuer's error, lacks a code or a state,
// or carries a code longer than oidc.MaxCallbackCode.
var AuthParamsInvalid = server("AUTH_PARAMS_INVALID", http.StatusBadRequest, "The sign-in callback carries the issuer's error, lacks a code or a state, or carries a code longer than its limit.")
