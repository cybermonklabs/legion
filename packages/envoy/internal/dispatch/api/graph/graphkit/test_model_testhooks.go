//go:build testhooks

package graphkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

func (s *Server) testModel(name string, base reviewer.Model, refused error) (reviewer.Model, error) {
	if !s.Deps.TestHooks.Enabled {
		return reviewer.Model{}, refused
	}
	served, listed := s.Deps.TestHooks.Models[name]
	if !listed {
		return reviewer.Model{}, core.Errorf(apicode.TestModelRefused,
			"the %s header names %q, which DISPATCH_TEST_MODELS does not list", TestModelHeader, name)
	}
	base.Model, base.Pace = served.Model, served.Pace
	return base, nil
}
