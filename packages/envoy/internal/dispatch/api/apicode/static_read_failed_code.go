package apicode

import "net/http"

// StaticReadFailed is a dashboard file whose open, stat or read failed other than as missing, but
// the favicon, whose failed stat answers 204.
var StaticReadFailed = server("STATIC_READ_FAILED", http.StatusInternalServerError)
