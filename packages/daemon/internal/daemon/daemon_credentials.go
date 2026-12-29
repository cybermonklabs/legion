package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/sjawhar/envoy/answerreason"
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
	"github.com/sjawhar/legion/daemon/internal/store"
)

type credentials struct {
	dispatch http.RoundTripper
	listener listenerCredential
}

// CredentialProbeReport names the sessions returned by Dispatch and the listener's role lookup.
// DispatchSessionWithheld and ListenerSessionWithheld mean that service named a session the probe
// does not print (printable), and that session is then empty.
type CredentialProbeReport struct {
	DispatchSession, ListenerSession                 string
	DispatchSessionWithheld, ListenerSessionWithheld bool
}

// CredentialProbe checks the daemon's credentials without starting its workflow or renewing its
// token. What it prints goes to a candidate Job's log, and a service may echo a credential: each
// stream its caller prints to passes Printed, which withholds every credential the probe holds.
// Its requests turn each failure that would quote an answer, or the network, into one each client
// says by its kind (presentingTransport, answerreason); its error and its retry warnings print no
// other words a service chose in an answer (answerFree); the clients it makes log nothing
// (clientLog); and its report prints no value an answer gave that has no id's form (printable).
type CredentialProbe struct {
	sent *presentedCredentials
	now  func() time.Time
}

// NewCredentialProbe is a probe whose broker client reads the time from now, or from the system's
// clock when now is nil.
func NewCredentialProbe(now func() time.Time) CredentialProbe {
	return CredentialProbe{sent: &presentedCredentials{}, now: now}
}

// Printed is w with each credential the probe holds withheld from what is written to it, in each
// form a printer gives it (presentedCredentials.withheld). Each write must hold whole lines, as
// fmt's, log's and slog's do, so that no credential is split between two writes.
func (p CredentialProbe) Printed(w io.Writer) io.Writer { return withheldWriter{out: w, sent: p.sent} }

