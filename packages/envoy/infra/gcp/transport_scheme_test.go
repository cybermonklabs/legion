package gcp_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

// The bus's witness of a lost connection is prompt on plain TCP, which every first-party generated
// deployment uses; under TLS a close can lag a drop by close_notify's write deadline, 5 s
// (internal/bus severableDialer). The rows here hold the GCP generators to that scope: every NATS
// URL they emit names nats://, and every NATS configuration they write holds no tls block and asks
// nats-server for no TLS by flag. Each row also turns what the generator emitted into its TLS form,
// the scheme to tls:// or a tls block added, and shows the check failing on it, so the check is
// one that can fail. A deployment that supplies a tls:// URL stays valid
// (TestASuppliedTLSURLStaysValidForDispatch): these rows bound what envoy-infra writes, they do
// not ban TLS.

// transportPlainURLs is nil when every URL of list, one URL or a comma-separated NATS_URLS value,
// names the nats scheme, plain TCP. A URL naming tls, ws, wss or no scheme at all is refused by
// position and scheme: nats.go dials tls:// and wss:// over TLS (nats.go setupServerPool).
func transportPlainURLs(list string) error {
	if strings.TrimSpace(list) == "" {
		return errors.New("no URL to check")
	}
	for i, raw := range strings.Split(list, ",") {
		scheme, _, found := strings.Cut(strings.TrimSpace(raw), "://")
		if !found {
			return fmt.Errorf("URL %d (%q) names no scheme, where every first-party URL names nats://", i, raw)
		}
		if !strings.EqualFold(scheme, "nats") {
			return fmt.Errorf("URL %d (%q) names %s://, where every first-party URL names nats:// (plain TCP)", i, raw, scheme)
		}
	}
	return nil
}

// transportToTLS is list with each URL's scheme turned to tls://, what a generator that emitted
// TLS would write.
func transportToTLS(list string) string {
	urls := strings.Split(list, ",")
	for i, raw := range urls {
		if _, rest, found := strings.Cut(raw, "://"); found {
			urls[i] = "tls://" + rest
		}
	}
	return strings.Join(urls, ",")
}

// transportNoTLSBlock is nil when text, a nats-server configuration, parses as nats-server parses
// one (conf.Parse) and holds no tls block at any depth: not at the top, which asks every client
// for TLS, nor in a websocket, leafnodes, cluster, gateway or mqtt block.
func transportNoTLSBlock(text string) error {
	parsed, err := conf.Parse(text)
	if err != nil {
		return fmt.Errorf("the configuration does not parse: %w", err)
	}
	if at := transportTLSKeyAt(parsed, ""); at != "" {
		return fmt.Errorf("the configuration holds a tls block at %s, where no first-party configuration asks for TLS", at)
	}
	return nil
}

// transportTLSKeyAt is the path, under at, of the first key named tls, in any case, that v holds
// at any depth (websocket.tls, say), or "" for none.
func transportTLSKeyAt(v any, at string) string {
	switch v := v.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			path := key
			if at != "" {
				path = at + "." + key
			}
			if strings.EqualFold(key, "tls") {
				return path
			}
			if found := transportTLSKeyAt(v[key], path); found != "" {
				return found
			}
		}
	case []any:
		for i, item := range v {
			if found := transportTLSKeyAt(item, fmt.Sprintf("%s[%d]", at, i)); found != "" {
				return found
			}
		}
	}
	return ""
}

// transportTLSBlock is the block a configuration that asked for TLS would carry.
const transportTLSBlock = "\ntls {\n  cert_file: \"/etc/nats/tls/cert.pem\"\n  key_file: \"/etc/nats/tls/key.pem\"\n}\n"

// transportNoTLSFlags is nil when no argument of args is a nats-server TLS flag (--tls, --tlscert,
// --tlskey, --tlscacert, --tlsverify, with one dash or two, and with a value after = or not).
func transportNoTLSFlags(args []string) error {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if strings.HasPrefix(strings.ToLower(name), "tls") {
			return fmt.Errorf("argument %d (%q) asks nats-server for TLS", i, arg)
		}
	}
	return nil
}

// transportTLSFlags are the arguments a nats-server launched for TLS would carry.
var transportTLSFlags = []string{"--tls", "--tlscert=/etc/nats/tls/cert.pem", "--tlskey=/etc/nats/tls/key.pem"}

