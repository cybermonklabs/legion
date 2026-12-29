package api

// going_agent_reads.go is the agent's reads outside Dispatch, which the server makes for it,
// since the agent holds no secret and reads nothing but its socket: a GitHub read, one GET under
// /repos/{owner}/{repo} of a repository that is the default repository of a project the run's
// person can read, through the server's GitHub App; and a web read, of any address that resolves
// to a public address, checked on every connection the read makes - after the DNS answer and on
// each redirect - through its dialer's Control hook, so a name that resolves to a public address
// once and a private one the next time cannot pass. A read stops at agentwire.CallBodyLimit or
// goingWebReadTime and says it was cut.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

const (
	// goingWebReadTime bounds a web read, its connection, its redirects and its body together.
	goingWebReadTime = 10 * time.Second
	// goingWebRedirects is how many redirects a web read follows.
	goingWebRedirects = 5
)

// goingRepositoryPart is an owner or a repository name as GitHub spells one.
var goingRepositoryPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// goingGitHubAPI is the start of every path a GitHub read reads.
const goingGitHubAPI = "/repos/"

// githubRead reads GitHub through the server's GitHub App: one GET of the path the read names,
// which must be under /repos/{owner}/{repo} of a repository that is the default repository of a
// project (projects.default_repo), and one such project one the run's person can read, as the
// route table answers the person's own read of the project's architecture sources, a small read
// any credential of the project may make, which the project scope check judges. Dispatch finds no
// project from a repository in any other way. The read carries the query it names beside its
// path, with an installation token of the App, its body cut at agentwire.CallBodyLimit.
func (a *AgentListener) githubRead(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	owner, name, target, refusal := goingGitHubPath(request.Path, request.Query)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	repo := refs.ExternalRepo(owner, name)
	rows, err := a.s.deps.Store.Pool.Query(ctx, `select key from projects where default_repo = $1 order by key`, repo)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentFailed(agentwire.CallCall, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentFailed(agentwire.CallCall, err)
	}
	readable := false
	for _, project := range projects {
		answer := a.serveRead(ctx, caller, "/api/v2/projects/"+url.PathEscape(project)+"/architecture-sources")
		if answer.Status == http.StatusOK {
			readable = true
			break
		}
	}
	if !readable {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeRepositoryUnmapped,
			"%s is the default repository of no project you can read, so the server does not read it", repo)
	}
	if a.s.deps.GitHub == nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeGitHubUnavailable, "this server holds no GitHub App")
	}
	token, err := a.s.deps.GitHub.RepositoryToken(ctx, owner, name)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeGitHubUnavailable, "an installation token for %s: %v", repo, err)
	}
	body, status, header, err := a.s.deps.GitHub.ReadWithin(ctx, token, target, agentwire.CallBodyLimit)
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return agentwire.CallAnswer{Status: http.StatusOK, Cut: true}, nil
	case err != nil:
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeGitHubUnavailable, "read %s: %v", repo, err)
	}
	return agentwire.CallAnswer{Status: status, Body: body, ContentType: header.Get("Content-Type")}, nil
}

// webSearch searches the web for a run, through the provider the operator configured. A server
// configured with none, and one whose provider says its service serves no search, says it has no
// web search; the run keeps working without one.
func (a *AgentListener) webSearch(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	query := strings.TrimSpace(request.Query)
	if query == "" {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a web search names what to search for")
	}
	if a.s.deps.WebSearch == nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeSearchUnavailable, "this server has no web search")
	}
	found, err := a.s.deps.WebSearch.Search(ctx, query)
	switch {
	case errors.Is(err, websearch.ErrUnavailable):
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeSearchUnavailable, "this server has no web search")
	case err != nil:
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeSearchFailed, "the search did not answer")
	}
	body, err := json.Marshal(struct {
		Results []websearch.Result `json:"results"`
	}{Results: found})
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentFailed(agentwire.CallCall, err)
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
}

