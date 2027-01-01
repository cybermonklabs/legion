package apicode

// IssueChecksFormsConflict is a read of an issue's checks that names an empty check, gives check
// beside results, or gives comparisons without results (GET /api/v2/issues/{key}/checks), answered
// INVALID_QUERY before the checks are read.
var IssueChecksFormsConflict = Condition{"issue checks forms conflict"}
