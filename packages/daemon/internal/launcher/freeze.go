package launcher

import (
	"context"
	"encoding/json"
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
	root   string
	drains atomic.Uint64
	mu     sync.Mutex
	nonce  string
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
	writer   *json.Encoder
	replies  chan shimwire.WorkerAdmissionResult
	closing  chan struct{}
	ended    chan struct{}
	stop     sync.Once
	readErr  error // Read after ended closes.
	sequence uint64
}

func newAdmissionLink(conn net.Conn) *admissionLink {
	a := &admissionLink{Conn: conn, writer: json.NewEncoder(conn), replies: make(chan shimwire.WorkerAdmissionResult),
		closing: make(chan struct{}), ended: make(chan struct{})}
	go a.read()
	return a
}

func (a *admissionLink) read() {
	defer close(a.ended)
	reader := shimwire.NewReader(a.Conn)
	for {
		line, err := reader.ReadLine()
		var reply shimwire.WorkerAdmissionResult
		if err == nil {
			err = json.Unmarshal(line, &reply)
		}
		if err != nil {
			a.readErr = err
			return
		}
		select {
		case a.replies <- reply:
		case <-a.closing:
			a.readErr = net.ErrClosed
			return
		}
	}
}

func (a *admissionLink) Close() error {
	a.stop.Do(func() { close(a.closing) })
	return a.Conn.Close()
}

func (a *admissionLink) exchange(ctx context.Context, cmd shimwire.LauncherAdmission) (shimwire.WorkerAdmissionResult, error) {
	if err := ctx.Err(); err != nil {
		return shimwire.WorkerAdmissionResult{}, err
	}
	a.sequence++
	deadline, _ := ctx.Deadline()
	if err := a.SetWriteDeadline(deadline); err != nil {
		return shimwire.WorkerAdmissionResult{}, err
	}
	if err := a.writer.Encode(shimwire.WorkerAdmission{Sequence: a.sequence, Request: cmd}); err != nil {
		// A partial frame cannot be retried on this socket.
		_ = a.Close()
		return shimwire.WorkerAdmissionResult{}, err
	}
	for {
		select {
		case <-ctx.Done():
			return shimwire.WorkerAdmissionResult{}, ctx.Err()
		case <-a.ended:
			return shimwire.WorkerAdmissionResult{}, a.readErr
		case reply := <-a.replies:
			if reply.Sequence < a.sequence {
				continue // A reply to a timed-out request may still arrive.
			}
			if reply.Sequence != a.sequence || reply.Result.TransitionID != cmd.TransitionID ||
				(reply.Result.Error == "" && reply.Result.Closed != cmd.Closed) {
				return shimwire.WorkerAdmissionResult{}, errors.New("admission reply does not match the request")
			}
			return reply, nil
		}
	}
}

func (m *manager) setAdmission(parent context.Context, cmd shimwire.LauncherAdmission) shimwire.LauncherAdmissionResult {
	result := shimwire.LauncherAdmissionResult{TransitionID: cmd.TransitionID, Closed: cmd.Closed}
	m.mu.Lock()
	if cmd.TransitionID == "" || (cmd.ReleasePresence && !cmd.Closed) || (m.transitionID != "" && m.transitionID != cmd.TransitionID) {
		m.mu.Unlock()
		result.Error = "admission transition does not match"
		return result
	}
	if m.freezerErr != nil {
		result.Error = m.freezerErr.Error()
		m.mu.Unlock()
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
	// A role that never started has no presence to release.
	result.PresenceReleased = active == nil && cmd.ReleasePresence
	if active != nil {
		ctx, cancel := context.WithTimeout(parent, actorCommandBudget)
		defer cancel()
		reply, err := active.admission.exchange(ctx, cmd)
		if err != nil {
			result.Error = err.Error()
		} else {
			result = reply.Result
			if result.Error == "" && cmd.Closed && reply.IdleProcs != nil {
				var background bool
				background, err = active.group.sample(time.Now(), reply.IdleProcs)
				result.Background = result.Background || background
				if err != nil {
					result.Error = err.Error()
				}
			}
		}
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
	if id != "" && command == shimwire.TypeLauncherThaw && current == "" && !requested {
		m.mu.Unlock()
		return nil // Abort after a partial admission close.
	}
	if id == "" || (id != current && !(command == shimwire.TypeLauncherRestart && current == "" && active == nil)) {
		m.mu.Unlock()
		return errors.New("freeze transition does not match")
	}
	stale := m.staleGroup
	if stale != nil && command != shimwire.TypeLauncherRestart {
		err := m.freezerErr
		m.mu.Unlock()
		return err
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
			if active.actorCredential != nil {
				if err := active.actorCredential.refresh(ctx); err != nil {
					return fmt.Errorf("refresh frozen role %s: %w", m.role, err)
				}
			} else {
				refresh := m.cfg.RefreshActorRole
				if refresh == nil {
					return errors.New("actor role credential refresh is not configured")
				}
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
		} else if stale != nil {
			if err := stale.kill(); err != nil {
				return err
			}
			if err := stale.waitEvent(ctx, "populated", "0"); err != nil {
				return err
			}
			if err := stale.remove(); err != nil {
				m.logf("launcher: remove the cgroup of role %s: %v", m.role, err)
			}
		}
		m.mu.Lock()
		m.staleGroup, m.freezerErr = nil, nil
		m.transitionID, m.admissionClosed, m.frozen, m.freezeRequested = "", false, false, false
		m.mu.Unlock()
	}
	return nil
}
