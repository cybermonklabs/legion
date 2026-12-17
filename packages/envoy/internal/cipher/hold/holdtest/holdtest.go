// Package holdtest is a stand-in for the broker's entitlement view (hold.Config.Entitlement), for
// the tests of the hold gate and of every point that asks it.
package holdtest

import (
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/entitlement"
)

// View answers each person the verdict a test last gave them, and Entitled for everyone else, and
// records each person it was asked about. Every method may be called from any goroutine.
type View struct {
	mu       sync.Mutex
	verdicts map[string]entitlement.Verdict
	asked    []string
}

// NotEntitled has the view answer person NotEntitled from its next check on.
func (v *View) NotEntitled(person string) {
	v.set(person, entitlement.Verdict{Kind: entitlement.NotEntitled})
}

// Unknown has the view answer person Unknown, for reason, from its next check on.
func (v *View) Unknown(person, reason string) {
	v.set(person, entitlement.Verdict{Kind: entitlement.Unknown, Reason: reason})
}

// Entitled has the view answer person Entitled again from its next check on.
func (v *View) Entitled(person string) {
	v.set(person, entitlement.Verdict{Kind: entitlement.Entitled})
}

func (v *View) set(person string, verdict entitlement.Verdict) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.verdicts == nil {
		v.verdicts = map[string]entitlement.Verdict{}
	}
	v.verdicts[person] = verdict
}

// Check answers person's verdict, as hold.EntitlementView's Check does.
func (v *View) Check(person string) entitlement.Verdict {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.asked = append(v.asked, person)
	return v.verdicts[person]
}

// Asked is every person the view was asked about, in the order it was asked.
func (v *View) Asked() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.asked)
}
