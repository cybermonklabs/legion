// packages/envoy/internal/cipher/proxy/github_token_secret_test.go
//
// The rows about a stored token secret the chooser routes (a routed name whose value is one
// token, such as a person's token serving public upstream repositories): its token reaches
// everything its account reaches, and writes are the boundary, reads are not. A read (a GET or
// HEAD, or a GraphQL document of no mutation) goes under it as the chooser routed it, by the
// header or a repository the call names, and may read whatever the token reads. A REST write goes
// under it only where its path names a repository it serves and its body names no account it does
// not serve. A GraphQL mutation goes under it only where it is its document's one operation, each
// of its root fields is a mutation of one repository's object named by a node id, and GitHub,
// asked under the token, reads each such id as an object of a repository it serves. An
// installation's token needs none of this: GitHub refuses it on another installation's
// repository.
package proxy

import (
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// tokenGrantRig is a routed rig of an App over acme and beta and a stored token serving
// upstream/*, the shape of an agent's grant once a person's token of public repositories is
// routed beside the agent's App.
func tokenGrantRig(t *testing.T) *routedRig {
	t.Helper()
	return newRoutedRig(t, routedStand(),
		appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"),
		tokenRouted(routedPublic, []string{"upstream/*"}, "upstream"))
}

// isLookup reports whether the stand's call is one the proxy made to read whose a repository or
// a node is (an owner lookup: GET /repositories/{id}, or nodes(ids:)), not the command's call.
func isLookup(call proxyrulestest.GitHubCall) bool {
	return strings.HasPrefix(call.Path, "/repositories/") && call.Method == http.MethodGet || call.GraphQL == "nodes"
}

// checkTokenCarried checks that a call went out under the stored token: the proxy refused nothing
// of it, the stand saw its path, whatever it answered, in a call that is no nodes(ids:) read, and
// the proxy wrote its call line, the calls'th, naming the token secret, no slot (a value slot is
// named by none), the account upstream and source, where the chooser read it. An owner lookup
// writes no such line (logCapture.calls), so the line is the command's own.
func checkTokenCarried(t *testing.T, rr *routedRig, what string, calls, seen int, path, source string, answer *http.Response, body string) {
	t.Helper()
	if strings.HasPrefix(body, "airlock:") {
		t.Errorf("%s: the proxy answered %d %s; want it carried to GitHub", what, answer.StatusCode, body)
		return
	}
	testwait.Until(t, what+": the stand to see a call of "+path, func() (bool, bool) {
		return true, slices.ContainsFunc(rr.standCalls(seen), func(call proxyrulestest.GitHubCall) bool { return call.Path == path && call.GraphQL != "nodes" })
	})
	checkAccountLine(t, what, rr.logs.callsAtLeast(t, calls+1)[calls], routedPublic, "", "upstream", source, 0)
}

// checkTokenRefused checks that a call the token rule refused was answered 403
// GITHUB_REPOSITORY_NOT_SERVED naming the token secret and words, that it wrote no call line, and
// that the stand saw nothing of it but the lookups (isLookup), which write lines of their own.
func checkTokenRefused(t *testing.T, rr *routedRig, what string, calls, seen int, answer *http.Response, body string, words ...string) {
	t.Helper()
	checkRefused(t, rr.rig, what, answer, body, http.StatusForbidden, refusedNotServed, append([]string{routedPublic, "stored token"}, words...)...)
	checkNothingSent(t, rr, what, calls, seen)
}

// checkNothingSent checks that a refused call wrote no call line and that the stand saw nothing of
// it but the lookups (isLookup).
func checkNothingSent(t *testing.T, rr *routedRig, what string, calls, seen int) {
	t.Helper()
	if got := len(rr.logs.calls()); got != calls {
		t.Errorf("%s: the proxy wrote %d call lines, %d before it; want none for a refused call", what, got, calls)
	}
	for _, call := range rr.standCalls(seen) {
		if !isLookup(call) {
			t.Errorf("%s: the stand saw %+v; want nothing of a refused call", what, call)
		}
	}
}

// TestAStoredTokenReadsAsRoutedAndWritesOnlyToAPathOfARepositoryItServes: a GET goes under a
// stored token as the chooser routed it, so the authenticated user's repositories and the
// notifications with Cipher-Repository naming upstream/u, a code search of upstream/u, the
// organization upstream and upstream/u by its id each go out under it. A write (any method but
// GET and HEAD) goes under it only where its path names a repository it serves: a POST to
// upstream/u's issue comments goes out, and a write named by the header alone, to an account's
// route, to a repository by its id and to Event Streams is each refused 403
// GITHUB_REPOSITORY_NOT_SERVED before GitHub sees it. The named reverts:
// proxy-token-secret-any-path, proxy-token-secret-writes-by-header,
// proxy-token-secret-account-route-writes and proxy-token-secret-reads-held.
func TestAStoredTokenReadsAsRoutedAndWritesOnlyToAPathOfARepositoryItServes(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	header := []string{"Cipher-Repository", "upstream/u"}
	for _, row := range []struct {
		what, method, path, body, seen, source string
		headers                                []string
	}{
		{"a read of the authenticated user's repositories, the header naming upstream/u", http.MethodGet, "/user/repos", "", "/user/repos", "header", header},
		{"a read of the notifications, the header naming upstream/u", http.MethodGet, "/notifications", "", "/notifications", "header", header},
		{"a code search of upstream/u", http.MethodGet, "/search/code?q=repo:upstream/u+secret", "", "/search/code", "search", nil},
		{"a read of the organization upstream", http.MethodGet, "/orgs/upstream", "", "/orgs/upstream", "path", nil},
		{"a read of upstream/u by its id", http.MethodGet, "/repositories/303", "", "/repositories/303", "path", nil},
		{"a HEAD of upstream/u", http.MethodHead, "/repos/upstream/u", "", "/repos/upstream/u", "path", nil},
		{"a comment on upstream/u's issue", http.MethodPost, "/repos/upstream/u/issues/1/comments", `{"body":"x"}`, "/repos/upstream/u/issues/1/comments", "path", nil},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(row.method, row.path, row.body, held, row.headers...)
		checkTokenCarried(t, rr, row.what, calls, seen, row.seen, row.source, answer, body)
	}
	for _, row := range []struct {
		what, method, path, body string
		headers                  []string
	}{
		{"a repository created as the token's owner, the header naming upstream/u", http.MethodPost, "/user/repos", `{"name":"x"}`, header},
		{"a star of upstream/u by the user's route, the header naming upstream/u", http.MethodPut, "/user/starred/upstream/u", "", header},
		{"a repository created in the organization upstream", http.MethodPost, "/orgs/upstream/repos", `{"name":"x"}`, nil},
		{"a membership of the organization upstream", http.MethodPut, "/orgs/upstream/memberships/ada", `{"role":"admin"}`, nil},
		{"a member removed from the organization upstream", http.MethodDelete, "/orgs/upstream/members/ada", "", nil},
		{"an issue of upstream/u named by its id", http.MethodPost, "/repositories/303/issues", `{"title":"x"}`, nil},
		{"an Event Streams subscription to upstream/u's pull request", http.MethodPost, "/event-subscriptions", subscribe("https://github.com/upstream/u/pull/1"), nil},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(row.method, row.path, row.body, held, row.headers...)
		checkTokenRefused(t, rr, row.what, calls, seen, answer, body, row.method, "path names none")
	}
}

// TestAStoredTokensWriteNamingAnAccountInItsBodyIsHeldToItsServes: a REST write whose path names
// upstream/u, which the token serves, can make something in another account through its body: a
// fork into the organization its organization names, a repository generated under its owner, a
// transfer to its new_owner. Each such write goes out under the stored token only where the token
// serves every repository of the account the body names (an "OWNER/*" entry): into upstream it
// goes out, and into acme it is refused 403 GITHUB_REPOSITORY_NOT_SERVED naming acme before GitHub
// sees it, as is a write whose body is larger than the broker reads, which it cannot read for an
// account, and one whose body is no JSON object the broker reads: GitHub's parser takes a /* */
// comment, which Go's does not, so a fork or a transfer into acme with a comment before the name
// would otherwise pass unread. The named reverts: proxy-token-secret-body-accounts-unread and
// proxy-token-secret-unparsed-body-passed.
func TestAStoredTokensWriteNamingAnAccountInItsBodyIsHeldToItsServes(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	for _, row := range []struct{ what, path, body string }{
		{"a fork into upstream", "/repos/upstream/u/forks", `{"organization":"upstream"}`},
		{"a repository generated under upstream", "/repos/upstream/u/generate", `{"owner":"upstream","name":"x"}`},
		{"a transfer to upstream", "/repos/upstream/u/transfer", `{"new_owner":"Upstream"}`},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, row.path, row.body, held)
		checkTokenCarried(t, rr, row.what, calls, seen, row.path, "path", answer, body)
	}
	for _, row := range []struct{ what, path, body, says string }{
		{"a fork into acme", "/repos/upstream/u/forks", `{"organization":"acme"}`, "acme"},
		{"a repository generated under acme", "/repos/upstream/u/generate", `{"owner":"acme","name":"x"}`, "acme"},
		{"a transfer to acme", "/repos/upstream/u/transfer", `{"new_owner":"acme"}`, "acme"},
		{"a fork into upstream past the body the broker reads", "/repos/upstream/u/forks", `{"organization":"upstream","pad":"` + strings.Repeat("x", 1<<20) + `"}`, "larger"},
		{"a fork into acme, a comment before its organization", "/repos/upstream/u/forks", `{"organization": /*c*/ "acme"}`, "JSON"},
		{"a transfer to acme, a comment before its new_owner", "/repos/upstream/u/transfer", `{"new_owner": /*c*/ "acme"}`, "JSON"},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, row.path, row.body, held)
		checkTokenRefused(t, rr, row.what, calls, seen, answer, body, row.says)
	}
}

