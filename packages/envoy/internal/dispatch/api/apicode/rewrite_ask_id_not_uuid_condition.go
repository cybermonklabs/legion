package apicode

// RewriteAskIDNotUUID is a Rewrite whose ask id is still no UUID after prefix resolution (PUT
// /asks/{id}/rewrite, and the POST routes and the stream that it and GET /asks/{id}/rewrite take
// the place of), answered ASK_ID_INPUT before the ask is read.
var RewriteAskIDNotUUID = Condition{"rewrite ask id not a UUID"}
