package apicode

// IssueListTextTooLong is an issue list's q of more than 200 characters (GET /api/v2/issues and
// GET /api/v2/projects/{key}/issues), answered INVALID_QUERY.
var IssueListTextTooLong = Condition{"issue list text too long"}
