package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func httpRowsByExpr(rows []row) map[string][]row {
	got := map[string][]row{}
	for _, r := range rows {
		got[r.From[0].Expr] = append(got[r.From[0].Expr], r)
	}
	return got
}

func httpOpenReason(r row) string {
	to, _ := r.To.(openEnd)
	return to.Reason
}

func httpWiredRow(w *world, name, expr string) bool {
	return slices.ContainsFunc(w.httpCallRows(w.routes()), func(r row) bool {
		return len(r.Via) == 1 && r.Via[0].Name == name && len(r.From) == 1 && r.From[0].Expr == expr
	})
}

// The Airlock's bound forward: the forwarding code compares the bound host with Slack's two hosts
// and GitHub's API host, but the proxy's Rewrite sends the request to a host the serving function
// is given at run time. One row, held open with that reason; the compared hosts are checks in the
// how, not the target.
func TestHTTPForwardGoesToTheRewriteTargetNotTheComparedHosts(t *testing.T) {
	w := fixture(t, "", `
import ("net/http"; "net/http/httputil"; "net/url"; "strings")
const slackAPIHost = "slack.com"
const slackFileHost = "files.slack.com"
type Options struct{ APIHost string }
type Server struct{ apiHost string; upstream *http.Transport }
func New(o Options) *Server {
	s := &Server{upstream: &http.Transport{}}
	s.apiHost = o.APIHost
	if s.apiHost == "" {
		s.apiHost = "api.github.com"
	}
	return s
}
func slackOnly(r *http.Request, host string) string {
	switch {
	case strings.EqualFold(host, slackFileHost):
		return ""
	case !strings.EqualFold(host, slackAPIHost):
		return "not slack"
	}
	return ""
}
func (s *Server) serve(w http.ResponseWriter, r *http.Request, host, upstreamHost string, slack bool) {
	if host == s.apiHost {
		r.Header.Set("X-Api", "1")
	}
	if slack {
		if why := slackOnly(r, host); why != "" {
			http.Error(w, why, http.StatusForbidden)
			return
		}
	}
	proxy := &httputil.ReverseProxy{Transport: s.upstream, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL = &url.URL{Scheme: "https", Host: upstreamHost, Path: r.URL.Path}
	}}
	proxy.ServeHTTP(w, r)
}
`)
	rows := httpRowsByExpr(w.httpForwardRows())["proxy.ServeHTTP(w, r)"]
	if len(rows) != 1 {
		t.Fatalf("one forward row: %+v", rows)
	}
	r := rows[0]
	v := onlyVia(t, r)
	to, ok := r.To.(openEnd)
	if !ok || !strings.Contains(to.Reason, "the proxy's target host is set at run time: the Rewrite at fixture.go:35 sets the URL at fixture.go:36 to one whose host is upstreamHost, a variable of (*Server).serve set at run time") {
		t.Errorf("the forward is held open with the Rewrite's run-time host: %+v", r)
	}
	if v.Medium != "http" || v.Name != "" || v.Open == "" || v.Role != "call" || !v.Waits ||
		!strings.Contains(v.How, "before it forwards, the code checks the request's host against") ||
		!strings.Contains(v.How, `"slack.com" (slackAPIHost) at fixture.go:20 in slackOnly`) {
		t.Errorf("the via names no route and keeps the compared hosts as checks: %+v", v)
	}
	if !httpWiredRow(w, "", "proxy.ServeHTTP(w, r)") {
		t.Error("the http rows leave out the forward rows")
	}
}

