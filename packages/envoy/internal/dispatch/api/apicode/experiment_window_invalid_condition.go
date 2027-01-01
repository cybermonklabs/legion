package apicode

// ExperimentWindowInvalid is a read of GET /api/v2/projects/{key}/activity/experiments or of one
// experiment's item whose from or to is missing, whose from is not before its to, or whose window is
// longer than the routes allow, answered INVALID_QUERY.
var ExperimentWindowInvalid = Condition{"experiment window invalid"}
