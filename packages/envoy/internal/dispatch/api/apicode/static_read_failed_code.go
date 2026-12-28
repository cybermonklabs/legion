package apicode

import "net/http"

// StaticReadFailed is a dashboard file's stat or page read that failed other than as missing.
var StaticReadFailed = server("STATIC_READ_FAILED", http.StatusInternalServerError)
