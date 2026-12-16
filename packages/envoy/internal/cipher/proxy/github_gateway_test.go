// packages/envoy/internal/cipher/proxy/github_gateway_test.go
//
// The rows of the GitHub gateway (Options.GitHubGateway, BROKER_GITHUB_GATEWAY_*): a read of a
// name minted from a source the gateway serves goes to the gateway in place of GitHub, with the
// broker's own credential and the grant stated in its delegation, and every other request goes to
// GitHub as it would with no gateway. The rig is rig_test.go's, its stand-in service answering as
// api.github.com, and the gateway is a plain-HTTP stand-in on loopback that records each request,
// behind a private address the rig sends a dial of to it, as private_upstream_test.go reaches its
// stand-in of Dispatch.
package proxy

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// The gateway of every row here: its name and port inside the cluster, the private address the
// name resolves to, the stored github-app secret it serves, and the token the broker presents to
// it, which the rig's token file holds.
const (
	gatewayName       = "github-gateway.internal.example"
	gatewayPort       = "8080"
	gatewaySource     = "EXAMPLE_APP_KEY"
	gatewayCredential = "the-brokers-projected-token-for-the-gateway"
	gatewayBody       = "the gateway answered"
)

var gatewayAddress = netip.MustParseAddr("10.0.0.9")

// The rig's two github-app names: GITHUB_READ, minted from the source the gateway serves, whose
// placeholders are the rig's acme and zed ones (useGitHubAppGrant's), and OTHER_READ, minted from
// another App, whose one placeholder is acme's.
const (
	gitHubReadName   = "GITHUB_READ"
	otherReadName    = "OTHER_READ"
	otherSource      = "OTHER_APP_KEY"
	otherAcmeToken   = "ghs_the-real-acme-token-of-the-other-app"
	gitHubReadPath   = "/repos/acme/widgets"
	gitHubReadTarget = "https://" + githubname.APIHost + gitHubReadPath
)

var otherPlaceholder = placeholder.Prefix + "otherotherotherotherotherother03"

// gatewayRules is the airlock's rules of the gateway's rows: one kind on GitHub's API host and on
// github.com, whose minted token travels in Authorization and in X-GitHub-Token, so a row reads
// that a forward leaves none of the headers the swap put it in, and the rig's two names behind it.
func gatewayRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{
			Name: "github", Hosts: []string{githubname.APIHost, gitHubGitHost},
			Headers: []string{"authorization", "x-github-token"}, Ways: []string{proxyrules.WayMint},
		}},
		Names: []proxyrules.Binding{
			{Name: gitHubReadName, Kind: "github", Way: proxyrules.WayMint},
			{Name: otherReadName, Kind: "github", Way: proxyrules.WayMint},
		},
	}
}

// gatewayConnection is the rig's grant holding the two names.
func gatewayConnection() requests.AirlockConnection {
	conn := testConnection()
	conn.Names = map[string]requests.AirlockGrantName{
		gitHubReadName: {Type: "github-app", Slots: map[string]string{githubAcmeSlot: workerPlaceholder, githubZedSlot: githubZedHolder}},
		otherReadName:  {Type: "github-app", Slots: map[string]string{githubAcmeSlot: otherPlaceholder}},
	}
	return conn
}

// readPermissions is the permissions of GITHUB_READ's profile, which its delegation states.
func readPermissions() map[string]string {
	return map[string]string{"contents": "read", "metadata": "read"}
}

// gatewayValues is the two names' values as the broker releases them: one installation token per
// account, each with the scope it was minted for, GITHUB_READ's of repositories.
func gatewayValues(repositories []string) map[string]requests.AirlockSecret {
	return map[string]requests.AirlockSecret{
		gitHubReadName: {
			Type: "github-app", GitHubValue: githubname.ValueInstallations,
			Slots:            map[string]string{githubAcmeSlot: githubAcmeToken, githubZedSlot: githubZedToken},
			GitHubDelegation: &requests.GitHubDelegation{Source: gatewaySource, Repositories: repositories, Permissions: readPermissions()},
		},
		otherReadName: {
			Type: "github-app", GitHubValue: githubname.ValueInstallations,
			Slots:            map[string]string{githubAcmeSlot: otherAcmeToken},
			GitHubDelegation: &requests.GitHubDelegation{Source: otherSource, Permissions: readPermissions()},
		},
	}
}

