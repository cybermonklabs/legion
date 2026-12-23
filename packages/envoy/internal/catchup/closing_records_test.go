package catchup_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// oldClosingPair is where catch-up's confirmation record and witness were declared in
// ENVOY_NOTIFICATIONS before they moved into ENVOY_CONTROL. Neither subject ran in production, so
// nothing keeps either for another release.
var oldClosingPair = []string{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.witness"}

// No store the rig makes captures a subject of the old closing pair, and no publish or subscribe
// entry, allowed or denied, of the grants the rig's callout gives catch-up's storage and answering
// identities names one.
func TestTheOldClosingPairIsInNoStoreOrGrant(t *testing.T) {
	t.Parallel()
	for _, store := range catchuptest.Stores() {
		config := store.Config()
		for _, subject := range testnats.Colliding(config.Subjects, nil, oldClosingPair) {
			t.Errorf("the store %s captures %s, which takes a subject of the old closing pair %q", config.Name, subject, oldClosingPair)
		}
	}
	for identity, grant := range map[string]testnats.Grant{
		"storage":   testnats.CatchupStorageGrant(),
		"answering": testnats.CatchupAnswererGrant(),
	} {
		for direction, rules := range map[string]testnats.GrantRules{"publish": grant.Publish, "subscribe": grant.Subscribe} {
			for _, entry := range slices.Concat(rules.Allow, rules.Deny) {
				if slices.Contains(oldClosingPair, entry) {
					t.Errorf("the %s identity's %s grant names %s, a subject of the old closing pair", identity, direction, entry)
				}
			}
		}
	}
}
