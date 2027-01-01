//go:build unix

package natscallout

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

const todaysRightsGolden = "testdata/todays-rights.txt"

var updateTodaysRights = flag.Bool("update-todays-rights", false, "rewrite "+todaysRightsGolden+" from the service's answers")

type signedRight struct{ recorded, whole string }

func signedRightOf(user *jwt.UserClaims, refused *Refusal) signedRight {
	if refused != nil {
		return signedRight{recorded: "refused as " + refused.Label}
	}
	var whole strings.Builder
	for _, list := range []struct {
		name    string
		entries jwt.StringList
	}{{"publish", user.Pub.Allow}, {"publish deny", user.Pub.Deny}, {"subscribe", user.Sub.Allow}, {"subscribe deny", user.Sub.Deny}} {
		for _, entry := range list.entries {
			whole.WriteString(list.name + " " + entry + "\n")
		}
	}
	return signedRight{whole: whole.String(), recorded: fmt.Sprintf("%s, publish %d deny %d, subscribe %d deny %d, sha256 %x", user.Audience,
		len(user.Pub.Allow), len(user.Pub.Deny), len(user.Sub.Allow), len(user.Sub.Deny), sha256.Sum256([]byte(whole.String())))}
}

func todaysRights(t *testing.T) map[string]signedRight {
	t.Helper()
	inventory := protectedInventory(t, []string{"EXAMPLE"}, []string{"other-machine"})
	r := newPlacementRig(t, config.NATSServiceKinds()...)
	rights := map[string]signedRight{}
	answer := func(name string, occupant natslayout.Occupant) {
		t.Helper()
		req := r.request(t, occupant, nil)
		decision, err := Decide(t.Context(), r.deps, r.services, req)
		user, refused := admit(placementAccount, inventory, natslevel.Newest(), req, decision, asRefusal(err), r.deps.now(), nil)
		rights[name] = signedRightOf(user, refused)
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

const shownOfARight = 12_000

// TestTodaysServersGiveEachKindItsAccountAndRight holds the answer to each kind at a server without a layout
// step to testdata/todays-rights.txt: the account, and the whole right that the service signs by its digest. A
// kind that differs fails with the right that is signed now. -update-todays-rights writes the file again.
func TestTodaysServersGiveEachKindItsAccountAndRight(t *testing.T) {
	t.Parallel()
	rights := todaysRights(t)
	if *updateTodaysRights {
		var text strings.Builder
		for _, name := range slices.Sorted(maps.Keys(rights)) {
			text.WriteString(name + ": " + rights[name].recorded + "\n")
		}
		require.NoError(t, os.WriteFile(todaysRightsGolden, []byte(text.String()), 0o600))
	}
	golden, err := os.ReadFile(todaysRightsGolden)
	require.NoError(t, err)
	want := map[string]string{}
	for line := range strings.Lines(string(golden)) {
		name, recorded, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
		want[name] = recorded
	}
	require.Equal(t, slices.Sorted(maps.Keys(want)), slices.Sorted(maps.Keys(rights)), "the kinds that the service answers; where the change is meant, -update-todays-rights writes the file again")
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got := rights[name]; got.recorded != want[name] {
			t.Errorf("%s is answered\n%s\nand the file records\n%s\nWhere the change is meant, -update-todays-rights writes the file again. The right that is signed now begins:\n%s",
				name, got.recorded, want[name], got.whole[:min(len(got.whole), shownOfARight)])
		}
	}
}
