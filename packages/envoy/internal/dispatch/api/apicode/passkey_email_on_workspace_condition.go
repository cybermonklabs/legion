package apicode

// PasskeyEmailOnWorkspace is an enrollment link asked for an address of the configured sign-in
// domain (POST /api/v2/members/{email}/passkey-links), answered PASSKEY_LINK_WORKSPACE_EMAIL.
var PasskeyEmailOnWorkspace = Condition{"the email belongs to the configured sign-in domain"}
