package apicode

import "net/http"

// InvitationUsed is a passkey enrollment whose link has already enrolled a passkey.
var InvitationUsed = server("INVITATION_USED", http.StatusGone)
