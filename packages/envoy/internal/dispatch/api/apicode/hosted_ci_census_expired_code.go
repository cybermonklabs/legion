package apicode

import "net/http"

// HostedCICensusExpired is a census receipt sent after the census's deadline.
var HostedCICensusExpired = internalOnly("HOSTED_CI_CENSUS_EXPIRED", http.StatusGone, "The census's deadline passed before its producer published a receipt, so it takes none. Each of its requests reads unavailable, and a later registration starts another census.")

// HostedCICensusPastDeadline is a census receipt sent after the census's deadline.
var HostedCICensusPastDeadline = Condition{"hosted ci census past its deadline"}
