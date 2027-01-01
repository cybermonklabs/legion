package apicode

// RewrittenAskMissing is a Rewrite of an ask that no longer exists when its transaction reads it
// (POST /api/v2/asks/{id}/rewrites), answered NOT_FOUND, as the route's id answers an ask nobody
// holds.
var RewrittenAskMissing = Condition{"rewritten ask missing"}
