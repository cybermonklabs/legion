package apicode

// RewriteStreamAskMissing is the ask whose Rewrite draft GET /api/v2/asks/{id}/rewrites/stream
// would stream that no ask is, or that is of a project the caller does not read, answered
// NOT_FOUND as the ask's own read answers it.
var RewriteStreamAskMissing = Condition{"rewrite stream ask missing"}
