package going

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

const (
	goingWebReadTime     = 10 * time.Second
	goingWebRedirects    = 5
	goingGitHubRedirects = 5
	goingGitHubAPI       = "/repos/"
)

var goingRepositoryPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func (a *AgentListener) githubRead(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	owner, name, target, refusal := goingGitHubPath(request.Path, request.Query)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	if a.S.Deps.GitHub == nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentGitHubUnset, "this server holds no GitHub App")
	}
	read := make(goingSources)
	for hop := 0; ; hop++ {
		repo := refs.ExternalRepo(owner, name)
		if refusal := a.githubMapped(ctx, caller, repo); refusal != nil {
			return agentwire.CallAnswer{}, refusal
		}
		read.add(sourceRepo, repo)
		token, err := a.S.Deps.GitHub.RepositoryToken(ctx, owner, name)
		if err != nil {
			a.S.Log().Warn("dispatch: a GitHub read could not mint an installation token", "repository", repo, "error", err)
			return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentGitHubUnavailable, "GitHub did not give the server a token to read %s", repo)
		}
		body, status, header, err := a.S.Deps.GitHub.ReadOnceWithin(ctx, token, target, agentwire.CallBodyLimit)
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.As(err, &tooLarge):
			return agentwire.CallAnswer{Status: http.StatusOK, Cut: true}, nil
		case err != nil:
			a.S.Log().Warn("dispatch: a GitHub read failed", "repository", repo, "error", err)
			return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentGitHubUnavailable, "GitHub did not answer the read of %s", repo)
		case status/100 != 3 || header.Get("Location") == "":
			answer := agentwire.CallAnswer{Status: status, Body: body, ContentType: header.Get("Content-Type")}
			if lease := a.leases.of(request.Run, request.LeaseToken); lease != nil && status/100 == 2 {
				lease.sources.record(read)
				answer.Unsaved = lease.sources.wantsSaving()
			}
			return answer, nil
		case hop == goingGitHubRedirects:
			return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentGitHubUnavailable, "the read of %s stopped after %d redirects", repo, goingGitHubRedirects)
		}
		next, inAPI := a.S.Deps.GitHub.APIPath(target, header.Get("Location"))
		if !inAPI {
			return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentRepositoryUnmapped, "GitHub sent the read of %s outside its API, so the server does not follow it", repo)
		}
		path, query, _ := strings.Cut(next, "?")
		owner, name, target, refusal = goingGitHubPath(path, query)
		if refusal != nil {
			return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentRepositoryUnmapped,
				"GitHub sent the read of %s to no repository a project maps, so the server does not follow it", repo)
		}
	}
}

func (a *AgentListener) githubMapped(ctx context.Context, caller core.ResolvedCaller, repo string) *apirefusal.AgentRefusal {
	rows, err := a.S.Deps.Store.Pool.Query(ctx, `select key from projects where default_repo = $1 order by key`, repo)
	if err != nil {
		a.S.Log().Error("dispatch: read the projects of a repository", "repository", repo, "error", err)
		return GoingAgentRefusal(apicode.InternalError, "the server could not read which projects name %s", repo)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		a.S.Log().Error("dispatch: read the projects of a repository", "repository", repo, "error", err)
		return GoingAgentRefusal(apicode.InternalError, "the server could not read which projects name %s", repo)
	}
	for _, project := range projects {
		if a.serveRead(ctx, caller, "/api/v2/projects/"+url.PathEscape(project)+"/architecture-sources").Status == http.StatusOK {
			return nil
		}
	}
	return GoingAgentRefusal(apicode.AgentRepositoryUnmapped,
		"%s is the default repository of no project you can read, so the server does not read it", repo)
}

func (a *AgentListener) webSearch(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	query := strings.TrimSpace(request.Query)
	if query == "" {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a web search names what to search for")
	}
	if a.S.Deps.WebSearch == nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentSearchUnavailable, "this server has no web search")
	}
	var spent int
	if websearch.CallsModel(a.S.Deps.WebSearch) {
		var err error
		spent, err = goingrun.ReserveCall(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken)
		switch {
		case errors.Is(err, goingrun.ErrCallBudget):
			return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallBudget, "%s", goingrun.ErrCallBudget.Error())
		case err != nil:
			return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	found, err := a.S.Deps.WebSearch.Search(ctx, query)
	switch {
	case errors.Is(err, websearch.ErrUnavailable):
		a.S.Log().Warn("dispatch: the web search is unavailable", "error", err)
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentSearchUnavailable, "this server has no web search")
	case err != nil:
		a.S.Log().Warn("dispatch: a web search failed", "error", err)
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentSearchFailed, "the search did not answer")
	}
	body, err := json.Marshal(struct {
		Results []websearch.Result `json:"results"`
	}{Results: found})
	if err != nil {
		a.S.Log().Error("dispatch: encode a web search's answer", "error", err)
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.InternalError, "the server could not encode the search's answer")
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json", CallsUsed: spent}, nil
}

