package apicode

import "net/http"

// WriteConflict refuses a write whose attempts each found the rows it needs changed by another
// write. It applied nothing, and the same request sent again can pass.
var WriteConflict = both("WRITE_CONFLICT", http.StatusServiceUnavailable,
	"Other writes changed what this write reads at each of its attempts, or waited for it while it waited for them. Nothing was applied: send the same request again.")
