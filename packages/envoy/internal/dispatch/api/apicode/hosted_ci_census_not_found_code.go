package apicode

import "net/http"

// HostedCICensusNotFound is a census request that does not exist, or that another identity opened.
var HostedCICensusNotFound = internalOnly("HOSTED_CI_CENSUS_NOT_FOUND", http.StatusNotFound, "No census request of the caller's identity has this id. A request another job opened reads as one that does not exist.")

// HostedCIRequestMissing is a census request that does not exist or that another identity opened.
var HostedCIRequestMissing = Condition{"hosted ci census request missing"}
