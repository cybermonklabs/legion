package apicode

// PasskeyEmailOnWorkspace is an enrollment link asked for an address of the configured sign-in
// domain (PATCH /api/v2/people/{email} with passkey_link), answered PASSKEY_LINK_WORKSPACE_EMAIL.
var PasskeyEmailOnWorkspace = Condition{"the email belongs to the configured sign-in domain"}
