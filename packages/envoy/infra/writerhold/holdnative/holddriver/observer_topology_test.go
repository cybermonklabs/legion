//go:build linux

package holddriver

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

// routeSecret stands for the route password the real launch renders into each route URL
// (stack.go). The URL is built at run time so the test keeps that credentialed shape.
const routeSecret = "unused"

func routeURL(host string) string {
	return "nats-route://route:" + routeSecret + "@" + host
}

func routesLine(hosts ...string) string {
	quoted := make([]string, len(hosts))
	for i, host := range hosts {
		quoted[i] = fmt.Sprintf("%q", routeURL(host))
	}
	return "routes: [" + strings.Join(quoted, ", ") + "]"
}

func literalConfig() string {
	return `{
  listen: "127.0.0.1:4222"
  client_advertise: "127.0.0.1:4222"
  cluster {
    listen: "127.0.0.1:6222"
    advertise: "127.0.0.1:6222"
    no_advertise: true
    ` + routesLine("127.0.0.1:6222") + `
  }
}`
}

// Each bad row changes the passing launch's client or route bind, advertisement,
// or client URL advertising. Ignoring the corresponding field admits that row.
func TestObserverTopologyChecksImmutableClientAndRouteConfiguration(t *testing.T) {
	t.Parallel()
	clients := map[string]struct{}{"127.0.0.1:4222": {}}
	routes := map[string]struct{}{"127.0.0.1:6222": {}}
	if err := literalTopologyConfig(literalConfig(), clients, routes); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, old, replacement string }{
		{"client hostname bind", `listen: "127.0.0.1:4222"`, `listen: "localhost:4222"`},
		{"client wildcard bind", `listen: "127.0.0.1:4222"`, `listen: "0.0.0.0:4222"`},
		{"client hostname advertisement", `client_advertise: "127.0.0.1:4222"`, `client_advertise: "localhost:4222"`},
		{"client outside advertisement", `client_advertise: "127.0.0.1:4222"`, `client_advertise: "127.0.0.2:4222"`},
		{"route hostname bind", `listen: "127.0.0.1:6222"`, `listen: "localhost:6222"`},
		{"route hostname advertisement", `advertise: "127.0.0.1:6222"`, `advertise: "localhost:6222"`},
		{"route outside advertisement", `advertise: "127.0.0.1:6222"`, `advertise: "127.0.0.2:6222"`},
		{"route hostname destination", `@127.0.0.1:6222`, `@localhost:6222`},
		{"client connect-URL advertising", `no_advertise: true`, `no_advertise: false`},
		{"TLS transport", `listen: "127.0.0.1:4222"`, `listen: "127.0.0.1:4222", tls { timeout: 1 }`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := literalTopologyConfig(strings.Replace(literalConfig(), row.old, row.replacement, 1), clients, routes); err == nil {
				t.Fatal("nonliteral or undeclared launch enabled observation")
			}
		})
	}
}

