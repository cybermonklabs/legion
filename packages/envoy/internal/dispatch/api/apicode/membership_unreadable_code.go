package apicode

import "net/http"

// MembershipUnreadable is a passkey request whose invitation read failed: Dispatch could not read
// which projects list the person. It ends nothing, so an existing sign-in is kept and its next
// request answers once the lists are readable. A passkey enrollment or sign-in must begin again,
// since a finish has already used its ceremony.
var MembershipUnreadable = both("MEMBERSHIP_UNREADABLE", http.StatusServiceUnavailable, "Dispatch could not read which projects list a passkey holder. An existing sign-in is kept, and its requests answer once the lists are readable again. A passkey enrollment or sign-in that fails this way must begin again, since a finish has already used its ceremony.")
