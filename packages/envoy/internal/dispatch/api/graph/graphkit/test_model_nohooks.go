//go:build !testhooks

package graphkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func (s *Server) testModel(string) (chosen reviewer.Model, listed, hooksOn bool) {
	return reviewer.Model{}, false, false
}