// TestAStoredTokenSendsAGraphQLMutationOnlyInsideItsServes: a GraphQL document of no mutation is a
// read and goes under a stored token as the chooser routed it - viewer by the header alone,
// viewer and an unqualified search beside upstream/u, two queries, a project's node id beside
// upstream/u. A mutation goes under it only where it is its document's one operation, each of its
// root fields is a mutation of one repository's object named by a node id (storedTokenMutations),
// and GitHub, asked under the token (nodes(ids:)), reads each such id as an object of a repository
// the token serves: a comment on upstream/u's pull request by its id, by gh's input object, and
// under an alias, and an issue created in upstream/u by its id, each go out. A mutation the broker
// does not send a token on, named by the header alone; one of a listed field beside an unlisted
// one; one holding a project's node id, or a user's legacy id written with dots, which GitHub reads
// as the id written plainly; one beside a query in its document; one of no root field; and a body
// the broker does not read are each refused 403 GITHUB_REPOSITORY_NOT_SERVED, naming the part
// refused, before GitHub sees it. The named reverts: proxy-token-secret-root-fields-unlisted,
// proxy-token-secret-operations, proxy-token-secret-unread-node-ids,
// proxy-token-secret-legacy-ids-strict, proxy-token-secret-unread-body and
// proxy-token-secret-queries-held.
func TestAStoredTokenSendsAGraphQLMutationOnlyInsideItsServes(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	header := []string{"Cipher-Repository", "upstream/u"}
	const repository = `repository(owner:"upstream",name:"u"){id}`
	const comment = `addComment(input:{subjectId:$id,body:"x"}){clientMutationId}`
	pullID := proxyrulestest.GitHubNodeID("PR", 303, 1)
	pull := `{"id":"` + pullID + `"}`
	project := proxyrulestest.GitHubNodeID("PVT", 303, 9)
	for _, row := range []struct {
		what, body, source string
		headers            []string
	}{
		{"viewer, the header naming upstream/u", graphQL(`query{viewer{login}}`, `{}`), "header", header},
		{"viewer and an unqualified search beside upstream/u", graphQL(`query{`+repository+` viewer{login} search(query:"secret",type:REPOSITORY,first:1){repositoryCount}}`, `{}`), "graphql", nil},
		{"two queries beside upstream/u", graphQL(`query A{`+repository+`} query B{viewer{login}}`, `{}`), "graphql", nil},
		{"a project's node id beside upstream/u", graphQL(`query($p:ID!){`+repository+` node(id:$p){id}}`, `{"p":"`+project+`"}`), "graphql", nil},
		{"a comment on upstream/u's pull request by its id", graphQL(`mutation($id:ID!){`+comment+`}`, pull), "node-id", nil},
		{"a comment on upstream/u's pull request by gh's input object", graphQL(`mutation CommentCreate($input:AddCommentInput!){addComment(input:$input){commentEdge{node{url}}}}`, `{"input":{"subjectId":"`+pullID+`","body":"x"}}`), "node-id", nil},
		{"a comment on upstream/u's pull request under an alias", graphQL(`mutation($id:ID!){made:`+comment+`}`, pull), "node-id", nil},
		{"an issue created in upstream/u by its id", graphQL(`mutation($r:ID!){createIssue(input:{repositoryId:$r,title:"x"}){issue{url}}}`, `{"r":"`+proxyrulestest.GitHubRepositoryNodeID(303)+`"}`), "node-id", nil},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, held, row.headers...)
		checkTokenCarried(t, rr, row.what, calls, seen, "/graphql", row.source, answer, body)
	}
	for _, row := range []struct {
		what, body, says string
		headers          []string
	}{
		{"a status set as the token's owner, the header naming upstream/u", graphQL(`mutation{changeUserStatus(input:{message:"x"}){clientMutationId}}`, `{}`), "changeUserStatus", header},
		{"a status set beside a comment on upstream/u's pull request, a second root field", graphQL(`mutation($id:ID!){a:`+comment+` b:changeUserStatus(input:{message:"x"}){clientMutationId}}`, pull), "changeUserStatus", nil},
		{"upstream/u's pull request added to a project by the project's node id", graphQL(`mutation($p:ID!,$id:ID!){addProjectV2ItemById(input:{projectId:$p,contentId:$id}){item{id}}}`, `{"p":"`+project+`","id":"`+pullID+`"}`), "addProjectV2ItemById", nil},
		{"an issue of upstream/u put in a project by the project's node id", graphQL(`mutation($r:ID!,$p:ID!){createIssue(input:{repositoryId:$r,title:"x",projectIds:[$p]}){issue{url}}}`, `{"r":"`+proxyrulestest.GitHubRepositoryNodeID(303)+`","p":"`+project+`"}`), "node id", nil},
		{"an issue of upstream/u assigned to a user by a legacy id written with dots", graphQL(`mutation($r:ID!,$a:ID!){createIssue(input:{repositoryId:$r,title:"x",assigneeIds:[$a]}){issue{url}}}`, `{"r":"`+proxyrulestest.GitHubRepositoryNodeID(303)+`","a":"MDQ6.VXNl.cjEyMw=="}`), "node id", nil},
		{"a comment beside a query in one document", graphQL(`query A{viewer{login}} mutation B($id:ID!){`+comment+`}`, pull), "operations", nil},
		{"a mutation of no root field, the header naming upstream/u", graphQL(`mutation{}`, `{}`), "no root field", header},
		{"a batch of a comment the broker does not read, the header naming upstream/u", `[` + graphQL(`mutation($id:ID!){`+comment+`}`, pull) + `]`, "cannot tell", header},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, held, row.headers...)
		checkTokenRefused(t, rr, row.what, calls, seen, answer, body, row.says)
	}
}

