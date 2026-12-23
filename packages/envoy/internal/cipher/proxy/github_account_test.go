// Exercise account binding through Airlock with a stand for GitHub.
package proxy

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gitHost is the host git's own paths are read on: github.com serves a repository's git
// transport at /{owner}/{repo}, and the API hosts serve none.
const gitHost = "github.com"

// githubRules binds the rig's one name, made a github-app name by useGitHubAppGrant, to the bound
// host and to github.com, with no method or path rule, so every path below is decided alike.
func githubRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost, gitHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "github")},
	}
}

// serveGitHost puts a stand-in service behind github.com, signed by the authority the proxy
// trusts upstream, and answers it.
func (r *rig) serveGitHost() *proxyrulestest.Service {
	r.t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{gitHost}, Authority: r.service.Authority()})
	if err != nil {
		r.t.Fatalf("the stand-in github.com: %v", err)
	}
	r.t.Cleanup(service.Close)
	r.addresses[gitHost] = []netip.Addr{netip.MustParseAddr("93.184.216.38")}
	r.dialTo[net.JoinHostPort(gitHost, "443")] = service.Addr()
	return service
}

// gitBasic is the Authorization header git sends a token in: a Basic credential whose password
// is the token.
func gitBasic(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
}

// carriedSlot names the slot a placeholder of useGitHubAppGrant stands for, for a row's words.
func carriedSlot(placeholder string) string {
	if placeholder == githubZedHolder {
		return githubZedSlot
	}
	return githubAcmeSlot
}

// The refusals of the chooser, by the codes and statuses a command reads them by.
const (
	refusedUnnamed   = "GITHUB_ACCOUNT_UNNAMED"
	refusedMixed     = "GITHUB_ACCOUNTS_MIXED"
	refusedUnknown   = "GITHUB_REPOSITORY_UNKNOWN"
	refusedNotServed = "GITHUB_REPOSITORY_NOT_SERVED"
)

// checkAccountLine checks the account fields of one call line: the secret and the slot the call
// was sent with, the account the chooser read, where it read it, and the installation, which a
// line of a token secret, holding no installation, leaves out (installation 0).
func checkAccountLine(t *testing.T, what string, line logLine, secret, slot, account, source string, installation int64) {
	t.Helper()
	got := line.fields
	if got["secret"] != secret || got["account"] != account || got["account_source"] != source {
		t.Errorf("%s: the call line named secret %v, account %v, account_source %v; want %s, %s, %s", what, got["secret"], got["account"], got["account_source"], secret, account, source)
	}
	if named, held := got["slot"]; (slot == "" && held) || (slot != "" && named != slot) {
		t.Errorf("%s: the call line named the slot %v; want %q", what, named, slot)
	}
	if named, held := got["installation"]; (installation == 0 && held) || (installation != 0 && named != installation) {
		t.Errorf("%s: the call line named the installation %v; want %d", what, named, installation)
	}
}

// checkRefused checks the answer and the refusal line of a call the chooser refused: its status,
// its code, and each of words in the answer's body.
func checkRefused(t *testing.T, r *rig, what string, answer *http.Response, body string, status int, code string, words ...string) {
	t.Helper()
	if answer.StatusCode != status {
		t.Errorf("%s: answered %d %q; want %d %s", what, answer.StatusCode, body, status, code)
	}
	for _, word := range words {
		if !strings.Contains(body, word) {
			t.Errorf("%s: the answer %q does not name %q", what, body, word)
		}
	}
	refusals := r.logs.refusals()
	if len(refusals) == 0 || refusals[len(refusals)-1].fields["code"] != code {
		t.Errorf("%s: the last refusal line is %v; want one coded %s", what, refusals, code)
	}
}

// The two explicitly granted App names used by the fixture.
const (
	routedApp   = "GITHUB_APP_TEST"
	routedOther = "GITHUB_APP_OTHER"
)

// routedStand has two private repositories and one public repository.
// Either App can look up the public repository's owner.
func routedStand() proxyrulestest.GitHubOptions {
	return proxyrulestest.GitHubOptions{
		Installations:      map[string]int64{"acme": 7001, "beta": 7002, "upstream": 7003},
		RepositoryIDs:      map[string]int64{"acme/a": 101, "beta/b": 1900000202, "upstream/u": 303},
		PublicRepositories: []string{"upstream/u"},
	}
}

// routedName describes an explicitly granted installation profile in the fixture.
type routedName struct {
	name     string
	accounts []string
	allow    []proxyrules.Allow
}

func appGrant(name string, accounts ...string) routedName {
	return routedName{name: name, accounts: accounts}
}

// routedRig is a rig whose bound host is GitHub's API host, answered by a GitHub stand, with one
// live grant of the explicitly authorized names, each with tokens from the stand.
type routedRig struct {
	*rig
	stand *proxyrulestest.GitHubStand
	// tokens is each stand account's installation token, and holders each placeholder of the
	// grant by name and slot ("NAME/slot").
	tokens  map[string]string
	holders map[string]string
	// password is the grant's proxy password: the placeholder of its first (name, slot), as the
	// broker's proxyPassword takes it.
	password string
}

// newRoutedRig builds a routed rig on a fake of its own.
func newRoutedRig(t *testing.T, options proxyrulestest.GitHubOptions, names ...routedName) *routedRig {
	t.Helper()
	return newRoutedRigOn(t, newFakeGrants(), nil, options, names...)
}

// newRoutedRigOn builds a routed rig whose grant fake holds, read through source where a row gives
// one (a GrantSource wrapping fake), and through fake itself otherwise. Every name is bound by one
// kind on the bound host and on github.com, its credential in Authorization.
func newRoutedRigOn(t *testing.T, fake *fakeGrants, source GrantSource, options proxyrulestest.GitHubOptions, names ...routedName) *routedRig {
	t.Helper()
	bindings := make([]proxyrules.Binding, len(names))
	for i, name := range names {
		bindings[i] = swapBinding(name.name, "github")
		bindings[i].Allow = name.allow
	}
	fake.rules = proxyrules.Rules{Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost, gitHost}, "authorization")}, Names: bindings}
	if source == nil {
		source = fake
	}
	r := newRuledRig(t, fake.rules, Options{GitHubAPIHost: boundHost, Grants: source, GitHubWriteCheck: allowFixtureGitHubWrite})
	r.grants = fake
	stand := proxyrulestest.NewGitHubStand(options)
	r.answerWith(stand.Answer)
	rr := &routedRig{rig: r, stand: stand, tokens: map[string]string{}, holders: map[string]string{}}
	token := func(account string) string {
		if _, minted := rr.tokens[account]; !minted {
			rr.tokens[account] = stand.InstallationToken(account)
		}
		return rr.tokens[account]
	}
	conn := testConnection()
	conn.Names = map[string]requests.AirlockGrantName{}
	values := map[string]requests.AirlockSecret{}
	for _, name := range names {
		held, slots := map[string]string{}, map[string]string{}
		secret := requests.AirlockSecret{
			Type: "github-app", GitHubValue: githubname.ValueInstallations,
			Slots: slots, GitHubScopes: map[string]secrets.TokenScope{},
		}
		for _, account := range name.accounts {
			slot := requests.GitHubSlot(account)
			held[slot], slots[slot] = rr.newHolder(name.name, slot), token(account)
			secret.GitHubScopes[slot] = secrets.TokenScope{Account: account, InstallationID: options.Installations[account]}
		}
		conn.Names[name.name] = requests.AirlockGrantName{Type: secret.Type, Slots: held}
		values[name.name] = secret
	}
	rr.password = rr.holders[slices.Sorted(maps.Keys(rr.holders))[0]]
	fake.setConnection(rr.password, conn)
	fake.setValues(testGrantID, values)
	return rr
}

