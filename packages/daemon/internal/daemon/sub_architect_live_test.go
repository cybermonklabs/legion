//go:build e2e

package daemon

import (
	"context"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type subArchitectRuntime struct {
	*fake.Runtime
	mu       sync.Mutex
	refusals map[claim.Token]*resumeRefusal
}

type resumeRefusal struct {
	err     error
	armed   bool
	refused int
}

var _ runtime.Runtime = (*subArchitectRuntime)(nil)

func (r *subArchitectRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	refusal := r.refusals[spec.Claim]
	if refusal != nil && refusal.armed {
		refusal.refused++
		r.mu.Unlock()
		return runtime.Locator{}, refusal.err
	}
	r.mu.Unlock()
	return r.Runtime.Resume(ctx, prev, spec)
}

func (r *subArchitectRuntime) refuseResumes(token claim.Token, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refusals[token] = &resumeRefusal{err: err, armed: true}
}

func (r *subArchitectRuntime) allowResumes(token claim.Token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refusal := r.refusals[token]; refusal != nil {
		refusal.armed = false
	}
}

func (r *subArchitectRuntime) refused(token claim.Token) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refusal := r.refusals[token]; refusal != nil {
		return refusal.refused
	}
	return 0
}
