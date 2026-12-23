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
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// credentials are what the daemon's own calls present, which boot settles once, before anything
// opens (settleCredentials).
type credentials struct {
	// dispatch is the transport every Dispatch call goes through (dispatchCredential); nil
	// without dispatch_url.
	dispatch http.RoundTripper
	// listener is what every call to the Envoy listener presents (listenerCredentialOf).
	listener listenerCredential
}

// settleCredentials settles, at boot and before anything opens (run), the credentials the daemon's
// own calls present: the transport every Dispatch call goes through (dispatchCredential), and what
// every call to the Envoy listener presents (listenerCredentialOf). envoyToken is the bearer
// envoy_token_file names, "" where the configuration names none (readBoot); release is the build
// the daemon runs, which its Dispatch client names (dispatchCredential); declareEvery is how often
// the daemon declares its contract to Dispatch again after the boot's whoami (declareContract):
// run passes contractDeclarationEvery, and only a test passes another period.
//
// Where either presents the daemon's own broker token — under dispatch_token_broker, or under
// runtime: kubernetes with no envoy_token_file (config.Config.ListenerPresentsBrokerToken) — the
// daemon's own pod identity is traded at the secrets broker once (tradeBrokerCredential), and that
// one client serves both: one key, one token of the session legion-daemon:<PROJECT> and one renewal
// loop, whichever of the two needs it. The renewal and the repeated declaration start only once
// every check here has passed, so a boot that refuses leaves none running. These reads and the
// first trade are boot's alone, never `legion config check`'s (readBoot).
func settleCredentials(ctx context.Context, cfg config.Config, envoyToken, release string, declareEvery time.Duration, getenv func(string) string, log *slog.Logger) (credentials, error) {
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
		go renewBrokerCredential(ctx, brokerClient, held, dispatch.DaemonSession(cfg.Project), log)
	}
	if dispatchClient != nil {
		go declareContract(ctx, dispatchClient, declareEvery, log)
	}
	return settled, nil
}

// contractDeclarationEvery is how often the daemon declares its contract to Dispatch again after
// the boot's whoami (declareContract). It is fixed in the build, and only a test replaces it,
// through settleCredentials' declareEvery: Dispatch holds each daemon's record as a lease that ends
// after two of these periods with no renewal, so a longer period would let the record of a running
// daemon lapse.
const contractDeclarationEvery = 5 * time.Minute

// declareContract repeats the boot's GET /api/v1/whoami through client, the daemon's own client of
// the boot's credential, every period until ctx ends. Each request of client states the daemon's
// contract (dispatch.New), and Dispatch's list gate reads the contract it last recorded of each
// daemon, so a paused or idle daemon, which sends nothing else, still renews that record: a
// declaration that reached a Dispatch that recorded none, and a record a rollback of Dispatch left
// behind, are set right within one period. It reads no pause and no admission. A failed repeat is
// logged and stops nothing; the next one comes at its time.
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

// brokerReason names what makes the daemon trade its own pod identity at the secrets broker, the
// words each refusal of that trade opens with: dispatch_token_broker, a listener credential with
// no bearer, or both; "" where nothing does, and the daemon trades nothing.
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

// brokerCredentialProbe names the first trade of the daemon's broker credential to the boot gate,
// whose log names it while it waits a broker out (tradeBrokerCredential).
const brokerCredentialProbe = "daemon's broker credential trade"

// tradeBrokerCredential is the broker client of the daemon's own pod identity (daemonBrokerClient)
// and the token its first trade got, where the daemon presents its broker token anywhere
// (brokerReason), and nil, nil, nil otherwise. The first trade runs at the boot gate's pacing
// (readinessRetry): a refusal no retry cures (cipherclient.RefusedError.Permanent) refuses the boot
// in the broker's words, and any other failure is logged and tried again. After boot, a failed
// trade is a failed call that sent nothing: a Dispatch call's dispatch.TransientError, which the
// outbox waits out as it waits out a Dispatch outage, and a listener call's error, which each of
// the listener's callers already reads as a listener it could not reach.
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
		held, err = client.Token(ctx)
		return err
	}, programbound.Of(&bootTimeout), tradeTransient))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded at %s: %w",
			why, dispatch.DaemonSession(cfg.Project), broker, err)
	}
	return client, held, nil
}

// dispatchCredentialLine is the boot's one line naming the credential the daemon's Dispatch client
// presents (dispatchCredential): credential=broker and the session its token names, beside
// transitionFile where the configuration names one. It names no token.
const dispatchCredentialLine = "legion daemon's Dispatch credential"

