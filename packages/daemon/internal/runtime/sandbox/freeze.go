package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.Freezer = (*Runtime)(nil)

const freezeBound = time.Minute

var errLauncherFreezes = errors.New("the launcher does not say in its hello that it takes a freeze")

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
	session := r.launchers.forPod(loc.Claim, loc.Sandbox.PodUID)
	if session == nil {
		return fmt.Errorf("%s of %s: no launcher of pod %s is connected", frame.FrameType(), loc.Claim, loc.Sandbox.PodUID)
	}
	session.mu.Lock()
	freezes := session.freezes
	session.mu.Unlock()
	if !freezes {
		return fmt.Errorf("%s of %s: launcher %s: %w", frame.FrameType(), loc.Claim, session.id, errLauncherFreezes)
	}
	answer, _, err := r.launchers.requestSession(ctx, session, frame, id)
	if err != nil {
		return fmt.Errorf("%s of %s: %w", frame.FrameType(), loc.Claim, err)
	}
	result, ok := answer.(shimwire.LauncherFreezeResult)
	switch {
	case !ok:
		return fmt.Errorf("%s of %s: answered by a %s frame", frame.FrameType(), loc.Claim, answer.FrameType())
	case !result.OK:
		return fmt.Errorf("%s of %s generation %d: %s", frame.FrameType(), loc.Claim, loc.Sandbox.Generation, result.Error)
	}
	return nil
}
