package apicode

import "net/http"

// MethodNotAllowed is a method the GitHub proxy does not take.
var MethodNotAllowed = server("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, "The GitHub proxy reads only, with GET.")