// newHolder mints the placeholder of one (name, slot) of the grant, in the shape the broker mints
// them.
func (rr *routedRig) newHolder(name, slot string) string {
	held := placeholder.Prefix + fmt.Sprintf("routed%026d", len(rr.holders))
	rr.holders[name+"/"+slot] = held
	return held
}

// holder is the placeholder of name's slot of account, or of its value slot where account is "".
func (rr *routedRig) holder(name, account string) string {
	slot := requests.SlotValue
	if account != "" {
		slot = requests.GitHubSlot(account)
	}
	held, minted := rr.holders[name+"/"+slot]
	if !minted {
		rr.t.Fatalf("the grant holds no placeholder of %s/%s", name, slot)
	}
	return held
}

// call sends one request through the proxy on the grant's connection, carrying held as gh carries
// its token, "token <placeholder>", with the further headers given as name/value pairs.
func (rr *routedRig) call(method, path, body, held string, headers ...string) (*http.Response, string) {
	rr.t.Helper()
	return rr.do(rr.client(rr.password), method, "https://"+boundHost+path, body, append([]string{"Authorization", "token " + held}, headers...)...)
}

// standCalls is every call the stand answered from the from'th on.
func (rr *routedRig) standCalls(from int) []proxyrulestest.GitHubCall {
	return rr.stand.Calls()[from:]
}

// graphQL is the JSON body of one GraphQL request: document and variables, the latter already
// JSON.
func graphQL(document, variables string) string {
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(document)
	return `{"query":"` + quoted + `","variables":` + variables + `}`
}

// enqueueByID is the GraphQL body of a merge queue enqueue naming its pull request by id alone, as
// gh pr merge sends it.
func enqueueByID(id string) string {
	return graphQL(`mutation($id:ID!){enqueuePullRequest(input:{pullRequestId:$id}){mergeQueueEntry{id}}}`, `{"id":"`+id+`"}`)
}

// The two documents gh itself sends to open a pull request and an issue, word for word (cli/cli
// api/queries_pr.go CreatePullRequest, api/queries_issue.go IssueCreate): each names its
// repository only by the node id in its variables' input.repositoryId.
const (
	ghPullRequestCreate = `
		mutation PullRequestCreate($input: CreatePullRequestInput!) {
			createPullRequest(input: $input) {
				pullRequest {
					id
					url
				}
			}
	}`
	ghIssueCreate = `
	mutation IssueCreate($input: CreateIssueInput!) {
		createIssue(input: $input) {
			issue {
				id
				url
			}
		}
	}`
)

// A node ID alone binds an enqueue to the installation owning its repository.
// If this test fails because it is brittle, delete it.
func TestNodeIDOnlyMutationGoesToTheNodesInstallation(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))

	answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID("PR_kwDOcT-zys4AAAAB"), rr.holder(routedApp, "acme"))
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"mergeQueueEntry"`) {
		t.Fatalf("the enqueue answered %d %s; want 200 and the merge queue entry", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	want := []proxyrulestest.GitHubCall{
		{Method: http.MethodGet, Path: "/repositories/1900000202", Installation: 7001, Status: http.StatusNotFound},
		{Method: http.MethodGet, Path: "/repositories/1900000202", Installation: 7002, Status: http.StatusOK},
		{Method: http.MethodGet, Path: "/repos/beta/b", Installation: 7002, Status: http.StatusOK},
		{Method: http.MethodPost, Path: "/graphql", Installation: 7002, GraphQL: "enqueuePullRequest", Status: http.StatusOK},
	}
	if len(calls) != len(want) {
		t.Fatalf("the stand saw %+v; want the two owner lookups, the visibility read, and the enqueue", calls)
	}
	for i, call := range calls {
		if call.Method != want[i].Method || call.Path != want[i].Path || call.Installation != want[i].Installation || call.GraphQL != want[i].GraphQL || call.Status != want[i].Status {
			t.Errorf("the stand's call %d was %+v; want %+v", i, call, want[i])
		}
	}
	lookups := rr.logs.ownerLookups()
	if len(lookups) != 2 {
		t.Fatalf("the enqueue logged %d owner lookups; want two", len(lookups))
	}
	for i, want := range []struct {
		slot         string
		installation int64
		status       int64
	}{{"github:acme", 7001, http.StatusNotFound}, {"github:beta", 7002, http.StatusOK}} {
		got := lookups[i].fields
		if got["secret"] != routedApp || got["slot"] != want.slot || got["installation"] != want.installation ||
			got["path"] != "/repositories/1900000202" || got["method"] != http.MethodGet || got["upstream_status"] != want.status || got["owner_lookup"] != true {
			t.Errorf("owner lookup %d logged %v; want slot %s and installation %d, GET /repositories/1900000202 answered %d", i, got, want.slot, want.installation, want.status)
		}
	}
	checkAccountLine(t, "the enqueue", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("beta"), "beta", "node-id", 7002)
}

// TestLegacyNodeIDIsRefusedNamingTheRepository: a legacy node id (MDExOlB1bGxSZXF1ZXN0MTIzNDU=,
// "011:PullRequest12345") holds no repository id, and nothing else of the request names an
// account, so the chooser refuses it 400 GITHUB_ACCOUNT_UNNAMED, telling the command how to name
// its repository, and nothing reaches GitHub: no lookup, no mutation, no token. The named revert:
// proxy-account-guess-first-account.
// If this test fails because it is brittle, delete it.
func TestLegacyNodeIDIsRefusedNamingTheRepository(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID("MDExOlB1bGxSZXF1ZXN0MTIzNDU="), rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "the enqueue by a legacy id", answer, body, http.StatusBadRequest, refusedUnnamed, "-R OWNER/REPO", "Cipher-Repository: OWNER/REPO")
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("the stand saw %+v; want nothing", calls)
	}
}

// A repository ID hidden from every installation of the bound App is refused as unknown.
func TestRepositoryNoAccountCanReadIsRefused(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID("PR_kwDOcT-zys4AAAAB"), rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "the enqueue of an unreadable repository", answer, body, http.StatusBadRequest, refusedUnknown, "1900000202")
	if calls := rr.standCalls(0); len(calls) != 1 || calls[0].Path != "/repositories/1900000202" || calls[0].Installation != 7001 || calls[0].Status != http.StatusNotFound {
		t.Fatalf("the stand saw %+v; want the one 404 lookup and no mutation", calls)
	}
}

// If this test fails because it is brittle, delete it.
func TestRepositoryLookupRequiresMatchingAuthority(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	held := rr.holder(routedApp, "acme")
	const path = "/repositories/101"
	answer, body := rr.call(http.MethodGet, path, "", held, "Host", "other.example.org")
	checkRefused(t, rr.rig, "bad Host", answer, body, http.StatusForbidden, codeNotAllowed, "host header mismatch")

	wrongSNI := rr.client(rr.password)
	tlsConfig := wrongSNI.Transport.(*http.Transport).TLSClientConfig
	tlsConfig.ServerName = "other.example.org"
	tlsConfig.InsecureSkipVerify = true
	answer, body = rr.do(wrongSNI, http.MethodGet, "https://"+boundHost+path, "", "Authorization", "token "+held)
	checkRefused(t, rr.rig, "bad SNI", answer, body, http.StatusForbidden, codeNotAllowed, "sni mismatch")

	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Fatalf("authority mismatches reached the stand: %+v", calls)
	}
	answer, body = rr.call(http.MethodGet, path, "", held)
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"full_name":"acme/a"`) {
		t.Fatalf("matching authority answered %d %q; want 200 and acme/a", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	if len(calls) != 2 || calls[0].Path != path || calls[0].Installation != 7001 {
		t.Fatalf("the positive control did not perform a lookup and a forwarded call: %+v", calls)
	}
}

// TestTwoAccountsInOneRequestAreRefused: a request that names two accounts - a GraphQL literal
// owner and a variable owner, or a header and a path - is refused 400 GITHUB_ACCOUNTS_MIXED naming
// both, and nothing is sent: one call goes under one installation.
// If this test fails because it is brittle, delete it.
func TestTwoAccountsInOneRequestAreRefused(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	for _, row := range []struct {
		name, method, path, body string
		headers                  []string
	}{
		{"a literal owner and a variable owner", http.MethodPost, "/graphql", graphQL(`query($owner:String!){repository(owner:"acme",name:"a"){id}}`, `{"owner":"beta"}`), nil},
		{"a header and a path", http.MethodGet, "/repos/beta/b", "", []string{"Cipher-Repository", "acme/a"}},
	} {
		answer, body := rr.call(row.method, row.path, row.body, rr.holder(routedApp, "acme"), row.headers...)
		checkRefused(t, rr.rig, row.name, answer, body, http.StatusBadRequest, refusedMixed, "acme", "beta")
	}
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("the stand saw %+v; want nothing", calls)
	}
}

