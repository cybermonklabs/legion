package apicode

import "net/http"

var RequestBodiesBusy = both("REQUEST_BODIES_BUSY", http.StatusServiceUnavailable, "The server holds as many large request bodies as it can, or the rest of this one did not arrive in time. The write did not run. The answer carries `Retry-After`.")
