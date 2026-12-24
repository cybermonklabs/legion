package actors

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.Freezer = (*Runtime)(nil)

func (l *Launcher) FreezeSupport() (string, bool) {
	roles := l.owner.opts.RoleList(l.row)
	if len(roles) == 0 {
		return "empty template", false
	}
	for _, role := range roles {
		s, _ := l.find(role)
		if s == nil {
			return "no authenticated stream for " + string(role), false
		}
		if !s.hello.Freezes {
			build := s.hello.Build
			if build == "" {
				build = "unreported legacy build"
			}
			return build, false
		}
	}
	return "", true
}

func (l *Launcher) Admission(ctx context.Context, id string, closed bool) (shimwire.LauncherAdmissionResult, error) {
	return l.admission(ctx, shimwire.LauncherAdmission{TransitionID: id, Closed: closed})
}

func (l *Launcher) ReleasePresence(ctx context.Context, id string) error {
	_, err := l.admission(ctx, shimwire.LauncherAdmission{TransitionID: id, Closed: true, ReleasePresence: true})
	return err
}

func (l *Launcher) admission(ctx context.Context, req shimwire.LauncherAdmission) (shimwire.LauncherAdmissionResult, error) {
	result := shimwire.LauncherAdmissionResult{TransitionID: req.TransitionID, Closed: req.Closed}
	var failed error
	roles := l.owner.opts.RoleList(l.row)
	if len(roles) == 0 {
		return result, errors.New("actor's template has no roles to acknowledge admission")
	}
	for _, role := range roles {
		s, err := l.wait(ctx, role)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		frame, err := s.ask(ctx, responseKey(result), req)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		answer := frame.(shimwire.LauncherAdmissionResult)
		if answer.Error != "" {
			failed = errors.Join(failed, fmt.Errorf("%s: %s", role, answer.Error))
			continue
		}
		if answer.Closed != req.Closed {
			failed = errors.Join(failed, fmt.Errorf("%s did not confirm the requested admission state", role))
			continue
		}
		if req.ReleasePresence && !answer.PresenceReleased {
			failed = errors.Join(failed, fmt.Errorf("%s did not confirm release of Envoy presence", role))
			continue
		}
		result.Turn = result.Turn || answer.Turn
		result.Background = result.Background || answer.Background
	}
	result.PresenceReleased = req.ReleasePresence && failed == nil
	return result, failed
}

func (l *Launcher) Freeze(ctx context.Context, id string) error {
	return l.transition(ctx, id, shimwire.LauncherFreeze{TransitionID: id})
}

func (l *Launcher) Thaw(ctx context.Context, id string) error {
	return l.transition(ctx, id, shimwire.LauncherThaw{TransitionID: id})
}

func (l *Launcher) Restart(ctx context.Context, id string) error {
	return l.transition(ctx, id, shimwire.LauncherRestart{TransitionID: id})
}

func (l *Launcher) transition(ctx context.Context, id string, req shimwire.Frame) error {
	key := responseKey(shimwire.LauncherTransitionResult{TransitionID: id, Command: req.FrameType()})
	var failed error
	for _, role := range l.owner.opts.RoleList(l.row) {
		s, err := l.wait(ctx, role)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		if !s.hello.Freezes {
			failed = errors.Join(failed, fmt.Errorf("%s launcher does not support freeze", role))
			continue
		}
		frame, err := s.ask(ctx, key, req)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		if answer := frame.(shimwire.LauncherTransitionResult); answer.Error != "" {
			failed = errors.Join(failed, fmt.Errorf("%s: %s", role, answer.Error))
		}
	}
	return failed
}

func (l *Launcher) Nonce(ctx context.Context, id string, value *string) (string, error) {
	roles := l.owner.opts.RoleList(l.row)
	if len(roles) == 0 {
		return "", errors.New("actor has no launcher role")
	}
	s, err := l.wait(ctx, roles[0])
	if err != nil {
		return "", err
	}
	frame, err := s.ask(ctx, responseKey(shimwire.LauncherNonceResult{ID: id}), shimwire.LauncherNonce{ID: id, Value: value})
	if err != nil {
		return "", err
	}
	answer := frame.(shimwire.LauncherNonceResult)
	if answer.Error != "" {
		return "", errors.New(answer.Error)
	}
	if value != nil && *value != answer.Value {
		return "", errors.New("launcher did not record the requested nonce")
	}
	return answer.Value, nil
}

func (r *Runtime) Freeze(ctx context.Context, loc runtime.Locator) error {
	return r.changeRoleFreeze(ctx, loc, true)
}

func (r *Runtime) Thaw(ctx context.Context, loc runtime.Locator) error {
	return r.changeRoleFreeze(ctx, loc, false)
}

func (r *Runtime) changeRoleFreeze(ctx context.Context, loc runtime.Locator, freeze bool) error {
	key, err := r.resolveOwnerKey(loc.Claim)
	if err != nil {
		return err
	}
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		row, err := r.located(ctx, loc)
		if err != nil {
			return err
		}
		if row.Phase != "" || row.IntendedState != "running" {
			return errors.New("a lifecycle transition already owns this actor")
		}
		l, err := r.Launcher(ctx, row)
		if err != nil {
			return err
		}
		id := "runtime-freeze-" + loc.Incarnation
		if !freeze {
			if err := l.Thaw(ctx, id); err != nil {
				return err
			}
			_, err = l.Admission(ctx, id, false)
			return err
		}
		a, err := l.Admission(ctx, id, true)
		if err != nil || a.Turn || a.Background {
			if err == nil {
				err = errors.New("actor still has running work")
			}
			_, reopenErr := l.Admission(ctx, id, false)
			return errors.Join(err, reopenErr)
		}
		return l.Freeze(ctx, id)
	})
}
