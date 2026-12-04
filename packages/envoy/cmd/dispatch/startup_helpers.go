// Command dispatch serves the Dispatch dashboard and API, signs people in through a Cognito
// sign-in pool or with Google directly, and reads GitHub for the web app as the GitHub App.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"
)

const (
	// defaultListenPort is the port when DISPATCH_PORT is unset; listenAddress joins it to the host.
	defaultListenPort = "8766"
	// defaultEnvoyURL is the Envoy listener when ENVOY_URL is unset: this machine's.
	defaultEnvoyURL   = "http://127.0.0.1:9020"
	readHeaderTimeout = 10 * time.Second
	// idleTimeout is how long the server keeps an idle client connection open. An internal
	// Application Load Balancer keeps an idle connection to a backend for 600 seconds, a value
	// Google fixes, and asks for a backend idle timeout above it ("Backend HTTP keepalive timeout"
	// on Google's internal Application Load Balancer page): a server that closes first can close a
	// connection the balancer has just sent a request on, and that request fails with a 502. So
	// this is 650 seconds, above the balancer's 600 (conn_age_test.go holds it there).
	idleTimeout = 650 * time.Second
)

// buildCommit is the legion commit this binary was built from. Only the image build stamps it
// (packages/envoy/docker/Dockerfile passes its LEGION_COMMIT build argument through -ldflags -X,
// and refuses anything but a full commit sha); every other build leaves it empty, and /healthz
// then reports the commit as null rather than naming one it cannot vouch for.
var buildCommit string

// processBuild names the build this process is, for the Legion facts consumer's record of the
// build that last read each project whole (legionfacts.Deps.Build). legionfacts/scope.go's
// legionProjects says why a pass under a build that record does not name reads the project whole
// again.
//
// It is buildCommit where the image build stamped one. Every process of one release then
// answers that one commit, so the fleet reads each project whole once per release and after that
// computes only the issues its feeds name.
//
// Every other build leaves buildCommit empty, and the string is then what buildversion answers
// with a suffix this process drew at its start. buildversion answers the release tag where a
// release stamped one, `devel (<commit>)` where go build read a checkout, and `devel` where it
// read none, which is every image a local compose file builds. Each of those names a binary
// rather than a run of it, so two runs of one unstamped binary would be one build without the
// suffix. The suffix makes them two builds: a developer who edits the phase-work rule
// (legion/session_title.go, legion.PhaseWorkKeys) and restarts has every project read whole
// under the edited rule, where the record the run before it left would say each was read whole
// already. What that read costs is in legionfacts/scope.go's legionProjects.
//
// It answers one string for as long as the process runs: the loop compares the string it
// recorded, and a process that answered two would read every project whole on every pass.
var processBuild = sync.OnceValue(func() string {
	if buildCommit != "" {
		return buildCommit
	}
	return buildversion.String() + " " + rand.Text()
})

// pullRequestCloser uses the same GitHub and Envoy clients as the API.
func (boot *bootConfig) pullRequestCloser(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, envoyClient *dispatchenvoy.Client) delivery.PullRequestCloses {
	if !boot.ClosePullRequests {
		return nil
	}
	return prclose.New(pool, github, broker, attributor, envoyClient)
}

func defaultDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "dispatch"), nil
}

// stopIntakesOnExit is main's deferred stop of the intakes: it cancels the process context, then
// waits for them (waitIntakes). The intakes' Runs return only once that context ends, and main's own
// deferred cancel, made before the intakes start, runs after this one; so a panic between the
// intakes' start and serveUntilStopped -- in routes.New, newHTTPServer or joinRegistry -- would
// otherwise wait here forever, with the panic unprinted and the intake still consuming. On every
// other way out the context has already ended, and the cancel does nothing.
func stopIntakesOnExit(cancel context.CancelFunc, waitIntakes func()) {
	cancel()
	waitIntakes()
}

// defaultWebDistDir resolves the SPA build directory: configured (DISPATCH_WEB_DIST) when it is
// not empty, otherwise relative to the running binary. The binary lives at packages/envoy/dispatch
// (when built locally) or is installed elsewhere; we walk up to find packages/dispatch/web/dist.
func defaultWebDistDir(configured string) (string, error) {
	// The configured directory is made absolute and clean like every path below, so a value
	// spelled through `..` names the same directory the static handler joins requests under.
	if configured != "" {
		return filepath.Abs(configured)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	// Resolve symlinks so we get the real on-disk binary path.
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	// Walk up looking for packages/dispatch/web/dist.
	for i := 0; i < 6; i++ {
		candidate := filepath.Join(dir, "packages", "dispatch", "web", "dist")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	// Fall back to a sibling layout: ../../dispatch/web/dist relative to binary.
	candidate := filepath.Join(filepath.Dir(exe), "..", "..", "dispatch", "web", "dist")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		abs, _ := filepath.Abs(candidate)
		return abs, nil
	}
	// Last resort: cwd-relative.
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, "packages", "dispatch", "web", "dist"), nil
}

// appCredentialSource is where loadAppCredentials found the App: the environment, or the data
// dir's app.json at Path. The dev sign-in fence decides on it; String is the form the boot log
// prints.
type appCredentialSource struct {
	Path string
}

func (s appCredentialSource) String() string {
	if s.Path != "" {
		return "file:" + s.Path
	}
	return "env"
}

// loadAppCredentials returns the App and where it came from. The environment (the DISPATCH_APP_*
// rows of the settings table) wins over the file; either may be absent, which returns a nil App.
func loadAppCredentials(env settingValues, dataDir string) (*auth.AppConfig, appCredentialSource, error) {
	if cfg, err := auth.LoadAppFromEnv(env.get); err != nil {
		return nil, appCredentialSource{}, fmt.Errorf("load app from env: %w", err)
	} else if cfg != nil {
		return cfg, appCredentialSource{}, nil
	}
	path := filepath.Join(dataDir, "app.json")
	cfg, err := auth.ReadApp(path)
	if err != nil {
		return nil, appCredentialSource{}, fmt.Errorf("read %s: %w", path, err)
	}
	if cfg == nil {
		return nil, appCredentialSource{}, nil
	}
	return cfg, appCredentialSource{Path: path}, nil
}

// dispatchStreamOptions are the options the Dispatch server's publisher connects with, the
// stream's other owner (bus.ConnectOwningStream): its name, the settings table's lookup for NATS's
// reach and nkey, the deployment's replica count and byte limit from boot, and the webhook
// redelivery bucket, the one bucket Dispatch opens at that count (webhookSweeper) and its NATS
// grant covers, which the client's keeper raises back to it when a concurrent start or an
// operator lowered it (bus.WithKeptBuckets). A server with no App key opens no such bucket, and
// the keeper skips one that does not exist. main and the tests that start Dispatch's stream both
// take them from here.
func dispatchStreamOptions(boot bootConfig, env settingValues) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithEnvironment(env.lookup),
		bus.WithName("dispatch"),
		bus.WithReplicas(boot.NATSReplicas),
		bus.WithStreamMaxBytes(boot.StreamMaxBytes),
		bus.WithKeptBuckets(bus.WebhookRedeliveryBucket),
	}
}

// credentialURLRefusal is why raw, the value of the setting named setting, is refused as a URL
// that can carry a credential, or nil: one with a user name or a password, an "@" after its host
// (natsurl.UserinfoPastHost: where a credential holding a "/", "?" or "#" written as the user
// lands), a query or a fragment, each named by the setting alone, as the daemon refuses them in
// agent_secrets.url. what names the URL the setting holds, which has none of them. A value that
// does not parse is nil here: the caller's shape check names it through redact.URL. Dispatch
// builds every request to such a URL on it, and net/http masks a password but not a user name or
// a query in the errors it returns, which reach Dispatch's log and, from the Envoy listener's
// client, its API's answers.
func credentialURLRefusal(setting, what, raw string) error {
	parsed, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil
	case parsed.User != nil:
		return fmt.Errorf("%s cannot be read: it holds a user name or a password, which %s has none of", setting, what)
	case natsurl.UserinfoPastHost(parsed):
		return errors.New(setting + " cannot be read: " + natsurl.UserinfoPastHostReason)
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#"):
		return fmt.Errorf("%s cannot be read: it holds a query or a fragment, which %s has none of", setting, what)
	}
	return nil
}

