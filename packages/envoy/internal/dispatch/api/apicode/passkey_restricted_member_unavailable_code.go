package apicode

import "net/http"

// PasskeyRestrictedMemberUnavailable refuses a passkey ceremony of a full member whom no admin
// registered, whom the invited sign-in would make restricted (identity.ErrPasskeyFullMember). The
// ceremony routes answer in the V1 form, in which RestrictedMemberUnavailable, a code of /api/v2
// alone, has no name, so they answer this server code of the same name and status.
var PasskeyRestrictedMemberUnavailable = server("RESTRICTED_MEMBER_UNAVAILABLE", http.StatusConflict)
