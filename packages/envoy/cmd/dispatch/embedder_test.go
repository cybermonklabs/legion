package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testAzureKey is the API key azureEmbedEnvironment sets, which no log line or refusal may carry.
const testAzureKey = "azure-key-value"

// azureEmbedEnvironment is a boot environment (signInEnvironment's) whose meaning search embeds
// through Azure with the key form of credential, with overrides applied; an override of "" leaves
// the variable empty, which is unset.
func azureEmbedEnvironment(overrides map[string]string) map[string]string {
	values := map[string]string{
		"DISPATCH_EMBEDDER":                      "azure",
		"DISPATCH_AZURE_EMBED_ENDPOINT":          "https://embed.example/models",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "300000",
		"DISPATCH_AZURE_EMBED_KEY":               testAzureKey,
	}
	for name, value := range overrides {
		values[name] = value
	}
	return signInEnvironment(values)
}

// azureFederated is the Azure sign-in the embedder and the answerer share, which whichever of
// them is azure reads.
var azureFederated = map[string]string{
	"DISPATCH_AZURE_TENANT_ID":            "tenant-id",
	"DISPATCH_AZURE_CLIENT_ID":            "client-id",
	"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "/var/run/secrets/azure-federation/token",
}

// azureKeyless is the keyless form of Azure credential, in place of azureEmbedEnvironment's key.
var azureKeyless = withOverrides(azureFederated, map[string]string{"DISPATCH_AZURE_EMBED_KEY": ""})

// withOverrides is base with overrides applied over it, base itself unchanged.
func withOverrides(base, overrides map[string]string) map[string]string {
	values := map[string]string{}
	for name, value := range base {
		values[name] = value
	}
	for name, value := range overrides {
		values[name] = value
	}
	return values
}

// capturedLog sends the default logger to the returned buffer for the rest of the test.
func capturedLog(t *testing.T) *markedLog {
	t.Helper()
	var logged markedLog
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	return &logged
}

// azureEmbedderFor is the embedder newEmbedder builds for azureEmbedEnvironment(overrides).
func azureEmbedderFor(t *testing.T, overrides map[string]string) embed.Embedder {
	t.Helper()
	embedder, err := newEmbedder(context.Background(), resolveWith(t, azureEmbedEnvironment(overrides)).Embedder)
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	return embedder
}