// gatewayCall is one request the stand-in gateway received.
type gatewayCall struct {
	method, path, query, host string
	header                    http.Header
}

// gatewayStandIn is the GitHub gateway behind its address inside the cluster: plain HTTP, which
// records each request and answers it as answer says, or 200 with Legion-Source: github and
// gatewayBody where no row has set one.
type gatewayStandIn struct {
	addr   string
	mu     sync.Mutex
	calls  []gatewayCall
	answer http.HandlerFunc
}

func newGatewayStandIn(t *testing.T) *gatewayStandIn {
	t.Helper()
	g := &gatewayStandIn{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.calls = append(g.calls, gatewayCall{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, host: r.Host, header: r.Header.Clone()})
		answer := g.answer
		g.mu.Unlock()
		if answer != nil {
			answer(w, r)
			return
		}
		w.Header().Set(gatewaywire.SourceHeader, string(gatewaywire.SourceGitHub))
		io.WriteString(w, gatewayBody)
	}))
	t.Cleanup(server.Close)
	g.addr = server.Listener.Addr().String()
	return g
}

func (g *gatewayStandIn) seen() []gatewayCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

func (g *gatewayStandIn) answerWith(answer http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer = answer
}

// gatewayRig is the rig of the gateway's rows: the proxy, its token file, and the stand-in gateway.
type gatewayRig struct {
	*rig
	gateway   *gatewayStandIn
	tokenFile string
}

