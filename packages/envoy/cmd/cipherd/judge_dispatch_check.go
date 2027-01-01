package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/judge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const judgeDispatchCheckCommand = "judge-dispatch-check"

type judgeDispatchClient struct {
	reader *judge.Dispatch
	timers clock.Clock
}

func judgeDispatch(settings config.JudgeDispatchSettings, brokerURL string, exchange http.RoundTripper, timers clock.Clock) (*judgeDispatchClient, error) {
	client := &judgeDispatchClient{timers: timers}
	if settings.JudgeDispatchURL == "" {
		return client, nil
	}
	if exchange == nil {
		return nil, errors.New("the judge's Dispatch reader requires a local broker exchange transport")
	}
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	trade, err := cipherclient.NewWithTimeouts(cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: key,
		Subject: cipherclient.NewProjectedToken(settings.JudgeDispatchExchangeTokenFile),
		Session: oauthwire.DispatchJudge, NoLauncherCredential: true,
		HTTP: judgeHTTP(exchange, client.timers),
	}, client.timers)
	if err != nil {
		return nil, err
	}
	client.reader = &judge.Dispatch{BaseURL: settings.JudgeDispatchURL, Commit: buildRelease(),
		HTTP: judgeHTTP(cipherclient.NewTokenTransport(trade, nil), client.timers)}
	return client, nil
}

func judgeHTTP(base http.RoundTripper, timers clock.Clock) *http.Client {
	if timers == nil {
		return &http.Client{Transport: base, Timeout: judgeDispatchTimeout, CheckRedirect: noJudgeRedirect}
	}
	return &http.Client{Transport: oidc.NewArmedTransport(base, timers.WithTimeout, judgeDispatchTimeout), CheckRedirect: noJudgeRedirect}
}

func judgeCheckTimers(getenv func(string) string, allowed bool) (clock.Clock, error) {
	deadline, err := config.LoadTestGiveUp(getenv)
	if err != nil {
		return nil, err
	}
	if deadline.IsZero() {
		return nil, nil
	}
	store, err := config.DeclaredStore(getenv)
	if err != nil {
		return nil, err
	}
	settings := []testSetting{{"BROKER_TEST_GIVE_UP", true}}
	if err := refuseDevelopmentTestSettings(store, settings); err != nil {
		return nil, err
	}
	if err := refuseOrdinaryTestSettings(allowed, settings); err != nil {
		return nil, err
	}
	_, timers := testGiveUp(deadline)
	return timers, nil
}

func noJudgeRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type localJudgeExchange struct{ handler http.Handler }

// The server trades through the same token endpoint without sending a projected token over the network.
func (e localJudgeExchange) RoundTrip(r *http.Request) (_ *http.Response, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("the broker's local judge exchange stopped unexpectedly")
		}
	}()
	if r.Body != nil {
		defer r.Body.Close()
	}
	response := httptest.NewRecorder()
	e.handler.ServeHTTP(response, r)
	return response.Result(), nil
}

type judgeLoopbackExchange struct {
	address   string
	transport http.Transport
}

// The CLI is a separate process. Keep the canonical URL for signing the proof, then deliver the
// signed request to the running broker on loopback. The broker verifies the canonical URL.
func (e *judgeLoopbackExchange) RoundTrip(r *http.Request) (*http.Response, error) {
	local := r.Clone(r.Context())
	local.URL.Scheme, local.URL.Host, local.URL.User = "http", e.address, nil
	return e.transport.RoundTrip(local)
}

func judgeExchangeLoopback(bind string) (*judgeLoopbackExchange, error) {
	if bind == "" {
		bind = "127.0.0.1:13380"
	}
	host, port, err := net.SplitHostPort(bind)
	if err != nil || port == "" || port == "0" {
		return nil, errors.New("BROKER_LISTEN_ADDR must name the running broker's port")
	}
	switch host {
	case "", "0.0.0.0", "localhost":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, errors.New("BROKER_LISTEN_ADDR must accept loopback connections for this command")
	}
	return &judgeLoopbackExchange{address: net.JoinHostPort(host, port)}, nil
}

func runJudgeDispatchCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(judgeDispatchCheckCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	issue := flags.String("issue", "", "public issue key with a spec document")
	ask := flags.String("ask", "", "UUID of an answered ask on that issue")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || !config.ValidJudgeDispatchCheckIDs(*issue, *ask) {
		fmt.Fprintln(stderr, "usage: envoy-broker judge-dispatch-check --issue KEY --ask UUID")
		return 2
	}
	settings, err := config.LoadJudgeDispatch(os.Getenv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if settings.JudgeDispatchURL == "" {
		fmt.Fprintln(stderr, "set BROKER_JUDGE_DISPATCH_URL and BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE")
		return 2
	}
	public := strings.TrimSpace(os.Getenv("BROKER_PUBLIC_URL"))
	if address, err := url.Parse(public); err != nil || address.Host == "" || (address.Scheme != "http" && address.Scheme != "https") || address.User != nil {
		fmt.Fprintln(stderr, "BROKER_PUBLIC_URL must name the running broker's canonical HTTP origin")
		return 2
	}
	local, err := judgeExchangeLoopback(os.Getenv("BROKER_LISTEN_ADDR"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defer local.transport.CloseIdleConnections()
	timers, err := judgeCheckTimers(os.Getenv, testTimeUnitAllowed)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	dispatch, err := judgeDispatch(settings, public, local, timers)
	if err == nil {
		err = checkJudgeDispatch(ctx, dispatch.reader, *issue, *ask, stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func checkJudgeDispatch(ctx context.Context, dispatch *judge.Dispatch, issue, ask string, out io.Writer) error {
	return judgeCheckReads(ctx, dispatch, issue, ask, func(resource string, status int) {
		fmt.Fprintf(out, "judge-dispatch-check: credential=judge resource=%s status=%d\n", resource, status)
	})
}

type judgeCheckReporter struct {
	base   http.RoundTripper
	reads  map[string]string
	report func(resource string, status int)
}

func (t judgeCheckReporter) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(r)
	status := 0
	if response != nil {
		status = response.StatusCode
	}
	t.report(t.reads[r.URL.String()], status)
	return response, err
}

func judgeCheckReads(ctx context.Context, dispatch *judge.Dispatch, issue, ask string, report func(string, int)) error {
	if dispatch == nil || dispatch.HTTP == nil {
		return errors.New("the judge's Dispatch read is not configured")
	}
	reader := *dispatch
	client := *dispatch.HTTP
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	origin := strings.TrimSuffix(dispatch.BaseURL, "/")
	client.Transport = judgeCheckReporter{base: base, report: report, reads: map[string]string{
		origin + judge.IssuePath(issue): "issue", origin + judge.SpecPath(issue): "spec", origin + judge.AskPath(ask): "ask",
	}}
	reader.HTTP = &client
	i, issueErr := reader.Issue(ctx, issue)
	a, askErr := reader.Ask(ctx, ask)
	switch {
	case issueErr != nil:
		return fmt.Errorf("the issue or spec read failed: %w", issueErr)
	case i.Key != issue || i.Title == "" || i.Status == "":
		return errors.New("Dispatch did not return the expected issue")
	case !i.HasSpec:
		return errors.New("the issue has no spec")
	case askErr != nil:
		return fmt.Errorf("the ask read failed: %w", askErr)
	case a.ID != ask || a.IssueKey != issue || a.State != "answered" || a.AnsweredBy == "" || strings.TrimSpace(a.Question) == "":
		return errors.New("Dispatch did not return an answered ask on the expected issue")
	}
	return nil
}

// A read failure is reported after the broker starts; it does not stop the broker.
func checkJudgeDispatchAtStart(ctx context.Context, dispatch *judgeDispatchClient, check config.JudgeDispatchCheck, accessURL, accessTokenFile string) {
	defer func() {
		if recover() != nil {
			slog.Error("judge-dispatch-check: startup check stopped unexpectedly")
		}
	}()
	issue, ask := check.Issue, check.Ask
	var cancel context.CancelFunc
	if dispatch.timers == nil {
		ctx, cancel = context.WithTimeout(ctx, 8*judgeDispatchTimeout)
	} else {
		ctx, cancel = dispatch.timers.WithTimeout(ctx, 8*judgeDispatchTimeout)
	}
	defer cancel()
	if err := judgeCheckReads(ctx, dispatch.reader, issue, ask, func(resource string, status int) {
		slog.Info(judgeDispatchCheckCommand, "credential", "judge", "resource", resource, "status", status)
	}); err != nil {
		slog.Warn(judgeDispatchCheckCommand, "error", err)
	}
	account := ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", accessTokenFile)
	if err := checkJudgeAccessAccount(ctx, accessURL, issue, ask, account, dispatch.timers); err != nil {
		slog.Warn(judgeDispatchCheckCommand, "error", err)
	}
}

func checkJudgeAccessAccount(ctx context.Context, base, issue, ask string, account ciphertoken.Account, timers clock.Clock) error {
	token, err := account.Read()
	if err != nil {
		return errors.New("could not read the access-account credential")
	}
	project, _, _ := strings.Cut(issue, "-")
	client := judgeHTTP(nil, timers)
	var mismatch bool
	for _, row := range []struct {
		name, path string
		want       int
	}{
		{"issue", judge.IssuePath(issue), http.StatusUnauthorized},
		{"spec", judge.SpecPath(issue), http.StatusUnauthorized},
		{"ask", judge.AskPath(ask), http.StatusUnauthorized},
		{"membership", projectaccess.MembershipPath(project), http.StatusOK},
	} {
		status, unauthorized := judgeAccessAccountStatus(ctx, client, base+row.path, token)
		slog.Info(judgeDispatchCheckCommand, "credential", "access-account", "resource", row.name, "status", status)
		mismatch = mismatch || status != row.want || (row.want == http.StatusUnauthorized && !unauthorized)
	}
	if mismatch {
		return errors.New("the access-account control did not return 401 UNAUTHORIZED on the three reads and 200 on membership")
	}
	return nil
}

func judgeAccessAccountStatus(ctx context.Context, client *http.Client, endpoint, token string) (int, bool) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, false
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(request)
	if err != nil {
		return 0, false
	}
	defer response.Body.Close()
	var body struct {
		Code string `json:"code"`
	}
	if response.StatusCode == http.StatusUnauthorized {
		_ = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&body)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return response.StatusCode, body.Code == "UNAUTHORIZED"
}
