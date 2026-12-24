package apicode

// RewriteInstructionsBodyInvalid is a Rewrite with instructions, POST /asks/{id}/instructed-rewrites,
// sent a body that holds a member other than instructions, or instructions of null, answered
// INVALID_JSON.
var RewriteInstructionsBodyInvalid = Condition{"rewrite instructions body invalid"}
