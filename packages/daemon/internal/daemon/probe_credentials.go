package daemon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchcode"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// CredentialProbe checks the daemon's credentials without starting its workflow or renewing its
// token. What it prints goes to a candidate Job's log, and a service may echo a credential in any
// word of its answer, so the probe prints no text from an error, an answer or a library: each line
// it writes is built from facts of its own (ProbeFault, CredentialProbeReport), each from a fixed
// set or a number. The clients it runs log nothing. Printed, which withholds every credential the
// probe presented, is a backstop for a probe-owned value that happens to equal one.
type CredentialProbe struct {
	sent   *presentedCredentials
	clock  bootprobe.Clock
	budget time.Duration
}

// CredentialProbeBudget bounds the command's credential checks as a group.
const CredentialProbeBudget = 30 * time.Second

// NewCredentialProbe gives the broker client and retry loop the same clock and bounds all checks
// by budget. A nil clock uses the system clock.
func NewCredentialProbe(clock bootprobe.Clock, budget time.Duration) CredentialProbe {
	return CredentialProbe{sent: &presentedCredentials{}, clock: clock, budget: budget}
}

// Printed is w with each credential the probe holds withheld from what is written to it, in each
// form a printer gives it (presentedCredentials.withheld). Each write must hold whole lines, as the
// probe's own are, so that no credential is split between two writes.
func (p CredentialProbe) Printed(w io.Writer) io.Writer { return withheldWriter{out: w, sent: p.sent} }

// Run checks the credentials once. Each failure the probe retries is written to warnings as a line
// of ProbeFault.WriteTransient; a nil fault means every check passed.
func (p CredentialProbe) Run(ctx context.Context, cfg config.Config, getenv func(string) string, release string, warnings io.Writer) (CredentialProbeReport, *ProbeFault) {
	run := &probeRun{sent: p.sent, clock: p.clock, warnings: warnings}
	if p.budget <= 0 {
		return CredentialProbeReport{}, run.final(context.DeadlineExceeded)
	}
	if p.clock == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.budget)
		defer cancel()
	} else {
		run.deadline = p.clock.Now().Add(p.budget)
	}
	ctx = context.WithValue(withBootTimeout(ctx, p.budget), probeRunKey{}, run)
	report, err := probeCredentials(ctx, cfg, getenv, release)
	if err != nil {
		return CredentialProbeReport{}, run.final(err)
	}
	if err := ctx.Err(); err != nil {
		return CredentialProbeReport{}, run.final(run.stop(err))
	}
	if run.clock != nil && !run.clock.Now().Before(run.deadline) {
		return CredentialProbeReport{}, run.final(run.stop(context.DeadlineExceeded))
	}
	report.DispatchStatus = run.whoamiStatus
	report.ListenerStatus = run.statusOf(ServiceEnvoyListener)
	report.DispatchSessionWithheld = p.sent.overlaps(report.DispatchSession)
	if report.DispatchSessionWithheld {
		report.DispatchSession = ""
	}
	return report, nil
}

// quiet is the log of everything the probe runs: none, since a client's lines quote its answers.
var quiet = slog.New(slog.DiscardHandler)

func probeCredentials(ctx context.Context, cfg config.Config, getenv func(string) string, release string) (CredentialProbeReport, error) {
	switch {
	case cfg.DispatchURL == "":
		return CredentialProbeReport{}, settingErr(ServiceDispatch, KindUnset, SettingDispatchURL, errors.New("dispatch_url is required"))
	case refuseSharedDispatchBearer(cfg) != nil:
		return CredentialProbeReport{}, settingErr(ServiceDispatch, KindSharedBearer, SettingDispatchTokenBroker, refuseSharedDispatchBearer(cfg))
	case cfg.EnvoyURL == "":
		return CredentialProbeReport{}, settingErr(ServiceEnvoyListener, KindUnset, SettingEnvoyURL, errors.New("envoy_url is required"))
	case !cfg.ListenerPresentsBrokerToken() && cfg.EnvoyTokenFile != "":
		return CredentialProbeReport{}, settingErr(ServiceEnvoyListener, KindSharedBearer, SettingEnvoyTokenFile, errors.New("envoy_token_file selects the shared bearer"))
	case !cfg.ListenerPresentsBrokerToken():
		return CredentialProbeReport{}, settingErr(ServiceEnvoyListener, KindUnset, SettingExchangeAudience, errors.New("the agent_secrets exchange audience is required"))
	}
	brokerClient, _, err := tradeBrokerCredential(ctx, cfg, getenv, quiet)
	if err != nil {
		return CredentialProbeReport{}, err
	}
	dispatchClient := daemonDispatchClient(cfg, cipherclient.NewTokenTransport(brokerClient, presentedIn(ctx).transport(ServiceDispatch, http.DefaultTransport)), release, quiet, dispatch.WithoutContractDeclaration())
	if err := checkDispatchCredential(ctx, cfg, dispatchClient, quiet, probeDispatchRetry()); err != nil {
		return CredentialProbeReport{}, err
	}
	_, lookup, err := lookUpListener(ctx, cfg, "", brokerClient, quiet)
	if err != nil {
		return CredentialProbeReport{}, err
	}
	if lookup.fault != nil {
		return CredentialProbeReport{}, stepped(StepRoleLookup, lookup.fault)
	}
	report := CredentialProbeReport{DispatchSession: dispatch.DaemonSession(cfg.Project), ListenerHeld: lookup.held}
	if lookup.held {
		state, sent := holderStateOf(lookup.state)
		if !sent {
			return CredentialProbeReport{}, stepped(StepRoleLookup, errUnsentHolderState)
		}
		report.ListenerHolderState = state
	}
	return report, nil
}

