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
)

type credentials struct {
	dispatch http.RoundTripper
	listener listenerCredential
}

// CredentialProbeReport names the sessions returned by Dispatch and the listener's role lookup.
type CredentialProbeReport struct {
	DispatchSession, ListenerSession string
}

// ProbeCredentials checks the daemon's credentials without starting its workflow or renewing its token.
// Its error and its retry warnings print no words a service chose in an answer (withoutAnswers): they
// go to a candidate Job's log, and a service may echo the credential it refuses.
func ProbeCredentials(ctx context.Context, cfg config.Config, getenv func(string) string, release string, log *slog.Logger) (CredentialProbeReport, error) {
	report, err := probeCredentials(context.WithValue(ctx, answerFreeDetails{}, true), cfg, getenv, release, log)
	return report, withoutAnswers(err)
}

func probeCredentials(ctx context.Context, cfg config.Config, getenv func(string) string, release string, log *slog.Logger) (CredentialProbeReport, error) {
	if cfg.DispatchURL == "" {
		return CredentialProbeReport{}, errors.New("Dispatch: dispatch_url is required")
	}
	if err := refuseSharedDispatchBearer(cfg); err != nil {
		return CredentialProbeReport{}, fmt.Errorf("Dispatch: %w", err)
	}
	if cfg.EnvoyURL == "" {
		return CredentialProbeReport{}, errors.New("Envoy listener: envoy_url is required")
	}
	if !cfg.ListenerPresentsBrokerToken() {
		if cfg.EnvoyTokenFile != "" {
			return CredentialProbeReport{}, errors.New("Envoy listener: envoy_token_file selects the shared bearer; remove it and configure the agent_secrets exchange audience")
		}
		return CredentialProbeReport{}, errors.New("Envoy listener: the agent_secrets exchange audience is required for a broker credential")
	}
	ctx, cancel := context.WithTimeout(ctx, bootTimeoutOf(ctx))
	defer cancel()
	brokerClient, _, err := tradeBrokerCredential(ctx, cfg, getenv, log)
	if err != nil {
		return CredentialProbeReport{}, err
	}
	dispatchClient := daemonDispatchClient(cfg, cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport), release, log, dispatch.WithoutContractDeclaration())
	session, err := dispatchCredential(ctx, cfg, dispatchClient, log, probeDispatchRetry())
	if err != nil {
		return CredentialProbeReport{}, credentialServiceError("Dispatch", err)
	}
	_, listener, err := listenerCredentialOf(ctx, cfg, "", brokerClient, log)
	if err != nil {
		return CredentialProbeReport{}, credentialServiceError("Envoy listener", err)
	}
	if listener.fault != nil {
		return CredentialProbeReport{}, fmt.Errorf("Envoy listener: role lookup failed: %w", listener.fault)
	}
	return CredentialProbeReport{DispatchSession: session, ListenerSession: listener.holder}, nil
}

func probeDispatchRetry() func(error) bool {
	retried := false
	return func(err error) bool {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) {
			switch refusal.Status {
			case http.StatusUnauthorized:
				if refusal.Code == cipherclient.TokenNotActiveCode && !retried {
					retried = true
					return true
				}
				return false
			case http.StatusForbidden:
				return false
			}
		}
		return tradeTransient(err) && dispatch.Unreachable(err)
	}
}

func credentialServiceError(service string, err error) error {
	var identity *cipherclient.ProjectedTokenError
	if errors.As(err, &identity) {
		return fmt.Errorf("Local identity: %w", identity)
	}
	var broker *cipherclient.RefusedError
	if errors.As(err, &broker) {
		service = "Secrets broker"
	}
	var response *dispatch.Error
	if service == "Dispatch" && errors.As(err, &response) {
		return fmt.Errorf("Dispatch: HTTP %d: %w", response.Status, err)
	}
	return fmt.Errorf("%s: %w", service, err)
}

// answerQuoter is an error whose text quotes words a service chose in its answer, and that can say
// the same failure without them.
type answerQuoter interface {
	error
	Unquoted() string
}

// withoutAnswers is err with the text of each error in its chain that quotes a service's answer
// (answerQuoter) replaced by that error's Unquoted text. It unwraps to err.
func withoutAnswers(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	for _, quoter := range answerQuoters(err) {
		if quoted := quoter.Error(); quoted != "" {
			text = strings.ReplaceAll(text, quoted, quoter.Unquoted())
		}
	}
	if text == err.Error() {
		return err
	}
	return &answerFreeError{text: text, err: err}
}