// TestRESTPathAndHeaderChooseTheAccount: the account a REST call names is its path's - a
// repository's, an organization's or a user's, a repository's id, which GitHub is asked for, or a
// search's repo: qualifier - or the Cipher-Repository header's, which the service never sees,
// whichever account's placeholder the call carries; a call that names none is refused 400
// GITHUB_ACCOUNT_UNNAMED.
// If this test fails because it is brittle, delete it.
func TestRESTPathAndHeaderChooseTheAccount(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	carried := 0
	for _, row := range []struct {
		name, path, held, account, source string
		headers                           []string
		installation                      int64
	}{
		{"a repository's path", "/repos/beta/b", rr.holder(routedApp, "acme"), "beta", "path", nil, 7002},
		{"the header on a path that names none", "/rate_limit", rr.holder(routedApp, "beta"), "acme", "header", []string{"Cipher-Repository", "acme/a"}, 7001},
		{"an organization's path", "/orgs/beta", rr.holder(routedApp, "acme"), "beta", "path", nil, 7002},
		{"a user's path", "/users/acme/repos", rr.holder(routedApp, "beta"), "acme", "path", nil, 7001},
		{"a repository's id", "/repositories/1900000202", rr.holder(routedApp, "acme"), "beta", "path", nil, 7002},
		{"a search's repo: qualifier", "/search/issues?q=repo:beta/b+is:pr", rr.holder(routedApp, "acme"), "beta", "search", nil, 7002},
	} {
		sent := len(rr.requests())
		answer, body := rr.call(http.MethodGet, row.path, "", row.held, row.headers...)
		if answer.StatusCode == http.StatusBadRequest || answer.StatusCode == http.StatusForbidden {
			t.Errorf("%s: answered %d %s; want it carried", row.name, answer.StatusCode, body)
			continue
		}
		carried++
		seen := rr.requests()[sent:]
		last := seen[len(seen)-1]
		if got, want := last.Header.Get("Authorization"), "token "+rr.tokens[row.account]; got != want || last.Header.Get("Cipher-Repository") != "" {
			t.Errorf("%s: the service saw Authorization %q and Cipher-Repository %q; want %q and no such header", row.name, got, last.Header.Get("Cipher-Repository"), want)
		}
		checkAccountLine(t, row.name, rr.logs.callsAtLeast(t, carried)[carried-1], routedApp, requests.GitHubSlot(row.account), row.account, row.source, row.installation)
	}
	before := len(rr.stand.Calls())
	answer, body := rr.call(http.MethodGet, "/rate_limit", "", rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "a path that names no account", answer, body, http.StatusBadRequest, refusedUnnamed, "-R OWNER/REPO", "Cipher-Repository: OWNER/REPO")
	if calls := rr.standCalls(before); len(calls) != 0 {
		t.Errorf("the refused call reached the stand: %+v", calls)
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubRepositoryLookupStaysInsideBoundApp(t *testing.T) {
	rr := newRoutedRig(t, routedStand(),
		appGrant(routedApp, "acme"),
		appGrant(routedOther, "beta"))
	acme, beta := rr.holder(routedApp, "acme"), rr.holder(routedOther, "beta")
	node := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 1900000202, 4)+`"}`)

	answer, body := rr.call(http.MethodPost, "/graphql", node, acme)
	checkRefused(t, rr.rig, "beta node with acme's App", answer, body, http.StatusBadRequest, refusedUnknown, "1900000202")
	calls := rr.standCalls(0)
	if len(calls) != 1 || calls[0].Path != "/repositories/1900000202" || calls[0].Installation != 7001 || calls[0].Status != http.StatusNotFound {
		t.Fatalf("the stand saw %+v; want one 404 lookup with installation 7001 and no retry under the other App", calls)
	}

	answer, body = rr.call(http.MethodGet, "/repos/beta/b", "", acme)
	checkRefused(t, rr.rig, "beta path with acme's App", answer, body, http.StatusForbidden, refusedNotServed, "beta/b")
	if calls := rr.standCalls(1); len(calls) != 0 {
		t.Fatalf("the refused REST call reached the stand: %+v", calls)
	}

	answer, body = rr.call(http.MethodPost, "/graphql", node, beta)
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"data":{"node":{`) {
		t.Fatalf("the same node with beta's explicit App answered %d %s; want 200 and a node", answer.StatusCode, body)
	}
	calls = rr.standCalls(1)
	if len(calls) != 2 || calls[0].Path != "/repositories/1900000202" || calls[0].Installation != 7002 ||
		calls[1].Path != "/graphql" || calls[1].Installation != 7002 {
		t.Fatalf("the explicitly authorized App's calls were %+v; want one lookup and one GraphQL read, both using installation 7002", calls)
	}
}

// TestRepositoryOwnerIsLookedUpOncePerPod: the owner GitHub answers for a repository id is held by
// the pod, so a second call naming the same node id asks GitHub nothing; an id nobody could read
// is not held, and each call naming it asks again.
func TestRepositoryOwnerIsLookedUpOncePerPod(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	held := rr.holder(routedApp, "acme")
	read := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 7)+`"}`)
	unknown := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 999, 7)+`"}`)
	for range 2 {
		if answer, body := rr.call(http.MethodPost, "/graphql", read, held); answer.StatusCode != http.StatusOK {
			t.Fatalf("the node read answered %d %s; want 200", answer.StatusCode, body)
		}
		answer, body := rr.call(http.MethodPost, "/graphql", unknown, held)
		checkRefused(t, rr.rig, "a node of a repository nobody reads", answer, body, http.StatusBadRequest, refusedUnknown, "999")
	}
	lookups := map[string]int{}
	for _, call := range rr.standCalls(0) {
		if strings.HasPrefix(call.Path, "/repositories/") {
			lookups[call.Path]++
		}
	}
	if lookups["/repositories/101"] != 1 || lookups["/repositories/999"] != 2 {
		t.Errorf("the stand was asked %v; want /repositories/101 once and /repositories/999 at each call", lookups)
	}
}

// TestAnOwnerAnswerIsReusedOnlyForTheTokenGitHubShowedItTo: the pod holds a repository's owner for
// the token GitHub answered the lookup under, not for the secret's name: one grant's acme token
// reads acme/a, and a second grant of the same name whose acme slot holds a token that does not -
// a narrower target's - names acme/a's pull request by id and is refused
// GITHUB_REPOSITORY_UNKNOWN, as GitHub's 404 to its own token says, and is never told acme/a's
// name. The named revert: proxy-owner-cache-by-secret-name.
func TestAnOwnerAnswerIsReusedOnlyForTheTokenGitHubShowedItTo(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	enqueue := enqueueByID(proxyrulestest.GitHubNodeID("PR", 101, 7))
	if answer, body := rr.call(http.MethodPost, "/graphql", enqueue, rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the first grant's enqueue answered %d %s; want 200", answer.StatusCode, body)
	}
	const narrowGrant = "grant-00000009"
	narrow := placeholder.Prefix + "narrowgrantnarrowgrantnarrowgran"
	slot := requests.GitHubSlot("acme")
	conn := testConnection()
	conn.GrantID = narrowGrant
	conn.Names = map[string]requests.AirlockGrantName{routedApp: {Type: "github-app", Slots: map[string]string{slot: narrow}}}
	rr.grants.setConnection(narrow, conn)
	rr.grants.setValues(narrowGrant, map[string]requests.AirlockSecret{routedApp: {
		Type: "github-app", GitHubValue: githubname.ValueInstallations,
		Slots:        map[string]string{slot: rr.stand.InstallationToken("upstream")},
		GitHubScopes: map[string]secrets.TokenScope{slot: {Account: "acme", InstallationID: 7001}},
	}})
	answer, body := rr.do(rr.clientAt(rr.addr, narrow), http.MethodPost, "https://"+boundHost+"/graphql", enqueue, "Authorization", "token "+narrow)
	checkRefused(t, rr.rig, "the narrower grant's enqueue", answer, body, http.StatusBadRequest, refusedUnknown)
	if strings.Contains(body, "acme/a") {
		t.Errorf("the narrower grant was answered %q; want acme/a's name kept from it", body)
	}
}