// The Airlock's bound forward, as the code writes it: the Rewrite's host is the connection's
// target, which every store makes net.JoinHostPort of the connection's host (the store goes through
// bound's parameters), and the code compares that host, of the same connection, with GitHub's and
// Slack's hosts through isGitHub and slackOnly, on paths that go on to the forward. Each such host
// is a row to its service, name left open, beside the open row that keeps every other host. A host
// whose equal branch never reaches the forward makes no row: gitea.com, refused in serve (a host a
// field holds); bitbucket.org and sourcehut.org (a host a field holds), refused by the answer of a
// function serve calls; gitlab.com, compared only in a deferred log closure. When the stored target is not JoinHostPort of the host
// (r.URL.Host+target[:0]), nothing ties the target to the compared hosts: the open row alone.
func TestHTTPForwardToTheComparedHostOfTheBoundConnection(t *testing.T) {
	src := `
import ("net"; "net/http"; "net/http/httputil"; "net/url"; "strconv"; "strings")
const apiHost = "api.github.com"
const gitHost = "github.com"
const slackHost = "slack.com"
type connInfo struct{ target, host string }
type dest struct{ URL *url.URL }
type Server struct{ conns map[string]connInfo; dests map[string]*dest; blocked, held string; leaf func() string }
func New() *Server { return &Server{conns: map[string]connInfo{}, dests: map[string]*dest{}, blocked: "gitea.com", held: "sourcehut.org"} }
func (s *Server) connect(r *http.Request, port int) {
	host := strings.ToLower(r.Host)
	target := net.JoinHostPort(host, strconv.Itoa(port))
	s.bound(%s, host)
}
func (s *Server) bound(target, host string) { s.leaf = func() string { return target[:0] + host }; s.conns[host] = connInfo{target: target, host: host} }
func isGitHub(host string) bool { return host == apiHost || host == gitHost }
func slackOnly(host string) string {
	if !strings.EqualFold(host, slackHost) {
		return "not slack"
	}
	return ""
}
func refuseHost(host string) string {
	if host == "bitbucket.org" {
		return "refused"
	}
	return ""
}
func (s *Server) refuseHeld(host string) string {
	if host == s.held {
		return "refused"
	}
	return ""
}
func (s *Server) serve(w http.ResponseWriter, r *http.Request, slack, strict bool) {
	info := s.conns[r.Host]
	logged := func() {
		if info.host == gitHost || info.host == "gitlab.com" {
			println("logged")
		}
	}
	defer logged()
	if info.host == s.blocked {
		http.Error(w, "blocked", http.StatusForbidden)
		return
	}
	upstreamHost := info.target
	if d := s.dests[info.host]; d != nil {
		upstreamHost = d.URL.Host
	}
	if isGitHub(info.host) {
		r.Header.Set("X-GitHub", "1")
	}
	if slack {
		if why := slackOnly(info.host); why != "" {
			http.Error(w, why, http.StatusForbidden)
			return
		}
	}
	if strict {
		if why := refuseHost(info.host); why != "" {
			http.Error(w, why, http.StatusForbidden)
			return
		}
		if why := s.refuseHeld(info.host); why != "" {
			http.Error(w, why, http.StatusForbidden)
			return
		}
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL = &url.URL{Scheme: "https", Host: upstreamHost, Path: r.URL.Path}
	}}
	proxy.ServeHTTP(w, r)
}
`
	w := fixture(t, "", fmt.Sprintf(src, "target"))
	rows := httpRowsByExpr(w.httpForwardRows())["proxy.ServeHTTP(w, r)"]
	byName := map[string]row{}
	for _, r := range rows {
		switch to := r.To.(type) {
		case openEnd:
			if len(r.Via) == 1 && r.Via[0].Medium == "github" {
				byName[r.Via[0].Store] = r
			} else if strings.Contains(to.Reason, "the proxy's target host is set at run time") {
				byName["open"] = r
			}
		case httpThingEnd:
			byName[to.Thing] = r
		}
	}
	if len(rows) != 4 || len(byName) != 4 {
		t.Fatalf("the open row and one row per compared host that reaches the forward (api.github.com, github.com, slack.com): %+v", rows)
	}
	for _, checked := range []string{`"bitbucket.org"`, `"sourcehut.org"`, `"gitlab.com"`} {
		if !strings.Contains(byName["open"].Via[0].How, checked) {
			t.Errorf("the how names the comparison with %s as a check: %s", checked, byName["open"].Via[0].How)
		}
	}
	proof := "the Rewrite's host is field connInfo.target, which every store into it (fixture.go:16) makes net.JoinHostPort of the struct's field host and a port, and the code compares the host of the same struct with "
	for key, want := range map[string][]string{
		"api.github.com": {proof + `"api.github.com" at fixture.go:17 in isGitHub, called at fixture.go:52: a request`, "unless the Rewrite's host is instead"},
		"github.com":     {proof + `"github.com" at fixture.go:17 in isGitHub, called at fixture.go:52: a request`},
		"outside|Slack":  {proof + `"slack.com" at fixture.go:19 in slackOnly, called at fixture.go:56: a request`},
	} {
		r := byName[key]
		if len(r.Via) != 1 || r.Via[0].Name != "" || r.Via[0].Open == "" || !strings.HasSuffix(r.Name, " forward") {
			t.Errorf("the row to %s names no route: %+v", key, r)
			continue
		}
		for _, text := range want {
			if !strings.Contains(r.Via[0].How, text) {
				t.Errorf("the row to %s says %q: %s", key, text, r.Via[0].How)
			}
		}
	}
	if !httpWiredRow(w, "", "proxy.ServeHTTP(w, r)") {
		t.Error("the http rows leave out the forward rows")
	}
	other := fixture(t, "", fmt.Sprintf(src, "r.URL.Host+target[:0]"))
	if rows := httpRowsByExpr(other.httpForwardRows())["proxy.ServeHTTP(w, r)"]; len(rows) != 1 || httpOpenReason(rows[0]) == "" {
		t.Errorf("a target stored from another value is not the compared host: the open row alone: %+v", rows)
	}
}

