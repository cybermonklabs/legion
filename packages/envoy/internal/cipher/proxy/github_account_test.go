// packages/envoy/internal/cipher/proxy/github_account_test.go
//
// The rows about which secret, and which installation of it, a GitHub call is sent with. The one
// chooser (chooseGitHubAccount) reads the account from the request alone - the Cipher-Repository
// header, the REST path, the GraphQL names, a search's qualifiers, and, only where none of those
// names one, the repository of each node id, which it asks GitHub for - and hands the call to the
// one routed secret of the grant whose serves covers that repository, or refuses it by name. It
// never reads the account of the placeholder the call carries. A github-app name of no serves (a
// non-routed installations name) is chosen over alone, serving each account it holds a slot of.
// Every row runs under both protocols (TestMain).
package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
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
	refusedUnnamed     = "GITHUB_ACCOUNT_UNNAMED"
	refusedMixed       = "GITHUB_ACCOUNTS_MIXED"
	refusedUnknown     = "GITHUB_REPOSITORY_UNKNOWN"
	refusedNotServed   = "GITHUB_REPOSITORY_NOT_SERVED"
	refusedServedTwice = "GITHUB_REPOSITORY_SERVED_TWICE"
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

// The names of the routed grants below: two Apps, a token, and a github-app name of no serves.
const (
	routedApp    = "GITHUB_APP_TEST"
	routedOther  = "GITHUB_APP_OTHER"
	routedPublic = "GITHUB_PUBLIC_TEST"
	routedPlain  = "GITHUB_INSTALLATIONS_TEST"
)

// routedStand is the GitHub stand most routed rows run against: installations of acme, beta and
// upstream (the token secret's), a repository of each, and upstream/u public, which every
// installation's token reads.
func routedStand() proxyrulestest.GitHubOptions {
	return proxyrulestest.GitHubOptions{
		Installations:      map[string]int64{"acme": 7001, "beta": 7002, "upstream": 7003},
		RepositoryIDs:      map[string]int64{"acme/a": 101, "beta/b": 1415231272, "upstream/u": 303},
		PublicRepositories: []string{"upstream/u"},
	}
}

// routedName is one name of a routed grant: the repositories it serves (nil for a name that is
// not routed), and either the stand accounts it holds an installation slot of (an App, or a
// github-app name of no serves) or the one stand account whose token is its value (a token).
type routedName struct {
	name     string
	serves   []string
	accounts []string
	token    string
}

// appRouted is an App routed name over accounts.
func appRouted(name string, serves []string, accounts ...string) routedName {
	return routedName{name: name, serves: serves, accounts: accounts}
}

// tokenRouted is a token routed name whose value is account's token.
func tokenRouted(name string, serves []string, account string) routedName {
	return routedName{name: name, serves: serves, token: account}
}

// routedRig is a rig whose bound host is GitHub's API host, answered by a GitHub stand, with one
// live grant of the routed names a row gives, each value a token the stand minted.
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
	}
	fake.rules = proxyrules.Rules{Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost, gitHost}, "authorization")}, Names: bindings}
	if source == nil {
		source = fake
	}
	r := newRuledRig(t, fake.rules, Options{GitHubAPIHost: boundHost, Grants: source})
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
		secret := requests.AirlockSecret{Serves: name.serves}
		kind := ""
		if len(name.accounts) > 0 {
			kind, secret.Type, secret.GitHubValue = "github-app", "github-app", githubname.ValueInstallations
			secret.GitHubScopes = map[string]secrets.TokenScope{}
			for _, account := range name.accounts {
				slot := requests.GitHubSlot(account)
				held[slot], slots[slot] = rr.newHolder(name.name, slot), token(account)
				secret.GitHubScopes[slot] = secrets.TokenScope{Account: account, InstallationID: options.Installations[account]}
			}
		} else {
			held[requests.SlotValue], slots[requests.SlotValue] = rr.newHolder(name.name, requests.SlotValue), token(name.token)
		}
		secret.Slots = slots
		conn.Names[name.name] = requests.AirlockGrantName{Type: kind, Slots: held}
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

