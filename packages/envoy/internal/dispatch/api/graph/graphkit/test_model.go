package graphkit

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const TestModelHeader = "Dispatch-Test-Model"

var TestModelRefusal = apicode.Refusal{Condition: apicode.TestModelUnserved, Code: apicode.TestModelRefused}

func (s *Server) RequestModel(r *http.Request, base reviewer.Model) (reviewer.Model, error) {
	return s.ModelFor(r.Header.Get(TestModelHeader), base)
}

// ModelFor is base, or the test model that the value of a request's TestModelHeader names.
func (s *Server) ModelFor(header string, base reviewer.Model) (reviewer.Model, error) {
	name := strings.TrimSpace(header)
	if name == "" {
		return base, nil
	}
	return s.testModel(name, base, core.Errorf(apicode.TestModelRefused,
		"the %s header names a test model, and this server runs without its test hooks: only dispatchd-test, built with -tags testhooks, serves one", TestModelHeader))
}