// agentSecretsURLRefusal is why raw, DISPATCH_AGENT_SECRETS_URL's value, is no broker URL, or nil:
// one credentialURLRefusal refuses, and one that is no absolute http(s) URL with no path, named
// through redact.URL. Dispatch's introspection and its broker client build every request on it.
func agentSecretsURLRefusal(raw string) error {
	if err := credentialURLRefusal("DISPATCH_AGENT_SECRETS_URL", "the broker's URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" {
		return fmt.Errorf("DISPATCH_AGENT_SECRETS_URL=%q (expected an absolute http(s) URL with no path)", redact.URL(raw))
	}
	return nil
}

// gitHubAPIBaseRefusal is why raw, DISPATCH_GITHUB_API_BASE's value, is refused, or nil: one
// credentialURLRefusal refuses, and one that is no absolute http(s) URL with a host, named through
// redact.URL, as ENVOY_URL's shape refusal is. credentialURLRefusal reads only a value net/url
// parses as a URL with an authority, so the shape check refuses what it cannot read: a value that
// does not parse (an unencoded "%" or a space in its password), and one with no "//" after its
// scheme (`ghuser:<token>@ghe.example/api/v3`, read as the scheme `ghuser` and an opaque rest). The
// GitHub App client builds every request on the base and names the request's URL in its own
// words on a failed call (githubapp's `<method> <target>: …`), password and all, which reaches
// the 502 of the App installation route, a CI check's detail and the GitHub read record /healthz
// serves. The server and redeliver-webhooks each read it. A base with a path (GitHub Enterprise's
// `/api/v3`) loads.
func gitHubAPIBaseRefusal(raw string) error {
	if err := credentialURLRefusal("DISPATCH_GITHUB_API_BASE", "the GitHub API's base URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("DISPATCH_GITHUB_API_BASE=%q (expected an absolute http(s) URL with a host)", redact.URL(raw))
	}
	return nil
}

// oidcDiscoveryRetryBound is the most DISPATCH_TEST_OIDC_DISCOVERY_RETRY may set: oidc's first
// background wait after a failed discovery (1 s), the shorter of the two waits the setting
// replaces, so a test shortens both and lengthens neither.
const oidcDiscoveryRetryBound = time.Second

// specRootsSetting is DISPATCH_SPEC_ROOTS as the server and the backfill commands read it: the
// issue keys of the roots of The Spec, trimmed, which api.NewSpecForm parses.
func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

// devSignInFence is the dev sign-in fence over the environment; devSignInLoadedFence covers what
// main loads after it. With the flag any loopback client signs in as any person it names, so the
// process must listen, keep its data and reach the services that act on a human's word (NATS, the
// secrets broker, the Envoy listener that delivers mentions and messages, GitHub as the App) on
// this machine alone, and sign its cookies with a key no production server holds: one of its own,
// or one derived from DISPATCH_DEV_SIGNIN_SHARED_KEY under a dev-only label (sessionSigningKey),
// which the other processes of its harness derive too and a production server never signs with.
func devSignInFence(boot bootConfig, env settingValues) error {
	if boot.IdentityHeader != "" || boot.IAPAudience != "" {
		return errors.New("DISPATCH_DEV_SIGNIN=1 mints session cookies, so DISPATCH_IDENTITY must be cookie")
	}
	if boot.SignInIssuer != "" {
		return errors.New("DISPATCH_DEV_SIGNIN=1 signs people in without the sign-in issuer, so DISPATCH_SIGNIN_* must be unset: a loopback server holds no sign-in client secret")
	}
	if !routes.LoopbackHostPort(boot.ListenAddr) {
		if boot.ListenSocket != nil {
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: %s, must be on 127.0.0.1 or [::1]", boot.ListenSocket)
		}
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback server only: DISPATCH_LISTEN_HOST=%q (listen address %q) must be 127.0.0.1 or [::1]", env.get("DISPATCH_LISTEN_HOST"), boot.ListenAddr)
	}
	if err := loopbackDatabase(boot.DatabaseURL); err != nil {
		return err
	}
	if !boot.SigningKey.Empty() {
		return errors.New("DISPATCH_DEV_SIGNIN=1 signs cookies with a key generated for this process, or derived from DISPATCH_DEV_SIGNIN_SHARED_KEY when the processes of one local harness share their cookies; unset DISPATCH_SIGNING_KEY")
	}
	if !boot.NATSDisabled && env.get(bus.AllowRemoteEnvVar) == "1" {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 publishes to this machine's NATS only: unset %s, or set DISPATCH_NATS_DISABLED=1", bus.AllowRemoteEnvVar)
	}
	if boot.AgentSecretsURL != "" {
		if !routes.LoopbackURL(boot.AgentSecretsURL) {
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 decides credential requests on this machine's secrets broker only: DISPATCH_AGENT_SECRETS_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(boot.AgentSecretsURL))
		}
	}
	if !routes.LoopbackURL(boot.EnvoyURL) {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 delivers through this machine's Envoy listener only: ENVOY_URL=%q must name 127.0.0.1, [::1] or localhost", redact.URL(boot.EnvoyURL))
	}
	return nil
}

// devSignInLoadedFence is the dev sign-in fence over what main loads after the environment: the
// dashboard origin from envoy.json, and the GitHub App from the environment or the data dir's
// app.json. With the flag a loopback client acts as any person it names, and a person can make the
// App act: saving an architecture source has the App probe and import the repository the caller
// names. The private key is the credential that acts (githubapp.New builds no client without it,
// the App JWT names the client ID, and nothing sends the numeric App ID), so:
//   - a key from app.json, where a developer keeps the real App's key, is refused whatever the
//     base;
//   - a key from the environment may sign calls only to a loopback host. That checks the host, not
//     what listens there: every App call hands a signed App JWT to whatever owns the port, so the
//     key must be a throwaway, as the one packages/dispatch/e2e/run-server.sh generates.
func devSignInLoadedFence(boot bootConfig, serverURL string, app *auth.AppConfig, source appCredentialSource) error {
	if !boot.DevSignIn {
		return nil
	}
	if _, err := routes.DevSignInOrigin(serverURL); err != nil {
		return err
	}
	if app == nil || app.PEM == "" {
		return nil
	}
	if source.Path != "" {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 refuses the App private key in %s, whatever DISPATCH_GITHUB_API_BASE names: that file is where the real App's key is kept, and with the flag any loopback client can have the App sign calls. Pass a throwaway App in the environment instead (DISPATCH_APP_CLIENT_ID and a generated DISPATCH_APP_PEM_B64, which take precedence over app.json), with DISPATCH_GITHUB_API_BASE naming a GitHub fake on a loopback host, as packages/dispatch/e2e/run-server.sh does", source.Path)
	}
	if !routes.LoopbackURL(boot.GitHubAPIBase) {
		return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 lets the App private key (DISPATCH_APP_PEM_B64) sign calls only to a loopback host: DISPATCH_GITHUB_API_BASE=%q (empty is https://api.github.com) must name 127.0.0.1, [::1] or localhost. Use a throwaway key: every App call hands a signed App JWT to whatever listens there", redact.URL(boot.GitHubAPIBase))
	}
	return nil
}

// loopbackDatabase refuses a DATABASE_URL with a host that is not this machine: the data a
// dev-sign-in server serves to any local process must be a scratch database here. pgx parses
// both the URL and the key=value forms, multi-host lists included, exactly as store.Open will. A
// DSN pgx cannot parse is named through pgdsn.ConnectError, never by pgx's text, which quotes it;
// resolveBootConfig has refused one whose host would hold part of a password (pgdsn.Refusal).
func loopbackDatabase(databaseURL string) error {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return pgdsn.ConnectError(store.DSNSetting, databaseURL, err)
	}
	hosts := []string{config.Host}
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	for _, host := range hosts {
		if !strings.HasPrefix(host, "/") && !routes.LoopbackName(host) {
			return fmt.Errorf("DISPATCH_DEV_SIGNIN=1 serves a loopback database only: DATABASE_URL names host %q", host)
		}
	}
	return nil
}

// explainMigrateError wraps a migration failure Postgres attributes to a missing CREATE
// permission on the vector extension (0072_embeddings_core.up.sql's `create extension if not
// exists vector`) with what that actually means operationally: the deployment's own bootstrap
// (the cluster's master role, which this application's migration role is not) must create the
// extension before this Dispatch ever boots against this database - a one-time ops dependency,
// not a bug in the migration retried. Every other migration failure passes through unchanged.
// Classified the same way the rest of this codebase classifies a specific Postgres failure
// (api/issue_create.go's isUniqueViolation, internal/pgmigrate/lock.go and census.go's own
// errors.As(..., &pgErr) checks): by the stable SQLSTATE code (42501, insufficient_privilege),
// not by matching the fully wrapped error's text, which a locale or Postgres version could
// change; pgErr.Message is Postgres's own unwrapped message, so the extension-name check still
// narrows to this specific failure rather than every insufficient-privilege error any migration
// could ever raise.
func explainMigrateError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	const insufficientPrivilege = "42501"
	if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege || !strings.Contains(pgErr.Message, `extension "vector"`) {
		return err
	}
	return fmt.Errorf(
		"%w (this database's own migration role cannot CREATE EXTENSION; the deployment's bootstrap, "+
			"run as the cluster's master role, must install the vector extension before Dispatch boots "+
			"against this database for the first time - not something retrying the migration fixes)",
		err,
	)
}

