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

// TestNoSharedTypeOfTheProxyHoldsAFieldOfOneWay: the proxy's shared types hold exactly the fields
// listed here, each a field of every way, and none of the eight fields of one way main held. A
// field a change adds fails here until it is listed with why it holds for every way, or moved into
// the Settings of the row of the airlock's table that reads it.
func TestNoSharedTypeOfTheProxyHoldsAFieldOfOneWay(t *testing.T) {
	banned := []string{"HashBudget", "AzureAuthority", "DPoPKey", "dpopKey", "hashBudget", "azureAuthority", "accessMu", "access"}
	for _, c := range []struct {
		t         reflect.Type
		inventory []waytest.Field
	}{
		{reflect.TypeFor[Options](), []waytest.Field{
			{Name: "Grants", Type: "proxy.GrantSource"},
			{Name: "Hold", Type: "*hold.Gate"},
			{Name: "CA", Type: "*proxy.Authority"},
			{Name: "Idle", Type: "time.Duration"},
			{Name: "Watch", Type: "time.Duration"},
			{Name: "Log", Type: "*slog.Logger"},
			{Name: "Answers", Type: "*metrics.Counter"},
			{Name: "Dial", Type: "func(context.Context, string, string) (net.Conn, error)"},
			{Name: "Clock", Type: "clock.Clock"},
			{Name: "Resolve", Type: "func(context.Context, string) ([]netip.Addr, error)"},
			{Name: "UpstreamRoots", Type: "*x509.CertPool"},
			{Name: "DialAllow", Type: "[]string"},
			{Name: "ClusterRanges", Type: "[]netip.Prefix"},
			// Sends a bound host to its private destination whatever its way.
			{Name: "PrivateUpstreams", Type: "[]proxy.PrivateUpstream"},
			{Name: "KeepValues", Type: "bool"},
			// A control over every row; which rows keep their way under it is the row's
			// KeptUnderNoKind.
			{Name: "NoKind", Type: "bool"},
			// The table itself.
			{Name: "Ways", Type: "way.Table"},
		}},
		{reflect.TypeFor[Server](), []waytest.Field{
			{Name: "grants", Type: "proxy.GrantSource"},
			{Name: "hold", Type: "*hold.Gate"},
			{Name: "ca", Type: "*proxy.Authority"},
			{Name: "idle", Type: "time.Duration"},
			{Name: "watch", Type: "time.Duration"},
			{Name: "log", Type: "*slog.Logger"},
			{Name: "dial", Type: "func(context.Context, string, string) (net.Conn, error)"},
			{Name: "clock", Type: "clock.Clock"},
			{Name: "answers", Type: "*metrics.Counter"},
			{Name: "resolve", Type: "func(context.Context, string) ([]netip.Addr, error)"},
			{Name: "clusterRanges", Type: "[]netip.Prefix"},
			// Sends a bound host to its private destination whatever its way.
			{Name: "destinations", Type: "map[string]*proxy.destination"},
			{Name: "dialAllow", Type: "[]string"},
			{Name: "keepValues", Type: "bool"},
			// A control over every row (Options.NoKind).
			{Name: "noKind", Type: "bool"},
			{Name: "outer", Type: "*http.Server"},
			{Name: "inner", Type: "*http.Server"},
			{Name: "innerLn", Type: "*proxy.chanListener"},
			{Name: "upstream", Type: "*http.Transport"},
			{Name: "forward", Type: "*http.Transport"},
			{Name: "errorLog", Type: "*log.Logger"},
			{Name: "serveOne", Type: "sync.Once"},
			{Name: "conns", Type: "sync.Map"},
			{Name: "openMu", Type: "sync.Mutex"},
			{Name: "open", Type: "map[io.Closer]struct {}"},
			{Name: "valuesMu", Type: "sync.Mutex"},
			{Name: "values", Type: "map[string]*proxy.grantValues"},
			// The table itself.
			{Name: "ways", Type: "way.Table"},
		}},
		{reflect.TypeFor[connInfo](), []waytest.Field{
			{Name: "target", Type: "string"},
			{Name: "host", Type: "string"},
			{Name: "port", Type: "uint16"},
			{Name: "password", Type: "string"},
			{Name: "grant", Type: "requests.AirlockConnection"},
			{Name: "handledBy", Type: "string"},
			{Name: "cut", Type: "*proxy.cutConn"},
		}},
		{reflect.TypeFor[pair](), []waytest.Field{
			{Name: "name", Type: "string"},
			{Name: "slot", Type: "string"},
			// The binding's way name, which every request carries and the call line logs.
			{Name: "way", Type: "string"},
		}},
	} {
		t.Run(c.t.Name(), func(t *testing.T) {
			waytest.HoldsNoFieldOfOneWay(t, c.t, c.inventory, banned)
		})
	}
}
