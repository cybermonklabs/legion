package apicode

import (
	"net/http"
)

var (
	ComponentsInput = both("COMPONENTS_INPUT", http.StatusBadRequest)
)

var (
	SourceAccess   = both("SOURCE_ACCESS", http.StatusConflict)
	SourceInput    = both("SOURCE_INPUT", http.StatusBadRequest)
	SourceNotFound = both("SOURCE_NOT_FOUND", http.StatusNotFound)
)
