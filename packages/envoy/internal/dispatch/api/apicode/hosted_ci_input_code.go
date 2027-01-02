package apicode

import "net/http"

// HostedCIInput is a hosted CI facts request or census registration whose fields break the
// route's contract.
var HostedCIInput = internalOnly("HOSTED_CI_INPUT", http.StatusBadRequest, "The hosted CI request's fields break the route's contract: for example a repository that is not owner/name, a workflow that is not a workflow file's path, a run id or attempt below one, a wait above 10 seconds, or a census version other than 1. The message names the field.")

// HostedCIInputInvalid is a hosted CI facts request or census registration whose fields break the
// route's contract.
var HostedCIInputInvalid = Condition{"hosted ci input invalid"}