// The GitHub session relay: a closure builds each proxy, whose Rewrite forwards to the Host of the
// request it serves; the handler compares that Host with GitHub's API host before it forwards.
// Both forwards are held open: the caller chooses the host.
func TestHTTPForwardToTheServedHostIsOpen(t *testing.T) {
	w := fixture(t, "", `
import ("net/http"; "net/http/httputil")
const apiHost = "api.github.com"
func relay(api, download http.RoundTripper, permits func(*http.Request) bool) http.Handler {
	proxy := func(transport http.RoundTripper) *httputil.ReverseProxy {
		return &httputil.ReverseProxy{Transport: transport, Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host = "https", p.In.Host
		}}
	}
	apiProxy, downloadProxy := proxy(api), proxy(download)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == apiHost:
			apiProxy.ServeHTTP(w, r)
		case permits(r):
			downloadProxy.ServeHTTP(w, r)
		}
	})
}
`)
	rows := httpRowsByExpr(w.httpForwardRows())
	for _, expr := range []string{"apiProxy.ServeHTTP(w, r)", "downloadProxy.ServeHTTP(w, r)"} {
		got := rows[expr]
		if len(got) != 1 {
			t.Errorf("one row at %s: %+v", expr, rows)
			continue
		}
		to, ok := got[0].To.(openEnd)
		if v := got[0].Via[0]; !ok || v.Medium != "http" || v.Store != "" ||
			!strings.Contains(to.Reason, "the Rewrite at fixture.go:7 sets the URL's host at fixture.go:8 to the Host of the request it serves, which the caller chooses") {
			t.Errorf("the forward at %s is open: the target is the served request's host: %+v", expr, got[0])
		}
	}
	if how := rows["apiProxy.ServeHTTP(w, r)"][0].Via[0].How; !strings.Contains(how, `checks the request's host against "api.github.com" (apiHost) at fixture.go:14`) {
		t.Errorf("the API forward names the compare as a check: %s", how)
	}
}

