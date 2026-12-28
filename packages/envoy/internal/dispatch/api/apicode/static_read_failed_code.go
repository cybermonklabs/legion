package apicode

import "net/http"

// StaticReadFailed is a dashboard file whose open, stat or read failed other than as missing.
var StaticReadFailed = server("STATIC_READ_FAILED", http.StatusInternalServerError, "The server failed to open, stat or read a file of the dashboard build, other than by finding it missing.")
