//go:build linux

package helper

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ctxlock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oauthrefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/serverwait"
)

const operatorFileNamed = "the operator file AGENT_SECRETS_OPERATOR_FILE names (default ~/.config/agent-secrets/operator)"

var errNoCredential = errors.New("no machine credential")

func (b *Broker) noCredentialFailure() cipherclient.Failure {
	return modeFailure(b.Identity != nil, b.identityStopped.Load())
}

func (b *Broker) noCredential() error {
	return cipherclient.WithHint(errNoCredential, b.noCredentialFailure())
}

func (b *Broker) noCredentialText() string {
	return b.noCredential().Error()
}

const (
	defaultRefreshEvery      = 24 * time.Hour
	defaultRefreshRetry      = 15 * time.Second
	maxRetryAfter            = time.Minute
	defaultRefreshBackoff    = time.Minute
	maxRefreshRetry          = time.Hour
	defaultStartRefreshBound = 5 * time.Second
)

type machineCredential struct {
	key          *ecdsa.PrivateKey
	id           string
	expiresAt    time.Time
	refreshToken string
	gone         chan struct{}
}

func (f *MachineFile) credential() *machineCredential {
	return &machineCredential{key: f.Key, id: f.CredentialID, expiresAt: f.ExpiresAt.UTC(), refreshToken: f.RefreshToken, gone: make(chan struct{})}
}

type loginState struct {
	Code, State         string
	VerificationURI     string
	Reason              string
	CredentialHeld      bool
	CredentialExpiresAt time.Time
	Refused             bool
	Dropped             string
}

type Broker struct {
	URL             cipheraddr.Address
	OperatorFile    string
	MachineFile     string
	Identity        *cipherclient.Client
	SignIns         SignIns
	SignInBoxesFile string
	FirstOnMachine  bool
	HTTP            *http.Client
	Log             *slog.Logger
	Clock           clock.Clock

	cred                                                        atomic.Pointer[machineCredential]
	identityStopped                                             atomic.Bool
	loginMu                                                     sync.Mutex
	login                                                       atomic.Pointer[loginState]
	credMu                                                      ctxlock.Mutex
	closed                                                      bool
	stateMu                                                     sync.Mutex
	dropped                                                     string
	installed                                                   chan struct{}
	testClearHook, testBeforeDrop                               func()
	testWatchEnded                                              func(cred *machineCredential)
	testInstalled                                               func()
	testRefreshLoopStarts, testRefreshLoopWaits, testRefreshDue func()
	expiryWarning                                               time.Duration
	refreshEvery, refreshRetry                                  time.Duration
	startRefreshBound                                           time.Duration
	signInKeepEvery                                             time.Duration
	signInHolds                                                 signInHolds
	testSave                                                    func(f *MachineFile, path string) error
	testLoginWait                                               func(wait time.Duration, da *oauth2.DeviceAuthResponse)
	testLoginNow                                                func() time.Time

	unsaved     *machineCredential
	refusedCred *machineCredential

	signalsOnce     sync.Once
	signals         refreshSignals
	rescheduleTaken atomic.Bool
}

type SignIns interface {
	Current(ctx context.Context) (*cipherclient.Authority, error)
	Refused(ctx context.Context, credentialID string) error
	SignedIn() (person, thumbprint string, err error)
}

type BrokerError struct {
	Status   int
	Code     string
	Message  string
	said     *string
	withheld bool
}

func (e *BrokerError) Error() string {
	s := fmt.Sprintf("broker %d", e.Status)
	if e.Code != "" && !e.withheld {
		s += " " + redact.OneLine(e.Code)
	}
	if e.Message != "" {
		s += ": " + redact.OneLine(e.Message)
	}
	return s
}

func (e *BrokerError) says(phrase string) bool {
	return e.said != nil && strings.Contains(*e.said, phrase)
}

func (b *Broker) readOperator() (string, error) {
	data, err := os.ReadFile(b.OperatorFile)
	if err != nil {
		return "", fileError("read", operatorFileNamed, err)
	}
	operator := strings.TrimSpace(string(data))
	if operator == "" {
		return "", fmt.Errorf("%s is empty", operatorFileNamed)
	}
	return operator, nil
}

func (b *Broker) Operator() string {
	operator, _ := b.readOperator()
	return operator
}

func (b *Broker) oauthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID: oauthwire.ClientID, Scopes: []string{oauthwire.Scope},
		Endpoint: oauth2.Endpoint{
			DeviceAuthURL: b.URL.Raw() + "/v1/oauth/device_authorization",
			TokenURL:      b.URL.Raw() + "/v1/oauth/token",
			AuthStyle:     oauth2.AuthStyleInParams,
		},
	}
}

func (b *Broker) httpClient() *http.Client {
	return redirects.Refused(cmp.Or(b.HTTP, http.DefaultClient))
}

func (b *Broker) baseTransport() http.RoundTripper {
	if t := b.httpClient().Transport; t != nil {
		return t
	}
	return http.DefaultTransport
}

func (b *Broker) contextClient(ctx context.Context) *http.Client {
	client := *b.httpClient()
	client.Transport = contextTransport{ctx: ctx, base: b.baseTransport()}
	return &client
}

type contextTransport struct {
	ctx  context.Context
	base http.RoundTripper
}

func (t contextTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req.WithContext(t.ctx))
}

func (b *Broker) tokenClient(key *ecdsa.PrivateKey) *http.Client {
	client := b.httpClient()
	client.Transport = cipherclient.NewDPoPTransport(key, b.baseTransport())
	return client
}

func (b *Broker) tokenContext(ctx context.Context, key *ecdsa.PrivateKey) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, b.tokenClient(key))
}

func oauthBrokerError(err error, addr cipheraddr.Address) error {
	shown := addr.Error(err)
	re, ok := redact.BrokerAnswer(err)
	if !ok {
		return shown
	}
	be := &BrokerError{Code: re.ErrorCode, Message: re.ErrorDescription}
	if re.Response != nil {
		be.Status = re.Response.StatusCode
	}
	if code, message, ok := strings.Cut(re.ErrorDescription, ": "); ok && re.ErrorCode == "invalid_request" {
		be.Code, be.Message = code, message
	}
	if addr.Cause(err).Error() != re.Error() {
		if be.Status == 0 {
			return shown
		}
		withheld := &BrokerError{Status: be.Status, withheld: true}
		if !addr.Clean() {
			withheld.Message = cipheraddr.WordsNotPrinted
		}
		return withheld
	}
	return be
}

