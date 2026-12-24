package apicode

import "net/http"

// TestHookUnavailable is a test hook call the database refused.
var TestHookUnavailable = server("TEST_HOOK_UNAVAILABLE", http.StatusServiceUnavailable)
