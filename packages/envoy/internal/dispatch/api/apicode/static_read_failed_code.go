package apicode

import "net/http"

// StaticReadFailed is a dashboard file whose open, stat or read failed other than as missing.
var StaticReadFailed = server("STATIC_READ_FAILED", http.StatusInternalServerError)
