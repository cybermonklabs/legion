package apicode

// ProjectPlansWindowInvalid is a read of a project's plans whose from is not before its to
// (GET /api/v2/projects/{key}/plans), answered INVALID_QUERY.
var ProjectPlansWindowInvalid = Condition{"project plans window invalid"}
