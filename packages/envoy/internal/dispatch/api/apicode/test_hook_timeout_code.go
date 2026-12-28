package apicode

import "net/http"

// TestHookTimeout is a test hook call whose time ran out, or whose caller canceled it after the
// call was sent, before every acknowledgement came.
var TestHookTimeout = server("TEST_HOOK_TIMEOUT", http.StatusGatewayTimeout, "A test hook call ran out of time, or its caller cancelled it after it was sent, while acknowledgements were still owed.")
