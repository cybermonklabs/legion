package apicode

// ReferenceListsConflict is a read of an issue's references that names a mention list beside another
// list (GET /api/v2/issues/{key}/references), answered INVALID_QUERY before the issue is read.
var ReferenceListsConflict = Condition{"reference lists conflict"}
