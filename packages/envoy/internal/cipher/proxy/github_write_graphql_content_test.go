package proxy

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
)

func TestGitHubGraphQLCommitContentScreen(t *testing.T) {
	const planted = "marker-test-only"
	const harmless = "Grüße from the fixture\n"
	encoded := base64.StdEncoding.EncodeToString([]byte(planted))
	clean := base64.StdEncoding.EncodeToString([]byte(harmless))
	const branch = `branch:{repositoryNameWithOwner:"zed/widget",branchName:"example"}, expectedHeadOid:"0123456789abcdef0123456789abcdef01234567", message:{headline:"example"}`
	const inputFields = `"branch":{"repositoryNameWithOwner":"zed/widget","branchName":"example"},"expectedHeadOid":"0123456789abcdef0123456789abcdef01234567","message":{"headline":"example"}`
	const stock = `mutation Commit($input:CreateCommitOnBranchInput!) { createCommitOnBranch(input:$input) { commit { oid } } }`
	withInput := func(fileChanges string) string {
		return graphQL(stock, `{"input":{`+inputFields+`,"fileChanges":`+fileChanges+`}}`)
	}
	inline := func(fileChanges string) string {
		return graphQL(`mutation { createCommitOnBranch(input:{`+branch+`,fileChanges:`+fileChanges+`}) { commit { oid } } }`, `{}`)
	}
	for _, row := range []struct {
		name, body, checkedText string
		status                  int
	}{
		{"stock variable input", withInput(`{"additions":[{"path":"example.txt","contents":"` + encoded + `"}]}`), planted, http.StatusForbidden},
		{"harmless text", withInput(`{"additions":[{"path":"example.txt","contents":"`+clean+`"}]}`) + "\n", harmless, http.StatusOK},
		{"inline escaped contents", inline(`{additions:[{path:"example.txt",contents:"\u0062` + encoded[1:] + `"}]}`), planted, http.StatusForbidden},
		{"inline singleton addition", inline(`{additions:{path:"example.txt",contents:"` + encoded + `"}}`), planted, http.StatusForbidden},
		{"alias in named fragment", graphQL(`mutation Commit($file:Base64String!) { ...Write } fragment Write on Mutation { save:createCommitOnBranch(input:{`+branch+`,fileChanges:{additions:[{path:"example.txt",contents:$file}]}}) { commit { oid } } }`, `{"file":"`+encoded+`"}`), planted, http.StatusForbidden},
		{"list variable", graphQL(`mutation Commit($files:[FileAddition!]!) { createCommitOnBranch(input:{`+branch+`,fileChanges:{additions:$files}}) { commit { oid } } }`, `{"files":[{"path":"example.txt","contents":"`+encoded+`"}]}`), planted, http.StatusForbidden},
		{"binary content", withInput(`{"additions":[{"path":"example.bin","contents":"/wA="}]}`), "", http.StatusBadRequest},
		{"multiple additions", withInput(`{"additions":[{"path":"safe.txt","contents":"` + clean + `"},{"path":"marked.txt","contents":"` + encoded + `"}]}`), planted, http.StatusForbidden},
		{"malformed base64", inline(`{additions:[{path:"example.txt",contents:"%"}]}`), "", http.StatusBadRequest},
		{"BOM before mutation field", graphQL("mutation { \ufeff"+`createCommitOnBranch(input:{`+branch+`,fileChanges:{additions:[{path:"example.txt",contents:"`+encoded+`"}]}}) { commit { oid } } }`, `{}`), "", http.StatusBadRequest},
		{"duplicate inline contents", inline(`{additions:[{path:"example.txt",contents:"` + clean + `",contents:"` + encoded + `"}]}`), "", http.StatusBadRequest},
		{"unresolved contents", graphQL(`mutation Commit($file:Base64String! = "`+encoded+`") { createCommitOnBranch(input:{`+branch+`,fileChanges:{additions:[{path:"example.txt",contents:$file}]}}) { commit { oid } } }`, `{}`), "", http.StatusBadRequest},
		{"deletion only", withInput(`{"deletions":[{"path":"old.txt"}]}`), "", http.StatusOK},
		{"empty file", inline(`{additions:[{path:"empty.txt",contents:""}]}`), "", http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			if strings.Contains(row.body, planted) {
				t.Fatal("the wire body contains the planted policy string in plaintext")
			}
			checks := make(chan GitHubWrite, 2)
			r := newRuledRig(t, githubRules(), Options{
				GitHubAPIHost: boundHost,
				GitHubWriteCheck: func(_ context.Context, write GitHubWrite) (bool, error) {
					checks <- write
					return !strings.Contains(write.Text, planted), nil
				},
			})
			r.useGitHubAppGrant()
			// Commit inputs name the branch without a repository node ID, so the
			// proxy does not exempt the write based on repository visibility.
			answer, body := r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+"/graphql", row.body,
				"Authorization", "token "+workerPlaceholder, "Content-Type", "application/json", "Cipher-Repository", "zed/widget")
			if answer.StatusCode != row.status {
				t.Errorf("proxy answered %d %q; want %d", answer.StatusCode, body, row.status)
			}
			if row.status != http.StatusOK && answer.Header.Get(codeHeader) != githubWriteCheckRefused {
				t.Errorf("refusal code = %q; want %s", answer.Header.Get(codeHeader), githubWriteCheckRefused)
			}
			wantChecks, wantPosts := 1, 0
			if row.status == http.StatusBadRequest {
				wantChecks = 0
			}
			if row.status == http.StatusOK {
				wantPosts = 1
			}
			if got := len(checks); got != wantChecks {
				t.Errorf("checker ran %d times; want %d", got, wantChecks)
			}
			select {
			case write := <-checks:
				if string(write.Body) != row.body || write.Path != "/graphql" {
					t.Error("checker did not receive the original request bytes and GraphQL path")
				}
				if !strings.Contains(write.Text, row.checkedText) {
					t.Error("checker did not receive the decoded file contents")
				}
			default:
			}
			posts := 0
			for _, seen := range r.requests() {
				if seen.Method != http.MethodPost {
					continue
				}
				posts++
				if seen.Body != row.body || seen.Header.Get("Authorization") != "token "+githubZedToken {
					t.Error("GitHub did not receive the original request bytes and bound token")
				}
			}
			if posts != wantPosts {
				t.Errorf("GitHub received %d POSTs; want %d", posts, wantPosts)
			}
		})
	}
}
