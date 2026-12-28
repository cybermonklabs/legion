package apicode

import "net/http"

// SigninFailed is a code exchange the token endpoint answered with a 4xx other than 408 or 429, a
// 3xx, or a 2xx that names an error or holds no token; one that meets an issuer this process has
// not discovered, or that the endpoint could not answer, is SigninUnavailable.
var SigninFailed = server("SIGNIN_FAILED", http.StatusBadGateway)
