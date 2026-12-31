package documents

import (
	"net/http"
)

type DocumentSocket interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
	RefuseHiddenDocument(http.ResponseWriter)
}
