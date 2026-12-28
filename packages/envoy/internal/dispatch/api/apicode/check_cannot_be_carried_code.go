package apicode

import "net/http"

// CheckCannotBeCarried refuses to carry a pass of a check whose subject is production or graph,
// since either reads a live system and requires a new run and result.
var CheckCannotBeCarried = both("CHECK_CANNOT_BE_CARRIED", http.StatusConflict)
