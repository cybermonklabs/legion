package graphkit

import (
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

const TestModelHeader = "Dispatch-Test-Model"

var TestModelRefusal = apicode.Refusal{Condition: apicode.TestModelUnserved, Code: apicode.TestModelRefused}

func (s *Server) RequestModel(r *http.Request, base reviewer.Model) (reviewer.Model, error) {
	name := strings.TrimSpace(r.Header.Get(TestModelHeader))
	if name == "" {
		return base, nil
	}
	return s.testModel(name, base, core.Errorf(apicode.TestModelRefused,
		"the %s header names a test model, and this server runs without its test hooks: only dispatchd-test, built with -tags testhooks, serves one", TestModelHeader))
}
