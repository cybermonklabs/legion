package main

import (
	"context"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/serviceend"
)

type serviceEndsGate struct {
	ends          *serviceend.Checker
	anotherAdmits func(ctx context.Context) (bool, error)
	open          atomic.Bool
}

func (g *serviceEndsGate) waits(ctx context.Context) bool {
	if g == nil || g.open.Load() {
		return false
	}
	if !g.ends.AnsweredOnce() {
		ctx, cancel := context.WithTimeout(ctx, readyzTimeout)
		defer cancel()
		admits, err := g.anotherAdmits(ctx)
		if err != nil {
			return false
		}
		if admits {
			return true
		}
	}
	g.open.Store(true)
	return false
}
