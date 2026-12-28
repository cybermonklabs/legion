package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/redact"
)

type credentials struct {
	dispatch http.RoundTripper
	listener listenerCredential
}

// CredentialProbeReport names the sessions returned by Dispatch and the listener's role lookup.
// ListenerSessionWithheld means the listener named a holder the probe does not print (printable),
// and ListenerSession is then empty.
type CredentialProbeReport struct {
	DispatchSession, ListenerSession string
	ListenerSessionWithheld          bool
}

// ProbeCredentials checks the daemon's credentials without starting its workflow or renewing its token.
// Its error and its retry warnings print no words a service chose in an answer (answerFree), and
// no value an answer gave that has no id's form or holds a credential the probe presented
// (presentedCredentials): they go to a candidate Job's log, and a service may echo a credential.
func ProbeCredentials(ctx context.Context, cfg config.Config, getenv func(string) string, release string, log *slog.Logger) (CredentialProbeReport, error) {
	ctx = context.WithValue(ctx, answerFreeDetails{}, &presentedCredentials{})
	report, err := probeCredentials(ctx, cfg, getenv, release, log)
	return report, answerFree(ctx, err)
}

// answerFree is err as the probe prints it: withoutAnswers, with each credential the probe presented
// withheld from what remains, whatever way an answer brought it into the text.
func answerFree(ctx context.Context, err error) error {
	err = withoutAnswers(err)
	if err == nil {
		return nil
	}
	text := presentedIn(ctx).withheld(err.Error())
	if text == err.Error() {
		return err
	}
	return &answerFreeError{text: text, err: err}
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
	dispatchClient := daemonDispatchClient(cfg, cipherclient.NewTokenTransport(brokerClient, presentedIn(ctx).transport(http.DefaultTransport)), release, log, dispatch.WithoutContractDeclaration())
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
	report := CredentialProbeReport{DispatchSession: session, ListenerSession: listener.holder}
	if !presentedIn(ctx).printable(listener.holder) {
		report.ListenerSession, report.ListenerSessionWithheld = "", true
	}
	return report, nil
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
	client, broker, err := daemonBrokerClient(cfg, why, getenv, log, presentedIn(ctx))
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
	if err := checkDaemonCaller(ctx, caller, cfg.Project); err != nil {
		return "", err
	}
	if err := bootprobe.Run(ctx, "Dispatch read of the daemon's project", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		return daemonDispatch.CheckProjectRead(ctx, cfg.Project)
	}, bootTimeoutOf(ctx), unreachable)); err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.ProjectNotFound {
			return "", fmt.Errorf("Dispatch project %s does not exist or is not readable by %s, the person in the daemon's BROKER_EXCHANGE_ACCOUNTS entry: %w",
				cfg.Project, answerValue(ctx, caller.Owner), err)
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
	credential := listenerCredential{transport: cipherclient.NewTokenTransport(brokerClient, presentedIn(ctx).transport(http.DefaultTransport))}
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

// daemonBrokerClient trades the daemon's pod identity at the broker; sent, when not nil, records
// each subject token the trades present.
func daemonBrokerClient(cfg config.Config, why string, getenv func(string) string, log *slog.Logger, sent *presentedCredentials) (*cipherclient.Client, cipheraddr.Address, error) {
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
		BrokerURL: broker, Key: key, Subject: sent.source(identity), Session: dispatch.DaemonSession(cfg.Project),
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

func checkDaemonCaller(ctx context.Context, caller dispatch.Caller, project string) error {
	session := dispatch.DaemonSession(project)
	const entry = "the deployment must fix the secrets broker's exchange entry for the daemon's own account (BROKER_EXCHANGE_ACCOUNTS)"
	switch {
	case caller.Session == nil || *caller.Session != session:
		return fmt.Errorf("GET /api/v1/whoami answers the session %s for the daemon's broker token, not %s, and Dispatch refuses every write the daemon makes as %s with it (403 ACTOR_SESSION_MISMATCH): %s so that it fixes the session %s",
			answerValue(ctx, caller.Session), session, session, entry, session)
	case caller.Project == nil || *caller.Project != project:
		return fmt.Errorf("GET /api/v1/whoami answers the project %s for the daemon's broker token, not %s: the token's project is not the daemon's, which is a fault of the exchange entry that gave it, and %s so that it names the project %s",
			answerValue(ctx, caller.Project), project, entry, project)
	case caller.Owner == nil:
		return fmt.Errorf("GET /api/v1/whoami answers the owner null for the daemon's broker token, which names the daemon's project, and an exchange entry that names a project names the person it acts for: %s so that it names the person the daemon acts for",
			entry)
	}
	return nil
}

// answerValue names, in an error, a value a service's answer gave: quoted, and in the probe only
// when it is printable.
func answerValue(ctx context.Context, value *string) string {
	switch {
	case value == nil:
		return "null"
	case !presentedIn(ctx).printable(*value):
		return "(not printed: it has no id's form, or it holds a credential the probe presented)"
	}
	return strconv.Quote(*value)
}

// presentedCredentials holds each credential the probe presented: the subject token of each trade,
// and the bearer and the DPoP proof of each request to Dispatch and the listener. The daemon's boot
// holds none (a nil *presentedCredentials), and prints what its answers name.
type presentedCredentials struct {
	mu     sync.Mutex
	values []string
}

func presentedIn(ctx context.Context) *presentedCredentials {
	sent, _ := ctx.Value(answerFreeDetails{}).(*presentedCredentials)
	return sent
}

func (p *presentedCredentials) add(value string) {
	value = strings.TrimSpace(value)
	if p == nil || value == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.values, value) {
		p.values = append(p.values, value)
	}
}

// transport is base recording what each request presents; base itself outside the probe.
func (p *presentedCredentials) transport(base http.RoundTripper) http.RoundTripper {
	if p == nil {
		return base
	}
	return presentingTransport{base: base, sent: p}
}

type presentingTransport struct {
	base http.RoundTripper
	sent *presentedCredentials
}

// errRedirectElsewhere, errLocationUnparsed and unreadAnswer say a failure net/http would say with
// words of the answer: a redirect's Location, or a status line or header it could not read.
var (
	errRedirectElsewhere = errors.New("its answer redirects to another origin, which the probe does not follow (the Location is not printed)")
	errLocationUnparsed  = errors.New("its answer redirects to a Location that does not parse as a URL (the Location is not printed)")
)

type unreadAnswer struct{ err error }

func (e *unreadAnswer) Error() string {
	return "its answer could not be read as HTTP (the reader's error quotes the answer, and is not printed)"
}
func (e *unreadAnswer) Unwrap() error { return e.err }

// RoundTrip records what r presents, and fails with no words of the answer where net/http would
// quote them: it sends no redirect to another origin, refuses a redirect whose Location does not
// parse, and replaces an error that came after the answer's first byte.
func (t presentingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Response != nil && (r.Response.Request == nil || !sameOrigin(r.URL, r.Response.Request.URL)) {
		return nil, errRedirectElsewhere
	}
	if _, credential, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok {
		t.sent.add(credential)
	}
	t.sent.add(r.Header.Get("DPoP"))
	var answered atomic.Bool
	traced := r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{GotFirstResponseByte: func() { answered.Store(true) }}))
	response, err := t.base.RoundTrip(traced)
	if err != nil {
		if answered.Load() {
			return nil, &unreadAnswer{err: err}
		}
		return nil, err
	}
	switch response.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		if location := response.Header.Get("Location"); location != "" {
			if _, err := r.URL.Parse(location); err != nil {
				_ = response.Body.Close()
				return nil, errLocationUnparsed
			}
		}
	}
	return response, nil
}

