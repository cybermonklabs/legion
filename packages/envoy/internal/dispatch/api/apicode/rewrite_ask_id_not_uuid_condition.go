package apicode

// RewriteAskIDNotUUID is a Rewrite whose ask id is still no UUID after prefix resolution (POST
// /asks/{id}/rewrites, POST /asks/{id}/instructed-rewrites and GET /asks/{id}/rewrites/stream),
// answered ASK_ID_INPUT before the ask is read.
var RewriteAskIDNotUUID = Condition{"rewrite ask id not a UUID"}
