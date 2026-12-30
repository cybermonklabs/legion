package apicode

import "net/http"

// TestHookUnavailable is a test hook call whose database read or send failed, or one its caller
// canceled before the call was sent.
var TestHookUnavailable = server("TEST_HOOK_UNAVAILABLE", http.StatusServiceUnavailable)