func machineFileFrom(key *ecdsa.PrivateKey, tok *oauth2.Token) (*MachineFile, error) {
	id, _ := tok.Extra(oauthwire.ExtraCredentialID).(string)
	raw, _ := tok.Extra(oauthwire.ExtraCredentialExpiresAt).(string)
	expiresAt, err := time.Parse(time.RFC3339, raw)
	if id == "" || err != nil || tok.RefreshToken == "" {
		return nil, fmt.Errorf("the broker's token answer lacks a %s, an RFC 3339 %s or a refresh_token", oauthwire.ExtraCredentialID, oauthwire.ExtraCredentialExpiresAt)
	}
	return &MachineFile{Key: key, CredentialID: id, ExpiresAt: expiresAt.UTC(), RefreshToken: tok.RefreshToken}, nil
}

func (b *Broker) Login(ctx context.Context, hostname string) (string, error) {
	b.loginMu.Lock()
	defer b.loginMu.Unlock()
	if ls := b.login.Load(); ls != nil && ls.State == "pending" {
		return ls.Code, nil
	}
	key, err := proof.NewKey()
	if err != nil {
		return "", err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return "", err
	}
	operator, err := b.readOperator()
	if err != nil {
		return "", err
	}
	details := []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: hostname}}
	compact, err := record.Sign(key, b.URL.Raw(), details, "", operator, nil, time.Now())
	if err != nil {
		return "", err
	}
	cfg := b.oauthConfig()
	ctx, reach := traceReach(ctx)
	asked := b.loginNow()
	da, err := cfg.DeviceAuth(context.WithValue(ctx, oauth2.HTTPClient, b.contextClient(ctx)),
		oauth2.SetAuthURLParam("request", compact), oauth2.SetAuthURLParam("dpop_jkt", thumbprint))
	if err != nil {
		return "", reach.settle(oauthBrokerError(err, b.URL))
	}
	if da.DeviceCode == "" || da.UserCode == "" {
		return "", reach.settle(errors.New("broker returned no device_code/user_code"))
	}
	named := da.Interval
	hourEnds := cipherclient.BoundDeviceAuth(da, b.loginNow())
	if left := da.Expiry.Sub(b.loginNow()); time.Duration(da.Interval)*time.Second >= left {
		return "", unpollableCode(da.Expiry.Sub(asked), left, named, da.Interval, hourEnds)
	}
	b.recordLogin(&loginState{Code: da.UserCode, State: "pending", VerificationURI: da.VerificationURI})
	go b.pollLogin(key, cfg, da, operator)
	return da.UserCode, nil
}

func (b *Broker) loginNow() time.Time {
	if b.testLoginNow != nil {
		return b.testLoginNow()
	}
	return time.Now()
}

// unpollableCode is Login's refusal of a device code that lapses, left from now, no later than
// its first poll, used seconds on (a poll waits the interval first, RFC 8628 section 3.5): no poll
// could reach it, and an approval of it would mint a launcher credential no poll collects. lived
// is the code's end less the moment Login asked for it: x/oauth2 dates the end from its request,
// less the round trip, so lived is the broker's lifetime and lived less left the round trip. The
// line names the interval the broker named, with the one used where the bounds set it, and what
// ends the code: the hour this machine polls a code at most, where hourEnds
// (cipherclient.BoundDeviceAuth) or where the interval used is the hour and the broker's lifetime
// longer; a lifetime that had passed when the answer came, a negative one or one x/oauth2 wraps
// into the past, as it does one of about 292 to 584 years; the round trip, where the broker's
// lifetime alone outlives an interval under the hour; or else that lifetime, and that the round
// trip outlasted it where it did. It names what must change at the broker, worded from that cause
// (unpollableRemedy), not asking again, which would meet the same answer, but for the round trip,
// which a faster answer cures, and where the answer outlasted the code, after which the codes must
// also outlive the interval by more than the answers take.
//
// lived is the broker's whole seconds only as far as a clock reading is on time: x/oauth2's type
// holds the code's end and no raw expires_in, and one it wraps forward keeps a fraction of a
// second that no reading of lived tells from a pause. So a line never names a cure the code's own
// end may already meet: where it names a lifetime the interval is no shorter than, it says the
// codes must also outlive the interval by more than the answers take (transit), which holds
// whatever lived holds, and a cure by the answer's speed names no more time than lived leaves, to
// a millisecond (the whole seconds, or the time lived leaves where that is less). A code that had
// lapsed by the time its answer arrived meets no cure by a lifetime: its end is past.
func unpollableCode(lived, left time.Duration, named, used int64, hourEnds bool) error {
	var poll string
	switch {
	case named == 0:
		poll = fmt.Sprintf("no poll interval or one of 0 s, so one of %d s", used)
	case named != used:
		poll = fmt.Sprintf("a poll interval of %d s, so one of %d s", named, used)
	default:
		poll = fmt.Sprintf("a poll interval of %d s", named)
	}
	const lapses = "the code would lapse before its first poll"
	const verdict = "no machine login works at that broker until"
	const outlive = "once its codes outlive its poll interval by more than its answers take to arrive"
	const transit = ", and then only " + outlive
	lifetime := lived.Round(time.Second)
	interval := time.Duration(used) * time.Second
	if hourEnds || (used == cipherclient.MostDeviceInterval && lifetime > interval) {
		return fmt.Errorf("the broker answered %s, and this machine polls a device code for an hour at most: %s; %s its poll interval is shorter than an hour", poll, lapses, verdict)
	}
	if lived <= 0 {
		return fmt.Errorf("the broker answered a device code that had lapsed by the time its answer arrived (a negative lifetime, or one this machine's OAuth library wraps into the past, as it does one of about 292 to 584 years), with %s; %s %s, and this machine's OAuth library does not wrap their lifetime into the past, as it wraps none under about 292 years", poll, verdict, unpollableRemedy(named, used, lifetime))
	}
	lives := fmt.Sprintf("the broker answered a device code that lives %d s, with %s", lifetime/time.Second, poll)
	if interval >= lifetime && left > 0 {
		return fmt.Errorf("%s: %s; %s %s%s", lives, lapses, verdict, unpollableRemedy(named, used, lifetime), transit)
	}
	trip := lived - left
	took := fmt.Sprintf("%s, but its answer took %.3f s to arrive", lives, trip.Seconds())
	if interval >= lifetime {
		return fmt.Errorf("%s, so the code had lapsed; %s %s%s", took, verdict, unpollableRemedy(named, used, lifetime), transit)
	}
	rest := "none of it, so the code had lapsed"
	if left > 0 {
		rest = fmt.Sprintf("%.3f s of it: %s", left.Seconds(), lapses)
	}
	over := lifetime - interval
	within := fmt.Sprintf("%d s", over/time.Second)
	if held := (lived - interval).Truncate(time.Millisecond); held < over-time.Millisecond {
		within = fmt.Sprintf("%.3f s", held.Seconds())
	}
	return fmt.Errorf("%s, which left %s; a machine login works at that broker where its answer arrives in less than %s, or "+outlive, took, rest, within)
}

