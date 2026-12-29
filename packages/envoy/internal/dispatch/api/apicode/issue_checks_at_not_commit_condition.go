package apicode

// IssueChecksAtNotCommit is a read of an issue's checks whose at is no commit id
// (GET /api/v2/issues/{key}/checks), answered INVALID_QUERY before the checks are read.
var IssueChecksAtNotCommit = Condition{"issue checks at not a commit"}
