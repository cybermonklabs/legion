package fake

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ScriptSlotHolds makes every later SlotHoldsCredential answer err, whatever role it is asked
// for. Until a test sets it, every slot holds its credential: the answer is nil.
func (r *Runtime) ScriptSlotHolds(err error) {
	r.ScriptSlotHoldsRole(func(claim.Role) error { return err })
}

// ScriptSlotHoldsRole makes every later SlotHoldsCredential answer what holds gives for the role
// it is asked for; nil puts back the answer nil.
func (r *Runtime) ScriptSlotHoldsRole(holds func(claim.Role) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.slotHolds = holds
}

// ScriptSlotWrite makes every later WriteSlotCredential answer err; nil puts back the answer nil.
func (r *Runtime) ScriptSlotWrite(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.slotWrite = err
}

// WriteSlotCredential records the call and answers what ScriptSlotWrite set.
func (r *Runtime) WriteSlotCredential(_ context.Context, token claim.Token) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "WriteSlotCredential", Token: token})
	return r.slotWrite
}

// SlotHoldsCredential records the call with the role it is asked for, and answers what
// ScriptSlotHolds or ScriptSlotHoldsRole set.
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