func unpollableRemedy(named, used int64, lifetime time.Duration) string {
	switch {
	case named == 0 && lifetime > cipherclient.LeastDeviceInterval*time.Second:
		return fmt.Sprintf("it names a poll interval shorter than its codes' lifetime, or its codes live longer than %d s", used)
	case named == 0:
		return fmt.Sprintf("its codes live longer than %d s, or than both %d s and a poll interval it names", used, cipherclient.LeastDeviceInterval)
	case used == cipherclient.LeastDeviceInterval:
		return fmt.Sprintf("its codes live longer than %d s, the least poll interval this machine keeps", used)
	case lifetime > cipherclient.LeastDeviceInterval*time.Second:
		return "its poll interval is shorter than its codes' lifetime"
	case used == cipherclient.MostDeviceInterval:
		return "its poll interval is shorter than an hour and its codes live longer than it"
	default:
		return "its codes live longer than its poll interval"
	}
}

func (b *Broker) LoginStatus() loginState {
	b.stateMu.Lock()
	ls, cred, dropped := b.login.Load(), b.cred.Load(), b.dropped
	b.stateMu.Unlock()
	if ls == nil {
		return loginState{}
	}
	out := *ls
	out.CredentialHeld = cred != nil
	if cred != nil {
		out.CredentialExpiresAt = cred.expiresAt
	}
	if !out.CredentialHeld && dropped != "" {
		out.Refused, out.Dropped = true, dropped
		if out.State != "pending" {
			out.State, out.Reason = "expired", ""
		}
	}
	return out
}

func (b *Broker) noCredentialReason() string {
	ls := b.LoginStatus()
	return NoCredentialReason(ls.State, ls.Reason, ls.Refused, ls.Dropped)
}

func (b *Broker) recordLogin(ls *loginState) {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	b.login.Store(ls)
	b.dropped = ""
}

func (b *Broker) HasCredential() bool {
	return b.cred.Load() != nil
}

func (b *Broker) CredentialInstalled() <-chan struct{} {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	if b.installed == nil {
		b.installed = make(chan struct{})
	}
	return b.installed
}

func (b *Broker) installCredential(cred *machineCredential, issued *loginState) *machineCredential {
	b.stateMu.Lock()
	old := b.cred.Swap(cred)
	b.login.Store(issued)
	b.dropped = ""
	b.refusedCred = nil
	if b.installed != nil {
		close(b.installed)
	}
	b.installed = make(chan struct{})
	b.stateMu.Unlock()
	if b.testInstalled != nil {
		b.testInstalled()
	}
	if old != nil {
		close(old.gone)
	}
	go b.watchExpiry(cred)
	select {
	case b.refreshSignals().reschedule <- struct{}{}:
	default:
	}
	return old
}

func (b *Broker) pollLogin(key *ecdsa.PrivateKey, cfg *oauth2.Config, da *oauth2.DeviceAuthResponse, operator string) {
	client := b.tokenClient(key)
	ctx, cancel := context.WithDeadline(context.Background(), da.Expiry)
	defer cancel()
	settle := func(state, reason string) {
		b.recordLogin(&loginState{Code: da.UserCode, State: state, Reason: reason})
	}
	interval := time.Duration(da.Interval) * time.Second
	wait := interval
	unreached := 0
	for {
		if left := time.Until(da.Expiry); left > 0 {
			b.loginWait(ctx, min(wait, left), da)
		}
		if time.Until(da.Expiry) <= 0 {
			settle("expired", pollsUnreached(unreached))
			return
		}
		tok, err := devicePoll(ctx, client, cfg, da)
		if err == nil {
			b.keepLogin(key, tok, da.UserCode, operator)
			return
		}
		switch oauthrefusal.Refusal(err) {
		case "access_denied":
			settle("denied", "")
			return
		case "expired_token", "invalid_grant":
			settle("expired", "")
			return
		}
		if ctx.Err() != nil {
			continue
		}
		var answered *oauth2.RetrieveError
		outage := !errors.As(err, &answered) || oauthrefusal.Outage(answered.Response.StatusCode)
		if outage {
			unreached++
		} else {
			unreached = 0
		}
		if outage || (answered != nil && answered.ErrorCode == "slow_down") {
			interval += deviceIntervalStep
		}
		wait = interval
		if outage {
			wait = max(interval, retryAfter(err))
		}
	}
}

func (b *Broker) loginWait(ctx context.Context, d time.Duration, da *oauth2.DeviceAuthResponse) {
	if b.testLoginWait != nil {
		b.testLoginWait(d, da)
		return
	}
	_ = b.clock().Sleep(ctx, d)
}

func devicePoll(ctx context.Context, client *http.Client, cfg *oauth2.Config, da *oauth2.DeviceAuthResponse) (*oauth2.Token, error) {
	form := url.Values{
		"client_id":   {cfg.ClientID},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {da.DeviceCode},
	}
	if len(cfg.Scopes) > 0 {
		form.Set("scope", strings.Join(cfg.Scopes, " "))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read the device code poll's answer: %w", err)
	}
	answer := &oauth2.RetrieveError{Response: resp, Body: body}
	var tok *oauth2.Token
	if content, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); content == "application/x-www-form-urlencoded" || content == "text/plain" {
		if vals, err := url.ParseQuery(string(body)); err == nil {
			answer.ErrorCode, answer.ErrorDescription, answer.ErrorURI = vals.Get("error"), vals.Get("error_description"), vals.Get("error_uri")
			tok = (&oauth2.Token{AccessToken: vals.Get("access_token"), TokenType: vals.Get("token_type"), RefreshToken: vals.Get("refresh_token")}).WithExtra(vals)
			if seconds, _ := strconv.Atoi(vals.Get("expires_in")); seconds > 0 {
				tok.Expiry = time.Now().Add(time.Duration(seconds) * time.Second)
			}
		}
	} else {
		var fields struct {
			AccessToken  string      `json:"access_token"`
			TokenType    string      `json:"token_type"`
			RefreshToken string      `json:"refresh_token"`
			ExpiresIn    json.Number `json:"expires_in"`
			Error        string      `json:"error"`
			Description  string      `json:"error_description"`
			URI          string      `json:"error_uri"`
		}
		raw := map[string]any{}
		if json.Unmarshal(body, &fields) == nil && json.Unmarshal(body, &raw) == nil {
			answer.ErrorCode, answer.ErrorDescription, answer.ErrorURI = fields.Error, fields.Description, fields.URI
			tok = (&oauth2.Token{AccessToken: fields.AccessToken, TokenType: fields.TokenType, RefreshToken: fields.RefreshToken}).WithExtra(raw)
			if seconds, _ := fields.ExpiresIn.Int64(); seconds > 0 {
				tok.Expiry, tok.ExpiresIn = time.Now().Add(time.Duration(seconds)*time.Second), seconds
			}
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 || answer.ErrorCode != "" {
		return nil, answer
	}
	if tok == nil || tok.AccessToken == "" {
		return nil, errors.New("the broker's 2xx answer to a device code poll holds no access_token")
	}
	return tok, nil
}

const deviceIntervalStep = 5 * time.Second

func pollsUnreached(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "the broker was unreachable or busy for the last poll"
	}
	return fmt.Sprintf("the broker was unreachable or busy for the last %d polls", n)
}

