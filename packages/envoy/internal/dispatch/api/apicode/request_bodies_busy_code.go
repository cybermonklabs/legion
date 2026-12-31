package apicode

import "net/http"

var RequestBodiesBusy = both("REQUEST_BODIES_BUSY", http.StatusServiceUnavailable, "The server holds as many large request bodies as it can, and none of them ended while this one waited. The write did not run. The answer carries `Retry-After`.")
