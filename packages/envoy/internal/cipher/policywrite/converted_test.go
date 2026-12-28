package policywrite

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// unconvertedRig is a broker that still serves the rules from before the policy store: its store
// holds a revision, as a load commits one, and neither a recorded conversion nor any row. Rows
// alone count as converted (policy's hasConverted), so a fixture that held rows and only lost its
// record would be a converted store, and every refusal below would test the wrong side. The rig's
// Unconverted reads the store, so each rule is weighed against what the store holds.
func unconvertedRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, policyrev.Rows{})
	if _, err := r.st.Pool.Exec(t.Context(), `delete from policy_conversions`); err != nil {
		t.Fatalf("take the fixture back to a broker that has not converted: %v", err)
	}
	return r
}

// convert commits the conversion of rows with the activation that raises the generation, the one way
// over a head: the store then holds a recorded conversion and its rows, one revision on.
func (r *rig) convert(t *testing.T, rows policyrev.Rows) policyrev.Head {
	t.Helper()
	head, err := r.st.PolicyHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := policytest.Activate(t.Context(), r.st, head, policyrev.Candidate{
		Base: head.Revision, SnapshotDigest: "converted", ProfileGeneration: head.ProfileGeneration + 1,
		DescriptorVersion: head.DescriptorVersion, Full: true, Snapshot: json.RawMessage(`{"sources":{}}`),
		Started:    now,
		Conversion: &policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion", Put: rows},
		Persisted:  func(int64, policyrev.Rows) error { return nil },
	}, now); err != nil {
		t.Fatalf("activate the conversion: %v", err)
	}
	converted, err := r.st.PolicyHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return converted
}

// TestEveryChangeIsRefusedUntilTheConversion requires each way of changing policy to be refused
// while this broker still serves the rules from before the policy store, and to work once a
// conversion has committed. Until one has, any row at all counts as converted to the load, so one
// written row would move every GitHub App at once, with no comparison and no conversion behind it.
//
// Its controls are the second half of each case — the same entry point after a conversion, which
// must be allowed, so a build that refused everything fails here — and the two mutants
// policywrite-converted-not-checked-at-entry and policywrite-converted-not-checked-under-the-lock.
func TestEveryChangeIsRefusedUntilTheConversion(t *testing.T) {
	t.Parallel()
	file := policyFile(policyfile.Policy{ID: "team/lifetime", Text: validLifetime})
	t.Run("propose", func(t *testing.T) {
		t.Parallel()
		r := unconvertedRig(t)
		r.signIn(ada)
		_, err := r.service.Propose(t.Context(), ada, "api", file)
		requireNotConverted(t, "a proposal before the conversion", err)
		r.wroteNothing("a proposal before the conversion")
		if changes := r.changeRows(); changes != 1 {
			t.Fatalf("a refused proposal left %d change rows; want the fixture's 1", changes)
		}

		r.convert(t, appRows())
		if _, err := r.service.Propose(t.Context(), ada, "api", file); err != nil {
			t.Fatalf("a proposal after the conversion: %v", err)
		}
	})
	t.Run("confirm and approve", func(t *testing.T) {
		t.Parallel()
		r := unconvertedRig(t)
		r.signIn(ada)
		// An id no change has: the refusal is the conversion's and comes before the change is
		// looked up, which is what "before any other check" means.
		absent := uuid.New()
		_, err := r.service.Confirm(t.Context(), absent, ada, "any-hash")
		requireNotConverted(t, "a confirmation before the conversion", err)
		requireNotConverted(t, "an approval before the conversion",
			r.service.Approve(t.Context(), absent, ada, "any-hash"))
		r.wroteNothing("a confirmation and an approval before the conversion")

		// After the conversion one real change is approved and confirmed: Bob administers Ada's
		// credential, so his permit waits for her approval, and his confirmation then applies it.
		converted := r.convert(t, appRows(bobAdministers(app)))
		r.signIn(bob)
		change := r.propose(bob, "command", policyFile(policyfile.Policy{ID: "team/bob-use", Text: bobsPermit}))
		r.signIn(ada)
		if err := r.service.Approve(t.Context(), change.ID, ada, change.ReportHash); err != nil {
			t.Fatalf("the owner's approval after the conversion: %v", err)
		}
		r.signIn(bob)
		if head := r.confirm(change); head.Revision != converted.Revision+1 {
			t.Fatalf("the change confirmed after the conversion committed revision %d; want %d", head.Revision, converted.Revision+1)
		}
	})
}

// TestAChangeFromBeforeTheConversionDoesNotLand is the race the entry check cannot answer: a
// change recorded while this broker was unconverted, confirmed after something read the broker as
// converted. Only the read under the head's lock, in the write transaction itself, refuses it.
//
// It is a test of its own so that the two checks can be told apart: the control that drops the
// entry check leaves this one passing, and the control that drops the read under the lock fails
// this one alone.
func TestAChangeFromBeforeTheConversionDoesNotLand(t *testing.T) {
	t.Parallel()
	r := unconvertedRig(t)
	r.signIn(ada)
	// The store holds the change, as a proposal from before this rule would have left it, and the
	// entry answers converted.
	rec := store.PolicyChangeRecord{ID: uuid.New(), Change: policyrev.PolicyChange{Author: ada, Via: "api"},
		BaseRevision: r.head.Revision, Report: json.RawMessage(`{}`), ReportHash: "early",
		ExpiresAt: time.Now().Add(time.Hour)}
	if err := r.st.CreatePolicyChange(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	r.service.Unconverted = func(context.Context) (bool, error) { return false, nil }
	_, err := r.service.Confirm(t.Context(), rec.ID, ada, rec.ReportHash)
	requireNotConverted(t, "a change confirmed while the store holds no conversion", err)
	r.wroteNothing("a change confirmed while the store holds no conversion")
}

// requireNotConverted requires the one refusal, by its code and its status.
func requireNotConverted(t *testing.T, what string, err error) {
	t.Helper()
	refusal := refusalOf(t, what, err)
	if refusal.Code != "POLICY_NOT_CONVERTED" || refusal.Status != 409 {
		t.Fatalf("%s was refused %d %s %q; want 409 POLICY_NOT_CONVERTED", what, refusal.Status, refusal.Code, refusal.Detail)
	}
}