func (b *Broker) keepLogin(key *ecdsa.PrivateKey, tok *oauth2.Token, code, operator string) {
	f, err := machineFileFrom(key, tok)
	var replaced *machineCredential
	if err == nil {
		b.credMu.Lock()
		if err = b.saveFile(f); err == nil {
			b.stateMu.Lock()
			refused := b.refusedCred
			b.stateMu.Unlock()
			replaced = b.installCredential(f.credential(), &loginState{Code: code, State: "issued"})
			if replaced == nil {
				replaced = refused
			}
		}
		b.credMu.Unlock()
	}
	if err != nil {
		b.logger().Error("machine login approved, but the helper could not keep it; "+cipherclient.Hint(cipherclient.FailureNoMachineLogin), "error", err)
		b.recordLogin(&loginState{Code: code, State: "expired"})
		return
	}
	b.logger().Info("machine login issued; the helper holds a launcher credential",
		"credential_id", f.CredentialID, "operator", operator, "expires_at", f.ExpiresAt.Format(time.RFC3339))
	if replaced != nil && replaced.id != f.CredentialID {
		b.retireReplaced(replaced)
	}
}

func (b *Broker) retireReplaced(old *machineCredential) {
	url := b.URL.Raw() + "/v1/operator/machines/" + old.id + "/retire"
	err := func() error {
		compact, err := proof.SignLauncher(old.key, old.id, http.MethodPost, url, time.Now())
		if err != nil {
			return err
		}
		req, err := http.NewRequest(http.MethodPost, url, nil)
		if err != nil {
			return b.URL.Error(err)
		}
		req.Header.Set("Proof", compact)
		return b.do(req, []int{http.StatusNoContent}, nil)
	}()
	if err != nil {
		b.logger().Warn("the helper could not retire the machine login a new one replaced; it lapses at its expiry, or end it and its sessions with agent-secrets machine revoke",
			"credential_id", old.id, "error", err)
		return
	}
	b.logger().Info("the helper retired the machine login a new one replaced", "credential_id", old.id)
}

func (b *Broker) Start(ctx context.Context) error {
	if b.SignIns != nil {
		if b.SignInBoxesFile != "" {
			b.loadSignInHolds()
		}
		go b.keepSignIns(ctx)
	}
	if b.Identity != nil {
		return b.startIdentity(ctx)
	}
	if err := RemoveLeftoverMachineTemps(b.MachineFile); err != nil {
		b.logger().Error("removing the temporary files an interrupted machine file save left", "machine_file", MachineFileNamed, "error", err)
	}
	f, err := LoadMachineFile(b.MachineFile)
	sched := b.newRetrySchedule()
	switch {
	case errors.Is(err, os.ErrNotExist):
		go b.refreshLoop(ctx, b.refreshEveryOrDefault(), sched)
		return nil
	case err != nil:
		return err
	}
	kept := f.credential()
	b.credMu.Lock()
	bounded, cancel := b.clock().WithTimeout(ctx, b.startRefreshBoundOrDefault())
	next, refusal, err := b.redeem(bounded, kept)
	cancel()
	first := time.Duration(0)
	switch {
	case refusal != "":
		b.installCredential(kept, &loginState{State: "issued"})
		b.drop(kept, dropRefreshRefused, "code", refusal)
		b.removeRefusedFile()
	case err != nil:
		b.installCredential(kept, &loginState{State: "issued"})
		first = sched.next(err)
	default:
		saveErr := b.saveFile(next)
		if saveErr != nil {
			first = sched.retry
		}
		f = next
		installed := next.credential()
		b.installCredential(installed, &loginState{State: "issued"})
		if saveErr != nil {
			b.unsaveFile(installed, saveErr)
		}
	}
	b.takeReschedule()
	b.credMu.Unlock()
	if refusal == "" {
		b.logger().Info("the helper resumed the machine login it kept", "credential_id", f.CredentialID,
			"expires_at", f.ExpiresAt.Format(time.RFC3339), "machine_file", MachineFileNamed)
	}
	if first == 0 {
		first = b.nextRefresh(b.refreshEveryOrDefault())
	}
	go b.refreshLoop(ctx, first, sched)
	return nil
}

var errAnswerLacksCredential = fmt.Errorf("the broker's token answer carries no %s or RFC 3339 %s, so it gives this machine no launcher credential", oauthwire.ExtraCredentialID, oauthwire.ExtraCredentialExpiresAt)

const identityShutdownLine = "the helper stopped trading this machine's identity: it is shutting down"

func (b *Broker) startIdentity(ctx context.Context) error {
	first := make(chan struct{})
	var once sync.Once
	go func() {
		err := b.Identity.Run(ctx, func(_ context.Context, token *cipherclient.Token) error {
			if token.CredentialID == "" || token.CredentialExpiresAt.IsZero() {
				return errAnswerLacksCredential
			}
			cred := &machineCredential{key: b.Identity.Key(), id: token.CredentialID, expiresAt: token.CredentialExpiresAt.UTC(), gone: make(chan struct{})}
			b.credMu.Lock()
			b.installCredential(cred, &loginState{State: "issued"})
			b.credMu.Unlock()
			b.logger().Info("the helper traded this machine's identity for its launcher credential",
				"credential_id", cred.id, "expires_at", cred.expiresAt.Format(time.RFC3339))
			once.Do(func() { close(first) })
			return nil
		})
		if err != nil {
			b.identityStopped.Store(true)
			reason := b.URL.Error(err)
			if errors.Is(err, errAnswerLacksCredential) {
				reason = err
			}
			b.logger().Error("the helper stopped trading this machine's identity: nothing renews its launcher credential, and no session enrols under this machine's credential once that lapses, until the helper restarts", "error", reason)
		} else {
			b.logger().Info(identityShutdownLine)
		}
		once.Do(func() { close(first) })
	}()
	select {
	case <-first:
	case <-b.clock().After(b.startRefreshBoundOrDefault()):
	case <-ctx.Done():
	}
	return nil
}

