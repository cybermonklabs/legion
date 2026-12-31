package apicode

// OwnHistoryFiltersInvalid is a read of a person's own history on /api/v2 that names a blank project,
// or whose from is after its to (GET /api/v2/me/answers), answered INVALID_QUERY.
var OwnHistoryFiltersInvalid = Condition{"own history filters invalid"}