// TestANodeIDOfAnotherAccountBesideANamedOneIsRefused: a request's names, its node ids among them,
// must all be one account (plan D4), so a GraphQL call that names acme/a and also carries the node
// id of beta's pull request is refused GITHUB_ACCOUNTS_MIXED naming both accounts, and nothing of
// it reaches GitHub but the owner lookup; it is not sent under acme, the account it spells. The
// control: acme/a beside the node id of acme's own pull request goes under acme. The named revert:
// proxy-account-node-ids-only-unnamed, which reads node ids only when nothing else names an
// account.
func TestANodeIDOfAnotherAccountBesideANamedOneIsRefused(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	both := `query($id:ID!){repository(owner:"acme",name:"a"){id} node(id:$id){id}}`
	answer, body := rr.call(http.MethodPost, "/graphql", graphQL(both, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 1900000202, 4)+`"}`), held)
	checkRefused(t, rr.rig, "acme/a beside beta's pull request", answer, body, http.StatusBadRequest, refusedMixed, "acme", "beta")
	for _, call := range rr.standCalls(0) {
		if call.Path == "/graphql" {
			t.Errorf("the stand saw %+v; want the mixed call refused before GitHub", call)
		}
	}
	answer, body = rr.call(http.MethodPost, "/graphql", graphQL(both, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 7)+`"}`), held)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("acme/a beside acme's own pull request answered %d %s; want 200", answer.StatusCode, body)
	}
	checkAccountLine(t, "acme/a beside acme's pull request", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("acme"), "acme", "graphql", 7001)
}

// TestAnOwnerLookupWritesItsOwnCallLine: each GET /repositories/{id} the proxy sends GitHub to read
// a repository's owner is a call GitHub counts against an installation, so it writes the call line
// every carried call writes, marked owner_lookup, naming the secret, the slot and the installation
// it was sent under, the path and GitHub's status: here acme's lookup of beta's repository, answered
// 404, then beta's, answered 200, before the call's own line. The named revert:
// proxy-owner-lookup-unlogged.
func TestAnOwnerLookupWritesItsOwnCallLine(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	if answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID(proxyrulestest.GitHubNodeID("PR", 1900000202, 4)), rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the enqueue answered %d %s; want 200", answer.StatusCode, body)
	}
	lookups := rr.logs.ownerLookupsAtLeast(t, 2)
	for i, want := range []struct {
		account      string
		installation int64
		status       int64
	}{{"acme", 7001, http.StatusNotFound}, {"beta", 7002, http.StatusOK}} {
		got := lookups[i].fields
		if got["secret"] != routedApp || got["slot"] != requests.GitHubSlot(want.account) || got["installation"] != want.installation ||
			got["path"] != "/repositories/1900000202" || got["method"] != http.MethodGet || got["upstream_status"] != want.status || got["owner_lookup"] != true {
			t.Errorf("owner lookup %d logged %v; want %s's slot and installation %d, GET /repositories/1900000202 answered %d", i, got, want.account, want.installation, want.status)
		}
	}
	checkAccountLine(t, "the enqueue", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("beta"), "beta", "node-id", 7002)
}

// A stored-token grant does not need installation binding, but it can still
// publish to GitHub. No part of a GraphQL POST can be sent before the proxy
// knows whether it is a read or a write.
func TestUnroutedGraphQLBodyIsClassifiedBeforeForwarding(t *testing.T) {
	for _, row := range []struct {
		name, body string
		status     int
		check      bool
	}{
		{"query", `{"query":"query { viewer { login } }"}`, http.StatusOK, false},
		{"mutation", `{"query":"mutation { addComment(input:{subjectId:\"unknown\",body:\"fixture-marker\"}) {clientMutationId} }"}`, http.StatusForbidden, true},
		{"unknown", `{"query":"query { viewer { login } }"`, http.StatusBadRequest, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			checked := make(chan string, 1)
			r := newRuledRig(t, proxyrules.Rules{
				Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost}, "authorization")},
				Names: []proxyrules.Binding{swapBinding(workerName, "github")},
			}, Options{GitHubAPIHost: boundHost, GitHubWriteCheck: func(_ context.Context, write GitHubWrite) (bool, error) {
				checked <- string(write.Body)
				return false, nil
			}})
			dialed := make(chan struct{})
			var once sync.Once
			r.holdDial = func(ctx context.Context) context.Context {
				once.Do(func() { close(dialed) })
				return ctx
			}
			body, writer := io.Pipe()
			defer body.Close()
			early := make(chan bool, 1)
			go func() {
				defer writer.Close()
				_, _ = io.WriteString(writer, row.body[:len(row.body)-1])
				select {
				case <-dialed:
					early <- true
				case <-time.After(200 * time.Millisecond):
					early <- false
				}
				_, _ = io.WriteString(writer, row.body[len(row.body)-1:])
			}()
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+boundHost+"/graphql", body)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+workerPlaceholder)
			answer, err := r.client(workerPlaceholder).Do(request)
			if err != nil {
				t.Fatalf("the GraphQL call through the proxy: %v", err)
			}
			_ = answer.Body.Close()
			if <-early {
				t.Error("the proxy dialed GitHub before it could classify the complete request")
			}
			if answer.StatusCode != row.status {
				t.Errorf("GraphQL call answered %d; want %d", answer.StatusCode, row.status)
			}
			if sent := r.requests(); row.status == http.StatusOK {
				if len(sent) != 1 || sent[0].Body != row.body {
					t.Error("GitHub did not receive the original query bytes")
				}
			} else if len(sent) != 0 {
				t.Error("the proxy sent an unchecked write or unknown operation to GitHub")
			}
			select {
			case got := <-checked:
				if !row.check || got != row.body {
					t.Error("checker ran on the wrong operation or received incomplete bytes")
				}
			default:
				if row.check {
					t.Error("checker did not run on the mutation")
				}
			}
		})
	}
}

// The installation that sees a public repository in a lookup need not own that repository.
// A read under the wrong installation would bypass the account binding.
func TestOwnerComesFromTheAnswerNotFromWhoCouldReadIt(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "upstream"))
	read := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("I", 303, 5)+`"}`)
	answer, body := rr.call(http.MethodPost, "/graphql", read, rr.holder(routedApp, "acme"))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the node read answered %d %s; want 200", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	if len(calls) != 2 || calls[0].Path != "/repositories/303" || calls[0].Installation != 7001 || calls[0].Status != http.StatusOK ||
		calls[1].Path != "/graphql" || calls[1].Installation != 7003 {
		t.Fatalf("the stand saw %+v; want the lookup under installation 7001 and the read under 7003", calls)
	}
	checkAccountLine(t, "the node read", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("upstream"), "upstream", "node-id", 7003)
}