// TestNodeIDOnlyMutationGoesToTheNodesInstallation: gh pr merge enqueues a pull request by its
// node id alone, from a checkout of any owner. The id holds its repository's id (1344760051,
// theorem-labs'), which the chooser asks GitHub for under each routed secret of the grant in
// order - cybermonklabs' token answers 404, theorem-labs' 200 - and the mutation goes under
// theorem-labs' installation, whichever account's placeholder it carried. The named revert:
// proxy-account-guess-first-account, which sends it under the grant's first account.
func TestNodeIDOnlyMutationGoesToTheNodesInstallation(t *testing.T) {
	rr := newRoutedRig(t, proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"cybermonklabs": 177587978, "theorem-labs": 170684165},
		RepositoryIDs: map[string]int64{"theorem-labs/nodeid-fixture": 1344760051},
	}, appRouted(routedApp, []string{"cybermonklabs/*", "theorem-labs/*"}, "cybermonklabs", "theorem-labs"))

	answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID("PR_kwDOUCdo884AAAAB"), rr.holder(routedApp, "cybermonklabs"))
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"mergeQueueEntry"`) {
		t.Fatalf("the enqueue answered %d %s; want 200 and the merge queue entry", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	want := []proxyrulestest.GitHubCall{
		{Method: http.MethodGet, Path: "/repositories/1344760051", Installation: 177587978, Status: http.StatusNotFound},
		{Method: http.MethodGet, Path: "/repositories/1344760051", Installation: 170684165, Status: http.StatusOK},
		{Method: http.MethodPost, Path: "/graphql", Installation: 170684165, GraphQL: "enqueuePullRequest", Status: http.StatusOK},
	}
	if len(calls) != len(want) {
		t.Fatalf("the stand saw %+v; want the two lookups and the enqueue", calls)
	}
	for i, call := range calls {
		if call.Method != want[i].Method || call.Path != want[i].Path || call.Installation != want[i].Installation || call.GraphQL != want[i].GraphQL || call.Status != want[i].Status {
			t.Errorf("the stand's call %d was %+v; want %+v", i, call, want[i])
		}
	}
	checkAccountLine(t, "the enqueue", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("theorem-labs"), "theorem-labs", "node-id", 170684165)
}

// TestLegacyNodeIDIsRefusedNamingTheRepository: a legacy node id (MDExOlB1bGxSZXF1ZXN0MTIzNDU=,
// "011:PullRequest12345") holds no repository id, and nothing else of the request names an
// account, so the chooser refuses it 400 GITHUB_ACCOUNT_UNNAMED, telling the command how to name
// its repository, and nothing reaches GitHub: no lookup, no mutation, no token. The named revert:
// proxy-account-guess-first-account.
func TestLegacyNodeIDIsRefusedNamingTheRepository(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID("MDExOlB1bGxSZXF1ZXN0MTIzNDU="), rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "the enqueue by a legacy id", answer, body, http.StatusBadRequest, refusedUnnamed, "-R OWNER/REPO", "Cipher-Repository: OWNER/REPO")
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("the stand saw %+v; want nothing", calls)
	}
}

// TestRepositoryNoAccountCanReadIsRefused: a node id whose repository no routed secret of the grant
// can read - every lookup answers 404 - is refused 400 GITHUB_REPOSITORY_UNKNOWN naming the
// repository id, and the mutation reaches nothing.
func TestRepositoryNoAccountCanReadIsRefused(t *testing.T) {
	rr := newRoutedRig(t, proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"cybermonklabs": 177587978, "theorem-labs": 170684165},
		RepositoryIDs: map[string]int64{"theorem-labs/nodeid-fixture": 1344760051},
	}, appRouted(routedApp, []string{"cybermonklabs/*"}, "cybermonklabs"))
	answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID("PR_kwDOUCdo884AAAAB"), rr.holder(routedApp, "cybermonklabs"))
	checkRefused(t, rr.rig, "the enqueue of an unreadable repository", answer, body, http.StatusBadRequest, refusedUnknown, "1344760051")
	for _, call := range rr.standCalls(0) {
		if call.Path != "/repositories/1344760051" || call.Status != http.StatusNotFound {
			t.Errorf("the stand saw %+v; want the one 404 lookup and no mutation", call)
		}
	}
}

// TestTwoAccountsInOneRequestAreRefused: a request that names two accounts - a GraphQL literal
// owner and a variable owner, or a header and a path - is refused 400 GITHUB_ACCOUNTS_MIXED naming
// both, and nothing is sent: one call goes under one installation.
func TestTwoAccountsInOneRequestAreRefused(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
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
func TestRESTPathAndHeaderChooseTheAccount(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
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
		{"a repository's id", "/repositories/1415231272", rr.holder(routedApp, "acme"), "beta", "path", nil, 7002},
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

// TestEachRepositoryUsesTheOneSecretThatServesIt: one grant of an App that serves acme and beta
// and a token that serves upstream. Each call goes under the one secret whose serves covers its
// repository, whichever of the grant's placeholders it carries: acme's repository under the App's
// acme slot, upstream's under the token. A repository no secret serves is refused 403
// GITHUB_REPOSITORY_NOT_SERVED naming it and both secrets, and a call naming no repository 400
// GITHUB_ACCOUNT_UNNAMED; neither reaches GitHub. The named revert:
// proxy-account-swaps-placeholders-own-name, which swaps the carried name's value.
func TestEachRepositoryUsesTheOneSecretThatServesIt(t *testing.T) {
	rr := newRoutedRig(t, routedStand(),
		appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"),
		tokenRouted(routedPublic, []string{"upstream/*"}, "upstream"))
	for i, row := range []struct {
		name, path, held, secret, slot, account string
		installation                            int64
	}{
		{"acme's repository with the token's placeholder", "/repos/acme/a", rr.holder(routedPublic, ""), routedApp, requests.GitHubSlot("acme"), "acme", 7001},
		{"upstream's repository with the App's placeholder", "/repos/upstream/u", rr.holder(routedApp, "acme"), routedPublic, "", "upstream", 0},
	} {
		answer, body := rr.call(http.MethodGet, row.path, "", row.held)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("%s: answered %d %s; want 200", row.name, answer.StatusCode, body)
		}
		if got, want := rr.requests()[i].Header.Get("Authorization"), "token "+rr.tokens[row.account]; got != want {
			t.Errorf("%s: the service saw Authorization %q; want %q", row.name, got, want)
		}
		checkAccountLine(t, row.name, rr.logs.callsAtLeast(t, i+1)[i], row.secret, row.slot, row.account, "path", row.installation)
	}
	before := len(rr.stand.Calls())
	answer, body := rr.call(http.MethodGet, "/repos/stranger/s", "", rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "a repository no secret serves", answer, body, http.StatusForbidden, refusedNotServed, "stranger/s", routedApp, routedPublic)
	answer, body = rr.call(http.MethodPost, "/graphql", graphQL(`{viewer{login}}`, `{}`), rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "a GraphQL call naming no repository", answer, body, http.StatusBadRequest, refusedUnnamed)
	if calls := rr.standCalls(before); len(calls) != 0 {
		t.Errorf("the refused calls reached the stand: %+v", calls)
	}
}

// TestARepositoryOutsideTheGrantsTargetsIsNotServed: a grant's target narrows its routed secret's
// serves before the proxy reads them (requests' AirlockSecret.Serves), so an App narrowed to
// acme/a serves acme/a and refuses acme/b 403 GITHUB_REPOSITORY_NOT_SERVED, and the account acme
// as a whole too, which only an acme/* entry covers.
func TestARepositoryOutsideTheGrantsTargetsIsNotServed(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/a"}, "acme"))
	held := rr.holder(routedApp, "acme")
	if answer, body := rr.call(http.MethodGet, "/repos/acme/a", "", held); answer.StatusCode != http.StatusOK {
		t.Fatalf("the target's repository answered %d %s; want 200", answer.StatusCode, body)
	}
	before := len(rr.stand.Calls())
	for _, path := range []string{"/repos/acme/b", "/orgs/acme"} {
		answer, body := rr.call(http.MethodGet, path, "", held)
		checkRefused(t, rr.rig, path, answer, body, http.StatusForbidden, refusedNotServed, strings.TrimPrefix(strings.TrimPrefix(path, "/repos/"), "/orgs/"))
	}
	if calls := rr.standCalls(before); len(calls) != 0 {
		t.Errorf("the refused calls reached the stand: %+v", calls)
	}
}

// TestTwoServingSecretsInOneGrantAreRefused: two secrets of one grant that both serve a
// repository - principals that overlap only through a group, which the profiles check cannot see
// - leave the chooser no one secret, so it refuses 400 GITHUB_REPOSITORY_SERVED_TWICE naming both
// and sends nothing; a repository only one of them serves goes under that one.
func TestTwoServingSecretsInOneGrantAreRefused(t *testing.T) {
	rr := newRoutedRig(t, routedStand(),
		appRouted(routedApp, []string{"acme/*"}, "acme"),
		appRouted(routedOther, []string{"acme/a"}, "acme"))
	answer, body := rr.call(http.MethodGet, "/repos/acme/a", "", rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "a repository both serve", answer, body, http.StatusBadRequest, refusedServedTwice, routedApp, routedOther)
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("the refused call reached the stand: %+v", calls)
	}
	if answer, body := rr.call(http.MethodGet, "/repos/acme/z", "", rr.holder(routedOther, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("a repository one serves answered %d %s; want 200", answer.StatusCode, body)
	}
	checkAccountLine(t, "a repository one serves", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("acme"), "acme", "path", 7001)
}

// TestRepositoryOwnerIsLookedUpOncePerPod: the owner GitHub answers for a repository id is held by
// the pod, so a second call naming the same node id asks GitHub nothing; an id nobody could read
// is not held, and each call naming it asks again.
func TestRepositoryOwnerIsLookedUpOncePerPod(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*"}, "acme"))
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

// TestANodeIDOfAnotherAccountBesideANamedOneIsRefused: a request's names, its node ids among them,
// must all be one account (plan D4), so a GraphQL call that names acme/a and also carries the node
// id of beta's pull request is refused GITHUB_ACCOUNTS_MIXED naming both accounts, and nothing of
// it reaches GitHub but the owner lookup; it is not sent under acme, the account it spells. The
// control: acme/a beside the node id of acme's own pull request goes under acme. The named revert:
// proxy-account-node-ids-only-unnamed, which reads node ids only when nothing else names an
// account.
func TestANodeIDOfAnotherAccountBesideANamedOneIsRefused(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	both := `query($id:ID!){repository(owner:"acme",name:"a"){id} node(id:$id){id}}`
	answer, body := rr.call(http.MethodPost, "/graphql", graphQL(both, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 1415231272, 4)+`"}`), held)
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
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	if answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID(proxyrulestest.GitHubNodeID("PR", 1415231272, 4)), rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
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
			got["path"] != "/repositories/1415231272" || got["method"] != http.MethodGet || got["upstream_status"] != want.status || got["owner_lookup"] != true {
			t.Errorf("owner lookup %d logged %v; want %s's slot and installation %d, GET /repositories/1415231272 answered %d", i, got, want.account, want.installation, want.status)
		}
	}
	checkAccountLine(t, "the enqueue", rr.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("beta"), "beta", "node-id", 7002)
}

