package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/natsurl"
)

// The settings of the webhook redelivery sweep (redeliver.Sweeper). GitHub does not redeliver a
// webhook delivery that failed, and its delivery endpoints take only the App's own token, so the
// listener that receives the GitHub App's webhook asks for each failed delivery again with that
// App's key. Only that listener sets webhookRedeliveryEnv on; every other listener, an edge one
// among them, leaves it unset.
const (
	// webhookRedeliveryEnv is on or off, and off when unset.
	webhookRedeliveryEnv = "ENVOY_WEBHOOK_REDELIVERY"
	// webhookRedeliveryClientIDEnv is the App's client ID, the issuer its token names.
	webhookRedeliveryClientIDEnv = "ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID"
	// webhookRedeliveryKeyEnv is the App's private key, a PEM or the base64 of one (auth.AppKey).
	webhookRedeliveryKeyEnv = "ENVOY_WEBHOOK_REDELIVERY_APP_KEY"
	// webhookRedeliveryKeyFileEnv is the path of a file holding the App's private key in either form
	// webhookRedeliveryKeyEnv takes, which the sweep reads again at the start of each sweep
	// (appKeyFile), so a key rotated in the file needs no restart. The key comes from one of the two
	// settings alone.
	webhookRedeliveryKeyFileEnv = "ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE"
	// webhookRedeliveryHookEnv names the hook whose state the sweep keeps (redeliver.Sweeper.Hook);
	// unset keeps the bucket's unprefixed keys.
	webhookRedeliveryHookEnv = "ENVOY_WEBHOOK_REDELIVERY_HOOK"
	// webhookRedeliveryAPIBaseEnv is the GitHub API origin the sweep calls, GitHub's own when unset.
	webhookRedeliveryAPIBaseEnv = "ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE"
)

// webhookRedeliveryOnlySettings are the settings the sweep alone reads, each of which refuses the
// start while the sweep is off, so a configuration applied in part is not a silent one.
var webhookRedeliveryOnlySettings = []string{
	webhookRedeliveryClientIDEnv,
	webhookRedeliveryKeyEnv,
	webhookRedeliveryKeyFileEnv,
	webhookRedeliveryHookEnv,
	webhookRedeliveryAPIBaseEnv,
}

// defaultGitHubAPIBase is GitHub's own API origin, which the sweep calls unless
// webhookRedeliveryAPIBaseEnv names another.
const defaultGitHubAPIBase = "https://api.github.com"

// webhookRedeliveryPace spaces the sweep's redelivery requests a second apart, as GitHub's REST
// best practices ask of a large number of POSTs (redeliver.Sweeper.Pace).
const webhookRedeliveryPace = time.Second

// webhookRedeliveryListingPace spaces the sweep's listing requests at least 200 milliseconds apart
// (redeliver.Sweeper.ListingPace): at most 300 a minute, so two sweepers that overlap during a
// rollout stay under GitHub's 900 points a minute for the endpoint.
const webhookRedeliveryListingPace = 200 * time.Millisecond

// webhookRedeliveryIntervalBuild is a test build's interval between sweeps, as time.ParseDuration
// reads it, which every test build of the listener sets with -ldflags (promptListenerBuildFlags),
// so a process test sees a second sweep within its own run; it acts only on a listener whose test
// turns the sweep on. It is empty in every other build, which keeps redeliver.Interval.
var webhookRedeliveryIntervalBuild string

// listenerWebhookRedeliveryInterval is the interval Run waits about after each sweep
// (redeliver.Sweeper.Run): webhookRedeliveryIntervalBuild when a build set it, redeliver.Interval
// otherwise.
var listenerWebhookRedeliveryInterval = listenerBuildDuration("webhookRedeliveryIntervalBuild", webhookRedeliveryIntervalBuild, redeliver.Interval)

// webhookRedelivery is the sweep's settings as webhookRedeliverySetting read them. The App's key is
// held by the clients that sign with it alone, github or keyFile's: no field, line or error carries
// it. requests and sweeps are the sweep's counters, nil until countOn registers them.
type webhookRedelivery struct {
	clientID string
	hook     string
	apiBase  string
	// github is the client of the key webhookRedeliveryKeyEnv holds, and publicKey that key's
	// fingerprint (appKeyFingerprint). Both are empty when the key is in keyFile, the file
	// webhookRedeliveryKeyFileEnv names, which is nil otherwise.
	github    *githubapp.Client
	publicKey string
	keyFile   *appKeyFile
	requests  *metrics.Counter
	sweeps    *metrics.Counter
}

// gitHub is the sweep's GitHub: github, or with the key in a file, the client of the key the last
// refreshKey read (keyFileGitHub).
func (r *webhookRedelivery) gitHub() redeliver.GitHub {
	if r.keyFile != nil {
		return keyFileGitHub{file: r.keyFile}
	}
	return r.github
}

