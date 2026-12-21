package main

import (
	"net/netip"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
)

// bootConfig holds the settings the whole server reads and one embedded part for each module. A
// module's new setting belongs to its part, in boot_config_<module>.go, so independent work does
// not converge on this declaration.
type bootConfig struct {
	DatabaseURL  string
	EnvoyURL     string
	NATSDisabled bool
	// NATSReplicas is ENVOY_NATS_REPLICAS, the deployment's replica count for the webhook
	// redelivery bucket (bus.ParseNATSReplicas).
	NATSReplicas     int
	TestHooksEnabled bool
	// RouteRosterTTL is how long a stored listener answer serves issue reads' route_status, zero
	// for the server's own five seconds; only DISPATCH_TEST_ROUTE_ROSTER_TTL, under the test hooks,
	// sets it.
	RouteRosterTTL time.Duration
	// ListenerTakeoverWindow is how long a sender keeps trying a listener that is being replaced,
	// zero for the server's own twelve seconds; only DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW, under
	// the test hooks, sets it.
	ListenerTakeoverWindow time.Duration
	// HorizonStallAfter is how long a pending event-horizon observation waits before the process
	// logs its stall warning, and HorizonWarnEvery how often every event-horizon warning repeats
	// - that stall warning, the failed-observation warning and the failed-persist warning - both
	// zero for the horizon's own five and thirty seconds; only DISPATCH_TEST_HORIZON_STALL_AFTER
	// and DISPATCH_TEST_HORIZON_WARN_EVERY, under the test hooks, set them, since a test whose
	// wait keys on the stall warning cannot sit out either.
	HorizonStallAfter time.Duration
	HorizonWarnEvery  time.Duration
	// MaintenanceSweepInterval is how often the maintenance sweep runs - the Idempotency-Keys and
	// spent DPoP proofs past their windows, and the deliveries a process that died left owed -
	// zero for api.MaintenanceSweepInterval's minute; only
	// DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL, under the test hooks, sets it, since no
	// process-level test can wait a minute for a pass.
	MaintenanceSweepInterval time.Duration
	// ProcessHeartbeat is how often this process stamps its row in the registry of live server
	// processes, zero for processes.HeartbeatInterval; only
	// DISPATCH_TEST_PROCESS_HEARTBEAT, under the test hooks, sets it, and processes.LiveWindow
	// keeps its ratio of three beats to it, since no process-level test can wait a live window
	// and a heartbeat for a refusal to stand.
	ProcessHeartbeat time.Duration
	// HTTPDrain is how long shutdown waits for the requests in flight before the document service
	// settles the documents owed with requests still running, zero for httpDrainBeforeDocuments'
	// eleven seconds; only DISPATCH_TEST_HTTP_DRAIN, under the test hooks, sets it, since a test
	// whose request holds the drain waits all of it out; resolveBootConfig refuses one longer than
	// httpDrainBeforeDocuments, so the document service's budget fits before the exit deadline.
	HTTPDrain time.Duration
	// ShutdownProbe bounds each health probe by which the shutdown learns that the database has
	// stopped answering, zero for production's: store.HealthProbeTimeout's two seconds, and
	// drainPollInterval between two; shutdownProbes turns it into the shutdown's silenceBounds. Only
	// DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT, under the test hooks, sets it, since a test whose
	// database stops answering waits silentProbes probes out before the process exits;
	// resolveBootConfig refuses one longer than store.HealthProbeTimeout, which no probe runs past
	// whatever its context, so the setting can only shorten a probe.
	ShutdownProbe time.Duration
	// ListenerRosterUncached makes every read of the listener's session list ask the listener
	// rather than share the process's five-second copy; only DISPATCH_TEST_ROSTER_UNCACHED=1, under
	// the test hooks, sets it.
	ListenerRosterUncached bool
	// PoolBudget is how many connections this process may open to Postgres in all, which its pools
	// scale to (store.WithPoolBudget), zero for production's sizes; only DISPATCH_TEST_POOL_BUDGET,
	// under the test hooks, sets it, which cmd/dispatch's test harness sets
	// (startDispatchProcessWith).
	PoolBudget int
	// PoolIdle is how long an idle connection in this process's Postgres pools stays open before
	// pgxpool retires it (store.WithMaxConnIdleTime), zero to keep DATABASE_URL's idle time and
	// health-check period, else pgxpool's 30m and 1m; only DISPATCH_TEST_POOL_IDLE, under the test
	// hooks, sets it.
	PoolIdle time.Duration
	// ServedOrigins is DISPATCH_SERVED_ORIGINS, the other addresses the server serves beside the
	// canonical origin, and FormerOrigins is DISPATCH_FORMER_ORIGINS, the addresses it served
	// before, each entry as weborigin.Parse returns it; nil for none (parseAddressLists,
	// checkServedOrigins). The router answers by both (routes.AppContextOptions), every reader of a
	// dashboard link reads a link at either as a reference (text.ServerOrigins: the document
	// service, the API, the form of The Spec, rebuild-refs and the backfill commands), and the
	// broker token check takes each served address as an origin a proof may name
	// (brokerTokenVerifier, proofOrigins).
	ServedOrigins []string
	FormerOrigins []string
	// ConversationFrameOrigins is DISPATCH_CONVERSATION_FRAME_ORIGINS, the https origins that may
	// frame an issue's conversation page, each as weborigin.Parse returns it; nil for none, which
	// leaves that page with no frame protection (parseConversationFrameOrigins,
	// checkConversationFrameOrigins). The router renders it (routes.AppContextOptions); every other
	// page refuses every frame whatever it holds.
	ConversationFrameOrigins []string
	// TrustedProxyRanges is DISPATCH_TRUSTED_PROXY_RANGES, the proxies whose X-Forwarded-For
	// Dispatch trusts (parseTrustedProxyRanges): the caller address the router resolves for every
	// request is read under them (routes.AppContextOptions, auth.ResolveForwardedAddress), which
	// the access log, the previous-token line and the broker token check's bucket key on
	// (auth.ForwardedAddress). nil when unset, which trusts none.
	TrustedProxyRanges []netip.Prefix
	// FileStoreBucket is DISPATCH_FILE_STORE_BUCKET: the bucket uploaded files are stored in,
	// gs://<bucket> for Cloud Storage or an S3 bucket's name (files.Open). Empty keeps them in
	// Postgres.
	FileStoreBucket string
	// LargeFileStorage is DISPATCH_LARGE_FILE_STORAGE: where the deployment keeps a file larger
	// than an upload may be, which the refusal of such an upload names (api.Deps.LargeFileStorage).
	// Empty names none.
	LargeFileStorage string
	// ListenAddr is the address the server serves on: the inherited socket's own address with
	// DISPATCH_LISTEN_FD, else the one main binds, from DISPATCH_LISTEN_HOST and DISPATCH_PORT
	// (listenAddress). The dev sign-in fence checks this value, so what it checks is what serves.
	ListenAddr string
	// ListenSocket is the listening socket DISPATCH_LISTEN_FD names, inspected but not yet
	// adopted: main serves on it in place of binding ListenAddr. Nil when the variable is unset.
	ListenSocket *listenfd.Socket
	// PprofAddr is where the profiling listener binds, 127.0.0.1 and DISPATCH_PPROF_PORT
	// (pprofAddress); empty, nothing listens.
	PprofAddr string
	// WebDist is DISPATCH_WEB_DIST: the dashboard directory to serve, or empty to find it from
	// the binary (defaultWebDistDir).
	WebDist string
	// RUM holds the dashboard settings and the server-only intake origin, nil when RUM is off.
	RUM *routes.RUMConfig
	// APIV1End is DISPATCH_API_V1_END, the instant /api/v1 ends, which the router holds the
	// /api/v1 paths to (routes.AppContextOptions.APIV1End); zero, unset, is no end.
	APIV1End time.Time
	// EnvoyToken is ENVOY_TOKEN, the bearer every Envoy listener call sends.
	EnvoyToken string
	// EnvoyAccountTokenFile is ENVOY_ACCOUNT_TOKEN_FILE, the file holding Dispatch's own projected
	// Kubernetes service-account token for the listener's audience, which every listener call
	// reads and presents in EnvoyToken's place. The file is read by the listener client on each
	// call, never here: a projected token rotates.
	EnvoyAccountTokenFile string
	// EnvoyGoogleAudience is ENVOY_ACCOUNT_GOOGLE_AUDIENCE: on Google Cloud, the audience of the
	// identity token the metadata server mints for Dispatch's machine's service account, which
	// every listener call presents in EnvoyToken's place (envoy.WithGoogleIdentity); the listener's
	// ENVOY_OIDC_GOOGLE_AUDIENCE. At most one of it and EnvoyAccountTokenFile is set.
	EnvoyGoogleAudience string
	// EnvoyCallDeadline ends every listener call at a test's give-up moment in place of
	// envoy.CallWindow after the call began (envoy.WithCallDeadline). Its zero value keeps the
	// window. Only DISPATCH_TEST_ENVOY_CALL_DEADLINE, under the test hooks, sets it.
	EnvoyCallDeadline clock.Deadline
	// RoleHolderWindows are the session windows a role route's holder is judged by
	// (ENVOY_SESSION_LIVE_WINDOW and ENVOY_SESSION_GONE_HORIZON, roleHolderWindows): what the
	// outbox's reader of the role and session buckets carries (roles.NewBuckets).
	RoleHolderWindows roles.Windows
	identityBootConfig
	projectsBootConfig
	issuesBootConfig
	documentsBootConfig
	githubBootConfig
	checksBootConfig
	redeliverBootConfig
	deliveryBootConfig
	docsBootConfig
	apiBootConfig
	hnswFreezeBootConfig
	textversionsBootConfig
	embedqueueBootConfig
	searchBootConfig
	architectureBootConfig
	legionBootConfig
	goingBootConfig
	telemetryBootConfig
}

// resolveBootConfig is the server's configuration from what the settings table read (env),
// checked before anything connects. It holds the settings main hands on as values; three groups
// reach their readers from env instead, through the table's lookup: the GitHub App credentials
// (loadAppCredentials), the envoy.json overrides (loadEnvoyConfig) and NATS's reach and nkey (the
// bus connects). A new setting goes wherever its reader takes it, and always into the table.
// A variable a release removed (removedSettings) refuses startup before anything else is read.
// A retired setting warns without refusing the start (retiredSettings).
//
// It reads in three stages, in this order, and answers the first refusal: resolveBootCore, then
// resolveBootTestSettings, which reads the core's TestHooksEnabled, then resolveBootFeatures,
// which reads the core's listen, database, signing-key, NATS, test-hook and sign-in settings.
func resolveBootConfig(env settingValues) (bootConfig, error) {
	boot, err := resolveBootCore(env)
	if err != nil {
		return bootConfig{}, err
	}
	boot, err = resolveBootTestSettings(env, boot)
	if err != nil {
		return bootConfig{}, err
	}
	return resolveBootFeatures(env, boot)
}
