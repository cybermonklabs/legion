// Package controllerdeliverytest holds an in-memory controller delivery authority for tests that
// need the reservation authority's answers but not the Dispatch database that holds them in
// production. The contract test in internal/dispatch/store pins each answer to
// store.ControllerDeliveryGate.
package controllerdeliverytest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrUninitialized is store.ErrControllerDeliveryUninitialized: no snapshot of controller claims is installed.
var ErrUninitialized = errors.New("controller delivery projection is not initialized")

// ErrPending is store.ErrControllerDeliveryPending: an unfinished claim change names the recipient.
var ErrPending = errors.New("controller claim change is pending for the recipient")

// ErrMember is store.ErrControllerDeliveryMember: the recipient holds a controller role.
var ErrMember = errors.New("recipient holds a controller role")

// ErrStale is store.ErrControllerDeliveryStale: the recipient's epoch is no longer the one supplied.
var ErrStale = errors.New("controller delivery epoch changed")

// ErrPermit is store.ErrControllerDeliveryPermit: the permit is invalid or does not match its binding.
var ErrPermit = errors.New("controller delivery permit is invalid or does not match the reservation")

// ErrClaimConflict is store.ErrControllerClaimConflict: the claim change disagrees with the recorded claim.
var ErrClaimConflict = errors.New("controller claim change conflicts with the stored state")

// ErrClaimCompleted is store.ErrControllerClaimCompleted: the claim change already has an outcome.
var ErrClaimCompleted = errors.New("controller claim change is already complete")

// ErrClaimReservations is store.ErrControllerClaimReservations: a permit of the change's holders is unresolved.
var ErrClaimReservations = errors.New("controller claim change has unresolved delivery reservations")

type reservation struct {
	sequence uint64
	session  string
	epoch    uint64
	result   bus.DeliveryPermitResult
}

type claimChange struct {
	change   listenerwire.ControllerClaimChange
	observed *string
}

// Authority answers as store.ControllerDeliveryGate does, from memory: the recipient's epoch,
// membership and pending claim change, the reservation of routine delivery permits, and the
// claim changes that move memberships. It is safe for concurrent use.
type Authority struct {
	mu           sync.Mutex
	initialized  bool
	epochs       map[string]uint64
	members      map[string]string
	reservations map[string]reservation
	changes      map[string]*claimChange
	custody      *bus.ControllerHistoricalMailAnswer
	custodyAsks  []bus.ControllerHistoricalMailRequest
}

// New returns an authority with no installed snapshot: like a new gate, it refuses every
// request with ErrUninitialized until Initialize.
func New() *Authority {
	return &Authority{
		epochs:       make(map[string]uint64),
		members:      make(map[string]string),
		reservations: make(map[string]reservation),
		changes:      make(map[string]*claimChange),
	}
}

// Initialize installs holders, a map of role to holder session, once. A holder of "" leaves
// the role vacant. A later call keeps the installed snapshot.
func (a *Authority) Initialize(ctx context.Context, holders map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.initialized {
		return nil
	}
	members := make(map[string]string, len(holders))
	for role, holder := range holders {
		if role == "" {
			return ErrClaimConflict
		}
		if holder != "" {
			members[role] = holder
		}
	}
	a.members = members
	a.initialized = true
	return nil
}

func (a *Authority) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !a.initialized {
		return ErrUninitialized
	}
	return nil
}

func (a *Authority) state(sessionID string) listenerwire.ControllerDeliveryState {
	state := listenerwire.ControllerDeliveryState{Epoch: 1}
	if epoch, ok := a.epochs[sessionID]; ok {
		state.Epoch = epoch
	}
	for _, holder := range a.members {
		if holder == sessionID {
			state.Controller = true
		}
	}
	for _, stored := range a.changes {
		if stored.observed == nil && (stored.change.OldHolder == sessionID || stored.change.NewHolder == sessionID) {
			state.Pending = true
		}
	}
	return state
}

// State reads the recipient's epoch, membership and pending claim change. The epoch of a
// session no claim change has touched is 1.
func (a *Authority) State(ctx context.Context, sessionID string) (listenerwire.ControllerDeliveryState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ready(ctx); err != nil {
		return listenerwire.ControllerDeliveryState{}, err
	}
	return a.state(sessionID), nil
}

