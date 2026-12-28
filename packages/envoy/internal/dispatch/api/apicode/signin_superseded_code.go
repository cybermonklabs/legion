package apicode

import "net/http"

// SigninSuperseded is a sign-in that another Google account's sign-in to the same address replaced
// while it was in flight.
var SigninSuperseded = server("SIGNIN_SUPERSEDED", http.StatusConflict, "Another Google account signed in to the same address while this sign-in ran. Start over at /auth/start.")
