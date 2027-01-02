package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	webhookRedeliveryEnv         = "ENVOY_WEBHOOK_REDELIVERY"
	webhookRedeliveryClientIDEnv = "ENVOY_WEBHOOK_REDELIVERY_APP_CLIENT_ID"
	webhookRedeliveryKeyEnv      = "ENVOY_WEBHOOK_REDELIVERY_APP_KEY"
	webhookRedeliveryKeyFileEnv  = "ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE"
	webhookRedeliveryHookEnv     = "ENVOY_WEBHOOK_REDELIVERY_HOOK"
	webhookRedeliveryAPIBaseEnv  = "ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE"
)

var webhookRedeliveryOnlySettings = []string{
	webhookRedeliveryClientIDEnv,
	webhookRedeliveryKeyEnv,
	webhookRedeliveryKeyFileEnv,
	webhookRedeliveryHookEnv,
	webhookRedeliveryAPIBaseEnv,
}

const defaultGitHubAPIBase = "https://api.github.com"

const webhookRedeliveryPace = time.Second

const webhookRedeliveryListingPace = 200 * time.Millisecond

var webhookRedeliveryIntervalBuild string

var listenerWebhookRedeliveryInterval = listenerBuildDuration("webhookRedeliveryIntervalBuild", webhookRedeliveryIntervalBuild, redeliver.Interval)

var webhookRedeliveryHoldBackoffBuild string

var listenerWebhookRedeliveryHoldBackoff = listenerBuildDuration("webhookRedeliveryHoldBackoffBuild", webhookRedeliveryHoldBackoffBuild, redeliver.HoldBackoff)

type webhookRedelivery struct {
	clientID    string
	hook        string
	apiBase     string
	github      *githubapp.Client
	publicKey   string
	keyFile     *appKeyFile
	conditional *githubapp.ConditionalReads
	requests    *metrics.Counter
	sweeps      *metrics.Counter
	holds       *metrics.Counter
}

func (r *webhookRedelivery) gitHub() redeliver.GitHub {
	if r.keyFile != nil {
		return keyFileGitHub{file: r.keyFile}
	}
	return r.github
}

func (r *webhookRedelivery) refreshKey(logger *slog.Logger) {
	if r.keyFile != nil {
		r.keyFile.refresh(logger)
	}
}

// keepListingDurably keeps the answer to each page of the delivery listing a sweep reads in the
// redelivery bucket state opens as well as in the process's conditional reads
// (redeliver.ListingValidator), so a listener started later sends each such page with the kept
// ETag and GitHub answers an unchanged page with a 304, as main's Dispatch got while its one
// process kept every page's answer; ListingValidator states the bucket's bound on reads, writes
// and keys. It answers the store, which the sweep flushes before it lets another process take the
// hook's lease (redeliver.Sweeper.BeforeLeaseYield, redeliver.FlushListingValidator).
func (r *webhookRedelivery) keepListingDurably(state func(context.Context) (bus.KeyValue, error)) githubapp.DurableRead {
	listing := redeliver.ListingValidator(state, r.hook)
	r.conditional.KeepDurably(listing)
	return listing
}

func (r *webhookRedelivery) keyAttrs() []slog.Attr {
	if r.keyFile != nil {
		return []slog.Attr{slog.String("key_from", "file"), slog.String("key_file", r.keyFile.path), slog.String("public_key_sha256", r.keyFile.fingerprint())}
	}
	return []slog.Attr{slog.String("key_from", "env"), slog.String("public_key_sha256", r.publicKey)}
}

func (r *webhookRedelivery) countOn(met *metrics.Registry) {
	r.requests = redeliver.NewRequestsCounter(met)
	r.sweeps = redeliver.NewSweepsCounter(met)
	r.holds = met.NewCounter(webhookRedeliveryHoldsMetric, "Rate-limit holds written by the webhook redelivery sweep")
	for _, cause := range []githubrate.Cause{githubrate.CauseBudgetFloor, githubrate.CauseOwnBackoff} {
		r.holds.Declare([2]string{"caller", redeliver.Caller}, [2]string{"cause", string(cause)})
	}
}