// If this test fails because it is brittle, delete it.
func TestBoundAppGraphQLQueryAllowRejectsMutationAndBatch(t *testing.T) {
	app := appGrant(routedApp, "acme")
	app.allow = []proxyrules.Allow{
		{Method: http.MethodGet, PathPrefix: "/repos/"},
		{Method: http.MethodPost, PathPrefix: "/graphql", Operation: proxyrules.OperationQuery},
	}
	rr := newRoutedRig(t, routedStand(), app)
	held := rr.holder(routedApp, "acme")
	const repo = `repository(owner:"acme",name:"a"){id}`
	for _, row := range []struct{ body, why string }{
		{graphQL(`mutation { createIssue(input:{title:"x"}){issue{id}} }`, `{}`), "a mutation"},
		{graphQL(`query A{`+repo+`} query B{`+repo+`}`, `{}`), "2 operations"},
		{`[` + graphQL(`{`+repo+`}`, `{}`) + `]`, "no GraphQL request"},
		{graphQL(`{`+repo+`}`, `{}`) + strings.Repeat(" ", maxGraphQLBody), "no GraphQL request"},
	} {
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, held, "Cipher-Repository", "acme/a")
		checkRefused(t, rr.rig, row.why, answer, body, http.StatusForbidden, codeNotAllowed, row.why)
	}
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Fatalf("the refused operations reached the GitHub stand: %+v", calls)
	}
	query := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 4)+`"}`)
	answer, body := rr.call(http.MethodPost, "/graphql", query, held)
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"data":{"node":{`) {
		t.Fatalf("the query answered %d %s; want 200 and the pull request node", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	if len(calls) != 2 || calls[0].Path != "/repositories/101" || calls[0].Installation != 7001 ||
		calls[1].Path != "/graphql" || calls[1].Installation != 7001 {
		t.Fatalf("the allowed query produced %+v; want one lookup and one GraphQL call with installation 7001", calls)
	}
}

// If this test fails because it is brittle, delete it.
func TestGraphQLPolicyRefusesBeforeRepositoryLookup(t *testing.T) {
	queryApp, restApp := appGrant(routedApp, "acme"), appGrant(routedOther, "acme")
	queryApp.allow = []proxyrules.Allow{{Method: http.MethodPost, PathPrefix: "/graphql", Operation: proxyrules.OperationQuery}}
	restApp.allow = []proxyrules.Allow{{Method: http.MethodGet, PathPrefix: "/repos/"}}
	rr := newRoutedRig(t, routedStand(), queryApp, restApp)
	knownID := proxyrulestest.GitHubNodeID("PR", 101, 4)
	query := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+knownID+`"}`)
	for _, row := range []struct{ name, holder, request, reason string }{
		{"query on a REST-only App", rr.holder(routedOther, "acme"), query, "not allowed by the profile's rule"},
		{"mutation for a known repository", rr.holder(routedApp, "acme"), enqueueByID(knownID), "not allowed by rule: its allow admits it by rows of the GraphQL operation query alone, and its document holds a mutation"},
		{"mutation for an unknown repository", rr.holder(routedApp, "acme"), enqueueByID(proxyrulestest.GitHubNodeID("PR", 999, 4)), "not allowed by rule: its allow admits it by rows of the GraphQL operation query alone, and its document holds a mutation"},
	} {
		answer, body := rr.call(http.MethodPost, "/graphql", row.request, row.holder)
		checkRefused(t, rr.rig, row.name, answer, body, http.StatusForbidden, codeNotAllowed, row.reason)
	}
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("GraphQL policy refused requests after upstream calls: %+v; want zero", calls)
	}
	answer, body := rr.call(http.MethodPost, "/graphql", query, rr.holder(routedApp, "acme"))
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"data":{"node":{`) {
		t.Fatalf("allowed query answered %d %q; want 200 and the node", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	if len(calls) != 2 || calls[0].Method != http.MethodGet || calls[0].Path != "/repositories/101" || calls[0].Installation != 7001 ||
		calls[1].Method != http.MethodPost || calls[1].Path != "/graphql" || calls[1].Installation != 7001 {
		t.Errorf("stand saw %+v; want one lookup and one allowed request under installation 7001", calls)
	}
}

// TestManyNodeIDsAreRefusedUnasked: each repository a call names by node id is one owner lookup at
// GitHub under the bound App, spent from its installations' budgets, so a call naming more
// than eight of them is refused 400 GITHUB_ACCOUNT_UNNAMED before any lookup, saying to send fewer
// in one call. A Cipher-Repository header beside them changes nothing: node ids are names beside
// every other name (plan D4), so they would all be looked up. The named revert:
// proxy-account-node-ids-unbounded.
// If this test fails because it is brittle, delete it.
func TestManyNodeIDsAreRefusedUnasked(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	var ids []string
	for repository := range int64(9) {
		ids = append(ids, `"`+proxyrulestest.GitHubNodeID("PR", 1000+repository, 1)+`"`)
	}
	body := graphQL(`query($ids:[ID!]!){nodes(ids:$ids){id}}`, `{"ids":[`+strings.Join(ids, ",")+`]}`)
	for _, headers := range [][]string{nil, {"Cipher-Repository", "acme/a"}} {
		answer, text := rr.call(http.MethodPost, "/graphql", body, rr.holder(routedApp, "acme"), headers...)
		checkRefused(t, rr.rig, fmt.Sprintf("nine repositories by node id with the headers %q", headers), answer, text, http.StatusBadRequest, refusedUnnamed, "more than 8", "at most 8")
	}
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("the stand saw %+v; want no lookup and no call", calls)
	}
}

// TestANodeIDOfATypeHoldingNoRepositoryNamesNone: only a node id of a type GitHub keeps inside one
// repository holds that repository's id as the second number of its array. A ProjectV2's
// (PVT_kwDO…), a project item's, a team's or an organization's array holds an owner's or a
// project's number there, which may be some repository's id too: read as one, it would send the
// call under whatever account that repository is of, a guess. So a call that names its object
// only by such an id names nothing (GITHUB_ACCOUNT_UNNAMED) and nothing is asked of GitHub, here
// though its second number is acme/a's id; beside a pull request's id the pull request decides.
// The named revert: proxy-node-id-any-type, which reads every array of three.
// If this test fails because it is brittle, delete it.
func TestANodeIDOfATypeHoldingNoRepositoryNamesNone(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	project := proxyrulestest.GitHubNodeID("PVT", 101, 9)
	answer, body := rr.call(http.MethodPost, "/graphql", graphQL(`query($p:ID!){node(id:$p){id}}`, `{"p":"`+project+`"}`), held)
	checkRefused(t, rr.rig, "a project's node id alone", answer, body, http.StatusBadRequest, refusedUnnamed, "Cipher-Repository: OWNER/REPO")
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Fatalf("the stand saw %+v; want no lookup and no call for a project's id", calls)
	}
	pull := proxyrulestest.GitHubNodeID("PR", 1900000202, 4)
	answer, body = rr.call(http.MethodPost, "/graphql", graphQL(`query($p:ID!,$c:ID!){p:node(id:$p){id} c:node(id:$c){id}}`, `{"p":"`+project+`","c":"`+pull+`"}`), held)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("a project's id beside beta/b's pull request's answered %d %s; want 200", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	for _, call := range calls {
		if call.Path == "/repositories/101" {
			t.Errorf("the stand was asked %s; want the project's id never read as a repository's", call.Path)
		}
	}
	if last := calls[len(calls)-1]; last.Path != "/graphql" || last.Installation != 7002 {
		t.Errorf("the stand saw %+v last; want the call under beta's installation 7002", last)
	}
}

// TestOnlyRepositoryScopedNodeIDsNameARepository: repositoryIDOfNodeID reads the repository of the
// types GitHub keeps inside one repository, in the array [0, repository, object], and of R_'s
// [0, repository]; every other type names none whatever its array holds.
func TestOnlyRepositoryScopedNodeIDsNameARepository(t *testing.T) {
	for _, kind := range []string{"PR", "PRR", "PRRC", "PRRT", "I", "IC", "LA", "MI", "CR", "CS", "RE", "RA", "WFR", "D", "DC", "CC"} {
		if got, ok := repositoryIDOfNodeID(proxyrulestest.GitHubNodeID(kind, 1900000202, 3)); !ok || got != 1900000202 {
			t.Errorf("repositoryIDOfNodeID of a %s_ id = %d, %t; want 1900000202", kind, got, ok)
		}
	}
	if got, ok := repositoryIDOfNodeID(proxyrulestest.GitHubRepositoryNodeID(1900000202)); !ok || got != 1900000202 {
		t.Errorf("repositoryIDOfNodeID of an R_ id = %d, %t; want 1900000202", got, ok)
	}
	for _, kind := range []string{"PVT", "PVTI", "PVTF", "T", "U", "O", "BOT", "A", "E", "MDE", "PRX"} {
		if got, ok := repositoryIDOfNodeID(proxyrulestest.GitHubNodeID(kind, 1900000202, 3)); ok {
			t.Errorf("repositoryIDOfNodeID of a %s_ id = %d; want none: a %s_ array holds no repository", kind, got, kind)
		}
	}
}

// TestAnOwnerLookupGitHubDidNotAnswerIsNoUnknownRepository: GITHUB_REPOSITORY_UNKNOWN says that
// every installation of the bound App was shown nothing (404). A lookup answered otherwise
// token of the stand ended - says nothing of whose the repository is, so the call is answered 502
// UPSTREAM_UNREACHABLE naming what GitHub said, is sent nowhere, and the answer is not held. The
// named revert: proxy-account-lookup-failure-unknown.
// If this test fails because it is brittle, delete it.
func TestAnOwnerLookupGitHubDidNotAnswerIsNoUnknownRepository(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	rr.stand.EndTokens()
	read := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 7)+`"}`)
	answer, body := rr.call(http.MethodPost, "/graphql", read, rr.holder(routedApp, "acme"))
	if answer.StatusCode != http.StatusBadGateway || !strings.Contains(body, "repository id 101") || !strings.Contains(body, "401") {
		t.Fatalf("the node read answered %d %q; want 502 naming repository id 101 and GitHub's 401", answer.StatusCode, body)
	}
	if refusals := rr.logs.refusals(); len(refusals) != 0 {
		t.Errorf("the proxy logged the refusals %v; want none: GitHub not answering is no refusal of the call", refusals)
	}
	calls := rr.standCalls(0)
	if len(calls) != 1 || calls[0].Path != "/repositories/101" || calls[0].Status != http.StatusUnauthorized {
		t.Errorf("the stand saw %+v; want the one lookup answered 401 and no read", calls)
	}
}

// TestTheTokenIsTheAccountsThePathNames: on an API host, /repos/{owner}/..., /orgs/{owner} and
// /users/{owner} name the account, compared without regard to case, as GitHub compares logins. A
// path that names an account the github-app name holds a slot of gets that account's token
// whichever placeholder the request carries; a path that names none is refused 400
// GITHUB_ACCOUNT_UNNAMED, and one that names an account the name holds no slot of 403
// GITHUB_REPOSITORY_NOT_SERVED, rather than either going out with the carried placeholder's
// token. git's /{owner}/{repo} is no account on an API host. The line names the slot whose token
// went to the service. The named revert: proxy-account-from-placeholder (the token of the carried
// placeholder's account alone).
func TestTheTokenIsTheAccountsThePathNames(t *testing.T) {
	r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
	r.useGitHubAppGrant()
	carried := 0
	for _, row := range []struct {
		path, carried, token, slot, account, code string
		status                                    int
	}{
		{"/repos/zed/widget", workerPlaceholder, githubZedToken, githubZedSlot, "zed", "", http.StatusOK},
		{"/repos/zed/widget/pulls/7", workerPlaceholder, githubZedToken, githubZedSlot, "zed", "", http.StatusOK},
		{"/orgs/zed", workerPlaceholder, githubZedToken, githubZedSlot, "zed", "", http.StatusOK},
		{"/users/zed/repos", workerPlaceholder, githubZedToken, githubZedSlot, "zed", "", http.StatusOK},
		{"/repos/ZED/widget", workerPlaceholder, githubZedToken, githubZedSlot, "zed", "", http.StatusOK},
		{"/repos/acme/widget", githubZedHolder, githubAcmeToken, githubAcmeSlot, "acme", "", http.StatusOK},
		{"/graphql", workerPlaceholder, "", "", "", refusedUnnamed, http.StatusBadRequest},
		{"/graphql", githubZedHolder, "", "", "", refusedUnnamed, http.StatusBadRequest},
		{"/user", githubZedHolder, "", "", "", refusedUnnamed, http.StatusBadRequest},
		{"/repos/nobody/widget", githubZedHolder, "", "", "", refusedNotServed, http.StatusForbidden},
		{"/repos", workerPlaceholder, "", "", "", refusedUnnamed, http.StatusBadRequest},
		{"/zed/widget.git/info/refs", workerPlaceholder, "", "", "", refusedUnnamed, http.StatusBadRequest},
	} {
		sent := len(r.requests())
		answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+row.path, "Authorization", "Bearer "+row.carried)
		if row.code != "" {
			checkRefused(t, r, row.path+" with "+carriedSlot(row.carried)+"'s placeholder", answer, body, row.status, row.code)
			if len(r.requests()) != sent {
				t.Errorf("%s: the refused call reached the service", row.path)
			}
			continue
		}
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("%s answered %d %q; want 200", row.path, answer.StatusCode, body)
		}
		carried++
		if got, want := r.requests()[sent].Header.Get("Authorization"), "Bearer "+row.token; got != want {
			t.Errorf("%s with %s's placeholder: the service saw Authorization %q; want %q", row.path, carriedSlot(row.carried), got, want)
		}
		checkAccountLine(t, row.path, r.logs.callsAtLeast(t, carried)[carried-1], workerName, row.slot, row.account, "path", 0)
	}
}