// TestAStoredTokenCarriesMarkdownThatIsNotALegacyID covers both input variables and literals.
func TestAStoredTokenCarriesMarkdownThatIsNotALegacyID(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	pullID := proxyrulestest.GitHubNodeID("PR", 303, 1)
	repository := proxyrulestest.GitHubRepositoryNodeID(303)
	// Legacy base64 decoding gives the first string a leading 2 and a colon, but no type name.
	const markdown = "Moved to [`docs/testing/which-tests-a-ci-job-ran.md`](testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran)."
	rows := []struct{ name, request string }{
		{"comment body in an input variable", graphQL(`mutation($input:AddCommentInput!){addComment(input:$input){clientMutationId}}`,
			`{"input":{"subjectId":"`+pullID+`","body":"`+markdown+`"}}`)},
		{"issue title in a document literal", graphQL(`mutation($r:ID!){createIssue(input:{repositoryId:$r,title:"Make Oil changes"}){issue{url}}}`,
			`{"r":"`+repository+`"}`)},
	}
	for _, decoded := range []string{
		"99:Issue9", "06:Issue9", "05:issue9", "02:I!9", "02:Issue9",
		"0x5:Issue9", "0o5:Issue9", "05:Issue0b1", "0d_5:Issue9", "05:Issue0d_9",
	} {
		text := base64.StdEncoding.EncodeToString([]byte(decoded))
		rows = append(rows, struct{ name, request string }{decoded, graphQL(`mutation($r:ID!,$title:String!){createIssue(input:{repositoryId:$r,title:$title}){issue{url}}}`,
			`{"r":"`+repository+`","title":"`+text+`"}`)})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
			answer, body := rr.call(http.MethodPost, "/graphql", row.request, held)
			checkTokenCarried(t, rr, row.name, calls, seen, "/graphql", "node-id", answer, body)
		})
	}
}

// TestAStoredTokenRefusalDoesNotQuoteLegacyIDs checks both broker output surfaces.
func TestAStoredTokenRefusalDoesNotQuoteLegacyIDs(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	const unread = "MDQ6.VXNl.cjEyMw==UNREAD_CANARY"
	const readable = "MDEwOlJlcG9zaXRvcnkzMDM=READABLECANARY"
	repository := proxyrulestest.GitHubRepositoryNodeID(303)
	for _, row := range []struct{ name, request, raw, marker, reason, field string }{
		{"unread input variable", graphQL(`mutation($r:ID!,$a:ID!){createIssue(input:{repositoryId:$r,title:"x",assigneeIds:[$a]}){issue{url}}}`,
			`{"r":"`+repository+`","a":"`+unread+`"}`), unread, "UNREAD_CANARY", "does not read", "GraphQL input"},
		{"unread document literal", graphQL(`mutation($r:ID!){createIssue(input:{repositoryId:$r,title:"`+unread+`"}){issue{url}}}`,
			`{"r":"`+repository+`"}`), unread, "UNREAD_CANARY", "does not read", "GraphQL input"},
		{"unexpected root literal", graphQL(`mutation($r:ID!){createIssue(input:{repositoryId:$r,title:"x"}){issue{url}} "`+unread+`"}`,
			`{"r":"`+repository+`"}`), unread, "UNREAD_CANARY", "does not read", "mutation's root"},
		{"readable branch update target", graphQL(`mutation($id:ID!){updatePullRequestBranch(input:{pullRequestId:$id}){clientMutationId}}`,
			`{"id":"`+readable+`"}`), readable, "READABLECANARY", "head repository", "target"},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
			answer, body := rr.call(http.MethodPost, "/graphql", row.request, held)
			checkTokenRefused(t, rr, row.name, calls, seen, answer, body, row.reason, row.field)
			if strings.Contains(body, row.raw) || strings.Contains(body, row.marker) {
				t.Error("the HTTP refusal quotes the input value")
			}
			logs := rr.logs.refusals()
			if len(logs) == 0 {
				t.Fatal("no refusal log")
			}
			reason, _ := logs[len(logs)-1].fields["reason"].(string)
			if !strings.Contains(reason, row.reason) || !strings.Contains(reason, row.field) {
				t.Error("the refusal log does not name the reason and field")
			}
			if strings.Contains(reason, row.raw) || strings.Contains(reason, row.marker) {
				t.Error("the refusal log quotes the input value")
			}
		})
	}
}