// dispatchCredential is the transport every Dispatch call of the daemon's goes through, as
// openWorkflow's client sends, and the daemon's own client of it that made the boot's whoami, which
// the repeated declaration reuses (declareContract): without dispatch_url there are none, and it
// logs nothing.
//
// With dispatch_url the daemon is on dispatch_token_broker (readBoot refuses it otherwise), and the
// transport presents brokerClient's token, the daemon's own machine identity traded at the secrets
// broker for a token of the session legion-daemon:<PROJECT> (dispatch.DaemonSession;
// tradeBrokerCredential), as `Authorization: DPoP` beside a proof of the request's own URL
// (cipherclient.NewTokenTransport), renewed ahead of its expiry off the request path
// (renewBrokerCredential). Dispatch's reading of that token, GET /api/v1/whoami, waited out as the
// boot waits out a Dispatch that does not answer (dispatch.Unreachable), must name the daemon's
// session, its project and a person (checkDaemonCaller).
// The token must also read its project: whoami can name a project that the token's person
// cannot see, so identity alone does not prove that the daemon can work on the project.
//
// release is the build the whoami's client names itself by (dispatch.Release), as openWorkflow's
// client does; empty names none.
//
// Neither dispatch_token_file, the panes' bearer under tmux, nor the transition token
// dispatch_token_transition_file holds (sandbox.DispatchCredential.Transition) is ever this
// credential.
func dispatchCredential(ctx context.Context, cfg config.Config, release string, brokerClient *cipherclient.Client, log *slog.Logger) (http.RoundTripper, *dispatch.HTTPClient, error) {
	if cfg.DispatchURL == "" {
		return nil, nil, nil
	}
	transport := cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport)
	daemonDispatch := daemonDispatchClient(cfg, transport, release, log)
	var caller dispatch.Caller
	err := bootprobe.Run(ctx, "Dispatch whoami of the daemon's credential", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		var err error
		caller, err = daemonDispatch.Whoami(ctx)
		return err
	}, programbound.Of(&bootTimeout), dispatch.Unreachable))
	if err != nil {
		return nil, nil, err
	}
	if err := checkDaemonCaller(caller, cfg.Project); err != nil {
		return nil, nil, err
	}
	if err := bootprobe.Run(ctx, "Dispatch read of the daemon's project", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		return daemonDispatch.CheckProjectRead(ctx, cfg.Project)
	}, programbound.Of(&bootTimeout), dispatch.Unreachable)); err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.ProjectNotFound {
			return nil, nil, fmt.Errorf("Dispatch project %s does not exist or is not readable by %s, the person in the daemon's BROKER_EXCHANGE_ACCOUNTS entry: %w",
				cfg.Project, whoamiValue(caller.Owner), err)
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

// daemonDispatchClient is the daemon's Dispatch client of cfg, whose every request goes through
// transport (dispatchCredential). Under dispatch_token_broker every write names the session the
// daemon's broker token proves, legion-daemon:<its own project> (dispatch.WritesAs). Dispatch
// refuses a write whose actor names another session (403 ACTOR_SESSION_MISMATCH), and the daemon
// writes the issues of other projects too, when it runs a claim on one (legion claims spawn). With
// the setting off the bearer proves no session, and each write names the session of the daemon of
// the issue's project (dispatch.DaemonSession), as it did before the setting. Every request states
// this daemon's API contract (dispatch.New). release is the build the daemon runs, which every
// request names in its User-Agent, and log is the daemon's logger, which the client logs to
// (dispatch.Logs): the line of each read of an issue's detail that a Dispatch not serving the
// issue's row read makes it read.
func daemonDispatchClient(cfg config.Config, transport http.RoundTripper, release string, log *slog.Logger) *dispatch.HTTPClient {
	options := []dispatch.Option{dispatch.Release(release), dispatch.Logs(log)}
	if cfg.DispatchTokenBroker {
		options = append(options, dispatch.WritesAs(dispatch.DaemonSession(cfg.Project)))
	}
	return dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), transport, options...)
}

// listenerCredentialLine is the boot's one line naming the daemon's broker token as the credential
// its calls to the Envoy listener present (listenerCredentialOf): credential=broker and the session
// the token names. It names no token. A daemon that presents the bearer, or none, logs nothing.
const listenerCredentialLine = "legion daemon's Envoy listener credential"

// listenerCredential is what every call of the daemon's to the Envoy listener presents: the
// outbox's publishes, the supervisor's role lookups and clean stops, and the controller sweep's
// probe (listenerCredentialOf).
type listenerCredential struct {
	// bearer is the token envoy_token_file holds, sent as `Authorization: Bearer`; "" sends none.
	bearer string
	// transport, when set, presents the daemon's own broker token on each request in its place.
	transport http.RoundTripper
}

