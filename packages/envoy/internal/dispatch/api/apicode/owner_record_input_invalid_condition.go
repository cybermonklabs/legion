package apicode

// OwnerRecordInputInvalid is an owner's record of a session (POST /api/v2/sessions/owner-record) with a member
// missing, null where it may not be, or holding a value that breaks its rule, answered INVALID_BODY.
var OwnerRecordInputInvalid = shared("owner record input invalid", InvalidBody)
