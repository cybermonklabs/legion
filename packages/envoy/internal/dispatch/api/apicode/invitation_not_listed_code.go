package apicode

import "net/http"

// InvitationNotListed is a passkey enrollment whose link was withdrawn, or whose
// address no project lists directly.
var InvitationNotListed = server("INVITATION_NOT_LISTED", http.StatusForbidden)
