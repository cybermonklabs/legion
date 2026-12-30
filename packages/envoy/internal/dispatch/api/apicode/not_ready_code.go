package apicode

import "net/http"

// NotReady is a request that comes while the server is still starting, before it opens its
// routes.
var NotReady = both("NOT_READY", http.StatusServiceUnavailable, "The server process has not opened its routes yet, or it has closed them to stop, so it serves no request now. Try again in a moment.")
