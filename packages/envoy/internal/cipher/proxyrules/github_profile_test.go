package proxyrules

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

// The profile every row below is decided for: GITHUB_READ, a github-app secret behind the github
// kind, whose profile's own allow is GET under one repository, acme/widgets, and nothing else. A
// command behind the proxy holds githubPlaceholder in its place.
const (
	githubHost        = "api.github.com"
	githubProfile     = "GITHUB_READ"
	githubPlaceholder = "agent-secrets-placeholder-github-read"
)

// githubReadAllow is the profile's own allow: read-only, one repository. Its prefix holds the
// repository and every path under it, so the repository's deploy keys are in the list as well, and
// GitHub, not the airlock, refuses them to a token that holds no administration.
func githubReadAllow() []Allow {
	return []Allow{{Method: http.MethodGet, PathPrefix: "/repos/acme/widgets"}}
}

// githubKind is the github kind as the deployment's profiles file declares it
// (policy/testdata/deployment-profiles-kinds.json), with allow as its own allow. That file gives
// it none, so the profile's allow alone bounds where the token goes.
func githubKind(allow []Allow) Kind {
	return Kind{
		Name: "github", Hosts: []string{githubHost, "github.com", "uploads.github.com"}, Headers: []string{"Authorization"},
		Ways: []string{WaySwap, WayMint}, Allow: allow,
	}
}

// githubNoRepositoryRead is a github kind's allow that holds a write to a repository and the App's,
// the installation's and the organizations' routes, and no GET under /repos/: so each request the
// profile's allow names is one its kind does not allow. The policy refuses such a profile when it
// loads the file (policy.Profiles.ProxyFaults, ReasonProfileAllowOutsideKind). Decide refuses each
// such request all the same, so a binding that reached the rules another way widens nothing.
func githubNoRepositoryRead() []Allow {
	return []Allow{
		{Method: http.MethodGet, PathPrefix: "/app"},
		{Method: http.MethodHead, PathPrefix: "/app"},
		{Method: http.MethodPost, PathPrefix: "/app/installations/"},
		{Method: http.MethodGet, PathPrefix: "/installation/"},
		{Method: http.MethodDelete, PathPrefix: "/installation/"},
		{Method: http.MethodGet, PathPrefix: "/orgs/"},
		{Method: http.MethodPost, PathPrefix: "/repos/"},
	}
}

// What Decide answers a row: carried, since the kind's allow and the profile's both hold it, or
// refused by the kind's allow, which it reads first, or by the profile's.
const (
	carriedByBoth     = ""
	outsideTheKind    = "not allowed by rule"
	outsideTheProfile = "not allowed by the profile's rule"
)

// githubNarrowingRow is one request of one operation the GitHub stand-in serves: the operation, a
// path of it, what Decide answers the request under the github kind with no allow
// (underNoAllow) and under the kind whose allow holds no repository read (underNoRepositoryRead),
// and, where underNoAllow carries it, what the stand-in answers it. Each answer is written here by
// hand and none is read from the stand-in's table, so the rows are no check of that table against
// itself.
type githubNarrowingRow struct {
	name                                string
	operation                           proxyrulestest.GitHubOperation
	path                                string
	underNoAllow, underNoRepositoryRead string
	status                              int
}

func githubOperation(method, path string) proxyrulestest.GitHubOperation {
	return proxyrulestest.GitHubOperation{Method: method, Path: path}
}

