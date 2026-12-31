package apicode

import "net/http"

// WriteConflict refuses a write that lost to another one: each of its attempts found the rows it needs
// changed, an issue that it had looked for in vain appeared, or PostgreSQL ended it as a deadlock. The
// write of one issue applied nothing. A change that goes issue by issue keeps what it wrote before.
// The same request sent again can pass.
var WriteConflict = both("WRITE_CONFLICT", http.StatusServiceUnavailable,
	"Other writes changed what this write reads at each of its attempts, created an issue that it had looked for and not found, or waited for it while it waited for them. A write of one issue applied nothing. A change that goes issue by issue keeps what it wrote before, and its answer names those of the issues that you can see. Send the same request again.")
