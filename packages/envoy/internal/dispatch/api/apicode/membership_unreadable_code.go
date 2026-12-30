package apicode

import "net/http"

// MembershipUnreadable is a passkey-confirmed person whose listing Dispatch could not read, which
// ends nothing: the same request answers once the access lists are readable again.
var MembershipUnreadable = both("MEMBERSHIP_UNREADABLE", http.StatusServiceUnavailable, "Dispatch could not read which projects list a passkey-confirmed person. The sign-in is kept: the same request answers once the access lists are readable again.")
