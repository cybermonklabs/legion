package apicode

import "net/http"

// WorkspaceAddress is a passkey ceremony for an address of the configured sign-in
// domain, which signs in through Google alone.
var WorkspaceAddress = server("WORKSPACE_ADDRESS", http.StatusForbidden)