// probeDispatchRetry is the probe's rule for running a Dispatch check again: once on Dispatch's 401
// BROKER_TOKEN_NOT_ACTIVE, which the token transport answers by trading again, never on another
// refusal, and on a failure that leaves Dispatch unreached as the boot's rule.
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

// CredentialProbeReport is what the probe found when every check passed. DispatchSession is the
// daemon's own session (dispatch.DaemonSession of legion.yaml's project), which Dispatch's whoami
// answered for the broker token (checkDaemonCaller), and DispatchSessionWithheld says it shares a
// run with a credential the probe presented and is not printed. ListenerHeld says the listener's
// role lookup named a holder of the project's controller role, and ListenerHolderState that
// holder's state; the holder's session is a word of the listener's answer, and is not printed.
type CredentialProbeReport struct {
	DispatchSession         string
	DispatchSessionWithheld bool
	DispatchStatus          int
	ListenerStatus          int
	ListenerHeld            bool
	ListenerHolderState     HolderState
}

// WriteTo writes the report's two result lines.
func (r CredentialProbeReport) WriteTo(w io.Writer) (int64, error) {
	session := r.DispatchSession
	if r.DispatchSessionWithheld {
		session = "withheld"
	}
	holder := "holder=none"
	if r.ListenerHeld {
		holder = "holder=held state=" + r.ListenerHolderState.String()
	}
	n, err := fmt.Fprintf(w, "%s passed service=%s credential=broker status=%d session=%s\n%s passed service=%s credential=broker status=%d %s\n",
		ReportPrefix, ServiceDispatch, r.DispatchStatus, session, ReportPrefix, ServiceEnvoyListener, r.ListenerStatus, holder)
	return int64(n), err
}

// ReportPrefix begins each line of the probe's report on stdout, and RefusalPrefix each line it
// writes on stderr.
const (
	ReportPrefix  = "probe-credentials:"
	RefusalPrefix = "legion probe-credentials:"
)

// HolderState is a role holder's state: one of the states the listener sends (Envoy's
// ROLE_HOLDER_STATES). The probe refuses a role lookup that names a holder in another
// (errUnsentHolderState).
type HolderState int

const (
	HolderLive HolderState = iota
	HolderUnresponsive
	HolderGone
)

var holderStates = [...]string{HolderLive: "live", HolderUnresponsive: "unresponsive", HolderGone: "gone"}

func (s HolderState) String() string { return holderStates[s] }

// holderStateOf is the HolderState named state, and false where state names none.
func holderStateOf(state string) (HolderState, bool) {
	for s, name := range holderStates {
		if name == state {
			return HolderState(s), true
		}
	}
	return 0, false
}

// errUnsentHolderState is a role lookup that names a holder in a state the listener does not send.
var errUnsentHolderState = errors.New("the listener's role lookup names a holder in a state the listener does not send")

// ProbeFault is a failed check as the probe prints it: the service and the step, a Kind from a
// fixed set, and the facts that Kind carries. Each is the probe's own: an enumerated value, a
// number, a code from a set the specification or Dispatch's API declares, or a Go type of the
// probe's own decoding. No field holds text from an error, an answer or a library, so no fallback
// can print one.
type ProbeFault struct {
	Service ProbeService
	Step    ProbeStep
	Kind    FaultKind
	// Status is the answer's HTTP status, or 0.
	Status int
	// Code is the answer's error code where Dispatch's API declares it (dispatchcode.Known) or an
	// OAuth specification registers it (cipherclient.RegisteredCode); CodeWithheld says the answer
	// named another code, which is not printed.
	Code         string
	CodeWithheld bool
	// Offset is the byte at which Go's JSON decoder stopped (KindNotJSON), and Wanted the Go type
	// it wanted (KindWrongShape).
	Offset int64
	Wanted reflect.Type
	// Network is why a request got no answer (KindUnanswered), or why an answer that had started
	// stopped (KindAnswerInterrupted).
	Network NetworkKind
	// Member is the broker's token answer member that is wrong (KindWrongMember).
	Member TokenMember
	// Setting is the setting of legion.yaml or the pod's environment the fault is in.
	Setting ProbeSetting
	// Retries counts how many times the probe ran the step again before its deadline or stop.
	Retries int
}