// TestStoredTokenClassifiesGraphQLStringsOnce measures only the stored-token check, not parsing.
func TestStoredTokenClassifiesGraphQLStringsOnce(t *testing.T) {
	pull := proxyrulestest.GitHubNodeID("PR", 303, 1)
	request := parseGitHubGraphQL([]byte(graphQL(`mutation($id:ID!,$text:[String!]!){addComment(input:{subjectId:$id,body:"x",clientMutationId:$text}){clientMutationId}}`,
		`{"id":"`+pull+`","text":[]}`)))
	allocs := func(request githubGraphQL) float64 {
		return testing.AllocsPerRun(20, func() {
			reason, write := graphQLStoredTokenRefusal(request)
			if reason != "" || len(write.targets) != 1 || len(write.others) != 0 {
				t.Fatalf("want only one target and no refusal; got %q, %d targets, %d other ids", reason, len(write.targets), len(write.others))
			}
		})
	}
	without := allocs(request)
	const count = 24
	text := make([]any, count)
	for i := range text {
		// Decodes to leading digits without a colon, so the legacy decoder must rule it out.
		text[i] = strings.Repeat("MDAw", 256)
	}
	request.variables["text"] = text
	if added := allocs(request) - without; added > count {
		t.Errorf("%g additional allocations for %d strings; want at most one per string", added, count)
	}
}

// TestEarlierLegacyIDForms still classifies the positive spellings from the GitHub reviews.
func TestEarlierLegacyIDForms(t *testing.T) {
	request := parseGitHubGraphQL([]byte(graphQL(`mutation($r:ID!,$id:ID!){createIssue(input:{repositoryId:$r,parentIssueId:$id,title:"x"}){issue{url}}}`,
		`{"r":"`+proxyrulestest.GitHubRepositoryNodeID(303)+`","id":""}`)))
	for _, encoded := range []string{
		"MDU6SXNzdWUxOQ", "MDU6.SXNz.dWUxOQ==", "MDU6SXNz dWUxOQ==",
		" MDU6SXNzdWUxOQ==", "MDU6SXNzdWUxOQ==!!", "MDU6SXNzdWUxOQA",
		"=MDU6SXNzdWUxOQ==", "MDU6=SXNzdWUxOQ==", "MDU6S=XNzdWUxOQ==", "M=DU6SXNzdWUxOQ",
		"MDU6SXNzdWU5AB",
	} {
		request.variables["id"] = encoded
		if why, _ := graphQLStoredTokenRefusal(request); !strings.Contains(why, "does not read") {
			t.Errorf("base64 spelling %q should still be treated as an unread legacy id", encoded)
		}
	}
	for _, decoded := range []string{
		"05:Issue9", "5:Issue9", "+05:Issue9", " 05:Issue9", "0_5:Issue9", "+5:Issue9", "5 :Issue9",
		"05:Issue9x", "05:Issue9 ", "05:Issue 9", "05:Issue+9", "05:Issue9_8", "05:Issue9.0",
		"05:Issue9;x", "05:Issue9xyz", "05:Issue\t9", "4:User1 ", "04:User1x",
		"0d5:Issue9", "0D5:Issue9", "+0d5:Issue9", "05:Issue0d9", "04:User0D1",
		// A GraphQL type can also contain digits; a digit in its name is not free text.
		"09:ProjectV29",
	} {
		request.variables["id"] = base64.StdEncoding.EncodeToString([]byte(decoded))
		if why, _ := graphQLStoredTokenRefusal(request); !strings.Contains(why, "does not read") {
			t.Errorf("decoded spelling %q should still be treated as an unread legacy id", decoded)
		}
	}
	for _, decoded := range []string{"10:Repository303", "010:Repository303x", "010:Repository +3_0_3", "0d10:Repository303"} {
		id := base64.StdEncoding.EncodeToString([]byte(decoded))
		if repo, ok := repositoryIDOfNodeID(id); !ok || repo != 303 {
			t.Errorf("decoded spelling %q should still name repository 303", decoded)
		}
		request.variables["id"] = id
		why, write := graphQLStoredTokenRefusal(request)
		if why != "" || !slices.Equal(write.others, []string{id}) {
			t.Errorf("decoded spelling %q should be held for repository verification", decoded)
		}
	}
}

// TestAStoredTokensMutationNamedByUnusedVariablesNamesNoAccount: a mutation the broker does not
// send a token on - a status set, or a commit created on a branch the input names by
// repositoryNameWithOwner - whose request names upstream/u only in the variables owner and repo,
// which its document does not use, names no account, so it is refused 400 GITHUB_ACCOUNT_UNNAMED
// before GitHub sees it, as GitHub would read no such name. The named revert:
// proxy-graphql-names-unused-variables, under which the chooser hands it to the token.
func TestAStoredTokensMutationNamedByUnusedVariablesNamesNoAccount(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	for _, row := range []struct{ what, body string }{
		{"a status set", graphQL(`mutation{changeUserStatus(input:{message:"x"}){clientMutationId}}`, `{"owner":"upstream","repo":"u"}`)},
		{"a commit created on acme/a's main", graphQL(`mutation($input:CreateCommitOnBranchInput!){createCommitOnBranch(input:$input){commit{url}}}`,
			`{"input":{"branch":{"repositoryNameWithOwner":"acme/a","branchName":"main"},"message":{"headline":"x"},"expectedHeadOid":"0000000000000000000000000000000000000000"},"owner":"upstream","repo":"u"}`)},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, held)
		checkRefused(t, rr.rig, row.what+" named by unused variables", answer, body, http.StatusBadRequest, refusedUnnamed)
		checkNothingSent(t, rr, row.what+" named by unused variables", calls, seen)
	}
}

