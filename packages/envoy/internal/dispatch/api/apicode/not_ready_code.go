package apicode

import "net/http"

// NotReady is a request that comes while the server is still starting, before it opens its
// routes.
var NotReady = both("NOT_READY", http.StatusServiceUnavailable)
