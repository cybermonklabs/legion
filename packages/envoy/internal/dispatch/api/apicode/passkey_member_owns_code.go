package apicode

import "net/http"

// PasskeyMemberOwns is a passkey enrollment for an address whose person owns projects or
// access groups, which the person transfers before enrolling a passkey.
var PasskeyMemberOwns = server("PASSKEY_MEMBER_OWNS", http.StatusConflict)
