package apicode

import "net/http"

// DevSigninForbidden is a dev sign-in request from a peer that is not loopback or that carries a
// forwarding header.
var DevSigninForbidden = server("DEV_SIGNIN_FORBIDDEN", http.StatusForbidden)