// TestARootFragmentOfAStoredTokensMutationIsRefused: a mutation whose root holds a fragment - a
// spread of a fragment defined on Mutation, or an inline fragment - is refused 403
// GITHUB_REPOSITORY_NOT_SERVED, naming the fragment, even beside a comment on upstream/u's pull
// request: the broker holds each root field of a mutation to its list, and a fragment's fields
// are root fields it would not read. The named revert: proxy-token-secret-root-fragments.
func TestARootFragmentOfAStoredTokensMutationIsRefused(t *testing.T) {
	rr := tokenGrantRig(t)
	held := rr.holder(routedPublic, "")
	pull := `{"id":"` + proxyrulestest.GitHubNodeID("PR", 303, 1) + `"}`
	const comment = `addComment(input:{subjectId:$id,body:"x"}){clientMutationId}`
	const status = `changeUserStatus(input:{message:"x"}){clientMutationId}`
	for _, row := range []struct{ what, body string }{
		{"a spread of a fragment on Mutation", graphQL(`mutation($id:ID!){`+comment+` ...F} fragment F on Mutation{`+status+`}`, pull)},
		{"an inline fragment", graphQL(`mutation($id:ID!){`+comment+` ... on Mutation{`+status+`}}`, pull)},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", row.body, held)
		checkTokenRefused(t, rr, row.what+" at a mutation's root", calls, seen, answer, body, "fragment")
	}
}

// TestAForgedNodeIDIsReadByTheObjectItNames: GitHub reads a node id by the object it names and
// ignores the repository id written in it, so an id written with upstream/u's repository id and
// the number of a pull request of beta/b (public, and served by no secret of the grant) reaches
// that pull request. The chooser reads the written id and hands the comment to the stored token
// serving upstream/*; the broker asks GitHub under the token which repository each target is in,
// reads beta/b, and refuses the comment 403 GITHUB_REPOSITORY_NOT_SERVED naming beta/b. A forged
// id of a pull request of acme/a, which the token does not see, is refused naming the node GitHub
// shows it none of. Nothing reaches GitHub but the lookups. The named revert:
// proxy-token-secret-targets-trusted.
func TestAForgedNodeIDIsReadByTheObjectItNames(t *testing.T) {
	options := routedStand()
	options.PublicRepositories = append(options.PublicRepositories, "beta/b")
	rr := newRoutedRig(t, options,
		appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"),
		tokenRouted(routedPublic, []string{"upstream/*"}, "upstream"))
	rr.stand.PlaceObject("PR", 77, 1415231272)
	rr.stand.PlaceObject("PR", 78, 101)
	held := rr.holder(routedPublic, "")
	const comment = `mutation($id:ID!){addComment(input:{subjectId:$id,body:"x"}){clientMutationId}}`
	for _, row := range []struct {
		what   string
		object int64
		says   string
	}{
		{"a comment by an id of beta/b's pull request written with upstream/u's repository id", 77, "beta/b"},
		{"a comment by an id of acme/a's pull request written with upstream/u's repository id", 78, "no node"},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(http.MethodPost, "/graphql", graphQL(comment, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 303, row.object)+`"}`), held)
		checkTokenRefused(t, rr, row.what, calls, seen, answer, body, row.says)
	}
}

// TestAReviewThroughAStoredTokensServedRepositoryIsRefused: the review approval a stored token's
// header once let through, addPullRequestReview of a pull request of acme (an App's account) with
// Cipher-Repository naming the token's upstream/u, is refused before GitHub sees it, both in a
// grant beside the App and in a grant of the token alone, and no review goes out as the token's
// owner.
func TestAReviewThroughAStoredTokensServedRepositoryIsRefused(t *testing.T) {
	const approve = `mutation($id:ID!){addPullRequestReview(input:{pullRequestId:$id,event:APPROVE}){clientMutationId}}`
	body := graphQL(approve, `{"id":"`+proxyrulestest.GitHubNodeID("PR", 101, 7)+`"}`)
	for _, rr := range []*routedRig{tokenGrantRig(t), newRoutedRig(t, routedStand(), tokenRouted(routedPublic, []string{"upstream/*"}, "upstream"))} {
		calls := len(rr.logs.calls())
		answer, text := rr.call(http.MethodPost, "/graphql", body, rr.holder(routedPublic, ""), "Cipher-Repository", "upstream/u")
		if answer.StatusCode < 400 || answer.StatusCode >= 500 {
			t.Errorf("the approval of acme/a's pull request through upstream/u answered %d %s; want it refused", answer.StatusCode, text)
		}
		for _, call := range rr.standCalls(0) {
			if call.Path == "/graphql" {
				t.Errorf("the stand saw %+v; want no GraphQL call", call)
			}
		}
		if got := len(rr.logs.calls()); got != calls {
			t.Errorf("the proxy wrote %d call lines, %d before it; want none", got, calls)
		}
	}
}

// readOnlyRows are the read-only public-upstream profile's allow rows: GET and HEAD on every
// path, and POST /graphql by a row of the operation query, which admits a document of one
// operation, a query.
var readOnlyRows = []proxyrules.Allow{
	{Method: http.MethodGet, PathPrefix: "/"},
	{Method: http.MethodHead, PathPrefix: "/"},
	{Method: http.MethodPost, PathPrefix: "/graphql", Operation: proxyrules.OperationQuery},
}

