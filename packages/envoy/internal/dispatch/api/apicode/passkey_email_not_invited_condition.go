package apicode

// PasskeyEmailNotInvited is an enrollment link asked for an address nobody invited (access.Invited)
// (PATCH /api/v2/people/{email} with passkey_link), answered PASSKEY_LINK_NOT_INVITED.
var PasskeyEmailNotInvited = Condition{"the passkey email is not invited"}