const webhookRedeliveryHoldsMetric = "envoy_webhook_redelivery_holds_total"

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
	key := strings.TrimSpace(getenv(webhookRedeliveryKeyEnv))
	keyFile := strings.TrimSpace(getenv(webhookRedeliveryKeyFileEnv))
	switch {
	case settings.clientID == "" || (key == "" && keyFile == ""):
		return nil, fmt.Errorf("%s=on needs the GitHub App's client ID in %s and a private key in %s or a key file in %s",
			webhookRedeliveryEnv, webhookRedeliveryClientIDEnv, webhookRedeliveryKeyEnv, webhookRedeliveryKeyFileEnv)
	case key != "" && keyFile != "":
		return nil, fmt.Errorf("%s and %s are both set: the GitHub App's private key comes from one of them, so unset the other",
			webhookRedeliveryKeyEnv, webhookRedeliveryKeyFileEnv)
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
	// Every client a rotated key file builds reads through one cache of conditional reads, as
	// main's Dispatch kept one for its whole process, so a rotation sends no unconditional GET
	// where the kept ETag would have had GitHub answer 304.
	conditional := githubapp.NewConditionalReads()
	settings.conditional = conditional
	newClient := func(pem string) (*githubapp.Client, error) {
		return githubapp.New(&auth.AppConfig{ClientID: settings.clientID, PEM: pem}, settings.apiBase, githubapp.WithConditionalReads(conditional))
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

var webhookRedeliveryEventWait = 2 * listenerWebhookRedeliveryInterval

func redeliveryState(client *bus.Client, replicas int) func(context.Context) (bus.KeyValue, error) {
	return func(ctx context.Context) (bus.KeyValue, error) {
		conn := client.ConnectedConn()
		if conn == nil {
			return bus.KeyValue{}, bus.ErrReconnecting
		}
		return redeliver.OpenState(ctx, conn, client.JS(), replicas)
	}
}

func newWebhookRedeliverySweeper(settings *webhookRedelivery, client *bus.Client, replicas int, logger *slog.Logger) *redeliver.Sweeper {
	state := redeliveryState(client, replicas)
	open := func(ctx context.Context) (bus.KeyValue, error) {
		settings.refreshKey(logger)
		return state(ctx)
	}
	return &redeliver.Sweeper{
		GitHub:    settings.gitHub(),
		Hook:      settings.hook,
		Gate:      true,
		EventWait: webhookRedeliveryEventWait,
		Open:      open,
		AwaitNATS: client.AwaitConnected,
		Logger:    logger,
		Requests:  settings.requests,
		Sweeps:    settings.sweeps,
		ReportHold: func(limit limitstate.Limit, _ int) {
			settings.holds.Inc([2]string{"caller", redeliver.Caller}, [2]string{"cause", string(limit.Cause)})
		},
		Clock:       clock.Real(),
		Pace:        webhookRedeliveryPace,
		ListingPace: webhookRedeliveryListingPace,
		HoldBackoff: listenerWebhookRedeliveryHoldBackoff,
	}
}

// holdLease makes sweeper sweep as holder, the hook's lease holder, and keeps the answers of the
// listing it reads in the bucket state opens (keepListingDurably). Before each pass marks the
// lease idle, and before the stop releases it, the sweeper writes the pages it read since the
// store's last Save (redeliver.Sweeper.BeforeLeaseYield), so that no sweeper that takes the lease
// next saves a page before they are written, and a listener started later places them as this one
// would have. That write sends GitHub nothing.
func (r *webhookRedelivery) holdLease(sweeper *redeliver.Sweeper, state func(context.Context) (bus.KeyValue, error), holder string) {
	listing := r.keepListingDurably(state)
	sweeper.Holder = holder
	sweeper.BeforeLeaseYield = func(ctx context.Context) { redeliver.FlushListingValidator(ctx, listing) }
}

func startWebhookRedelivery(ctx context.Context, settings *webhookRedelivery, settler *redeliverySettler, client *bus.Client, replicas int, holder string, logger *logging.Logger) <-chan struct{} {
	sweeper := newWebhookRedeliverySweeper(settings, client, replicas, logger.Slog())
	sweeper.Dispatch = client
	settings.holdLease(sweeper, redeliveryState(client, replicas), holder)
	logger.Info(webhookRedeliveryEnv+"=on: the listener asks GitHub to redeliver each failed delivery of the App's webhook",
		append([]slog.Attr{
			slog.String("app_client_id", settings.clientID),
			slog.String("interval", listenerWebhookRedeliveryInterval.String()),
			slog.String("hook", settings.hook),
			slog.String("github_api_base", settings.apiBase),
			slog.String("holder", holder),
			slog.String("event_wait", webhookRedeliveryEventWait.String()),
		}, settings.keyAttrs()...)...)
	logger.Warn("webhook redelivery gate: this sweep sends only while a Dispatch of this release keeps this key open, so that Dispatch's DISPATCH_REDELIVERY_HOOK must equal ENVOY_WEBHOOK_REDELIVERY_HOOK",
		slog.String("key", redeliver.GateKey(settings.hook)),
		slog.String("hook", settings.hook))
	done := make(chan struct{})
	var loops sync.WaitGroup
	loops.Go(func() { sweeper.Run(ctx, listenerWebhookRedeliveryInterval) })
	if settler != nil {
		loops.Go(func() { settler.run(ctx, redeliveryState(client, replicas)) })
	}
	go func() {
		loops.Wait()
		close(done)
	}()
	return done
}