// sessionSigningKey is the key set session cookies are signed with. Under dev sign-in it holds one
// key: the key derived from DISPATCH_DEV_SIGNIN_SHARED_KEY when it is set
// (devSignInSharedSigningKey), otherwise one generated for this process. Outside it, it is
// DISPATCH_SIGNING_KEY's keys when that is set (a deployment's, from its secrets manager),
// otherwise the data dir's signing-key file, created on first start (a local run's). Outside dev
// sign-in the keys must stay the same across deploys, or every dsession cookie is invalidated
// whenever a container rolls; a rotation adds the new key second first. An empty signing-key file
// is refused by name: the empty set signs nothing, and the people store would refuse it only by
// panicking.
func sessionSigningKey(boot bootConfig, dataDir string) (auth.SigningKeys, error) {
	if boot.DevSignIn {
		if boot.DevSignInSharedKey != "" {
			return auth.SingleSigningKey(devSignInSharedSigningKey(boot.DevSignInSharedKey)), nil
		}
		key, err := auth.NewSigningKey()
		if err != nil {
			return auth.SigningKeys{}, err
		}
		return auth.SingleSigningKey(key), nil
	}
	if !boot.SigningKey.Empty() {
		return boot.SigningKey, nil
	}
	path := filepath.Join(dataDir, "signing-key")
	keys, err := auth.LoadOrCreateSigningKey(path)
	if err != nil {
		return auth.SigningKeys{}, err
	}
	if keys.Empty() {
		return auth.SigningKeys{}, fmt.Errorf("the session signing key file %s is empty: put its key back, delete it to have a new key written (which signs out everyone signed in under the old one), or set DISPATCH_SIGNING_KEY", path)
	}
	return keys, nil
}

// devSignInSharedSigningKeyLabel separates the cookie key dev sign-in derives from every key a
// production server signs with.
const devSignInSharedSigningKeyLabel = "dispatch dev sign-in"

