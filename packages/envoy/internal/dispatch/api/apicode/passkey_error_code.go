package apicode

import "net/http"

// PasskeyError is a passkey ceremony that Dispatch could not start or complete for a
// reason of its own.
var PasskeyError = server("PASSKEY_ERROR", http.StatusInternalServerError)