// TestAnUnroutedGraphQLBodyStreamsUnread: a GraphQL call under a name the chooser does not route
// (a stored token of no serves) is carried as every call is, its body streamed to GitHub as the
// command writes it: the proxy dials GitHub before the command has finished writing the body. A
// proxy that read the body first, for a chooser it does not run, would dial only once the body
// ended. The named revert: proxy-graphql-read-unrouted.
func TestAnUnroutedGraphQLBodyStreamsUnread(t *testing.T) {
	r := newRuledRig(t, proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{boundHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "github")},
	}, Options{GitHubAPIHost: boundHost})
	dialed := make(chan struct{})
	var once sync.Once
	r.holdDial = func(ctx context.Context) context.Context {
		once.Do(func() { close(dialed) })
		return ctx
	}
	body, write := io.Pipe()
	streamed := make(chan bool, 1)
	go func() {
		_, _ = write.Write([]byte(`{"query":"query { viewer { login } }"`))
		select {
		case <-dialed:
			streamed <- true
		case <-time.After(5 * time.Second):
			streamed <- false
		}
		_, _ = write.Write([]byte(`}`))
		_ = write.Close()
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
	if !<-streamed {
		t.Fatal("the proxy dialed GitHub only after the body ended; want the body streamed, read by no chooser")
	}
	if answer.StatusCode != http.StatusOK || r.requests()[0].Body != `{"query":"query { viewer { login } }"}` {
		t.Errorf("the call answered %d and the service saw %q; want 200 and the body as written", answer.StatusCode, r.requests()[0].Body)
	}
}

