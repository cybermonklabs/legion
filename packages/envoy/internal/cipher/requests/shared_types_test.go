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
		inventory []waytest.Field
	}{
		{reflect.TypeFor[AirlockSecret](), []waytest.Field{
			{Name: "Slots", Type: "map[string]string"},
			{Name: "Expires", Type: "time.Time"},
			// The policy type of every name, which the mint line of a token the proxy gets
			// logs, whatever the way.
			{Name: "Type", Type: "string"},
			// The limit the release sets, which the proxy's shared code refuses for every row
			// that does not hold a Limited secret to it (way.Row.Limits).
			{Name: "Limited", Type: "bool"},
			{Name: "Channels", Type: "[]string"},
			// The ids a value's document names, which any row may read.
			{Name: "Facts", Type: "map[string]string"},
		}},
		{reflect.TypeFor[airlockSplit](), []waytest.Field{
			{Name: "values", Type: "map[string]string"},
			{Name: "fill", Type: "func(map[string]string) (string, error)"},
			// The ids a value's document names, which any row may read.
			{Name: "facts", Type: "map[string]string"},
		}},
		{reflect.TypeFor[AirlockConnection](), []waytest.Field{
			{Name: "GrantID", Type: "string"},
			{Name: "EnrollmentID", Type: "string"},
			{Name: "RequestID", Type: "string"},
			{Name: "SessionID", Type: "string"},
			{Name: "RuntimeID", Type: "string"},
			{Name: "Issue", Type: "string"},
			{Name: "CheckRunID", Type: "string"},
			// Who made the grant, which mintedHostOnly and otherGrantsBinding read for every
			// request of it.
			{Name: "Minted", Type: "bool"},
			{Name: "Expires", Type: "*time.Time"},
			{Name: "Names", Type: "map[string]requests.AirlockGrantName"},
			{Name: "Operator", Type: "string"},
		}},
		{reflect.TypeFor[AirlockGrantName](), []waytest.Field{
			{Name: "Slots", Type: "map[string]string"},
			{Name: "Type", Type: "string"},
		}},
		{reflect.TypeFor[Machine](), []waytest.Field{
			{Name: "Store", Type: "*store.Store"},
			{Name: "Policy", Type: "*policy.Current"},
			{Name: "Secrets", Type: "secretstore.Reader"},
			{Name: "PendingTTL", Type: "time.Duration"},
			{Name: "SourcePrefix", Type: "string"},
			{Name: "SecondSourcePrefix", Type: "string"},
			{Name: "Audience", Type: "string"},
			{Name: "EdgeAudience", Type: "string"},
			{Name: "Skew", Type: "time.Duration"},
			{Name: "Replay", Type: "func(context.Context, string, time.Time) (bool, error)"},
			{Name: "Chain", Type: "*record.ChainVerifier"},
			{Name: "MissRereads", Type: "*ratelimit.Limit"},
			{Name: "NarrowingCheckBudget", Type: "time.Duration"},
			{Name: "NarrowingCheckMint", Type: "time.Duration"},
			{Name: "Clock", Type: "clock.Clock"},
			{Name: "NarrowingChecks", Type: "*ratelimit.Limit"},
			{Name: "ServicesByAccount", Type: "map[string]string"},
			{Name: "PodOperators", Type: "map[string]string"},
			{Name: "VMServicesByAccount", Type: "map[string]string"},
			{Name: "VMPersonsByAccount", Type: "map[string]string"},
			{Name: "Assignees", Type: "requests.Assignees"},
			// Each secret type's minter and its give-back, which the session's release, outside
			// any way, and the proxy's read of every minted type use (a type's way is the table's
			// Types).
			{Name: "Minters", Type: "map[string]requests.Minter"},
			{Name: "GiveBacks", Type: "map[string]requests.GiveBack"},
			// The proxy every airlock release names, whatever way.
			{Name: "AirlockProxyURL", Type: "string"},
			{Name: "ProxyRoots", Type: "func() string"},
			// The capabilities the broker mints and holds, which the connection read and the
			// leftover refusal read for a request of every way and the exchange path reads to
			// refuse a minted grant.
			{Name: "Minted", Type: "[]requests.MintedKind"},
			{Name: "Judge", Type: "func(requests.PendingRequest)"},
			// The project access and channels the release reads for every name; shared code
			// refuses a Limited secret under a row without Limits.
			{Name: "Projects", Type: "projectaccess.Access"},
			// The token exchange of caller identities (internal/cipher/exchange), not the
			// exchange way.
			{Name: "Exchange", Type: "*exchange.Set"},
			{Name: "SignInOff", Type: "bool"},
			{Name: "GitHubAppFieldOff", Type: "bool"},
			{Name: "GitHubAppFieldRequesters", Type: "string"},
			{Name: "GitHubAppFieldSecrets", Type: "string"},
			{Name: "Groups", Type: "record.Directory"},
			// The table itself.
			{Name: "Ways", Type: "way.Table"},
			{Name: "missRereads", Type: "*ratelimit.Keyed"},
			{Name: "missRereadsOnce", Type: "sync.Once"},
			{Name: "channelsMissingLogged", Type: "requests.logThrottle"},
			{Name: "rowsUnansweredLogged", Type: "requests.logThrottle"},
			{Name: "narrowingChecks", Type: "*ratelimit.Keyed"},
			{Name: "narrowingChecksOnce", Type: "sync.Once"},
			{Name: "givingBack", Type: "sync.WaitGroup"},
			{Name: "leftOutMu", Type: "sync.Mutex"},
			{Name: "leftOut", Type: "map[string]time.Time"},
			{Name: "testAdoptionHook", Type: "func()"},
			{Name: "testRevokeHook", Type: "func()"},
			{Name: "testCommitCut", Type: "func() error"},
			{Name: "testHoldCommit", Type: "func(uint32) error"},
			{Name: "testLandedRead", Type: "func(uint32) error"},
		}},
	} {
		t.Run(c.t.Name(), func(t *testing.T) {
			waytest.HoldsNoFieldOfOneWay(t, c.t, c.inventory, banned)
		})
	}
}
