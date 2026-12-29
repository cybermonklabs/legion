package supervise

import (
	"bytes"
	"context"
)

type projectReleaseAdmissionKey struct{}

type projectReleaseAdmission struct {
	waiting map[*Machine]chan struct{}
}

type sessionActivityRevision struct {
	writing int
}

// SameSettledActivity reports whether the activity write revision is unchanged and no writer is in flight.
func (v ClaimView) SameSettledActivity(other ClaimView) bool {
	return v.sessionActivity == other.sessionActivity && (v.sessionActivity == nil || v.sessionActivity.writing == 0)
}

// RecordSessionActivity orders an authenticated activity write against release admission.
// The database callback runs outside both machine locks.
func (m *Machine) RecordSessionActivity(ctx context.Context, generation uint64, session string, capability []byte, record func() (bool, error)) (bool, error) {
	m.sessionActivityMu.Lock()
	for {
		done := m.releaseEndActivity
		if done == nil && m.releaseAdmission != nil {
			done = m.releaseAdmission.waiting[m]
		}
		if done == nil {
			break
		}
		m.sessionActivityMu.Unlock()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-done:
		}
		m.sessionActivityMu.Lock()
	}
	if err := ctx.Err(); err != nil {
		m.sessionActivityMu.Unlock()
		return false, err
	}
	current := m.view.Load()
	if m.evicted.Load() || current.Generation != generation || current.Session != session ||
		current.Locator == nil || current.Over || !bytes.Equal(current.CapabilityHash, capability) {
		m.sessionActivityMu.Unlock()
		return false, nil
	}
	next := &sessionActivityRevision{writing: 1}
	if previous := m.sessionActivity.Load(); previous != nil {
		next.writing += previous.writing
	}
	m.sessionActivity.Store(next)
	m.sessionActivityMu.Unlock()
	defer func() {
		m.sessionActivityMu.Lock()
		m.sessionActivity.Store(&sessionActivityRevision{writing: m.sessionActivity.Load().writing - 1})
		m.sessionActivityMu.Unlock()
	}()
	return record()
}

// AdmitProjectRelease checks distinct, token-ordered machines together and reserves their quiet state.
// The check must read only in-memory state. The returned context belongs to the admitted end.
func AdmitProjectRelease(ctx context.Context, machines []*Machine, quiet func([]ClaimView) bool) (context.Context, func(), bool) {
	var locked []*Machine
	defer func() {
		for _, m := range locked {
			m.sessionActivityMu.Unlock()
			m.mu.Unlock()
		}
	}()
	views := make([]ClaimView, 0, len(machines))
	for _, m := range machines {
		if ctx.Err() != nil || !m.mu.TryLock() {
			return ctx, nil, false
		}
		if !m.sessionActivityMu.TryLock() {
			m.mu.Unlock()
			return ctx, nil, false
		}
		locked = append(locked, m)
		if m.evicted.Load() || m.rereadOwed != "" || m.refusal != nil || m.releaseAdmission != nil || m.releaseEndActivity != nil {
			return ctx, nil, false
		}
		views = append(views, ClaimView{Claim: m.current(), Stopping: m.stopping, sessionActivity: m.sessionActivity.Load()})
	}
	if !quiet(views) || ctx.Err() != nil {
		return ctx, nil, false
	}
	admission := &projectReleaseAdmission{waiting: make(map[*Machine]chan struct{}, len(machines))}
	for _, m := range machines {
		admission.waiting[m] = make(chan struct{})
		m.releaseAdmission = admission
	}
	return context.WithValue(ctx, projectReleaseAdmissionKey{}, admission), func() {
		for _, m := range machines {
			select {
			case <-admission.waiting[m]:
				continue
			default:
			}
			m.mu.Lock()
			if m.releaseAdmission == admission {
				m.clearReleaseAdmission(false)
			}
			m.mu.Unlock()
		}
	}, true
}

func (m *Machine) waitForReleaseAdmission(ctx context.Context, ev Event) (chan struct{}, error) {
	req, ends := ev.(RequestEnd)
	for m.releaseAdmission != nil || m.releaseEndActivity != nil {
		done := m.releaseEndActivity
		if admission := m.releaseAdmission; admission != nil {
			if ends && req.ProjectRelease && ctx.Value(projectReleaseAdmissionKey{}) == admission {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return m.clearReleaseAdmission(true), nil
			}
			done = admission.waiting[m]
		}
		m.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if ends && req.ProjectRelease && req.ProjectTarget != nil && req.ProjectTarget.Matches(m.claim) && ctx.Err() == nil {
		return m.clearReleaseAdmission(true), nil
	}
	return nil, nil
}

func (m *Machine) clearReleaseAdmission(ending bool) chan struct{} {
	m.sessionActivityMu.Lock()
	defer m.sessionActivityMu.Unlock()
	if ending {
		m.releaseEndActivity = make(chan struct{})
	}
	if m.releaseAdmission != nil {
		close(m.releaseAdmission.waiting[m])
		m.releaseAdmission = nil
	}
	return m.releaseEndActivity
}

func (m *Machine) finishReleaseEndActivity(done chan struct{}) {
	if done == nil {
		return
	}
	m.sessionActivityMu.Lock()
	defer m.sessionActivityMu.Unlock()
	close(done)
	m.releaseEndActivity = nil
}
