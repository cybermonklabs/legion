package apicode

import "net/http"

// DeploysOnlyToken refuses a deploy-only credential on a route that does not accept deploy
// tokens, or a deploy recording outside the repository and program rows granted to that credential.
var DeploysOnlyToken = both("DEPLOYS_ONLY_TOKEN", http.StatusForbidden)
