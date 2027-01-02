package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type credentials struct {
	dispatch http.RoundTripper
	listener listenerCredential
}

type brokerRenewalHooks struct {
	after   func(time.Duration) <-chan time.Time
	renewed func(context.Context, *cipherclient.Token) error
}

func settleCredentials(ctx context.Context, cfg config.Config, envoyToken, release string, declareEvery time.Duration, getenv func(string) string, log *slog.Logger, hooks ...brokerRenewalHooks) (credentials, error) {
	brokerClient, held, err := tradeBrokerCredential(ctx, cfg, getenv, log)
	if err != nil {
		return credentials{}, err
	}
	dispatchTransport, dispatchClient, err := dispatchCredential(ctx, cfg, release, brokerClient, log)
	if err != nil {
		return credentials{}, err
	}
	listener, err := listenerCredentialOf(ctx, cfg, envoyToken, brokerClient, log)
	if err != nil {
		return credentials{}, err
	}
	settled := credentials{dispatch: dispatchTransport, listener: listener}
	if brokerClient != nil {
		var renewal brokerRenewalHooks
		if len(hooks) > 0 {
			renewal = hooks[0]
		}
		go renewBrokerCredential(ctx, brokerClient, held, dispatch.DaemonSession(cfg.Project), log, renewal)
	}
	if dispatchClient != nil && declareEvery > 0 {
		go declareContract(ctx, dispatchClient, declareEvery, log)
	}
	return settled, nil
}

const contractDeclarationEvery = 5 * time.Minute

func declareContract(ctx context.Context, client *dispatch.HTTPClient, period time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := client.Whoami(ctx); err != nil && ctx.Err() == nil {
				log.Warn("legion daemon's declaration of its contract to Dispatch failed; the next comes at its time", "every", period, "error", err)
			}
		}
	}
}

func brokerReason(cfg config.Config) string {
	var reasons []string
	if cfg.DispatchTokenBroker {
		reasons = append(reasons, "dispatch_token_broker is set")
	}
	if cfg.ListenerPresentsBrokerToken() {
		reasons = append(reasons, "envoy_token_file is unset beside runtime.kubernetes.agent_secrets.exchange_audience")
	}
	return strings.Join(reasons, " and ")
}

const brokerCredentialProbe = "daemon's broker credential trade"

func tradeBrokerCredential(ctx context.Context, cfg config.Config, getenv func(string) string, log *slog.Logger) (*cipherclient.Client, *cipherclient.Token, error) {
	why := brokerReason(cfg)
	if why == "" {
		return nil, nil, nil
	}
	client, broker, err := daemonBrokerClient(cfg, why, getenv, log)
	if err != nil {
		return nil, nil, err
	}
	var held *cipherclient.Token
	err = bootprobe.Run(ctx, brokerCredentialProbe, readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		var err error
		// arch: sends id=daemon-broker in="Legion daemon" to="Secrets broker" via="HTTP or HTTPS" crosses="Daemon identity exchanges and GitHub App identity or installation reads" direction="two-way" when="dispatch_token_broker=true or runtime.kubernetes.agent_secrets.exchange_audience"
		held, err = client.Token(ctx)
		return err
	}, bootTimeoutOf(ctx), tradeTransient))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded at %s: %w",
			why, dispatch.DaemonSession(cfg.Project), broker, err)
	}
	return client, held, nil
}

const dispatchCredentialLine = "legion daemon's Dispatch credential"

