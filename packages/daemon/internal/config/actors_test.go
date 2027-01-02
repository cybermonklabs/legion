package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const actorsBlock = `runtime:
  actors:
    api_address: https://substrate.internal.example:8443
    api_token_file: /var/run/secrets/substrate-api/token
    issue_template: legion-issue
    controller_template: legion-controller
    worker_stream_host: stream.demo.legion.internal
    worker_stream_ca_file: /etc/legion/worker-stream-ca.pem
    session_dsn_file: /var/run/legion/session-store/dsn
    daemon_session_dsn_file: /etc/legion/actor-store/dsn
    env:
      PI_CONFIG_FILES: /etc/legion/operator.json
      LEGION_MODEL_ROUTE: gateway
    actor_token_issuers:
      - url: https://issuer.staging.example
        ca_file: /etc/legion/issuer-ca.pem
      - url: https://issuer.prod.example
    token_routes:
      launcher: https://launcher-token.internal
      model_gateway: https://model-token.internal
      cipher: https://cipher-token.internal:8443
    egress:
      envoy_wss: envoy.internal
      envoy_listener: envoy-http.internal:8080
      dispatch: dispatch.internal
      cipher_api: cipher.internal:8443
      cipher_airlock: airlock.internal:9443
      session_store: pooler.internal:6432
      google_apis: [storage.googleapis.com]
      build_endpoints: [build.cluster.internal]
`

const actorsIssuers = `    actor_token_issuers:
      - url: https://issuer.staging.example
        ca_file: /etc/legion/issuer-ca.pem
      - url: https://issuer.prod.example
`

// actorsTLS serves the daemon's API on TLS, which runtime actors needs: each actor's launcher dials
// the worker stream over WSS.
const actorsTLS = `daemon_url: https://legion.demo.internal
tls_cert_file: /etc/legion/tls/tls.crt
tls_key_file: /etc/legion/tls/tls.key
`

func actorsFile(t *testing.T, old, new string) string {
	t.Helper()
	if old == "" {
		return actorsTLS + minimalFile + actorsBlock
	}
	if !strings.Contains(actorsBlock, old) {
		t.Fatalf("the actors block holds no %q to replace", old)
	}
	return actorsTLS + minimalFile + strings.Replace(actorsBlock, old, new, 1)
}

func TestTheActorsBlockReadsEveryKey(t *testing.T) {
	t.Parallel()
	cfg, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	want := &Actors{
		APIAddress:         "https://substrate.internal.example:8443",
		APITokenFile:       "/var/run/secrets/substrate-api/token",
		IssueTemplate:      "legion-issue",
		ControllerTemplate: "legion-controller",
		WorkerStreamHost:   "stream.demo.legion.internal",
		WorkerStreamCAFile: "/etc/legion/worker-stream-ca.pem",
		SessionDSNFile:     "/var/run/legion/session-store/dsn",
		DaemonDSNFile:      "/etc/legion/actor-store/dsn",
		Env:                map[string]string{"PI_CONFIG_FILES": "/etc/legion/operator.json", "LEGION_MODEL_ROUTE": "gateway"},
		ActorTokenIssuers: []ActorTokenIssuer{
			{URL: "https://issuer.staging.example", CAFile: "/etc/legion/issuer-ca.pem"},
			{URL: "https://issuer.prod.example"},
		},
		TokenRoutes: ActorTokenRoutes{
			Launcher: "https://launcher-token.internal", ModelGateway: "https://model-token.internal", Cipher: "https://cipher-token.internal:8443",
		},
		Egress: ActorEgress{
			EnvoyWSS:       ActorEndpoint{"envoy.internal", 443},
			EnvoyListener:  ActorEndpoint{"envoy-http.internal", 8080},
			Dispatch:       ActorEndpoint{"dispatch.internal", 443},
			CipherAPI:      ActorEndpoint{"cipher.internal", 8443},
			CipherAirlock:  ActorEndpoint{"airlock.internal", 9443},
			SessionStore:   ActorEndpoint{"pooler.internal", 6432},
			ModelGateway:   ActorEndpoint{"model-gateway.internal.theorem.dev", 443},
			GitHub:         ActorEndpoint{"github.com", 443},
			GoogleAPIs:     []ActorEndpoint{{"storage.googleapis.com", 443}},
			BuildEndpoints: []ActorEndpoint{{"build.cluster.internal", 443}},
		},
	}
	if cfg.Runtime.Name != RuntimeActors || cfg.Runtime.Kubernetes != nil || cfg.Runtime.Tmux != nil {
		t.Fatalf("Runtime = %+v, want actors and no other block", cfg.Runtime)
	}
	if !reflect.DeepEqual(cfg.Runtime.Actors, want) {
		t.Fatalf("Runtime.Actors = %+v, want %+v", cfg.Runtime.Actors, want)
	}
	if got := cfg.Runtime.Actors.LauncherAudience(); got != "https://stream.demo.legion.internal" {
		t.Errorf("LauncherAudience = %q, want https:// and the worker stream's DNS name", got)
	}
	if got := cfg.Runtime.Actors.CipherAudience(); got != "https://cipher.internal:8443" {
		t.Errorf("CipherAudience = %q, want the HTTPS origin of egress.cipher_api", got)
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("Warnings = %q, want none: the daemon runs the block", cfg.Warnings)
	}

	withoutPort, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "https://substrate.internal.example:8443", "https://substrate.internal.example")), noEnv)
	if err != nil {
		t.Fatalf("a block naming an api_address with no port: LoadForValidation: %v", err)
	}
	if a := withoutPort.Runtime.Actors; a.APIAddress != "https://substrate.internal.example" {
		t.Errorf("APIAddress = %q, want the HTTPS origin with no port", a.APIAddress)
	}
	withHosts, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "      session_store:", "      github: git.example\n      model_gateway: models.internal:4443\n      session_store:")), noEnv)
	if err != nil {
		t.Fatalf("a block naming the optional hosts: LoadForValidation: %v", err)
	}
	if egress := withHosts.Runtime.Actors.Egress; egress.GitHub != (ActorEndpoint{"git.example", 443}) || egress.ModelGateway != (ActorEndpoint{"models.internal", 4443}) {
		t.Errorf("Egress = %+v, want the GitHub and model gateway the block names", egress)
	}
}

