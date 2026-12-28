package apicode

import "net/http"

// DevSigninInput is a dev sign-in request without a login or with a next that names no page of the
// dashboard's origin.
var DevSigninInput = server("DEV_SIGNIN_INPUT", http.StatusBadRequest, "A dev sign-in request names no login, or a next that names no page of the dashboard's origin.")
