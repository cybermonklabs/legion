package apicode

import "net/http"

// SigninFailed is a code exchange that failed, other than for an issuer this process has not
// discovered or that could not answer, which is SigninUnavailable.
var SigninFailed = server("SIGNIN_FAILED", http.StatusBadGateway, "The exchange of the sign-in callback's code with the sign-in issuer failed, other than by the issuer being undiscovered or unable to answer.")