// devSignInSharedSigningKey is the cookie key every dev-sign-in process given shared derives, the
// base64url of HMAC-SHA256 keyed by shared over a fixed dev-only label. It is never shared itself,
// so a production DISPATCH_SIGNING_KEY pasted into DISPATCH_DEV_SIGNIN_SHARED_KEY signs no cookie,
// and seals no refresh token, that the production server it came from accepts.
func devSignInSharedSigningKey(shared string) string {
	mac := hmac.New(sha256.New, []byte(shared))
	mac.Write([]byte(devSignInSharedSigningKeyLabel))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// newDocumentService is the document service main serves the document websocket and the API's
// documents from: built, what main made from the rest of the configuration, with every setting the
// service takes from boot filled in and its origins beside serverURL (documentDeps). It answers
// those origins too, so the form of The Spec reads links against the same list (api.NewSpecForm).
func newDocumentService(boot bootConfig, serverURL string, built docs.Deps) (*docs.Service, text.Origins) {
	deps := documentDeps(boot, serverURL, built)
	return docs.New(deps), deps.Origins
}

// documentDeps is built with every setting the document service takes from boot filled in, and
// its origins: serverURL, the canonical origin, then boot's served addresses and former addresses,
// built by the constructor api.NewDeps builds the API's with (text.ServerOrigins), so the document
// service and the API read one list and a server URL ending in `//` alike. The settings tests read
// its answer, as they build the router through appContextOptions, so dropping a hand-off here
// fails a case (TestDocumentDepsCarryEveryBootSetting, TestDocumentDepsReadLinksAsTheAPIDoes).
func documentDeps(boot bootConfig, serverURL string, built docs.Deps) docs.Deps {
	built.Settle = boot.SettleDelay
	built.MarkWait = boot.MarkWait
	built.UnrecordedMarkTTL = boot.UnrecordedMarkTTL
	built.EditNoticeQuiet = boot.EditNoticeQuiet
	built.MaxLiveRooms = boot.MaxLiveRooms
	built.MaxDocConnections = boot.MaxDocConnections
	built.TestHooks = boot.TestHooksEnabled
	built.Origins = text.ServerOrigins(serverURL, boot.ServedOrigins, boot.FormerOrigins)
	return built
}

// dashboardPublishTimeout bounds the boot's publish of its dashboard build and the prune after it.
// A first publish writes the whole build, 45 files and 5.4 MB for the dashboard of 2026-10-27; a
// restart on a stored build writes nothing.
const dashboardPublishTimeout = 60 * time.Second

// publishDashboard stores the dashboard build at webDistDir in the database
// (dashboard.Publish, stamped with buildCommit) and then prunes the builds no process needs any
// more (dashboard.Prune), both within timeout, and returns what it published: the build's id
// (routes.DashboardBuild's) and entry chunk among it. A dist with no index.html (the Go test
// rigs serve an empty directory) publishes nothing, logs that it did not, and returns the zero
// Published, whose empty build and entry say this process serves no dashboard. A failed publish
// is the error returned, and refuses the boot; a failed prune is logged and the start goes on,
// since it leaves only builds the next boot's prune deletes.
func publishDashboard(ctx context.Context, pool *store.Pool, webDistDir string, timeout time.Duration) (dashboard.Published, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	published, err := dashboard.Publish(ctx, pool, webDistDir, buildCommit)
	switch {
	case errors.Is(err, dashboard.ErrNoBuild):
		slog.Info("dispatch: no dashboard build to publish: the web dist holds no index.html", "dir", webDistDir)
	case err != nil:
		return dashboard.Published{}, err
	default:
		slog.Info("dispatch: published dashboard assets", "build", published.Build, "entry", published.Entry,
			"assets", published.Assets, "written", published.Written)
	}
	// The prune keeps every build a live server process serves (processes.Live, read here at boot)
	// beside the newest dashboard.KeepNewest. This process registers only once it listens, after
	// this, so it is not among them yet; the publish above has just renewed its build's
	// last_started_at, which puts it among the newest.
	liveBuilds, err := api.LiveDashboardBuilds(ctx, pool)
	if err != nil {
		slog.Error("dispatch: prune dashboard builds", "error", err)
		return published, nil
	}
	pruned, err := dashboard.Prune(ctx, pool, liveBuilds)
	if err != nil {
		slog.Error("dispatch: prune dashboard builds", "error", err)
		return published, nil
	}
	slog.Info("dispatch: pruned dashboard builds", "builds", pruned.Builds, "assets", pruned.Assets)
	return published, nil
}

// decidedWordingRestoreTimeout bounds the boot's restoration of decided asks' wordings. On the
// 2026-10-11 production dump (3,739 asks, 82,153 events) the restoration and its marking of the
// documents it leaves owed took 0.17-0.77 s.
const decidedWordingRestoreTimeout = 30 * time.Second

// repoRenamesReadTimeout bounds the boot's read of the rename pairs (store.ReadRepoRenames).
// The read is of a table of tens of rows, so the bound is reached only when another session
// holds a lock on that table, and a boot that waited for it would not serve.
const repoRenamesReadTimeout = 30 * time.Second

// restoreDecidedWordings is the boot's restoration of the wording each decided ask was decided on,
// where a task of an earlier release reworded it, and its marking owed of each such block ask's own
// document and copies (docs.Service.RestoreDecidedWordings), bounded by timeout. Each ask it
// restored has its own line; this logs their count and the copies' count. A restoration that fails
// or runs out of time is logged and the start goes on, since each document's next settlement
// restores its own asks.
func restoreDecidedWordings(ctx context.Context, documents *docs.Service, timeout time.Duration) {
	bootTask(ctx, clock.Real(), timeout, "dispatch: restore decided asks' wordings", "dispatch: restored decided asks' wordings",
		func(ctx context.Context) ([]any, error) {
			restored, copies, err := documents.RestoreDecidedWordings(ctx)
			if err != nil {
				return nil, err
			}
			return []any{"restored", restored, "copies", copies}, nil
		})
}

const reviewContentHashFillTimeout = 30 * time.Second

// fillReviewContentHashes pins reviews from before the hash columns were added.
func fillReviewContentHashes(ctx context.Context, pool *store.Pool, timeout time.Duration) {
	bootTask(ctx, clock.Real(), timeout, "dispatch: fill reviews' content hashes", "dispatch: filled reviews' content hashes",
		func(ctx context.Context) ([]any, error) {
			result, err := docs.FillReviewContentHashes(ctx, pool)
			return []any{"filled", result.Filled, "unhashable", result.Unhashable}, err
		})
}

// repoRenamePassTimeout bounds the boot's repository rename pass: one short transaction for each
// line of fields (store.repoRenameLines). A pass that reaches the bound fails the transaction in
// flight and the lines after it, and the next boot writes what is left. The pass's count of the
// rows left has a bound of its own after this one, so the summary says what the bound left.
const repoRenamePassTimeout = 30 * time.Second

// renameRepositories is the boot's pass that writes, in every stored repository field, the new
// name of each rename pair in place of its old name (store.RewriteRenamedRepositories), bounded by
// timeout. pairs and readErr are what the boot's read of the pairs answered. A read that failed is
// one failure of the pass, which then has no pairs and writes nothing, and the rows left on an old
// name are unknown, since the pairs are. The pass logs its own lines; this logs its summary at
// every boot, at INFO when nothing failed and no old name is known to be left, and at ERROR
// otherwise, with left=unknown where nothing counted it. Either way the start goes on, and the
// next boot tries again.
func renameRepositories(ctx context.Context, pool *store.Pool, pairs []store.RepoRename, readErr error, timeout time.Duration) {
	const summary = "dispatch: rewrote renamed repositories' old names"
	bootTask(ctx, clock.Real(), timeout, summary, summary, func(ctx context.Context) ([]any, error) {
		pass := store.RewriteRenamedRepositories(ctx, pool, pairs)
		if readErr != nil {
			pass.Failures++
			pass.Left = store.RepoRenamesLeft{}
		}
		return pass.LogArgs(), pass.Err()
	})
}

// issueAskRepairBootTimeout bounds the boot's repair of the asks of closed and reopened issues.
// Each issue commits on its own, so a repair cut short keeps what it repaired, and the interval
// pass (api.RunIssueAskRepair) repairs what it left.
const issueAskRepairBootTimeout = 30 * time.Second

// repairIssueAsks is the boot's repair of the asks a close or a reopen by a release older than
// the withdrawal left (api.RepairIssueAsks), bounded by timeout: open asks on closed issues are
// withdrawn, and withdrawn asks on open issues are restored. It sweeps only the closed issues'
// documents marked owing a settlement within the last api.IssueAskRepairInterval, so a boot does
// not read every closed issue's documents before it serves; the interval pass's first run sweeps
// them all. Each issue it repairs has its own line; this logs the counts. A repair that fails or
// runs out of time is logged and the start goes on, since api.RunIssueAskRepair repairs the rest
// every api.IssueAskRepairInterval.
func repairIssueAsks(ctx context.Context, deps api.Deps, timeout time.Duration) {
	bootTask(ctx, clock.Real(), timeout, "dispatch: repair the asks of closed and reopened issues", "dispatch: repaired the asks of closed and reopened issues",
		func(ctx context.Context) ([]any, error) {
			markedSince := time.Now().Add(-api.IssueAskRepairInterval)
			repair, err := api.RepairIssueAsks(ctx, deps, &markedSince)
			return repair.LogArgs(), err
		})
}

// bootTask runs task, a repair the boot makes before it serves, bounded by timeout on clk, and logs
// what it reports: the counts task returns under done at INFO, or, when task fails or runs out of
// time, those counts and the error under failed at ERROR. Either way the start goes on.
func bootTask(ctx context.Context, clk bootClock, timeout time.Duration, failed, done string, task func(context.Context) ([]any, error)) {
	taskCtx, cancel := clk.WithTimeout(ctx, timeout)
	defer cancel()
	counts, err := task(taskCtx)
	if err != nil {
		slog.Error(failed, append(counts, "error", err)...)
		return
	}
	slog.Info(done, counts...)
}

// bootClock is the clock a boot task's bound runs on, and each read of the keyword fill's deferral
// line (searchFillTableHoldsRow), a narrowing of clock.Clock: clock.Real in main, and a
// clocktest.Fake in a test, which moves a bound or never moves it.
type bootClock interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// appContextOptions is what main hands routes.BuildAppContext: built, what main made from the
// configuration, with every setting the router takes from boot filled in. The settings tests build
// the router through it, so dropping any hand-off here fails a case.
func appContextOptions(boot bootConfig, built routes.AppContextOptions) routes.AppContextOptions {
	built.SignInRule = signInRule(boot)
	built.AgentTokens = boot.AgentTokens
	built.NewIssueLabel = boot.NewIssueLabel
	built.NewIssueSession = boot.NewIssueSession
	built.ServedOrigins = boot.ServedOrigins
	built.FormerOrigins = boot.FormerOrigins
	built.TrustedProxyRanges = boot.TrustedProxyRanges
	built.InsecureCookie = boot.InsecureCookie
	built.EnvoyURL = boot.EnvoyURL
	built.EnvoyToken = boot.EnvoyToken
	built.EnvoyAccountTokenFile = boot.EnvoyAccountTokenFile
	built.EnvoyGoogleAudience = boot.EnvoyGoogleAudience
	built.GitHubAPIBase = boot.GitHubAPIBase
	built.AgentSecretsURL = boot.AgentSecretsURL
	built.AgentSecretsTokenFile = boot.AgentSecretsTokenFile
	built.LegionStatusScope = boot.LegionStatusScope
	built.SearchHedgeAfter = boot.SearchHedgeAfter
	built.TestHooksEnabled = boot.TestHooksEnabled
	built.RouteRosterTTL = boot.RouteRosterTTL
	built.ListenerTakeoverWindow = boot.ListenerTakeoverWindow
	built.HorizonStallAfter = boot.HorizonStallAfter
	built.HorizonWarnEvery = boot.HorizonWarnEvery
	built.ListenerRosterUncached = boot.ListenerRosterUncached
	built.OutboxPublishes = !boot.NATSDisabled
	built.DevSignIn = boot.DevSignIn
	built.APIV1End = boot.APIV1End
	return built
}

// loadEnvoyConfig is envoy.json as Dispatch reads it: the files config.Load finds, the user file
// under the XDG_CONFIG_HOME row, overridden by the DISPATCH_SERVER_URL and NATS_URLS rows of the
// settings table. Each file config.Load found and did not read is logged at WARN once at start.
func loadEnvoyConfig(env settingValues, options config.LoadOptions) (*config.EnvoyConfig, error) {
	cfg, err := config.Load(env.lookup, options)
	if err != nil {
		return nil, err
	}
	for _, warning := range cfg.Warnings {
		slog.Warn(warning.Message, "path", warning.Path, "fix", warning.Fix)
	}
	return cfg, nil
}

// parsePort reads the port a setting names: decimal digits alone, 1-65535. The error names the
// setting, so a refusal says which variable to fix.
func parsePort(name, raw string) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid %s %q: want a port number 1-65535", name, raw)
	}
	return port, nil
}

// positiveSetting reads the positive whole number the setting name holds: decimal digits alone,
// at least 1, with whitespace at either end ignored; unset or empty, it is 0. The error names the
// setting and the value, so a refusal says which variable to fix.
func positiveSetting(env settingValues, name string) (int, error) {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || value < 1 {
		return 0, fmt.Errorf("%s=%q (expected a positive integer)", name, raw)
	}
	return value, nil
}

// apiV1End reads DISPATCH_API_V1_END, the instant /api/v1 ends, as time.RFC3339 parses it once
// whitespace at either end is trimmed (envoy-infra's gcp:Dispatch parses its apiV1End input the
// same way but untrimmed, so it refuses a value with such whitespace before it renders the
// variable); unset or empty, it is the zero time, no end. A value it cannot read refuses startup,
// since serving on would keep /api/v1 past the end the deployment set.
func apiV1End(env settingValues) (time.Time, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_API_V1_END"))
	if raw == "" {
		return time.Time{}, nil
	}
	end, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("DISPATCH_API_V1_END=%q is not an RFC 3339 time, such as 2027-01-01T00:00:00Z; leave it unset for no end of /api/v1", raw)
	}
	return end, nil
}

// searchFillDeferredLine is the line a process logs once at boot when DISPATCH_SEARCH_FILL=off
// keeps it from starting the keyword fill.
const searchFillDeferredLine = "dispatch: the keyword fill is deferred; this process fills no keyword table"

// searchFillTables are the tables the keyword fill writes: search_text_versions, the keyword
// table, and search_text_versions_fill, its cursor. searchFillTableHoldsRow writes their names into
// SQL, so they are fixed here and never read from input.
var searchFillTables = [...]string{"search_text_versions", "search_text_versions_fill"}

