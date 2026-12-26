package apicode

import "net/http"

// PrivacyStoreRequired refuses a privacy-state read or acknowledgement from a caller that is
// not a listed privacy store, or an acknowledgement for a store other than the caller's own.
var PrivacyStoreRequired = both("PRIVACY_STORE_REQUIRED", http.StatusForbidden)
