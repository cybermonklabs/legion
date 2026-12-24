package launcher

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// actorStopGate is shared by every role and process starter of one actor.
// Starters hold the read lock until spawning finishes, not for the lifetime
// of the child. The old activation stays fenced even if stopping times out.
type actorStopGate struct {
	mu     sync.RWMutex
	fenced string
}

func (g *actorStopGate) start(activation string) (func(), bool) {
	g.mu.RLock()
	if activation == "" || activation == g.fenced {
		g.mu.RUnlock()
		return nil, false
	}
	return g.mu.RUnlock, true
}

func (g *actorStopGate) end(ctx context.Context, activation string, cmd shimwire.LauncherEndChildren, stop func(context.Context) error) shimwire.LauncherChildrenEnded {
	result := shimwire.LauncherChildrenEnded{ID: cmd.ID, ActivationUID: cmd.ActivationUID}
	if cmd.ID == "" || activation == "" || cmd.ActivationUID != activation {
		result.Error = "end-children request does not match this activation"
		return result
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fenced = activation
	if err := stop(ctx); err != nil {
		result.Error = err.Error()
	}
	return result
}

func (g *pidGuard) spawnActorProcess(spawn func() error) error {
	if g == nil || g.actorActivation == nil {
		return spawn()
	}
	activation, err := g.actorActivation()
	if err != nil {
		return err
	}
	release, ok := g.actorStop.start(activation)
	if !ok {
		return errors.New("actor activation is not allowed to start children")
	}
	defer release()
	current, err := g.actorActivation()
	if err != nil {
		return err
	}
	if current != activation {
		return errors.New("actor activation changed before process start")
	}
	return spawn()
}

func (g *pidGuard) endActorChildren(ctx context.Context, cmd shimwire.LauncherEndChildren) shimwire.LauncherChildrenEnded {
	activation, err := g.actorActivation()
	if err != nil {
		return shimwire.LauncherChildrenEnded{ID: cmd.ID, ActivationUID: cmd.ActivationUID, Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return g.actorStop.end(ctx, activation, cmd, func(ctx context.Context) error {
		current, err := g.actorActivation()
		if err != nil {
			return err
		}
		if current != activation {
			return errors.New("actor activation changed before stopping children")
		}
		if err := stopActorChildren(ctx); err != nil {
			return err
		}
		current, err = g.actorActivation()
		if err != nil {
			return err
		}
		if current != activation {
			return errors.New("actor activation changed before stop was confirmed")
		}
		return nil
	})
}