// goingGitHubPath is a GitHub read's target: the whole API path it reads, which must be a path
// under /repos/{owner}/{repo} with no segment that leaves the repository and no query or fragment
// of its own, and the query the read carries beside it, which the read appends. The owner and the
// name it names are the repository the project check and the installation token are read for.
func goingGitHubPath(path, query string) (string, string, string, *agentwire.Error) {
	path, query = strings.TrimSpace(path), strings.TrimSpace(query)
	parsed, err := url.Parse(path)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Opaque != "" {
		return "", "", "", goingAgentRefusal(agentwire.CodeBadRequest, "%q is no path of the GitHub API", path)
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", "", "", goingAgentRefusal(agentwire.CodeBadRequest,
			"a GitHub read names its query beside its path, and %q carries one of its own", path)
	}
	segments := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if !strings.HasPrefix(parsed.Path, goingGitHubAPI) || len(segments) < 3 ||
		!goingRepositoryPart.MatchString(segments[1]) || !goingRepositoryPart.MatchString(segments[2]) {
		return "", "", "", goingAgentRefusal(agentwire.CodeCallRefused,
			"a GitHub read reads one repository, under /repos/{owner}/{repo}, and %q is no such path", path)
	}
	for _, segment := range segments {
		if segment == ".." || segment == "." {
			return "", "", "", goingAgentRefusal(agentwire.CodeBadRequest, "%q leaves its repository", path)
		}
	}
	target := parsed.EscapedPath()
	if query != "" {
		values, err := url.ParseQuery(strings.TrimPrefix(query, "?"))
		if err != nil {
			return "", "", "", goingAgentRefusal(agentwire.CodeBadRequest, "%q is no query of a GitHub read", query)
		}
		if encoded := values.Encode(); encoded != "" {
			target += "?" + encoded
		}
	}
	return segments[1], segments[2], target, nil
}

// webRead reads a web address for a run through the listener's goingWebReader, which admits a
// public address alone.
func (a *AgentListener) webRead(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	address := strings.TrimSpace(request.URL)
	if address == "" {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a web read names its address")
	}
	return a.web.read(ctx, address)
}

// goingWebAdmit says whether a web read may connect to an address: goingPublicAddress, which a
// test widens to admit its own server.
type goingWebAdmit func(netip.Addr) bool

// goingWebReader reads the web for a run's call: each connection it makes is admitted by admit,
// and the whole read is bounded by limit.
type goingWebReader struct {
	admit goingWebAdmit
	limit time.Duration
}

// goingAddressRefused is a connection a web read's dialer refused: its address is not admitted.
type goingAddressRefused struct {
	address string
}

func (e goingAddressRefused) Error() string {
	return e.address + " is no public address"
}

// read is GET of address, on a client of its own that uses no proxy, follows at most
// goingWebRedirects redirects, and connects only where admit admits the address the dialer is
// about to connect to, which it checks after the name's DNS answer and on every redirect's
// connection. Its body is kept up to agentwire.CallBodyLimit, and a body that goes on past that,
// or past the read's limit, is answered as far as it was read and marked cut.
func (w goingWebReader) read(ctx context.Context, address string) (agentwire.CallAnswer, *agentwire.Error) {
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "%q is no http or https address", address)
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
			return fmt.Errorf("the read stopped after %d redirects", goingWebRedirects)
		}
		return nil
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "%q is no address the server can read: %v", address, err)
	}
	response, err := client.Do(request)
	var refused goingAddressRefused
	switch {
	case errors.As(err, &refused):
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeAddressRefused,
			"the read of %s reached %s, which is a loopback, private, link-local or metadata address, so it was not read", address, refused.address)
	case err != nil && ctx.Err() != nil:
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeWebFailed, "%s did not answer within %s", address, w.limit)
	case err != nil:
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeWebFailed, "read %s: %v", address, err)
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
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeWebFailed, "read the body of %s: %v", address, err)
	}
	return answer, nil
}

// goingNonPublicPrefixes are the address blocks no web read reaches beside those netip names
// (loopback, private, link-local, multicast, unspecified): this network, the shared address space
// of carrier-grade NAT, the IETF's protocol assignments, the documentation blocks, benchmarking,
// the reserved block with the broadcast address, the discard-only block, and the IPv6 blocks that
// carry an IPv4 address inside them (NAT64, 6to4, Teredo), which could carry a private one.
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

// goingPublicAddress reports whether a web read may connect to address: a global unicast
// address that is none of loopback, private (the cloud's IPv6 metadata address among them),
// link-local (the cloud's metadata address 169.254.169.254 among them), multicast or unspecified,
// and in no block of goingNonPublicPrefixes. An IPv4 address written as IPv6 is judged as IPv4.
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
