package apicode

// EventPagesIssuesInvalid is a read of event pages whose issue parameters name no issue, more than
// the read takes, or an empty or repeated key, or whose issue_before names an issue the read does
// not request or names one twice (GET /api/v2/events/pages), answered INVALID_QUERY.
var EventPagesIssuesInvalid = Condition{"event pages issues invalid"}