// Runtime actors refuses provider_keys: an actor's model calls go to the model gateway with its actor
// token, and no provider key reaches an actor, so a key the file names would be dropped unread. The
// control is the same actors file with no provider_keys, which loads.
func TestTheActorsRuntimeRefusesProviderKeys(t *testing.T) {
	t.Parallel()
	if _, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")), noEnv); err != nil {
		t.Fatalf("control: the actors file with no provider_keys: %v", err)
	}
	keyed := actorsFile(t, "", "") + "provider_keys: {GEMINI_API_KEY: GEMINI_API_KEY_TESTS}\n"
	if _, err := LoadForValidation(writeConfigFile(t, keyed), noEnv); err == nil || !strings.Contains(err.Error(), "provider_keys is not used when runtime is actors") {
		t.Fatalf("LoadForValidation of an actors file with provider_keys = %v, want the refusal naming provider_keys", err)
	}
}

// The daemon starts under runtime actors with its API on TLS, and refuses the block without it:
// each actor's launcher dials the worker stream over WSS, which only the TLS API listener serves.
// The control is the same file's validation, which has no TLS either.
func TestTheDaemonRunsTheActorsRuntimeOnlyWithItsAPIOnTLS(t *testing.T) {
	t.Parallel()
	plain := writeConfigFile(t, minimalFile+actorsBlock)
	if _, err := LoadForValidation(plain, noEnv); err == nil || !strings.Contains(err.Error(), "runtime actors needs tls_cert_file and tls_key_file") {
		t.Fatalf("LoadForValidation of the actors file with no TLS = %v, want the refusal naming tls_cert_file and tls_key_file", err)
	}
	if _, err := Load(plain, noEnv); err == nil || !strings.Contains(err.Error(), "WSS") {
		t.Fatalf("Load of the actors file with no TLS = %v, want the refusal that names the stream's WSS", err)
	}
	cfg, err := Load(writeConfigFile(t, actorsFile(t, "", "")), noEnv)
	if err != nil {
		t.Fatalf("Load of the actors file with TLS = %v, want it loaded", err)
	}
	if cfg.Runtime.Name != RuntimeActors || !cfg.Runtime.RunsLaunchers() {
		t.Fatalf("Runtime = %+v, RunsLaunchers %t; want actors, whose roles run under launchers", cfg.Runtime, cfg.Runtime.RunsLaunchers())
	}
}

// RunsLaunchers is true for the runtimes whose roles run under a launcher on the worker stream,
// kubernetes and actors, and false for tmux.
func TestRunsLaunchersNamesTheRuntimesWithALauncher(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"tmux": false, "kubernetes": true, RuntimeActors: true} {
		if got := (Runtime{Name: name}).RunsLaunchers(); got != want {
			t.Errorf("Runtime{Name: %q}.RunsLaunchers() = %t, want %t", name, got, want)
		}
	}
}

