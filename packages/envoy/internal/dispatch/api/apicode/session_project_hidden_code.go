package apicode

import "net/http"

// SessionProjectHidden refuses an entry on no issue and no document of a project from a session that was placed in, or has
// used, a project which its own credential does not see.
var SessionProjectHidden = both("SESSION_PROJECT_HIDDEN", http.StatusForbidden)
