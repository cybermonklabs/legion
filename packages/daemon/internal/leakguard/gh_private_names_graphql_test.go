package leakguard

import (
	"context"
	"encoding/json"
	"errors"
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
		{name: "duplicate operation selection refuses", file: true, payload: `{"query":"query Read { viewer { login } } mutation Add { addComment(input: {subjectId: \"I_kwDOGhWrite1\", body: \"zebracorn-fixture\"}) { clientMutationId } }","operationName":"Add","operationName":"Read"}`, setup: true},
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
			req.PrivateNamesGraphQL = true
			req.QueryPrivateNodes = lookup
			answer, err := guard.GhCall(bound(t), req)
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
			if tt.file && err == nil && answer.Files[file] != tt.payload {
				t.Fatal("cleared file was not retained for replay")
			}
		})
	}
}
