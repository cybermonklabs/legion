package apicode

import "net/http"

// PasskeyUnknown is a passkey sign-in whose credential Dispatch does not hold.
var PasskeyUnknown = server("PASSKEY_UNKNOWN", http.StatusUnauthorized)