// transportRequirePlainURL holds url, what the generator emitted at site, to nats://, and shows the
// check failing on url with its scheme turned to tls://, logging the failure.
func transportRequirePlainURL(t *testing.T, site, url string) {
	t.Helper()
	if err := transportPlainURLs(url); err != nil {
		t.Errorf("%s emits %q: %v", site, url, err)
	}
	mutated := transportToTLS(url)
	err := transportPlainURLs(mutated)
	if err == nil {
		t.Errorf("%s: the check passed %q, the emitted URL with its scheme turned to tls://", site, mutated)
		return
	}
	t.Logf("%s: the check fails the emitted URL turned to tls://: %v", site, err)
}

// transportRequireNoTLSBlock holds text, the configuration the generator wrote at site, to no tls
// block, and shows the check failing on text with a tls block added, logging the failure.
func transportRequireNoTLSBlock(t *testing.T, site, text string) {
	t.Helper()
	if err := transportNoTLSBlock(text); err != nil {
		t.Errorf("%s: %v", site, err)
	}
	err := transportNoTLSBlock(text + transportTLSBlock)
	if err == nil {
		t.Errorf("%s: the check passed the written configuration with a tls block added", site)
		return
	}
	t.Logf("%s: the check fails the written configuration with a tls block added: %v", site, err)
}

// transportRequireNoTLSFlags holds args, nats-server's arguments the generator wrote at site, to no
// TLS flag, and shows the check failing on args with TLS flags added, logging the failure.
func transportRequireNoTLSFlags(t *testing.T, site string, args []string) {
	t.Helper()
	if len(args) == 0 {
		t.Errorf("%s: no nats-server argument was read, so the check has nothing to hold", site)
		return
	}
	if err := transportNoTLSFlags(args); err != nil {
		t.Errorf("%s: %v", site, err)
	}
	err := transportNoTLSFlags(slices.Concat(args, transportTLSFlags))
	if err == nil {
		t.Errorf("%s: the check passed the written arguments with %q added", site, transportTLSFlags)
		return
	}
	t.Logf("%s: the check fails the written arguments with TLS flags added: %v", site, err)
}

// transportUnitArgs is what follows image on the ExecStart line of unit, a systemd unit that runs
// image with docker: the container's arguments.
func transportUnitArgs(t *testing.T, unit, image string) []string {
	t.Helper()
	for line := range strings.Lines(unit) {
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		if _, args, found := strings.Cut(strings.TrimSpace(line), " "+image+" "); found {
			return strings.Fields(args)
		}
	}
	t.Fatalf("no ExecStart line of the unit runs %s:\n%s", image, unit)
	return nil
}

// transportUnitEnv is the value the ExecStart line of unit gives name with docker run's -e.
func transportUnitEnv(t *testing.T, unit, name string) string {
	t.Helper()
	for field := range strings.FieldsSeq(unit) {
		if value, found := strings.CutPrefix(field, name+"="); found {
			return value
		}
	}
	t.Fatalf("the unit sets no %s:\n%s", name, unit)
	return ""
}

// TestTheVMHubEmitsPlainNATSAndNoTLS: gcp:NatsHub's natsUrl output (natshub.go, NewNatsHub's
// nats://<hostname>:4222), the NATS_URLS its own listener's unit dials (cloudconfig.go, localNATS),
// the nats-server configuration its VM writes (natshub.go's newSettings, natsConf: the rendered
// authorization under its header) and the arguments nats.service starts nats-server with: each
// URL names nats://, the configuration holds no tls block and the arguments ask for no TLS. Each
// check fails on what the generator emitted turned to TLS. It fails on a generator that emits
// tls://, writes a tls block or starts nats-server with a TLS flag.
func TestTheVMHubEmitsPlainNATSAndNoTLS(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	var natsURL string
	_, err := run(t, args, func(h *gcp.NatsHub) { natsURL = await(t, h.NatsUrl) }, true)
	require.NoError(t, err)
	transportRequirePlainURL(t, "gcp:NatsHub's natsUrl", natsURL)

	doc, _, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)
	listener := fileOf(t, doc, "/etc/systemd/system/envoy-listener.service")
	transportRequirePlainURL(t, "the hub listener's NATS_URLS", transportUnitEnv(t, listener, "NATS_URLS"))
	transportRequireNoTLSBlock(t, "the hub's /etc/nats/nats-server.conf", fileOf(t, doc, "/etc/nats/nats-server.conf"))
	transportRequireNoTLSFlags(t, "nats.service's nats-server arguments",
		transportUnitArgs(t, fileOf(t, doc, "/etc/systemd/system/nats.service"), args.NatsImage))
}

