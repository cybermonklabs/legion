package apicode

import "net/http"

// StaticReadFailed is a dashboard file whose open, stat or read failed other than as missing, but
// a request for /favicon.ico, which answers 204 when a stat of favicon.svg fails or finds a
// directory.
var StaticReadFailed = server("STATIC_READ_FAILED", http.StatusInternalServerError)
