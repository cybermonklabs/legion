package apicode

import "net/http"

// PasskeyLinkNotInvited is an enrollment link asked for an address no project names directly.
// Only /api/v2 serves the passkey routes.
var PasskeyLinkNotInvited = v2Only("PASSKEY_LINK_NOT_INVITED", http.StatusConflict, "An enrollment link is asked for an email that no project lists directly.")
