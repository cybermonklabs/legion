package apicode

import "net/http"

// EventHeadUnavailable says that no event id is proven final yet, which the page asks again for.
var EventHeadUnavailable = server("EVENT_HEAD_UNAVAILABLE", http.StatusServiceUnavailable)
