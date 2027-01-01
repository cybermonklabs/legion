package apicode

import "net/http"

// RequestTimeout is a GET or HEAD whose read ran past its bound before its answer's header went
// out (httpanswer's read deadline). The answer boundary sends it with Retry-After: 1, and the
// same read sent again can succeed.
var RequestTimeout = both("REQUEST_TIMEOUT", http.StatusServiceUnavailable, "The read ran past its time bound before its answer began, so it was stopped. Send the same read again after the seconds Retry-After gives.")