// searchFillReadBounds are the three bounds of each read of searchFillTableRows. Each read sets
// lock_timeout and statement_timeout in a transaction of its own, so Postgres itself ends a read
// that waits for a lock on its table (55P03, after lock) or that runs on for any reason (57014,
// after statement), and no read is left running at the server once the boot moves on. client is
// the client's own deadline for each table, for a server that answers nothing: pgx then closes the
// connection and asks the server to cancel the statement. The two reads run one after the other
// before the server listens, so they delay the boot by at most twice client in all; a lock on a
// table alone delays it by about lock for that table. A test process may stage client past its run
// instead (bootConfig.SearchFillReadTimeout).
type searchFillReadBounds struct{ lock, statement, client time.Duration }

// A deployment's lock timeout of the reads, and the margins the other two bounds keep past it. The
// statement timeout sits searchFillTableStatementMargin past the lock timeout, so a read that waits
// for a lock ends with 55P03 and never 57014. The client's deadline also covers taking a connection
// from the pool, a dial or a wait for a free one included, so it sits searchFillTableClientMargin
// past the statement timeout: a slow dial still leaves the server's own errors to end the read.
// A deployment's bounds are 5, 6 and 10 s.
const (
	searchFillTableLockTimeout     = 5 * time.Second
	searchFillTableStatementMargin = time.Second
	searchFillTableClientMargin    = 4 * time.Second
)

// searchFillTableLockTimeoutFloor is the shortest lock timeout resolveBootConfig takes from
// DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT. searchFillTableHoldsRow sends each timeout to Postgres in
// whole milliseconds, and Postgres reads a lock_timeout of 0 as no lock timeout, so a shorter one
// would leave a read that waits for a lock to end at the statement timeout, with 57014 and not
// 55P03.
const searchFillTableLockTimeoutFloor = time.Millisecond

// searchFillBounds are the read bounds with lock as the lock timeout, and zero is a deployment's,
// searchFillTableLockTimeout (bootConfig.SearchFillLockTimeout, which only a test process sets,
// and never below searchFillTableLockTimeoutFloor). The other two bounds keep their margins past
// it whatever lock is, so no setting can order them otherwise.
func searchFillBounds(lock time.Duration) searchFillReadBounds {
	if lock <= 0 {
		lock = searchFillTableLockTimeout
	}
	statement := lock + searchFillTableStatementMargin
	return searchFillReadBounds{lock: lock, statement: statement, client: statement + searchFillTableClientMargin}
}

// searchFillTableRows answers the deferral line's fields that say whether each of
// searchFillTables holds a row: <table>_rows=none or some, read by searchFillTableHoldsRow within
// bounds, the client's deadline armed on clk. A read that fails, a timeout included, gives
// <table>_rows=unknown and the error in <table>_rows_error, and the boot goes on: the line reports
// the tables and never decides whether the process starts. The line is how a deployment learns,
// from the boot log alone, that a process booted with the fill off found both tables empty.
func searchFillTableRows(ctx context.Context, pool *store.Pool, clk bootClock, bounds searchFillReadBounds) []any {
	fields := make([]any, 0, 4*len(searchFillTables))
	for _, table := range searchFillTables {
		key := table + "_rows"
		holdsRow, err := searchFillTableHoldsRow(ctx, pool, clk, table, bounds)
		switch {
		case err != nil:
			fields = append(fields, key, "unknown", key+"_error", err.Error())
		case holdsRow:
			fields = append(fields, key, "some")
		default:
			fields = append(fields, key, "none")
		}
	}
	return fields
}

