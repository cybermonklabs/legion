//go:build e2e

package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type rigRuntime struct {
	first, second runtime.Runtime
	moment        claim.Token
	mu            sync.Mutex
	switched      bool
	launched      map[claim.Token]runtime.Runtime
}

var _ runtime.Runtime = (*rigRuntime)(nil)

func (r *rigRuntime) launcher(token claim.Token) runtime.Runtime {
	r.mu.Lock()
	defer r.mu.Unlock()
	if token == r.moment && r.switched {
		return r.second
	}
	return r.first
}

func (r *rigRuntime) holder(token claim.Token) runtime.Runtime {
	r.mu.Lock()
	held, ok := r.launched[token]
	r.mu.Unlock()
	if ok {
		return held
	}
	return r.launcher(token)
}

func (r *rigRuntime) launch(token claim.Token, rt runtime.Runtime, start func() (runtime.Locator, error)) (runtime.Locator, error) {
	loc, err := start()
	if err == nil {
		r.mu.Lock()
		r.launched[token] = rt
		r.mu.Unlock()
	}
	return loc, err
}

func (r *rigRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	rt := r.launcher(spec.Claim)
	return r.launch(spec.Claim, rt, func() (runtime.Locator, error) { return rt.Spawn(ctx, spec) })
}

func (r *rigRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	rt := r.launcher(spec.Claim)
	return r.launch(spec.Claim, rt, func() (runtime.Locator, error) { return rt.Resume(ctx, prev, spec) })
}

func (r *rigRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	return r.holder(loc.Claim).Stop(ctx, loc)
}

func (r *rigRuntime) Release(ctx context.Context, k runtime.Known) error {
	return r.holder(k.Claim).Release(ctx, k)
}

func (r *rigRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	return r.holder(loc.Claim).Probe(ctx, loc)
}

func (r *rigRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	out := make(chan runtime.Observation)
	var sweeps sync.WaitGroup
	for _, rt := range []runtime.Runtime{r.first, r.second} {
		in, err := rt.Observe(ctx)
		if err != nil {
			return nil, err
		}
		sweeps.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case o, open := <-in:
					if !open {
						return
					}
					if r.holder(o.Locator.Claim) != rt {
						continue
					}
					select {
					case out <- o:
					case <-ctx.Done():
						return
					}
				}
			}
		})
	}
	go func() {
		sweeps.Wait()
		close(out)
	}()
	return out, nil
}

func (r *rigRuntime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	return errors.Join(r.first.ReconcileOrphans(ctx, known, grace), r.second.ReconcileOrphans(ctx, known, grace))
}

func (r *rigRuntime) ProvisionsWorkspaces() bool {
	return r.first.ProvisionsWorkspaces() && r.second.ProvisionsWorkspaces()
}

func (r *rigRuntime) ProvisionBound() time.Duration {
	return max(r.first.ProvisionBound(), r.second.ProvisionBound())
}

func (r *rigRuntime) LaunchBound() time.Duration {
	return max(r.first.LaunchBound(), r.second.LaunchBound())
}

func (r *rigRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	return r.holder(k.Claim).PodDrift(ctx, k)
}

func (r *rigRuntime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	return r.holder(k.Claim).PodRepository(ctx, k)
}

func (r *rigRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	return r.holder(k.Claim).ReplacePod(ctx, k, due)
}

func (r *rigRuntime) CleanupTree(ctx context.Context, tree string) error {
	return errors.Join(r.first.CleanupTree(ctx, tree), r.second.CleanupTree(ctx, tree))
}