// refreshKey reads the key file again (appKeyFile.refresh), logging its changes on logger; a key
// from webhookRedeliveryKeyEnv is read once, at the start.
func (r *webhookRedelivery) refreshKey(logger *slog.Logger) {
	if r.keyFile != nil {
		r.keyFile.refresh(logger)
	}
}

// keyAttrs are the start line's attributes of the App's key, none of its bytes: key_from, env or
// file; key_file, the file's path; and public_key_sha256, the key's fingerprint
// (appKeyFingerprint).
func (r *webhookRedelivery) keyAttrs() []slog.Attr {
	if r.keyFile != nil {
		return []slog.Attr{slog.String("key_from", "file"), slog.String("key_file", r.keyFile.path), slog.String("public_key_sha256", r.keyFile.fingerprint())}
	}
	return []slog.Attr{slog.String("key_from", "env"), slog.String("public_key_sha256", r.publicKey)}
}

// countOn registers on met the counter of every request the sweep sends GitHub
// (redeliver.RequestsMetric), which the sweep counts on from its first request, and the counter of
// its sweeps by result (redeliver.SweepsMetric), whose series start at 0; only a listener that
// runs the sweep carries them.
func (r *webhookRedelivery) countOn(met *metrics.Registry) {
	r.requests = redeliver.NewRequestsCounter(met)
	r.sweeps = redeliver.NewSweepsCounter(met)
}

// webhookRedeliverySetting reads the sweep's settings through getenv: nil when webhookRedeliveryEnv
// is unset, empty or off, and the sweep's settings when it is on. It refuses, naming the setting:
// any other value of webhookRedeliveryEnv; on, without a client ID, or with neither or both of
// webhookRedeliveryKeyEnv and webhookRedeliveryKeyFileEnv; a key auth.AppKey cannot read, never
// quoting it; a key file the start cannot read or whose key auth.AppKey cannot read, naming its
// path (openAppKeyFile); a hook redeliver.ValidHook refuses; an API base that is no absolute
// http(s) URL with a host, or that holds a user, a password, a query or a fragment; and, while off,
// any setting of webhookRedeliveryOnlySettings, naming webhookRedeliveryEnv.
func webhookRedeliverySetting(getenv func(string) string) (*webhookRedelivery, error) {
	switch value := getenv(webhookRedeliveryEnv); value {
	case "", "off":
		var set []string
		for _, name := range webhookRedeliveryOnlySettings {
			if strings.TrimSpace(getenv(name)) != "" {
				set = append(set, name)
			}
		}
		if len(set) > 0 {
			return nil, fmt.Errorf("%s set while %s is not on: the webhook redelivery sweep alone reads it, so set %s=on or unset it",
				strings.Join(set, ", "), webhookRedeliveryEnv, webhookRedeliveryEnv)
		}
		return nil, nil
	case "on":
	default:
		return nil, fmt.Errorf("%s=%q: the setting is on or off", webhookRedeliveryEnv, value)
	}
	settings := &webhookRedelivery{
		clientID: strings.TrimSpace(getenv(webhookRedeliveryClientIDEnv)),
		hook:     strings.TrimSpace(getenv(webhookRedeliveryHookEnv)),
		apiBase:  strings.TrimSpace(getenv(webhookRedeliveryAPIBaseEnv)),
	}
	if settings.clientID == "" {
		return nil, fmt.Errorf("%s=on needs %s: the GitHub App's client ID, which its token names as issuer", webhookRedeliveryEnv, webhookRedeliveryClientIDEnv)
	}
	key := strings.TrimSpace(getenv(webhookRedeliveryKeyEnv))
	keyFile := strings.TrimSpace(getenv(webhookRedeliveryKeyFileEnv))
	switch {
	case key != "" && keyFile != "":
		return nil, fmt.Errorf("%s and %s are both set: the GitHub App's private key comes from one of them, so unset the other",
			webhookRedeliveryKeyEnv, webhookRedeliveryKeyFileEnv)
	case key == "" && keyFile == "":
		return nil, fmt.Errorf("%s=on needs %s, the GitHub App's private key as a PEM or the base64 of one, or %s, the path of a file that holds it",
			webhookRedeliveryEnv, webhookRedeliveryKeyEnv, webhookRedeliveryKeyFileEnv)
	}
	var pem string
	if key != "" {
		var err error
		if pem, err = auth.AppKey(webhookRedeliveryKeyEnv, key); err != nil {
			return nil, err
		}
	}
	if settings.hook != "" {
		if err := redeliver.ValidHook(settings.hook); err != nil {
			return nil, fmt.Errorf("%s: %w", webhookRedeliveryHookEnv, err)
		}
	}
	if settings.apiBase == "" {
		settings.apiBase = defaultGitHubAPIBase
	} else if err := gitHubAPIBaseRefusal(settings.apiBase); err != nil {
		return nil, err
	}
	newClient := func(pem string) (*githubapp.Client, error) {
		return githubapp.New(&auth.AppConfig{ClientID: settings.clientID, PEM: pem}, settings.apiBase)
	}
	if keyFile != "" {
		file, err := openAppKeyFile(keyFile, newClient)
		if err != nil {
			return nil, err
		}
		settings.keyFile = file
		return settings, nil
	}
	github, err := newClient(pem)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", webhookRedeliveryEnv, err)
	}
	settings.github, settings.publicKey = github, appKeyFingerprint(pem)
	return settings, nil
}