// WriteRefusal writes the fault as the probe's refusal line.
func (f ProbeFault) WriteRefusal(w io.Writer) error { return f.write(w, "refused") }

// WriteTransient writes the fault as a line saying the probe runs the step again.
func (f ProbeFault) WriteTransient(w io.Writer) error { return f.write(w, "transient") }

func (f ProbeFault) write(w io.Writer, verb string) error {
	fields := []string{RefusalPrefix, verb, "service=" + f.Service.String(), "step=" + f.Step.String(), "kind=" + f.Kind.String()}
	if f.Setting != 0 {
		fields = append(fields, "setting="+f.Setting.String())
	}
	if f.Status != 0 {
		fields = append(fields, "status="+strconv.Itoa(f.Status))
	}
	switch {
	case f.Code != "":
		fields = append(fields, "code="+f.Code)
	case f.CodeWithheld:
		fields = append(fields, "code=(not-printed)")
	}
	if f.Kind == KindNotJSON {
		fields = append(fields, "offset="+strconv.FormatInt(f.Offset, 10))
	}
	if f.Wanted != nil {
		fields = append(fields, "wanted="+strings.ReplaceAll(f.Wanted.String(), " ", ""))
	}
	if f.Network != 0 {
		fields = append(fields, "network="+f.Network.String())
	}
	if f.Member != 0 {
		fields = append(fields, "member="+f.Member.String())
	}
	if f.Retries != 0 {
		fields = append(fields, "retries="+strconv.Itoa(f.Retries))
	}
	_, err := io.WriteString(w, strings.Join(fields, " ")+"\n")
	return err
}

// ProbeService is a service, or the local identity, a probe's check failed at.
type ProbeService int

const (
	ServiceUnknown ProbeService = iota
	// ServiceLegionConfig is legion.yaml itself, which did not load: `legion config check` says why.
	ServiceLegionConfig
	ServiceLocalIdentity
	ServiceSecretsBroker
	ServiceDispatch
	ServiceEnvoyListener
)

var services = [...]string{
	ServiceUnknown: "unknown", ServiceLegionConfig: "legion-config", ServiceLocalIdentity: "local-identity",
	ServiceSecretsBroker: "secrets-broker", ServiceDispatch: "dispatch", ServiceEnvoyListener: "envoy-listener",
}

func (s ProbeService) String() string { return services[s] }

// ProbeStep is a check of the probe.
type ProbeStep int

const (
	StepUnknown ProbeStep = iota
	StepConfig
	StepTrade
	StepWhoami
	StepProjectRead
	StepRoleLookup
)

var steps = [...]string{StepUnknown: "unknown", StepConfig: "config", StepTrade: "trade", StepWhoami: "whoami", StepProjectRead: "project-read", StepRoleLookup: "role-lookup"}

func (s ProbeStep) String() string { return steps[s] }

// service is the service the step asks, which a failure in a deeper service replaces.
func (s ProbeStep) service() ProbeService {
	switch s {
	case StepTrade:
		return ServiceSecretsBroker
	case StepWhoami, StepProjectRead:
		return ServiceDispatch
	case StepRoleLookup:
		return ServiceEnvoyListener
	}
	return ServiceUnknown
}

// FaultKind is why a check failed.
type FaultKind int

