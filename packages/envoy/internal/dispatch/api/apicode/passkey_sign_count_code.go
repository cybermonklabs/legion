package apicode

import "net/http"

// PasskeySignCount is a passkey sign-in whose authenticator counter did not move
// past the count Dispatch holds, the mark of a cloned authenticator.
var PasskeySignCount = server("PASSKEY_SIGN_COUNT", http.StatusUnauthorized)