// TestTheChooserFoldsAGitHubOwnerAsGitHubSlotDoes: an account the request names is read with the
// same ASCII-only fold the release wrote its slot with (requests.GitHubSlot). A request for
// KELVIN-ORG reaches the held ASCII installation, while U+212A KELVIN SIGN is not an ASCII K and
// names no held installation, so that request is refused 403 GITHUB_REPOSITORY_NOT_SERVED. The
// latter fails if the chooser folds with strings.ToLower instead.
func TestTheChooserFoldsAGitHubOwnerAsGitHubSlotDoes(t *testing.T) {
	const kelvinToken = "ghs_the-real-kelvin-installation-token"
	slot := requests.GitHubSlot("kelvin-org")
	r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
	conn := testConnection()
	conn.Names = map[string]requests.AirlockGrantName{workerName: {Type: "github-app", Slots: map[string]string{slot: workerPlaceholder}}}
	r.grants.setConnection(workerPlaceholder, conn)
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{workerName: {Type: "github-app", Slots: map[string]string{slot: kelvinToken}}})
	client := r.client(workerPlaceholder)
	answer, body := r.get(client, "https://"+boundHost+"/repos/KELVIN-ORG/widget", "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusOK || len(r.requests()) != 1 || r.requests()[0].Header.Get("Authorization") != "Bearer "+kelvinToken {
		t.Fatalf("KELVIN-ORG answered %d %q; want 200 with kelvin-org's token", answer.StatusCode, body)
	}
	answer, body = r.get(client, "https://"+boundHost+"/repos/\u212aELVIN-ORG/widget", "Authorization", "Bearer "+workerPlaceholder)
	checkRefused(t, r, "U+212A KELVIN SIGN", answer, body, http.StatusForbidden, refusedNotServed)
	if len(r.requests()) != 1 {
		t.Errorf("the KELVIN SIGN request reached the service")
	}
}