const (
	// KindOther is a failure the probe has no fact of: it says only that the check failed.
	KindOther FaultKind = iota
	// KindUnset is a setting that is not set.
	KindUnset
	// KindSharedBearer is legion.yaml selecting the shared bearer where the probe checks the
	// broker credential.
	KindSharedBearer
	// KindUnreadable is a local setting whose file cannot be read or used.
	KindUnreadable
	// KindInvalid is a setting whose value the probe cannot use.
	KindInvalid
	// KindRefused is a service refusing the request (Status, Code).
	KindRefused
	// KindOutage is a service answering that it cannot serve now (Status, Code).
	KindOutage
	// KindUnexpectedStatus is a broker answer whose status is neither a token, a refusal nor an
	// outage (Status).
	KindUnexpectedStatus
	// KindNotJSON is an answer Go's JSON decoder could not read (Offset).
	KindNotJSON
	// KindWrongShape is JSON of another shape than the answer the client reads (Wanted).
	KindWrongShape
	// KindWrongMember is a broker token answer with a member that is wrong (Member).
	KindWrongMember
	// KindSessionMismatch and KindOwnerMissing are invalid whoami identities.
	// KindProjectMismatch also covers a project read that names a different project.
	KindSessionMismatch
	KindProjectMismatch
	KindOwnerMissing
	// KindNoHolder is a listener's 200 that names no holder.
	KindNoHolder
	// KindUnexpectedReason is a listener's 404 that names no holder and another reason than that
	// the role is unclaimed.
	KindUnexpectedReason
	// KindUnexpectedAnswer is a listener's 404 that decodes and names no error.
	KindUnexpectedAnswer
	// KindUnexpectedState is a listener's role lookup that names a holder in a state the listener
	// does not send (HolderState).
	KindUnexpectedState
	// KindStoredFile is a Dispatch answer that is a stored file's bytes.
	KindStoredFile
	// KindRedirectedElsewhere is an answer that redirects to another origin, which is not followed.
	KindRedirectedElsewhere
	// KindLocationUnparsed is an answer that redirects to a Location that does not parse.
	KindLocationUnparsed
	// KindUnread is an HTTP response whose body or trailer could not be read.
	KindUnread
	// KindHeaderUnread is a response whose header could not be read.
	KindHeaderUnread
	// KindAnswerUnread is a response the HTTP client could not read.
	KindAnswerUnread
	// KindAnswerInterrupted is a network failure while reading a response before its body
	// (Network: reset, closed or other).
	KindAnswerInterrupted
	// KindUnanswered is a request that got no answer (Network).
	KindUnanswered
	// KindTimedOut is a check that did not end in time, and KindStopped one that was stopped.
	KindTimedOut
	KindStopped
)

var kinds = [...]string{
	KindOther: "other", KindUnset: "unset", KindSharedBearer: "shared-bearer", KindUnreadable: "unreadable", KindInvalid: "invalid",
	KindRefused: "refused", KindOutage: "outage", KindUnexpectedStatus: "unexpected-status",
	KindNotJSON: "not-json", KindWrongShape: "wrong-shape", KindWrongMember: "wrong-member",
	KindSessionMismatch: "session-mismatch", KindProjectMismatch: "project-mismatch", KindOwnerMissing: "owner-missing",
	KindNoHolder: "no-holder", KindUnexpectedReason: "unexpected-reason", KindUnexpectedAnswer: "unexpected-answer", KindUnexpectedState: "unexpected-state",
	KindStoredFile: "stored-file", KindRedirectedElsewhere: "redirected-elsewhere", KindLocationUnparsed: "location-unparsed",
	KindUnread: "unread", KindHeaderUnread: "header-unread", KindAnswerUnread: "answer-unread",
	KindAnswerInterrupted: "answer-interrupted", KindUnanswered: "unanswered", KindTimedOut: "timed-out", KindStopped: "stopped",
}

func (k FaultKind) String() string { return kinds[k] }

// NetworkKind is why a request got no answer, or why an answer that had started stopped.
type NetworkKind int

const (
	NetworkNone NetworkKind = iota
	NetworkOther
	NetworkDNS
	NetworkTLSCertificate
	NetworkConnectionRefused
	NetworkDial
	// NetworkReset is a connection the other end reset, and NetworkClosed one closed on the
	// probe's side: the reasons an answer that had started can stop (interruptionOf).
	NetworkReset
	NetworkClosed
)

var networks = [...]string{
	NetworkNone: "none", NetworkOther: "other", NetworkDNS: "dns",
	NetworkTLSCertificate: "tls-certificate", NetworkConnectionRefused: "connection-refused", NetworkDial: "dial",
	NetworkReset: "reset", NetworkClosed: "closed",
}

func (n NetworkKind) String() string { return networks[n] }

func networkOf(err error) NetworkKind {
	var dns *net.DNSError
	var certificate *tls.CertificateVerificationError
	var dial *net.OpError
	switch {
	case errors.As(err, &dns):
		return NetworkDNS
	case errors.As(err, &certificate):
		return NetworkTLSCertificate
	case errors.Is(err, syscall.ECONNREFUSED):
		return NetworkConnectionRefused
	case errors.As(err, &dial) && dial.Op == "dial":
		return NetworkDial
	}
	return NetworkOther
}

// interruptionOf is why an answer that had started stopped, read by type: the other end reset the
// connection, the probe's side closed it, or another network failure.
func interruptionOf(err error) NetworkKind {
	switch {
	case errors.Is(err, syscall.ECONNRESET):
		return NetworkReset
	case errors.Is(err, net.ErrClosed):
		return NetworkClosed
	}
	return NetworkOther
}

// TokenMember is a member of the broker's token answer (RFC 6749 section 5.1 and the broker's own).
type TokenMember int