// githubNarrowingRows holds one row or more for every operation the stand-in serves
// (TestEveryGitHubOperationHasAProfileNarrowingRow). The repository's own read is the one read the
// profile and the deployment's kind both allow; its deploy keys and its issue comments are in the
// profile's list too. Every other request is outside the list: the writes, the App's and the
// installation's routes, an organization's, a repository read by its id, GraphQL, the rate limit,
// Event Streams, and the repositories of the same account and of another.
var githubNarrowingRows = []githubNarrowingRow{
	{"the App's own route", githubOperation(http.MethodGet, "/app"), "/app", outsideTheProfile, outsideTheProfile, 0},
	{"the App's own route, as HEAD", githubOperation(http.MethodHead, "/app"), "/app", outsideTheProfile, outsideTheProfile, 0},
	{"the App's installations", githubOperation(http.MethodGet, "/app/installations"), "/app/installations", outsideTheProfile, outsideTheProfile, 0},
	{"a mint of an installation token, a write", githubOperation(http.MethodPost, "/app/installations/{id}/access_tokens"), "/app/installations/41/access_tokens", outsideTheProfile, outsideTheProfile, 0},
	{"the profile's repository, the one valid read", githubOperation(http.MethodGet, "/repos/{owner}/{repo}"), "/repos/acme/widgets", carriedByBoth, outsideTheKind, http.StatusOK},
	{"another repository of the same account", githubOperation(http.MethodGet, "/repos/{owner}/{repo}"), "/repos/acme/gadgets", outsideTheProfile, outsideTheKind, 0},
	{"a repository of another account", githubOperation(http.MethodGet, "/repos/{owner}/{repo}"), "/repos/ada/proofs", outsideTheProfile, outsideTheKind, 0},
	{"the profile's repository's commits, which GitHub answers with an ETag", githubOperation(http.MethodGet, "/repos/{owner}/{repo}/commits"), "/repos/acme/widgets/commits", carriedByBoth, outsideTheKind, http.StatusOK},
	{"another repository's commits", githubOperation(http.MethodGet, "/repos/{owner}/{repo}/commits"), "/repos/acme/gadgets/commits", outsideTheProfile, outsideTheKind, 0},
	{"git discovery outside the API repository prefix", githubOperation(http.MethodGet, "/{owner}/{repo}.git/{path...}"), "/acme/widgets.git/info/refs", outsideTheProfile, outsideTheKind, 0},
	{"git transfer outside the API repository prefix", githubOperation(http.MethodPost, "/{owner}/{repo}.git/{path...}"), "/acme/widgets.git/git-upload-pack", outsideTheProfile, outsideTheKind, 0},
	{"the profile's repository's job logs, which GitHub refuses a token without actions", githubOperation(http.MethodGet, "/repos/{owner}/{repo}/actions/jobs/{job}/logs"), "/repos/acme/widgets/actions/jobs/7/logs", carriedByBoth, outsideTheKind, http.StatusForbidden},
	{"the repositories the installation token reaches", githubOperation(http.MethodGet, "/installation/repositories"), "/installation/repositories", outsideTheProfile, outsideTheProfile, 0},
	{"the revoke of the installation token, a write", githubOperation(http.MethodDelete, "/installation/token"), "/installation/token", outsideTheProfile, outsideTheProfile, 0},
	{"the profile's repository's deploy keys, which GitHub refuses a token without administration", githubOperation(http.MethodGet, "/repos/{owner}/{repo}/keys"), "/repos/acme/widgets/keys", carriedByBoth, outsideTheKind, http.StatusForbidden},
	{"another repository's deploy keys", githubOperation(http.MethodGet, "/repos/{owner}/{repo}/keys"), "/repos/acme/gadgets/keys", outsideTheProfile, outsideTheKind, 0},
	{"an organization's installations", githubOperation(http.MethodGet, "/orgs/{org}/installations"), "/orgs/acme/installations", outsideTheProfile, outsideTheProfile, 0},
	{"a commit status of the profile's repository, a write", githubOperation(http.MethodPost, "/repos/{owner}/{repo}/statuses/{sha}"), "/repos/acme/widgets/statuses/" + proxyrulestest.GitHubCommitSHA, outsideTheProfile, outsideTheProfile, 0},
	{"a commit status of another repository, a write", githubOperation(http.MethodPost, "/repos/{owner}/{repo}/statuses/{sha}"), "/repos/acme/gadgets/statuses/" + proxyrulestest.GitHubCommitSHA, outsideTheProfile, outsideTheProfile, 0},
	{"the profile's repository's issue comments, which GitHub refuses a token without issues", githubOperation(http.MethodGet, "/repos/{owner}/{repo}/issues/{issue_number}/comments"), "/repos/acme/widgets/issues/1/comments", carriedByBoth, outsideTheKind, http.StatusForbidden},
	{"another repository's issue comments", githubOperation(http.MethodGet, "/repos/{owner}/{repo}/issues/{issue_number}/comments"), "/repos/acme/gadgets/issues/1/comments", outsideTheProfile, outsideTheKind, 0},
	{"a comment on an issue of the profile's repository, a write", githubOperation(http.MethodPost, "/repos/{owner}/{repo}/issues/{issue_number}/comments"), "/repos/acme/widgets/issues/1/comments", outsideTheProfile, outsideTheProfile, 0},
	{"the installation's Event Streams subscriptions", githubOperation(http.MethodGet, "/event-subscriptions"), "/event-subscriptions", outsideTheProfile, outsideTheKind, 0},
	{"a new Event Streams subscription, a write", githubOperation(http.MethodPost, "/event-subscriptions"), "/event-subscriptions", outsideTheProfile, outsideTheKind, 0},
	{"an Event Streams subscription", githubOperation(http.MethodGet, "/event-subscriptions/{subscription_id}"), "/event-subscriptions/7", outsideTheProfile, outsideTheKind, 0},
	{"the delete of an Event Streams subscription, a write", githubOperation(http.MethodDelete, "/event-subscriptions/{subscription_id}"), "/event-subscriptions/7", outsideTheProfile, outsideTheKind, 0},
	{"an Event Streams subscription, by its path with a trailing slash", githubOperation(http.MethodGet, "/event-subscriptions/{subscription_id}/"), "/event-subscriptions/7/", outsideTheProfile, outsideTheKind, 0},
	{"the delete of an Event Streams subscription, by its path with a trailing slash, a write", githubOperation(http.MethodDelete, "/event-subscriptions/{subscription_id}/"), "/event-subscriptions/7/", outsideTheProfile, outsideTheKind, 0},
	{"an Event Streams subscription's events", githubOperation(http.MethodGet, "/event-subscriptions/{subscription_id}/events"), "/event-subscriptions/7/events", outsideTheProfile, outsideTheKind, 0},
	{"a repository read by its id", githubOperation(http.MethodGet, "/repositories/{repository_id}"), "/repositories/41", outsideTheProfile, outsideTheKind, 0},
	{"a GraphQL document", githubOperation(http.MethodPost, "/graphql"), "/graphql", outsideTheProfile, outsideTheKind, 0},
	{"the token's rate limits", githubOperation(http.MethodGet, "/rate_limit"), "/rate_limit", outsideTheProfile, outsideTheKind, 0},
}