func (b *Broker) startRefreshBoundOrDefault() time.Duration {
	if b.startRefreshBound > 0 {
		return b.startRefreshBound
	}
	return defaultStartRefreshBound
}

type refreshSignals struct {
	reschedule chan struct{}
	refused    chan *machineCredential
}

func (b *Broker) refreshSignals() refreshSignals {
	b.signalsOnce.Do(func() {
		b.signals = refreshSignals{reschedule: make(chan struct{}, 1), refused: make(chan *machineCredential, 1)}
	})
	return b.signals
}

func (b *Broker) takeReschedule() bool {
	select {
	case <-b.refreshSignals().reschedule:
		return true
	default:
		return false
	}
}

func (b *Broker) takeAttemptReschedule() {
	if b.takeReschedule() {
		b.rescheduleTaken.Store(true)
	}
}

func (b *Broker) wakeRefused(cred *machineCredential) {
	ch := b.refreshSignals().refused
	for {
		select {
		case ch <- cred:
			return
		default:
		}
		select {
		case <-ch:
		default:
		}
	}
}

func (b *Broker) refreshEveryOrDefault() time.Duration {
	if b.refreshEvery == 0 {
		return defaultRefreshEvery
	}
	return b.refreshEvery
}

func (b *Broker) refreshRetryOrDefault() time.Duration {
	if b.refreshRetry == 0 {
		return defaultRefreshRetry
	}
	return b.refreshRetry
}

func (b *Broker) newRetrySchedule() retrySchedule {
	return retrySchedule{retry: b.refreshRetryOrDefault(), backoffStart: defaultRefreshBackoff, backoff: defaultRefreshBackoff}
}

func (b *Broker) saveFile(f *MachineFile) error {
	if b.closed {
		return nil
	}
	if b.testSave != nil {
		return b.testSave(f, b.MachineFile)
	}
	return f.Save(b.MachineFile)
}

func (b *Broker) Close() {
	b.credMu.Lock()
	defer b.credMu.Unlock()
	b.closed = true
}

var (
	unsavedRemovedMsg = "the helper could not keep the machine login's refresh on disk; removed the machine file, which named a token the broker has rotated away: the login is held only in memory, the helper retries only the save every 15 s, and a restart before a save lands needs a new approval; " +
		cipherclient.Hint(cipherclient.FailureNoMachineLogin)
	unsavedStuckMsg = "the helper could not keep the machine login's refresh on disk, nor remove the machine file: a restart before the disk is writable again presents a token the broker has rotated away, and the broker revokes the machine as a reuse, ending its sessions; make the disk writable, and do not restart the helper until then"
)

func (b *Broker) unsaveFile(cred *machineCredential, err error) {
	b.unsaved = cred
	if rerr := RemoveMachineFile(b.MachineFile); rerr != nil {
		b.logger().Error(unsavedStuckMsg, "credential_id", cred.id, "machine_file", MachineFileNamed, "error", errors.Join(err, rerr))
		return
	}
	b.logger().Error(unsavedRemovedMsg, "credential_id", cred.id, "machine_file", MachineFileNamed, "error", err)
}

func (b *Broker) retrySave(cred *machineCredential) error {
	err := b.saveFile(&MachineFile{Key: cred.key, CredentialID: cred.id, ExpiresAt: cred.expiresAt, RefreshToken: cred.refreshToken})
	if err == nil {
		b.unsaved = nil
		b.logger().Info("the helper kept the machine login's refresh on disk", "credential_id", cred.id, "machine_file", MachineFileNamed)
		return nil
	}
	b.logger().Warn("the helper still cannot keep the machine login's refresh on disk; retrying the save", "credential_id", cred.id, "machine_file", MachineFileNamed, "error", err)
	return err
}

func (b *Broker) nextRefresh(every time.Duration) time.Duration {
	cred := b.cred.Load()
	if cred == nil {
		return every
	}
	return min(every, max(0, b.until(cred.expiresAt)/2))
}

func (b *Broker) refreshLoop(ctx context.Context, first time.Duration, sched retrySchedule) {
	if b.testRefreshLoopStarts != nil {
		b.testRefreshLoopStarts()
	}
	every := b.refreshEveryOrDefault()
	sig := b.refreshSignals()
	timer := b.clock().NewTimer(first)
	defer timer.Stop()
	var settle *machineCredential
	for {
		if b.testRefreshLoopWaits != nil {
			b.testRefreshLoopWaits()
		}
		select {
		case <-ctx.Done():
			return
		case <-sig.reschedule:
			if settle == nil {
				sched.reset()
				timer.Reset(b.nextRefresh(every))
			}
			continue
		case settle = <-sig.refused:
			timer.Reset(0)
			continue
		case <-timer.C():
		}
		if b.testRefreshDue != nil {
			b.testRefreshDue()
		}
		var err error
		if settle != nil {
			err = b.settleRefused(ctx, settle)
			if err == nil || b.HasCredential() {
				settle = nil
			}
		} else {
			err = b.refresh(ctx)
		}
		if b.rescheduleTaken.Swap(false) {
			sched.reset()
		}
		timer.Reset(sched.after(err, func() time.Duration { return b.nextRefresh(every) }))
	}
}

type retrySchedule struct {
	retry, backoffStart, backoff time.Duration
	unknown                      bool
}

func (s *retrySchedule) next(err error) time.Duration {
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) || re.Response == nil || (oauthrefusal.Outage(re.Response.StatusCode) && re.Response.StatusCode != http.StatusTooManyRequests) {
		s.unknown = true
		return s.retry
	}
	if s.unknown {
		return s.retry
	}
	if re.Response.StatusCode == http.StatusTooManyRequests {
		return min(maxRetryAfter, max(s.retry, retryAfter(err)))
	}
	wait := s.backoff
	s.backoff = min(2*s.backoff, maxRefreshRetry)
	return wait
}

func (s *retrySchedule) reset() {
	s.backoff, s.unknown = s.backoffStart, false
}

var errNoOutcome = errors.New("no credential to refresh")

