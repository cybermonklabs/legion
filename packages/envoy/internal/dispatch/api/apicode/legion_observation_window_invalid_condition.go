package apicode

// LegionObservationWindowInvalid is a read of a project's Legion observations whose query names
// no window, a malformed or reversed one, half of a comparison pair, a window or filter key twice,
// or is no query string (GET /api/v2/projects/{key}/legion/observations).
var LegionObservationWindowInvalid = Condition{"legion observation window invalid"}
