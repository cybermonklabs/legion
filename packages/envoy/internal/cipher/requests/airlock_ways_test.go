// packages/envoy/internal/cipher/requests/airlock_ways_test.go
//
// The release reads each way's split and its minted-only rule from the airlock's table: a row the
// test adds to the table, and nothing else, decides how a stored value fills its slots and whether
// a stored secret under its binding is released at all.
package requests

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy/way"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/slot"
)

// probeCode is the code of a row a test adds to the table: it puts nothing in.
type probeCode struct{}

func (probeCode) Claims(c *way.Call) (string, bool)                         { return c.Slot, false }
func (probeCode) Admit(*way.Call) *way.Refusal                              { return nil }
func (probeCode) Inject(context.Context, *way.Call) (way.Out, *way.Refusal) { return way.Out{}, nil }

// TestAStoredValueIsSplitByItsRowsStoredFields: a stored value released under a row that names
// Stored fields fills the slots those fields name, and its fill puts each slot's placeholder where
// its field's value was and keeps every other field. The control is the same value under the swap
// row, which names none: the value slot, holding the whole string.
func TestAStoredValueIsSplitByItsRowsStoredFields(t *testing.T) {
	t.Parallel()
	table := append(way.New(way.Settings{}), way.Row{Name: "probe", Stored: &way.StoredFields{Required: map[string]string{"user": "probe-user"}}, Code: probeCode{}})
	const value = `{"user": "u", "n": 1}`
	split, err := airlockSplitOf(table, "probe", "", "", value)
	if err != nil {
		t.Fatalf("airlockSplitOf under the probe row: %v", err)
	}
	if !maps.Equal(split.values, map[string]string{"probe-user": "u"}) {
		t.Fatalf("the split's values are %v; want the one slot probe-user holding u", split.values)
	}
	filled, err := split.fill(map[string]string{"probe-user": "the-placeholder"})
	if err != nil {
		t.Fatalf("fill: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(filled), &doc); err != nil || doc["user"] != "the-placeholder" || doc["n"] != float64(1) || len(doc) != 2 {
		t.Errorf("the fill is %q (%v); want user holding the placeholder and n kept", filled, err)
	}

	whole, err := airlockSplitOf(table, proxyrules.WaySwap, "", "", value)
	if err != nil || !maps.Equal(whole.values, map[string]string{slot.Value: value}) {
		t.Errorf("the same value under the swap row split as %v, %v; want the value slot holding the whole string", whole.values, err)
	}
}

// TestAStoredSecretUnderAMintedOnlyRowIsNeverReleased: a stored secret whose binding's way is a row
// the test adds to the table, marked MintedOnly, is refused ErrMintedOnly before anything of it is
// read, as one under a dpop block is (TestAStoredSecretUnderADPoPEntryIsNeverReleased, whose
// fixture this is). The control is the same machine and table, and the same grant under the
// fixture's own binding, of way swap, which releases.
func TestAStoredSecretUnderAMintedOnlyRowIsNeverReleased(t *testing.T) {
	t.Parallel()
	table := append(way.New(way.Settings{}), way.Row{Name: "probe", Types: []string{""}, MintedOnly: true, Code: probeCode{}})
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
	m.Ways = table
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	checked, err := m.checkRelease(t.Context(), grantID, enr, "")
	if err != nil {
		t.Fatalf("checkRelease: %v", err)
	}
	if binding := checked.set.ProxyRules().Lookup("AUTO_TOKEN"); binding == nil || binding.Way != proxyrules.WaySwap {
		t.Fatalf("AUTO_TOKEN's binding under the fixture's own file = %+v; want way swap", binding)
	}
	if read, err := m.readRelease(t.Context(), grantID, checked, releaseRead{airlockOnly: true}); err != nil || len(read) != 1 {
		t.Fatalf("the control: the release of AUTO_TOKEN by way swap = %v, %v; want it read", read, err)
	}

	// The stored AUTO_TOKEN behind a kind listing probe by its own proxy tag, read by a loader of a
	// file parsed with the table, as the set the release reads it from; the machine's own policy is
	// not refreshed, since its file declares no such kind.
	profiles, err := policy.ParseProfiles([]byte(`{"kinds": [{"name": "probed", "hosts": ["api.example.com"], "ways": ["probe"]}], "profiles": []}`), table)
	if err != nil {
		t.Fatalf("ParseProfiles of a kind listing probe: %v", err)
	}
	secret, held := fixtureStore(m).Get(policytest.ID("AUTO_TOKEN"))
	if !held {
		t.Fatal("the fixture's store holds no AUTO_TOKEN")
	}
	fixtureStore(m).Put(policytest.Proxied(secret, "probed"))
	loader := policytest.Loader(fixtureStore(m), fixtureService)
	loader.Profiles = profiles
	probed, err := loader.Load(t.Context())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if binding := probed.ProxyRules().Lookup("AUTO_TOKEN"); binding == nil || binding.Way != "probe" {
		t.Fatalf("AUTO_TOKEN's binding under the kind listing probe = %+v; want way probe (refused %+v)", binding, probed.Refused)
	}
	checked.set = probed
	for _, want := range []releaseRead{{}, {airlockOnly: true}} {
		read, err := m.readRelease(t.Context(), grantID, checked, want)
		if !errors.Is(err, ErrMintedOnly) || !IsRefusal(err) || read != nil {
			t.Fatalf("the release (proxy's: %t) of a stored secret under the minted-only row probe = %v, %v; want ErrMintedOnly, a refusal, and nothing read", want.airlockOnly, read, err)
		}
	}
}