// Meaning search's place is checked whole at boot: each shape newEmbedder could not build, or a
// setting it would silently ignore, refuses, naming the setting and never the key.
func TestResolveBootConfigRefusesEveryEmbedderShapeItCannotUse(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	blank := writeFile(t, "blank-key", " \n")
	endpoint := func(value string) map[string]string {
		return azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": value})
	}
	quota := func(value string) map[string]string {
		return azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": value})
	}
	const endpointShape = "(expected an absolute https URL with a host and no query or fragment, the base URL the embeddings route is appended to)"
	// withheld is how a refusal quotes an endpoint redact.URL does not print: one with no scheme or
	// no host, since such a value could hold a credential no check can find.
	const withheld = `="` + redact.NotPrinted + `" ` + endpointShape
	// queried is the refusal of a query or a fragment, which credentialURLRefusal names by the
	// setting alone, as it does a user name, a password and an "@" past the host.
	const queried = "DISPATCH_AZURE_EMBED_ENDPOINT cannot be read: it holds a query or a fragment, which an endpoint's URL has none of"
	const quotaShape = "(expected a positive integer, the deployment's tokens-per-minute quota)"
	type refusal struct {
		name   string
		env    map[string]string
		naming []string
	}
	cases := []refusal{
		{"an unknown place", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "openai"}),
			[]string{`DISPATCH_EMBEDDER="openai" (expected bedrock or azure)`}},
		{"a place in capitals", azureEmbedEnvironment(map[string]string{"DISPATCH_EMBEDDER": "Azure"}),
			[]string{`DISPATCH_EMBEDDER="Azure" (expected bedrock or azure)`}},
		{"azure without an endpoint", endpoint(""),
			[]string{"DISPATCH_AZURE_EMBED_ENDPOINT is required when DISPATCH_EMBEDDER is azure"}},
		{"a plain-http endpoint", endpoint("http://embed.example/models"),
			[]string{`DISPATCH_AZURE_EMBED_ENDPOINT="http://embed.example/models" ` + endpointShape}},
		{"a relative endpoint", endpoint("embed.example/models"),
			[]string{"DISPATCH_AZURE_EMBED_ENDPOINT" + withheld}},
		{"an endpoint with no host", endpoint("https:///models"),
			[]string{"DISPATCH_AZURE_EMBED_ENDPOINT" + withheld}},
		{"an endpoint with a query", endpoint("https://embed.example/models?api-version=2024-05-01-preview"),
			[]string{queried}},
		{"an endpoint with an empty query", endpoint("https://embed.example/models?"),
			[]string{queried}},
		{"an endpoint with a fragment", endpoint("https://embed.example/models#embeddings"),
			[]string{queried}},
		{"azure without a quota", quota(""),
			[]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE is required when DISPATCH_EMBEDDER is azure"}},
		{"a zero quota", quota("0"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="0" ` + quotaShape}},
		{"a negative quota", quota("-300000"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="-300000" ` + quotaShape}},
		{"a fractional quota", quota("1.5"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="1.5" ` + quotaShape}},
		{"a quota that is not a number", quota("300k"), []string{`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="300k" ` + quotaShape}},
		{"both credential forms", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_EMBED_KEY": testAzureKey})),
			[]string{"DISPATCH_EMBEDDER=azure takes one credential, and both are set", "DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE set"}},
		{"the key and part of the keyless sign-in", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_CLIENT_ID": "client-id"}),
			[]string{"DISPATCH_EMBEDDER=azure takes one credential, and both are set", "DISPATCH_AZURE_CLIENT_ID set"}},
		{"neither credential form", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": ""}),
			[]string{"DISPATCH_EMBEDDER=azure needs a credential: the key (DISPATCH_AZURE_EMBED_KEY_FILE or DISPATCH_AZURE_EMBED_KEY), or the keyless sign-in (DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE)"}},
		{"a tenant alone", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": "", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})),
			[]string{"the keyless Azure sign-in needs DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE: DISPATCH_AZURE_TENANT_ID set, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing"}},
		{"the keyless sign-in without its token file", azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})),
			[]string{"DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID set, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing"}},
		{"an unreadable key file", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": "", "DISPATCH_AZURE_EMBED_KEY_FILE": missing}),
			[]string{"DISPATCH_AZURE_EMBED_KEY_FILE names a file that cannot be read (it does not exist), and DISPATCH_AZURE_EMBED_KEY is not read in its place"}},
		{"a blank key file beside a bare key", azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": blank}),
			[]string{"DISPATCH_AZURE_EMBED_KEY_FILE names a file that is empty, and DISPATCH_AZURE_EMBED_KEY is not read in its place"}},
	}
	// Every DISPATCH_AZURE_EMBED_ variable, a _FILE form included, is refused under Bedrock,
	// whether DISPATCH_EMBEDDER says so or is unset.
	for _, variable := range []string{
		"DISPATCH_AZURE_EMBED_ENDPOINT", "DISPATCH_AZURE_EMBED_DEPLOYMENT", "DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", "DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE",
	} {
		cases = append(cases,
			refusal{variable + " under the default", signInEnvironment(map[string]string{variable: "x"}),
				[]string{variable + " set, but DISPATCH_EMBEDDER is unset, which is bedrock: the DISPATCH_AZURE_EMBED_* settings are read only with DISPATCH_EMBEDDER=azure"}},
			refusal{variable + " under bedrock", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock", variable: "x"}),
				[]string{variable + " set, but DISPATCH_EMBEDDER is bedrock"}},
		)
	}
	// The shared sign-in is refused only where neither model service is on Azure: a Bedrock
	// embedder beside an Azure answerer reads all three. The three are the reader's own rows,
	// in table order, which an empty environment leaves wholly missing, so no list here can
	// drift from the one the resolvers walk.
	for _, variable := range readAzureSignIn(envGetter(nil)).missing {
		cases = append(cases,
			refusal{variable + " with neither place azure", signInEnvironment(map[string]string{variable: "x"}),
				[]string{variable + " set, but neither DISPATCH_EMBEDDER nor DISPATCH_ANSWERER is azure and no model group's kind is azure: the shared Azure sign-in is read by the embedder or the answerer that is azure, and by each azure model group"}},
			refusal{variable + " under bedrock", signInEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock", variable: "x"}),
				[]string{variable + " set, but neither DISPATCH_EMBEDDER nor DISPATCH_ANSWERER is azure"}},
		)
	}
	cases = append(cases, refusal{"the whole Azure configuration under bedrock", azureEmbedEnvironment(map[string]string{"DISPATCH_EMBEDDER": "bedrock"}),
		[]string{"DISPATCH_AZURE_EMBED_ENDPOINT, DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE, DISPATCH_AZURE_EMBED_KEY set, but DISPATCH_EMBEDDER is bedrock"}})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveBootConfig(envGetter(tc.env))
			if err == nil {
				t.Fatalf("resolveBootConfig: no error, want a refusal naming %q", tc.naming)
			}
			for _, want := range tc.naming {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to name %q", err, want)
				}
			}
			if strings.Contains(err.Error(), testAzureKey) {
				t.Errorf("err = %v carries the key", err)
			}
		})
	}
}

// A deployment that sets nothing new boots Bedrock exactly as before: with no AWS region, meaning
// search is off with the warning it always logged, never a refusal; with one, the Bedrock client.
func TestNewEmbedderBuildsBedrockWhenNothingNewIsSet(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault); and it sets
	// environment variables for the whole process.
	boot := resolveWith(t, nil)
	if boot.Embedder != (embedderConfig{Place: embed.PlaceBedrock}) {
		t.Fatalf("Embedder = %+v, want Bedrock and nothing else", boot.Embedder)
	}
	if explicit := resolveWith(t, map[string]string{"DISPATCH_EMBEDDER": " bedrock "}); explicit.Embedder != boot.Embedder {
		t.Errorf("DISPATCH_EMBEDDER=bedrock: Embedder = %+v, want the default's %+v", explicit.Embedder, boot.Embedder)
	}
	noFile := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_CONFIG_FILE", noFile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", noFile)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_REGION", "")

	logged := capturedLog(t)
	embedder, err := newEmbedder(context.Background(), boot.Embedder)
	if err != nil || embedder != nil {
		t.Fatalf("no AWS region: newEmbedder = %v, %v, want no embedder and no error", embedder, err)
	}
	if !strings.Contains(logged.String(), `level=WARN msg="dispatch: meaning search unavailable" error="embed: needs an AWS region`) {
		t.Errorf("no AWS region: logged %q, want the meaning-search-unavailable warning", logged.String())
	}

	t.Setenv("AWS_REGION", "us-east-1")
	logged.Reset()
	embedder, err = newEmbedder(context.Background(), boot.Embedder)
	if err != nil || embedder == nil || embedder.Identity() != embed.BedrockModel {
		t.Fatalf("AWS_REGION set: newEmbedder = %v, %v, want the Bedrock client of %s", embedder, err, embed.BedrockModel)
	}
	if logged.Len() != 0 {
		t.Errorf("AWS_REGION set: logged %q, want nothing", logged.String())
	}
}

// Either Azure credential builds the Azure client, named by the endpoint's host and the
// deployment, and logs one line naming the place and the identity, never the key.
func TestNewEmbedderBuildsAzureFromEitherCredential(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	for credential, env := range map[string]map[string]string{
		"key":     azureEmbedEnvironment(nil),
		"keyless": azureEmbedEnvironment(azureKeyless),
	} {
		t.Run(credential, func(t *testing.T) {
			logged := capturedLog(t)
			embedder, err := newEmbedder(context.Background(), resolveWith(t, env).Embedder)
			if err != nil {
				t.Fatalf("newEmbedder: %v", err)
			}
			if _, ok := embedder.(*embed.AzureClient); !ok {
				t.Fatalf("newEmbedder built %T, want *embed.AzureClient", embedder)
			}
			const identity = "azure:embed.example/embed-v-4-0"
			if got := embedder.Identity(); got != identity {
				t.Errorf("Identity() = %q, want %q", got, identity)
			}
			if got := embedder.Limits().BackgroundTokensPerMinute; got != 200_000 {
				t.Errorf("BackgroundTokensPerMinute = %d, want two thirds of the 300,000 quota", got)
			}
			want := `level=INFO msg="dispatch: meaning search embeds through Azure AI Foundry" place=azure identity=` + identity + " credential=" + credential + "\n"
			if line := logged.String(); !strings.HasSuffix(line, want) || strings.Count(line, "\n") != 1 || strings.Contains(line, testAzureKey) {
				t.Errorf("logged %q, want the one line %q", line, want)
			}
		})
	}
}

// With DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT set, the hedge client newQueryHedge builds beside the
// primary sends a query's second call to that deployment, on the primary's endpoint with the
// primary's key: the two calls' bodies name the two deployments. The stand-in for Azure serves
// plain http, which NewAzure takes and boot refuses, so the test points the resolved settings at it
// once they have passed boot; it answers neither call until both have come, so the one FirstOf does
// not take has been sent before FirstOf ends it.
func TestTheHedgeDeploymentTakesAQuerysSecondCall(t *testing.T) {
	t.Parallel()
	type request struct{ model, key string }
	requests := make(chan request, 2)
	both := make(chan struct{})
	var arrived atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests <- request{model: body.Model, key: r.Header.Get("api-key")}
		if arrived.Add(1) == 2 {
			close(both)
		}
		<-both
		vector := make([]float32, embed.Dimension)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "embedding": vector}}})
	}))
	t.Cleanup(server.Close)
	cfg := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": "eval-embed-v-4-0"})).Embedder
	cfg.AzureEndpoint = server.URL + "/models"
	primary, err := newEmbedder(context.Background(), cfg)
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	hedge := newQueryHedge(cfg, primary)
	if hedge == nil {
		t.Fatal("newQueryHedge built no hedge client with DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT set")
	}
	if _, err := embed.FirstOf(primary, hedge).Embed(t.Context(), []string{"sextant"}, embed.InputQuery); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	var models []string
	for range 2 {
		sent := testwait.Receive(t, "each of the query's two calls to reach the stand-in", requests)
		if sent.key != testAzureKey {
			t.Errorf("the call to %s sent the key %q, want the primary's", sent.model, sent.key)
		}
		models = append(models, sent.model)
	}
	slices.Sort(models)
	if want := []string{"embed-v-4-0", "eval-embed-v-4-0"}; !slices.Equal(models, want) {
		t.Errorf("the query's two calls named %v, want %v", models, want)
	}
}

