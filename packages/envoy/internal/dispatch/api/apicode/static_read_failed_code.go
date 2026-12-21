package apicode

import "net/http"

// StaticReadFailed is a dashboard file the filesystem failed to stat or read.
var StaticReadFailed = server("STATIC_READ_FAILED", http.StatusInternalServerError)