func sameOrigin(a, b *url.URL) bool {
	return b != nil && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// source is identity recording each subject token it gives a trade; identity itself outside the probe.
func (p *presentedCredentials) source(identity cipherclient.Source) cipherclient.Source {
	if p == nil {
		return identity
	}
	return presentingSource{Source: identity, sent: p}
}

type presentingSource struct {
	cipherclient.Source
	sent *presentedCredentials
}

func (s presentingSource) Token(ctx context.Context) (string, string, error) {
	token, kind, err := s.Source.Token(ctx)
	s.sent.add(token)
	return token, kind, err
}

// presentedWithheld stands for a credential the probe presented in the text it prints.
const presentedWithheld = "(a credential the probe presented, not printed)"

// withheld is text with each credential the probe presented replaced by presentedWithheld; text
// itself outside the probe.
func (p *presentedCredentials) withheld(text string) string {
	if p == nil {
		return text
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	words := make([]redact.Word, 0, len(p.values))
	for _, credential := range p.values {
		words = append(words, redact.Word{Text: credential, Shown: presentedWithheld, Exact: true})
	}
	shown, _ := redact.Withheld(text, words)
	return shown
}

// idForm is the form of the ids an answer names: a session, a project, a person.
var idForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+-]{0,127}$`)

// printable reports whether the probe may print value, which an answer gave: an empty value, or one
// with an id's form that holds no credential the probe presented, nor a run of one
// (redact.Withheld). Outside the probe every value is printable.
func (p *presentedCredentials) printable(value string) bool {
	if p == nil || value == "" {
		return true
	}
	if !idForm.MatchString(value) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	words := make([]redact.Word, 0, len(p.values))
	for _, credential := range p.values {
		words = append(words, redact.Word{Text: credential})
	}
	shown, ok := redact.Withheld(value, words)
	return ok && shown == value
}