func (s *retrySchedule) after(err error, nextRefresh func() time.Duration) time.Duration {
	switch {
	case err == nil:
		s.reset()
		return nextRefresh()
	case errors.Is(err, errNoOutcome):
		return s.retry
	}
	return s.next(err)
}

func (b *Broker) redeem(ctx context.Context, cred *machineCredential) (next *MachineFile, refusal string, err error) {
	tok, err := b.oauthConfig().TokenSource(b.tokenContext(ctx, cred.key),
		&oauth2.Token{RefreshToken: cred.refreshToken, Expiry: time.Unix(1, 0)}).Token()
	if err != nil {
		err = b.URL.Error(err)
		var re *oauth2.RetrieveError
		switch {
		case errors.As(err, &re) && re.Response != nil && re.Response.StatusCode == http.StatusTooManyRequests:
			b.logger().Warn("the broker rate-limited the machine login's refresh; retrying after its Retry-After",
				"credential_id", cred.id, "retry_after", retryAfter(err), "error", err)
			return nil, "", err
		case oauthrefusal.EndsGrant(err):
			return nil, "invalid_grant", err
		}
		b.logger().Warn("the machine login's refresh did not reach the broker; retrying", "credential_id", cred.id, "error", err)
		return nil, "", err
	}
	if tok.RefreshToken == "" || tok.RefreshToken == cred.refreshToken {
		err := errors.New("the broker's token answer names no new refresh_token")
		b.logger().Error("the machine login's refresh answer cannot be kept; retrying", "credential_id", cred.id, "error", err)
		return nil, "", err
	}
	next, err = machineFileFrom(cred.key, tok)
	if err != nil {
		b.logger().Error("the machine login's refresh answer cannot be kept; retrying", "credential_id", cred.id, "error", err)
		return nil, "", err
	}
	return next, "", nil
}

func retryAfter(err error) time.Duration {
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) || re.Response == nil {
		return 0
	}
	wait, _ := serverwait.Read(re.Response.Header, time.Now())
	return wait
}

func (b *Broker) removeRefusedFile() {
	if err := RemoveMachineFile(b.MachineFile); err != nil {
		b.logger().Error("removing the refused machine login's file", "machine_file", MachineFileNamed, "error", err)
	}
}

func (b *Broker) refresh(ctx context.Context) error {
	b.credMu.Lock()
	defer b.credMu.Unlock()
	defer b.takeAttemptReschedule()
	cred := b.cred.Load()
	if cred == nil {
		return errNoOutcome
	}
	if b.unsaved == cred {
		return b.retrySave(cred)
	}
	f, refusal, err := b.redeem(ctx, cred)
	if refusal != "" {
		b.drop(cred, dropRefreshRefused, "code", refusal)
		b.removeRefusedFile()
		return nil
	}
	if err != nil {
		return err
	}
	saveErr := b.saveFile(f)
	next := f.credential()
	b.stateMu.Lock()
	swapped := b.cred.CompareAndSwap(cred, next)
	b.stateMu.Unlock()
	if swapped {
		close(cred.gone)
		go b.watchExpiry(next)
		b.logger().Info("machine login refreshed", "credential_id", f.CredentialID, "expires_at", f.ExpiresAt.Format(time.RFC3339))
	}
	if saveErr != nil {
		b.unsaveFile(next, saveErr)
	}
	return saveErr
}

func (b *Broker) settleRefused(ctx context.Context, cred *machineCredential) error {
	b.credMu.Lock()
	defer b.credMu.Unlock()
	defer b.takeAttemptReschedule()
	if b.cred.Load() != nil {
		return nil
	}
	if b.unsaved == cred {
		if err := b.retrySave(cred); err != nil {
			return err
		}
	}
	f, refusal, err := b.redeem(ctx, cred)
	switch {
	case refusal != "":
		b.logger().Error(dropRefreshRefused+"; removed the machine file", "credential_id", cred.id, "code", refusal, "machine_file", MachineFileNamed)
		b.removeRefusedFile()
		return nil
	case err != nil:
		return err
	}
	if err := b.saveFile(f); err != nil {
		installed := f.credential()
		b.installCredential(installed, &loginState{State: "issued"})
		b.unsaveFile(installed, err)
		return err
	}
	return nil
}

func (b *Broker) watchExpiry(cred *machineCredential) {
	if b.testWatchEnded != nil {
		defer b.testWatchEnded(cred)
	}
	if b.Identity == nil && !b.warnBeforeExpiry(cred) {
		return
	}
	select {
	case <-b.clock().After(b.until(cred.expiresAt)):
		b.dropOutsideRefresh(context.Background(), cred, dropExpired, "expires_at", cred.expiresAt.Format(time.RFC3339))
	case <-cred.gone:
	}
}

func (b *Broker) warnBeforeExpiry(cred *machineCredential) bool {
	lead := b.expiryWarning
	if lead == 0 {
		lead = 24 * time.Hour
	}
	select {
	case <-b.clock().After(b.until(cred.expiresAt.Add(-lead))):
	case <-cred.gone:
		return false
	}
	if b.isGone(cred) {
		return false
	}
	b.logger().Warn(expiresSoonMsg,
		"credential_id", cred.id, "expires_at", cred.expiresAt.Format(time.RFC3339), "in", b.until(cred.expiresAt).Round(time.Second))
	return true
}

func (b *Broker) isGone(cred *machineCredential) bool {
	return b.cred.Load() != cred
}

func (b *Broker) clock() clock.Clock {
	if b.Clock == nil {
		return clock.Real()
	}
	return b.Clock
}

func (b *Broker) until(at time.Time) time.Duration {
	return at.Sub(b.clock().Now())
}

func (b *Broker) dropOutsideRefresh(ctx context.Context, cred *machineCredential, why string, attrs ...any) (dropped, held bool) {
	if b.testBeforeDrop != nil {
		b.testBeforeDrop()
	}
	if b.credMu.LockContext(ctx) != nil {
		return false, b.HasCredential()
	}
	defer b.credMu.Unlock()
	return b.drop(cred, why, attrs...), b.HasCredential()
}

var expiresSoonMsg = "the launcher credential lapses soon: no refresh has moved its expiry; the machine login renews itself while the helper reaches the broker, otherwise " +
	cipherclient.Hint(cipherclient.FailureNoMachineLogin)

