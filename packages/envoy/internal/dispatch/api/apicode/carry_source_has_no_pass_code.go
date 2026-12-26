package apicode

import "net/http"

// CarrySourceHasNoPass refuses to carry a check result when the earlier commit has no standing
// pass for the check's current revision.
var CarrySourceHasNoPass = both("CARRY_SOURCE_HAS_NO_PASS", http.StatusConflict)
