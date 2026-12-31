package sandbox

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.Freezer = (*Runtime)(nil)

const freezeBound = time.Minute

// Freeze stops every process of the place's generation where it stands, through the pod's
// launcher, until Thaw, Stop, the end of the launcher's connection or freezeBound.
func (r *Runtime) Freeze(ctx context.Context, loc runtime.Locator) error {
	if err := r.checkLocator(loc); err != nil {
		return err
	}
	id := "freeze-" + rand.Text()
	return r.freezeRequest(ctx, loc, shimwire.LauncherFreeze{ID: id, Generation: loc.Sandbox.Generation, BoundMs: int(freezeBound.Milliseconds())}, id)
}

// Thaw continues every process of the place's generation a Freeze stopped.
func (r *Runtime) Thaw(ctx context.Context, loc runtime.Locator) error {
	if err := r.checkLocator(loc); err != nil {
		return err
	}
	id := "thaw-" + rand.Text()
	return r.freezeRequest(ctx, loc, shimwire.LauncherThaw{ID: id, Generation: loc.Sandbox.Generation}, id)
}

func (r *Runtime) freezeRequest(ctx context.Context, loc runtime.Locator, frame shimwire.Frame, id string) error {
	if err := r.launchers.Freeze(ctx, loc.Claim, loc.Sandbox.PodUID, frame, id); err != nil {
		return fmt.Errorf("%s of %s generation %d: %w", frame.FrameType(), loc.Claim, loc.Sandbox.Generation, err)
	}
	return nil
}