// These boundaries extend the stand-in's routed operations with GitHub's other request classes
// and with ambiguous requests. They are all outside this read-only repository allow list.
// The mint, revoke, keys and installations rows above follow the stand-in and
// scripts/github-profile-check.sh; these rows also exercise REST, GraphQL and git under that list.
var githubBoundaryRows = []struct {
	name    string
	request Request
}{
	{"a sibling-prefix repository", Request{Method: http.MethodGet, Path: "/repos/acme/widgets-extra"}},
	{"a sibling-prefix repository's contents", Request{Method: http.MethodGet, Path: "/repos/acme/widgets-extra/contents/README.md"}},
	{"REST PATCH", Request{Method: http.MethodPatch, Path: "/repos/acme/widgets", Body: `{"description":"changed"}`}},
	{"REST PUT", Request{Method: http.MethodPut, Path: "/repos/acme/widgets/contents/README.md", Body: `{"message":"write","content":"eA=="}`}},
	{"REST DELETE", Request{Method: http.MethodDelete, Path: "/repos/acme/widgets/git/refs/heads/topic"}},
	{"a GraphQL query", Request{Method: http.MethodPost, Path: "/graphql", Body: `{"query":"query { repository(owner: \"acme\", name: \"widgets\") { id } }"}`}},
	{"a GraphQL mutation", Request{Method: http.MethodPost, Path: "/graphql", Body: `{"query":"mutation { addStar(input: {starrableId: \"R_example\"}) { clientMutationId } }"}`}},
	{"the App's keys", Request{Method: http.MethodGet, Path: "/app/keys"}},
	{"an upload", Request{ConnectHost: "uploads.github.com", Method: http.MethodPost, Path: "/repos/acme/widgets/releases/1/assets", Query: "name=asset.bin", Body: "asset"}},
	{"git info/refs for fetch", Request{ConnectHost: "github.com", Method: http.MethodGet, Path: "/acme/widgets.git/info/refs", Query: "service=git-upload-pack"}},
	{"git info/refs for push", Request{ConnectHost: "github.com", Method: http.MethodGet, Path: "/acme/widgets.git/info/refs", Query: "service=git-receive-pack"}},
	{"git upload-pack", Request{ConnectHost: "github.com", Method: http.MethodPost, Path: "/acme/widgets.git/git-upload-pack", Body: "0000"}},
	{"git receive-pack", Request{ConnectHost: "github.com", Method: http.MethodPost, Path: "/acme/widgets.git/git-receive-pack", Body: "0000"}},
	{"a wrong host", Request{ConnectHost: "other.example.com", Method: http.MethodGet, Path: "/repos/acme/widgets"}},
	{"an escaped slash under the allowed prefix", Request{Method: http.MethodGet, Path: "/repos/acme/widgets/contents/dir/file", RawPath: "/repos/acme/widgets/contents/dir%2Ffile"}},
	{"an escaped traversal", Request{Method: http.MethodGet, Path: "/repos/acme/widgets/../gadgets", RawPath: "/repos/acme/widgets/%2e%2e/gadgets"}},
	{"a method override header", Request{Method: http.MethodGet, Path: "/repos/acme/widgets", Headers: [][2]string{{"X-HTTP-Method-Override", http.MethodDelete}}}},
	{"a method override query", Request{Method: http.MethodGet, Path: "/repos/acme/widgets", Query: "_method=DELETE"}},
	{"a lower-case method", Request{Method: "get", Path: "/repos/acme/widgets"}},
	{"user fallback", Request{Method: http.MethodGet, Path: "/user/repos", Headers: [][2]string{{"Authorization", "Bearer user-fallback-token"}}}},
}

