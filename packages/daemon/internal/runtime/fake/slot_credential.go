package fake

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ScriptSlotHolds makes every later SlotHoldsCredential answer err, as a runtime answers a slot whose
// gh files do not hold the credential yet (runtime.ErrSlotCredentialPending) or a pod whose
// launcher cannot say (runtime.ErrAwaitsPodUpdate); nil, the default, is a slot that holds it.
func (r *Runtime) ScriptSlotHolds(err error) {
	r.ScriptSlotHoldsRole(func(claim.Role) error { return err })
}

// ScriptSlotHoldsRole makes every later SlotHoldsCredential answer holds of the role it is asked
// of, as a runtime answers a slot whose gh files hold one App: nil for a role of that App, and
// runtime.ErrSlotCredentialPending for a role of another.
func (r *Runtime) ScriptSlotHoldsRole(holds func(claim.Role) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.slotHolds = holds
}

// ScriptSlotWrite makes every later WriteSlotCredential answer err, as a runtime answers a write it
// could not make; nil, the default, is a write made.
func (r *Runtime) ScriptSlotWrite(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.slotWrite = err
}

// WriteSlotCredential records its call and answers what ScriptSlotWrite set, nil by default. It
// writes nothing: the fake holds no slots, and judges no role for one.
func (r *Runtime) WriteSlotCredential(_ context.Context, token claim.Token) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "WriteSlotCredential", Token: token})
	return r.slotWrite
}

// SlotHoldsCredential records its call and answers what ScriptSlotHolds or ScriptSlotHoldsRole
// set, nil by default. The scripted answer runs with none of the fake's own locks held, so it may
// drive the fake again.
func (r *Runtime) SlotHoldsCredential(_ context.Context, token claim.Token, role claim.Role) error {
	r.mu.Lock()
	r.calls = append(r.calls, Call{Method: "SlotHoldsCredential", Token: token, Role: role})
	holds := r.slotHolds
	r.mu.Unlock()
	if holds != nil {
		return holds(role)
	}
	return nil
}
