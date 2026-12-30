package apicode

import "net/http"

// PasskeyLinkWorkspaceEmail is an enrollment link asked for an address of the configured sign-in
// domain, which signs in through Google alone. Only /api/v2 serves the passkey routes.
var PasskeyLinkWorkspaceEmail = v2Only("PASSKEY_LINK_WORKSPACE_EMAIL", http.StatusConflict, "An enrollment link is asked for an email of the configured sign-in domain, which signs in through Google alone.")
