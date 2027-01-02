package supervise

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type executionScopeStore interface {
	ReadExecutionScope(context.Context, claim.Token, uint64) (runtime.ExecutionScope, bool, error)
	RequestExecutionScopeStop(context.Context, runtime.ExecutionScope) error
	ResolveExecutionScope(context.Context, runtime.ExecutionScopeEnd) error
	UnresolvedClaimScopes(context.Context, claim.Token) ([]runtime.ExecutionScope, error)
}

func (m *Machine) scopeStore() executionScopeStore {
	if m.deps.ExecutionScopes != nil {
		return m.deps.ExecutionScopes
	}
	store, _ := m.deps.Store.(executionScopeStore)
	return store
}

func (m *Machine) recordedExecutionScope(loc *runtime.Locator) runtime.ExecutionScope {
	c := &m.claim
	generation := c.Generation
	if loc.Sandbox != nil {
		generation = loc.Sandbox.Generation
	} else if loc.Tmux != nil && loc.Tmux.Generation != 0 {
		generation = loc.Tmux.Generation
	} else if m.previous != nil && loc.Incarnation == m.previous.Incarnation && m.previousGeneration != 0 {
		generation = m.previousGeneration
	}
	return runtime.ExecutionScope{
		Claim: c.Token, Generation: generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree, Locator: loc,
	}
}

func (m *Machine) readScopeEnd(ctx context.Context, scope runtime.ExecutionScope) (runtime.ExecutionScopeEndKind, error) {
	if scope.Locator == nil {
		return "", nil
	}
	if reader, ok := m.deps.Runtime.(runtime.ExecutionScopeEndReader); ok {
		return reader.ExecutionScopeEnd(ctx, *scope.Locator, scope.Generation)
	}
	reader, ok := m.deps.Runtime.(runtime.TaskScopeEndReader)
	if !ok {
		return "", nil
	}
	ended, err := reader.TaskScopeEnd(ctx, *scope.Locator, scope.Generation)
	if err != nil || !ended {
		return "", err
	}
	return runtime.ScopeEnded, nil
}

func (m *Machine) storeScopeEnd(ctx context.Context, st executionScopeStore, scope runtime.ExecutionScope, kind runtime.ExecutionScopeEndKind) error {
	return st.ResolveExecutionScope(ctx, scope.End(kind, m.deps.Clock.Now()))
}

func (m *Machine) settleAvailableScopeEnd(ctx context.Context, st executionScopeStore, scope runtime.ExecutionScope) (bool, error) {
	kind, err := m.readScopeEnd(ctx, scope)
	if err != nil || kind == "" {
		return false, err
	}
	err = m.storeScopeEnd(ctx, st, scope, kind)
	return err == nil, err
}

func (m *Machine) stopExactScope(ctx context.Context, st executionScopeStore, action processStop) error {
	if action.loc == nil {
		scopes, err := st.UnresolvedClaimScopes(ctx, m.claim.Token)
		if err != nil {
			return err
		}
		if len(scopes) != 0 {
			return unconfirmedScopeStop(scopes[0])
		}
		return m.deps.Runtime.Release(ctx, runtime.Known{Claim: m.claim.Token})
	}
	scope := m.stopScope(action)
	if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
		return err
	}
	m.claim.UnresolvedExecutionScopes, m.claim.ExecutionStopOwed = true, true
	stored, found, err := st.ReadExecutionScope(ctx, scope.Claim, scope.Generation)
	if err != nil {
		return err
	}
	if !found || stored.Locator == nil || stored.Locator.Incarnation != action.loc.Incarnation {
		return unconfirmedScopeStop(scope)
	}
	if stored.EndedAt.IsZero() {
		kind, err := m.readScopeEnd(ctx, stored)
		if err != nil {
			return err
		}
		if kind == "" {
			kind, err = m.askExactScopeStop(ctx, stored)
			if err != nil {
				return err
			}
			if kind == "" {
				return unconfirmedScopeStop(stored)
			}
		}
		if err := m.storeScopeEnd(ctx, st, stored, kind); err != nil {
			return err
		}
		stored.EndKind = kind
	}
	scopes, err := st.UnresolvedClaimScopes(ctx, stored.Claim)
	if err != nil {
		return err
	}
	m.claim.UnresolvedExecutionScopes, m.claim.ExecutionStopOwed = len(scopes) != 0, false
	for _, scope := range scopes {
		if !scope.StopRequestedAt.IsZero() {
			m.claim.ExecutionStopOwed = true
			break
		}
	}
	if action.release {
		for _, scope := range scopes {
			if scope.StopRequestedAt.IsZero() {
				if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
					return err
				}
			}
		}
		if len(scopes) != 0 {
			m.claim.ExecutionStopOwed = true
			m.armInfrastructureStop()
			return unconfirmedScopeStop(scopes[0])
		}
		if stored.EndKind != runtime.ScopePodLost {
			return m.deps.Runtime.Release(ctx, runtime.Known{Claim: stored.Claim, Locator: stored.Locator, Generation: stored.Generation})
		}
	}
	return nil
}

func (m *Machine) stopScope(action processStop) runtime.ExecutionScope {
	if action.scope != nil {
		return *action.scope
	}
	scope := m.recordedExecutionScope(action.loc)
	if action.generation != 0 {
		scope.Generation = action.generation
	}
	return scope
}

