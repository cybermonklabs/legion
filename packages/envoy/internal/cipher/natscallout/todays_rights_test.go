//go:build unix

package natscallout

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

const todaysRightsGolden = "testdata/todays-rights.json"

var updateTodaysRights = flag.Bool("update-todays-rights", false, "rewrite "+todaysRightsGolden+" from the service's answers")

type todaysRight struct {
	Account       string   `json:"account,omitempty"`
	Publish       []string `json:"publish,omitempty"`
	PublishDeny   []string `json:"publish_deny,omitempty"`
	Subscribe     []string `json:"subscribe,omitempty"`
	SubscribeDeny []string `json:"subscribe_deny,omitempty"`
	Refused       string   `json:"refused,omitempty"`
}

func todaysRights(t *testing.T) map[string]todaysRight {
	t.Helper()
	inventory := protectedInventory(t, []string{"EXAMPLE"}, []string{"other-machine"})
	r := newPlacementRig(t, config.NATSServiceKinds()...)
	rights := map[string]todaysRight{}
	answer := func(name string, occupant natslayout.Occupant) {
		t.Helper()
		req := r.request(t, occupant, nil)
		decision, err := Decide(t.Context(), r.deps, r.services, req)
		user, refused := admit(placementAccount, inventory, natslevel.Newest(), req, decision, asRefusal(err), r.deps.now(), nil)
		if refused != nil {
			rights[name] = todaysRight{Refused: refused.Label}
			return
		}
		rights[name] = todaysRight{
			Account: user.Audience,
			Publish: user.Pub.Allow, PublishDeny: user.Pub.Deny, Subscribe: user.Sub.Allow, SubscribeDeny: user.Sub.Deny,
		}
	}
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for _, kind := range config.NATSServiceKinds() {
		if kind != config.NATSOperator {
			answer(string(kind), serviceOccupant(kind))
		}
	}
	answer("clickhouse", clickHouseOccupant)
	answer("session", sessionOccupant)
	r.deps.Paths, r.deps.NativeGrant, r.deps.Lists = onPath(sessionpath.Native), natsgrant.NativeSession, listAnswer("a-list", nil, nil)
	answer("session on native", sessionOccupant)
	for _, phase := range operatorPhases {
		r.setPhase(t, phase)
		for _, user := range (config.NATSService{Kind: config.NATSOperator}).Users() {
			answer("operator as "+user+", "+string(phase), natslayout.Occupant{Kind: natsgrant.KindOperator, User: user})
		}
	}
	return rights
}

// TestTodaysServersGiveEachKindItsAccountAndRight holds the answer to each kind at a server without a layout
// step to testdata/todays-rights.json: the account and the whole right that the service signs. -update-todays-rights
// writes the file again.
func TestTodaysServersGiveEachKindItsAccountAndRight(t *testing.T) {
	t.Parallel()
	got := todaysRights(t)
	if *updateTodaysRights {
		var text bytes.Buffer
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		require.NoError(t, encoder.Encode(got))
		require.NoError(t, os.WriteFile(todaysRightsGolden, text.Bytes(), 0o600))
	}
	text, err := os.ReadFile(todaysRightsGolden)
	require.NoError(t, err)
	var want map[string]todaysRight
	require.NoError(t, json.Unmarshal(text, &want))
	require.Equal(t, slices.Sorted(maps.Keys(want)), slices.Sorted(maps.Keys(got)), "the kinds that the service answers")
	for _, name := range slices.Sorted(maps.Keys(want)) {
		require.Equal(t, want[name], got[name], "the account and the right of %s", name)
	}
}