// Proxies whose target the code fixes: a Rewrite that sets a fixed host, a Director that does, and
// NewSingleHostReverseProxy of a parsed constant URL each reach that host's service. A fixed host
// sent through a transport whose Proxy is set, and a proxy that is a parameter, are held open.
func TestHTTPForwardToAFixedTarget(t *testing.T) {
	w := fixture(t, "", `
import ("net/http"; "net/http/httputil"; "net/url")
func fixed(w http.ResponseWriter, r *http.Request) {
	rewrite := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(&url.URL{Scheme: "https", Host: "api.github.com"})
	}}
	rewrite.ServeHTTP(w, r)
	director := &httputil.ReverseProxy{Director: func(req *http.Request) {
		req.URL.Scheme, req.URL.Host = "https", "slack.com"
	}}
	director.ServeHTTP(w, r)
	target, _ := url.Parse("https://storage.googleapis.com")
	single := httputil.NewSingleHostReverseProxy(target)
	single.ServeHTTP(w, r)
	through := &httputil.ReverseProxy{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL.Host = "slack.com"
	}}
	through.ServeHTTP(w, r)
}
func given(p *httputil.ReverseProxy, w http.ResponseWriter, r *http.Request) { p.ServeHTTP(w, r) }
`)
	rows := httpRowsByExpr(w.httpForwardRows())
	gh := rows["rewrite.ServeHTTP(w, r)"]
	if len(gh) != 1 || gh[0].Name != "GitHub forward" || gh[0].Via[0].Medium != "github" || gh[0].Via[0].Store != "api.github.com" ||
		!strings.Contains(gh[0].Via[0].How, `calls SetURL at fixture.go:6 with a URL whose host is "api.github.com"`) {
		t.Errorf("a Rewrite's fixed GitHub host is GitHub's: %+v", gh)
	}
	for expr, thing := range map[string]string{"director.ServeHTTP(w, r)": "outside|Slack", "single.ServeHTTP(w, r)": "outside|Google Cloud Storage"} {
		got := rows[expr]
		if len(got) != 1 {
			t.Errorf("one row at %s: %+v", expr, rows)
			continue
		}
		if to, ok := got[0].To.(httpThingEnd); !ok || to.Thing != thing || got[0].Via[0].Name != "" {
			t.Errorf("the forward at %s reaches %s: %+v", expr, thing, got[0])
		}
	}
	if got := rows["through.ServeHTTP(w, r)"]; len(got) != 1 || !strings.Contains(httpOpenReason(got[0]), "the request goes first to the proxy its transport names (the Proxy set at fixture.go:16)") {
		t.Errorf("a forward through a transport's proxy is open: %+v", got)
	}
	if got := rows["p.ServeHTTP(w, r)"]; len(got) != 1 || !strings.Contains(httpOpenReason(got[0]), "the reverse proxy is parameter p of given") {
		t.Errorf("a proxy given as a parameter is open: %+v", got)
	}
}

// The broker's own request to GitHub: the URL's host is a field whose one fixed store is the default
// of a configured value. A closure captures the server, so SSA reads it through a cell each time.
func TestHTTPRoundTripHostFromAFieldDefault(t *testing.T) {
	w := fixture(t, "", `
import ("context"; "net/http"; "strconv")
type Options struct{ APIHost string }
type Server struct{ apiHost string; upstream *http.Transport; idle func() }
func New(o Options) *Server {
	s := &Server{}
	s.upstream = &http.Transport{}
	s.idle = func() { s.upstream.CloseIdleConnections() }
	s.apiHost = o.APIHost
	if s.apiHost == "" {
		s.apiHost = "api.github.com"
	}
	return s
}
func (s *Server) owner(ctx context.Context, id int64) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+s.apiHost+"/repositories/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return nil, err
	}
	return s.upstream.RoundTrip(request)
}
`)
	rows := httpRowsByExpr(w.httpRoundTripRows())["s.upstream.RoundTrip(request)"]
	if len(rows) != 1 {
		t.Fatalf("one row for the RoundTrip: %+v", rows)
	}
	r := rows[0]
	if v := onlyVia(t, r); r.Name != "GET /repositories/{x}" || !v.Pattern || v.Medium != "github" || v.Store != "api.github.com" ||
		!strings.Contains(v.How, "(*net/http.Transport).RoundTrip at fixture.go:21 sends the request net/http.NewRequestWithContext builds at fixture.go:17") ||
		!strings.Contains(v.How, `the URL's host is "api.github.com" (field Server.apiHost, set to it at fixture.go:12; fixture.go:12 replaces the value stored at fixture.go:10 with it when that value is empty)`) {
		t.Errorf("the RoundTrip goes to GitHub's API host the field holds by default: %+v", r)
	}
	if !httpWiredRow(w, "GET /repositories/{x}", "s.upstream.RoundTrip(request)") {
		t.Error("the http rows leave out the RoundTrip rows")
	}
}

