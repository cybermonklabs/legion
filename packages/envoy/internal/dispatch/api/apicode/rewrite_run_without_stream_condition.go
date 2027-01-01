package apicode

// RewriteRunWithoutStream is a read of an ask's rewrite that gives at, which selects the run whose
// draft is streamed, with no Accept of text/event-stream (GET /api/v2/asks/{id}/rewrite), answered
// INVALID_QUERY.
var RewriteRunWithoutStream = Condition{"rewrite run without stream"}
