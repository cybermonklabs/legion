//go:build !testhooks

package graphkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func (*Server) testModel(_ string, _ reviewer.Model, refused error) (reviewer.Model, error) {
	return reviewer.Model{}, refused
}
