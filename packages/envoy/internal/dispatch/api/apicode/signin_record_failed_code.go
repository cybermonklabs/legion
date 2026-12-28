package apicode

import "net/http"

// SigninRecordFailed is a sign-in whose person could not be recorded or read back.
var SigninRecordFailed = server("SIGNIN_RECORD_FAILED", http.StatusInternalServerError, "The server could not record the person who signed in, or could not read back the account it recorded.")