func TestObserverTopologyReadsEachVarzOnceBeforeEnabling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pass bool
	}{
		{"", true},
		{"no connect_urls", true},
		{"null connect_urls", true},
		{"empty connect_urls", true},
		{"hostname", false},
		{"outside", false},
		{"read failure", false},
		{"configuration", false},
		{"empty response", false},
		{"null response", false},
		{"wrong server_name", false},
		{"wrong port", false},
		{"missing server_name", false},
		{"missing port", false},
		{"foreign response", false},
		{"invalid JSON", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := map[string]int{}
			s := &stack{servers: []natsServerInfo{{name: "s0", clientPort: 4222, clusterPort: 6222, monitorPort: 8222}, {name: "s1", clientPort: 4223, clusterPort: 6223, monitorPort: 8223}}}
			base := strings.Replace(literalConfig(), routesLine("127.0.0.1:6222"), routesLine("127.0.0.1:6222", "127.0.0.1:6223"), 1)
			s.observerConfigs = []string{base, strings.ReplaceAll(strings.ReplaceAll(base, `listen: "127.0.0.1:4222"`, `listen: "127.0.0.1:4223"`), `listen: "127.0.0.1:6222"`, `listen: "127.0.0.1:6223"`)}
			if row.name == "configuration" {
				s.observerConfigs[0] = strings.Replace(base, `client_advertise: "127.0.0.1:4222"`, `client_advertise: "localhost:4222"`, 1)
			}
			s.httpClient = &http.Client{Transport: unenforcingReplicaMetricRead(func(req *http.Request) (string, error) {
				if s.authorization != nil {
					t.Error("observation enabled before /varz gate finished")
				}
				if _, ok := s.host.(dialobserve.Provider); ok {
					t.Error("host capability installed before /varz gate finished")
				}
				if req.URL.Path != "/varz" {
					t.Fatalf("unexpected path %s", req.URL.Path)
				}
				reads[req.URL.Host]++
				address := "127.0.0.1:4222"
				name, port := "s0", 4222
				if req.URL.Host == "127.0.0.1:8223" {
					name, port = "s1", 4223
					switch row.name {
					case "hostname":
						address = "localhost:4223"
					case "outside":
						address = "127.0.0.2:4223"
					case "read failure":
						return "", io.ErrUnexpectedEOF
					case "empty response":
						return "{}", nil
					case "null response":
						return "null", nil
					case "wrong server_name":
						name = "other"
					case "wrong port":
						port = 4333
					case "missing server_name":
						return `{"port":4223}`, nil
					case "missing port":
						return `{"server_name":"s1"}`, nil
					case "foreign response":
						name, port = "s0", 4222
					case "invalid JSON":
						return `{"server_name":`, nil
					default:
						address = "127.0.0.1:4223"
					}
				}
				connectURLs := fmt.Sprintf(`,"connect_urls":[%q]`, address)
				switch row.name {
				case "no connect_urls":
					connectURLs = ""
				case "null connect_urls":
					connectURLs = `,"connect_urls":null`
				case "empty connect_urls":
					connectURLs = `,"connect_urls":[]`
				}
				return fmt.Sprintf(`{"server_id":"N%s","server_name":%q,"version":"2.15.3","port":%d%s}`, name, name, port, connectURLs), nil
			})}
			err := s.enableAuthorizationObserver(t.Context())
			if row.pass {
				if err != nil || s.authorization == nil {
					t.Fatalf("literal topology not enabled: %v", err)
				}
				if provider, ok := s.host.(dialobserve.Provider); !ok || provider.DialObserver() == nil {
					t.Fatal("passing gate did not install per-host observer")
				}
			} else if err == nil || s.authorization != nil || s.host != nil {
				t.Fatalf("failed topology enabled observation: %v", err)
			}
			if row.name == "configuration" {
				if len(reads) != 0 {
					t.Fatal("invalid config was not rejected before monitoring")
				}
				return
			}
			if len(reads) != 2 || reads["127.0.0.1:8222"] != 1 || reads["127.0.0.1:8223"] != 1 {
				t.Fatalf("/varz reads=%v, want each exactly once", reads)
			}
		})
	}
}

func TestObserverTopologyChecksTheActualRenderedLaunch(t *testing.T) {
	t.Parallel()
	s := &stack{}
	for _, key := range []struct {
		create func() (nkeys.KeyPair, error)
		public *string
	}{
		{nkeys.CreateUser, &s.callout.servicePublic},
		{nkeys.CreateAccount, &s.callout.issuerPublic},
		{nkeys.CreateCurveKeys, &s.callout.xkeyPublic},
	} {
		pair, err := key.create()
		if err != nil {
			t.Fatal(err)
		}
		*key.public, err = pair.PublicKey()
		pair.Wipe()
		if err != nil {
			t.Fatal(err)
		}
	}
	natsConf, authConf, err := s.renderNATSConfig()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{`HOLD_NATS_SERVER_NAME="s0"`, `HOLD_NATS_CLIENT_ADDR="127.0.0.1:4222"`, `HOLD_NATS_MONITOR_ADDR="127.0.0.1:8222"`, `HOLD_NATS_CLUSTER_ADDR="127.0.0.1:6222"`, `HOLD_NATS_STORE_DIR="/unused"`, "HOLD_NATS_ROUTE_URLS=[" + fmt.Sprintf("%q", routeURL("127.0.0.1:6222")) + "]", fmt.Sprintf("HOLD_NATS_ROUTE_PASSWORD=%q", routeSecret)}
	resolved := resolvedObserverConfig(natsConf, authConf, env)
	if err := literalTopologyConfig(resolved, map[string]struct{}{"127.0.0.1:4222": {}}, map[string]struct{}{"127.0.0.1:6222": {}}); err != nil {
		t.Fatal(err)
	}
	bad := append([]string(nil), env...)
	bad[1] = `HOLD_NATS_CLIENT_ADDR="localhost:4222"`
	if err := literalTopologyConfig(resolvedObserverConfig(natsConf, authConf, bad), map[string]struct{}{"127.0.0.1:4222": {}}, map[string]struct{}{"127.0.0.1:6222": {}}); err == nil {
		t.Fatal("changed launch environment bypassed gate")
	}
}