// Slack's conversations.info lookup: the host is a parameter, and its one call runs only where a
// checker given the same host returned a post, which it returns only where the host is slack.com.
// A probe whose host nothing checks, and an endpoint that is the whole URL, stay open.
func TestHTTPRoundTripHostAParameterACheckerHolds(t *testing.T) {
	w := fixture(t, "", `
import ("context"; "net/http"; "net/url"; "strings")
const slackAPIHost = "slack.com"
const slackFileHost = "files.slack.com"
type connInfo struct{ host, route string }
type key struct{}
type Server struct{ upstream http.RoundTripper }
func slackOnly(r *http.Request, host string) (post, why string) {
	switch {
	case strings.EqualFold(host, slackFileHost):
		return "", ""
	case !strings.EqualFold(host, slackAPIHost):
		return "", "the host is not Slack's"
	}
	return r.FormValue("channel"), ""
}
func (s *Server) lookup(ctx context.Context, host, channel string) string {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/api/conversations.info?channel="+url.QueryEscape(channel), nil)
	if err != nil {
		return "no request"
	}
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		return err.Error()
	}
	answer.Body.Close()
	return ""
}
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	info, ok := r.Context().Value(key{}).(connInfo)
	if !ok {
		return
	}
	info.route = "/"
	defer func() { info.route = "done" }()
	post, why := slackOnly(r, info.host)
	if why == "" && post != "" {
		why = s.lookup(r.Context(), info.host, post)
	}
	_ = why
}
func (s *Server) probe(ctx context.Context, host string) {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/", nil)
	s.upstream.RoundTrip(request)
}
func (s *Server) exchange(ctx context.Context, endpoint string) {
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	s.upstream.RoundTrip(request)
}
func callers(s *Server, ctx context.Context, host string) {
	s.probe(ctx, host)
	s.exchange(ctx, host)
}
`)
	rows := w.httpRoundTripRows()
	if len(rows) != 3 {
		t.Fatalf("three RoundTrip rows: %+v", rows)
	}
	lookup, probe, exchange := rows[0], rows[1], rows[2]
	if v := onlyVia(t, lookup); lookup.Name != "GET /api/conversations.info" || v.Medium != "http" || v.Open != "" ||
		!strings.Contains(v.How, "the URL's host is parameter host of (*Server).lookup") ||
		!strings.Contains(v.How, `its call at fixture.go:39 runs only on a branch that tests result 0 of slackOnly, called at fixture.go:37 with the same host, which returns a result that takes that branch only where its parameter host equals "slack.com" (slackAPIHost) at fixture.go:13`) ||
		!strings.HasSuffix(v.How, "; so the host is slack.com") {
		t.Errorf("the lookup's host is the one the checker holds it to: %+v", lookup)
	}
	if to, ok := lookup.To.(httpThingEnd); !ok || to.Thing != "outside|Slack" {
		t.Errorf("the lookup reaches Slack: %+v", lookup)
	}
	if to, ok := probe.To.(openEnd); !ok || !strings.Contains(to.Reason, "parameter host of (*Server).probe, and its call at fixture.go:52 follows no check") {
		t.Errorf("a host no check holds stays open: %+v", probe)
	}
	if to, ok := exchange.To.(openEnd); !ok || exchange.Name != "POST (runtime path)" || !strings.Contains(to.Reason, "the URL is parameter endpoint of (*Server).exchange") {
		t.Errorf("an endpoint that is the whole URL stays open: %+v", exchange)
	}
}