func (m *Machine) stopAction(ctx context.Context, action processStop) error {
	err := m.makeStop(ctx, action)
	if err == nil {
		return nil
	}
	if action.loc == nil || m.scopeStore() == nil {
		return m.stopInfrastructureFailure(ctx, err)
	}
	m.stopUnconfirmed = true
	return m.recordStopFailure(ctx, err, &infrastructureStop{
		Locator: *action.loc, Generation: m.stopScope(action).Generation,
		Release: action.release, Session: action.session, SessionFile: action.sessionFile,
	}, true)
}

func (m *Machine) askExactScopeStop(ctx context.Context, scope runtime.ExecutionScope) (runtime.ExecutionScopeEndKind, error) {
	if stopper, ok := m.deps.Runtime.(runtime.TaskScopeStopper); ok {
		if err := stopper.StopTaskScope(ctx, *scope.Locator, scope.Generation); err != nil {
			return "", err
		}
		if scope.Locator.Tmux != nil {
			return runtime.ScopeLocalEnded, nil
		}
		kind, err := m.readScopeEnd(ctx, scope)
		if err == nil && kind != "" {
			return kind, nil
		}
		return runtime.ScopeEnded, nil
	}
	if err := m.deps.Runtime.Stop(ctx, *scope.Locator); err != nil {
		return "", err
	}
	return m.readScopeEnd(ctx, scope)
}

func unconfirmedScopeStop(scope runtime.ExecutionScope) error {
	return &fault.Error{Boundary: fault.WorkerRuntimeBoundary, Op: fault.StopWorker, Class: fault.Transient,
		Code: "ScopeEndUnconfirmed", Err: fmt.Errorf("the runtime has not proved the end of claim %s generation %d", scope.Claim, scope.Generation)}
}

func (m *Machine) scopeAllowsStart(ctx context.Context, reserved bool) error {
	st := m.scopeStore()
	if st == nil {
		return nil
	}
	scopes, err := st.UnresolvedClaimScopes(ctx, m.claim.Token)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		if reserved && scope.Generation == m.claim.Generation && scope.Locator == nil && scope.StopRequestedAt.IsZero() {
			continue
		}
		settled, err := m.settleAvailableScopeEnd(ctx, st, scope)
		if err != nil {
			return err
		}
		if !settled {
			if !scope.StopRequestedAt.IsZero() {
				m.claim.ExecutionStopOwed = true
			}
			m.armInfrastructureStop()
			return ErrLaunchWaits
		}
	}
	return nil
}

func (m *Machine) settleObservedExecutionScope(ctx context.Context, observed runtime.Observation) error {
	st := m.scopeStore()
	if st == nil || observed.Displaced || observed.Kind != runtime.Gone && observed.Kind != runtime.NotRecordedProcess {
		return nil
	}
	scopes, err := st.UnresolvedClaimScopes(ctx, m.claim.Token)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		if scope.Locator == nil || !observesProcess(*scope.Locator, observed) {
			continue
		}
		settled, err := m.settleAvailableScopeEnd(ctx, st, scope)
		if err != nil {
			return err
		}
		if !settled {
			continue
		}
		if failure := m.claim.InfrastructureFailure; failure != nil && failure.PendingStop != nil &&
			failure.PendingStop.Release && failure.PendingStop.Locator.Incarnation == scope.Locator.Incarnation {
			m.armInfrastructureStop()
			return nil
		}
		return m.settleInfrastructureStop(ctx, *scope.Locator)
	}
	return nil
}

func (m *Machine) retryStoredExecutionStops(ctx context.Context, st executionScopeStore) error {
	failure := m.claim.InfrastructureFailure
	if failure != nil && failure.Stage == fault.StopWorker && failure.Class == fault.Permanent.String() {
		return nil
	}
	scopes, err := st.UnresolvedClaimScopes(ctx, m.claim.Token)
	if err != nil {
		m.armInfrastructureStop()
		return err
	}
	for _, scope := range scopes {
		if scope.Locator == nil || scope.StopRequestedAt.IsZero() {
			continue
		}
		action := processStop{loc: scope.Locator, scope: &scope}
		if failure != nil && failure.PendingStop != nil && !failure.PendingStop.Release &&
			failure.PendingStop.Locator.Incarnation == scope.Locator.Incarnation {
			action.session, action.sessionFile = failure.PendingStop.Session, failure.PendingStop.SessionFile
		}
		if err := m.stopAction(ctx, action); err != nil {
			return err
		}
		if failure == nil || failure.PendingStop == nil || !failure.PendingStop.Release {
			if err := m.settleInfrastructureStop(ctx, *scope.Locator); err != nil {
				return err
			}
		}
	}
	if failure = m.claim.InfrastructureFailure; failure != nil && failure.PendingStop != nil {
		stop := failure.PendingStop
		if stop.Locator.Validate() != nil {
			return nil
		}
		action := processStop{loc: &stop.Locator, generation: stop.Generation, release: stop.Release,
			session: stop.Session, sessionFile: stop.SessionFile}
		if err := m.stopAction(ctx, action); err != nil {
			return err
		}
		return m.settleInfrastructureStop(ctx, stop.Locator)
	}
	return nil
}
