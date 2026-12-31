package apicode

import "net/http"

// HostedCINotServed is a facts request for a repository whose copy Dispatch cannot vouch for on
// this deployment: no grant reads it, the durable's filter does not name it, the worker has not
// read the durable yet, or nothing shows that GitHub names it in the lower case the filter matches
// (the worker has copied no delivery under that exact name, or the caller's token names it in
// another case).
var HostedCINotServed = v2Only("HOSTED_CI_NOT_SERVED", http.StatusConflict, "Dispatch cannot vouch for its copy of this repository's runs on this deployment: no grant reads it, the durable's filter does not name it, the worker has not read the durable yet, or nothing shows GitHub names it in the lower case the filter matches. The job reads GitHub instead.")

// HostedCIRepositoryUnserved is a facts request for a repository whose copy Dispatch cannot vouch
// for on this deployment.
var HostedCIRepositoryUnserved = Condition{"hosted ci repository not served"}
