package apicode

import "net/http"

// InvitationExpired is a passkey enrollment whose link is past its expiry.
var InvitationExpired = server("INVITATION_EXPIRED", http.StatusGone)