// TestCreatePullRequestByRepositoryIDGoesToItsInstallation: gh pr create and gh issue create send
// gh's own documents, which name their repository only by input.repositoryId, a repository's node
// id: R_ and the array [0, repository id] of two, not three. Each goes under the installation of
// that repository's account. The named revert: proxy-node-id-array-of-three-only.
func TestCreatePullRequestByRepositoryIDGoesToItsInstallation(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	repository := proxyrulestest.GitHubRepositoryNodeID(1415231272)
	for i, row := range []struct{ field, body string }{
		{"createPullRequest", graphQL(ghPullRequestCreate, `{"input":{"repositoryId":"`+repository+`","title":"t","body":"b","baseRefName":"main","headRefName":"topic"}}`)},
		{"createIssue", graphQL(ghIssueCreate, `{"input":{"repositoryId":"`+repository+`","title":"t","body":"b"}}`)},
	} {
		before := len(rr.stand.Calls())
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, rr.holder(routedApp, "acme"))
		if answer.StatusCode != http.StatusOK || !strings.Contains(body, "https://github.com/beta/b/") {
			t.Fatalf("%s answered %d %s; want 200 and beta/b's new object", row.field, answer.StatusCode, body)
		}
		calls := rr.standCalls(before)
		if last := calls[len(calls)-1]; last.GraphQL != row.field || last.Installation != 7002 {
			t.Errorf("%s: the stand saw %+v; want it under beta's installation 7002", row.field, last)
		}
		checkAccountLine(t, row.field, rr.logs.callsAtLeast(t, i+1)[i], routedApp, requests.GitHubSlot("beta"), "beta", "node-id", 7002)
	}
}

