package apicode

import "net/http"

var (
	// Overloaded refuses a request that got no database connection in time, before any of it ran.
	Overloaded = both("OVERLOADED", http.StatusTooManyRequests, "The server has more requests than it can carry, and this one got no database connection in time. Nothing of it ran. Send it again after the answer's Retry-After.")
	// DatabaseBusy refuses a request that had begun and then got no database connection in time.
	DatabaseBusy = both("DATABASE_BUSY", http.StatusServiceUnavailable, "The request got no database connection in time, and Dispatch saved nothing that it writes. Send it again after the answer's Retry-After, and a write under the same Idempotency-Key.")
)
