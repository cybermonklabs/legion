package apicode

// ApprovalAnswerWithoutApproveScope is an answer of an approval request from a credential that does
// not hold the approve scope, which the ask's row shows is needed (PUT /api/v2/asks/{id}/state),
// answered OAUTH_SCOPE_REQUIRED.
var ApprovalAnswerWithoutApproveScope = Condition{"approval answer without the approve scope"}