// The keep-warm runs from the command (startKeepWarm), on the clock it is given, only while
// DISPATCH_EMBED_KEEP_WARM_INTERVAL is on, and calls the one deployment
// DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT names, once each interval the endpoint's host goes with no
// call: in warm-same the primary's, and in warm-other the hedge deployment's, the other deployment
// of the two never called. Off, the default, it arms nothing, the stand-in has no call however far
// the clock moves, and its wait returns at once; on, its wait returns once its context ends. It is
// handed the client alone, nothing of the API, so its calls are in no search record and hold no
// meaning slot. That a failed call holds the next off for a full interval, and that any other call
// to the host restarts the interval, embed.KeepWarm's own tests show.
func TestTheKeepWarmCallsItsOneNamedDeploymentOnlyWhileItIsOn(t *testing.T) {
	t.Parallel()
	const interval = 30 * time.Second
	for arm, tc := range map[string]struct {
		overrides map[string]string
		want      string
	}{
		"warm-same": {overrides: map[string]string{"DISPATCH_EMBED_KEEP_WARM_INTERVAL": interval.String()}, want: "embed-v-4-0"},
		"warm-other": {overrides: map[string]string{
			"DISPATCH_EMBED_KEEP_WARM_INTERVAL": interval.String(), "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT": "eval-embed-v-4-0",
		}, want: "eval-embed-v-4-0"},
		"off": {},
	} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			called := make(chan string, 16)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model string `json:"model"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				called <- body.Model
				vector := make([]float32, embed.Dimension)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "embedding": vector}}})
			}))
			t.Cleanup(server.Close)
			hedged := map[string]string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT": "eval-embed-v-4-0"}
			cfg := resolveWith(t, azureEmbedEnvironment(withOverrides(hedged, tc.overrides))).Embedder
			cfg.AzureEndpoint = server.URL + "/models"
			primary, err := newEmbedder(t.Context(), cfg)
			if err != nil {
				t.Fatalf("newEmbedder: %v", err)
			}
			start := time.Now()
			fake := clocktest.New(start)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wait := startKeepWarm(ctx, fake, cfg.KeepWarmInterval, newKeepWarmTarget(cfg, primary))
			if tc.want == "" {
				testwait.Returns(t, "the wait of a keep-warm that is off to return at once", wait)
				for range 20 {
					fake.Advance(interval)
				}
				if armed := fake.Armed(); len(armed) != 0 || len(called) != 0 {
					t.Fatalf("with the keep-warm off, the clock holds the waits %v and the stand-in had %d calls, want none of either", armed, len(called))
				}
				return
			}
			for round := 1; round <= 2; round++ {
				due := start.Add(time.Duration(round) * interval)
				fake.AwaitArmedAt(t, "the keep-warm's wait for an idle interval", due)
				fake.Set(due)
				if got := testwait.Receive(t, "the keep-warm call", called); got != tc.want {
					t.Errorf("idle interval %d's keep-warm call named %s, want %s alone", round, got, tc.want)
				}
			}
			fake.AwaitArmedAt(t, "the keep-warm's wait once its calls ended", start.Add(3*interval))
			if len(called) != 0 {
				t.Errorf("over two idle intervals the stand-in had %d calls beside one keep-warm call each, want none", len(called))
			}
			cancel()
			testwait.Returns(t, "the keep-warm to return once its context ended", wait)
		})
	}
}

// The real command builds its keep-warm client, starts it with the router and
// cancels an in-flight call during shutdown. The stand-in uses TLS so boot
// validates the endpoint exactly as it does for an Azure deployment.
func TestServerKeepWarmLifecycle(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		name := "off"
		if enabled {
			name = "on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			calls := make(chan string, 4)
			canceled := make(chan struct{}, 4)
			release := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model string   `json:"model"`
					Input []string `json:"input"`
					Type  string   `json:"input_type"`
				}
				if r.Method != http.MethodPost || r.URL.Path != "/models/embeddings" || r.Header.Get("api-key") != testAzureKey {
					t.Errorf("unexpected embedding request method, path or credential")
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode embedding request: %v", err)
					return
				}
				if body.Type != "query" {
					data := make([]map[string]any, len(body.Input))
					for i := range data {
						vector := make([]float32, embed.Dimension)
						vector[0] = 1
						data[i] = map[string]any{"index": i, "embedding": vector}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
					return
				}
				calls <- body.Model
				select {
				case <-r.Context().Done():
					canceled <- struct{}{}
				case <-release:
				}
			}))
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(release) })
			cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
			certFile := writeFile(t, "embed-test-ca.pem", string(cert))
			env := map[string]string{
				"DISPATCH_EMBEDDER":                      "azure",
				"DISPATCH_AZURE_EMBED_ENDPOINT":          server.URL + "/models",
				"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "300000",
				"DISPATCH_AZURE_EMBED_KEY":               testAzureKey,
				"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT":  "eval-embed-v-4-0",
				"SSL_CERT_FILE":                          certFile,
			}
			if enabled {
				env["DISPATCH_EMBED_KEEP_WARM_INTERVAL"] = "1s"
				env["DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT"] = "eval-embed-v-4-0"
			}
			database := storetest.Open(t)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: env})
			process.waitHealthy(t)
			if enabled {
				if got := testwait.Receive(t, "the server's keep-warm call", calls); got != "eval-embed-v-4-0" {
					t.Errorf("keep-warm called deployment %q, want eval-embed-v-4-0", got)
				}
				select {
				case <-canceled:
					t.Fatal("keep-warm call ended before shutdown")
				default:
				}
			} else {
				select {
				case got := <-calls:
					t.Fatalf("keep-warm is off but called %q", got)
				case <-time.After(2500 * time.Millisecond):
				}
			}
			process.Terminate(t)
			if enabled {
				testwait.Receive(t, "shutdown to cancel the in-flight keep-warm", canceled)
			}
			process.WaitExit(t, "SIGTERM")
			select {
			case got := <-calls:
				t.Errorf("unexpected additional embedding call to %q", got)
			default:
			}
		})
	}
}

// The dev embedder embeds by hashing words, so a deployment that set it would answer meaning
// search with vectors that mean nothing and never know: it is read only by a local harness,
// which is what DISPATCH_DEV_SIGNIN=1 marks, and it reads no setting of a model service.
func TestTheDevEmbedderNeedsDevSignIn(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"},
		"DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1")
	refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "yes"},
		`DISPATCH_DEV_EMBEDDER="yes" (expected 1 or unset)`)
	for _, beside := range []map[string]string{
		{"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models"},
		{"DISPATCH_EMBEDDER": "bedrock"},
		{"DISPATCH_AZURE_EMBED_KEY": testAzureKey},
	} {
		overrides := withOverrides(beside, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"})
		if _, err := resolveBootConfig(devSignInEnvironment(overrides)); err == nil ||
			!strings.Contains(err.Error(), "set, but DISPATCH_DEV_EMBEDDER=1: the dev embedder calls no model service and reads no setting of one") {
			t.Errorf("resolveBootConfig(%v) = %v, want a refusal naming the settings beside it", overrides, err)
		}
	}

	boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
	if err != nil || boot.Embedder != (embedderConfig{Place: embed.PlaceDev}) {
		t.Fatalf("under dev sign-in: Embedder = %+v, %v; want the dev place and nothing else", boot.Embedder, err)
	}
	logged := capturedLog(t)
	embedder, err := newEmbedder(context.Background(), boot.Embedder)
	if err != nil {
		t.Fatalf("newEmbedder: %v", err)
	}
	if _, ok := embedder.(*embed.DevClient); !ok {
		t.Fatalf("newEmbedder built %T, want *embed.DevClient", embedder)
	}
	if place, _ := embed.IdentityPlace(embedder.Identity()); place != embed.PlaceDev {
		t.Errorf("Identity() = %q, which names the place %q, not %q", embedder.Identity(), place, embed.PlaceDev)
	}
	if line := logged.String(); !strings.Contains(line, "place=dev identity="+embedder.Identity()) || !strings.Contains(line, "level=WARN") {
		t.Errorf("logged %q, want one warning naming the place and the identity", line)
	}
}
