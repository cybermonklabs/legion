// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_nodes_test.go
//
// The GitHub stand-in's routes that read a repository by its id (github_nodes.go): GET
// /repositories/{id}, POST /graphql for the four fields the airlock's account choice is tested
// with, and GET /rate_limit, each answered by which installation's token the request carried, and
// the node ids the stand mints, which are GitHub's own form.
package proxyrulestest

import (
	"net/http"
	"strings"
	"testing"
)

// nodeStandOptions is the stand the rows below run against: two installations, acme's and
// beta's, one repository of each, and one public repository of an account neither is installed on.
func nodeStandOptions() GitHubOptions {
	return GitHubOptions{
		Installations:      map[string]int64{"acme": 7, "beta": 8},
		RepositoryIDs:      map[string]int64{"acme/widget": 101, "beta/b": 1415231272, "upstream/u": 303},
		PublicRepositories: []string{"upstream/u"},
	}
}

// standCall sends one request to the stand with token as its bearer, and answers its status and
// body.
func standCall(t *testing.T, service *Service, method, path, body, token string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, service.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	return answerOf(t, clientOf(service), request)
}

// TestTheGitHubStandsNodeIDsAreGitHubsOwn: the ids the stand mints are the form GitHub gives
// them, so a row that writes a real id and a row that mints one read the same repository: the
// MessagePack array [0, repository id, object id] of a pull request, and [0, repository id] of a
// repository's own id, each number in the 32-bit form GitHub writes below 2^32 and the 64-bit one
// above. The two real ids are a pull request of repository 1344760051 and the repository
// 1415231272.
func TestTheGitHubStandsNodeIDsAreGitHubsOwn(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{GitHubNodeID("PR", 1344760051, 1), "PR_kwDOUCdo884AAAAB"},
		{GitHubNodeID("PRR", 1344760051, 5480454646), "PRR_kwDOUCdo888AAAABRqkZ9g"},
		{GitHubRepositoryNodeID(1415231272), "R_kgDOVFq3KA"},
	} {
		if c.got != c.want {
			t.Errorf("the stand minted %q; want GitHub's own %q", c.got, c.want)
		}
	}
}