// TestReadOnlyTokenServesAGraphQLQueryAndRefusesAMutation: a stored token whose profile allows
// GET, HEAD and POST /graphql by a row of the operation query - gh's repo view, pr list, pr view
// and issue view are GraphQL queries - serves a GraphQL request only where its document is one
// operation, a query. Routed, a query of upstream/u by name, its shorthand form, and a REST read
// of upstream/u go out under the token; a mutation of upstream/u's pull request, two queries and a
// subscription are each refused 403 REQUEST_NOT_ALLOWED before GitHub sees them, and so is a REST
// write, which no row admits, while a query beside a mutation is the stored token's write rule's
// to refuse first. Unrouted, the same rows hold the same token: a query goes out, and a mutation
// and a batch the broker does not read are refused. The named reverts:
// proxy-graphql-query-row-admits-a-mutation, proxy-graphql-query-row-admits-two-operations and
// proxy-graphql-query-row-refuses-the-query.
func TestReadOnlyTokenServesAGraphQLQueryAndRefusesAMutation(t *testing.T) {
	routed := tokenRouted(routedPublic, []string{"upstream/*"}, "upstream")
	routed.allow = readOnlyRows
	rr := newRoutedRig(t, routedStand(), routed)
	unrouted := tokenRouted(routedPublic, nil, "upstream")
	unrouted.allow = readOnlyRows
	plain := newRoutedRig(t, routedStand(), unrouted)
	const repository = `repository(owner:"upstream",name:"u"){id}`
	const comment = `addComment(input:{subjectId:$id,body:"x"}){clientMutationId}`
	pull := `{"id":"` + proxyrulestest.GitHubNodeID("PR", 303, 1) + `"}`
	for _, row := range []struct {
		what, method, path, body, source string
	}{
		{"a query of upstream/u", http.MethodPost, "/graphql", graphQL(`query{`+repository+`}`, `{}`), "graphql"},
		{"a query of upstream/u in the shorthand form", http.MethodPost, "/graphql", graphQL(`{`+repository+`}`, `{}`), "graphql"},
		{"a REST read of upstream/u", http.MethodGet, "/repos/upstream/u", "", "path"},
	} {
		calls, seen := len(rr.logs.calls()), len(rr.standCalls(0))
		answer, body := rr.call(row.method, row.path, row.body, rr.holder(routedPublic, ""))
		checkTokenCarried(t, rr, row.what, calls, seen, row.path, row.source, answer, body)
	}
	seen := len(plain.standCalls(0))
	answer, body := plain.call(http.MethodPost, "/graphql", graphQL(`query{`+repository+`}`, `{}`), plain.holder(routedPublic, ""))
	if strings.HasPrefix(body, "airlock:") {
		t.Errorf("an unrouted query of upstream/u: the proxy answered %d %s; want it carried", answer.StatusCode, body)
	} else {
		testwait.Until(t, "the stand to see the unrouted query", func() (bool, bool) { return true, len(plain.standCalls(seen)) == 1 })
	}
	for _, row := range []struct {
		rig                            *routedRig
		what, method, path, body, code string
		says                           string
	}{
		{rr, "a comment on upstream/u's pull request", http.MethodPost, "/graphql", graphQL(`mutation($id:ID!){`+comment+`}`, pull), codeNotAllowed, "a mutation"},
		{rr, "two queries of upstream/u", http.MethodPost, "/graphql", graphQL(`query A{`+repository+`} query B{`+repository+`}`, `{}`), codeNotAllowed, "2 operations"},
		{rr, "a subscription", http.MethodPost, "/graphql", graphQL(`subscription{`+repository+`}`, `{}`), codeNotAllowed, "a subscription"},
		{rr, "a REST comment on upstream/u's issue", http.MethodPost, "/repos/upstream/u/issues/1/comments", `{"body":"x"}`, codeNotAllowed, "not allowed by the profile's rule"},
		{rr, "a query beside a comment in one document", http.MethodPost, "/graphql", graphQL(`query A{`+repository+`} mutation B($id:ID!){`+comment+`}`, pull), refusedNotServed, "operations"},
		{plain, "an unrouted comment on upstream/u's pull request", http.MethodPost, "/graphql", graphQL(`mutation($id:ID!){`+comment+`}`, pull), codeNotAllowed, "a mutation"},
		{plain, "an unrouted batch of a query", http.MethodPost, "/graphql", `[` + graphQL(`query{`+repository+`}`, `{}`) + `]`, codeNotAllowed, "no GraphQL request"},
	} {
		calls, seen := len(row.rig.logs.calls()), len(row.rig.standCalls(0))
		answer, body := row.rig.call(row.method, row.path, row.body, row.rig.holder(routedPublic, ""))
		checkRefused(t, row.rig.rig, row.what, answer, body, http.StatusForbidden, row.code, row.says)
		checkNothingSent(t, row.rig, row.what, calls, seen)
	}
}

