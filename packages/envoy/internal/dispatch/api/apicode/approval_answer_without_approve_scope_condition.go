package apicode

// ApprovalAnswerWithoutApproveScope is an answer of an approval request from a credential that
// does not hold the approve scope, which only the ask's row, read in the answer's transaction,
// shows is needed (PUT /api/v2/asks/{id}/state), answered OAUTH_SCOPE_REQUIRED.
var ApprovalAnswerWithoutApproveScope = Condition{"approval answer without the approve scope"}