// searchFillTableHoldsRow reads whether table holds a row by
// `select exists(select 1 from public.<table>)`, which reads no column and stops at the first
// visible row; it may scan dead rows before that one, which the statement timeout bounds. It reads
// in a read-only transaction of its own that first sets bounds' lock and statement timeouts, local
// to that transaction, under bounds' client deadline armed on clk: clock.Real in main, and a test's
// clocktest.Fake that the test never moves, so only Postgres's own timeouts end the read. The read
// takes ACCESS SHARE on the table and holds it until that transaction rolls back (the deferred
// Rollback) or its connection ends, normally milliseconds after the read; no statement timeout
// bounds how long it holds it. Row writes go on beside it, but a TRUNCATE or another statement that
// wants ACCESS EXCLUSIVE waits behind it for that long.
func searchFillTableHoldsRow(ctx context.Context, pool *store.Pool, clk bootClock, table string, bounds searchFillReadBounds) (bool, error) {
	ctx, cancel := clk.WithTimeout(ctx, bounds.client)
	defer cancel()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`,
		fmt.Sprintf("%dms", bounds.lock.Milliseconds()),
		fmt.Sprintf("%dms", bounds.statement.Milliseconds())); err != nil {
		return false, err
	}
	var holdsRow bool
	err = tx.QueryRow(ctx, "select exists(select 1 from public."+table+")").Scan(&holdsRow)
	return holdsRow, err
}

// searchFillOff reads DISPATCH_SEARCH_FILL: on, or unset, starts the keyword fill, and off defers
// it. Any other value refuses the boot, naming the variable.
func searchFillOff(env settingValues) (bool, error) {
	switch value := env.get("DISPATCH_SEARCH_FILL"); value {
	case "", "on":
		return false, nil
	case "off":
		return true, nil
	default:
		return false, fmt.Errorf("DISPATCH_SEARCH_FILL=%q (expected on or off)", value)
	}
}

// searchHedgeAfter reads DISPATCH_SEARCH_HEDGE_AFTER, a Go duration with whitespace at either end
// ignored: how long a search of the present lets its meaning statement run before it starts its
// keyword statement beside it. Unset or empty, it is 0, no hedge, and search runs the meaning
// statement under its whole bound and then one keyword read of 1 s, the fallback after the
// bound. A value that is not a positive duration below api.SearchStatementBound refuses the
// boot, naming the variable: a hedge at or past the bound would leave the keyword statement no
// time inside it.
func searchHedgeAfter(env settingValues) (time.Duration, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_SEARCH_HEDGE_AFTER"))
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 || value >= api.SearchStatementBound {
		return 0, fmt.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q (expected a positive Go duration below %s, the bound on a search statement, such as 9s; leave it unset for no hedge)", raw, api.SearchStatementBound)
	}
	return value, nil
}

// openFileStore is the uploaded-file store boot names (files.Open: gs://<bucket> is a Cloud
// Storage bucket, a bare name an S3 bucket), or nil when DISPATCH_FILE_STORE_BUCKET is unset,
// which keeps every file in Postgres. A nil interface, never a typed nil, so every caller's nil
// check reads the setting.
func openFileStore(ctx context.Context, boot bootConfig) (files.Store, error) {
	if boot.FileStoreBucket == "" {
		return nil, nil
	}
	return files.Open(ctx, boot.FileStoreBucket)
}

// serverBus is the options every NATS connection of the server is made with: it connects in the
// background (bus.WithConnectInBackground), so a bus that is down at boot or refuses the credential
// leaves the process serving and connects it once the bus answers, and it declares a connection
// whose packets stop coming back lost within seconds (bus.WithSilentCutDetection), so /healthz
// reports a cut bus within seconds of the cut.
func serverBus() []bus.DialOption {
	return []bus.DialOption{bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
}

// serverClient is the options a NATS client of the server connects with: extra, then serverBus's.
func serverClient(extra ...bus.ConnectOption) []bus.ConnectOption {
	for _, option := range serverBus() {
		extra = append(extra, option)
	}
	return extra
}

// dispatchHandler mounts the three probes the process serves - /healthz, /livez and /metrics -
// above every dashboard and API route, so each is answered whatever the router is doing. Go's
// ServeMux prefers the longer pattern, so "GET /healthz", "GET /livez" and "GET /metrics" win
// over the router's "/", which is also what keeps a scrape of /metrics from falling through to
// the SPA shell the router answers an unknown path with. /livez answers 204 and touches nothing:
// it says only that the process answers, for a liveness or startup probe, which must not wait on
// or fail with Postgres, NATS or the file store. /metrics is unauthenticated like the other two,
// so whoever reaches Dispatch's HTTP port can read it, and registry serves it.
//
// The handler it returns is the server's root handler, so refuseContentSniffing around it holds
// every answer the process writes.
func dispatchHandler(handler http.Handler, registry *metrics.Registry, database *store.Store, natsClient *bus.Client, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer, issuers issuers, reads *gitHubReads) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthzHandler(database, natsClient, publisher, fileStore, commit, announcer, issuers, reads))
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.Handle("GET /metrics", registry.Handler())
	mux.Handle("/", handler)
	return refuseContentSniffing(mux)
}

// refuseContentSniffing writes `X-Content-Type-Options: nosniff` on every answer, before the
// handler below it runs, so the header is set whoever writes the answer and whatever it answers:
// a probe, a route of the API table, the 404 of a path no route answers, a sign-in route, the
// GitHub proxy, or a refusal the router gives before any route. A browser that reads a body as a
// type it guessed from the bytes, rather than the type the answer names, can run text a person
// wrote as a page of Dispatch's own origin.
//
// The API table sets the same header on its own answers (api.compressAnswers), for the entry
// points that serve that table without this wrapper; setting the same value twice changes
// nothing.
func refuseContentSniffing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// issuers are the two OIDC issuers the process discovers in the background, as /healthz reports
// them: the sign-in issuer's code flow and the service-account token verifier, each nil when boot
// configures none.
type issuers struct {
	signIn        *oidc.CodeFlow
	serviceTokens *oidc.LazyVerifier
}

// gitHubReads is what /healthz names the GitHub reads from (githubreads): which of the four this
// process runs, and its copy of the record of each read's newest attempt. main builds it only
// where a GitHub App is configured, and nil names none (`github: null`).
type gitHubReads struct {
	// runs holds true for each read whose loop this process runs.
	runs map[githubreads.Read]bool
	// recordCopy is the copy githubreads.Copy.Run keeps, which a write by any process refreshes.
	recordCopy *githubreads.Copy
}

// gitHubReadState is the state /healthz names for one GitHub read.
type gitHubReadState string

const (
	// gitHubReadSucceeded: the newest recorded attempt sent requests to GitHub and noted no
	// failure.
	gitHubReadSucceeded gitHubReadState = "succeeded"
	// gitHubReadFailed: the newest recorded attempt noted a failure.
	gitHubReadFailed gitHubReadState = "failed"
	// gitHubReadNoAttempt: the record holds no attempt of the read yet.
	gitHubReadNoAttempt gitHubReadState = "no_attempt"
	// gitHubReadUnknown: this process has not read the record yet.
	gitHubReadUnknown gitHubReadState = "unknown"
	// gitHubReadOff: this process does not run the read.
	gitHubReadOff gitHubReadState = "off"
)

// gitHubReadEntry is one read's entry in /healthz's github member. gitHubReadEntryOf alone makes
// one: it sets At only where the state is an attempt the record holds, and Cause only where that
// attempt failed, so no entry says failed without its cause, or names a time or a cause its state
// does not carry.
type gitHubReadEntry struct {
	State gitHubReadState `json:"state"`
	// At is when the newest attempt was recorded, by the database's clock, in UTC.
	At *time.Time `json:"at"`
	// Cause is the newest attempt's first failure, at most githubreads.CauseLimit bytes.
	Cause *string `json:"cause"`
}

// gitHubReadEntryOf is read's entry: off when this process does not run it (runs false), unknown
// before the copy's first load (loaded false), no_attempt when the copy holds no row for it, and
// otherwise the row's own outcome, with its time, and with its cause when it failed.
func gitHubReadEntryOf(read githubreads.Read, runs, loaded bool, rows map[githubreads.Read]githubreads.Recorded) gitHubReadEntry {
	if !runs {
		return gitHubReadEntry{State: gitHubReadOff}
	}
	if !loaded {
		return gitHubReadEntry{State: gitHubReadUnknown}
	}
	row, recorded := rows[read]
	if !recorded {
		return gitHubReadEntry{State: gitHubReadNoAttempt}
	}
	at := row.At.UTC()
	if row.Succeeded {
		return gitHubReadEntry{State: gitHubReadSucceeded, At: &at}
	}
	cause := row.Cause
	return gitHubReadEntry{State: gitHubReadFailed, At: &at, Cause: &cause}
}

// gitHubReadsMember is /healthz's github member: one entry for each read, in the order
// githubreads.Reads names them. It is a struct and not a map so that the keys keep that order.
type gitHubReadsMember struct {
	WebhookRedelivery  gitHubReadEntry `json:"webhook_redelivery"`
	ArchitectureImport gitHubReadEntry `json:"architecture_import"`
	DeliveryReconcile  gitHubReadEntry `json:"delivery_reconcile"`
	CIReconcile        gitHubReadEntry `json:"ci_reconcile"`
}

// member is the github member of one answer, nil where no App is configured. It reads the copy
// once, so the four entries come from one load, and reads nothing else.
func (g *gitHubReads) member() *gitHubReadsMember {
	if g == nil {
		return nil
	}
	rows, loaded := g.recordCopy.Rows()
	entry := func(read githubreads.Read) gitHubReadEntry {
		return gitHubReadEntryOf(read, g.runs[read], loaded, rows)
	}
	return &gitHubReadsMember{
		WebhookRedelivery:  entry(githubreads.WebhookRedelivery),
		ArchitectureImport: entry(githubreads.ArchitectureImport),
		DeliveryReconcile:  entry(githubreads.DeliveryReconcile),
		CIReconcile:        entry(githubreads.CIReconcile),
	}
}

// logServiceTokens logs the issuer and audience boot verifies service-account tokens under, the
// issuer through redact.URL: oidc.IssuerRefusal has refused a credential in its userinfo, past its
// host, or in its query or fragment, and redact.URL prints none of a value that is no plain URL.
func logServiceTokens(boot bootConfig) {
	slog.Info("dispatch: verifying service-account tokens", "issuer", redact.URL(boot.OIDCIssuer), "audience", boot.OIDCAudience)
}

// serviceTokenVerifier is the verifier of the projected service-account tokens boot's
// DISPATCH_OIDC_ISSUER issues to DISPATCH_OIDC_AUDIENCE, nil when boot configures none. It reads
// nothing: the issuer is discovered in the background (oidc.LazyVerifier.Run, which main starts at
// boot) or by the first token, and until then a JWT-shaped bearer is answered 503.
func serviceTokenVerifier(boot bootConfig) *oidc.LazyVerifier {
	if boot.OIDCIssuer == "" {
		return nil
	}
	// A zero OIDCDiscoveryRetry, every deployment's, leaves discovery's waits as they are.
	return oidc.NewLazyVerifier(boot.OIDCIssuer, boot.OIDCAudience, oidcDiscoveryRetry(boot)...)
}

// oidcDiscoveryRetry is the discovery options both of boot's issuers take: the one wait
// DISPATCH_TEST_OIDC_DISCOVERY_RETRY sets, as the spacing between failed attempts and as the
// background loop's first wait, where it is set, and none of their own otherwise.
func oidcDiscoveryRetry(boot bootConfig) []oidc.LazyOption {
	return []oidc.LazyOption{
		oidc.WithDiscoveryRetrySpacing(boot.OIDCDiscoveryRetry),
		oidc.WithDiscoveryRetryFirst(boot.OIDCDiscoveryRetry),
	}
}

// brokerTokenVerifier decides callers presenting an access token the secrets broker issued, under
// the RFC 9449 DPoP scheme. It is built from the broker DISPATCH_AGENT_SECRETS_URL names, which
// the approval relays already call, Dispatch's own projected ServiceAccount token from
// DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE, which it already presents there, and the origins a
// proof's 'htu' may name (proofOrigins): DISPATCH_SERVER_URL's, each one DISPATCH_PROOF_ORIGINS
// adds, which is the one setting of its own, since a pod or a daemon calls Dispatch at an
// in-cluster address and signs the URL it calls, and each served address
// (DISPATCH_SERVED_ORIGINS), so an agent whose Dispatch URL is a served address signs for it,
// whatever Host its request arrives under. A former address (DISPATCH_FORMER_ORIGINS) is never
// one, so a proof naming it is refused everywhere. Spent proofs are recorded in Dispatch's own
// database (store.DPoPProofs), which the maintenance pass sweeps.
//
// It serves a read-only token (ciphertoken.Options.ServesReadOnly): one that holds read, which
// the broker mints from a read entry or narrows when a trade asks for read. Dispatch is the one
// service that asks for it, because its route table classes the GET rows such a token may call
// (the read class its declaration states, internal/dispatch/api), and every other route answers it
// 403 READ_ONLY_TOKEN before anything of the route runs. It serves a results token
// (ciphertoken.Options.ServesResults) for the same reason: the scope results alone, which the
// broker mints from a result entry for one CI run, reaches the routes whose declaration states
// ResultsScope and every other route answers it 403 RESULTS_ONLY_TOKEN.
// It serves an approve-only token too
// (ciphertoken.Options.ServesApproveOnly): the scope approve alone, which the broker mints for a
// person's approve grant and spends through its proxy, never released. The routes whose
// declaration states ApproveOnly are the routes such a token may call, and every other route
// answers it 403 APPROVE_ONLY_TOKEN before anything of the route runs.
//
// A deployment with no broker gets nil: Dispatch then has no such credential kind, and a DPoP
// presentation is refused as any non-bearer Authorization header has always been
// (401 UNAUTHORIZED).
func brokerTokenVerifier(boot bootConfig, database *store.Store, serverURL string) (*ciphertoken.Verifier, error) {
	if boot.AgentSecretsURL == "" {
		return nil, nil
	}
	return ciphertoken.New(ciphertoken.Options{
		BrokerURL: boot.AgentSecretsURL,
		Account:   ciphertoken.NewAccountToken(dispatchcipher.TokenFileSetting, boot.AgentSecretsTokenFile),
		Origins:   proofOrigins(serverURL, boot.ProofOrigins, boot.ServedOrigins),
		Replay:    store.NewDPoPProofs(database.Pool),
		// Dispatch's own rule for which address a request came from, the one its access log and
		// its other buckets read; the check itself has none, so this says whose proxy header is
		// trusted here: the address the router resolved under DISPATCH_TRUSTED_PROXY_RANGES
		// (auth.ForwardedAddress).
		Address: auth.ForwardedAddress,
		// The read class, the results list, the approve list and their gate are Dispatch's own
		// (internal/dispatch/api), so a read-only token reaches the reads of that class, a results
		// token the routes its list names and an approve-only token the routes the approve list
		// names, and no other route.
		ServesReadOnly:    true,
		ServesResults:     true,
		ServesApproveOnly: true,
	})
}

// proofOriginEntries reads DISPATCH_PROOF_ORIGINS: each comma-separated entry as the bare origin
// it is, written scheme://host. A value of nothing but whitespace is unset. An entry that is not a
// bare origin - empty, a scheme other than http or https, no host, a path, a query, a fragment or
// user info - refuses the start, naming the entry by its position and by its value where
// redact.URL prints it, as the DISPATCH_AGENT_SECRETS_URL refusal names its value.
func proofOriginEntries(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	origins := make([]string, 0, len(entries))
	for i, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("DISPATCH_PROOF_ORIGINS entry %d of %d is empty", i+1, len(entries))
		}
		parsed, err := url.Parse(entry)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
			parsed.Path != "" || parsed.User != nil || strings.ContainsAny(entry, "?#") {
			return nil, fmt.Errorf("DISPATCH_PROOF_ORIGINS entry %d of %d is %q (expected an origin: an absolute http(s) URL with no path, query, fragment or user)",
				i+1, len(entries), redact.URL(entry))
		}
		origins = append(origins, parsed.Scheme+"://"+parsed.Host)
	}
	return origins, nil
}

// parseTrustedProxyRanges reads DISPATCH_TRUSTED_PROXY_RANGES: each comma-separated entry,
// trimmed, a range netaddr.TrustedRange takes: a CIDR, IPv4 or IPv6 but no IPv4-mapped IPv6 prefix,
// which no peer's address is ever inside, written as the network it names (10.129.0.0/23, not
// 10.129.0.5/23, so the setting trusts what it says), with a prefix longer than /0, since
// 0.0.0.0/0 or ::/0 would trust every peer's X-Forwarded-For and let any caller pick the address
// it is logged and rate limited by. A value of nothing but whitespace is unset. It refuses an
// empty entry and any other, naming the entry by its position; nil for none.
func parseTrustedProxyRanges(value string) ([]netip.Prefix, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	ranges := make([]netip.Prefix, len(entries))
	for index, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d is empty", index+1, len(entries))
		}
		prefix, err := netaddr.TrustedRange(entry)
		switch {
		case errors.Is(err, netaddr.ErrRangeNotCIDR):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d must be a CIDR such as 192.0.2.0/24 or 2001:db8::/64", index+1, len(entries))
		case errors.Is(err, netaddr.ErrRangeMapped):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d is an IPv4-mapped IPv6 prefix, which no peer's address is ever inside, since the server reads each peer's address as the IPv4 address it holds: write it as an IPv4 prefix", index+1, len(entries))
		case errors.Is(err, netaddr.ErrRangeNotNetwork):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d must be written as the network it names, %s", index+1, len(entries), prefix.Masked())
		case errors.Is(err, netaddr.ErrRangeEveryPeer):
			return nil, fmt.Errorf("DISPATCH_TRUSTED_PROXY_RANGES entry %d of %d trusts every peer's X-Forwarded-For, so any caller would pick the address it is logged and rate limited by: name the proxies' own ranges", index+1, len(entries))
		}
		ranges[index] = prefix
	}
	return ranges, nil
}

// proofOrigins is every origin a broker token's proof may name in its 'htu': DISPATCH_SERVER_URL's
// first, the one a proof naming none of them is checked against, then each origin of each list
// added names, in order. An origin equal to one before it, compared without case as an origin's
// scheme and host are, is taken once rather than refused: a deployment lists the public origin
// again beside the in-cluster one, or a served address in DISPATCH_PROOF_ORIGINS too.
func proofOrigins(serverURL string, added ...[]string) []string {
	origins := []string{strings.TrimSuffix(serverURL, "/")}
	for _, origin := range slices.Concat(added...) {
		if !slices.ContainsFunc(origins, func(taken string) bool { return strings.EqualFold(taken, origin) }) {
			origins = append(origins, origin)
		}
	}
	return origins
}

// healthzHandler answers the readiness probe: 200 while this process can serve requests, which is
// while Postgres answers on the health pool's own connection, and 503 while it does not; `ok` says
// the same. The store's block schema never decides it: a store a newer build migrated is installed
// at this build's own version (pmdoc.Install), and the process keeps serving, so a release that
// ships a type migration takes no process of the previous build out of service. Nothing
// here waits on the shared pool, and each probe bounds its own wait
// (store.healthProbeTimeout, files.healthTimeout), which records why a probe that answers late is
// as bad as one that never answers. The database and file-store probes run side by side: each
// takes up to two seconds, and one after the other they would take four, past the three-second
// prober (the compose healthcheck and the deploy script). A probe that fails while the database is
// unreachable is right for readiness and wrong for liveness: a liveness probe on it would restart
// every server process during a database failover.
//
// `nats` reports whether the server's publisher is connected to NATS (null when NATS is disabled),
// and that is all it does: it never decides `ok`. A process serves reads and writes while the bus
// is down or cut, and its outbox publishes what was written once the bus answers again, so a probe
// that failed with the bus would take every server process out of service at once for an outage
// each of them can serve through. The client declares a cut connection lost within seconds even
// when no packet comes back to say so (bus.WithSilentCutDetection), so the field follows the bus
// that closely. A check that needs the bus asserts `nats: true` itself, as the e2e scripts do.
//
// Where a file store is configured, `files` reports whether its bucket answered, and likewise
// never decides `ok`: a bucket outage, a slow HeadBucket or a grant someone changed would
// otherwise take documents, asks and comments down with the files. A deploy check that wants the
// bucket asserts `files: true` itself.
//
// Where a sign-in issuer is configured, `signin` reports whether its discovery document has been
// read, and where a service-account token issuer is, `service_tokens` reports the same of that
// one; each is null when not configured. Neither decides `ok`: a process whose issuer is down
// serves agents and the people whose confirmation stands, answers only what needs the issuer 503,
// and discovers it in the background (oidc.CodeFlow.Run, oidc.LazyVerifier.Run), so failing the
// probe would take that service away for an outage it serves through. A deploy check that needs
// sign-in asserts `signin: true` itself.
//
// Where a GitHub App is configured, `github` names each GitHub read Dispatch makes under a lease
// (githubreads), `webhook_redelivery`, `architecture_import`, `delivery_reconcile` and
// `ci_reconcile` in that order, each with its newest attempt's `state`, `at` and `cause`; with no
// App it is null. The state is `succeeded` when that attempt sent GitHub requests and noted no
// failure, `failed` when it noted one, `no_attempt` while the record holds none, `unknown` before
// this process has read the record, and `off` where this process does not run the read (no App
// private key, or no NATS for the redelivery sweep and the CI reconcile). `at` is when a
// succeeded or failed attempt was recorded, by the database's clock, and `cause` a failed one's
// first failure, cut to githubreads.CauseLimit bytes; each is null where the state carries none.
// It never decides `ok` or the status: a process serves everything but GitHub's own reads while
// GitHub fails, so failing the probe would take every server process out of service for an outage
// each of them serves through. It is read from this process's copy of the record
// (githubreads.Copy), which a write by any process refreshes, so it adds no statement to the
// database and waits on nothing. The delivery intakes read GitHub too, for each webhook event, and
// report through `delivery_reconcile`: the delivery reconcile reads the same pull requests and
// runs with the same App every interval, so a failure of those reads shows there within one pass.
//
// Beside those it reports what is deployed: `commit`, the legion commit this process's binary
// was built from (null when the build did not stamp one), `fleet_commit`, the commit of the latest
// announcement that every live server process serves one build (startup.Announcer.FleetCommit:
// null when there is none, or before this process's announcer has first read the table, and up
// to one announcer interval behind the table, a read the announcer makes anyway, so the probe
// adds no statement to the database), and `schema_version`, the highest migration the database
// has applied, read by the same probe (null when the database did not answer). A deploy check
// compares commit and schema_version with the commit its image pin names and that commit's
// migrations, so neither is ever filled with a guess.
//
// `outbox_publisher` says whether this process publishes the events outbox now: true while it
// holds the outbox's publisher hold and the hold's deadline has not passed, false when it stands
// by, lost the hold, or runs with NATS disabled (publisher nil). One process of a deployment
// publishes at a time, so a healthy process may well report false, and it never decides `ok`.
//
// `idempotency_keys` is true on every build that judges a write's Idempotency-Key (INFRA-258,
// api/request_keys.go): the deploy check reads it (scripts/e2e/lib/dispatch-keyed-comment.ts), since
// an earlier Dispatch ignores the header and would run a retried write again. It is a fact of the
// binary, never of the probe, so it is true whatever the database or NATS answer.
func healthzHandler(database *store.Store, natsClient *bus.Client, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer, issuers issuers, reads *gitHubReads) http.HandlerFunc {
	var reportedCommit *string
	if commit != "" {
		reportedCommit = &commit
	}
	return func(w http.ResponseWriter, req *http.Request) {
		var filesOK *bool
		filesProbed := make(chan struct{})
		if fileStore != nil {
			go func() {
				defer close(filesProbed)
				reachable := true
				if err := fileStore.Healthy(req.Context()); err != nil {
					slog.Warn("dispatch: file store probe failed", "error", err)
					reachable = false
				}
				filesOK = &reachable
			}()
		} else {
			close(filesProbed)
		}
		databaseOK := database != nil && database.Pool != nil
		var schemaVersion *int
		if databaseOK {
			// A 503 that records no reason works against the point of the probe: a closed
			// pool, a deadline on a stalled link, an authentication failure and a refused
			// dial are four incidents with four next steps, and the body distinguishes
			// none of them. One line per failed poll, for as long as the outage lasts.
			version, err := database.Pool.Healthy(req.Context())
			if err != nil {
				slog.Warn("dispatch: health probe failed", "error", err)
				databaseOK = false
			} else {
				schemaVersion = &version
			}
		}
		var natsOK *bool
		if natsClient != nil {
			connected := natsClient.Connected()
			natsOK = &connected
		}
		var signInOK, serviceTokensOK *bool
		if issuers.signIn != nil {
			discovered := issuers.signIn.Discovered()
			signInOK = &discovered
		}
		if issuers.serviceTokens != nil {
			discovered := issuers.serviceTokens.Discovered()
			serviceTokensOK = &discovered
		}
		<-filesProbed
		ok := databaseOK
		status := http.StatusOK
		if !ok {
			status = http.StatusServiceUnavailable
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(struct {
			OK              bool               `json:"ok"`
			DB              bool               `json:"db"`
			NATS            *bool              `json:"nats"`
			Files           *bool              `json:"files"`
			SignIn          *bool              `json:"signin"`
			ServiceTokens   *bool              `json:"service_tokens"`
			GitHub          *gitHubReadsMember `json:"github"`
			Commit          *string            `json:"commit"`
			FleetCommit     *string            `json:"fleet_commit"`
			SchemaVersion   *int               `json:"schema_version"`
			OutboxPublisher bool               `json:"outbox_publisher"`
			IdempotencyKeys bool               `json:"idempotency_keys"`
		}{
			OK: ok, DB: databaseOK, NATS: natsOK, Files: filesOK, SignIn: signInOK, ServiceTokens: serviceTokensOK,
			GitHub: reads.member(), Commit: reportedCommit, FleetCommit: announcer.FleetCommit(), SchemaVersion: schemaVersion,
			OutboxPublisher: publisher.Publishing(), IdempotencyKeys: true,
		})
	}
}

// testHookDuration reads the test-only duration setting name into target, leaving target as it
// is when the setting is unset. Such a setting is refused without DISPATCH_TEST_HOOKS=1, and so
// is any value that is not a positive Go duration.
func testHookDuration(env settingValues, name string, testHooksEnabled bool, target *time.Duration) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fmt.Errorf("%s=%q (expected a positive Go duration)", name, raw)
	}
	*target = value
	return nil
}

// testHookBool reads the test-only yes/no setting name into target, leaving target as it is when
// the setting is unset. Such a setting is refused without DISPATCH_TEST_HOOKS=1; set, only "1"
// turns the hook on, so a value meant as a yes in another spelling leaves it off rather than
// quietly changing the server a test reads.
func testHookBool(env settingValues, name string, testHooksEnabled bool, target *bool) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	*target = raw == "1"
	return nil
}

// testHookCount reads the test-only count setting name into target, leaving target as it is when
// the setting is unset. Such a setting is refused without DISPATCH_TEST_HOOKS=1, and so is any
// value positiveSetting refuses.
func testHookCount(env settingValues, name string, testHooksEnabled bool, target *int) error {
	if strings.TrimSpace(env.get(name)) == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	value, err := positiveSetting(env, name)
	if err != nil {
		return err
	}
	*target = value
	return nil
}

// roleHolderWindows are the session windows Dispatch judges a role route's holder by, read
// through the helper the listener reads its own with (envconf.SessionWindows): the listener's
// two settings, their compiled defaults, a warning and the default for a value no duration can
// be read from, and a refusal to start for one that is not positive. It hands the helper the
// settings table's own lookup, so Dispatch still reads its environment in one place
// (settings.go, TestNoReaderBypassesTheSettingsTable).
//
// Both processes judge the same holder, so both carry the same values. Dispatch left to the
// compiled windows calls a holder gone whose horizon the deployment raised, counts its role
// route reached and marks the event published with nothing sent (forwardOf), while the
// listener, carrying the raise, still calls that holder unresponsive and keeps its claim: the
// event reaches it never (dispatch://INFRA-392).
func roleHolderWindows(env settingValues) (roles.Windows, error) {
	live, horizon, err := envconf.SessionWindows(slog.Default(), env.lookup)
	if err != nil {
		return roles.Windows{}, err
	}
	return roles.Windows{Live: live, Horizon: horizon}, nil
}

// resolveListen says where the server serves. With DISPATCH_LISTEN_FD it is the inherited socket
// that names, at the socket's own address, and DISPATCH_LISTEN_HOST and DISPATCH_PORT, each only
// when set, must name that address: no default stands in for one that is unset. An empty value
// reads as unset: without the socket an empty one is its default, and the listener reads an empty
// ENVOY_LISTEN_HOST or PORT as unset too. Without DISPATCH_LISTEN_FD, it is the address
// listenAddress builds, for main to bind. It only inspects the socket; main adopts it, so nothing a
// caller of resolveBootConfig gets owns a descriptor.
func resolveListen(env settingValues) (string, *listenfd.Socket, error) {
	descriptor, set := env.lookup("DISPATCH_LISTEN_FD")
	if !set {
		address, err := listenAddress(env)
		return address, nil, err
	}
	socket, err := listenfd.Inspect("DISPATCH_LISTEN_FD", descriptor)
	if err != nil {
		return "", nil, err
	}
	setting := func(name string) listenfd.Setting {
		value := strings.TrimSpace(env.get(name))
		return listenfd.Setting{Name: name, Value: value, Set: value != ""}
	}
	if err := socket.CheckAgainst(setting("DISPATCH_LISTEN_HOST"), setting("DISPATCH_PORT")); err != nil {
		return "", nil, err
	}
	return socket.Addr().String(), &socket, nil
}

// listenAddress builds the listen address from DISPATCH_LISTEN_HOST and DISPATCH_PORT
// (defaultListenPort when unset). An empty host binds every interface (the containerized
// production default); local compose deployments set 127.0.0.1. An IPv6 host may be written with
// or without brackets: one pair comes off here and JoinHostPort puts it back.
func listenAddress(env settingValues) (string, error) {
	host := strings.TrimSpace(env.get("DISPATCH_LISTEN_HOST"))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	port := strings.TrimSpace(env.get("DISPATCH_PORT"))
	if port == "" {
		port = defaultListenPort
	} else if _, err := parsePort("DISPATCH_PORT", port); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, port), nil
}
