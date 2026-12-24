package leakguard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

const privateGraphQLFixture = "zebracorn-fixture"

const privateGraphQLFixtureRules = `title = "GraphQL private-name fixtures"

[[rules]]
id = "fixture"
description = "fixture name"
regex = '''zebra[c]orn-fixture'''
`

func TestPrivateNamesGraphQL(t *testing.T) {
	t.Parallel()
	const issueID = "I_kwDOGhWrite1"
	const query = `mutation Add($target: ID!, $body: String!) { addComment(input: {subjectId: $target, body: $body}) { clientMutationId } }`
	const private = `mutation Add($target: ID!) { addComment(input: {subjectId: $target, body: "zebra\u0063orn-fixture"}) { clientMutationId } }`
	const otherIssue = `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"owner/elsewhere"}}]}}`
	const otherRepository = `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"owner/elsewhere"}]}}`
	const upstream = `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"CyberMonkLabs/Legion"}}]}}`
	const fork = `{"data":{"nodes":[{"__typename":"PullRequestReviewThread","pullRequest":{"repository":{"nameWithOwner":"sjawhar/legion"}}}]}}`
	const namedWriteAfterBlock = `query X { nodes(ids: ["""p\"""""" z" ]) { id } }
mutation A { addComment(input: {subjectId: "` + issueID + `", body: "` + privateGraphQLFixture + `"}) { clientMutationId } }
query Y { user(login: """ ]) { id } } query A { viewer { login } } query Z { user(login: "abc""" ) { login } }`
	namedWriteBody, err := json.Marshal(map[string]string{"query": namedWriteAfterBlock, "operationName": "A"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name     string
		args     []string
		payload  string
		file     bool
		broken   bool
		response string
		lookup   bool
		refuse   bool
		setup    bool
		ids      []string
	}{
		{name: "protected", args: []string{"-f", "query=" + query, "-f", "target=" + issueID, "-f", "body=" + privateGraphQLFixture}, response: upstream, lookup: true, refuse: true},
		{name: "protected alias through a review thread", args: []string{"-f", `query=mutation { reply: addPullRequestReviewThreadReply(input: {pullRequestReviewThreadId: "PRRT_kwDOGhWrite1", body: "` + privateGraphQLFixture + `"}) { clientMutationId } }`}, response: fork, lookup: true, refuse: true, ids: []string{"PRRT_kwDOGhWrite1"}},
		{name: "other repo", args: []string{"-f", "query=" + private, "-f", "target=" + issueID}, response: otherIssue, lookup: true},
		{name: "unresolved", args: []string{"-f", "query=" + private, "-f", "target=" + issueID}, response: `{"data":{"nodes":[null]}}`, lookup: true, refuse: true},
		{name: "partial data with an error refuses", args: []string{"-f", "query=" + private, "-f", "target=" + issueID}, response: `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"owner/elsewhere"}}]},"errors":[{"message":"zebracorn-fixture"}]}`, lookup: true, refuse: true},
		{name: "lookup error", args: []string{"-f", "query=" + private, "-f", "target=" + issueID}, lookup: true, refuse: true},
		{name: "no route", args: []string{"-f", `query=mutation { createIssue(input: {title: "` + privateGraphQLFixture + `"}) { clientMutationId } }`}, refuse: true},
		{name: "clean mutation", args: []string{"-f", "query=" + query, "-f", "target=" + issueID, "-f", "body=ordinary"}},
		{name: "query named mutation", args: []string{"-f", `query=query mutation { viewer { login } }`, "-f", "body=" + privateGraphQLFixture}, broken: true},
		{name: "file selects the read", file: true, broken: true, payload: `{"query":"query Read { viewer { login } } mutation Add { addComment(input: {subjectId: \"I_kwDOGhWrite1\", body: \"zebracorn-fixture\"}) { clientMutationId } }","operationName":"Read"}`},
		{name: "last operation name selects the read", file: true, broken: true, payload: `{"query":"query Read { viewer { login } } mutation Add { addComment(input: {subjectId: \"I_kwDOGhWrite1\", body: \"zebracorn-fixture\"}) { clientMutationId } }","operationName":"Add","operationName":"Read"}`},
		{name: "last operation name selects the mutation", file: true, payload: `{"query":"query Read { viewer { login } } mutation Add { addComment(input: {subjectId: \"I_kwDOGhWrite1\", body: \"zebracorn-fixture\"}) { clientMutationId } }","operationName":"Read","operationName":"Add"}`, response: upstream, lookup: true, refuse: true},
		{name: "six quotes preserve the named mutation", file: true, payload: string(namedWriteBody), response: upstream, lookup: true, refuse: true},
		{name: "file with input variable", file: true, payload: `{"query":"mutation Add($input: CreateIssueInput!) { createIssue(input: $input) { clientMutationId } }","variables":{"input":{"repositoryId":"R_kwDOGhWrite1","title":"zebracorn-fixture"}}}`, response: otherRepository, lookup: true, ids: []string{"R_kwDOGhWrite1"}},
		{name: "clean file retained", file: true, payload: `{"query":"mutation { createIssue(input: {repositoryId: \"R_kwDOGhWrite1\",title: \"ordinary\"}) { clientMutationId } }"}`},
		{name: "stdin with selected mutation", args: []string{"--input", "-"}, payload: `{"query":"query Read { viewer { login } } mutation Add($target: ID!) { addComment(input: {subjectId: $target, body: \"zebracorn-fixture\"}) { clientMutationId } }","operationName":"Add","variables":{"target":"I_kwDOGhWrite1"}}`, response: upstream, lookup: true, refuse: true},
		{name: "stdin query field", args: []string{"-F", "query=@-", "-f", "target=" + issueID}, payload: private, response: upstream, lookup: true, refuse: true},
		{name: "stdin value field", args: []string{"-f", "query=" + query, "-f", "target=" + issueID, "-F", "body=@-"}, payload: privateGraphQLFixture, response: upstream, lookup: true, refuse: true},
		{name: "missing rules and lookup fails", args: []string{"-f", "query=" + query, "-f", "target=" + issueID, "-f", "body=ordinary"}, broken: true, lookup: true, setup: true},
		{name: "missing rules and other repo", args: []string{"-f", "query=" + query, "-f", "target=" + issueID, "-f", "body=ordinary"}, broken: true, lookup: true, response: otherIssue},
		{name: "unreadable input", args: []string{"--input", "not-a-fixture-file"}, setup: true},
		{name: "unused id proves nothing", args: []string{"-f", `query=mutation Add($target: ID!) { createIssue(input: {title: "` + privateGraphQLFixture + `"}) { clientMutationId } }`, "-f", "target=" + issueID}, refuse: true},
		{name: "one unproven field refuses", args: []string{"-f", `query=mutation Add($target: ID!) { one: addComment(input: {subjectId: $target, body: "ordinary"}) { clientMutationId } two: createIssue(input: {title: "` + privateGraphQLFixture + `"}) { clientMutationId } }`, "-f", "target=" + issueID}, refuse: true},
		{name: "fragments and variable default", args: []string{"-f", `query=mutation Add($target: ID! = "I_kwDOGhWrite1") { ...Write } fragment Write on Mutation { ... on Mutation { addComment(input: {subjectId: $target, body: "` + privateGraphQLFixture + `"}) { clientMutationId } } }`}, response: otherIssue, lookup: true},
		{name: "id-like argument containing the fixture stays local", args: []string{"-f", `query=mutation { addComment(input: {subjectId: "I_kwDOGhWrite1", body: "I_` + privateGraphQLFixture + `"}) { clientMutationId } }`}, refuse: true},
		{name: "secondary id also needs proof", args: []string{"-f", `query=mutation { createPullRequest(input: {repositoryId: "R_kwDOGhWrite1", headRepositoryId: "R_kwDOGhWrite2", baseRefName: "main", headRefName: "patch", title: "` + privateGraphQLFixture + `"}) { clientMutationId } }`}, response: `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"owner/elsewhere"},null]}}`, lookup: true, refuse: true, ids: []string{"R_kwDOGhWrite1", "R_kwDOGhWrite2"}},
		{name: "pull request base from a variable default is protected", args: []string{"-f", `query=mutation Create($base: ID! = "R_kwDOGhWrite1", $head: ID!) { createPullRequest(input: {repositoryId: $base, headRepositoryId: $head, baseRefName: "main", headRefName: "patch", title: "` + privateGraphQLFixture + `"}) { clientMutationId } }`, "-f", "head=R_kwDOGhWrite2"}, response: `{"data":{"nodes":[{"__typename":"Repository","nameWithOwner":"cybermonklabs/legion"},{"__typename":"Repository","nameWithOwner":"owner/elsewhere"}]}}`, lookup: true, refuse: true, ids: []string{"R_kwDOGhWrite1", "R_kwDOGhWrite2"}},
		{name: "missing referenced head variable refuses", args: []string{"-f", `query=mutation Create($base: ID! = "R_kwDOGhWrite1", $head: ID) { createPullRequest(input: {repositoryId: $base, headRepositoryId: $head, baseRefName: "main", headRefName: "patch", title: "` + privateGraphQLFixture + `"}) { clientMutationId } }`}, response: otherRepository, refuse: true, ids: []string{"R_kwDOGhWrite1"}},
		{name: "commit secondary id also needs proof", args: []string{"-f", `query=mutation Create($extra: String = "I_kwDOGhWrite2") { createCommitOnBranch(input: {branch: {id: "REF_kwDOGhWrite1"}, expectedHeadOid: "0123456789abcdef0123456789abcdef01234567", message: {headline: "` + privateGraphQLFixture + `"}, clientMutationId: $extra}) { clientMutationId } }`}, response: `{"data":{"nodes":[null,{"__typename":"Ref","repository":{"nameWithOwner":"owner/elsewhere"}}]}}`, lookup: true, refuse: true, ids: []string{"I_kwDOGhWrite2", "REF_kwDOGhWrite1"}},
		{name: "one protected node refuses", args: []string{"-f", `query=mutation { one: addComment(input: {subjectId: "I_kwDOGhWrite1", body: "ordinary"}) { clientMutationId } two: addComment(input: {subjectId: "I_kwDOGhWrite2", body: "` + privateGraphQLFixture + `"}) { clientMutationId } }`}, response: `{"data":{"nodes":[{"__typename":"Issue","repository":{"nameWithOwner":"owner/elsewhere"}},{"__typename":"Issue","repository":{"nameWithOwner":"sjawhar/legion"}}]}}`, lookup: true, refuse: true, ids: []string{"I_kwDOGhWrite1", "I_kwDOGhWrite2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := filepath.Join(dir, "required.toml")
			if !tt.broken {
				if err := os.WriteFile(rules, []byte(privateGraphQLFixtureRules), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			guard := New(Options{Env: append(fixtureenv.Isolated(dir), PrivateNamesConfigVar+"="+rules)})
			req := GhRequest{Args: append([]string{"api", "graphql"}, tt.args...), Stdin: strings.NewReader(tt.payload)}
			var file string
			if tt.file {
				file = filepath.Join(dir, "request.json")
				if err := os.WriteFile(file, []byte(tt.payload), 0o600); err != nil {
					t.Fatal(err)
				}
				req.Args = append(req.Args, "--input", file)
				req.FileArguments = []GhFileArgument{{Index: len(req.Args) - 1, Path: file}}
			}
			calls := 0
			lookup := func(_ context.Context, raw []byte) ([]byte, error) {
				calls++
				var body struct {
					Query     string
					Variables struct {
						IDs []string
					}
				}
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(body.Query, "query ") || !strings.Contains(body.Query, "nodes(ids: $ids)") || strings.Contains(string(raw), privateGraphQLFixture) {
					t.Fatalf("lookup did not send a read-only node query with only IDs in variables")
				}
				wantIDs := tt.ids
				if wantIDs == nil {
					wantIDs = []string{issueID}
				}
				if !slices.Equal(body.Variables.IDs, wantIDs) {
					t.Fatalf("lookup IDs = %q, want %q", body.Variables.IDs, wantIDs)
				}
				if tt.response == "" {
					return nil, errors.New(privateGraphQLFixture)
				}
				return []byte(tt.response), nil
			}
			sent := readGhArgv(req.Args).sent
			sent.API = &GhAPIRequest{Endpoint: "graphql"}
			for args := req.Args[2:]; len(args) != 0; args = args[2:] {
				if len(args) < 2 {
					t.Fatalf("fixture option without a value: %s", args[0])
				}
				switch args[0] {
				case "-f":
					sent.API.RawFields = append(sent.API.RawFields, args[1])
				case "-F":
					sent.API.TypedFields = append(sent.API.TypedFields, args[1])
				case "--input":
					sent.API.Input = args[1]
				default:
					t.Fatalf("unexpected fixture option %s", args[0])
				}
			}
			req.Sent = &sent
			req.PrivateNamesGraphQL = true
			req.QueryPrivateNodes = lookup
			answer, err := guard.GhCall(bound(t), req)
			t.Cleanup(func() { closeGhFiles(answer.Files) })
			switch {
			case tt.refuse:
				refusal(t, err)
			case tt.setup:
				setupFailure(t, err)
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			if err != nil && strings.Contains(err.Error(), privateGraphQLFixture) {
				t.Fatal("error contains the private fixture")
			}
			if calls > 1 || (calls == 1) != tt.lookup {
				t.Fatalf("node lookup calls = %d, want a lookup: %t", calls, tt.lookup)
			}
			if tt.file && err == nil {
				if len(answer.Files) != 1 || answer.Args[len(answer.Args)-1] != "/dev/fd/3" {
					t.Fatalf("the answer sends %q with %d kept files, want --input /dev/fd/3 and one", answer.Args, len(answer.Files))
				}
				if kept, readErr := io.ReadAll(answer.Files[0]); readErr != nil || string(kept) != tt.payload {
					t.Fatalf("the kept file holds %q (%v), want the cleared payload, to replay", kept, readErr)
				}
			}
		})
	}
}

func TestPrivateNamesDestinationCollectionIncludesRepositoryPairs(t *testing.T) {
	t.Parallel()
	const document = `mutation Create($reference: RepositoryReference = {owner: "example", name: "also-needed"}) {
	  createIssue(input: {repositoryId: "R_kwDOGhWrite1", title: "example", related: $reference}) { clientMutationId }
	}`
	op, ok := selectedPrivateOperation(document, "")
	if !ok {
		t.Fatal("could not parse the fixture operation")
	}
	targets, ok := op.destinations(nil)
	if !ok || !slices.Equal(targets.ids, []string{"R_kwDOGhWrite1"}) || !slices.Equal(targets.repos, []string{"example/also-needed"}) {
		t.Fatalf("destinations = %+v, complete = %t; want both the repository pair and the ID", targets, ok)
	}
}
