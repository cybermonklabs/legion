package apicode

// ChangeSetVersionsInvalid is a read of a document's change set whose query leaves out
// version_from or version_to, or names a version_from not below its version_to (GET
// /api/v2/artifacts/{id}/changes), answered INVALID_QUERY.
var ChangeSetVersionsInvalid = Condition{"change set versions invalid"}