// gitHubAPIBaseRefusal is why raw, webhookRedeliveryAPIBaseEnv's value, is refused, or nil: a user
// name, a password or a query or fragment in it, none of which the API's origin has and each of
// which net/http would carry into the errors the sweep logs, or no absolute http(s) URL with a
// host, named through redact.URL.
func gitHubAPIBaseRefusal(raw string) error {
	const setting, what = webhookRedeliveryAPIBaseEnv, "the GitHub API's base URL"
	parsed, err := url.Parse(raw)
	if err == nil {
		switch {
		case parsed.User != nil:
			return fmt.Errorf("%s cannot be read: it holds a user name or a password, which %s has none of", setting, what)
		case natsurl.UserinfoPastHost(parsed):
			return errors.New(setting + " cannot be read: " + natsurl.UserinfoPastHostReason)
		case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#"):
			return fmt.Errorf("%s cannot be read: it holds a query or a fragment, which %s has none of", setting, what)
		}
	}
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s=%q (expected an absolute http(s) URL with a host)", setting, redact.URL(raw))
	}
	return nil
}

// newWebhookRedeliverySweeper is the sweep of settings, its state in the bucket
// envoy_webhook_redelivery at replicas copies (ENVOY_NATS_REPLICAS), opened over client's
// connection at the start of each sweep (redeliver.Sweeper.Open): a sweep while the client has no
// connection fails, logged, and asks GitHub nothing, and one after the client replaced a closed
// connection opens the bucket on the new one. It waits for the gate (redeliver.Sweeper.Gate): it
// sends GitHub nothing unless a Dispatch of this release holds the lease of the sweep an earlier
// Dispatch ran, and has carried that Dispatch's limits into the sweep's hold
// (cmd/dispatch, redelivery_gate.go). Its Open reads the key file again first (refreshKey), at the
// start of each sweep and before the sweep reads its hold or its gate or sends GitHub anything, so
// a rotated key signs the next sweep's requests and no request reads the file between the gate's
// check and its send (keyFileGitHub); the file's changes are logged on logger.
func newWebhookRedeliverySweeper(settings *webhookRedelivery, client *bus.Client, replicas int, logger *slog.Logger) *redeliver.Sweeper {
	open := func(ctx context.Context) (bus.KeyValue, error) {
		settings.refreshKey(logger)
		conn := client.ConnectedConn()
		if conn == nil {
			return bus.KeyValue{}, errors.New("NATS is not connected, so the sweep's state cannot be opened yet")
		}
		return redeliver.OpenState(ctx, conn, client.JS(), replicas)
	}
	return &redeliver.Sweeper{
		GitHub:      settings.gitHub(),
		Hook:        settings.hook,
		Gate:        true,
		Open:        open,
		Logger:      logger,
		Requests:    settings.requests,
		Sweeps:      settings.sweeps,
		Clock:       clock.Real(),
		Pace:        webhookRedeliveryPace,
		ListingPace: webhookRedeliveryListingPace,
	}
}

// startWebhookRedelivery logs the sweep's start line and runs it until ctx ends: a sweep at once,
// then one about every listenerWebhookRedeliveryInterval. The start line names where the App's key
// came from and its fingerprint (webhookRedelivery.keyAttrs). The channel it returns is closed once
// the sweep has returned, which the shutdown waits for before it drains NATS, as it waits for the
// other loops that read a KV bucket (listenerLoops.kvLoopsDone).
func startWebhookRedelivery(ctx context.Context, settings *webhookRedelivery, client *bus.Client, replicas int, logger *logging.Logger) <-chan struct{} {
	sweeper := newWebhookRedeliverySweeper(settings, client, replicas, logger.Slog())
	logger.Info(webhookRedeliveryEnv+"=on: the listener asks GitHub to redeliver each failed delivery of the App's webhook",
		append([]slog.Attr{
			slog.String("app_client_id", settings.clientID),
			slog.String("interval", listenerWebhookRedeliveryInterval.String()),
			slog.String("hook", settings.hook),
			slog.String("github_api_base", settings.apiBase),
		}, settings.keyAttrs()...)...)
	logger.Warn("webhook redelivery gate: this sweep sends only while a Dispatch of this release keeps this key open, so that Dispatch's DISPATCH_REDELIVERY_HOOK must equal ENVOY_WEBHOOK_REDELIVERY_HOOK",
		slog.String("key", redeliver.GateKey(settings.hook)),
		slog.String("hook", settings.hook))
	done := make(chan struct{})
	go func() {
		defer close(done)
		sweeper.Run(ctx, listenerWebhookRedeliveryInterval)
	}()
	return done
}
