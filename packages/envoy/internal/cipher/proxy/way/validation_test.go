// packages/envoy/internal/cipher/proxy/way/validation_test.go
//
// The table is the only list of ways: a row added to it, and nothing else changed, is a way a
// profiles file's kind may list, the way the lookup answers for the types the row takes, and the
// way the policy load serves a stored secret behind such a kind by.
package way_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxy/way"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// probeCode is the code of a row the test adds: it puts nothing in.
type probeCode struct{}

func (probeCode) Claims(c *way.Call) (string, bool)                         { return c.Slot, false }
func (probeCode) Admit(*way.Call) *way.Refusal                              { return nil }
func (probeCode) Inject(context.Context, *way.Call) (way.Out, *way.Refusal) { return way.Out{}, nil }

// TestARowAddedToTheTableIsAWayValidationTakesAndTheLookupAnswers: way.New's table with one row
// appended, probe, taking a stored value and the type probe-type, and nothing else changed. The
// profiles file's validation takes a kind that lists probe, the lookup answers probe for
// probe-type, and the policy load serves a stored secret tagged with that kind by way probe. The
// controls are the same file and lookup with the table unchanged: the file is refused, naming probe
// and the table's five ways, and the lookup answers no way.
func TestARowAddedToTheTableIsAWayValidationTakesAndTheLookupAnswers(t *testing.T) {
	ways := append(way.New(way.Settings{}), way.Row{Name: "probe", Types: []string{"", "probe-type"}, Code: probeCode{}})
	file := []byte(`{"kinds": [{"name": "probed", "hosts": ["probe.example.com"], "ways": ["probe"]}], "profiles": []}`)
	probed := proxyrules.Kind{Ways: []string{"probe"}}

	profiles, err := policy.ParseProfiles(file, ways)
	if err != nil {
		t.Fatalf("ParseProfiles of a kind listing probe, with the probe row added: %v; want it served", err)
	}
	if kinds := profiles.Kinds(); len(kinds) != 1 || !slices.Equal(kinds[0].Ways, []string{"probe"}) {
		t.Errorf("the file's kinds are %+v; want one kind whose ways are [probe]", kinds)
	}
	if got, held := ways.Of(probed, "probe-type"); got != "probe" || !held {
		t.Errorf("Of(kind [probe], probe-type) = %q, %v; want probe, true", got, held)
	}
	secret, reason, detail := profiles.SecretOfTags(memory.Source("PROBE_KEY"), map[string]string{policy.TagProxy: "probed"})
	if reason != "" || secret.Way != "probe" {
		t.Errorf("SecretOfTags of a stored secret tagged proxy=probed = way %q, refused %q (%s); want way probe and no refusal", secret.Way, reason, detail)
	}

	unchanged := way.New(way.Settings{})
	_, err = policy.ParseProfiles(file, unchanged)
	if err == nil || !strings.Contains(err.Error(), `"probe"`) || !strings.Contains(err.Error(), "swap, mint, sign, exchange, dpop") {
		t.Errorf("ParseProfiles of the same file with the table unchanged = %v; want a refusal naming probe and swap, mint, sign, exchange, dpop", err)
	}
	if got, held := unchanged.Of(probed, "probe-type"); got != "" || held {
		t.Errorf("Of(kind [probe], probe-type) with the table unchanged = %q, %v; want no way", got, held)
	}
}