func answerQuoters(err error) []answerQuoter {
	var found []answerQuoter
	var walk func(error)
	walk = func(err error) {
		if quoter, ok := err.(answerQuoter); ok {
			found = append(found, quoter)
		}
		switch wrapped := err.(type) {
		case interface{ Unwrap() error }:
			if inner := wrapped.Unwrap(); inner != nil {
				walk(inner)
			}
		case interface{ Unwrap() []error }:
			for _, inner := range wrapped.Unwrap() {
				if inner != nil {
					walk(inner)
				}
			}
		}
	}
	walk(err)
	return found
}

type answerFreeError struct {
	text string
	err  error
}

func (e *answerFreeError) Error() string { return e.text }
func (e *answerFreeError) Unwrap() error { return e.err }

type brokerRenewalHooks struct {
	after   func(time.Duration) <-chan time.Time
	renewed func(context.Context, *cipherclient.Token) error
}

func settleCredentials(ctx context.Context, cfg config.Config, envoyToken, release string, declareEvery time.Duration, getenv func(string) string, log *slog.Logger, hooks ...brokerRenewalHooks) (credentials, error) {
	brokerClient, held, err := tradeBrokerCredential(ctx, cfg, getenv, log)
	if err != nil {
		return credentials{}, err
	}
	var transport http.RoundTripper
	var dispatchClient *dispatch.HTTPClient
	if cfg.DispatchURL != "" {
		transport = cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport)
		dispatchClient = daemonDispatchClient(cfg, transport, release, log)
		if _, err := dispatchCredential(ctx, cfg, dispatchClient, log, dispatch.Unreachable); err != nil {
			return credentials{}, err
		}
	}
	listener, _, err := listenerCredentialOf(ctx, cfg, envoyToken, brokerClient, log)
	if err != nil {
		return credentials{}, err
	}
	if brokerClient != nil {
		var renewal brokerRenewalHooks
		if len(hooks) > 0 {
			renewal = hooks[0]
		}
		go renewBrokerCredential(ctx, brokerClient, held, dispatch.DaemonSession(cfg.Project), log, renewal)
	}
	if dispatchClient != nil {
		go declareContract(ctx, dispatchClient, declareEvery, log)
	}
	return credentials{dispatch: transport, listener: listener}, nil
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
		return nil, nil, fmt.Errorf("Local identity: %w", err)
	}
	var held *cipherclient.Token
	err = bootprobe.Run(ctx, brokerCredentialProbe, readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		var err error
		held, err = client.Token(ctx)
		return err
	}, bootTimeoutOf(ctx), tradeTransient))
	if err != nil {
		return nil, nil, credentialServiceError("Secrets broker", fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded at %s: %w",
			why, dispatch.DaemonSession(cfg.Project), broker, err))
	}
	return client, held, nil
}

const dispatchCredentialLine = "legion daemon's Dispatch credential"

func dispatchCredential(ctx context.Context, cfg config.Config, daemonDispatch *dispatch.HTTPClient, log *slog.Logger, unreachable func(error) bool) (string, error) {
	var caller dispatch.Caller
	err := bootprobe.Run(ctx, "Dispatch whoami of the daemon's credential", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		var err error
		caller, err = daemonDispatch.Whoami(ctx)
		return err
	}, bootTimeoutOf(ctx), unreachable))
	if err != nil {
		return "", err
	}
	if err := checkDaemonCaller(caller, cfg.Project); err != nil {
		return "", err
	}
	if err := bootprobe.Run(ctx, "Dispatch read of the daemon's project", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		return daemonDispatch.CheckProjectRead(ctx, cfg.Project)
	}, bootTimeoutOf(ctx), unreachable)); err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.ProjectNotFound {
			return "", fmt.Errorf("Dispatch project %s does not exist or is not readable by %s, the person in the daemon's BROKER_EXCHANGE_ACCOUNTS entry: %w",
				cfg.Project, whoamiValue(caller.Owner), err)
		}
		return "", fmt.Errorf("check read access to Dispatch project %s: %w", cfg.Project, err)
	}
	attrs := []any{"credential", "broker", "session", *caller.Session}
	if cfg.DispatchTokenTransitionFile != "" {
		attrs = append(attrs, "transitionFile", cfg.DispatchTokenTransitionFile)
	}
	log.Info(dispatchCredentialLine, attrs...)
	return *caller.Session, nil
}

