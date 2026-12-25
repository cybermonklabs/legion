package apicode

// PrivacyAckHoldInvalid is a privacy store's acknowledgement whose held is neither held nor none
// (PUT /api/v2/projects/{key}/privacy-state/acks/{store}), answered INVALID_BODY.
var PrivacyAckHoldInvalid = Condition{"privacy acknowledgement held is neither held nor none"}