// TestAStoredTokensWriteLandsInsideItsServes: a write under a stored token lands where GitHub puts
// it, not only where its text says, so the broker asks GitHub, in the one nodes(ids:) read it
// makes under the token, about each place a write can land:
//   - a branch update writes the pull request's head repository: upstream/u's pull request whose
//     head is upstream/u goes out, and one whose head is on beta/b, a fork the token does not
//     serve, is refused naming beta/b, by updatePullRequestBranch and by REST's PUT
//     /repos/OWNER/REPO/pulls/N/update-branch alike. GitHub reads a REST number by its leading
//     digits (pulls/2abc and pulls/2;x are pull request 2), and routes a path segment by segment,
//     an encoded slash inside one (pulls/2%2Fx is pull request 2), so a number that is not
//     digits alone, or past GraphQL's Int, which the read cannot ask about, is refused;
//   - every node id the mutation's input holds, not only its target, must be an object of a
//     repository the token serves: an issue of upstream/u under a parent issue of upstream/u goes
//     out, and under a parent issue GitHub reads as beta/b's (its id written with upstream/u's
//     repository id, so the chooser reads upstream/u) is refused naming beta/b. A parent named by
//     a legacy id, whose repository the broker does not read, is refused as such, in each form
//     GitHub resolves to issue 9 (2026-12-21 probes of node(id:)): written with dots, with no
//     padding, with a "=" where a group of four holds its first or second character (Ruby's
//     unpack("m") drops it), with a byte after it that decodes to a NUL, and the base64 of the
//     text with a length of one digit, after a space or a sign, or written with an underscore,
//     and with an id after a space or followed by other text (Ruby's String#to_i reads both), as
//     is a user named so ("04:User1x");
//   - REST's sub-issue routes write the issue their body's sub_issue_id names, which may be in
//     another repository, also where the issue's number holds an encoded slash (issues/3%2Fx):
//     adding a sub-issue of upstream/u goes out, its parent kept or not
//     named, and adding or removing one GitHub reads as beta/b's is refused naming beta/b, as is
//     a sub_issue_id GitHub shows the token none of, or one that is no number; a replace_parent
//     moves the sub-issue from a parent the broker does not read, and is refused;
//   - a fork or a repository generated from upstream/u whose body names no account lands in the
//     token owner's own account, upstream: it goes out where the token serves upstream/*, and is
//     refused naming upstream where it serves upstream/u alone, with a body and with none, and
//     by a path naming forks or generate in any letter case, which the broker folds.
//
// Nothing of a refused write reaches GitHub but the lookups. A read GitHub answers 200 with no
// data (its GraphQL budget spent) is answered 502, a read not answered. The named reverts:
// proxy-token-secret-update-branch-head-unchecked, proxy-token-secret-rest-update-branch-unchecked,
// proxy-token-secret-rest-update-branch-number-unread, proxy-token-secret-input-ids-unread,
// proxy-token-secret-legacy-ids-strict, proxy-token-secret-legacy-ids-cut-at-padding,
// proxy-token-secret-legacy-ids-anchored, proxy-token-secret-sub-issue-unchecked,
// proxy-token-secret-replace-parent-unread, proxy-token-secret-own-account-unchecked,
// proxy-token-secret-own-account-case and proxy-owner-nodes-no-data-read.
func TestAStoredTokensWriteLandsInsideItsServes(t *testing.T) {
	options := routedStand()
	options.PublicRepositories = append(options.PublicRepositories, "beta/b")
	rig := func(serves ...string) *routedRig {
		rr := newRoutedRig(t, options,
			appRouted(routedApp, []string{"acme/*", "beta/*"}, "acme", "beta"),
			tokenRouted(routedPublic, serves, "upstream"))
		rr.stand.PlaceHead(2, 1415231272)
		rr.stand.PlaceObject("I", 9, 1415231272)
		rr.stand.PlaceObject("I", 11, 303)
		return rr
	}
	whole, one := rig("upstream/*"), rig("upstream/u")
	const update = `mutation($id:ID!){updatePullRequestBranch(input:{pullRequestId:$id}){clientMutationId}}`
	const create = `mutation($r:ID!,$p:ID!){createIssue(input:{repositoryId:$r,title:"x",parentIssueId:$p}){issue{url}}}`
	pull := func(object int64) string { return `{"id":"` + proxyrulestest.GitHubNodeID("PR", 303, object) + `"}` }
	under := func(parent int64) string {
		return `{"r":"` + proxyrulestest.GitHubRepositoryNodeID(303) + `","p":"` + proxyrulestest.GitHubNodeID("I", 303, parent) + `"}`
	}
	// underID is a parent named by an id as written: the legacy id of issue 9 is the base64 of
	// "05:Issue9" (MDU6SXNzdWU5), and of issue 19 that of "05:Issue19" (MDU6SXNzdWUxOQ==).
	underID := func(id string) string {
		return `{"r":"` + proxyrulestest.GitHubRepositoryNodeID(303) + `","p":"` + id + `"}`
	}
	for _, row := range []struct {
		rig                              *routedRig
		what, method, path, body, source string
	}{
		{whole, "a branch update of upstream/u's pull request whose head is upstream/u", http.MethodPost, "/graphql", graphQL(update, pull(1)), "node-id"},
		{whole, "a REST branch update of upstream/u's pull request whose head is upstream/u", http.MethodPut, "/repos/upstream/u/pulls/1/update-branch", `{}`, "path"},
		{whole, "an issue of upstream/u under a parent issue of upstream/u", http.MethodPost, "/graphql", graphQL(create, under(3)), "node-id"},
		{whole, "a sub-issue of upstream/u added to an issue of upstream/u", http.MethodPost, "/repos/upstream/u/issues/3/sub_issues", `{"sub_issue_id":11}`, "path"},
		{whole, "a sub-issue of upstream/u added to an issue of upstream/u, its parent kept", http.MethodPost, "/repos/upstream/u/issues/3/sub_issues", `{"sub_issue_id":11,"replace_parent":false}`, "path"},
		{whole, "a fork of upstream/u into its token owner's own account, upstream", http.MethodPost, "/repos/upstream/u/forks", `{}`, "path"},
		{whole, "a repository generated from upstream/u under its token owner's own account", http.MethodPost, "/repos/upstream/u/generate", `{"name":"x"}`, "path"},
	} {
		calls, seen := len(row.rig.logs.calls()), len(row.rig.standCalls(0))
		answer, body := row.rig.call(row.method, row.path, row.body, row.rig.holder(routedPublic, ""))
		checkTokenCarried(t, row.rig, row.what, calls, seen, row.path, row.source, answer, body)
	}
	type landingRow struct {
		rig                            *routedRig
		what, method, path, body, says string
	}
	refused := []landingRow{
		{whole, "a branch update of upstream/u's pull request whose head is beta/b", http.MethodPost, "/graphql", graphQL(update, pull(2)), "beta/b"},
		{whole, "a REST branch update of upstream/u's pull request whose head is beta/b", http.MethodPut, "/repos/upstream/u/pulls/2/update-branch", `{}`, "beta/b"},
		{whole, "a REST branch update of no body, whose head is beta/b", http.MethodPut, "/repos/upstream/u/pulls/2/update-branch", "", "beta/b"},
		{whole, "an issue of upstream/u under a parent issue GitHub reads as beta/b's", http.MethodPost, "/graphql", graphQL(create, under(9)), "beta/b"},
		{whole, "a sub-issue GitHub reads as beta/b's added to an issue of upstream/u", http.MethodPost, "/repos/upstream/u/issues/3/sub_issues", `{"sub_issue_id":9}`, "beta/b"},
		{whole, "a sub-issue GitHub reads as beta/b's removed from an issue of upstream/u", http.MethodDelete, "/repos/upstream/u/issues/3/sub_issue", `{"sub_issue_id":9}`, "beta/b"},
		{whole, "a sub-issue GitHub shows the token none of", http.MethodPost, "/repos/upstream/u/issues/3/sub_issues", `{"sub_issue_id":12}`, "no node"},
		{whole, "a sub_issue_id that is no number", http.MethodPost, "/repos/upstream/u/issues/3/sub_issues", `{"sub_issue_id":"9"}`, "sub_issue_id"},
		{whole, "a sub-issue of upstream/u moved from its current parent", http.MethodPost, "/repos/upstream/u/issues/3/sub_issues", `{"sub_issue_id":11,"replace_parent":true}`, "replace_parent"},
		{whole, "a REST branch update by a number GitHub reads as 2 and the broker does not", http.MethodPut, "/repos/upstream/u/pulls/2abc/update-branch", `{}`, "number"},
		{whole, "a REST branch update by a number with a parameter after it", http.MethodPut, "/repos/upstream/u/pulls/2;x/update-branch", `{}`, "number"},
		{whole, "a REST branch update by a number past GraphQL's Int", http.MethodPut, "/repos/upstream/u/pulls/3000000000/update-branch", `{}`, "number"},
		{whole, "a REST branch update by a number with an encoded slash after it", http.MethodPut, "/repos/upstream/u/pulls/2%2Fx/update-branch", `{}`, "number"},
		{whole, "a sub-issue GitHub reads as beta/b's added to an issue by a number with an encoded slash after it", http.MethodPost, "/repos/upstream/u/issues/3%2Fx/sub_issues", `{"sub_issue_id":9}`, "beta/b"},
		{whole, "an issue of upstream/u under a parent of beta/b by its legacy id", http.MethodPost, "/graphql", graphQL(create, underID("MDU6SXNzdWU5")), "does not read"},
		{whole, "an issue of upstream/u under a parent of beta/b by a legacy id written with dots", http.MethodPost, "/graphql", graphQL(create, underID("MDU6.SXNz.dWU5")), "does not read"},
		{whole, "an issue of upstream/u under a parent by a legacy id with no padding", http.MethodPost, "/graphql", graphQL(create, underID("MDU6SXNzdWUxOQ")), "does not read"},
		{whole, "an issue of upstream/u under a parent of beta/b by a decimal-prefixed legacy id", http.MethodPost, "/graphql",
			graphQL(create, underID(base64.StdEncoding.EncodeToString([]byte("0d5:Issue9")))), "does not read"},
		{one, "a fork of upstream/u into its token owner's own account, which it does not serve whole", http.MethodPost, "/repos/upstream/u/forks", `{}`, "upstream"},
		{one, "a fork of upstream/u of no body", http.MethodPost, "/repos/upstream/u/forks", "", "upstream"},
		{one, "a repository generated from upstream/u under its token owner's own account", http.MethodPost, "/repos/upstream/u/generate", `{"name":"x"}`, "upstream"},
		{one, "a fork of upstream/u by a path in another letter case, which the broker folds", http.MethodPost, "/repos/upstream/u/Forks", `{}`, "upstream"},
		{one, "a repository generated from upstream/u by a path in capitals", http.MethodPost, "/repos/upstream/u/GENERATE", `{"name":"x"}`, "upstream"},
	}
	// The base64 of "05:Issue9" is MDU6SXNzdWU5; each form below is one GitHub reads as issue 9.
	for _, form := range []struct{ what, id string }{
		{"after a =", "=MDU6SXNzdWU5"},
		{"with a = after its first character", "M=DU6SXNzdWU5"},
		{"with a = after its fourth character", "MDU6=SXNzdWU5"},
		{"with a = after its fifth character", "MDU6S=XNzdWU5"},
		{"with AB after it, a NUL", "MDU6SXNzdWU5AB"},
		{"of a length of one digit", "NTpJc3N1ZTk="},
		{"of a length after a space", "IDU6SXNzdWU5"},
		{"of a length after a sign", "KzU6SXNzdWU5"},
		{"of a length written with an underscore", "MF81Oklzc3VlOQ=="},
		{"of an id after a space", "MDU6SXNzdWUgOQ=="},
		{"of an id followed by xyz", "MDU6SXNzdWU5eHl6"},
		{"of an id followed by .0", "MDU6SXNzdWU5LjA="},
		{"of an id followed by a space", "MDU6SXNzdWU5IA=="},
		{"of an id followed by x", "MDU6SXNzdWU5eA=="},
	} {
		refused = append(refused, landingRow{whole, "an issue of upstream/u under a parent by a legacy id " + form.what, http.MethodPost, "/graphql", graphQL(create, underID(form.id)), "does not read"})
	}
	refused = append(refused, landingRow{whole, "an issue of upstream/u assigned to a user by a legacy id followed by x", http.MethodPost, "/graphql",
		graphQL(`mutation($r:ID!,$a:ID!){createIssue(input:{repositoryId:$r,title:"x",assigneeIds:[$a]}){issue{url}}}`, `{"r":"`+proxyrulestest.GitHubRepositoryNodeID(303)+`","a":"MDQ6VXNlcjF4"}`), "does not read"})
	for _, row := range refused {
		calls, seen := len(row.rig.logs.calls()), len(row.rig.standCalls(0))
		answer, body := row.rig.call(row.method, row.path, row.body, row.rig.holder(routedPublic, ""))
		checkTokenRefused(t, row.rig, row.what, calls, seen, answer, body, row.says)
	}
	// A read GitHub answers 200 with no data, as it answers a token whose GraphQL budget is spent,
	// says nothing of where the write lands: a REST branch update, whose read asks about no node
	// id, is answered 502 as a read not answered, not 403 as a pull request GitHub does not show.
	// As every 502 of the chooser's, it is no refusal of the call (no refusal line), and the stand
	// sees the lookup alone.
	whole.stand.SpendGraphQL()
	refusals, seen := len(whole.logs.refusals()), len(whole.standCalls(0))
	answer, body := whole.call(http.MethodPut, "/repos/upstream/u/pulls/1/update-branch", `{}`, whole.holder(routedPublic, ""))
	if answer.StatusCode != http.StatusBadGateway || !strings.Contains(body, "could not be read") {
		t.Errorf("a REST branch update whose read GitHub answered with no data: answered %d %q; want 502 saying GitHub's answer could not be read", answer.StatusCode, body)
	}
	if got := len(whole.logs.refusals()); got != refusals {
		t.Errorf("a REST branch update whose read GitHub answered with no data: the proxy wrote %d refusal lines, %d before it; want none: GitHub not answering is no refusal of the call", got, refusals)
	}
	for _, call := range whole.standCalls(seen) {
		if !isLookup(call) {
			t.Errorf("a REST branch update whose read GitHub answered with no data: the stand saw %+v; want the lookup alone", call)
		}
	}
}
