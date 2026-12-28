package apicode

import "net/http"

// StaticNotFound is a file path no build holds, here or in the asset store.
var StaticNotFound = server("STATIC_NOT_FOUND", http.StatusNotFound)
