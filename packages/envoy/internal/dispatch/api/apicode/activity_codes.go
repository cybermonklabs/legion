package apicode

import (
	"net/http"
)

// ActivityStoreUnavailable answers a read of one session's activity whose session-tie store could
// not be read to prove which issues tie or visit the session. The project read (ProjectNotFound),
// the not-found read (NotFound) and the invalid query (InvalidQuery) reuse the shared codes.
var ActivityStoreUnavailable = both("ACTIVITY_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "The transcript store could not be read to prove which issues tie or visit the session. Try again or narrow the time window.")
