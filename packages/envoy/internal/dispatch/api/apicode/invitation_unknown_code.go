package apicode

import "net/http"

// InvitationUnknown is a passkey enrollment whose link token names no link.
var InvitationUnknown = server("INVITATION_UNKNOWN", http.StatusNotFound)
