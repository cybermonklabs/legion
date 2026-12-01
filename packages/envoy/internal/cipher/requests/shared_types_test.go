// packages/envoy/internal/cipher/requests/shared_types_test.go
//
// No shared type of requests holds a field of one way: each type the release and the proxy share
// is held to the whole of its field list, with main's fields of one way banned by name.
package requests

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxy/way/waytest"
)

// TestNoSharedTypeOfRequestsHoldsAFieldOfOneWay: AirlockSecret, airlockSplit, AirlockConnection,
// AirlockGrantName and Machine hold exactly the fields listed here, each a field of every way, and
// none of the four fields of one way main held (Azure, azure, MintedTokens, MintedKey). A field a
// change adds fails here until it is listed with why it holds for every way, or moved into the row
// of the airlock's table that reads it.
func TestNoSharedTypeOfRequestsHoldsAFieldOfOneWay(t *testing.T) {
	t.Parallel()
	banned := []string{"Azure", "azure", "MintedTokens", "MintedKey"}
	for _, c := range []struct {
		t         reflect.Type
		inventory []field
	}{
		{reflect.TypeFor[AirlockSecret](), []field{
			{"Slots", "map[string]string"},
			{"Expires", "time.Time"},
			// The policy type, which the call line and the mint line log for every way.
			{"Type", "string"},
			// The limit the release sets, which the proxy's shared code refuses for every row
			// that does not hold a Limited secret to it (way.Row.Limits).
			{"Limited", "bool"},
			{"Channels", "[]string"},
			// The ids a value's document names, which any row may read.
			{"Facts", "map[string]string"},
		}},
		{reflect.TypeFor[airlockSplit](), []field{
			{"values", "map[string]string"},
			{"fill", "func(map[string]string) (string, error)"},
			// The ids a value's document names, which any row may read.
			{"facts", "map[string]string"},
		}},
		{reflect.TypeFor[AirlockConnection](), []field{
			{"GrantID", "string"},
			{"EnrollmentID", "string"},
			{"RequestID", "string"},
			{"SessionID", "string"},
			{"RuntimeID", "string"},
			{"Issue", "string"},
			{"CheckRunID", "string"},
			// Who made the grant, which mintedHostOnly and otherGrantsBinding read for every
			// request of it.
			{"Minted", "bool"},
			{"Expires", "*time.Time"},
			{"Names", "map[string]requests.AirlockGrantName"},
			{"Operator", "string"},
		}},
		{reflect.TypeFor[AirlockGrantName](), []field{
			{"Slots", "map[string]string"},
			{"Type", "string"},
		}},
		{reflect.TypeFor[Machine](), []field{
			{"Store", "*store.Store"},
			{"Policy", "*policy.Current"},
			{"Secrets", "secretstore.Reader"},
			{"PendingTTL", "time.Duration"},
			{"SourcePrefix", "string"},
			{"SecondSourcePrefix", "string"},
			{"Audience", "string"},
			{"EdgeAudience", "string"},
			{"Skew", "time.Duration"},
			{"Replay", "func(context.Context, string, time.Time) (bool, error)"},
			{"Chain", "*record.ChainVerifier"},
			{"MissRereads", "*ratelimit.Limit"},
			{"NarrowingCheckBudget", "time.Duration"},
			{"NarrowingCheckMint", "time.Duration"},
			{"Clock", "clock.Clock"},
			{"NarrowingChecks", "*ratelimit.Limit"},
			{"ServicesByAccount", "map[string]string"},
			{"PodOperators", "map[string]string"},
			{"VMServicesByAccount", "map[string]string"},
			{"VMPersonsByAccount", "map[string]string"},
			{"Assignees", "requests.Assignees"},
			// Each secret type's minter and its give-back, which the session's release, outside
			// any way, and the proxy's read of every minted type use (a type's way is the table's
			// Types).
			{"Minters", "map[string]requests.Minter"},
			{"GiveBacks", "map[string]requests.GiveBack"},
			// The proxy every airlock release names, whatever way.
			{"AirlockProxyURL", "string"},
			{"ProxyRoots", "func() string"},
			// The capabilities the broker mints and holds, which the connection read and the
			// leftover refusal read for a request of every way and the exchange path reads to
			// refuse a minted grant.
			{"Minted", "[]requests.MintedKind"},
			{"Judge", "func(requests.PendingRequest)"},
			// The project access and channels the release reads for every name; shared code
			// refuses a Limited secret under a row without Limits.
			{"Projects", "projectaccess.Access"},
			// The token exchange of caller identities (internal/cipher/exchange), not the
			// exchange way.
			{"Exchange", "*exchange.Set"},
			{"SignInOff", "bool"},
			{"GitHubAppFieldOff", "bool"},
			{"GitHubAppFieldRequesters", "string"},
			{"GitHubAppFieldSecrets", "string"},
			{"Groups", "record.Directory"},
			// The table itself.
			{"Ways", "way.Table"},
			{"missRereads", "*ratelimit.Keyed"},
			{"missRereadsOnce", "sync.Once"},
			{"channelsMissingLogged", "requests.logThrottle"},
			{"rowsUnansweredLogged", "requests.logThrottle"},
			{"narrowingChecks", "*ratelimit.Keyed"},
			{"narrowingChecksOnce", "sync.Once"},
			{"givingBack", "sync.WaitGroup"},
			{"leftOutMu", "sync.Mutex"},
			{"leftOut", "map[string]time.Time"},
			{"testAdoptionHook", "func()"},
			{"testRevokeHook", "func()"},
			{"testCommitCut", "func() error"},
			{"testHoldCommit", "func(uint32) error"},
			{"testLandedRead", "func(uint32) error"},
		}},
	} {
		t.Run(c.t.Name(), func(t *testing.T) {
			inventory := make([]waytest.Field, len(c.inventory))
			for i, f := range c.inventory {
				inventory[i] = waytest.Field(f)
			}
			waytest.HoldsNoFieldOfOneWay(t, c.t, inventory, banned)
		})
	}
}

// field is a waytest.Field as the inventories above write it, a name and reflect's string of its
// type.
type field struct{ Name, Type string }