// enrollBody is POST /v1/enrollments's shape in the shared broker contract (the v8 "approver"
// field is gone: the broker's policy picks a request's approver, never the enrollment).
// Operator is a pointer because the field is optional and "" is not an absent operator: the
// broker reads a stated empty operator as an operator that matches no credential and refuses
// the enrolment (enroll.Service.Create, ErrOperatorMismatch), so a credential that carries
// none sends no field at all.
type enrollBody struct {
	Kind       string  `json:"kind"`
	RuntimeID  string  `json:"runtime_id"`
	Operator   *string `json:"operator,omitempty"`
	Thumbprint string  `json:"thumbprint"`
	SessionID  *string `json:"session_id"`
	PodToken   *string `json:"pod_token"`
	// Projects are the Dispatch projects the session names; omitted for none, so a broker from
	// before the field reads the body as it always did.
	Projects []string `json:"projects,omitempty"`
}

type leaseReply struct {
	EnrollmentID   string    `json:"enrollment_id"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
}

func (b *Broker) launcherProof(method, url string) (string, *machineCredential, error) {
	cred := b.cred.Load()
	if cred == nil {
		return "", nil, b.noCredential()
	}
	compact, err := proof.SignLauncher(cred.key, cred.id, method, url, time.Now())
	return compact, cred, err
}

func isLauncherInvalid(err error) bool {
	var be *BrokerError
	return errors.As(err, &be) && be.Status == http.StatusUnauthorized && be.Code == "LAUNCHER_INVALID"
}

func (b *Broker) clearOnInvalid(ctx context.Context, cred *machineCredential, err error) error {
	if !isLauncherInvalid(err) {
		return err
	}
	var be *BrokerError
	errors.As(err, &be)
	dropped, held := b.dropOutsideRefresh(ctx, cred, dropRefused, "code", be.Code)
	if dropped {
		if b.Identity != nil {
			b.Identity.Wake()
		} else {
			b.wakeRefused(cred)
		}
	}
	if !dropped && held {
		return err
	}
	return b.noCredential()
}

func (b *Broker) drop(cred *machineCredential, why string, attrs ...any) bool {
	b.stateMu.Lock()
	cleared := b.cred.CompareAndSwap(cred, nil)
	if cleared {
		if b.testClearHook != nil {
			b.testClearHook()
		}
		b.dropped = why
		if why == dropRefused {
			b.refusedCred = cred
		}
	}
	b.stateMu.Unlock()
	if !cleared {
		return false
	}
	close(cred.gone)
	b.logger().Error(why+"; cleared: "+b.dropLeaves(), append([]any{"credential_id", cred.id}, attrs...)...)
	return true
}

func (b *Broker) dropLeaves() string {
	return "no session can enroll under this machine's credential; " + cipherclient.Hint(b.noCredentialFailure())
}

func (b *Broker) logger() *slog.Logger {
	if b.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return b.Log
}

func (b *Broker) EnrollIdentity(ctx context.Context, cur identity) (string, time.Time, error) {
	var sessionID *string
	if cur.SessionID != "" {
		sessionID = &cur.SessionID
	}
	id, lease, signIn, err := b.enroll(ctx, cur.RuntimeID, cur.Thumbprint, sessionID, cur.Projects, "host")
	if err == nil {
		b.signInHolds.session(id, lease, signIn != nil)
	}
	return id, lease, err
}

func (b *Broker) EnrollSessionKey(ctx context.Context, runtimeID, thumbprint string, sessionID *string, projects []string) (string, time.Time, error) {
	id, lease, signIn, err := b.enroll(ctx, runtimeID, thumbprint, sessionID, projects, "box")
	if err != nil || signIn == nil {
		return id, lease, err
	}
	under, err := proof.Thumbprint(&signIn.Key.PublicKey)
	if err != nil {
		b.logger().Warn("the helper could not read the thumbprint of the sign-in it enrolled a box under, so it recorded no box and does not count it among what keeps that sign-in live; the broker refuses the box its renewal an hour after the sign-in's last trade",
			"enrollment_id", id, "error", err)
		return id, lease, nil
	}
	if err := b.signInHolds.box(id, under); err != nil {
		b.logger().Warn("the helper could not save the record of a box it enrolled under a person's sign-in; it keeps the sign-in live for it until the helper stops, and not after a restart",
			"enrollment_id", id, "file", SignInBoxesNamed, "error", redact.File(err))
	}
	return id, lease, nil
}

func (b *Broker) enroll(ctx context.Context, runtimeID, thumbprint string, sessionID *string, projects []string, legacyKind string) (string, time.Time, *cipherclient.Authority, error) {
	id, lease, signIn, err := b.enrollAs(ctx, "session", runtimeID, thumbprint, sessionID, projects)
	var be *BrokerError
	if errors.As(err, &be) && be.Status == http.StatusBadRequest && be.Code == "INVALID_KIND" {
		return b.enrollAs(ctx, legacyKind, runtimeID, thumbprint, sessionID, projects)
	}
	return id, lease, signIn, err
}

func (b *Broker) signingAuthority(ctx context.Context) (*cipherclient.Authority, *machineCredential, error) {
	if b.SignIns != nil {
		authority, err := b.SignIns.Current(ctx)
		if err != nil {
			return nil, nil, err
		}
		if authority != nil {
			return authority, nil, nil
		}
	}
	cred := b.cred.Load()
	if cred == nil {
		return nil, nil, b.noCredential()
	}
	return &cipherclient.Authority{Key: cred.key, CredentialID: cred.id}, cred, nil
}

func (b *Broker) enrolAuthority(ctx context.Context) (*cipherclient.Authority, *machineCredential, error) {
	authority, cred, err := b.signingAuthority(ctx)
	if err != nil || cred == nil || b.Identity != nil {
		return authority, cred, err
	}
	operator, err := b.readOperator()
	if err != nil {
		return nil, nil, err
	}
	authority.Operator = operator
	return authority, cred, nil
}

func (b *Broker) enrollAs(ctx context.Context, kind, runtimeID, thumbprint string, sessionID *string, projects []string) (string, time.Time, *cipherclient.Authority, error) {
	authority, cred, err := b.enrolAuthority(ctx)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	id, lease, err := b.enrollUnder(ctx, authority, cred, kind, runtimeID, thumbprint, sessionID, projects)
	if cred == nil && isLauncherInvalid(err) {
		b.logger().Warn("the broker refused the sign-in's launcher credential; enrolling under whatever authority this box has now",
			"operator", authority.Operator, "credential_id", authority.CredentialID)
		if err := b.SignIns.Refused(ctx, authority.CredentialID); err != nil {
			return "", time.Time{}, nil, fmt.Errorf("%s, to drop the credential the broker refused (%s): %w",
				cipherclient.SignInWaitEnded(authority.Operator, err), authority.CredentialID, err)
		}
		if authority, cred, err = b.enrolAuthority(ctx); err != nil {
			return "", time.Time{}, nil, err
		}
		id, lease, err = b.enrollUnder(ctx, authority, cred, kind, runtimeID, thumbprint, sessionID, projects)
	}
	if cred != nil {
		authority = nil
	}
	return id, lease, authority, err
}

func (b *Broker) enrollUnder(ctx context.Context, authority *cipherclient.Authority, cred *machineCredential,
	kind, runtimeID, thumbprint string, sessionID *string, projects []string,
) (string, time.Time, error) {
	url := b.URL.Raw() + "/v1/enrollments"
	compact, err := proof.SignLauncher(authority.Key, authority.CredentialID, http.MethodPost, url, time.Now())
	if err != nil {
		return "", time.Time{}, err
	}
	var operator *string
	if authority.Operator != "" {
		operator = &authority.Operator
	}
	body, err := json.Marshal(enrollBody{Kind: kind, RuntimeID: runtimeID, Operator: operator, Thumbprint: thumbprint, SessionID: sessionID, Projects: projects})
	if err != nil {
		return "", time.Time{}, err
	}
	ctx, reach := traceReach(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", time.Time{}, b.URL.Error(err)
	}
	req.Header.Set("Proof", compact)
	req.Header.Set("Content-Type", "application/json")
	var out leaseReply
	if err := b.do(req, []int{http.StatusOK, http.StatusCreated}, &out); err != nil {
		err = reach.settle(err)
		if cred != nil {
			err = b.clearOnInvalid(ctx, cred, err)
		}
		if sessionHeld(err) {
			err = &sessionHeldUnder{operator: authority.Operator, err: err}
		}
		return "", time.Time{}, err
	}
	if out.EnrollmentID == "" {
		return "", time.Time{}, reach.settle(fmt.Errorf("broker returned no enrollment_id"))
	}
	return out.EnrollmentID, out.LeaseExpiresAt, nil
}

func (b *Broker) Renew(ctx context.Context, s *Session) (time.Time, identity, error) {
	cur := s.identity()
	next, err := b.renewIdentity(ctx, cur)
	return next, cur, err
}

func (b *Broker) renewIdentity(ctx context.Context, cur identity) (time.Time, error) {
	id := cur.EnrollmentID
	url := b.URL.Raw() + "/v1/enrollments/" + id + "/renew"
	compact, err := proof.Sign(cur.Key, id, http.MethodPost, url, time.Now())
	if err != nil {
		return time.Time{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return time.Time{}, b.URL.Error(err)
	}
	req.Header.Set("Proof", compact)
	var out leaseReply
	if err := b.do(req, []int{http.StatusOK}, &out); err != nil {
		return time.Time{}, err
	}
	b.signInHolds.renewed(id, out.LeaseExpiresAt)
	return out.LeaseExpiresAt, nil
}

func (b *Broker) Revoke(ctx context.Context, enrollmentID string) error {
	err := b.revoke(ctx, enrollmentID)
	if err != nil {
		return err
	}
	if err := b.signInHolds.ended(enrollmentID); err != nil {
		b.logger().Warn("the helper could not record that a box it enrolled under a person's sign-in was unenrolled; a helper started again keeps the sign-in live for it until it is unenrolled again",
			"file", SignInBoxesNamed, "error", redact.File(err))
	}
	return nil
}

func (b *Broker) revoke(ctx context.Context, enrollmentID string) error {
	authority, cred, err := b.signingAuthority(ctx)
	if err != nil {
		return err
	}
	err = b.revokeUnder(ctx, authority, cred, enrollmentID)
	var be *BrokerError
	if cred != nil || !errors.As(err, &be) || be.Status != http.StatusForbidden {
		return err
	}
	machine := b.cred.Load()
	if machine == nil {
		return err
	}
	return b.revokeUnder(ctx, &cipherclient.Authority{Key: machine.key, CredentialID: machine.id}, machine, enrollmentID)
}

func (b *Broker) revokeUnder(ctx context.Context, authority *cipherclient.Authority, cred *machineCredential, enrollmentID string) error {
	url := b.URL.Raw() + "/v1/enrollments/" + enrollmentID
	compact, err := proof.SignLauncher(authority.Key, authority.CredentialID, http.MethodDelete, url, time.Now())
	if err != nil {
		return err
	}
	ctx, reach := traceReach(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return b.URL.Error(err)
	}
	req.Header.Set("Proof", compact)
	if err := b.do(req, []int{http.StatusNoContent, http.StatusNotFound}, nil); err != nil {
		var refused *BrokerError
		if !errors.As(err, &refused) {
			err = b.URL.Named(err, http.MethodDelete+" "+b.URL.String()+"/v1/enrollments/(the enrollment id, not printed)")
		}
		err = reach.settle(err)
		if cred == nil {
			return err
		}
		return b.clearOnInvalid(ctx, cred, err)
	}
	return nil
}

func (b *Broker) do(req *http.Request, ok []int, out any) error {
	resp, err := b.httpClient().Do(req)
	if err != nil {
		return b.URL.Error(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return b.URL.Error(err)
	}
	if !slices.Contains(ok, resp.StatusCode) {
		var e struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &BrokerError{Status: resp.StatusCode, Code: e.Code, Message: b.URL.Words(e.Error), said: &e.Error, withheld: !b.URL.Clean()}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("the broker's answer is not the JSON the helper reads: %s", b.URL.Words(err.Error()))
		}
	}
	return nil
}

type requestReach struct {
	sent      atomic.Bool
	connected atomic.Bool
}

func traceReach(ctx context.Context) (context.Context, *requestReach) {
	r := &requestReach{}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { r.connected.Store(true) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				r.sent.Store(true)
			}
		},
		GotFirstResponseByte: func() { r.sent.Store(true) },
	}), r
}

func (r *requestReach) settle(err error) error {
	if err == nil {
		return nil
	}
	var be *BrokerError
	if errors.As(err, &be) && (be.Status >= 400 && be.Status < 500 && be.Status != http.StatusRequestTimeout ||
		be.Status == http.StatusServiceUnavailable && be.Code == uncheckableCode) {
		return err
	}
	ended := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	if r.sent.Load() || (r.connected.Load() && ended) {
		return &outcomeUnknownError{err: err}
	}
	return err
}

const uncheckableCode = "MEMBER_KIND_UNCHECKABLE"

type outcomeUnknownError struct{ err error }

func (e *outcomeUnknownError) Error() string { return e.err.Error() }

func (e *outcomeUnknownError) Unwrap() error { return e.err }

func outcomeUnknown(err error) bool {
	var u *outcomeUnknownError
	return errors.As(err, &u)
}