func TestTheActorsBlockRefusesEachMalformedKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		old, new string
		want     string
	}{
		{"an unknown key of the block", "    issue_template:", "    atespace: legion-demo\n    issue_template:", "unknown key runtime.actors.atespace"},
		{"an unknown key of an issuer", "        ca_file:", "        audience: x\n        ca_file:", "unknown key runtime.actors.actor_token_issuers[0].audience"},
		{"an unknown key of the routes", "      cipher: https://cipher-token.internal:8443", "      cipher: https://cipher-token.internal:8443\n      google: https://g.internal", "unknown key runtime.actors.token_routes.google"},
		{"an unknown key of the egress", "      dispatch: dispatch.internal", "      dispatch: dispatch.internal\n      nats: nats.internal", "unknown key runtime.actors.egress.nats"},
		{"a spend relay, which no actor reaches", "      dispatch: dispatch.internal", "      dispatch: dispatch.internal\n      spend_relay: spend.internal", "unknown key runtime.actors.egress.spend_relay"},
		{"an api address over http", "https://substrate.internal.example:8443", "http://substrate.internal.example:8443", "api_address is \"http://substrate.internal.example:8443\", which is not an HTTPS origin"},
		{"an api address with a path", "https://substrate.internal.example:8443", "https://substrate.internal.example:8443/v1", "not an HTTPS origin"},
		{"an api address with a trailing slash", "https://substrate.internal.example:8443", "https://substrate.internal.example:8443/", "api_address is \"https://substrate.internal.example:8443/\", which is not an HTTPS origin"},
		{"an api address with a user", "https://substrate.internal.example:8443", "https://ops@substrate.internal.example:8443", "not an HTTPS origin"},
		{"an api address with a query", "https://substrate.internal.example:8443", "https://substrate.internal.example:8443?region=us", "not an HTTPS origin"},
		{"an api address as host:port with no https scheme", "https://substrate.internal.example:8443", "substrate.internal.example:8443", "api_address is \"substrate.internal.example:8443\", which is not an HTTPS origin"},
		{"no api address", "    api_address: https://substrate.internal.example:8443\n", "", "runtime.actors.api_address is required"},
		{"no api token file", "    api_token_file: /var/run/secrets/substrate-api/token\n", "", "runtime.actors.api_token_file is required"},
		{"an api token file that is relative", "/var/run/secrets/substrate-api/token", "substrate-api/token", "runtime.actors.api_token_file must be a clean absolute path"},
		{"an api CA file, which no deployment sets", "    issue_template:", "    api_ca_file: /etc/legion/ca.pem\n    issue_template:", "unknown key runtime.actors.api_ca_file"},
		{"an api server name, which no deployment sets", "    issue_template:", "    api_server_name: control.substrate.internal\n    issue_template:", "unknown key runtime.actors.api_server_name"},
		{"an api audience, which the daemon no longer sends", "    issue_template:", "    api_audience: substrate-api\n    issue_template:", "unknown key runtime.actors.api_audience"},
		{"a template that is no DNS label", "legion-issue", "Legion_Issue", "issue_template is \"Legion_Issue\", which is not a template name"},
		{"no controller template", "    controller_template: legion-controller\n", "", "controller_template is required"},
		{"a worker stream host with a scheme", "stream.demo.legion.internal", "wss://stream.demo.legion.internal", "worker_stream_host is \"wss://stream.demo.legion.internal\", which is not a DNS name"},
		{"a worker stream host with a port", "worker_stream_host: stream.demo.legion.internal", "worker_stream_host: stream.demo.legion.internal:13371", "which is not a DNS name"},
		{"a worker stream host in capitals", "stream.demo.legion.internal", "Stream.Demo.Legion.Internal", "which is not a DNS name"},
		{"a worker stream host that is an address", "stream.demo.legion.internal", "10.0.0.7", "which is not a DNS name"},
		{"no worker stream host", "    worker_stream_host: stream.demo.legion.internal\n", "", "worker_stream_host is required"},
		{"no worker stream CA file", "    worker_stream_ca_file: /etc/legion/worker-stream-ca.pem\n", "", "runtime.actors.worker_stream_ca_file is required"},
		{"a worker stream CA file that is relative", "/etc/legion/worker-stream-ca.pem", "worker-stream-ca.pem", "worker_stream_ca_file is \"worker-stream-ca.pem\", which is not a clean absolute path inside the actor"},
		{"a worker stream CA file that is not clean", "/etc/legion/worker-stream-ca.pem", "/etc/legion/../legion/worker-stream-ca.pem", "which is not a clean absolute path inside the actor"},
		{"no session DSN file", "    session_dsn_file: /var/run/legion/session-store/dsn\n", "", "runtime.actors.session_dsn_file is required"},
		{"a session DSN file that is relative", "/var/run/legion/session-store/dsn", "session-store/dsn", "session_dsn_file is \"session-store/dsn\", which is not a clean absolute path inside the actor"},
		{"a session DSN file directly in the fixed root", "/var/run/legion/session-store/dsn", "/var/run/legion/dsn", "session_dsn_file is \"/var/run/legion/dsn\", which is not a file in a directory of its own directly under /var/run/legion"},
		{"a session DSN file outside the fixed root", "/var/run/legion/session-store/dsn", "/work/session-store/dsn", "which is not a file in a directory of its own directly under /var/run/legion"},
		{"no daemon session DSN file", "    daemon_session_dsn_file: /etc/legion/actor-store/dsn\n", "", "runtime.actors.daemon_session_dsn_file is required"},
		{"a daemon session DSN file that is relative", "/etc/legion/actor-store/dsn", "actor-store/dsn", "daemon_session_dsn_file is \"actor-store/dsn\", which is not a clean absolute path in the daemon's pod"},
		{"an env that is no mapping", "    env:\n      PI_CONFIG_FILES: /etc/legion/operator.json\n      LEGION_MODEL_ROUTE: gateway\n", "    env: [PI_CONFIG_FILES]\n", "runtime.actors.env must be a mapping of variable to value"},
		{"an env that sets a credential", "      LEGION_MODEL_ROUTE: gateway", "      LEGION_MODEL_ROUTE: gateway\n      GITHUB_TOKEN: ghp_x", "runtime.actors.env entry 3 sets a credential-shaped variable: an actor's roles sign in with its actor token"},
		{"an env that names a variable twice", "      LEGION_MODEL_ROUTE: gateway", "      LEGION_MODEL_ROUTE: gateway\n      PI_CONFIG_FILES: /etc/other.json", "runtime.actors.env entry 3 names a variable an earlier entry names"},
		{"no issuer", actorsIssuers, "", "runtime.actors.actor_token_issuers is required"},
		{"an empty issuer list", actorsIssuers, "    actor_token_issuers: []\n", "actor_token_issuers names no issuer"},
		{"an issuer with no url", "      - url: https://issuer.prod.example\n", "      - ca_file: /etc/ca.pem\n", "actor_token_issuers[1].url is required"},
		{"an issuer CA file that is relative", "/etc/legion/issuer-ca.pem", "issuer-ca.pem", "ca_file must be a clean absolute path"},
		{"two routes on one origin", "https://model-token.internal", "https://launcher-token.internal", "token_routes.model_gateway names https://launcher-token.internal, which runtime.actors.token_routes.launcher names too"},
		{"two routes on one host and port", "https://model-token.internal", "https://launcher-token.internal:443", "token_routes.model_gateway names https://launcher-token.internal:443, which runtime.actors.token_routes.launcher names too"},
		{"a route over http", "https://cipher-token.internal:8443", "http://cipher-token.internal:8443", "token_routes.cipher is \"http://cipher-token.internal:8443\", which is not an HTTPS origin"},
		{"a route with its path", "https://launcher-token.internal", "https://launcher-token.internal/v1/actor-token", "not an HTTPS origin"},
		{"a route with a trailing slash", "https://launcher-token.internal", "https://launcher-token.internal/", "token_routes.launcher is \"https://launcher-token.internal/\", which is not an HTTPS origin"},
		{"no cipher route", "      cipher: https://cipher-token.internal:8443\n", "", "token_routes.cipher is required"},
		{"no routes", "    token_routes:\n      launcher: https://launcher-token.internal\n      model_gateway: https://model-token.internal\n      cipher: https://cipher-token.internal:8443\n", "", "runtime.actors.token_routes is required"},
		{"no envoy host", "      envoy_wss: envoy.internal\n", "", "egress.envoy_wss is required"},
		{"no session store", "      session_store: pooler.internal:6432\n", "", "egress.session_store is required"},
		{"an egress host with a scheme", "dispatch: dispatch.internal", "dispatch: https://dispatch.internal", "egress.dispatch is \"https://dispatch.internal\""},
		{"an egress port out of range", "airlock.internal:9443", "airlock.internal:70000", "whose port is not a number from 1 to 65535"},
		{"an egress host that is an address", "envoy-http.internal:8080", "10.1.2.3:8080", "whose host is not a DNS name"},
		{"a Google host outside googleapis.com", "storage.googleapis.com", "storage.example.com", "google_apis[0] is \"storage.example.com\", which is no host under googleapis.com"},
		{"an inspected host also passed through", "build.cluster.internal", "dispatch.internal", "runtime.actors.egress names dispatch.internal, which the egress gateway also passes through"},
		{"an inspected endpoint a token route names", "build.cluster.internal", "launcher-token.internal", "runtime.actors.egress names launcher-token.internal:443, which runtime.actors.token_routes.launcher names too"},
		{"a token route on a passed-through host", "https://model-token.internal", "https://envoy.internal", "token_routes.model_gateway names envoy.internal, which the egress gateway also passes through"},
		{"a token route on the worker stream", "https://launcher-token.internal", "https://stream.demo.legion.internal", "token_routes.launcher names stream.demo.legion.internal, which the egress gateway also passes through"},
		{"no egress", actorsBlock[strings.Index(actorsBlock, "    egress:\n"):], "", "runtime.actors.egress is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, actorsFile(t, tc.old, tc.new)), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want an error naming %q", err, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct{ body, want string }{
		"the bare actors scalar":        {minimalFile + "runtime: actors\n", "runtime.actors is required when runtime is actors"},
		"an actors block not a mapping": {minimalFile + "runtime: {actors: [api_address]}\n", "runtime.actors must be a mapping"},
		"an empty actors block":         {minimalFile + "runtime: {actors: {}}\n", "runtime.actors.api_address is required"},
		"advertise_host under actors":   {actorsFile(t, "", "") + "advertise_host: stream.demo.legion.internal\n", "advertise_host is not used when runtime is actors"},
		"a role's overlay that every role's env names": {actorsFile(t, "", "") + "role_config_files:\n  reviewer: [/etc/legion/operator.json]\n",
			"is already every role's overlay (runtime.actors.env PI_CONFIG_FILES)"},
	} {
		if _, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: LoadForValidation = %v, want an error naming %q", name, err, tc.want)
		}
	}
}