// newGatewayRig is the rig with the gateway set, serving gatewaySource, with GITHUB_READ's scope
// of repositories (nil for every repository), and the gateway's name resolving to its private
// address, a dial of which reaches the stand-in gateway.
func newGatewayRig(t *testing.T, repositories []string) *gatewayRig {
	t.Helper()
	gateway := newGatewayStandIn(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeFile(t, tokenFile, []byte(gatewayCredential+"\n"))
	r := newServedRig(t, []string{githubname.APIHost}, gatewayRules(), Options{GitHubGateway: &GitHubGateway{
		URL:       &url.URL{Scheme: "http", Host: net.JoinHostPort(gatewayName, gatewayPort)},
		Sources:   []string{gatewaySource},
		TokenFile: tokenFile,
	}})
	r.grants.setConnection(workerPlaceholder, gatewayConnection())
	r.grants.setValues(testGrantID, gatewayValues(repositories))
	r.addresses[gatewayName] = []netip.Addr{gatewayAddress}
	r.dialTo[net.JoinHostPort(gatewayAddress.String(), gatewayPort)] = gateway.addr
	return &gatewayRig{rig: r, gateway: gateway, tokenFile: tokenFile}
}

// read is one GET of target through the proxy, carrying the placeholder of GITHUB_READ's acme
// slot as gh carries a token, and the headers given beside it.
func (r *gatewayRig) read(target string, headers ...string) (*http.Response, string) {
	r.t.Helper()
	return r.get(r.client(workerPlaceholder), target, append([]string{"Authorization", "token " + workerPlaceholder}, headers...)...)
}

// onlyCall is the one request the stand-in gateway received, failing t unless there was one.
func (r *gatewayRig) onlyCall(t *testing.T) gatewayCall {
	t.Helper()
	seen := r.gateway.seen()
	if len(seen) != 1 {
		t.Fatalf("the gateway received %d requests %+v; want one", len(seen), seen)
	}
	return seen[0]
}

// delegationOf decodes the one delegation a request the gateway received carries.
func delegationOf(t *testing.T, call gatewayCall) gatewaywire.Delegation {
	t.Helper()
	values := call.header.Values(gatewaywire.DelegationHeader)
	if len(values) != 1 {
		t.Fatalf("the gateway's request carries %d delegations %q; want one", len(values), values)
	}
	d, err := gatewaywire.Decode(values[0])
	if err != nil {
		t.Fatalf("the delegation the gateway received does not decode: %v", err)
	}
	return d
}

// noRequestReachedGitHub fails t when the stand-in behind api.github.com received anything.
func noRequestReachedGitHub(t *testing.T, r *gatewayRig) {
	t.Helper()
	if sent := r.requests(); len(sent) != 0 {
		t.Fatalf("GitHub received %d requests %+v; want none", len(sent), sent)
	}
}

// TestAServedAppsCallGoesThroughTheGateway: a GET and a HEAD to api.github.com that carry the
// placeholder of a name minted from a source the gateway serves go to the gateway, with their path
// and query as the command sent them and Host api.github.com, and the gateway's answer reaches the
// command. GitHub receives nothing.
func TestAServedAppsCallGoesThroughTheGateway(t *testing.T) {
	r := newGatewayRig(t, nil)
	client := r.client(workerPlaceholder)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		answer, body := r.do(client, method, gitHubReadTarget+"?per_page=2", "", "Authorization", "token "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK || method == http.MethodGet && body != gatewayBody {
			t.Fatalf("%s through the proxy = %d %q; want 200 and the gateway's answer", method, answer.StatusCode, body)
		}
	}
	seen := r.gateway.seen()
	if len(seen) != 2 {
		t.Fatalf("the gateway received %d requests %+v; want the GET and the HEAD", len(seen), seen)
	}
	for i, method := range []string{http.MethodGet, http.MethodHead} {
		if got := seen[i]; got.method != method || got.path != gitHubReadPath || got.query != "per_page=2" || got.host != githubname.APIHost {
			t.Errorf("the gateway's request %d = %s %s?%s Host %s; want %s %s?per_page=2 Host %s", i, got.method, got.path, got.query, got.host, method, gitHubReadPath, githubname.APIHost)
		}
	}
	noRequestReachedGitHub(t, r)
}

// TestAForwardedGitHubCallCarriesNoTokenOfTheGrant: a forwarded call carries none of the tokens the
// broker minted for the grant, in any header, and none of its placeholders: the headers the swap
// put the minted token in leave with it. Its Authorization is the broker's own token, the text of
// the token file read at each forward, so a token the kubelet rotated in is the next call's.
func TestAForwardedGitHubCallCarriesNoTokenOfTheGrant(t *testing.T) {
	r := newGatewayRig(t, nil)
	r.read(gitHubReadTarget, "X-GitHub-Token", workerPlaceholder)
	call := r.onlyCall(t)
	for name, values := range call.header {
		for _, value := range values {
			for _, held := range []string{githubAcmeToken, githubZedToken, workerPlaceholder, githubZedHolder} {
				if strings.Contains(value, held) {
					t.Errorf("the gateway received %s: %q, which holds %q", name, value, held)
				}
			}
		}
	}
	if got := call.header.Values("Authorization"); !slices.Equal(got, []string{"Bearer " + gatewayCredential}) {
		t.Fatalf("the gateway received Authorization %q; want the broker's own token, Bearer %s", got, gatewayCredential)
	}
	writeFile(t, r.tokenFile, []byte("the-token-the-kubelet-rotated-in"))
	r.read(gitHubReadTarget)
	seen := r.gateway.seen()
	if got := seen[len(seen)-1].header.Values("Authorization"); !slices.Equal(got, []string{"Bearer the-token-the-kubelet-rotated-in"}) {
		t.Fatalf("after the token file changed, the gateway received Authorization %q; want the file's new text", got)
	}
}

// TestACommandCannotWriteItsOwnDelegation: a header of the command's whose name begins
// Legion-Gateway- never reaches the gateway: its delegation is replaced by the airlock's, naming
// the grant, and its account header and every other such header are taken out.
func TestACommandCannotWriteItsOwnDelegation(t *testing.T) {
	r := newGatewayRig(t, nil)
	forged, err := gatewaywire.Encode(gatewaywire.Delegation{Grant: "another-grant", Profile: gitHubReadName, Source: gatewaySource, Account: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	r.read(gitHubReadTarget, gatewaywire.DelegationHeader, forged, gatewaywire.AccountHeader, "zed", gatewaywire.HopHeader, "1",
		gatewaywire.DegradedHeader, "database", "legion-gateway-anything", "x")
	call := r.onlyCall(t)
	if d := delegationOf(t, call); d.Grant != testGrantID {
		t.Fatalf("the gateway received the delegation of grant %q; want the airlock's, of %s", d.Grant, testGrantID)
	}
	for name := range call.header {
		if strings.HasPrefix(strings.ToLower(name), strings.ToLower(gatewaywire.HeaderPrefix)) && name != gatewaywire.DelegationHeader {
			t.Errorf("the gateway received the command's %s: %q", name, call.header.Values(name))
		}
	}
}

// TestTheDelegationNamesTheTargetsRepositories: the delegation a forwarded call carries names the
// grant, its enrollment, issue, session and runtime, the name the call is handled for, the source
// it is minted from, the profile's permissions, the account of the token the call is handled for,
// and that account's repositories of the minted scope: some where the scope names some, none, as
// an empty list and never as every repository, where it names none of that account's, and every
// repository (null) where the scope names none at all.
func TestTheDelegationNamesTheTargetsRepositories(t *testing.T) {
	r := newGatewayRig(t, []string{"acme/gadgets", "acme/widgets", "zed/other"})
	r.read(gitHubReadTarget)
	got := delegationOf(t, r.onlyCall(t))
	want := gatewaywire.Delegation{
		Grant: testGrantID, Enrollment: testEnrollID, Issue: testIssue, Session: testSession, Runtime: testRuntime,
		Profile: gitHubReadName, Source: gatewaySource, Account: "acme",
		Repositories: []string{"acme/gadgets", "acme/widgets"}, Permissions: readPermissions(),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the delegation of a read of acme = %+v; want %+v", got, want)
	}
	// The path names zed, which the name holds a token of, so the call is handled for zed's.
	r.read("https://" + githubname.APIHost + "/repos/zed/other")
	seen := r.gateway.seen()
	if d := delegationOf(t, seen[len(seen)-1]); d.Account != "zed" || !slices.Equal(d.Repositories, []string{"zed/other"}) {
		t.Fatalf("the delegation of a read of zed = account %q, repositories %q; want zed and [zed/other]", d.Account, d.Repositories)
	}

	acmeOnly := newGatewayRig(t, []string{"acme/widgets"})
	acmeOnly.read("https://" + githubname.APIHost + "/repos/zed/other")
	if d := delegationOf(t, acmeOnly.onlyCall(t)); d.Account != "zed" || d.Repositories == nil || len(d.Repositories) != 0 {
		t.Fatalf("the delegation of a read of zed by a scope of acme's repositories alone = account %q, repositories %#v; want zed and an empty list", d.Account, d.Repositories)
	}

	every := newGatewayRig(t, nil)
	every.read(gitHubReadTarget)
	if d := delegationOf(t, every.onlyCall(t)); d.Account != "acme" || d.Repositories != nil {
		t.Fatalf("the delegation of a scope of every repository = account %q, repositories %#v; want acme and null", d.Account, d.Repositories)
	}
}

// directCall fails t unless GitHub received exactly one request, method to path with the minted
// token as its Authorization, and the gateway none; it answers GitHub's request.
func directCall(t *testing.T, r *gatewayRig, method, path, token string) proxyrulestest.Request {
	t.Helper()
	sent := r.requests()
	if len(sent) != 1 {
		t.Fatalf("GitHub received %d requests %+v; want one", len(sent), sent)
	}
	if got := sent[0]; got.Method != method || got.Path != path || got.Header.Get("Authorization") != "token "+token {
		t.Fatalf("GitHub received %s %s with Authorization %q; want %s %s with the minted token", got.Method, got.Path, got.Header.Get("Authorization"), method, path)
	}
	if seen := r.gateway.seen(); len(seen) != 0 {
		t.Fatalf("the gateway received %d requests %+v; want none", len(seen), seen)
	}
	return sent[0]
}

// noGatewaySource fails t when a call line names a gateway source: a call sent to GitHub has none.
func noGatewaySource(t *testing.T, r *rig, lines int) {
	t.Helper()
	for i, line := range r.logs.callsAtLeast(t, lines) {
		if source, named := line.fields["gateway_source"]; named {
			t.Errorf("call line %d names the gateway source %v; want none for a call sent to GitHub", i, source)
		}
	}
}

// TestAWriteKeepsTheDirectPath: a POST of a name the gateway serves goes to GitHub with the minted
// token, as with no gateway, and the gateway receives nothing.
func TestAWriteKeepsTheDirectPath(t *testing.T) {
	r := newGatewayRig(t, nil)
	answer, _ := r.do(r.client(workerPlaceholder), http.MethodPost, gitHubReadTarget+"/issues", `{"title":"a write"}`, "Authorization", "token "+workerPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the POST through the proxy = %d; want GitHub's 200", answer.StatusCode)
	}
	directCall(t, r, http.MethodPost, gitHubReadPath+"/issues", githubAcmeToken)
	noGatewaySource(t, r.rig, 1)
}

// TestAnotherAppsCallKeepsTheDirectPath: a GET of a name minted from a source the gateway does not
// serve goes to GitHub with that name's minted token, and the gateway receives nothing.
func TestAnotherAppsCallKeepsTheDirectPath(t *testing.T) {
	r := newGatewayRig(t, nil)
	answer, _ := r.get(r.client(workerPlaceholder), gitHubReadTarget, "Authorization", "token "+otherPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the GET through the proxy = %d; want GitHub's 200", answer.StatusCode)
	}
	directCall(t, r, http.MethodGet, gitHubReadPath, otherAcmeToken)
	noGatewaySource(t, r.rig, 1)
}

// TestABrokerWithoutTheSettingGoesDirect: with no gateway set, a GET of the same name goes to
// GitHub with the minted token, and the airlock keeps no answer of GitHub's: a second identical
// GET reaches GitHub again, carrying no validator the command did not send, and no call line names
// a cache or a gateway source.
func TestABrokerWithoutTheSettingGoesDirect(t *testing.T) {
	r := newServedRig(t, []string{githubname.APIHost}, gatewayRules(), Options{})
	r.grants.setConnection(workerPlaceholder, gatewayConnection())
	r.grants.setValues(testGrantID, gatewayValues(nil))
	r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		w.Header().Set("Etag", `"the-answer"`)
		w.Header().Set("Last-Modified", "Wed, 04 Nov 2026 09:00:00 GMT")
		io.WriteString(w, "GitHub answered")
		return true
	})
	for i := range 2 {
		answer, body := r.get(r.client(workerPlaceholder), gitHubReadTarget, "Authorization", "token "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK || body != "GitHub answered" {
			t.Fatalf("GET %d through the proxy = %d %q; want GitHub's answer", i, answer.StatusCode, body)
		}
	}
	sent := r.requests()
	if len(sent) != 2 {
		t.Fatalf("GitHub received %d requests; want both GETs", len(sent))
	}
	for i, got := range sent {
		if got.Header.Get("Authorization") != "token "+githubAcmeToken {
			t.Errorf("GitHub's request %d carries Authorization %q; want the minted token", i, got.Header.Get("Authorization"))
		}
		if got.Header.Get("If-None-Match") != "" || got.Header.Get("If-Modified-Since") != "" {
			t.Errorf("GitHub's request %d carries the validators %q and %q, which the command did not send", i, got.Header.Get("If-None-Match"), got.Header.Get("If-Modified-Since"))
		}
	}
	for i, line := range r.logs.callsAtLeast(t, 2) {
		for _, field := range []string{"cache", "gateway_source"} {
			if value, named := line.fields[field]; named {
				t.Errorf("call line %d names %s %v; want no such field", i, field, value)
			}
		}
	}
}

// TestAGatewayRefusalReachesTheCommandAsSent: the gateway's own refusal, GitHub's error shape with
// the refusal's code in Legion-Gateway-Refusal, reaches the command as the gateway sent it, its
// status, that header and its body, as any answer the proxy carries does, and the airlock writes no
// refusal of its own for it.
func TestAGatewayRefusalReachesTheCommandAsSent(t *testing.T) {
	r := newGatewayRig(t, nil)
	refusal, err := json.Marshal(gatewaywire.Refusal{Message: "acme/widgets is outside this grant's repositories", Code: gatewaywire.RefusalRepositoryOutOfScope})
	if err != nil {
		t.Fatal(err)
	}
	r.gateway.answerWith(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(gatewaywire.RefusalHeader, gatewaywire.RefusalRepositoryOutOfScope)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		w.Write(refusal)
	})
	answer, body := r.read(gitHubReadTarget)
	if answer.StatusCode != http.StatusForbidden || body != string(refusal) || answer.Header.Get(gatewaywire.RefusalHeader) != gatewaywire.RefusalRepositoryOutOfScope {
		t.Fatalf("the command got %d %q with %s %q; want the gateway's 403, its body and its code", answer.StatusCode, body, gatewaywire.RefusalHeader, answer.Header.Get(gatewaywire.RefusalHeader))
	}
	if answer.Header.Get(forwardedHeader) != "true" || answer.Header.Get(codeHeader) != "" {
		t.Fatalf("the answer says %s %q and %s %q; want an answer the proxy carried, which names no code of the proxy's", forwardedHeader, answer.Header.Get(forwardedHeader), codeHeader, answer.Header.Get(codeHeader))
	}
	line := r.logs.callsAtLeast(t, 1)[0].fields
	if line["status"] != int64(http.StatusForbidden) || line["allowed"] != true {
		t.Fatalf("the call line reads %v; want the gateway's 403 as a call the airlock carried", line)
	}
	if refusals := r.logs.refusals(); len(refusals) != 0 {
		t.Fatalf("the airlock wrote %d refusal lines %v; want none: the gateway refused, not the airlock", len(refusals), refusals)
	}
}

// TestTheCallLineNamesTheGatewaySource: the line of a call sent to the gateway names the source
// its answer's Legion-Source names, beside the status the gateway answered.
func TestTheCallLineNamesTheGatewaySource(t *testing.T) {
	r := newGatewayRig(t, nil)
	r.gateway.answerWith(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(gatewaywire.SourceHeader, string(gatewaywire.SourceRevalidated))
		io.WriteString(w, gatewayBody)
	})
	answer, _ := r.read(gitHubReadTarget)
	if got := answer.Header.Get(gatewaywire.SourceHeader); got != string(gatewaywire.SourceRevalidated) {
		t.Fatalf("the command got Legion-Source %q; want the gateway's %s", got, gatewaywire.SourceRevalidated)
	}
	line := r.logs.callsAtLeast(t, 1)[0].fields
	if line["gateway_source"] != string(gatewaywire.SourceRevalidated) || line["upstream_status"] != int64(http.StatusOK) {
		t.Fatalf("the call line reads %v; want gateway_source %s and upstream_status 200", line, gatewaywire.SourceRevalidated)
	}
}