// TestEveryGitHubOperationHasAProfileNarrowingRow holds githubNarrowingRows to every operation the
// airlock's GitHub stand-in serves (proxyrulestest.GitHubOperations, the table its router reads),
// one method and path at a time, so HEAD /app is an operation apart from GET /app. An operation
// with no row fails, so an operation the stand-in comes to serve fails here until a row says what
// the read-only profile does with it. A row whose request the stand-in routes to another operation
// than the one the row names, or to none, fails too, so a row cannot cover one operation and send
// another. A table of no operation fails, since it holds every operation to a row by holding none.
func TestEveryGitHubOperationHasAProfileNarrowingRow(t *testing.T) {
	operations := proxyrulestest.GitHubOperations()
	if len(operations) == 0 {
		t.Fatal("the GitHub stand-in serves no operation; want the operations of its router's table")
	}
	covered := map[proxyrulestest.GitHubOperation]bool{}
	for _, row := range githubNarrowingRows {
		routed, served := proxyrulestest.GitHubOperationOf(row.operation.Method, row.path)
		switch {
		case !served:
			t.Errorf("%s: %s %s is no operation the stand-in serves; want %s %s", row.name, row.operation.Method, row.path, row.operation.Method, row.operation.Path)
		case routed != row.operation:
			t.Errorf("%s: the stand-in routes %s %s to %s %s; want %s %s", row.name, row.operation.Method, row.path, routed.Method, routed.Path, row.operation.Method, row.operation.Path)
		default:
			covered[row.operation] = true
		}
	}
	for _, operation := range operations {
		if !covered[operation] {
			t.Errorf("%s %s, an operation the GitHub stand-in serves, has no row in githubNarrowingRows; add one that says what Decide answers it under a read-only profile of one repository", operation.Method, operation.Path)
		}
	}
}

