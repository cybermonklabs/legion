package apicode

import "net/http"

// TestHookUnavailable is a test hook call the database refused, or one its caller canceled before
// the call was sent.
var TestHookUnavailable = server("TEST_HOOK_UNAVAILABLE", http.StatusServiceUnavailable, "The database refused the test hook call, or its caller cancelled the call before it was sent.")