// TestTheGitHubStandAnswersARepositoryByIDToATokenThatReachesIt: GET /repositories/{id} answers
// the repository whose id it is, by its full_name, to a token whose installation reaches it, and
// a public repository to every live token, as GitHub shows one to any credential; another
// installation's token, and an id no repository has, are answered 404, and a credential the
// stand never minted 401. Each call records the installation of the token it carried.
func TestTheGitHubStandAnswersARepositoryByIDToATokenThatReachesIt(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(nodeStandOptions())
	service.AnswerWith(stand.Answer)
	acme, beta := stand.InstallationToken("acme"), stand.InstallationToken("beta")
	for _, c := range []struct {
		name, path, token, full string
		status                  int
		installation            int64
	}{
		{"acme's repository under acme's token", "/repositories/101", acme, "acme/widget", http.StatusOK, 7},
		{"acme's repository under beta's token", "/repositories/101", beta, "", http.StatusNotFound, 8},
		{"beta's repository under beta's token", "/repositories/1415231272", beta, "beta/b", http.StatusOK, 8},
		{"a public repository under acme's token", "/repositories/303", acme, "upstream/u", http.StatusOK, 7},
		{"an id no repository has", "/repositories/999", acme, "", http.StatusNotFound, 7},
		{"a credential the stand never minted", "/repositories/101", "ghs_minted_by_nobody", "", http.StatusUnauthorized, 0},
	} {
		status, body := standCall(t, service, http.MethodGet, c.path, "", c.token)
		if status != c.status || (c.full != "" && !strings.Contains(body, `"full_name":"`+c.full+`"`)) {
			t.Errorf("%s: answered %d %s; want %d naming %q", c.name, status, body, c.status, c.full)
		}
		calls := stand.Calls()
		if last := calls[len(calls)-1]; last.Path != c.path || last.Installation != c.installation || last.Status != c.status {
			t.Errorf("%s: the stand recorded %+v; want %s answered %d under installation %d", c.name, last, c.path, c.status, c.installation)
		}
	}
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

// graphQLBody is the JSON body of one GraphQL request: document and variables, the latter
// already JSON.
func graphQLBody(document, variables string) string {
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(document)
	return `{"query":"` + quoted + `","variables":` + variables + `}`
}

// TestTheGitHubStandAnswersGraphQLByTheNodesInstallation: POST /graphql answers the four fields
// the airlock's account choice is tested with - enqueuePullRequest and node by the id of a pull
// request, createPullRequest and createIssue by the repository id of gh's own documents - with
// data for a token whose installation reaches the node's repository, and GitHub's NOT_FOUND
// error, with no data, for another installation's token, as GitHub answers a node it does not
// show the token. A credential the stand never minted is answered 401. Each call records the
// installation of the token it carried and the field the document asked for.
func TestTheGitHubStandAnswersGraphQLByTheNodesInstallation(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(nodeStandOptions())
	service.AnswerWith(stand.Answer)
	acme, beta := stand.InstallationToken("acme"), stand.InstallationToken("beta")
	pull := GitHubNodeID("PR", 101, 1)
	betaRepository := GitHubRepositoryNodeID(1415231272)
	enqueue := graphQLBody(`mutation($id:ID!){enqueuePullRequest(input:{pullRequestId:$id}){mergeQueueEntry{id}}}`, `{"id":"`+pull+`"}`)
	for _, c := range []struct {
		name, body, token, field, data string
		status                         int
		installation                   int64
	}{
		{"an enqueue under the installation of the pull request's repository", enqueue, acme, "enqueuePullRequest", `"mergeQueueEntry":{"id":"MQE_`, http.StatusOK, 7},
		{"an enqueue under another installation", enqueue, beta, "enqueuePullRequest", `"type":"NOT_FOUND"`, http.StatusOK, 8},
		{"a node read by a literal id", graphQLBody(`{node(id:"`+pull+`"){id}}`, `{}`), acme, "node", `"node":{"id":"` + pull + `"}`, http.StatusOK, 7},
		{"gh's pull request create", graphQLBody(ghPullRequestCreate, `{"input":{"repositoryId":"`+betaRepository+`","title":"t","body":"b","baseRefName":"main","headRefName":"topic"}}`), beta, "createPullRequest", `"url":"https://github.com/beta/b/pull/`, http.StatusOK, 8},
		{"gh's issue create", graphQLBody(ghIssueCreate, `{"input":{"repositoryId":"`+betaRepository+`","title":"t","body":"b"}}`), beta, "createIssue", `"url":"https://github.com/beta/b/issues/`, http.StatusOK, 8},
		{"gh's issue create under another installation", graphQLBody(ghIssueCreate, `{"input":{"repositoryId":"`+betaRepository+`","title":"t"}}`), acme, "createIssue", `"type":"NOT_FOUND"`, http.StatusOK, 7},
		{"a credential the stand never minted", enqueue, "ghs_minted_by_nobody", "enqueuePullRequest", `"message":"Bad credentials"`, http.StatusUnauthorized, 0},
	} {
		status, body := standCall(t, service, http.MethodPost, "/graphql", c.body, c.token)
		if status != c.status || !strings.Contains(body, c.data) {
			t.Errorf("%s: answered %d %s; want %d holding %s", c.name, status, body, c.status, c.data)
		}
		calls := stand.Calls()
		if last := calls[len(calls)-1]; last.Path != "/graphql" || last.GraphQL != c.field || last.Installation != c.installation {
			t.Errorf("%s: the stand recorded %+v; want /graphql asking %s under installation %d", c.name, last, c.field, c.installation)
		}
	}
}

// TestTheGitHubStandAnswersTheRateLimitToALiveToken: GET /rate_limit, a route that names no
// repository, answers any live token the stand minted and refuses a credential it never minted
// 401, recording the installation of the token it carried, so a row can read which token a
// request naming its repository by header alone was sent with.
func TestTheGitHubStandAnswersTheRateLimitToALiveToken(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(nodeStandOptions())
	service.AnswerWith(stand.Answer)
	if status, body := standCall(t, service, http.MethodGet, "/rate_limit", "", stand.InstallationToken("beta")); status != http.StatusOK || !strings.Contains(body, `"core"`) {
		t.Errorf("the rate limit under beta's token answered %d %s; want 200 with the core budget", status, body)
	}
	if calls := stand.Calls(); calls[len(calls)-1].Installation != 8 {
		t.Errorf("the stand recorded %+v; want the rate limit read under installation 8", calls[len(calls)-1])
	}
	if status, body := standCall(t, service, http.MethodGet, "/rate_limit", "", "ghs_minted_by_nobody"); status != http.StatusUnauthorized {
		t.Errorf("the rate limit under a credential the stand never minted answered %d %s; want 401", status, body)
	}
}
