// packages/envoy/internal/cipher/proxy/shared_types_test.go
//
// No shared type of the proxy holds a field of one way: Options, Server, connInfo and pair are
// held to the whole of their field lists, with main's fields of one way banned by name.
package proxy

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxy/way/waytest"
)

// field is a waytest.Field as the inventories below write it, a name and reflect's string of its
// type.
type field struct{ Name, Type string }

// TestNoSharedTypeOfTheProxyHoldsAFieldOfOneWay: the proxy's shared types hold exactly the fields
// listed here, each a field of every way, and none of the eight fields of one way main held. A
// field a change adds fails here until it is listed with why it holds for every way, or moved into
// the Settings of the row of the airlock's table that reads it.
func TestNoSharedTypeOfTheProxyHoldsAFieldOfOneWay(t *testing.T) {
	banned := []string{"HashBudget", "AzureAuthority", "DPoPKey", "dpopKey", "hashBudget", "azureAuthority", "accessMu", "access"}
	for _, c := range []struct {
		t         reflect.Type
		inventory []field
	}{
		{reflect.TypeFor[Options](), []field{
			{"Grants", "proxy.GrantSource"},
			{"Hold", "*hold.Gate"},
			{"CA", "*proxy.Authority"},
			{"Idle", "time.Duration"},
			{"Watch", "time.Duration"},
			{"Log", "*slog.Logger"},
			{"Answers", "*metrics.Counter"},
			{"Dial", "func(context.Context, string, string) (net.Conn, error)"},
			{"Clock", "clock.Clock"},
			{"Resolve", "func(context.Context, string) ([]netip.Addr, error)"},
			{"UpstreamRoots", "*x509.CertPool"},
			{"DialAllow", "[]string"},
			{"ClusterRanges", "[]netip.Prefix"},
			// Sends a bound host to its private destination whatever its way.
			{"PrivateUpstreams", "[]proxy.PrivateUpstream"},
			{"KeepValues", "bool"},
			// A control over every row; which rows keep their way under it is the row's
			// KeptUnderNoKind.
			{"NoKind", "bool"},
			// The table itself.
			{"Ways", "way.Table"},
		}},
		{reflect.TypeFor[Server](), []field{
			{"grants", "proxy.GrantSource"},
			{"hold", "*hold.Gate"},
			{"ca", "*proxy.Authority"},
			{"idle", "time.Duration"},
			{"watch", "time.Duration"},
			{"log", "*slog.Logger"},
			{"dial", "func(context.Context, string, string) (net.Conn, error)"},
			{"clock", "clock.Clock"},
			{"answers", "*metrics.Counter"},
			{"resolve", "func(context.Context, string) ([]netip.Addr, error)"},
			{"clusterRanges", "[]netip.Prefix"},
			// Sends a bound host to its private destination whatever its way.
			{"destinations", "map[string]*proxy.destination"},
			{"dialAllow", "[]string"},
			{"keepValues", "bool"},
			// A control over every row (Options.NoKind).
			{"noKind", "bool"},
			{"outer", "*http.Server"},
			{"inner", "*http.Server"},
			{"innerLn", "*proxy.chanListener"},
			{"upstream", "*http.Transport"},
			{"forward", "*http.Transport"},
			{"errorLog", "*log.Logger"},
			{"serveOne", "sync.Once"},
			{"conns", "sync.Map"},
			{"openMu", "sync.Mutex"},
			{"open", "map[io.Closer]struct {}"},
			{"valuesMu", "sync.Mutex"},
			{"values", "map[string]*proxy.grantValues"},
			// The table itself.
			{"ways", "way.Table"},
		}},
		{reflect.TypeFor[connInfo](), []field{
			{"target", "string"},
			{"host", "string"},
			{"port", "uint16"},
			{"password", "string"},
			{"grant", "requests.AirlockConnection"},
			{"handledBy", "string"},
			{"cut", "*proxy.cutConn"},
		}},
		{reflect.TypeFor[pair](), []field{
			{"name", "string"},
			{"slot", "string"},
			// The binding's way name, which every request carries and the call line logs.
			{"way", "string"},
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