func TestTheActorsBlockNamesTheSameRefusedHostOnEveryLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		edits [][2]string
		want  string
	}{
		{
			"two inspected hosts passed through: the first host in sorted order",
			[][2]string{{"https://model-token.internal", "https://envoy.internal"}, {"build.cluster.internal", "dispatch.internal"}},
			"runtime.actors.egress names dispatch.internal, which the egress gateway also passes through",
		},
		{
			"two routes on one passed-through host: the first route of launcher, model_gateway and cipher",
			[][2]string{{"https://launcher-token.internal", "https://envoy.internal"}, {"https://cipher-token.internal:8443", "https://envoy.internal:8443"}},
			"runtime.actors.token_routes.launcher names envoy.internal, which the egress gateway also passes through",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := actorsBlock
			for _, edit := range tc.edits {
				if !strings.Contains(block, edit[0]) {
					t.Fatalf("the actors block holds no %q to replace", edit[0])
				}
				block = strings.Replace(block, edit[0], edit[1], 1)
			}
			path := writeConfigFile(t, minimalFile+block)
			for range 32 {
				if _, err := LoadForValidation(path, noEnv); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("LoadForValidation = %v, want an error naming %q on every load", err, tc.want)
				}
			}
		})
	}
}

func TestTheActorsRuntimeRefusesAWorkerStopTimeoutTheShimsStopDoesNotFit(t *testing.T) {
	t.Parallel()
	cfg, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")+"worker_stop_timeout_seconds: 16\n"), noEnv)
	if err != nil {
		t.Fatalf("control: an actors file at the floor: LoadForValidation: %v", err)
	}
	if cfg.WorkerStopTimeout != 16*time.Second {
		t.Fatalf("control: WorkerStopTimeout = %s, want the 16s the file names", cfg.WorkerStopTimeout)
	}
	const want = "at least 16 when runtime is actors"
	_, err = LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")+"worker_stop_timeout_seconds: 15\n"), noEnv)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("an actors file under the floor: LoadForValidation = %v, want an error that says %q", err, want)
	}
}

