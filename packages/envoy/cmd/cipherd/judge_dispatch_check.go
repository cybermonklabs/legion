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

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const judgeDispatchCheckCommand = "judge-dispatch-check"

func judgeDispatch(settings config.JudgeDispatchSettings, brokerURL string, exchange http.RoundTripper) (*judge.Dispatch, error) {
	if settings.JudgeDispatchURL == "" {
		return nil, nil
	}
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	trade, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: key,
		Subject: cipherclient.NewProjectedToken(settings.JudgeDispatchExchangeTokenFile),
		Session: oauthwire.DispatchJudge, NoLauncherCredential: true,
		HTTP: &http.Client{Transport: exchange, Timeout: judgeDispatchTimeout, CheckRedirect: noJudgeRedirect},
	})
	if err != nil {
		return nil, err
	}
	return &judge.Dispatch{BaseURL: settings.JudgeDispatchURL, Commit: buildRelease(), HTTP: &http.Client{
		Transport: cipherclient.NewTokenTransport(trade, nil), Timeout: judgeDispatchTimeout, CheckRedirect: noJudgeRedirect,
	}}, nil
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

func validJudgeCheckIDs(issue, ask string) bool {
	if issue == "" || record.IssueKeyInReason(issue) != issue {
		return false
	}
	id, err := uuid.Parse(ask)
	return err == nil && id != uuid.Nil && id.String() == ask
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
	if flags.NArg() != 0 || !validJudgeCheckIDs(*issue, *ask) {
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
	dispatch, err := judgeDispatch(settings, public, local)
	if err == nil {
		err = checkJudgeDispatch(ctx, dispatch, *issue, *ask, stdout)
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
	report func(resource string, status int)
}

func (t judgeCheckReporter) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(r)
	status := 0
	if response != nil {
		status = response.StatusCode
	}
	resource := "issue"
	switch {
	case strings.HasSuffix(r.URL.Path, "/artifacts/spec/text"):
		resource = "spec"
	case strings.HasPrefix(r.URL.Path, "/api/v1/asks/"):
		resource = "ask"
	}
	t.report(resource, status)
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
	client.Transport = judgeCheckReporter{base: base, report: report}
	reader.HTTP = &client
	i, issueErr := reader.Issue(ctx, issue)
	a, askErr := reader.Ask(ctx, ask)
	switch {
	case issueErr != nil:
		return errors.New("the issue or spec read failed")
	case i.Key != issue || i.Title == "" || i.Status == "":
		return errors.New("Dispatch did not return the expected issue")
	case !i.HasSpec:
		return errors.New("the issue has no spec")
	case askErr != nil:
		return errors.New("the ask read failed")
	case a.ID != ask || a.IssueKey != issue || a.State != "answered" || a.AnsweredBy == "" || strings.TrimSpace(a.Question) == "":
		return errors.New("Dispatch did not return an answered ask on the expected issue")
	}
	return nil
}

// Disabled unless an operator names a public issue and an answered ask. This check never gates startup.
func checkJudgeDispatchAtStart(ctx context.Context, dispatch *judge.Dispatch, input, accessURL, accessTokenFile string) {
	defer func() {
		if recover() != nil {
			slog.Error("judge-dispatch-check: startup check stopped unexpectedly")
		}
	}()
	issue, ask, ok := strings.Cut(input, ",")
	if !ok || !validJudgeCheckIDs(issue, ask) {
		slog.Warn("judge-dispatch-check: expected a public issue key and an answered ask UUID")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 8*judgeDispatchTimeout)
	defer cancel()
	if err := judgeCheckReads(ctx, dispatch, issue, ask, func(resource string, status int) {
		slog.Info(judgeDispatchCheckCommand, "credential", "judge", "resource", resource, "status", status)
	}); err != nil {
		slog.Warn(judgeDispatchCheckCommand, "error", err)
	}
	if dispatch == nil || accessURL == "" || accessTokenFile == "" {
		slog.Warn("judge-dispatch-check: access-account control is not configured")
		return
	}
	account := ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", accessTokenFile)
	if err := checkJudgeAccessAccount(ctx, accessURL, issue, ask, account); err != nil {
		slog.Warn(judgeDispatchCheckCommand, "error", err)
	}
}

func checkJudgeAccessAccount(ctx context.Context, base, issue, ask string, account ciphertoken.Account) error {
	token, err := account.Read()
	if err != nil {
		return errors.New("could not read the access-account credential")
	}
	project, _, _ := strings.Cut(issue, "-")
	client := &http.Client{Timeout: judgeDispatchTimeout, CheckRedirect: noJudgeRedirect}
	var mismatch bool
	for _, row := range []struct {
		name, path string
		want       int
	}{
		{"issue", "/api/v1/issues/" + issue, http.StatusUnauthorized},
		{"spec", "/api/v1/issues/" + issue + "/artifacts/spec/text", http.StatusUnauthorized},
		{"ask", "/api/v1/asks/" + ask, http.StatusUnauthorized},
		{"membership", "/api/v1/projects/" + project + "/membership", http.StatusOK},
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