const (
	MemberNone TokenMember = iota
	MemberAccessToken
	MemberTokenType
	MemberRefreshToken
	MemberExpiresIn
	MemberCredentialExpiresAt
	MemberApproveRequestState
	MemberApproveRequestExpiresAt
)

var members = [...]string{
	MemberNone: "none", MemberAccessToken: "access_token", MemberTokenType: "token_type", MemberRefreshToken: "refresh_token",
	MemberExpiresIn: "expires_in", MemberCredentialExpiresAt: "credential_expires_at",
	MemberApproveRequestState: "approve_request.state", MemberApproveRequestExpiresAt: "approve_request.expires_at",
}

func (m TokenMember) String() string { return members[m] }

func tokenMemberOf(name string) TokenMember {
	for m, known := range members {
		if m != int(MemberNone) && known == name {
			return TokenMember(m)
		}
	}
	return MemberNone
}

// ProbeSetting is a setting of legion.yaml or of the pod's environment that the probe reads.
type ProbeSetting int

const (
	SettingNone ProbeSetting = iota
	SettingDispatchURL
	SettingDispatchTokenBroker
	SettingEnvoyURL
	SettingEnvoyTokenFile
	SettingExchangeAudience
	SettingProject
	SettingMachineIdentity
	SettingMachineTokenFile
	SettingBrokerURL
	SettingMachineKey
)

var settings = [...]string{
	SettingNone: "none", SettingDispatchURL: "dispatch_url", SettingDispatchTokenBroker: "dispatch_token_broker",
	SettingEnvoyURL: "envoy_url", SettingEnvoyTokenFile: "envoy_token_file",
	SettingExchangeAudience: "runtime.kubernetes.agent_secrets.exchange_audience", SettingProject: "project",
	SettingMachineIdentity: cipherclient.IdentityVar, SettingMachineTokenFile: cipherclient.MachineTokenFileVar,
	SettingBrokerURL: cipherclient.BrokerURLVar, SettingMachineKey: cipherclient.KeyDirVar,
}

func (s ProbeSetting) String() string { return settings[s] }

// probeRun keeps the facts a final refusal needs even if the shared retry loop returns only a context error.
type probeRun struct {
	sent         *presentedCredentials
	clock        bootprobe.Clock
	deadline     time.Time
	warnings     io.Writer
	whoamiStatus int

	mu       sync.Mutex
	answered map[ProbeService]int
	step     ProbeStep
	service  ProbeService
	stopped  *ProbeFault
	last     *ProbeFault
	retries  int
}

type probeRunKey struct{}

func probeRunIn(ctx context.Context) *probeRun {
	run, _ := ctx.Value(probeRunKey{}).(*probeRun)
	return run
}

func (r *probeRun) begin(step ProbeStep) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.answered)
	r.step, r.service = step, ServiceUnknown
	if r.last != nil {
		r.retries++
	}
}

func (r *probeRun) succeeded() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = nil
	r.retries = 0
}

func (r *probeRun) asked(service ProbeService) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.service = service
	delete(r.answered, service)
}

func (r *probeRun) answer(service ProbeService, status int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answered == nil {
		r.answered = make(map[ProbeService]int)
	}
	r.answered[service] = status
}

func (r *probeRun) statusOf(service ProbeService) int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.answered[service]
}

func (r *probeRun) fault(err error) ProbeFault {
	f := faultOf(err)
	if r != nil && f.Step == StepUnknown {
		r.mu.Lock()
		f.Step = r.step
		if f.Service == ServiceUnknown {
			f.Service = r.service
			if f.Service == ServiceUnknown {
				f.Service = f.Step.service()
			}
		}
		r.mu.Unlock()
	}
	f.Status = r.statusOf(f.Service)
	return f
}

// now is the broker client's clock in the probe: nil, the system's, outside it or for a nil clock.
func (r *probeRun) now() func() time.Time {
	if r == nil || r.clock == nil {
		return nil
	}
	return r.clock.Now
}

// waits is the clock a check waits on before it runs again: the probe's, or the system's outside
// the probe or for a nil clock.
func (r *probeRun) waits() bootprobe.Clock {
	if r == nil || r.clock == nil {
		return bootprobe.WallClock{}
	}
	return probeClockLimit{Clock: r.clock, deadline: r.deadline}
}

type probeClockLimit struct {
	bootprobe.Clock
	deadline time.Time
}

