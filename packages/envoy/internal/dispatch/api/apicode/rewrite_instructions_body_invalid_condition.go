package apicode

// RewriteInstructionsBodyInvalid is a POST /asks/{id}/instructed-rewrites whose body holds a member
// other than instructions, or instructions of null, answered INVALID_JSON.
var RewriteInstructionsBodyInvalid = Condition{"rewrite instructions body invalid"}
