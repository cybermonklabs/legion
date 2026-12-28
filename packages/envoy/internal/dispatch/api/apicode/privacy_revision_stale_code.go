package apicode

import "net/http"

// PrivacyRevisionStale refuses an acknowledgement whose revision is not the project's latest
// privacy preparation in the preparing state.
var PrivacyRevisionStale = both("PRIVACY_REVISION_STALE", http.StatusConflict)