// TestOwnerComesFromTheAnswerNotFromWhoCouldReadIt: the App, the grant's first routed secret,
// reads public upstream/u's id as any token does, but the full_name its answer names is what
// decides the secret: the token that serves upstream/* is used, not the App that answered the
// lookup.
func TestOwnerComesFromTheAnswerNotFromWhoCouldReadIt(t *testing.T) {
	rr := newRoutedRig(t, routedStand(),
		appRouted(routedApp, []string{"acme/*"}, "acme"),
		tokenRouted(routedPublic, []string{"upstream/*"}, "upstream"))
	read := graphQL(`query($id:ID!){node(id:$id){id}}`, `{"id":"`+proxyrulestest.GitHubNodeID("I", 303, 5)+`"}`)
	if answer, body := rr.call(http.MethodPost, "/graphql", read, rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the node read answered %d %s; want 200", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	if len(calls) != 2 || calls[0].Path != "/repositories/303" || calls[0].Installation != 7001 || calls[0].Status != http.StatusOK ||
		calls[1].Path != "/graphql" || calls[1].Installation != 7003 {
		t.Fatalf("the stand saw %+v; want the lookup answered under acme's installation and the read under upstream's", calls)
	}
	checkAccountLine(t, "the node read", rr.logs.callsAtLeast(t, 1)[0], routedPublic, "", "upstream", "node-id", 0)
}

// TestNoSecondChooserRuns: the chooser is the one reader of a GitHub call's account, and no path
// choice runs ahead of it falling back to the account whose placeholder the call carries. A
// GraphQL call naming no repository, sent with beta's placeholder, is refused 400
// GITHUB_ACCOUNT_UNNAMED, and beta's token is never sent - for a routed App and for a github-app
// name of no serves alike. The named revert: proxy-account-slot-before-chooser.
func TestNoSecondChooserRuns(t *testing.T) {
	for _, name := range []routedName{
		appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"),
		appRouted(routedPlain, nil, "acme", "beta"),
	} {
		rr := newRoutedRig(t, routedStand(), name)
		answer, body := rr.call(http.MethodPost, "/graphql", graphQL(`{viewer{login}}`, `{}`), rr.holder(name.name, "beta"))
		checkRefused(t, rr.rig, name.name+"'s call naming no repository", answer, body, http.StatusBadRequest, refusedUnnamed)
		if seen := rr.requests(); len(seen) != 0 {
			t.Errorf("%s: the service saw %d request(s), the first with Authorization %q; want none", name.name, len(seen), seen[0].Header.Get("Authorization"))
		}
	}
}

// TestManyNodeIDsAreRefusedUnasked: each repository a call names by node id alone is one owner
// lookup at GitHub under each routed secret, spent from the installation's own budget, so a call
// naming more than eight of them is refused 400 GITHUB_ACCOUNT_UNNAMED before any lookup; the same
// ids beside a Cipher-Repository header are never read, and the call goes on. The named revert:
// proxy-account-node-ids-unbounded.
func TestManyNodeIDsAreRefusedUnasked(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*"}, "acme"))
	var ids []string
	for repository := range int64(9) {
		ids = append(ids, `"`+proxyrulestest.GitHubNodeID("PR", 1000+repository, 1)+`"`)
	}
	body := graphQL(`query($ids:[ID!]!){nodes(ids:$ids){id}}`, `{"ids":[`+strings.Join(ids, ",")+`]}`)
	answer, text := rr.call(http.MethodPost, "/graphql", body, rr.holder(routedApp, "acme"))
	checkRefused(t, rr.rig, "nine repositories by node id", answer, text, http.StatusBadRequest, refusedUnnamed, "more than 8", "Cipher-Repository: OWNER/REPO")
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("the stand saw %+v; want no lookup and no call", calls)
	}
	if answer, text := rr.call(http.MethodPost, "/graphql", body, rr.holder(routedApp, "acme"), "Cipher-Repository", "acme/a"); answer.StatusCode != http.StatusOK {
		t.Fatalf("the same call naming acme/a answered %d %s; want it carried", answer.StatusCode, text)
	}
	if calls := rr.standCalls(0); len(calls) != 1 || calls[0].Path != "/graphql" || calls[0].Installation != 7001 {
		t.Errorf("the stand saw %+v; want the one call under acme's installation and no lookup", calls)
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
func TestANodeIDOfATypeHoldingNoRepositoryNamesNone(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	project := proxyrulestest.GitHubNodeID("PVT", 101, 9)
	answer, body := rr.call(http.MethodPost, "/graphql", graphQL(`query($p:ID!){node(id:$p){id}}`, `{"p":"`+project+`"}`), held)
	checkRefused(t, rr.rig, "a project's node id alone", answer, body, http.StatusBadRequest, refusedUnnamed, "Cipher-Repository: OWNER/REPO")
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Fatalf("the stand saw %+v; want no lookup and no call for a project's id", calls)
	}
	pull := proxyrulestest.GitHubNodeID("PR", 1415231272, 4)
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
		if got, ok := repositoryIDOfNodeID(proxyrulestest.GitHubNodeID(kind, 1344760051, 3)); !ok || got != 1344760051 {
			t.Errorf("repositoryIDOfNodeID of a %s_ id = %d, %t; want 1344760051", kind, got, ok)
		}
	}
	if got, ok := repositoryIDOfNodeID(proxyrulestest.GitHubRepositoryNodeID(1415231272)); !ok || got != 1415231272 {
		t.Errorf("repositoryIDOfNodeID of an R_ id = %d, %t; want 1415231272", got, ok)
	}
	for _, kind := range []string{"PVT", "PVTI", "PVTF", "T", "U", "O", "BOT", "A", "E", "MDE", "PRX"} {
		if got, ok := repositoryIDOfNodeID(proxyrulestest.GitHubNodeID(kind, 1344760051, 3)); ok {
			t.Errorf("repositoryIDOfNodeID of a %s_ id = %d; want none: a %s_ array holds no repository", kind, got, kind)
		}
	}
}