// rescuePlacementsBlock is the rescue_placements block of actorsOperators.
func rescuePlacementsBlock() string {
	return actorsOperators[strings.Index(actorsOperators, "      rescue_placements:\n"):]
}

const actorsOperators = `    operators:
      kubeconfig: /etc/legion/ops/kubeconfig
      context: agent-infra
      claim_writer: https://claims.agent-infra.internal
      claim_writer_ca_file: /etc/legion/ops/claims-ca.pem
      claim_token_file: /var/run/secrets/actor-claim-writer/token
      rescue_image: us-docker.pkg.dev/theorem/rescue/tar@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
      rescue_placements:
        shared-microvm:
          node_selector:
            cloud.google.com/compute-class: shared-microvm
          tolerations:
            - {key: cloud.google.com/compute-class, operator: Equal, value: shared-microvm, effect: NoSchedule}
            - {key: sandbox.gke.io/runtime, operator: Equal, value: microvm, effect: NoSchedule}
        mvm-8g:
          node_selector: {ate.theorem.dev/worker-class: mvm-8g}
          tolerations:
            - key: ate.dev/sandboxClass
              operator: Equal
              value: microvm
              effect: NoSchedule
`

// The optional operators block sets up the operator route and a rescue's claim writer and copy,
// with the rescue placement of each worker class; a block without it serves no route.
func TestTheActorsBlockReadsTheOperatorRoute(t *testing.T) {
	t.Parallel()
	withOps := func(old, new string) string {
		t.Helper()
		block := actorsOperators
		if old != "" {
			if !strings.Contains(block, old) {
				t.Fatalf("the operators block holds no %q to replace", old)
			}
			block = strings.Replace(block, old, new, 1)
		}
		return actorsFile(t, "    env:\n", block+"    env:\n")
	}
	plain, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")), noEnv)
	if err != nil || plain.Runtime.Actors.Operators != nil {
		t.Fatalf("a block with no operators: Operators = %+v, %v, want nil", plain.Runtime.Actors.Operators, err)
	}
	cfg, err := LoadForValidation(writeConfigFile(t, withOps("", "")), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	want := &ActorOperators{
		Kubeconfig: "/etc/legion/ops/kubeconfig", Context: "agent-infra",
		ClaimWriter: "https://claims.agent-infra.internal", ClaimWriterCAFile: "/etc/legion/ops/claims-ca.pem",
		ClaimTokenFile: "/var/run/secrets/actor-claim-writer/token",
		RescueImage:    "us-docker.pkg.dev/theorem/rescue/tar@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		RescuePlacements: map[string]RescuePlacement{
			"shared-microvm": {
				NodeSelector: map[string]string{"cloud.google.com/compute-class": "shared-microvm"},
				Tolerations: []RescueToleration{
					{Key: "cloud.google.com/compute-class", Operator: "Equal", Value: "shared-microvm", Effect: "NoSchedule"},
					{Key: "sandbox.gke.io/runtime", Operator: "Equal", Value: "microvm", Effect: "NoSchedule"},
				},
			},
			"mvm-8g": {
				NodeSelector: map[string]string{"ate.theorem.dev/worker-class": "mvm-8g"},
				Tolerations:  []RescueToleration{{Key: "ate.dev/sandboxClass", Operator: "Equal", Value: "microvm", Effect: "NoSchedule"}},
			},
		},
	}
	if got := cfg.Runtime.Actors.Operators; !reflect.DeepEqual(got, want) {
		t.Fatalf("Operators = %+v, want %+v", got, want)
	}
	inCluster, err := LoadForValidation(writeConfigFile(t, withOps("      kubeconfig: /etc/legion/ops/kubeconfig\n      context: agent-infra\n", "")), noEnv)
	if err != nil || inCluster.Runtime.Actors.Operators.Kubeconfig != "" {
		t.Fatalf("a block naming no kubeconfig: %+v, %v, want the daemon's in-cluster credentials", inCluster.Runtime.Actors.Operators, err)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"an unknown key", "      context: agent-infra\n", "      context: agent-infra\n      namespace: agent-session-control\n", "unknown key runtime.actors.operators.namespace"},
		{"a context with no kubeconfig", "      kubeconfig: /etc/legion/ops/kubeconfig\n", "", "operators.context names a context, and the block names no kubeconfig"},
		{"a relative kubeconfig", "/etc/legion/ops/kubeconfig", "ops/kubeconfig", "runtime.actors.operators.kubeconfig must be a clean absolute path"},
		{"no claim writer", "      claim_writer: https://claims.agent-infra.internal\n", "", "runtime.actors.operators.claim_writer is required"},
		{"a claim writer over http", "https://claims.agent-infra.internal", "http://claims.agent-infra.internal", "which is not an HTTPS origin"},
		{"no claim token file", "      claim_token_file: /var/run/secrets/actor-claim-writer/token\n", "", "runtime.actors.operators.claim_token_file is required"},
		{"a rescue image by tag", "tar@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "tar:v1", "which is not pinned by digest"},
		{"no rescue image", "      rescue_image: us-docker.pkg.dev/theorem/rescue/tar@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n", "", "runtime.actors.operators.rescue_image is required"},
		{"no rescue placements", rescuePlacementsBlock(), "", "runtime.actors.operators.rescue_placements is required"},
		{"rescue placements that name no class", rescuePlacementsBlock(), "      rescue_placements: {}\n", "rescue_placements names no worker class"},
		{"a class that is no DNS label", "        mvm-8g:\n", "        MVM_8g:\n", "names the worker class \"MVM_8g\", which is not a DNS label"},
		{"a class with no node selector", "          node_selector: {ate.theorem.dev/worker-class: mvm-8g}\n", "", "rescue_placements.mvm-8g.node_selector is required"},
		{"an empty node selector", "{ate.theorem.dev/worker-class: mvm-8g}", "{}", "rescue_placements.mvm-8g.node_selector names no node label"},
		{"a node selector with a bad label key", "{ate.theorem.dev/worker-class: mvm-8g}", "{\"worker class\": mvm-8g}", "names \"worker class\", which is not a node label key"},
		{"a node selector with a bad label value", "{ate.theorem.dev/worker-class: mvm-8g}", "{ate.theorem.dev/worker-class: \"mvm 8g\"}", "is \"mvm 8g\", which is not a label value"},
		{"a class with no toleration", "          tolerations:\n            - key: ate.dev/sandboxClass\n              operator: Equal\n              value: microvm\n              effect: NoSchedule\n",
			"          tolerations: []\n", "rescue_placements.mvm-8g.tolerations names no toleration"},
		{"a toleration by Exists", "              operator: Equal\n", "              operator: Exists\n", "rescue_placements.mvm-8g.tolerations[0].operator is \"Exists\", not Equal"},
		{"a toleration with no value", "              value: microvm\n", "", "rescue_placements.mvm-8g.tolerations[0].value is required"},
		{"a toleration with no effect", "              effect: NoSchedule\n", "", "rescue_placements.mvm-8g.tolerations[0].effect is required"},
		{"a toleration with an unknown effect", "              effect: NoSchedule\n", "              effect: NoRun\n", "tolerations[0].effect is \"NoRun\", which is none of the taint effects"},
		{"a toleration with an unknown key", "              effect: NoSchedule\n", "              effect: NoSchedule\n              toleration_seconds: 30\n",
			"unknown key runtime.actors.operators.rescue_placements.mvm-8g.tolerations[0].toleration_seconds"},
		{"a class with an unknown key", "          node_selector: {ate.theorem.dev/worker-class: mvm-8g}\n",
			"          node_selector: {ate.theorem.dev/worker-class: mvm-8g}\n          affinity: {}\n", "unknown key runtime.actors.operators.rescue_placements.mvm-8g.affinity"},
		{"an operators block that is no mapping", actorsOperators, "    operators: [claim_writer]\n", "runtime.actors.operators must be a mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, withOps(tc.old, tc.new)), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

const actorsWorkloads = `    workloads:
      kubeconfig: /etc/legion/workloads/kubeconfig
      context: theorem-us-central1
      api_endpoint: gke-0123456789abcdef.us-central1.gke.goog
      namespace: builds
      role: submit
      identity_pool: projects/805240912354/locations/global/workloadIdentityPools/ate-actors
      identity_provider: oidc
      ca_file: /etc/legion/egress-ca.pem
`

// The optional workloads block names the cluster that runs the actors; a block without it gives an
// actor no access to that cluster.
func TestTheActorsBlockReadsTheWorkloadsCluster(t *testing.T) {
	t.Parallel()
	withWorkloads := func(old, new string) string {
		t.Helper()
		block := actorsWorkloads
		if old != "" {
			if !strings.Contains(block, old) {
				t.Fatalf("the workloads block holds no %q to replace", old)
			}
			block = strings.Replace(block, old, new, 1)
		}
		return actorsFile(t, "    env:\n", block+"    env:\n")
	}
	plain, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")), noEnv)
	if err != nil || plain.Runtime.Actors.Workloads != nil {
		t.Fatalf("a block with no workloads: Workloads = %+v, %v, want nil", plain.Runtime.Actors.Workloads, err)
	}
	cfg, err := LoadForValidation(writeConfigFile(t, withWorkloads("", "")), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	want := &ActorWorkloads{
		Kubeconfig: "/etc/legion/workloads/kubeconfig", Context: "theorem-us-central1",
		APIEndpoint: ActorEndpoint{"gke-0123456789abcdef.us-central1.gke.goog", 443},
		Namespace:   "builds", Role: "submit",
		IdentityPool:     "projects/805240912354/locations/global/workloadIdentityPools/ate-actors",
		IdentityProvider: "oidc", CAFile: "/etc/legion/egress-ca.pem", ClusterDomain: "cluster.local",
	}
	w := cfg.Runtime.Actors.Workloads
	if !reflect.DeepEqual(w, want) {
		t.Fatalf("Workloads = %+v, want %+v", w, want)
	}
	for _, derived := range []struct{ name, got, want string }{
		{"ActorUser", w.ActorUser("legion-infra", "infra-12-abcdefgh"),
			"principal://iam.googleapis.com/projects/805240912354/locations/global/workloadIdentityPools/ate-actors/subject/legion-infra/infra-12-abcdefgh"},
		{"ActorJWTAudience", w.ActorJWTAudience(), "https://iam.googleapis.com/projects/805240912354/locations/global/workloadIdentityPools/ate-actors/providers/oidc"},
		{"STSAudience", w.STSAudience(), "//iam.googleapis.com/projects/805240912354/locations/global/workloadIdentityPools/ate-actors/providers/oidc"},
		{"ServiceHost", w.ServiceHost("infra-12-db-x7k2p"), "infra-12-db-x7k2p.builds.svc.cluster.local"},
	} {
		if derived.got != derived.want {
			t.Errorf("%s = %q, want %q", derived.name, derived.got, derived.want)
		}
	}
	other, err := LoadForValidation(writeConfigFile(t, withWorkloads("      ca_file: /etc/legion/egress-ca.pem\n",
		"      ca_file: /etc/legion/egress-ca.pem\n      cluster_domain: cluster.example\n")), noEnv)
	if err != nil || other.Runtime.Actors.Workloads.ServiceDomain() != "builds.svc.cluster.example" {
		t.Fatalf("a block naming cluster_domain: %+v, %v, want the Services under builds.svc.cluster.example", other.Runtime.Actors.Workloads, err)
	}
	inCluster, err := LoadForValidation(writeConfigFile(t, withWorkloads("      kubeconfig: /etc/legion/workloads/kubeconfig\n      context: theorem-us-central1\n", "")), noEnv)
	if err != nil || inCluster.Runtime.Actors.Workloads.Kubeconfig != "" {
		t.Fatalf("a block naming no kubeconfig: %+v, %v, want the daemon's in-cluster credentials", inCluster.Runtime.Actors.Workloads, err)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"an unknown key", "      role: submit\n", "      role: submit\n      cluster: theorem-us-central1\n", "unknown key runtime.actors.workloads.cluster"},
		{"a context with no kubeconfig", "      kubeconfig: /etc/legion/workloads/kubeconfig\n", "", "workloads.context names a context, and the block names no kubeconfig"},
		{"no api endpoint", "      api_endpoint: gke-0123456789abcdef.us-central1.gke.goog\n", "", "runtime.actors.workloads.api_endpoint is required"},
		{"an api endpoint with a scheme", "api_endpoint: gke-", "api_endpoint: https://gke-", "runtime.actors.workloads.api_endpoint is \"https://gke-0123456789abcdef.us-central1.gke.goog\""},
		{"an api endpoint by address", "gke-0123456789abcdef.us-central1.gke.goog", "34.1.2.3", "whose host is not a DNS name"},
		{"an api endpoint the gateway passes through", "gke-0123456789abcdef.us-central1.gke.goog", "dispatch.internal", "runtime.actors.workloads.api_endpoint names dispatch.internal, which the egress gateway also passes through"},
		{"no namespace", "      namespace: builds\n", "", "runtime.actors.workloads.namespace is required"},
		{"no role", "      role: submit\n", "", "runtime.actors.workloads.role is required"},
		{"no identity pool", "      identity_pool: projects/805240912354/locations/global/workloadIdentityPools/ate-actors\n", "", "runtime.actors.workloads.identity_pool is required"},
		{"an api endpoint a token route names", "gke-0123456789abcdef.us-central1.gke.goog", "model-token.internal", "runtime.actors.workloads.api_endpoint names model-token.internal, which runtime.actors.token_routes.model_gateway names too"},
		{"an api endpoint an inspected endpoint names", "gke-0123456789abcdef.us-central1.gke.goog", "build.cluster.internal", "runtime.actors.egress names build.cluster.internal:443, which runtime.actors.workloads.api_endpoint names too"},
		{"a pool named by project ID", "projects/805240912354/", "projects/theorem-agent-infra/", "which is not projects/<project number>/locations/global/workloadIdentityPools/<pool>"},
		{"no identity provider", "      identity_provider: oidc\n", "", "runtime.actors.workloads.identity_provider is required"},
		{"no ca file", "      ca_file: /etc/legion/egress-ca.pem\n", "", "runtime.actors.workloads.ca_file is required"},
		{"a relative ca file", "/etc/legion/egress-ca.pem", "egress-ca.pem", "runtime.actors.workloads.ca_file is \"egress-ca.pem\", which is not a clean absolute path"},
		{"a workloads block that is no mapping", actorsWorkloads, "    workloads: [builds]\n", "runtime.actors.workloads must be a mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, withWorkloads(tc.old, tc.new)), noEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}