// TestAReadOnlyProfileRefusesEveryGitHubOperationOutsideItsList decides each row's request for the
// profile and sends the stand-in what Rewrite answers, as the proxy port does: a request Rewrite
// refuses is sent nowhere, and a request it carries is sent with the token in place of the
// placeholder. The token is one the stand-in minted for acme/widgets alone, with contents and
// metadata at read, as the broker's minter asks for a read-only profile's token.
//
// Under the github kind with no allow, every request outside the profile's list is refused "not
// allowed by the profile's rule", the writes and the other repositories among them, and the
// stand-in receives none of them. The read of acme/widgets is carried and served 200, and its
// deploy keys are carried and refused 403 by the stand-in. Under the kind whose allow holds no
// repository read, those two are refused "not allowed by rule", since a profile's row that its kind
// does not allow carries nothing, and the stand-in receives no request at all.
//
// The negative controls: have Admit read the kind's allow in place of the two lists (delete its
// "not allowed by the profile's rule" case and read listed from k.Allow alone), and under the first
// kind every refused row reaches the stand-in and fails, as do the writes under the second; have
// Admit skip the kind's allow for a profile with an allow of its own (testdata/mutants/
// go-no-widen.patch), and the repository rows under the second kind reach the stand-in and fail.
func TestAReadOnlyProfileRefusesEveryGitHubOperationOutsideItsList(t *testing.T) {
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 41, "ada": 42}})
	minting := serveGitHubStand(t, stand, proxyrulestest.ServiceOptions{Plain: true})
	upstream := serveGitHubStand(t, stand, proxyrulestest.ServiceOptions{})
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: upstream.Authority().Pool(), MinVersion: tls.VersionTLS12}},
	}
	t.Cleanup(client.CloseIdleConnections)
	token := mintGitHubReadToken(t, client, minting.URL())
	grant := Grant{Secret: githubProfile, Placeholder: githubPlaceholder}

	for _, under := range []struct {
		name  string
		allow []Allow
		want  func(githubNarrowingRow) string
	}{
		{"the github kind with no allow", nil, func(row githubNarrowingRow) string { return row.underNoAllow }},
		{"a github kind whose allow holds no repository read", githubNoRepositoryRead(), func(row githubNarrowingRow) string { return row.underNoRepositoryRead }},
	} {
		t.Run(under.name, func(t *testing.T) {
			rules := rulesOf([]Kind{githubKind(under.allow)}, Binding{Name: githubProfile, Kind: "github", Way: WayMint, Allow: githubReadAllow()})
			if err := Validate(rules); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			for _, row := range githubNarrowingRows {
				method, want := row.operation.Method, under.want(row)
				request := githubRequest(method, row.path)
				received := len(upstream.Requests())
				if why := decided(t, rules, grant, token, request); why != want {
					t.Errorf("%s: Decide %s %s = %q; want %q", row.name, method, row.path, why, want)
				}
				status := 0
				if out := Rewrite(rules, grant, token, request); out != nil {
					status = sendToGitHubStand(t, client, upstream.URL(), out)
				}
				seen := upstream.Requests()[received:]
				if want != carriedByBoth {
					if len(seen) != 0 {
						t.Errorf("%s: the stand-in received %d requests of %s %s; want none, since the decision refuses it before it leaves", row.name, len(seen), method, row.path)
					}
					continue
				}
				if len(seen) != 1 || seen[0].Method != method || seen[0].Path != row.path || seen[0].Header.Get("Authorization") != "Bearer "+token {
					t.Errorf("%s: the stand-in received %d requests for %s %s; want the one request, carrying the token the stand-in minted in place of the placeholder", row.name, len(seen), method, row.path)
				}
				if status != row.status {
					t.Errorf("%s: the stand-in answered %s %s %d; want %d", row.name, method, row.path, status, row.status)
				}
			}
			for _, row := range githubBoundaryRows {
				t.Run(row.name, func(t *testing.T) {
					request := row.request
					if request.ConnectHost == "" {
						request.ConnectHost = githubHost
					}
					request.ConnectPort, request.SNI, request.HostHeader = 443, request.ConnectHost, request.ConnectHost
					if request.RawPath == "" {
						request.RawPath = request.Path
					}
					if request.ConnectHost == "github.com" {
						request.Headers = append([][2]string{{"Authorization", basic("x-access-token:" + githubPlaceholder)}}, request.Headers...)
					} else {
						request.Headers = append([][2]string{{"Authorization", "Bearer " + githubPlaceholder}}, request.Headers...)
					}
					received := len(upstream.Requests())
					if allowed, why := Decide(rules, grant, token, &request); allowed {
						t.Errorf("Decide allowed %s %s (%s); want refusal under the repository profile", request.Method, request.Path, why)
					}
					if out := Rewrite(rules, grant, token, &request); out != nil {
						sendToGitHubStand(t, client, upstream.URL(), out)
						t.Error("Rewrite carried a request outside the profile")
					}
					if got := len(upstream.Requests()) - received; got != 0 {
						t.Errorf("the stand-in received %d requests; want refusal before forwarding", got)
					}
				})
			}
		})
	}
}