// TestAnOwnerLookupGitHubDidNotAnswerIsNoUnknownRepository: GITHUB_REPOSITORY_UNKNOWN says that
// every routed secret was shown nothing (404). A lookup GitHub answered otherwise - here 401, every
// token of the stand ended - says nothing of whose the repository is, so the call is answered 502
// UPSTREAM_UNREACHABLE naming what GitHub said, is sent nowhere, and the answer is not held. The
// named revert: proxy-account-lookup-failure-unknown.
func TestAnOwnerLookupGitHubDidNotAnswerIsNoUnknownRepository(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appRouted(routedApp, []string{"acme/*"}, "acme"))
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

// refusingGrants is the fake grants with the broker's scope-token check: each token a call carried
// that GitHub answered 401 is sent on refused, and nothing is dropped.
type refusingGrants struct {
	*fakeGrants
	refused chan string
}

func (g refusingGrants) ScopeTokenRefused(_ context.Context, token string) []string {
	g.refused <- token
	return nil
}

// TestARoutedAppTokenGitHubRefusesIsReportedToTheBroker: a routed App's slot is served from the
// scope-token cache, one token per account (requests' scope tokens), so when GitHub answers a call
// carrying it 401, the proxy reports that token to the broker (ScopeTokenRefused), as it reports a
// value-token profile's, and the broker confirms and drops it.
func TestARoutedAppTokenGitHubRefusesIsReportedToTheBroker(t *testing.T) {
	fake := newFakeGrants()
	grants := refusingGrants{fakeGrants: fake, refused: make(chan string, 1)}
	rr := newRoutedRigOn(t, fake, grants, routedStand(), appRouted(routedApp, []string{"acme/*"}, "acme"))
	rr.stand.EndTokens()
	if answer, body := rr.call(http.MethodGet, "/repos/acme/a", "", rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the call with an ended token answered %d %s; want GitHub's 401", answer.StatusCode, body)
	}
	if got := testwait.Receive(t, "the proxy to report the refused token to the broker", grants.refused); got != rr.tokens["acme"] {
		t.Errorf("the proxy reported a token that is not acme's slot token")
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
	r := newRuledRig(t, githubRules(), Options{})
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
	r := newRuledRig(t, githubRules(), Options{})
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
func TestARenewedGitHubGrantsEndedPlaceholderIsRefused(t *testing.T) {
	const endedGrant = "grant-00000007"
	ended := placeholder.Prefix + "renewedrenewedrenewedrenewedrene"
	r := newRuledRig(t, githubRules(), Options{})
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
	r := newRuledRig(t, githubRules(), Options{})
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

// TestGraphQLBlockStringsAreReadOnce: a block string ("""…""") is one string token, its \"""
// read as """, a cut-off one ending with what it held, and its end is found by reading that
// string alone: a document of a mebibyte of empty block strings with one escaped quote after them,
// as large as a body the proxy reads (maxGraphQLBody), is read well inside the bound below. The
// named revert: proxy-graphql-block-string-search-rest, which finds each block string's end by
// searching the whole rest of the document with every \""" in it replaced, and read that document
// in about 49 s on a dev box on 2026-12-20, against about 12 ms for the one walk.
func TestGraphQLBlockStringsAreReadOnce(t *testing.T) {
	for _, row := range []struct {
		document string
		want     []graphQLToken
	}{
		{`"""a\"""b"""`, []graphQLToken{{'s', `a"""b`}}},
		{`"""a\\"""`, []graphQLToken{{'s', `a\"""`}}},
		{`"""unterminated`, []graphQLToken{{'s', "unterminated"}}},
		{`"""a"""b"""c"""`, []graphQLToken{{'s', "a"}, {'n', "b"}, {'s', "c"}}},
		{`""""""x`, []graphQLToken{{'s', ""}, {'n', "x"}}},
	} {
		if got := graphQLTokens(row.document); !slices.Equal(got, row.want) {
			t.Errorf("graphQLTokens(%s) = %v; want %v", row.document, got, row.want)
		}
	}
	const bound = 5 * time.Second
	document := strings.Repeat(`""""""`, (maxGraphQLBody-4)/6) + `\"""`
	start := time.Now()
	tokens := graphQLTokens(document)
	if took := time.Since(start); took > bound {
		t.Fatalf("a %d-byte document of empty block strings took %v to read; want under %v", len(document), took, bound)
	}
	if want := (maxGraphQLBody - 4) / 6; len(tokens) < want || tokens[want-1] != (graphQLToken{'s', ""}) {
		t.Fatalf("a document of %d empty block strings read as %d tokens; want each of them a string token", want, len(tokens))
	}
}

// TestGraphQLArgumentsReadNestedListsOnce: a document's argument lists and input objects are
// answered in the order they open, each with the first string or variable of each name and no
// variable's definition, a list cut off by the document's end answered as far as it went, and a
// stray closing punctuator of another list passed over; and a document of 100,000 nested lists is
// read well inside the bound below. The named revert: proxy-graphql-lists-copied-up, a call per
// list that answers its nested lists to the one around it, which copies them on, and took 6 s on a
// dev box for 40,000 nested lists on 2026-12-20, growing as the square of the depth.
func TestGraphQLArgumentsReadNestedListsOnce(t *testing.T) {
	for _, row := range []struct {
		document string
		want     []map[string]string
	}{
		{`query { repository(owner: "acme", name: "a") { id } }`, []map[string]string{{"owner": `"acme`, "name": `"a`}}},
		{`query Q($owner: String!) { repository(owner: $owner) { issues(filterBy: {createdBy: "x", labels: ["a"]}) { id } } }`,
			[]map[string]string{{}, {"owner": "$owner"}, {}, {"createdBy": `"x`}, {}}},
		{`query { a(owner: "x", owner: "y") }`, []map[string]string{{"owner": `"x`}}},
		{`query { a(b: [ ) ], c: "d") }`, []map[string]string{{"c": `"d`}, {}}},
		{`query { a(owner: "x" ( [ `, []map[string]string{{"owner": `"x`}, {}, {}}},
	} {
		if got := graphQLArguments(graphQLTokens(row.document)); !slices.EqualFunc(got, row.want, maps.Equal) {
			t.Errorf("graphQLArguments(%s) = %v; want %v", row.document, got, row.want)
		}
	}
	const depth, bound = 100_000, 5 * time.Second
	tokens := graphQLTokens("query { a(b: " + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `, owner: "acme") }`)
	start := time.Now()
	lists := graphQLArguments(tokens)
	if took := time.Since(start); took > bound {
		t.Fatalf("a document of %d nested lists took %v to read; want under %v", depth, took, bound)
	}
	if len(lists) != depth+1 {
		t.Fatalf("a document of %d nested lists in one argument list read as %d lists; want %d", depth, len(lists), depth+1)
	}
	if lists[0]["owner"] != `"acme` {
		t.Errorf("the argument list around the nested lists read as %v; want owner acme, named after them", lists[0])
	}
}

// TestAMebibyteOfNamesIsDecidedWithEachNameOnce: the chooser decides a GraphQL body as large as
// the proxy reads (maxGraphQLBody) that names tens of thousands of accounts, here
// GITHUB_ACCOUNTS_MIXED naming the first two, and the names it read are each account once, in the
// order the body names them, a name spelled twice held once. It took 0.27 s alone and 1.89 s in a
// run of the whole tree on a build pod (2026-12-20), so its bound is a cap on a stall, not the
// check of its cost: TestAHeldNameIsFoundInOneLook is. The named revert:
// proxy-account-names-scan-each, which decided this body in about 23 s of CPU on a dev box.
func TestAMebibyteOfNamesIsDecidedWithEachNameOnce(t *testing.T) {
	var document strings.Builder
	document.WriteString("query{")
	accounts := 0
	// Each account's two quotes are escaped in the body's JSON, a byte each.
	for document.Len()+2*accounts < maxGraphQLBody-200 {
		fmt.Fprintf(&document, `u%d:user(login:"u%d"){id} `, accounts, accounts)
		accounts++
	}
	document.WriteString(`again:user(login:"u0"){id} }`)
	body, err := json.Marshal(map[string]string{"query": document.String()})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > maxGraphQLBody {
		t.Fatalf("the body is %d bytes; want at most the %d the proxy reads", len(body), maxGraphQLBody)
	}
	request := httptest.NewRequest(http.MethodPost, "https://"+boundHost+"/graphql", bytes.NewReader(body))
	routed := []routedSecret{{Name: routedApp, Serves: []string{"u0/*"}, App: true}}
	start := time.Now()
	graphql := parseGitHubGraphQL(body)
	_, refusal := (&Server{}).chooseGitHubAccount(t.Context(), request, graphql, routed, nil)
	took := time.Since(start)
	t.Logf("a %d-byte body naming %d accounts took %v to decide", len(body), accounts, took)
	if refusal == nil || refusal.code != codeGitHubAccountsMixed || !strings.Contains(refusal.why, "u0 and u1") {
		t.Fatalf("the chooser answered %+v; want GITHUB_ACCOUNTS_MIXED naming u0 and u1", refusal)
	}
	const stall = 15 * time.Second
	if took > stall {
		t.Fatalf("a %d-byte body naming %d accounts took %v to decide; want under %v", len(body), accounts, took, stall)
	}
	names, _ := namedAccounts(request, graphql)
	if len(names) != accounts || names[0].account != "u0" || names[accounts-1].account != fmt.Sprintf("u%d", accounts-1) {
		t.Fatalf("the body's %d accounts read as %d names; want each once, in the body's order", accounts, len(names))
	}
}

// TestAHeldNameIsFoundInOneLook: the chooser holds the names a request spells with the set of
// those held (githubNames), so holding 400,000 distinct names and each of them again takes one look
// each: well under the bound below on a loaded build pod (0.65 s to 0.85 s on 2026-12-20), where
// reading every name held before each one would take minutes. The row stops at the bound, so a
// quadratic set fails it there rather than running on. The named revert:
// proxy-account-names-scan-each.
func TestAHeldNameIsFoundInOneLook(t *testing.T) {
	const distinct, bound = 400_000, 10 * time.Second
	start := time.Now()
	var names githubNames
	for round := range 2 {
		for i := range distinct {
			names.add(githubName{account: "u" + strconv.Itoa(i), source: sourceGraphQL})
			if i%10_000 == 0 && time.Since(start) > bound {
				t.Fatalf("holding names took %v by name %d of round %d; want %d names held twice under %v", time.Since(start), i, round+1, distinct, bound)
			}
		}
		if len(names.list) != distinct {
			t.Fatalf("after round %d the set holds %d names; want %d, each once", round+1, len(names.list), distinct)
		}
	}
	if took := time.Since(start); took > bound {
		t.Fatalf("holding %d names twice took %v; want under %v", distinct, took, bound)
	}
	if names.list[0].account != "u0" || names.list[distinct-1].account != "u"+strconv.Itoa(distinct-1) {
		t.Errorf("the set holds %s first and %s last; want the order the names were first read", names.list[0].account, names.list[distinct-1].account)
	}
}