// listenerCredentialOf is cfg's listener credential: the bearer envoyToken, which envoy_token_file
// holds, or "" where the file names none;
// or, under runtime: kubernetes with no envoy_token_file (config.Config.ListenerPresentsBrokerToken),
// brokerClient's token, the daemon's own pod identity traded for its session legion-daemon:<PROJECT>
// (tradeBrokerCredential), presented as `Authorization: DPoP` beside a proof of each request's URL
// (cipherclient.NewTokenTransport). The listener takes that token for a Legion daemon's own: it may
// make the clean stop of another session's registration, and its notices are not counted by the
// sender limit (packages/envoy/cmd/listener's daemonCaller).
//
// Under the broker the boot reads the project's controller role at the listener with that token
// first, at the boot gate's pacing (readinessRetry), and waits out a listener that does not
// answer, or answers 429, 502, 503 or 504 (listenerUnanswered), as it waits out Dispatch's whoami.
// The boot goes on only on an answer the listener gives behind its credential check: a holder, no
// holder (its 404 naming the role unclaimed), or a 500, which only its route handlers write (a
// role claim it cannot decode), and which the boot does not wait out, since asking again changes
// nothing until an operator mends that claim. Every other answer refuses the boot, naming
// envoy_url and ENVOY_PUBLIC_URL: a 401 or 403, which a listener that takes no broker token and
// has a bearer of its own, or one whose ENVOY_PUBLIC_URL is not envoy_url (the origin every proof
// names), gives every call (an open listener, which checks no credential, admits the lookup and
// is not caught here: docs/kubernetes/the-daemons-own-envoy-credential-no-envoy_token_file.md); a
// redirect or a body that is not the listener's (a 404 it cannot read, say), which is a server at
// envoy_url that is not the listener; and every other status, a 408, a 501 or a 505 among them.
// Otherwise every listener call the daemon makes would fail for ever and no line would say why. A
// refusal of the secrets broker that no retry cures (tradeTransient), which the lookup's token
// transport answers when it trades again, as it does once the token in hand lapses while the boot
// waits, refuses the boot too, in the broker's words, as the first trade's refusal does
// (tradeBrokerCredential).
func listenerCredentialOf(ctx context.Context, cfg config.Config, envoyToken string, brokerClient *cipherclient.Client, log *slog.Logger) (listenerCredential, error) {
	if !cfg.ListenerPresentsBrokerToken() {
		return listenerCredential{bearer: envoyToken}, nil
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return listenerCredential{}, err
	}
	credential := listenerCredential{transport: cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport)}
	lookup := credential.publisher(cfg.EnvoyURL).RoleHolder
	err = bootprobe.Run(ctx, "Envoy listener role lookup under the daemon's broker token", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		_, _, err := lookup(ctx, string(claim.ControllerToken(project)))
		if refused := (*notify.RoleLookupRefused)(nil); errors.As(err, &refused) && fault.EnvoyBootLookup(refused.Status) == nil {
			return nil
		}
		return err
	}, programbound.Of(&bootTimeout), listenerUnanswered))
	if err != nil {
		if !tradeTransient(err) {
			return listenerCredential{}, fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded again for the boot's role lookup at the Envoy listener at envoy_url %s: %w",
				brokerReason(cfg), dispatch.DaemonSession(cfg.Project), cfg.EnvoyURL, err)
		}
		return listenerCredential{}, fmt.Errorf("envoy_token_file is unset, so the daemon presents its broker token to the Envoy listener at envoy_url %s, which does not answer it as the listener: %w; the listener must take broker tokens (ENVOY_AGENT_SECRETS_URL and the settings beside it), and envoy_url must be its ENVOY_PUBLIC_URL, the origin every proof names",
			cfg.EnvoyURL, err)
	}
	log.Info(listenerCredentialLine, "credential", "broker", "session", dispatch.DaemonSession(cfg.Project))
	return credential, nil
}

// listenerUnanswered is every failed role lookup the boot asks again: a listener that did not
// answer, or whose answer could not be read to its end, or that answered 429, 502, 503 or 504
// (notify.RoleLookupOutage): the listener's own 503 while its bus fails, a gateway's 502, 503 or
// 504 in front of a listener that is gone or not yet up, and the 429 of a limiter, or of the
// listener itself for a DPoP token presented too often (listenerwire.Outage). It asks again, too,
// where the lookup's token transport traded again and that trade failed in any way but a refusal
// no retry cures (tradeTransient), as the first trade does. Every other failure refuses the boot:
// a refusal (notify.RoleLookupRefused), which the listener gives however often it is asked; a 404
// whose body gives no verdict (notify.UnreadableRoleLookup), which is a server at envoy_url that
// is not the listener, though the controller's keeper waits one out; every other outage status, a
// 408, a 501, a 505, a 507, a 511 or any other 5xx but the listener's own 500, an answer the
// listener's credential check did not pass; and a refusal of the secrets broker that no retry
// cures, which the token transport answers inside the lookup's *url.Error.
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

