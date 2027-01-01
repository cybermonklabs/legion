package apicode

// RewriteInstructionsBodyInvalid is a Rewrite that takes instructions, PUT /asks/{id}/rewrite or POST
// /asks/{id}/instructed-rewrites, sent a body that holds a member other than instructions, or
// instructions of null, answered INVALID_JSON.
var RewriteInstructionsBodyInvalid = Condition{"rewrite instructions body invalid"}
