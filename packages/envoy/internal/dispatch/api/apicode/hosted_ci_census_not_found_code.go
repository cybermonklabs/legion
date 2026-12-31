package apicode

import "net/http"

// HostedCICensusNotFound is a census request or a census that does not exist, or a census request
// another identity registered.
var HostedCICensusNotFound = v2Only("HOSTED_CI_CENSUS_NOT_FOUND", http.StatusNotFound, "No census request of the caller's identity has this id, or no census has this id. A request another job registered reads as one that does not exist.")

var (
	// HostedCIRequestMissing is a census request that does not exist or that another identity
	// registered.
	HostedCIRequestMissing = Condition{"hosted ci census request missing"}
	// HostedCICensusMissing is a census that does not exist.
	HostedCICensusMissing = Condition{"hosted ci census missing"}
)