func (c probeClockLimit) Sleep(ctx context.Context, d time.Duration) error {
	remaining := c.deadline.Sub(c.Now())
	if remaining > 0 {
		if err := c.Clock.Sleep(ctx, min(d, remaining)); err != nil {
			return err
		}
	}
	if !c.Now().Before(c.deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// presentedIn is the credentials the probe in ctx presented; nil, which records nothing, outside
// the probe.
func presentedIn(ctx context.Context) *presentedCredentials {
	if run := probeRunIn(ctx); run != nil {
		return run.sent
	}
	return nil
}

// reportedTransient is transient, the rule by which a check of the probe in ctx runs again, which also writes
// each failure it lets run again as a ProbeFault; transient itself outside the probe.
func reportedTransient(ctx context.Context, transient func(error) bool) func(error) bool {
	run := probeRunIn(ctx)
	if run == nil {
		return transient
	}
	return func(err error) bool {
		if !transient(err) {
			return false
		}
		f := run.fault(err)
		if f.Service == ServiceLocalIdentity && f.Kind == KindRefused {
			return false
		}
		run.mu.Lock()
		cachedOutage := run.service == ServiceUnknown && f.Kind == KindOutage &&
			run.last != nil && run.last.Kind == KindOutage && run.last.Step == f.Step && run.last.Service == f.Service
		if cachedOutage {
			f.Status = run.last.Status
		} else {
			run.last = &f
		}
		run.mu.Unlock()
		_ = f.WriteTransient(run.warnings)
		return true
	}
}

func (r *probeRun) stop(err error) error {
	f := r.fault(err)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = &f
	return err
}

// final uses the interruption captured by the attempt, or the last failure when the step was
// interrupted without a response or while waiting to retry.
func (r *probeRun) final(err error) *ProbeFault {
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		f := r.fault(err)
		return &f
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last != nil && r.last.Step == r.step && (r.stopped == nil || r.stopped.Status == 0) {
		f := *r.last
		f.Retries = r.retries
		return &f
	}
	if r.stopped != nil {
		f := *r.stopped
		f.Retries = r.retries
		return &f
	}
	f := faultOf(err)
	return &f
}

// stepError is err, a failure of a check of step: its text is err's, so the daemon's boot prints
// what it printed before.
type stepError struct {
	step ProbeStep
	err  error
}

func (e *stepError) Error() string { return e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

func stepped(step ProbeStep, err error) error {
	if err == nil || step == StepUnknown {
		return err
	}
	return &stepError{step: step, err: err}
}

// settingError is a fault of a setting: its text is the boot's sentence, err's.
type settingError struct {
	service ProbeService
	kind    FaultKind
	setting ProbeSetting
	err     error
}

func (e *settingError) Error() string { return e.err.Error() }
func (e *settingError) Unwrap() error { return e.err }

func settingErr(service ProbeService, kind FaultKind, setting ProbeSetting, err error) error {
	return &settingError{service: service, kind: kind, setting: setting, err: err}
}

// callerMismatch is a whoami answer that names another session or project than the daemon's, or no
// owner: its text is the boot's sentence, which quotes the answer.
type callerMismatch struct {
	kind FaultKind
	text string
}

func (e *callerMismatch) Error() string { return e.text }

func mismatched(kind FaultKind, format string, args ...any) error {
	return &callerMismatch{kind: kind, text: fmt.Sprintf(format, args...)}
}

// requestFailure is a request of the probe that failed where net/http would quote the answer or the
// network (presentingTransport): service is the service it asked. Its text is the kind's name, and
// err, net/http's own error, is never printed; it unwraps to err, so the clients' rules for a
// transport's failures read it as before.
type requestFailure struct {
	service ProbeService
	kind    FaultKind
	err     error
}

func (f *requestFailure) Error() string { return "the request failed: " + f.kind.String() }
func (f *requestFailure) Unwrap() error { return f.err }

// faultOf is err as the probe prints it: the facts its chain carries, read by type, and none of its
// text. A failure in a deeper service names that service: the broker's, when Dispatch's or the
// listener's token transport traded again.
func faultOf(err error) ProbeFault {
	var f ProbeFault
	var step *stepError
	if errors.As(err, &step) {
		f.Step = step.step
	}
	f.Service = f.Step.service()
	var (
		setting    *settingError
		identity   *cipherclient.ProjectedTokenError
		metadata   *cipherclient.MetadataTokenError
		mismatch   *callerMismatch
		refused    *cipherclient.RefusedError
		outage     *cipherclient.UnavailableError
		answer     *cipherclient.AnswerError
		failure    *requestFailure
		refusal    *dispatch.Error
		lookup     *notify.RoleLookupRefused
		unreadable *notify.UnreadableRoleLookup
		lapse      *notify.RoleLookupOutage
		timeout    interface{ Timeout() bool }
	)
	switch {
	case errors.As(err, &setting):
		f.Service, f.Kind, f.Setting = setting.service, setting.kind, setting.setting
		if f.Step == StepUnknown {
			f.Step = StepConfig
		}
	case errors.As(err, &identity):
		f.Service, f.Kind, f.Setting = ServiceLocalIdentity, KindUnreadable, SettingMachineTokenFile
	case errors.As(err, &mismatch):
		f.Service, f.Kind = ServiceDispatch, mismatch.kind
	case errors.As(err, &refused):
		f.Service, f.Kind = ServiceSecretsBroker, KindRefused
		f.code(refused.Code, cipherclient.RegisteredCode)
	case errors.As(err, &outage):
		f.Service, f.Kind = ServiceSecretsBroker, KindOutage
		f.code(outage.OAuthError, cipherclient.RegisteredCode)
	case errors.As(err, &answer):
		f.Service = ServiceSecretsBroker
		switch {
		case f.decoded(err):
		case answer.Member != "":
			f.Kind, f.Member = KindWrongMember, tokenMemberOf(answer.Member)
		default:
			f.Kind = KindUnexpectedStatus
		}
	case errors.As(err, &failure):
		f.Service, f.Kind = failure.service, failure.kind
		switch failure.kind {
		case KindUnanswered:
			f.Network = networkOf(failure.err)
		case KindAnswerInterrupted:
			f.Network = interruptionOf(failure.err)
		}
	case errors.As(err, &metadata):
		f.Service = ServiceLocalIdentity
		switch metadata.Status / 100 {
		case 4:
			f.Kind = KindRefused
		case 5:
			f.Kind = KindOutage
		case 1, 3:
			f.Kind = KindUnexpectedStatus
		}
	case errors.As(err, &refusal):
		f.Service, f.Kind = ServiceDispatch, KindRefused
		if refusal.Status/100 == 5 {
			f.Kind = KindOutage
		}
		f.code(refusal.Code, dispatchcode.Known)
	case errors.Is(err, dispatch.ErrStoredFile):
		f.Service, f.Kind = ServiceDispatch, KindStoredFile
	case errors.Is(err, dispatch.ErrSettingNamesAnotherProject):
		f.Service, f.Kind = ServiceDispatch, KindProjectMismatch
	case errors.As(err, &lookup):
		f.Service = ServiceEnvoyListener
		switch {
		case f.decoded(lookup.Undecoded):
		case lookup.Status == http.StatusOK:
			f.Kind = KindNoHolder
		case lookup.Status == http.StatusNotFound:
			f.Kind = KindUnexpectedReason
		default:
			f.Kind = KindRefused
		}
	case errors.As(err, &unreadable):
		f.Service = ServiceEnvoyListener
		if !f.decoded(unreadable.Undecoded) {
			f.Kind = KindUnexpectedAnswer
		}
	case errors.As(err, &lapse):
		f.Service, f.Kind = ServiceEnvoyListener, KindOutage
	case errors.Is(err, errUnsentHolderState):
		f.Service, f.Kind = ServiceEnvoyListener, KindUnexpectedState
	case f.decoded(err):
	case errors.Is(err, context.Canceled):
		f.Kind = KindStopped
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		f.Kind = KindTimedOut
	}
	return f
}

// code records code, the code an answer named, where known declares it, and that the answer named
// one otherwise.
func (f *ProbeFault) code(code string, known func(string) bool) {
	switch {
	case code == "":
	case known(code):
		f.Code = code
	default:
		f.CodeWithheld = true
	}
}

// decoded records the facts of Go's JSON decoder's error in err's chain, and reports whether it
// holds one: the byte the decoder stopped at, or the Go type it wanted. The decoder's own message,
// which can quote the answer, is not read.
func (f *ProbeFault) decoded(err error) bool {
	var syntax *json.SyntaxError
	var shape *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		f.Kind, f.Offset = KindNotJSON, syntax.Offset
	case errors.As(err, &shape):
		f.Kind, f.Wanted = KindWrongShape, shape.Type
	default:
		return false
	}
	return true
}

// presentedCredentials holds each credential the probe presented or holds: the subject token and
// the DPoP proof of each trade, the token the first trade gave, and the bearer and the DPoP proof of
// each request to Dispatch and the listener. The daemon's boot holds none (a nil
// *presentedCredentials).
type presentedCredentials struct {
	mu     sync.Mutex
	values []string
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

// overlapRun is the shortest run of a credential that the probe's report may not hold.
const overlapRun = 8

// overlaps reports whether value, a value of the probe's own that its report prints, shares a run
// of overlapRun bytes with a credential the probe presented: one may equal or hold the other, as a
// broker token may equal the daemon's session.
func (p *presentedCredentials) overlaps(value string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, credential := range p.values {
		short, long := value, credential
		if len(short) > len(long) {
			short, long = long, short
		}
		if len(short) < overlapRun {
			if short != "" && strings.Contains(long, short) {
				return true
			}
			continue
		}
		for i := 0; i+overlapRun <= len(short); i++ {
			if strings.Contains(long, short[i:i+overlapRun]) {
				return true
			}
		}
	}
	return false
}

// transport is base recording what each request to service presents, and failing as
// presentingTransport says; base itself outside the probe.
func (p *presentedCredentials) transport(service ProbeService, base http.RoundTripper) http.RoundTripper {
	if p == nil {
		return base
	}
	return presentingTransport{base: base, sent: p, service: service}
}

// client is c with its requests to service sent through transport over clientBase, past any
// TLS-timeout recorder the process installed in c (tlsTimeouts writes a library's text to the
// process's stderr); c itself outside the probe.
func (p *presentedCredentials) client(service ProbeService, c *http.Client) *http.Client {
	if p == nil {
		return c
	}
	recording := *c
	recording.Transport = p.transport(service, clientBase)
	return &recording
}

// presentingTransport records what each request presents and the status of each answer before a
// client reads its body, so a fault found later in decoding still names the answer's status. It fails
// where net/http would quote the answer or the network, with a requestFailure that names its kind
// alone: a redirect to another origin, a Location that does not parse, no answer, and an answer it
// could not read. Each connection closes after its answer, so that no byte a service sends after it
// reaches net/http's log of an idle connection.
type presentingTransport struct {
	base    http.RoundTripper
	sent    *presentedCredentials
	service ProbeService
}

func (t presentingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	run := probeRunIn(r.Context())
	run.asked(t.service)
	if _, credential, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok {
		t.sent.add(credential)
	}
	t.sent.add(r.Header.Get("DPoP"))
	var answered atomic.Bool
	trace := &httptrace.ClientTrace{
		GotFirstResponseByte: func() { answered.Store(true) },
		Got1xxResponse: func(status int, _ textproto.MIMEHeader) error {
			run.answer(t.service, status)
			return nil
		},
	}
	traced := r.WithContext(httptrace.WithClientTrace(r.Context(), trace))
	traced.Cancel = nil
	traced.Close = true
	response, err := t.base.RoundTrip(traced)
	if response != nil {
		run.answer(t.service, response.StatusCode)
	}
	if err != nil {
		return nil, &requestFailure{service: t.service, kind: responseFailureKind(traced.Context(), err, answered.Load()), err: err}
	}
	switch response.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		if location := response.Header.Get("Location"); location != "" {
			target, err := r.URL.Parse(location)
			switch {
			case err != nil:
				_ = response.Body.Close()
				return nil, &requestFailure{service: t.service, kind: KindLocationUnparsed}
			case !sameOrigin(r.URL, target):
				_ = response.Body.Close()
				return nil, &requestFailure{service: t.service, kind: KindRedirectedElsewhere}
			}
		}
	}
	response.Body = answerBody{ReadCloser: response.Body, service: t.service, ctx: traced.Context()}
	return response, nil
}

func responseFailureKind(ctx context.Context, err error, answered bool) FaultKind {
	var network net.Error
	switch {
	case ctx.Err() == context.Canceled:
		return KindStopped
	case ctx.Err() == context.DeadlineExceeded:
		return KindTimedOut
	case errors.Is(err, context.Canceled):
		return KindStopped
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return KindTimedOut
	case !answered:
		return KindUnanswered
	case errors.As(err, new(textproto.ProtocolError)), errors.Is(err, io.ErrUnexpectedEOF):
		return KindHeaderUnread
	case network != nil:
		return KindAnswerInterrupted
	default:
		return KindAnswerUnread
	}
}

func sameOrigin(a, b *url.URL) bool {
	return b != nil && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// answerBody classifies read failures at the request boundary, where the request's context is still available.
type answerBody struct {
	io.ReadCloser
	service ProbeService
	ctx     context.Context
}

func (b answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		kind := responseFailureKind(b.ctx, err, true)
		if kind != KindStopped && kind != KindTimedOut {
			kind = KindUnread
		}
		err = &requestFailure{service: b.service, kind: kind, err: err}
	}
	return n, err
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

// withheld replaces each form of a presented credential and checks the resulting text for overlaps.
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
	containsCredential := func(text string) bool {
		return slices.ContainsFunc(words, func(word redact.Word) bool {
			return strings.Contains(text, word.Text)
		})
	}
	if !containsCredential(shown) {
		return shown
	}
	fallback := "legion: probe output withheld\n"
	if containsCredential(fallback) {
		fallback = ""
	}
	var safe strings.Builder
	for line := range strings.SplitAfterSeq(shown, "\n") {
		if containsCredential(line) {
			line = fallback
		}
		safe.WriteString(line)
	}
	if result := safe.String(); !containsCredential(result) {
		return result
	}
	return ""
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
