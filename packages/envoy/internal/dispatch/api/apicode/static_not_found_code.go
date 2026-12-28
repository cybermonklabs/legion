package apicode

import "net/http"

// StaticNotFound is a file path no build holds, here or in the asset store, or a source map the
// server withholds.
var StaticNotFound = server("STATIC_NOT_FOUND", http.StatusNotFound, "The path names a file no dashboard build holds, here or in the asset store, or a source map the server withholds.")
