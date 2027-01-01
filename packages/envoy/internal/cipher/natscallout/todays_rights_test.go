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

func todaysRight(user *jwt.UserClaims, refused *Refusal) string {
	if refused != nil {
		return "refused as " + refused.Label
	}
	whole := sha256.New()
	for _, list := range []struct {
		name    string
		entries jwt.StringList
	}{{"publish", user.Pub.Allow}, {"publish deny", user.Pub.Deny}, {"subscribe", user.Sub.Allow}, {"subscribe deny", user.Sub.Deny}} {
		for _, entry := range list.entries {
			_, _ = fmt.Fprintf(whole, "%s %s\n", list.name, entry)
		}
	}
	return fmt.Sprintf("%s, publish %d deny %d, subscribe %d deny %d, sha256 %x", user.Audience,
		len(user.Pub.Allow), len(user.Pub.Deny), len(user.Sub.Allow), len(user.Sub.Deny), whole.Sum(nil))
}

func todaysRights(t *testing.T) map[string]string {
	t.Helper()
	inventory := protectedInventory(t, []string{"EXAMPLE"}, []string{"other-machine"})
	r := newPlacementRig(t, config.NATSServiceKinds()...)
	rights := map[string]string{}
	answer := func(name string, occupant natslayout.Occupant) {
		t.Helper()
		req := r.request(t, occupant, nil)
		decision, err := Decide(t.Context(), r.deps, r.services, req)
		user, refused := admit(placementAccount, inventory, natslevel.Newest(), req, decision, asRefusal(err), r.deps.now(), nil)
		rights[name] = todaysRight(user, refused)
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
// step to testdata/todays-rights.txt: the account, and the whole right that the service signs by its digest.
// -update-todays-rights writes the file again.
func TestTodaysServersGiveEachKindItsAccountAndRight(t *testing.T) {
	t.Parallel()
	rights := todaysRights(t)
	var got strings.Builder
	for _, name := range slices.Sorted(maps.Keys(rights)) {
		got.WriteString(name + ": " + rights[name] + "\n")
	}
	if *updateTodaysRights {
		require.NoError(t, os.WriteFile(todaysRightsGolden, []byte(got.String()), 0o600))
	}
	want, err := os.ReadFile(todaysRightsGolden)
	require.NoError(t, err)
	require.Equal(t, string(want), got.String(), "the account and the right of each kind")
}
