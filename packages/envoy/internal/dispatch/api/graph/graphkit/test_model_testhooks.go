//go:build testhooks

package graphkit

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"

func (s *Server) testModel(name string) (chosen reviewer.Model, listed, hooksOn bool) {
	if !s.Deps.TestHooks.Enabled {
		return reviewer.Model{}, false, false
	}
	chosen, listed = s.Deps.TestHooks.Models[name]
	return chosen, listed, true
}
