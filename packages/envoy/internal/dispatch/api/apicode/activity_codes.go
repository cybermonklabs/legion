package apicode

import (
	"net/http"
)

// ActivityStoreUnavailable answers a read of one session's activity whose session-tie store could
// not be read to prove which issues tie or visit the session. The project read (ProjectNotFound),
// the not-found read (NotFound), the invalid query (InvalidQuery) and the limit (InvalidLimit)
// reuse the shared codes.
var ActivityStoreUnavailable = both("ACTIVITY_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "The transcript store could not be read to prove which issues tie or visit the session. Try again or narrow the time window.")

var (
	// ActivityWindowInvalid is a window of a session's activity that names no from or to, whose to
	// is not after its from, or that is longer than the route takes.
	ActivityWindowInvalid = Condition{"activity window invalid"}
	// ActivityCursorInvalid is an after of the transcript page that is not the transcript_next of
	// the page before it.
	ActivityCursorInvalid = Condition{"activity transcript cursor invalid"}
	// ActivityLimitInvalid is a transcript limit outside the bounds of the route.
	ActivityLimitInvalid = Condition{"activity transcript limit out of bounds"}
	// ActivitySessionMissing is a session the viewer reaches through no issue of the project it
	// reads: one that does not exist, one of another project, one tied or visited only through
	// issues the viewer cannot see, and one the views do not give, all in the same words.
	ActivitySessionMissing = Condition{"activity session not reached through the project"}
	// ActivityStoreUnreadable is a read of the session ties that the store did not answer.
	ActivityStoreUnreadable = Condition{"activity session ties unreadable"}
)
