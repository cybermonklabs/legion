package apicode

import "net/http"

var CodegraphRegistrationUnavailable = both("CODEGRAPH_REGISTRATION_UNAVAILABLE", http.StatusServiceUnavailable, "This deployment does not configure both regional buckets of the CodeGraph scope that the registration read names.")

var (
	CodegraphInputInvalid             = Condition{"CodeGraph operator input is invalid"}
	CodegraphRowMissing               = Condition{"the selected CodeGraph scope has no matching row"}
	CodegraphWriteConflict            = Condition{"the current CodeGraph row state refuses the requested write"}
	CodegraphSourceIdentityUnverified = Condition{"GitHub did not verify the CodeGraph source's current name, ID and default branch"}
)
