package apicode

// NearCopyCheckWindowInvalid is a read of a project's near-copy checks whose from is not before
// its to (GET /api/v2/projects/{key}/near-copy-checks), answered INVALID_QUERY.
var NearCopyCheckWindowInvalid = Condition{"near-copy check window invalid"}
