package api

import (
	"net/http"
	"testing"
)

type layerRefusal struct {
	layer   string
	method  string
	pattern string
	code    string
	request func(t *testing.T) *http.Request
}