// Dispatch's merge bot: a transport whose Proxy returns the grant's proxy URL, whose user is the
// airlock's proxy user; the broker's outer proxy server reads that user from Proxy-Authorization.
// A send on a client the builder returns, followed into the one function it is passed to, and a
// client that leaves its caller, each give a row to the proxy server's handler. A transport whose
// proxy user no server reads gives none.
func TestHTTPProxiedRequestsReachTheProxyServer(t *testing.T) {
	w := fixture(t, "", `
import ("context"; "encoding/base64"; "errors"; "net/http"; "net/url"; "os"; "strings")
const proxyUser = "agent-secrets"
type Server struct{ outer *http.Server }
func NewServer() *Server {
	s := &Server{}
	s.outer = &http.Server{Handler: s.record(s.serveProxy)}
	return s
}
func (s *Server) record(next func(http.ResponseWriter, *http.Request)) http.Handler { return http.HandlerFunc(next) }
func callerOf(user string) bool { return user == proxyUser }
func credential(r *http.Request) (bool, string) {
	_, payload, _ := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
	decoded, _ := base64.StdEncoding.DecodeString(payload)
	user, password, _ := strings.Cut(string(decoded), ":")
	return callerOf(user), password
}
func (s *Server) serveProxy(w http.ResponseWriter, r *http.Request) {
	if _, password := credential(r); password == "" {
		w.WriteHeader(http.StatusProxyAuthRequired)
	}
}
type Config struct{ ProxyURL string }
type Client struct{ proxy *url.URL }
type Grant struct{ proxy *url.URL }
type grantKey struct{}
var errNoGrant = errors.New("no grant")
func Settings() Config { return Config{ProxyURL: os.Getenv("BROKER_PROXY_URL")} }
func NewClient(cfg Config) (*Client, error) {
	proxy, err := url.Parse(cfg.ProxyURL)
	if err != nil {
		return nil, err
	}
	return &Client{proxy: proxy}, nil
}
func (c *Client) grantOf(password string) Grant {
	proxy := *c.proxy
	proxy.User = url.UserPassword(proxyUser, password)
	return Grant{proxy: &proxy}
}
func (c *Client) HTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		g, ok := req.Context().Value(grantKey{}).(Grant)
		if !ok || g.proxy == nil {
			return nil, errNoGrant
		}
		return g.proxy, nil
	}
	return &http.Client{Transport: transport}
}
func probe(ctx context.Context, c *Client) error {
	client := c.HTTPClient()
	defer client.CloseIdleConnections()
	return read(ctx, client)
}
func read(ctx context.Context, client *http.Client) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/o/r", nil)
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	return err
}
type App struct{ http *http.Client }
func NewApp(c *Client) *App { return &App{http: c.HTTPClient()} }
func other(raw string) *http.Client {
	u, _ := url.Parse(raw)
	stranger := *u
	stranger.User = url.User("someone")
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&stranger)}}
}
func useOther() { other("http://proxy.internal").Get("https://example.com/") }
`)
	rows := httpRowsByExpr(w.httpProxiedRows())
	if len(rows) != 2 {
		t.Fatalf("two proxied rows: %+v", rows)
	}
	for _, expr := range []string{"client.Do(req)", "c.HTTPClient()"} {
		got := rows[expr]
		if len(got) != 1 {
			t.Errorf("one proxied row at %s: %+v", expr, rows)
			continue
		}
		r := got[0]
		to, ok := r.To.([]end)
		v := onlyVia(t, r)
		if !ok || len(to) != 1 || to[0].Symbol != "(*example.org/fixture.Server).serveProxy" || v.Name != "proxy request" || v.Role != "call" ||
			!strings.Contains(v.How, "that client's transport takes its proxy from the Proxy set at fixture.go:44: the function at fixture.go:44, which returns field Grant.proxy, which only these stores set: fixture.go:40: the url.URL made at fixture.go:38") ||
			!strings.Contains(v.How, `with its user set to "agent-secrets" by url.UserPassword at fixture.go:39 (proxyUser)`) ||
			!strings.Contains(v.How, `a copy of what field Client.proxy (fixture.go:35 stores net/url.Parse(field Config.ProxyURL (fixture.go:29 stores the result of os.Getenv)) at fixture.go:31) points to`) ||
			!strings.Contains(v.How, `credential reads the Proxy-Authorization header at fixture.go:14 and compares a user with "agent-secrets" at fixture.go:12 in callerOf; (*Server).serveProxy runs it (calls credential at fixture.go:20) and is the Handler of the http.Server stored at fixture.go:8`) {
			t.Errorf("the row at %s reaches the proxy server's handler and says how: %+v", expr, r)
		}
	}
	if !strings.Contains(rows["client.Do(req)"][0].Via[0].How, "(*net/http.Client).Do at fixture.go:60 sends on the http.Client (*Client).HTTPClient builds at fixture.go:54") {
		t.Errorf("the send names the client it is sent on: %+v", rows["client.Do(req)"])
	}
	if !httpWiredRow(w, "proxy request", "client.Do(req)") {
		t.Error("the http rows leave out the proxied rows")
	}
}
