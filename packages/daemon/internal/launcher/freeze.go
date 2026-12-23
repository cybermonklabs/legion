package launcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const actorCommandBudget = 10 * time.Second

// ActorRefresh runs while the role is still frozen. Its error leaves the role
// frozen so the owner can restart it rather than let stale credentials run.
type ActorRefresh func(ctx context.Context, role string, generation uint64) error

type actorControl struct {
	root  string
	drain atomic.Bool
	mu    sync.Mutex
	nonce string
}

func (a *actorControl) nonceCommand(cmd shimwire.LauncherNonce) shimwire.LauncherNonceResult {
	result := shimwire.LauncherNonceResult{ID: cmd.ID}
	if cmd.ID == "" || (cmd.Value != nil && *cmd.Value == "") {
		result.Error = "nonce request needs an id and a nonempty value if writing"
		return result
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cmd.Value != nil {
		a.nonce = *cmd.Value
	}
	result.Value = a.nonce
	return result
}

func (m *manager) actorCommand(ctx context.Context, frame shimwire.Frame) shimwire.Frame {
	switch command := frame.(type) {
	case shimwire.LauncherAdmission:
		return m.setAdmission(ctx, command)
	case shimwire.LauncherFreeze:
		return m.freezeCommand(ctx, command.FrameType(), command.TransitionID)
	case shimwire.LauncherThaw:
		return m.freezeCommand(ctx, command.FrameType(), command.TransitionID)
	case shimwire.LauncherRestart:
		return m.freezeCommand(ctx, command.FrameType(), command.TransitionID)
	case shimwire.LauncherNonce:
		return m.actor.nonceCommand(command)
	default:
		return nil
	}
}

type admissionLink struct {
	net.Conn
	reader   *shimwire.Reader
	writer   *shimwire.Writer
	sequence uint64
}

func (a *admissionLink) exchange(ctx context.Context, cmd shimwire.LauncherAdmission) (shimwire.LauncherAdmissionResult, error) {
	a.sequence++
	cmd.Sequence = a.sequence
	deadline, _ := ctx.Deadline()
	if err := a.SetDeadline(deadline); err != nil {
		return shimwire.LauncherAdmissionResult{}, err
	}
	if err := a.writer.WriteFrame(cmd); err != nil {
		return shimwire.LauncherAdmissionResult{}, err
	}
	for {
		frame, err := readFrame(a.reader)
		if err != nil {
			return shimwire.LauncherAdmissionResult{}, err
		}
		result, ok := frame.(shimwire.LauncherAdmissionResult)
		if !ok {
			return result, fmt.Errorf("unexpected admission reply %T", frame)
		}
		if result.Sequence != cmd.Sequence {
			continue // A reply to a timed-out request may still arrive.
		}
		if result.TransitionID != cmd.TransitionID || (result.Error == "" && result.Closed != cmd.Closed) {
			return result, errors.New("admission reply does not match the request")
		}
		result.Sequence = 0
		return result, nil
	}
}

func (m *manager) setAdmission(parent context.Context, cmd shimwire.LauncherAdmission) shimwire.LauncherAdmissionResult {
	result := shimwire.LauncherAdmissionResult{TransitionID: cmd.TransitionID, Closed: cmd.Closed}
	m.mu.Lock()
	if cmd.TransitionID == "" || (m.transitionID != "" && m.transitionID != cmd.TransitionID) {
		m.mu.Unlock()
		result.Error = "admission transition does not match"
		return result
	}
	if m.freezeRequested {
		m.mu.Unlock()
		result.Error = "role must thaw or restart before changing admission"
		return result
	}
	if cmd.Closed {
		m.transitionID = cmd.TransitionID
		m.admissionClosed = false
	}
	active := m.child
	m.mu.Unlock()
	if active != nil {
		ctx, cancel := context.WithTimeout(parent, actorCommandBudget)
		defer cancel()
		var err error
		result, err = active.admission.exchange(ctx, cmd)
		if err != nil {
			result = shimwire.LauncherAdmissionResult{TransitionID: cmd.TransitionID, Closed: cmd.Closed, Error: err.Error()}
		}
		if result.Error == "" && cmd.Closed && result.IdleProcs != nil {
			result.Background, err = active.group.sample(time.Now(), result.IdleProcs)
			if err != nil {
				result.Error = err.Error()
			}
		}
		result.IdleProcs = nil
	}
	if result.Error == "" {
		m.mu.Lock()
		m.admissionClosed = cmd.Closed
		if !cmd.Closed {
			m.transitionID = ""
		}
		m.mu.Unlock()
	}
	return result
}

func (m *manager) freezeCommand(parent context.Context, command, id string) shimwire.LauncherTransitionResult {
	result := shimwire.LauncherTransitionResult{TransitionID: id, Command: command}
	ctx, cancel := context.WithTimeout(parent, actorCommandBudget)
	defer cancel()
	if err := m.changeFreeze(ctx, command, id); err != nil {
		result.Error = err.Error()
	}
	_ = m.state()
	return result
}

func (m *manager) changeFreeze(ctx context.Context, command, id string) error {
	m.mu.Lock()
	active, current, closed, requested := m.child, m.transitionID, m.admissionClosed, m.freezeRequested
	if id == "" || (id != current && !(command == shimwire.TypeLauncherRestart && current == "" && active == nil)) {
		m.mu.Unlock()
		return errors.New("freeze transition does not match")
	}
	if command == shimwire.TypeLauncherFreeze {
		if !closed {
			m.mu.Unlock()
			return errors.New("turn admission has not closed")
		}
		m.freezeRequested = true
	}
	m.mu.Unlock()

	switch command {
	case shimwire.TypeLauncherFreeze:
		if active != nil {
			if err := active.group.setFrozen(ctx, true); err != nil {
				return err
			}
		}
		m.mu.Lock()
		m.frozen = true
		m.mu.Unlock()
	case shimwire.TypeLauncherThaw:
		if requested && active != nil {
			if refresh := m.cfg.RefreshActorRole; refresh != nil {
				if err := refresh(ctx, m.role, active.generation); err != nil {
					return fmt.Errorf("refresh frozen role %s: %w", m.role, err)
				}
			}
			if err := active.group.setFrozen(ctx, false); err != nil {
				return err
			}
		}
		m.mu.Lock()
		m.frozen, m.freezeRequested = false, false
		m.mu.Unlock()
	case shimwire.TypeLauncherRestart:
		if active != nil {
			if err := active.group.kill(); err != nil {
				return err
			}
			select {
			case <-active.done:
				if active.freezerErr != nil {
					return active.freezerErr
				}
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		m.mu.Lock()
		m.transitionID, m.admissionClosed, m.frozen, m.freezeRequested = "", false, false, false
		m.mu.Unlock()
	}
	return nil
}