// TestARenewedGitHubGrantsEndedPlaceholderIsRefused: a role's GitHub grant is renewed, its
// connections open with the new grant's placeholder, and gh still sends the ended grant's
// placeholder of the same name, from a configuration written before the renewal. No live grant
// swaps that placeholder, so the request is refused, the service sees nothing, and the line names
// the ended grant; the new grant's placeholder on the same connection is swapped, the control.
// If this test fails because it is brittle, delete it.
func TestARenewedGitHubGrantsEndedPlaceholderIsRefused(t *testing.T) {
	const endedGrant = "grant-00000007"
	ended := placeholder.Prefix + "renewedrenewedrenewedrenewedrene"
	r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
	r.useGitHubAppGrant()
	r.grants.setConnection(ended, requests.AirlockConnection{
		GrantID: endedGrant, EnrollmentID: testEnrollID, RequestID: "request-00000007", Issue: testIssue,
		Names: map[string]requests.AirlockGrantName{workerName: {Type: "github-app", Slots: map[string]string{githubAcmeSlot: ended}}},
	})
	r.grants.refuseConnection(ended, requests.ErrGrantNotLive)
	client := r.client(workerPlaceholder)

	answer, body := r.get(client, "https://"+boundHost+"/repos/acme/widget", "Authorization", "token "+ended)
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "placeholder") {
		t.Fatalf("the ended grant's placeholder answered %d %q; want 403 naming the placeholder left after the swap", answer.StatusCode, body)
	}
	if refusals := r.logs.refusals(); len(refusals) != 1 || refusals[0].fields["code"] != codePlaceholderLeft || refusals[0].fields["placeholder_grant"] != endedGrant {
		t.Fatalf("the refusal logged %v; want one line coded %s naming %s", refusals, codePlaceholderLeft, endedGrant)
	}
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the service saw %d request(s); want none", len(seen))
	}

	r.get(client, "https://"+boundHost+"/repos/acme/widget", "Authorization", "token "+workerPlaceholder)
	if seen := r.requests(); len(seen) != 1 || seen[0].Header.Get("Authorization") != "token "+githubAcmeToken {
		t.Fatalf("the live grant's placeholder reached the service as %v; want acme's token swapped in", seen)
	}
}

// TestGitsPathNamesTheAccountOnGitHub: on github.com, git's /{owner}/{repo} names the account, and
// git sends its token as the password of a Basic credential, which the swap reaches inside. A path
// of one segment names no repository, and is refused 400 GITHUB_ACCOUNT_UNNAMED; an account the
// name holds no slot of is refused 403 GITHUB_REPOSITORY_NOT_SERVED.
func TestGitsPathNamesTheAccountOnGitHub(t *testing.T) {
	r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
	r.useGitHubAppGrant()
	git := r.serveGitHost()
	carried := 0
	for _, row := range []struct {
		path, carried, token, account, code string
		status                              int
	}{
		{"/zed/widget.git/info/refs", workerPlaceholder, githubZedToken, "zed", "", http.StatusOK},
		{"/zed/widget/git-upload-pack", workerPlaceholder, githubZedToken, "zed", "", http.StatusOK},
		{"/Zed/widget.git/info/refs", workerPlaceholder, githubZedToken, "zed", "", http.StatusOK},
		{"/acme/widget.git/info/refs", githubZedHolder, githubAcmeToken, "acme", "", http.StatusOK},
		{"/zed", workerPlaceholder, "", "", refusedUnnamed, http.StatusBadRequest},
		{"/nobody/widget.git/info/refs", githubZedHolder, "", "", refusedNotServed, http.StatusForbidden},
	} {
		sent := len(git.Requests())
		answer, body := r.get(r.client(workerPlaceholder), "https://"+gitHost+row.path, "Authorization", gitBasic(row.carried))
		if row.code != "" {
			checkRefused(t, r, row.path, answer, body, row.status, row.code)
			if len(git.Requests()) != sent {
				t.Errorf("%s: the refused call reached github.com", row.path)
			}
			continue
		}
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("%s answered %d %q; want 200", row.path, answer.StatusCode, body)
		}
		carried++
		if got, want := git.Requests()[sent].Header.Get("Authorization"), gitBasic(row.token); got != want {
			t.Errorf("%s with %s's placeholder: github.com saw Authorization %q; want %q", row.path, carriedSlot(row.carried), got, want)
		}
		checkAccountLine(t, row.path, r.logs.callsAtLeast(t, carried)[carried-1], workerName, requests.GitHubSlot(row.account), row.account, "path", 0)
	}
}

func TestPublicGitHubWriteScreen(t *testing.T) {
	for _, row := range []struct {
		name, path, body string
		allowed          bool
	}{
		{"denied", "/repos/zed/widget/issues/planted-test-marker", `{"title":"example", "body":"planted-test-marker"}`, false},
		{"permitted", "/repos/zed/widget/issues", "{ \"title\": \"example\", \"body\": \"plain\\u0020text\" }\n", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			checked := make(chan GitHubWrite, 1)
			r := newRuledRig(t, githubRules(), Options{
				GitHubAPIHost: boundHost,
				GitHubWriteCheck: func(_ context.Context, write GitHubWrite) (bool, error) {
					checked <- write
					return !strings.Contains(string(write.Body), "planted-test-marker"), nil
				},
			})
			r.useGitHubAppGrant()
			r.answerWith(func(w http.ResponseWriter, req *http.Request, _ proxyrulestest.Request) bool {
				if req.Method == http.MethodGet && req.URL.Path == "/repos/zed/widget" {
					_, _ = io.WriteString(w, `{"full_name":"zed/widget","private":false,"visibility":"public"}`)
					return true
				}
				if req.Method == http.MethodGet && req.URL.Path == "/repos/zed/spoofed" {
					_, _ = io.WriteString(w, `{"full_name":"zed/spoofed","private":true,"visibility":"private"}`)
					return true
				}
				return false
			})
			answer, body := r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+row.path, row.body,
				"Authorization", "token "+workerPlaceholder, "Content-Type", "application/json",
				"Cipher-Repository", "zed/spoofed")
			select {
			case got := <-checked:
				if got.Host != boundHost || got.Method != http.MethodPost || got.Path != row.path || got.Repository != "zed/widget" || string(got.Body) != row.body {
					t.Error("checker did not receive the bound route and exact request bytes")
				}
			default:
				t.Error("checker did not run on the GitHub write")
			}
			sent := 0
			for _, got := range r.requests() {
				if got.Method != http.MethodPost {
					continue
				}
				sent++
				if row.allowed && (got.Body != row.body || got.Header.Get("Authorization") != "token "+githubZedToken) {
					t.Error("GitHub did not receive the original bytes and the bound installation token")
				}
			}
			if row.allowed {
				if answer.StatusCode != http.StatusOK || sent != 1 {
					t.Errorf("permitted write answered %d with %d writes sent; want 200 and one write", answer.StatusCode, sent)
				}
			} else {
				if answer.StatusCode != http.StatusForbidden || sent != 0 {
					t.Errorf("denied write answered %d with %d writes sent; want 403 and no write", answer.StatusCode, sent)
				}
				if strings.Contains(body, "planted-test-marker") {
					t.Error("refusal exposed request text")
				}
				for _, entry := range r.logs.refusals() {
					for _, field := range entry.fields {
						if text, ok := field.(string); ok && strings.Contains(text, "planted-test-marker") {
							t.Error("refusal log exposed request text")
						}
					}
				}
			}
		})
	}
}