func dispatchCredential(ctx context.Context, cfg config.Config, release string, brokerClient *cipherclient.Client, log *slog.Logger) (http.RoundTripper, *dispatch.HTTPClient, error) {
	if cfg.DispatchURL == "" {
		return nil, nil, nil
	}
	transport := cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport)
	daemonDispatch := daemonDispatchClient(cfg, transport, release)
	var caller dispatch.Caller
	err := bootprobe.Run(ctx, "Dispatch whoami of the daemon's credential", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		var err error
		caller, err = daemonDispatch.Whoami(ctx)
		return err
	}, bootTimeoutOf(ctx), dispatch.Unreachable))
	if err != nil {
		return nil, nil, err
	}
	if err := checkDaemonCaller(caller, cfg.Project); err != nil {
		return nil, nil, err
	}
	if err := bootprobe.Run(ctx, "Dispatch read of the daemon's project", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		return daemonDispatch.CheckProjectRead(ctx, cfg.Project)
	}, bootTimeoutOf(ctx), dispatch.Unreachable)); err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.ProjectNotFound {
			return nil, nil, fmt.Errorf("Dispatch project %s does not exist or is not readable by %s, the person in the daemon's BROKER_EXCHANGE_ACCOUNTS entry: %w",
				cfg.Project, whoamiValue(caller.Person), err)
		}
		return nil, nil, fmt.Errorf("check read access to Dispatch project %s: %w", cfg.Project, err)
	}
	attrs := []any{"credential", "broker", "session", dispatch.DaemonSession(cfg.Project)}
	if cfg.DispatchTokenTransitionFile != "" {
		attrs = append(attrs, "transitionFile", cfg.DispatchTokenTransitionFile)
	}
	log.Info(dispatchCredentialLine, attrs...)
	return transport, daemonDispatch, nil
}

func daemonDispatchClient(cfg config.Config, transport http.RoundTripper, release string) *dispatch.HTTPClient {
	options := []dispatch.Option{dispatch.Release(release)}
	if cfg.DispatchTokenBroker {
		options = append(options, dispatch.WritesAs(dispatch.DaemonSession(cfg.Project)))
	}
	return dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), transport, options...)
}

const listenerCredentialLine = "legion daemon's Envoy listener credential"

type listenerCredential struct {
	bearer        string
	transport     http.RoundTripper
	sourceSession string
}

func listenerCredentialOf(ctx context.Context, cfg config.Config, envoyToken string, brokerClient *cipherclient.Client, log *slog.Logger) (listenerCredential, error) {
	if !cfg.ListenerPresentsBrokerToken() {
		return listenerCredential{bearer: envoyToken}, nil
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return listenerCredential{}, err
	}
	credential := listenerCredential{
		transport:     cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport),
		sourceSession: dispatch.DaemonSession(cfg.Project),
	}
	lookup := credential.publisher(cfg.EnvoyURL).RoleHolder
	err = bootprobe.Run(ctx, "Envoy listener role lookup under the daemon's broker token", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		_, err := lookup(ctx, string(claim.ControllerToken(project)))
		if refused := (*notify.RoleLookupRefused)(nil); errors.As(err, &refused) && fault.EnvoyBootLookup(refused.Status) == nil {
			return nil
		}
		return err
	}, bootTimeoutOf(ctx), listenerUnanswered))
	if err != nil {
		if !tradeTransient(err) {
			return listenerCredential{}, fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded again for the boot's role lookup at the Envoy listener at envoy_url %s: %w",
				brokerReason(cfg), dispatch.DaemonSession(cfg.Project), cfg.EnvoyURL, err)
		}
		return listenerCredential{}, fmt.Errorf("envoy_token_file is unset, so the daemon presents its broker token to the Envoy listener at envoy_url %s, which does not answer it as the listener: %w; the listener must take broker tokens (ENVOY_AGENT_SECRETS_URL and the settings beside it), and envoy_url must be its ENVOY_PUBLIC_URL, the origin every proof names",
			cfg.EnvoyURL, err)
	}
	log.Info(listenerCredentialLine, "credential", "broker", "session", credential.sourceSession)
	return credential, nil
}

func listenerUnanswered(err error) bool {
	var outage *notify.RoleLookupOutage
	if errors.As(err, &outage) {
		f := fault.EnvoyBootLookup(outage.Status)
		return f != nil && f.Class == fault.Transient
	}
	var refused *notify.RoleLookupRefused
	var unreadable *notify.UnreadableRoleLookup
	return !errors.As(err, &refused) && !errors.As(err, &unreadable) && tradeTransient(err)
}