// publisher is the daemon's client of the Envoy listener at envoyURL, presenting c.
func (c listenerCredential) publisher(envoyURL string) *notify.HTTPPublisher {
	if c.transport != nil {
		return notify.NewWithTransport(envoyURL, c.transport)
	}
	return notify.New(envoyURL, c.bearer)
}

// renewBrokerCredential renews the daemon's broker token off the request path until ctx ends, so a
// Dispatch or listener call presents the token in hand while it is still good, without trading for
// the next one or waiting on that trade (cipherclient.NewTokenTransport). Boot has just traded for
// held, so the loop starts when held comes due for renewal (cipherclient.Client.RenewalAt) rather
// than trade again at once. The loop is the client's own (cipherclient.Client.Run): it trades again
// at half of each token's life, and waits out a broker that does not answer from 15 s doubling to
// 5 minutes, no wait longer than half of what is left of the token in hand while that is live. A
// refusal no retry cures ends it, logged once at Error; the transports then trade on the call that
// finds no token still good, as they would with no loop, and that call answers the refusal.
func renewBrokerCredential(ctx context.Context, client *cipherclient.Client, held *cipherclient.Token, session string, log *slog.Logger) {
	due := time.NewTimer(time.Until(client.RenewalAt(held)))
	defer due.Stop()
	select {
	case <-ctx.Done():
		return
	case <-due.C:
	}
	if err := client.Run(ctx, func(context.Context, *cipherclient.Token) error { return nil }); err != nil {
		log.Error("legion daemon's broker credential renewal stopped", "session", session, "error", err)
	}
}

// daemonBrokerClient is the broker client of the daemon's own pod identity, and the broker it
// trades at: the identity getenv names as it does for every machine client of the broker
// (cipherclient.MachineIdentity), at the broker AGENT_SECRETS_URL names, proving
// cipherclient.MachineKey's key, under the daemon's session (dispatch.DaemonSession), and declining
// the launcher credential, since the daemon enrols nothing with this identity. A variable the
// identity needs and does not have is refused by name, after why, what makes the daemon trade
// (brokerReason): AGENT_SECRETS_MACHINE_IDENTITY, the variables the identity it names reads
// (MachineIdentity's own words), and AGENT_SECRETS_URL.
//
// Before it reads the identity it has every client cipherclient.HTTPClient makes in the process
// record each TLS handshake timeout it meets (RecordBrokerTLSTimeouts, tlsTimeouts): the client the
// trade sends over, and those MachineIdentity hands a pool or github-actions identity for its own
// exchange.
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

// RecordBrokerTLSTimeouts has every client cipherclient.HTTPClient makes in this process from then
// on send over clientBase with a record of each TLS handshake timeout it meets (r),
// which hands the call the transport's own error, so the call fails as it would without it
// (cipherclient.SetTransport). Those clients are a trade's at the secrets broker and the ones
// cipherclient.MachineIdentity hands its pool and github-actions identities for their exchanges,
// so a caller calls it before it reads its identity. Two of the three processes of legion that
// trade at the broker call it: the daemon, for its broker credential (daemonBrokerClient, with
// tlsTimeouts), and `legion controller start`, for its check of the controller's (cmd/legion's
// controllerDispatchBroker). The third, `legion reopened-report` on its `dispatch_token_broker`
// route (cmd/legion's reopenedReportBroker), keeps cipherclient's default and records none: the
// report writes nothing anywhere. Every other process of legion keeps that default too.
func RecordBrokerTLSTimeouts(r *tlstimeout.Recorder) {
	cipherclient.SetTransport(tlstimeout.Transport(clientBase, r))
}

// tradeTransient is every failed trade but a refusal no retry cures
// (cipherclient.RefusedError.Permanent): a broker that did not answer or answered 5xx, a 408 or its
// 429, a DPoP refusal, a pod session it holds no registration for yet, and an identity this pod
// could not read yet, such as a projected token the kubelet has not written.
func tradeTransient(err error) bool {
	var refused *cipherclient.RefusedError
	return !(errors.As(err, &refused) && refused.Permanent())
}

// checkDaemonCaller refuses a broker token that is not the daemon's own, as GET /api/v1/whoami
// reads it. Dispatch refuses every write of a token whose session is not the daemon's (403
// ACTOR_SESSION_MISMATCH, every write of the daemon's naming its own session as the actor). The
// outbox reads a 401 and a 403 as an outage (dispatch.PermanentRefusal), so it would wait on each
// such write for ever. A token whose project is not the daemon's, and one that names no owner (an
// exchange entry that names a project names the person it acts for), are not the daemon's own
// either. Each of the three is a fault of the secrets broker's exchange entry for the daemon's own
// account, which the refusal names.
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

// whoamiValue is a field of GET /api/v1/whoami's answer as a refusal quotes it: quoted, or null.
func whoamiValue(value *string) string {
	if value == nil {
		return "null"
	}
	return strconv.Quote(*value)
}
