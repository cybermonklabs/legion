package apicode

import "net/http"

// PasskeyRateLimited is a passkey ceremony request that the process's per-address
// limit has no room for now.
var PasskeyRateLimited = server("PASSKEY_RATE_LIMITED", http.StatusTooManyRequests)
