package admit

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// PassView is what one admission pass tells the pass observer (UsePassObserver) once its fact
// commits: the kind of the fact whose pass it is.
type PassView struct {
	// Kind is the kind of the fact whose pass this is: an event, a tick or a signal's deadline
	// (signals.PassKind).
	Kind signals.PassKind
}

// UsePassObserver registers observe, which is handed the view of each admission pass once the
// fact the pass ran in has committed (store.OnCommit), so a pass whose fact rolls back is never
// seen. It is a test seam, as UseClock is: the tests of admission by signals count the passes
// that commit and read the kind of each through it. The daemon registers none, and an admission
// with no observer gathers no view. It is a setter rather than a parameter of New for the reason
// UseExperiments is.
func (a *Admission) UsePassObserver(observe func(PassView)) {
	a.observer = observe
}

// observePass hands the observer the view of a pass of kind once the fact it ran in commits. An
// admission with no observer gathers nothing.
func (a *Admission) observePass(ctx context.Context, kind signals.PassKind) {
	if a.observer == nil {
		return
	}
	view, observe := PassView{Kind: kind}, a.observer
	store.OnCommit(ctx, func() { observe(view) })
}
