package apicode

import "net/http"

// HostedCINotServed is a facts request for a repository whose copy Dispatch cannot vouch for on
// this deployment: no grant reads it, or no run that the CI copy lane stored names it in exactly the
// lower case the grant uses (also before the lane stores any run), or the caller's token names it in
// another case.
var HostedCINotServed = internalOnly("HOSTED_CI_NOT_SERVED", http.StatusConflict, "Dispatch cannot vouch for its copy of this repository's runs on this deployment: no grant reads it, or no run that the CI copy lane stored names it in exactly the lower case the grant uses, as before the lane stores any run. The job reads GitHub instead.")

// HostedCIRepositoryUnserved is a facts request for a repository whose copy Dispatch cannot vouch
// for on this deployment.
var HostedCIRepositoryUnserved = Condition{"hosted ci repository not served"}
