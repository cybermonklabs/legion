package apicode

import "net/http"

// RUMDisabled is a browser's RUM batch sent to a Dispatch that names no RUM intake to forward it
// to.
var RUMDisabled = v2Only("RUM_DISABLED", http.StatusServiceUnavailable)