func daemonDispatchClient(cfg config.Config, transport http.RoundTripper, release string, log *slog.Logger, extra ...dispatch.Option) *dispatch.HTTPClient {
	options := []dispatch.Option{dispatch.Release(release), dispatch.Logs(log)}
	if cfg.DispatchTokenBroker {
		options = append(options, dispatch.WritesAs(dispatch.DaemonSession(cfg.Project)))
	}
	return dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), transport, append(options, extra...)...)
}

const listenerCredentialLine = "legion daemon's Envoy listener credential"

type listenerCredential struct {
	bearer    string
	transport http.RoundTripper
}

type listenerLookup struct {
	holder string
	fault  *notify.RoleLookupRefused
}

func listenerCredentialOf(ctx context.Context, cfg config.Config, envoyToken string, brokerClient *cipherclient.Client, log *slog.Logger) (listenerCredential, listenerLookup, error) {
	if !cfg.ListenerPresentsBrokerToken() {
		return listenerCredential{bearer: envoyToken}, listenerLookup{}, nil
	}
	credential := listenerCredential{transport: cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport)}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return listenerCredential{}, listenerLookup{}, err
	}
	lookup := credential.publisher(cfg.EnvoyURL).RoleHolder
	var answer listenerLookup
	err = bootprobe.Run(ctx, "Envoy listener role lookup under the daemon's broker token", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		holder, _, err := lookup(ctx, string(claim.ControllerToken(project)))
		answer.holder = holder
		if refused := (*notify.RoleLookupRefused)(nil); errors.As(err, &refused) && fault.EnvoyBootLookup(refused.Status) == nil {
			answer.fault = refused
			return nil
		}
		return err
	}, bootTimeoutOf(ctx), listenerUnanswered))
	if err != nil {
		if !tradeTransient(err) {
			return listenerCredential{}, listenerLookup{}, fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded again for the boot's role lookup at the Envoy listener at envoy_url %s: %w",
				brokerReason(cfg), dispatch.DaemonSession(cfg.Project), cfg.EnvoyURL, err)
		}
		return listenerCredential{}, listenerLookup{}, fmt.Errorf("envoy_token_file is unset, so the daemon presents its broker token to the Envoy listener at envoy_url %s, which does not answer it as the listener: %w; the listener must take broker tokens (ENVOY_AGENT_SECRETS_URL and the settings beside it), and envoy_url must be its ENVOY_PUBLIC_URL, the origin every proof names",
			cfg.EnvoyURL, err)
	}
	log.Info(listenerCredentialLine, "credential", "broker", "session", dispatch.DaemonSession(cfg.Project))
	return credential, answer, nil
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

func (c listenerCredential) publisher(envoyURL string) *notify.HTTPPublisher {
	if c.transport != nil {
		return notify.NewWithTransport(envoyURL, c.transport)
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
	var identity *cipherclient.ProjectedTokenError
	var refused *cipherclient.RefusedError
	return !errors.As(err, &identity) && !(errors.As(err, &refused) && refused.Permanent())
}

func checkDaemonCaller(caller dispatch.Caller, project string) error {
	session := dispatch.DaemonSession(project)
	const entry = "the deployment must fix the secrets broker's exchange entry for the daemon's own account (BROKER_EXCHANGE_ACCOUNTS)"
	switch {
	case caller.Session == nil || *caller.Session != session:
		return fmt.Errorf("GET /api/v1/whoami answers the session %s for the daemon's broker token, not %s, and Dispatch refuses every write the daemon makes as %s with it (403 ACTOR_SESSION_MISMATCH): %s so that it fixes the session %s",
			whoamiValue(caller.Session), session, session, entry, session)
	case caller.Project == nil || *caller.Project != project:
		return fmt.Errorf("GET /api/v1/whoami answers the project %s for the daemon's broker token, not %s: the token's project is not the daemon's, which is a fault of the exchange entry that gave it, and %s so that it names the project %s",
			whoamiValue(caller.Project), project, entry, project)
	case caller.Owner == nil:
		return fmt.Errorf("GET /api/v1/whoami answers the owner null for the daemon's broker token, which names the daemon's project, and an exchange entry that names a project names the person it acts for: %s so that it names the person the daemon acts for",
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