// githubRequest is a call of method to path on api.github.com as a command behind the proxy sends
// it, with the placeholder as a Bearer token in Authorization.
func githubRequest(method, path string) *Request {
	return &Request{
		ConnectHost: githubHost, ConnectPort: 443, SNI: githubHost, HostHeader: githubHost,
		Method: method, Path: path, RawPath: path, Headers: [][2]string{{"Authorization", "Bearer " + githubPlaceholder}},
	}
}

// serveGitHubStand serves stand on a stand-in service of o, closed when the test ends.
func serveGitHubStand(t *testing.T, stand *proxyrulestest.GitHubStand, o proxyrulestest.ServiceOptions) *proxyrulestest.Service {
	t.Helper()
	service, err := proxyrulestest.NewService(o)
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(stand.Answer)
	return service
}

// mintGitHubReadToken asks the stand-in at base for acme's installation token, for acme/widgets
// alone with contents and metadata at read, and answers it.
func mintGitHubReadToken(t *testing.T, client *http.Client, base string) string {
	t.Helper()
	body := `{"repositories": ["widgets"], "permissions": {"contents": "read", "metadata": "read"}}`
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/app/installations/41/access_tokens", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("mint acme's token for acme/widgets at the stand-in: %v", err)
	}
	defer answer.Body.Close()
	var minted struct {
		Token string `json:"token"`
	}
	if answer.StatusCode != http.StatusCreated || json.NewDecoder(answer.Body).Decode(&minted) != nil || minted.Token == "" {
		t.Fatalf("the stand-in answered the mint %d; want 201 and a token", answer.StatusCode)
	}
	return minted.Token
}

// sendToGitHubStand sends r, a request Rewrite carried, to the stand-in at base as the proxy port
// sends one upstream, its method, its path and its headers, and answers the stand-in's status.
func sendToGitHubStand(t *testing.T, client *http.Client, base string, r *Request) int {
	t.Helper()
	target := base + r.RawPath
	if r.Query != "" {
		target += "?" + r.Query
	}
	request, err := http.NewRequestWithContext(t.Context(), r.Method, target, strings.NewReader(r.Body))
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range r.Headers {
		request.Header.Add(header[0], header[1])
	}
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("send %s %s to the stand-in: %v", r.Method, r.Path, err)
	}
	defer answer.Body.Close()
	_, _ = io.Copy(io.Discard, answer.Body)
	return answer.StatusCode
}