// TestTheClusteredHubEmitsPlainNATSAndNoTLS: gcp:ClusteredNatsHub's serviceUrl (clusteredhub.go,
// the client Service's nats://<service>.<namespace>.svc.cluster.local:4222) and tailnetNatsUrl
// (the tailnet Service's nats://<name>.<tailnet>:4222) name nats://; the chart's values
// (clusteredhub_kube.go: the nats client port alone, and a config with no tls entry, so the chart
// renders its default of no TLS) hold no tls key at any depth; and auth.conf, which the chart's
// nats.conf includes, holds no tls block. Each check fails on what the generator emitted turned to
// TLS: the URL's scheme to tls://, a tls entry under the chart's config.nats (the chart's own switch
// for client TLS), a tls block in auth.conf. It fails on a generator that emits any of those.
func TestTheClusteredHubEmitsPlainNATSAndNoTLS(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	var serviceURL string
	var tailnetURL *string
	m, err := runClustered(t, "example-clustered-hub", args, func(h *gcp.ClusteredNatsHub) {
		serviceURL = awaitAny(t, h.ServiceUrl).(string)
		tailnetURL = awaitAny(t, h.TailnetNatsUrl).(*string)
	})
	require.NoError(t, err)
	transportRequirePlainURL(t, "gcp:ClusteredNatsHub's serviceUrl", serviceURL)
	if tailnetURL == nil {
		t.Errorf("gcp:ClusteredNatsHub with a tailnet entry emits no tailnetNatsUrl")
	} else {
		transportRequirePlainURL(t, "gcp:ClusteredNatsHub's tailnetNatsUrl", *tailnetURL)
	}

	values := chartValues(t, m)
	if at := transportTLSKeyAt(values, ""); at != "" {
		t.Errorf("gcp:ClusteredNatsHub: the chart's values hold a tls entry at %s, where no first-party hub asks the chart for TLS", at)
	}
	mutated := chartValues(t, m)
	config, ok := mutated["config"].(map[string]any)
	require.True(t, ok, "the chart's values carry a config map: %v", mutated["config"])
	config["nats"] = map[string]any{"tls": map[string]any{"enabled": true, "secretName": "envoy-nats-tls"}}
	at := transportTLSKeyAt(mutated, "")
	if at == "" {
		t.Errorf("gcp:ClusteredNatsHub: the check passed the chart's values with config.nats.tls added")
	} else {
		t.Logf("gcp:ClusteredNatsHub: the check fails the chart's values with config.nats.tls added: they hold a tls entry at %s", at)
	}

	settings, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	transportRequireNoTLSBlock(t, "gcp:ClusteredNatsHub's auth.conf", settings.AuthConf)
}

// TestASuppliedTLSURLStaysValidForDispatch: the rows above bound what envoy-infra writes, not what
// a deployment may supply. gcp:Dispatch's natsUrl is a URL its caller supplies (dispatch_kube.go,
// natsURL, checked by the listener environment's render), and a tls:// or wss:// one renders the
// listener's environment with no refusal and registers the component, exactly as a nats:// one
// does: the bus serves such a URL over TLS (internal/bus, "a URL a deployment supplies"). It fails
// on a generator that refuses a supplied TLS URL, which would turn the scope check into a ban.
func TestASuppliedTLSURLStaysValidForDispatch(t *testing.T) {
	t.Parallel()
	for _, url := range []string{
		"tls://example-hub.example-tailnet.ts.net:4222",
		"wss://example-hub.example-tailnet.ts.net:443",
		"nats://example-hub.example-tailnet.ts.net:4222",
	} {
		t.Run(url, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, gcp.DispatchListenerEnvError("example-dispatch", url), "the listener's environment refused a supplied natsUrl")
			args := dispatchArgs()
			args.NatsUrl = pulumi.String(url)
			_, err := runDispatch(t, args, true)
			require.NoError(t, err, "gcp:Dispatch refused a supplied natsUrl")
		})
	}
}