// TestAGatewayThatIsDownFailsClosed: a read the gateway does not answer is answered 502
// UPSTREAM_UNREACHABLE, naming the setting and neither the gateway's name nor its address, and is
// never sent to GitHub in its place.
func TestAGatewayThatIsDownFailsClosed(t *testing.T) {
	r := newGatewayRig(t, nil)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down := closed.Addr().String()
	closed.Close()
	r.dialTo[net.JoinHostPort(gatewayAddress.String(), gatewayPort)] = down
	answer, body := r.read(gitHubReadTarget)
	if answer.StatusCode != http.StatusBadGateway || answer.Header.Get(codeHeader) != codeUpstream {
		t.Fatalf("a read the gateway did not answer = %d %s %q; want 502 %s", answer.StatusCode, answer.Header.Get(codeHeader), body, codeUpstream)
	}
	if !strings.Contains(body, "BROKER_GITHUB_GATEWAY_URL") {
		t.Fatalf("the command reads %q; want the setting BROKER_GITHUB_GATEWAY_URL", body)
	}
	_, downPort, _ := net.SplitHostPort(down)
	for _, leak := range []string{gatewayName, gatewayAddress.String(), ":" + downPort} {
		if strings.Contains(body, leak) {
			t.Fatalf("the command reads %q, which names %s", body, leak)
		}
	}
	noRequestReachedGitHub(t, r)
}

// TestAnUnreadableGatewayCredentialSendsNothing: a read whose broker cannot read the token it
// presents to the gateway is answered 503 GITHUB_GATEWAY_UNAVAILABLE, naming the setting, and sent
// neither to the gateway nor to GitHub.
func TestAnUnreadableGatewayCredentialSendsNothing(t *testing.T) {
	r := newGatewayRig(t, nil)
	if err := os.Remove(r.tokenFile); err != nil {
		t.Fatal(err)
	}
	answer, body := r.read(gitHubReadTarget)
	if answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != codeGitHubGateway || !strings.Contains(body, "BROKER_GITHUB_GATEWAY_TOKEN_FILE") {
		t.Fatalf("a read with no credential for the gateway = %d %s %q; want 503 %s naming BROKER_GITHUB_GATEWAY_TOKEN_FILE", answer.StatusCode, answer.Header.Get(codeHeader), body, codeGitHubGateway)
	}
	if seen := r.gateway.seen(); len(seen) != 0 {
		t.Fatalf("the gateway received %d requests; want none", len(seen))
	}
	noRequestReachedGitHub(t, r)
}
