package graphkit

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const TestModelHeader = "Dispatch-Test-Model"

// TestModelRefusal is a header that names a test model, on a Dispatch that runs without its test hooks or
// that lists no test model of that name (DISPATCH_TEST_MODELS).
var TestModelRefusal = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.TestModelRefused}

func (s *Server) RequestModel(r *http.Request, base reviewer.Model) (reviewer.Model, error) {
	name := strings.TrimSpace(r.Header.Get(TestModelHeader))
	if name == "" {
		return base, nil
	}
	return s.testModel(name, base, core.InputErrorf(TestModelHeader, apicode.TestModelRefused,
		"the %s header names a test model, and this server runs without its test hooks: only dispatchd-test, built with -tags testhooks, serves one", TestModelHeader))
}