func (p CredentialProbe) Run(ctx context.Context, cfg config.Config, getenv func(string) string, release string, log *slog.Logger) (CredentialProbeReport, error) {
	ctx = context.WithValue(ctx, answerFreeDetails{}, p.sent)
	report, err := probeCredentials(ctx, cfg, getenv, release, log, p.now)
	if err != nil {
		return CredentialProbeReport{}, answerFree(ctx, err)
	}
	if !p.sent.printable(report.DispatchSession) {
		report.DispatchSession, report.DispatchSessionWithheld = "", true
	}
	if !p.sent.printable(report.ListenerSession) {
		report.ListenerSession, report.ListenerSessionWithheld = "", true
	}
	return report, nil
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

func probeCredentials(ctx context.Context, cfg config.Config, getenv func(string) string, release string, log *slog.Logger, now func() time.Time) (CredentialProbeReport, error) {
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
	brokerClient, _, err := tradeBrokerCredential(ctx, cfg, getenv, log, now)
	if err != nil {
		return CredentialProbeReport{}, err
	}
	dispatchClient := daemonDispatchClient(cfg, cipherclient.NewTokenTransport(brokerClient, presentedIn(ctx).transport(http.DefaultTransport)), release, presentedIn(ctx).clientLog(log), dispatch.WithoutContractDeclaration())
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

// withoutAnswers is err as the probe prints it: text built from err's chain (unquotedText), never
// err's text with the quoted parts cut out, since a wrapper may print an answer again in a form no
// exact match finds. It unwraps to err.
func withoutAnswers(err error) error {
	if err == nil {
		return nil
	}
	if text := unquotedText(err); text != err.Error() {
		return &answerFreeError{text: text, err: err}
	}
	return err
}

// unquotedText is err's text with no words a service chose in an answer, and fails closed:
//   - an error that quotes an answer (answerQuoter, and Go's JSON decoder's errors: decoderQuoter)
//     gives its Unquoted text, and nothing beneath it is read;
//   - an error with no such error beneath it gives its own text;
//   - an error that prints an error beneath it as that error prints itself gives its own words
//     around that text, which is itself made the same way;
//   - any other error gives none of its own text, only the Unquoted text of each error beneath it
//     that quotes an answer: it may print that answer again in a form of its own, as a quoted Go
//     string does, or as the errors between it and that answer print it.
func unquotedText(err error) string {
	if quoter, ok := quoterOf(err); ok {
		return quoter.Unquoted()
	}
	if !quotesBeneath(err) {
		return err.Error()
	}
	text := err.Error()
	inner := unwrapped(err)
	if len(inner) == 1 {
		// The nearest error beneath err whose text err prints, looked for no deeper than the first
		// error that quotes an answer: the text of an error beneath that one is the answer's.
		for below := inner[0]; ; {
			if shown := below.Error(); shown != "" {
				if at := strings.Index(text, shown); at >= 0 {
					return text[:at] + unquotedText(below) + text[at+len(shown):]
				}
			}
			next := unwrapped(below)
			if _, quotes := quoterOf(below); quotes || len(next) != 1 {
				return strings.Join(quotedBeneath(err), "; ")
			}
			below = next[0]
		}
	}
	// Several errors beneath err (errors.Join, fmt.Errorf with several %w): err must print each in
	// turn as it prints itself.
	var out strings.Builder
	rest := text
	for _, below := range inner {
		shown := below.Error()
		at := strings.Index(rest, shown)
		if at < 0 {
			return strings.Join(quotedBeneath(err), "; ")
		}
		out.WriteString(rest[:at])
		out.WriteString(unquotedText(below))
		rest = rest[at+len(shown):]
	}
	out.WriteString(rest)
	return out.String()
}

func quoterOf(err error) (answerQuoter, bool) {
	if quoter, ok := err.(answerQuoter); ok {
		return quoter, true
	}
	if quoter, ok := decoderQuoterOf(err); ok {
		return quoter, true
	}
	return nil, false
}

// unwrapped is each error err wraps.
func unwrapped(err error) []error {
	var inner []error
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		inner = append(inner, wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		inner = append(inner, wrapped.Unwrap()...)
	}
	return slices.DeleteFunc(inner, func(err error) bool { return err == nil })
}

// quotesBeneath reports whether an error that quotes an answer is in err's chain.
func quotesBeneath(err error) bool {
	if _, ok := quoterOf(err); ok {
		return true
	}
	return slices.ContainsFunc(unwrapped(err), quotesBeneath)
}

// quotedBeneath is the Unquoted text of each error beneath err that quotes an answer and has no
// such error above it.
func quotedBeneath(err error) []string {
	var texts []string
	for _, below := range unwrapped(err) {
		if quoter, ok := quoterOf(below); ok {
			texts = append(texts, quoter.Unquoted())
			continue
		}
		texts = append(texts, quotedBeneath(below)...)
	}
	return texts
}

// decoderQuoter is an error of Go's JSON decoder, whose text can quote the answer it read, said by
// the decoder's reason alone (answerreason.Decode), as each client the probe uses says it.
type decoderQuoter struct {
	error
	unquoted string
}

func (e decoderQuoter) Unquoted() string { return e.unquoted }

func decoderQuoterOf(err error) (decoderQuoter, bool) {
	switch err.(type) {
	case *json.SyntaxError, *json.UnmarshalTypeError:
		return decoderQuoter{err, answerreason.Decode(err)}, true
	}
	return decoderQuoter{}, false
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
	brokerClient, held, err := tradeBrokerCredential(ctx, cfg, getenv, log, nil)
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

func tradeBrokerCredential(ctx context.Context, cfg config.Config, getenv func(string) string, log *slog.Logger, now func() time.Time) (*cipherclient.Client, *cipherclient.Token, error) {
	why := brokerReason(cfg)
	if why == "" {
		return nil, nil, nil
	}
	client, broker, err := daemonBrokerClient(cfg, why, getenv, log, presentedIn(ctx), now)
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
	presentedIn(ctx).add(held.AccessToken)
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
		holder, err := lookup(ctx, string(claim.ControllerToken(project)))
		answer.holder = holder.Session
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

func (p plan) roles(envoyURL string, pool *store.Pool, log *slog.Logger) notify.Roles {
	side := p.roleSide
	if side == nil {
		side = p.listener.publisher(envoyURL)
	}
	return epochKeeper{Roles: side, pool: pool, log: log}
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
// each subject token the trades present, and each proof their requests carry; now, when not nil,
// is the client's clock.
func daemonBrokerClient(cfg config.Config, why string, getenv func(string) string, log *slog.Logger, sent *presentedCredentials, now func() time.Time) (*cipherclient.Client, cipheraddr.Address, error) {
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
		NoLauncherCredential: true, HTTP: sent.client(cipherclient.HTTPClient()), Log: sent.clientLog(log), Now: now,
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

// presentedCredentials holds each credential the probe presented or holds: the subject token and
// the DPoP proof of each trade, the token the first trade gave, and the bearer and the DPoP proof of
// each request to Dispatch and the listener. The daemon's boot holds none (a nil
// *presentedCredentials), and prints what its answers name.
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

// client is c with its requests sent through transport; c itself outside the probe.
func (p *presentedCredentials) client(c *http.Client) *http.Client {
	if p == nil {
		return c
	}
	recording := *c
	recording.Transport = p.transport(cmp.Or(c.Transport, http.DefaultTransport))
	return &recording
}

// clientLog is the log of a client the probe makes: none, since a client's lines quote its answers;
// log itself outside the probe.
func (p *presentedCredentials) clientLog(log *slog.Logger) *slog.Logger {
	if p == nil {
		return log
	}
	return slog.New(slog.DiscardHandler)
}

type presentingTransport struct {
	base http.RoundTripper
	sent *presentedCredentials
}

// answerBody is an answer's body whose read failures say no word of it (answerreason.Unread).
type answerBody struct{ io.ReadCloser }

func (b answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = &answerreason.Failure{Kind: answerreason.Unread, Err: err}
	}
	return n, err
}

// RoundTrip records what r presents, and fails where net/http would quote the answer or the network
// with an answerreason.Failure, which each client says by its kind alone (answerreason.Request): it
// sends no redirect to another origin, refuses a redirect whose Location does not parse, and says a
// request that got no answer, and an error that came after the answer's first byte, its body's
// included, by kind. Each connection closes after its answer, so that no byte a service sends after
// it reaches net/http's log of an idle connection.
func (t presentingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Response != nil && (r.Response.Request == nil || !sameOrigin(r.URL, r.Response.Request.URL)) {
		return nil, &answerreason.Failure{Kind: answerreason.RedirectedElsewhere}
	}
	if _, credential, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok {
		t.sent.add(credential)
	}
	t.sent.add(r.Header.Get("DPoP"))
	var answered atomic.Bool
	traced := r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{GotFirstResponseByte: func() { answered.Store(true) }}))
	traced.Close = true
	response, err := t.base.RoundTrip(traced)
	if err != nil {
		if answered.Load() {
			return nil, &answerreason.Failure{Kind: answerreason.Unread, Err: err}
		}
		return nil, &answerreason.Failure{Kind: answerreason.Unanswered, Err: err}
	}
	switch response.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		if location := response.Header.Get("Location"); location != "" {
			if _, err := r.URL.Parse(location); err != nil {
				_ = response.Body.Close()
				return nil, &answerreason.Failure{Kind: answerreason.LocationUnparsed}
			}
		}
	}
	response.Body = answerBody{response.Body}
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

// withheld is text with each credential the probe presented replaced by presentedWithheld, in each
// form a printer gives it: as it is, quoted by Go or by JSON, and escaped for a URL's query or path.
// Outside the probe it is text itself.
func (p *presentedCredentials) withheld(text string) string {
	if p == nil {
		return text
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var words []redact.Word
	for _, credential := range p.values {
		for _, form := range printedForms(credential) {
			words = append(words, redact.Word{Text: form, Shown: presentedWithheld, Exact: true})
		}
	}
	shown, _ := redact.Withheld(text, words)
	return shown
}

// printedForms are the texts by which a printer may carry credential: as it is, escaped for a URL's
// query or path, each byte percent-encoded, each character \u-escaped (with hex digits of either
// case), and each of those as Go or JSON quotes it.
func printedForms(credential string) []string {
	var lower, upper, escapedLower, escapedUpper strings.Builder
	for _, b := range []byte(credential) {
		fmt.Fprintf(&lower, "%%%02x", b)
		fmt.Fprintf(&upper, "%%%02X", b)
	}
	for _, r := range credential {
		fmt.Fprintf(&escapedLower, `\u%04x`, r)
		fmt.Fprintf(&escapedUpper, `\u%04X`, r)
	}
	forms := []string{credential, url.QueryEscape(credential), url.PathEscape(credential), lower.String(), upper.String(), escapedLower.String(), escapedUpper.String()}
	for _, form := range slices.Clone(forms) {
		forms = append(forms, withoutQuotes(strconv.Quote(form)), inJSONString(form, false), inJSONString(form, true))
	}
	slices.Sort(forms)
	return slices.Compact(forms)
}

// inJSONString is s as a JSON string holds it, without its quotes; html escapes <, > and & as
// encoding/json does unless told not to.
func inJSONString(s string, html bool) string {
	var encoded strings.Builder
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(html)
	_ = encoder.Encode(s)
	return withoutQuotes(strings.TrimSuffix(encoded.String(), "\n"))
}

func withoutQuotes(quoted string) string { return quoted[1 : len(quoted)-1] }

// withheldWriter writes to out what is written to it, with each credential sent presented withheld.
type withheldWriter struct {
	out  io.Writer
	sent *presentedCredentials
}

func (w withheldWriter) Write(b []byte) (int, error) {
	text := w.sent.withheld(string(b))
	if text == string(b) {
		return w.out.Write(b)
	}
	if _, err := io.WriteString(w.out, text); err != nil {
		return 0, err
	}
	return len(b), nil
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
