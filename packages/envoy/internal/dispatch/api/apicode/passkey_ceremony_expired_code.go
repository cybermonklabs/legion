package apicode

import "net/http"

// PasskeyCeremonyExpired is a passkey ceremony finish whose signed ceremony cookie is
// missing, expired, already used or replaced by a later enrollment.
var PasskeyCeremonyExpired = server("CEREMONY_EXPIRED", http.StatusBadRequest)