func TestRevokedGrantCannotForwardAfterGitHubWriteScreening(t *testing.T) {
	started, cancelled, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	defer close(finish)
	r := newRuledRig(t, githubRules(), Options{
		Clock: fakeClock(), GitHubAPIHost: boundHost,
		GitHubWriteCheck: func(ctx context.Context, _ GitHubWrite) (bool, error) {
			close(started)
			select {
			case <-ctx.Done():
				close(cancelled)
				return true, nil
			case <-finish:
				return true, nil
			}
		},
	})
	r.useGitHubAppGrant()
	r.answerWith(func(w http.ResponseWriter, req *http.Request, _ proxyrulestest.Request) bool {
		if req.Method == http.MethodGet && req.URL.Path == "/repos/zed/widget" {
			_, _ = io.WriteString(w, `{"full_name":"zed/widget","private":false,"visibility":"public"}`)
			return true
		}
		return false
	})
	done := r.callInBackground(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+"/repos/zed/widget/issues",
		`{"title":"example"}`, "Authorization", "token "+workerPlaceholder, "Content-Type", "application/json")
	testwait.Receive(t, "the public write checker to start", started)
	r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
	r.fake(t).Advance(2 * watchInterval)
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		finish <- struct{}{}
	}
	got := testwait.Receive(t, "the revoked write to finish", done)
	for _, req := range r.requests() {
		if req.Method == http.MethodPost {
			t.Fatal("revoked GitHub write reached upstream after screening")
		}
	}
	if got.err != nil || got.answer.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("revoked GitHub write returned %+v, want the grant refusal", got)
	}
}

func TestGitHubWriteVisibilityAndDecoding(t *testing.T) {
	const rest = "/repos/zed/widget/issues"
	const content = "/repos/zed/widget/contents/example"
	widget := proxyrulestest.GitHubRepositoryNodeID(303)
	privateIssue := graphQL(ghIssueCreate, `{"input":{"repositoryId":"`+widget+`","title":"marker-test-only"}}`)
	second := proxyrulestest.GitHubNodeID("PR", 304, 7)
	multi := graphQL(`mutation($input:CreateIssueInput!){a:createIssue(input:$input){issue{id}} b:addComment(input:{subjectId:"`+second+`",body:"marker\u{2d}test-only"}){clientMutationId}}`,
		`{"input":{"repositoryId":"`+widget+`","title":"example"}}`)
	for _, row := range []struct {
		name, method, path, body string
		private, noVisibility    bool
		check                    bool
		status                   int
	}{
		{name: "escaped REST value", method: http.MethodPost, path: rest, body: `{"body":"marker\u002dtest-only"}`, check: true, status: http.StatusForbidden},
		{name: "escaped REST query", method: http.MethodPost, path: rest + "?name=marker%2dtest-only", check: true, status: http.StatusForbidden},
		{name: "base64 contents", method: http.MethodPut, path: content, body: `{"message":"example","content":"bWFya2VyLXRlc3Qtb25seQ=="}`, check: true, status: http.StatusForbidden},
		{name: "private REST", method: http.MethodPost, path: rest, body: `{"body":"marker-test-only"}`, private: true, status: http.StatusOK},
		{name: "private nested mutation", method: http.MethodPost, path: "/graphql", body: privateIssue, private: true, status: http.StatusOK},
		{name: "unknown visibility", method: http.MethodPost, path: rest, body: `{"body":"marker-test-only"}`, noVisibility: true, check: true, status: http.StatusForbidden},
		{name: "multi-target mutation", method: http.MethodPost, path: "/graphql", body: multi, private: true, check: true, status: http.StatusForbidden},
		{name: "GraphQL query", method: http.MethodPost, path: "/graphql", body: `{"query":"query { repository(owner:\"zed\",name:\"widget\") { id } }"}`, status: http.StatusOK},
		{name: "duplicate GraphQL operation", method: http.MethodPost, path: "/graphql", body: `{"query":"mutation { addComment(input:{subjectId:\"unknown\",body:\"marker-test-only\"}) { clientMutationId } }","\u0071uery":"query { repository(owner:\"zed\",name:\"widget\") { id } }"}`, status: http.StatusBadRequest},
		{name: "REST read", method: http.MethodGet, path: rest, status: http.StatusOK},
		{name: "malformed payload", method: http.MethodPost, path: rest, body: `{"body":`, status: http.StatusBadRequest},
		{name: "oversized payload", method: http.MethodPost, path: rest, body: `{"body":"` + strings.Repeat("x", maxGraphQLBody) + `"}`, status: http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			checked := make(chan struct{}, 2)
			r := newRuledRig(t, githubRules(), Options{
				GitHubAPIHost: boundHost,
				GitHubWriteCheck: func(_ context.Context, write GitHubWrite) (bool, error) {
					checked <- struct{}{}
					return !strings.Contains(write.Text, "marker-test-only"), nil
				},
			})
			r.useGitHubAppGrant()
			r.answerWith(func(w http.ResponseWriter, req *http.Request, _ proxyrulestest.Request) bool {
				if req.Method != http.MethodGet {
					return false
				}
				switch req.URL.Path {
				case "/repositories/303":
					if req.Header.Get("Authorization") != "Bearer "+githubZedToken {
						w.WriteHeader(http.StatusNotFound)
					} else {
						_, _ = io.WriteString(w, `{"full_name":"zed/widget"}`)
					}
				case "/repositories/304":
					if req.Header.Get("Authorization") != "Bearer "+githubZedToken {
						w.WriteHeader(http.StatusNotFound)
					} else {
						_, _ = io.WriteString(w, `{"full_name":"zed/other"}`)
					}
				case "/repos/zed/widget":
					switch {
					case row.noVisibility:
						w.WriteHeader(http.StatusNotFound)
					case row.private:
						_, _ = io.WriteString(w, `{"id":303,"full_name":"zed/widget","private":true,"visibility":"private"}`)
					default:
						_, _ = io.WriteString(w, `{"full_name":"zed/widget","private":false,"visibility":"public"}`)
					}
				default:
					return false
				}
				return true
			})
			answer, _ := r.do(r.client(workerPlaceholder), row.method, "https://"+boundHost+row.path, row.body,
				"Authorization", "token "+workerPlaceholder, "Content-Type", "application/json")
			if answer.StatusCode != row.status {
				t.Errorf("GitHub call answered %d; want %d", answer.StatusCode, row.status)
			}
			want := 0
			if row.check {
				want = 1
			}
			if got := len(checked); got != want {
				t.Errorf("checker ran %d times; want %d", got, want)
			}
			if row.status != http.StatusOK {
				for _, seen := range r.requests() {
					if seen.Method != http.MethodGet {
						t.Error("a write the proxy refused reached GitHub")
					}
				}
			}
		})
	}
}

// Tests of routing and call records use synthetic writes. Let those fixtures
// reach the stand-in without a deployment's external checker bundle.
func allowFixtureGitHubWrite(context.Context, GitHubWrite) (bool, error) {
	return true, nil
}

func TestGitHubPublicWriteRequiresChecker(t *testing.T) {
	r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
	r.useGitHubAppGrant()
	answer, body := r.do(r.clientAs(r.addr, "agent-secrets+example+example", workerPlaceholder), http.MethodPost,
		"https://"+boundHost+"/repos/zed/widget/issues", `{"title":"fixture"}`,
		"Authorization", "token "+workerPlaceholder, "Content-Type", "application/json")
	if code := answer.Header.Get(codeHeader); answer.StatusCode != http.StatusServiceUnavailable || code != "GITHUB_WRITE_CHECK_REFUSED" {
		t.Errorf("public write without a checker answered %d with code %q; want 503 GITHUB_WRITE_CHECK_REFUSED", answer.StatusCode, code)
	}
	if !strings.Contains(body, "the GitHub public write checker is unavailable") {
		t.Error("answer did not tell the caller the checker was unavailable")
	}
	id := answer.Header.Get("X-Broker-Answer-Id")
	if calls := r.logs.calls(); id == "" || len(calls) != 1 || calls[0].fields["answer_id"] != id || calls[0].fields["allowed"] != false {
		t.Error("the service failure did not record its answer ID and denied outcome")
	}
	for _, seen := range r.requests() {
		if seen.Method != http.MethodGet {
			t.Error("a public write with no checker reached GitHub")
		}
	}
}