func goingGitHubPath(path, query string) (string, string, string, *apirefusal.AgentRefusal) {
	path, query = strings.TrimSpace(path), strings.TrimSpace(query)
	parsed, err := url.Parse(path)
	if path == "" || err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Opaque != "" {
		return "", "", "", GoingAgentRefusal(apicode.AgentBadRequest, "%q is no path of the GitHub API", path)
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", "", "", GoingAgentRefusal(apicode.AgentBadRequest,
			"a GitHub read names its query beside its path, and %q carries one of its own", path)
	}
	segments := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if !strings.HasPrefix(parsed.Path, goingGitHubAPI) || len(segments) < 3 ||
		!goingRepositoryPart.MatchString(segments[1]) || !goingRepositoryPart.MatchString(segments[2]) {
		return "", "", "", GoingAgentRefusal(apicode.AgentCallRefused,
			"a GitHub read reads one repository, under /repos/{owner}/{repo}, and %q is no such path", path)
	}
	for _, segment := range segments {
		if segment == ".." || segment == "." {
			return "", "", "", GoingAgentRefusal(apicode.AgentBadRequest, "%q leaves its repository", path)
		}
	}
	target := parsed.EscapedPath()
	if query != "" {
		values, err := url.ParseQuery(strings.TrimPrefix(query, "?"))
		if err != nil {
			return "", "", "", GoingAgentRefusal(apicode.AgentBadRequest, "%q is no query of a GitHub read", query)
		}
		if encoded := values.Encode(); encoded != "" {
			target += "?" + encoded
		}
	}
	return segments[1], segments[2], target, nil
}

func (a *AgentListener) webRead(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	address := strings.TrimSpace(request.URL)
	if address == "" {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a web read names its address")
	}
	reader := a.Web
	reader.log = a.S.Log()
	return reader.read(ctx, address)
}

type goingWebAdmit func(netip.Addr) bool

type GoingWebReader struct {
	admit goingWebAdmit
	limit time.Duration
	log   *slog.Logger
}

type goingAddressRefused struct {
	address string
}

func (e goingAddressRefused) Error() string {
	return e.address + " is no public address"
}

func (w GoingWebReader) logger() *slog.Logger {
	if w.log == nil {
		return slog.Default()
	}
	return w.log
}

func (w GoingWebReader) read(ctx context.Context, address string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "%q is no http or https address", address)
	}
	ctx, cancel := context.WithTimeout(ctx, w.limit)
	defer cancel()
	dialer := &net.Dialer{Control: func(_, hostPort string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(hostPort)
		if err != nil {
			return goingAddressRefused{address: hostPort}
		}
		resolved, err := netip.ParseAddr(host)
		if err != nil || !w.admit(resolved.Unmap()) {
			return goingAddressRefused{address: host}
		}
		return nil
	}}
	transport := &http.Transport{Proxy: nil, DialContext: dialer.DialContext, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) > goingWebRedirects {
			return errors.New("the read stopped after too many redirects")
		}
		return nil
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		w.logger().Warn("dispatch: a web read's request could not be built", "host", parsed.Host)
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "%q is no address the server can read", address)
	}
	response, err := client.Do(request)
	var refused goingAddressRefused
	switch {
	case errors.As(err, &refused):
		w.logger().Warn("dispatch: a web read reached an address that is not public", "host", parsed.Host, "reached", refused.address)
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentAddressRefused,
			"the read of %s reached a loopback, private, link-local or metadata address, so it was not read", address)
	case err != nil && ctx.Err() != nil:
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentWebFailed, "%s did not answer within %s", address, w.limit)
	case err != nil:
		w.logger().Warn("dispatch: a web read failed", "host", parsed.Host)
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentWebFailed, "%s did not answer the read", address)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, agentwire.CallBodyLimit+1))
	answer := agentwire.CallAnswer{Status: response.StatusCode, Body: body, ContentType: response.Header.Get("Content-Type")}
	switch {
	case len(body) > agentwire.CallBodyLimit:
		answer.Body, answer.Cut = body[:agentwire.CallBodyLimit], true
	case err != nil && ctx.Err() != nil:
		answer.Cut = true
	case err != nil:
		w.logger().Warn("dispatch: a web read's body failed", "host", parsed.Host)
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentWebFailed, "%s stopped sending its page", address)
	}
	return answer, nil
}

var goingNonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

func NewGoingWebReader() GoingWebReader {
	return GoingWebReader{admit: goingPublicAddress, limit: goingWebReadTime}
}

func goingPublicAddress(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsValid() || !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLoopback() ||
		address.IsLinkLocalUnicast() || address.IsMulticast() || address.IsUnspecified() {
		return false
	}
	for _, prefix := range goingNonPublicPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}
