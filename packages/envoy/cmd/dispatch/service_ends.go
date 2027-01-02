package main

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/serviceend"
)

type serviceEndsGate struct {
	ends *serviceend.Checker
	live func(ctx context.Context) ([]processes.Process, error)
	open atomic.Bool
}

func (g *serviceEndsGate) waits(ctx context.Context) bool {
	if g == nil || g.open.Load() {
		return false
	}
	if !g.ends.AnsweredOnce() {
		ctx, cancel := context.WithTimeout(ctx, readyzTimeout)
		defer cancel()
		live, err := g.live(ctx)
		if err != nil {
			return false
		}
		if slices.ContainsFunc(live, func(p processes.Process) bool { return p.AdmitsServices }) {
			return true
		}
	}
	g.open.Store(true)
	return false
}
