package e2e

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireWritten requires st to hold revisions revisions, no conversion, no converted row and no
// policy change: what a refused opt-in leaves, which is what was there before it.
func requireWritten(t *testing.T, when string, st *store.Store, revisions int) {
	t.Helper()
	if held, conversions, credentials, changes := policyTablesOf(t, st); held != revisions || conversions != 0 || credentials != 0 || changes != 0 {
		t.Fatalf("%s the store holds %d revisions, %d conversions, %d converted credential rows and %d policy changes; want %d revisions and nothing else",
			when, held, conversions, credentials, changes, revisions)
	}
}

// TestAnOptInNamesExactlyTheStoresApps: a raise whose policy_store list is stated by hand and is
// wrong is refused, in each direction, naming what is wrong, and writes nothing; the broker before
// it serves on. The list stated by hand and right converts the same database at the same raise,
// so each refusal comes from the list and from nothing else.
//
// The store holds the three fixture Apps the default file serves (A, B and A's GraphQL source).
func TestAnOptInNamesExactlyTheStoresApps(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	first := newPolicyRig(t, policyRigOptions{store: st, withoutPolicyStore: true})
	base := first.head(t)
	raised := policytest.NextGeneration(t, first.Policy, policytest.KindsFileOf(policyKinds, profilePEntry, profileP2Entry, profileP3Entry, profileQEntry))
	stored := []string{appA, appB, appNarrow}
	if got := storedApps(t, first.Secrets, policytest.Prefix); !slices.Equal(got, slices.Sorted(slices.Values(stored))) {
		t.Fatalf("the rig stores the Apps %v; this test rests on %v", got, stored)
	}

	for _, wrong := range []struct {
		name  string
		apps  []string
		named string
	}{
		{"an App the store holds is left out", []string{appA, appB}, appNarrow},
		{"a name the store holds no App of", []string{appA, appB, appNarrow, "UNSTORED_APP"}, "UNSTORED_APP"},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			var refusal error
			newPolicyRig(t, policyRigOptions{store: st, profilesFile: raised, policyStoreApps: wrong.apps, refused: &refusal})
			if !strings.Contains(refusal.Error(), wrong.named) {
				t.Fatalf("the opt-in naming %v is refused with %q; want the refusal to name %s", wrong.apps, refusal, wrong.named)
			}
			requireWritten(t, "after the refused opt-in", st, int(base.Revision))
			if err := first.Policy.Refresh(testwait.Context(t)); err != nil {
				t.Fatalf("the broker before the opt-in no longer loads: %v", err)
			}
			if set := first.Policy.Get(); set.Head.Revision != base.Revision || !set.Unconverted() {
				t.Fatalf("the broker before the opt-in publishes revision %d, unconverted: %t; want revision %d, unconverted, serving on", set.Head.Revision, set.Unconverted(), base.Revision)
			}
		})
	}

	// The control, run after both refusals, so a refusal that wrote something would show here.
	right := newPolicyRig(t, policyRigOptions{store: st, profilesFile: raised, policyStoreApps: stored})
	if head := right.head(t); head.Revision != base.Revision+1 || head.DescriptorVersion != policy.DescriptorVersion {
		t.Fatalf("the opt-in naming the store's Apps committed revision %d at version %d; want revision %d at version %d",
			head.Revision, head.DescriptorVersion, base.Revision+1, policy.DescriptorVersion)
	}
}

// The store of TestAnOptInWithNoApp: one plain token, and a profile whose source is an App the
// store does not hold.
const (
	plainToken  = "PLAIN_TOKEN"
	orphanApp   = "ORPHAN_APP"
	orphanRead  = "ORPHAN_READ"
	orphanEntry = `{"name": "` + orphanRead + `", "source": "` + orphanApp + `", "github": {"value": "installations", "accounts": ["` + standAccount + `"], "permissions": {"metadata": "read"}}}`
)

// TestAnOptInWithNoApp: an opt-in whose list is empty converts a store that holds secrets and no
// App, where nothing refers to one. The same store with one profile whose source is an App is
// refused, naming that App, and a store that lists nothing is refused: an empty list must show the
// population it states, and a listing of nothing shows none. Neither refusal writes anything. The
// first case is the control of the other two: they differ from it by the one profile and by the
// one secret.
func TestAnOptInWithNoApp(t *testing.T) {
	t.Parallel()
	plain := []memory.Secret{policytest.Secret(plainToken, policyOwner, policy.TierAgent, "plain-token-value")}

	t.Run("a store of one plain secret converts", func(t *testing.T) {
		t.Parallel()
		r := newPolicyRig(t, policyRigOptions{noApps: true, secrets: plain, profiles: []string{}})
		if apps := storedApps(t, r.Secrets, policytest.Prefix); len(apps) != 0 {
			t.Fatalf("the store holds the Apps %v; this case rests on none", apps)
		}
		if _, served := r.Policy.Get().Secrets[plainToken]; !served {
			t.Fatalf("the converted store serves no %s; refused: %+v", plainToken, r.Policy.Get().Refused)
		}
		if _, _, credentials, _ := policyTablesOf(t, r.Store); credentials != 0 {
			t.Fatalf("the conversion of a store with no App wrote %d credential rows; want none", credentials)
		}
	})
	for _, refused := range []struct {
		name     string
		secrets  []memory.Secret
		profiles []string
		says     string // what the refusal says, which names the fault it is about
	}{
		{"a profile whose source is an App is refused", plain, []string{orphanEntry}, orphanApp + ": the profile " + orphanRead},
		{"a store that lists nothing is refused", nil, []string{}, "lists no secret at all"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			var refusal error
			newPolicyRig(t, policyRigOptions{store: st, noApps: true, secrets: refused.secrets, profiles: refused.profiles, refused: &refusal})
			if !strings.Contains(refusal.Error(), refused.says) {
				t.Fatalf("the empty opt-in is refused with %q; want the refusal to say %q", refusal, refused.says)
			}
			requireWritten(t, "after the refused empty opt-in", st, 0)
		})
	}
}