// AdvanceEpoch raises the recipient's epoch by one, as the Dispatch store's epoch statement does: a
// session with no stored epoch (epoch 1) goes to 2.
func (a *Authority) AdvanceEpoch(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if epoch, ok := a.epochs[sessionID]; ok {
		a.epochs[sessionID] = epoch + 1
	} else {
		a.epochs[sessionID] = 2
	}
}

// SetEpoch sets the recipient's epoch, as a write of the recipient's row in the Dispatch store's
// controller_delivery_epochs table does.
func (a *Authority) SetEpoch(sessionID string, epoch uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.epochs[sessionID] = epoch
}

func permitValid(permit bus.DeliveryPermit) bool {
	return permit.Sequence != 0 && bus.ConcreteSubject(permit.ID) && !strings.ContainsRune(permit.ID, '.')
}

// Reserve binds permit to the recipient at epoch. It refuses a recipient named by a pending
// claim change (ErrPending), then an epoch that is not the recipient's (ErrStale), then a
// controller (ErrMember). Only the original, unresolved binding of a permit ID can be reserved again.
func (a *Authority) Reserve(ctx context.Context, sessionID string, epoch uint64, permit bus.DeliveryPermit) error {
	if sessionID == "" || !permitValid(permit) {
		return ErrPermit
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ready(ctx); err != nil {
		return err
	}
	state := a.state(sessionID)
	switch {
	case state.Pending:
		return ErrPending
	case state.Epoch != epoch:
		return ErrStale
	case state.Controller:
		return ErrMember
	}
	prior, bound := a.reservations[permit.ID]
	if !bound {
		a.reservations[permit.ID] = reservation{sequence: permit.Sequence, session: sessionID, epoch: epoch}
		return nil
	}
	if prior.sequence != permit.Sequence || prior.session != sessionID || prior.epoch != epoch || prior.result != "" {
		return ErrPermit
	}
	return nil
}

// FinishReservation records the broker's terminal result for the permit's binding. The same
// result can be recorded again; a different one is refused.
func (a *Authority) FinishReservation(ctx context.Context, permit bus.DeliveryPermit, result bus.DeliveryPermitResult) error {
	if !permitValid(permit) || (result != bus.DeliveryPermitCommitted && result != bus.DeliveryPermitCanceled) {
		return ErrPermit
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ready(ctx); err != nil {
		return err
	}
	prior, bound := a.reservations[permit.ID]
	if !bound || prior.sequence != permit.Sequence {
		return ErrPermit
	}
	if prior.result != "" {
		if prior.result != result {
			return ErrPermit
		}
		return nil
	}
	prior.result = result
	a.reservations[permit.ID] = prior
	return nil
}

func claimHolders(change listenerwire.ControllerClaimChange) []string {
	var holders []string
	if change.OldHolder != "" {
		holders = append(holders, change.OldHolder)
	}
	if change.NewHolder != "" && change.NewHolder != change.OldHolder {
		holders = append(holders, change.NewHolder)
	}
	return holders
}

func sameClaimChange(a, b listenerwire.ControllerClaimChange) bool {
	return a.ID == b.ID && a.Role == b.Role && a.Key == b.Key && a.Revision == b.Revision &&
		a.OldHolder == b.OldHolder && a.NewHolder == b.NewHolder && a.Delete == b.Delete &&
		bytes.Equal(a.Value, b.Value) && maps.EqualFunc(a.Headers, b.Headers, slices.Equal[[]string])
}

func cloneClaimChange(change listenerwire.ControllerClaimChange) listenerwire.ControllerClaimChange {
	change.Value = bytes.Clone(change.Value)
	if change.Headers != nil {
		headers := make(map[string][]string, len(change.Headers))
		for name, values := range change.Headers {
			headers[name] = slices.Clone(values)
		}
		change.Headers = headers
	}
	return change
}

func (a *Authority) unresolved(sessionID string) []listenerwire.ControllerDeliveryReservation {
	var found []listenerwire.ControllerDeliveryReservation
	for id, bound := range a.reservations {
		if bound.result == "" && bound.session == sessionID {
			found = append(found, listenerwire.ControllerDeliveryReservation{
				Permit: bus.DeliveryPermit{ID: id, Sequence: bound.sequence}, SessionID: bound.session, Epoch: bound.epoch,
			})
		}
	}
	slices.SortFunc(found, func(x, y listenerwire.ControllerDeliveryReservation) int {
		return strings.Compare(x.Permit.ID, y.Permit.ID)
	})
	return found
}

// BeginClaimChange records change before its broker write and returns every unresolved
// reservation of its holders, ordered by permit ID. The old holder must be the role's current
// member, and no other unfinished change may name the role or key.
func (a *Authority) BeginClaimChange(ctx context.Context, change listenerwire.ControllerClaimChange) ([]listenerwire.ControllerDeliveryReservation, error) {
	if change.ID == "" || change.Role == "" || change.Key == "" ||
		(change.Delete && (change.Revision == 0 || change.NewHolder != "" || len(change.Value) != 0)) ||
		(!change.Delete && len(change.Value) == 0) {
		return nil, ErrClaimConflict
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ready(ctx); err != nil {
		return nil, err
	}
	stored, recorded := a.changes[change.ID]
	switch {
	case !recorded:
		if change.OldHolder != a.members[change.Role] {
			return nil, ErrClaimConflict
		}
		for _, other := range a.changes {
			if other.observed == nil && (other.change.Role == change.Role || other.change.Key == change.Key) {
				return nil, ErrClaimConflict
			}
		}
		a.changes[change.ID] = &claimChange{change: cloneClaimChange(change)}
	case !sameClaimChange(stored.change, change):
		return nil, ErrClaimConflict
	case stored.observed != nil:
		return nil, ErrClaimCompleted
	}
	reservations := []listenerwire.ControllerDeliveryReservation{}
	for _, holder := range claimHolders(change) {
		reservations = append(reservations, a.unresolved(holder)...)
	}
	slices.SortFunc(reservations, func(x, y listenerwire.ControllerDeliveryReservation) int {
		return strings.Compare(x.Permit.ID, y.Permit.ID)
	})
	return reservations, nil
}

func (a *Authority) pendingClaimChanges(ctx context.Context, role string) ([]listenerwire.ControllerPendingClaimChange, error) {
	if err := a.ready(ctx); err != nil {
		return nil, err
	}
	var changes []listenerwire.ControllerClaimChange
	for _, stored := range a.changes {
		if stored.observed == nil && (role == "" || stored.change.Role == role) {
			changes = append(changes, cloneClaimChange(stored.change))
		}
	}
	slices.SortFunc(changes, func(x, y listenerwire.ControllerClaimChange) int { return strings.Compare(x.Role, y.Role) })
	var pending []listenerwire.ControllerPendingClaimChange
	for _, change := range changes {
		item := listenerwire.ControllerPendingClaimChange{Change: change}
		for _, holder := range claimHolders(change) {
			item.Reservations = append(item.Reservations, a.unresolved(holder)...)
		}
		pending = append(pending, item)
	}
	return pending, nil
}

// PendingClaimChange reads the role's unfinished claim change and the unresolved reservations
// of its holders, the old holder's first. It returns nil when no change of the role is unfinished.
func (a *Authority) PendingClaimChange(ctx context.Context, role string) (*listenerwire.ControllerPendingClaimChange, error) {
	if role == "" {
		return nil, ErrClaimConflict
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	changes, err := a.pendingClaimChanges(ctx, role)
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	return &changes[0], nil
}

// PendingClaimChanges reads every unfinished claim change, ordered by role, as PendingClaimChange does.
func (a *Authority) PendingClaimChanges(ctx context.Context) ([]listenerwire.ControllerPendingClaimChange, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pendingClaimChanges(ctx, "")
}

// CompleteClaimChange records the holder observed after the change's broker write. The holder
// must be the change's old or new holder, and none of their reservations may be unresolved. A
// new holder moves the role's membership and advances the epoch of both holders; the old holder
// moves nothing.
func (a *Authority) CompleteClaimChange(ctx context.Context, role, operationID, observedHolder string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ready(ctx); err != nil {
		return err
	}
	stored, recorded := a.changes[operationID]
	if !recorded || stored.change.Role != role {
		return ErrClaimConflict
	}
	if stored.observed != nil {
		if *stored.observed != observedHolder {
			return ErrClaimConflict
		}
		return nil
	}
	change := stored.change
	if observedHolder != change.OldHolder && observedHolder != change.NewHolder {
		return ErrClaimConflict
	}
	holders := claimHolders(change)
	for _, holder := range holders {
		if len(a.unresolved(holder)) != 0 {
			return ErrClaimReservations
		}
	}
	if observedHolder != change.OldHolder {
		if observedHolder == "" {
			delete(a.members, role)
		} else {
			a.members[role] = observedHolder
		}
		for _, holder := range holders {
			if epoch, ok := a.epochs[holder]; ok {
				a.epochs[holder] = epoch + 1
			} else {
				a.epochs[holder] = 2
			}
		}
	}
	stored.observed = &observedHolder
	return nil
}

// RecordHistoricalMail makes the authority serve historical Dispatch mail custody
// (bus.ControllerHistoricalMailOperation): from now on it records each request and answers it
// with answer. An authority never told to record refuses custody, as it refuses every operation
// it does not serve, so a test that relies on custody opts in with this call.
func (a *Authority) RecordHistoricalMail(answer bus.ControllerHistoricalMailAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.custody = &answer
}

// HistoricalMailAsks returns the custody requests the authority recorded, in the order they came.
func (a *Authority) HistoricalMailAsks() []bus.ControllerHistoricalMailRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.custodyAsks)
}

func (a *Authority) historicalMailAnswer() (bus.ControllerHistoricalMailAnswer, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.custody == nil {
		return bus.ControllerHistoricalMailAnswer{}, false
	}
	return *a.custody, true
}

func (a *Authority) recordHistoricalMail(request bus.ControllerHistoricalMailRequest) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.custodyAsks = append(a.custodyAsks, request)
}

// Answer answers one controller delivery request as the Dispatch worker's service answers it
// from the gate: state, reserve, finish, begin-claim, pending-claims and complete-claim. A
// refusal carries its error's text, and ErrMember carries the code "ineligible" as well.
// Historical Dispatch mail custody is answered only after RecordHistoricalMail. Any other
// operation is refused.
func (a *Authority) Answer(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
	switch operation {
	case bus.ControllerDeliveryStateOperation:
		return answer(data, func(req bus.ControllerDeliveryStateRequest) (any, error) {
			return a.State(ctx, req.SessionID)
		})
	case bus.ControllerDeliveryReserveOperation:
		return answer(data, func(req bus.ControllerDeliveryReserveRequest) (any, error) {
			return struct{}{}, a.Reserve(ctx, req.SessionID, req.Epoch, req.Permit)
		})
	case bus.ControllerDeliveryFinishOperation:
		return answer(data, func(req bus.ControllerDeliveryFinishRequest) (any, error) {
			return struct{}{}, a.FinishReservation(ctx, req.Permit, req.Result)
		})
	case bus.ControllerDeliveryBeginClaimOperation:
		return answer(data, func(req listenerwire.ControllerClaimChange) (any, error) {
			return a.BeginClaimChange(ctx, req)
		})
	case bus.ControllerDeliveryPendingClaimsOperation:
		return answer(data, func(struct{}) (any, error) {
			return a.PendingClaimChanges(ctx)
		})
	case bus.ControllerDeliveryCompleteOperation:
		return answer(data, func(req bus.ControllerDeliveryCompleteRequest) (any, error) {
			return struct{}{}, a.CompleteClaimChange(ctx, req.Role, req.OperationID, req.ObservedHolder)
		})
	case bus.ControllerHistoricalMailOperation:
		if custody, recorded := a.historicalMailAnswer(); recorded {
			return answer(data, func(req bus.ControllerHistoricalMailRequest) (any, error) {
				a.recordHistoricalMail(req)
				return custody, nil
			})
		}
	}
	return bus.ControllerDeliveryAnswer{Error: fmt.Sprintf("unexpected test operation %s", operation)}
}

func answer[T any](data []byte, handle func(T) (any, error)) bus.ControllerDeliveryAnswer {
	var request T
	if err := json.Unmarshal(data, &request); err != nil {
		return bus.ControllerDeliveryAnswer{Error: err.Error()}
	}
	result, err := handle(request)
	if err != nil {
		refusal := bus.ControllerDeliveryAnswer{Error: err.Error()}
		if errors.Is(err, ErrMember) {
			refusal.Code = "ineligible"
		}
		return refusal
	}
	value, err := json.Marshal(result)
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: err.Error()}
	}
	return bus.ControllerDeliveryAnswer{Value: value}
}