func (p plan) roles(envoyURL string, pool *store.Pool, log *slog.Logger) notify.Roles {
	listener := p.listener.publisher(envoyURL)
	var side notify.Roles = listener
	if p.roleService != nil {
		side = notify.BySide(p.roleService, listener)
	}
	return epochKeeper{Roles: side, pool: pool, log: log}
}

func (c listenerCredential) publisher(envoyURL string) *notify.HTTPPublisher {
	if c.transport != nil {
		return notify.NewWithTransport(envoyURL, c.transport, c.sourceSession)
	}
	return notify.New(envoyURL, c.bearer)
}

func renewBrokerCredential(ctx context.Context, client *cipherclient.Client, held *cipherclient.Token, session string, log *slog.Logger, hooks brokerRenewalHooks) {
	var due <-chan time.Time
	wait := time.Until(client.RenewalAt(held))
	if hooks.after != nil {
		due = hooks.after(wait)
	} else {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		due = timer.C
	}
	select {
	case <-ctx.Done():
		return
	case <-due:
	}
	onToken := hooks.renewed
	if onToken == nil {
		onToken = func(context.Context, *cipherclient.Token) error { return nil }
	}
	if err := client.Run(ctx, onToken); err != nil {
		log.Error("legion daemon's broker credential renewal stopped", "session", session, "error", err)
	}
}

func daemonBrokerClient(cfg config.Config, why string, getenv func(string) string, log *slog.Logger) (*cipherclient.Client, cipheraddr.Address, error) {
	RecordBrokerTLSTimeouts(tlsTimeouts)
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s, so the daemon trades its own pod identity for its broker credential: %w", why, err)
	}
	if identity == nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s, so the daemon's credential is its own pod identity traded at the secrets broker, and %s names none: a daemon pod sets it to %s, with %s naming its projected service-account token",
			why, cipherclient.IdentityVar, cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar)
	}
	broker := cipheraddr.New(strings.TrimSpace(getenv(cipherclient.BrokerURLVar)))
	if broker.Empty() {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s, so the daemon trades its own pod identity for its broker credential, and %s names no secrets broker to trade it at",
			why, cipherclient.BrokerURLVar)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s: the key the daemon's trade proves: %w", why, err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: dispatch.DaemonSession(cfg.Project),
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: log,
	})
	if err != nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s: %w", why, err)
	}
	return client, broker, nil
}

func RecordBrokerTLSTimeouts(r *tlstimeout.Recorder) {
	cipherclient.SetTransport(tlstimeout.Transport(clientBase, r))
}

func tradeTransient(err error) bool {
	var refused *cipherclient.RefusedError
	return !(errors.As(err, &refused) && refused.Permanent())
}

func checkDaemonCaller(caller dispatch.Caller, project string) error {
	session := dispatch.DaemonSession(project)
	const entry = "the deployment must fix the secrets broker's exchange entry for the daemon's own account (BROKER_EXCHANGE_ACCOUNTS)"
	switch {
	case caller.Session == nil || *caller.Session != session:
		return fmt.Errorf("GET /api/v2/me answers the session %s for the daemon's broker token, not %s, and Dispatch refuses every write the daemon makes as %s with it (403 ACTOR_SESSION_MISMATCH): %s so that it fixes the session %s",
			whoamiValue(caller.Session), session, session, entry, session)
	case caller.Project == nil || *caller.Project != project:
		return fmt.Errorf("GET /api/v2/me answers the project %s for the daemon's broker token, not %s: the token's project is not the daemon's, which is a fault of the exchange entry that gave it, and %s so that it names the project %s",
			whoamiValue(caller.Project), project, entry, project)
	case caller.Person == nil:
		return fmt.Errorf("GET /api/v2/me answers the person null for the daemon's broker token, which names the daemon's project, and an exchange entry that names a project names the person it acts for: %s so that it names the person the daemon acts for",
			entry)
	}
	return nil
}

func whoamiValue(value *string) string {
	if value == nil {
		return "null"
	}
	return strconv.Quote(*value)
}
