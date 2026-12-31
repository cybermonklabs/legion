package apicode

import "net/http"

// PasskeyRefused is a passkey ceremony request whose body or authenticator answer Dispatch
// cannot use.
var PasskeyRefused = server("PASSKEY_REFUSED", http.StatusBadRequest)
