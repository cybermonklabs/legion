package apicode

import "net/http"

// EventHeadUnavailable says that no event id is proven final yet, which the page asks again for.
var EventHeadUnavailable = server("EVENT_HEAD_UNAVAILABLE", http.StatusServiceUnavailable, "No event id is proven final yet, so the signed-in page's identity read has no event head; ask again.")
