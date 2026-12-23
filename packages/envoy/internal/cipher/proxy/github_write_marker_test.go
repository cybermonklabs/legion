package proxy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const markerFixture = "0123456789abcdef"
const markerFixtureSHA = "0123456789abcdef0123456789abcdef01234567"

func markerFixtureReply(status int, body string) *http.Response {
	r := httptest.NewRecorder()
	r.Header().Set("Content-Type", "application/json")
	r.WriteHeader(status)
	_, _ = io.WriteString(r, body)
	return r.Result()
}

func markerWorkflowFixtureContent(config string) string {
	return fmt.Sprintf(`{"encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(config)))
}

func markerFixturePrepare(t *testing.T, path, body string, read githubMarkerRead) *githubWriteMarker {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	m, err := prepareGitHubWriteMarker(req, []byte(body), parseGitHubGraphQL([]byte(body)), read)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func markerFixtureBody(t *testing.T, m *githubWriteMarker) []byte {
	t.Helper()
	if m == nil {
		t.Fatal("supported request was not marked")
	}
	body, err := m.body(markerFixture)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func markerFixtureRecovered(t *testing.T, m *githubWriteMarker) string {
	t.Helper()
	resp, err := m.recover(t.Context(), markerFixture)
	if err != nil || resp == nil {
		t.Fatalf("recovery = %v, %v; want a fresh response", resp, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("recovery status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestGitHubWriteMarkerREST(t *testing.T) {
	const repo = "/repos/owner/example"
	const marked = "note\n\n<!-- legion-key: 0123456789abcdef -->"
	for _, row := range []struct {
		name, write, lookup, body, field, value, items string
	}{
		{"issue comment", "/issues/7/comments", "/issues/7/comments", `{"body":"note"}`, "body", marked,
			fmt.Sprintf(`[{"id":1,"body":%q},{"id":2,"body":%q}]`, marked+"x", marked)},
		{"review comment", "/pulls/7/comments", "/pulls/7/comments", `{"body":"note","in_reply_to":3}`, "body", marked,
			fmt.Sprintf(`[{"id":1,"body":%q,"in_reply_to_id":4},{"id":2,"body":%q,"in_reply_to_id":3}]`, marked, marked)},
		{"issue", "/issues", "/issues", `{"title":"example","body":"note"}`, "body", marked,
			fmt.Sprintf(`[{"id":1,"body":%q,"pull_request":{}},{"id":2,"body":%q}]`, marked, marked)},
		{"pull request", "/pulls", "/pulls", `{"title":"example","head":"feature","base":"main","body":"note"}`, "body", marked,
			fmt.Sprintf(`[{"id":1,"body":%q,"head":{"ref":"feature","repo":{"full_name":"fork/example"}},"base":{"ref":"main"}},{"id":2,"body":%q,"head":{"ref":"feature","repo":{"full_name":"owner/example"}},"base":{"ref":"main"}}]`, marked, marked)},
		{"status", "/statuses/" + markerFixtureSHA, "/commits/" + markerFixtureSHA + "/statuses",
			`{"context":"keep-me","state":"success","description":"passed"}`, "description", "passed [legion-key:0123456789abcdef]",
			`[{"id":1,"context":"other","description":"passed [legion-key:0123456789abcdef]"},{"id":2,"context":"keep-me","description":"passed [legion-key:0123456789abcdef]"}]`},
		{"check run", "/check-runs", "/commits/" + markerFixtureSHA + "/check-runs",
			`{"name":"build","head_sha":"` + markerFixtureSHA + `"}`, "external_id", markerFixture,
			`{"total_count":2,"check_runs":[{"id":1,"external_id":"0123456789abcdefx","head_sha":"` + markerFixtureSHA + `"},{"id":2,"external_id":"0123456789abcdef","head_sha":"` + markerFixtureSHA + `"}]}`},
		{"review reply endpoint", "/pulls/7/comments/3/replies", "/pulls/7/comments", `{"body":"note"}`, "body", marked,
			fmt.Sprintf(`[{"id":1,"body":%q},{"id":2,"body":%q,"in_reply_to_id":3}]`, marked, marked)},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			m := markerFixturePrepare(t, repo+row.write, row.body, func(_ context.Context, method, path string, q url.Values, body []byte) (*http.Response, error) {
				calls++
				if method != http.MethodGet || path != repo+row.lookup || len(body) != 0 {
					t.Fatalf("recovery read = %s %s %q", method, path, body)
				}
				if row.name == "check run" && q.Get("filter") != "all" {
					t.Error("check-run lookup excludes older attempts")
				}
				if row.name == "pull request" && (q.Get("head") != "owner:feature" || q.Get("base") != "main") {
					t.Errorf("pull-request lookup did not filter the branches: %s", q.Encode())
				}
				return markerFixtureReply(200, row.items), nil
			})
			var payload map[string]any
			if err := json.Unmarshal(markerFixtureBody(t, m), &payload); err != nil || payload[row.field] != row.value {
				t.Fatalf("marked payload = %v, %v; want %s=%q", payload, err, row.field, row.value)
			}
			if row.name == "status" && payload["context"] != "keep-me" {
				t.Error("marking changed the status context")
			}
			var found struct{ ID int }
			if err := json.Unmarshal([]byte(markerFixtureRecovered(t, m)), &found); err != nil || found.ID != 2 || calls != 1 {
				t.Errorf("recovered id = %d, %v; reads = %d; want id 2 from one read", found.ID, err, calls)
			}
		})
	}
}

func TestGitHubWriteMarkerUnsupported(t *testing.T) {
	for _, row := range []struct{ path, body string }{
		{"/repos/owner/example/check-runs", `{"head_sha":"` + markerFixtureSHA + `","external_id":"caller-value"}`},
		{"/repos/owner/example/issues/7/comments", `{"body":"one","body":"two"}`},
		{"/repos/owner/example/issues/7/comments", `{"body":" "}`},
		{"/repos/owner/example/statuses/feature", `{"context":"build","description":"pass"}`},
		{"/repos/owner/example/statuses/" + markerFixtureSHA, `{"description":"` + strings.Repeat("a", 140) + `"}`},
		{"/repos/owner/example%2fother/issues/7/comments", `{"body":"note"}`},
		{"/repos/owner/example/actions/workflows/ci.yml/dispatches", `{"ref":"topic","inputs":{"request_id":"mine"}}`},
		{"/graphql", `{"query":"mutation($input: AddCommentInput!) { addComment(input: $input) { commentEdge { node { url } } } second:addComment(input: $input) { commentEdge { node { url } } } }","variables":{"input":{"subjectId":"I_7","body":"note"}}}`},
	} {
		if m := markerFixturePrepare(t, row.path, row.body, func(context.Context, string, string, url.Values, []byte) (*http.Response, error) {
			t.Fatal("unsupported write issued a recovery read")
			return nil, nil
		}); m != nil {
			t.Errorf("unsupported write marked: %s %s", row.path, row.body)
		}
	}
}

func TestGitHubWriteMarkerLookupInconclusive(t *testing.T) {
	denied := errors.New("denied by read policy")
	for _, row := range []struct {
		name, reply string
		status      int
		err         error
		wantErr     bool
	}{
		{"denied callback", "", 0, denied, true},
		{"forbidden upstream", `{"message":"forbidden"}`, 403, nil, true},
		{"null list is malformed", `null`, 200, nil, true},
		{"null list member is malformed", `[null]`, 200, nil, true},
		{"invalid marker field", `[{"id":2,"body":true}]`, 200, nil, true},
		{"duplicate marker field", `[{"id":2,"body":"note","body":"other"}]`, 200, nil, true},
		{"empty list misses", `[]`, 200, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := markerFixturePrepare(t, "/repos/owner/example/issues/7/comments", `{"body":"note"}`, func(context.Context, string, string, url.Values, []byte) (*http.Response, error) {
				if row.err != nil {
					return nil, row.err
				}
				return markerFixtureReply(row.status, row.reply), nil
			})
			markerFixtureBody(t, m)
			got, err := m.recover(t.Context(), markerFixture)
			if got != nil || (err != nil) != row.wantErr || (row.err != nil && !errors.Is(err, row.err)) {
				t.Errorf("recovery = %v, %v; want no response and error=%t", got, err, row.wantErr)
			}
		})
	}
}

func TestGitHubWriteMarkerPaginationKeepsOriginalScope(t *testing.T) {
	const path = "/repos/owner/example/issues/7/comments"
	reads := 0
	m := markerFixturePrepare(t, path, `{"body":"note"}`, func(_ context.Context, method, got string, q url.Values, body []byte) (*http.Response, error) {
		reads++
		if method != http.MethodGet || got != path || q.Get("page") != fmt.Sprint(reads) {
			t.Fatalf("read %d escaped its scope: %s %s?%s", reads, method, got, q.Encode())
		}
		if reads == 1 {
			resp := markerFixtureReply(200, `[]`)
			resp.Header.Set("Link", `<https://elsewhere.invalid/repos/owner/example/issues/8/comments?page=93>; rel="next"`)
			return resp, nil
		}
		resp := markerFixtureReply(200, `[{"id":7,"body":"note\n\n<!-- legion-key: 0123456789abcdef -->"}]`)
		resp.Header.Set("ETag", `"list-only"`)
		resp.Header.Set("X-GitHub-Request-Id", "fresh-get")
		return resp, nil
	})
	markerFixtureBody(t, m)
	resp, err := m.recover(t.Context(), markerFixture)
	if resp == nil || err != nil || reads != 2 {
		t.Fatalf("recovery = %v, %v after %d reads; want a match on the second scoped page", resp, err, reads)
	}
	defer resp.Body.Close()
	if resp.Header.Get("ETag") != "" || resp.Header.Get("X-GitHub-Request-Id") != "fresh-get" {
		t.Errorf("recovered headers = %v", resp.Header)
	}
}

func TestGitHubWriteMarkerStockGraphQL(t *testing.T) {
	for _, row := range []struct{ name, body, nodeID, collection, node, want string }{
		{"comment", graphQL(`mutation CommentCreate($input: AddCommentInput!) { addComment(input: $input) { commentEdge { node { url } } } }`, `{"input":{"subjectId":"I_7","body":"note"}}`), "I_7", "comments", `{"id":"IC_2","url":"https://example.invalid/comment/2"}`, `{"data":{"addComment":{"commentEdge":{"node":{"url":"https://example.invalid/comment/2"}}}}}`},
		{"issue", graphQL(ghIssueCreate, `{"input":{"repositoryId":"R_7","title":"subject","body":"note"}}`), "R_7", "issues", `{"id":"I_2","url":"https://example.invalid/issue/2"}`, `{"data":{"createIssue":{"issue":{"id":"I_2","url":"https://example.invalid/issue/2"}}}}`},
		{"pull request", graphQL(ghPullRequestCreate, `{"input":{"repositoryId":"R_7","title":"subject","headRefName":"topic","baseRefName":"main","body":"note"}}`), "R_7", "pullRequests", `{"id":"PR_2","url":"https://example.invalid/pull/2"}`, `{"data":{"createPullRequest":{"pullRequest":{"id":"PR_2","url":"https://example.invalid/pull/2"}}}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := markerFixturePrepare(t, "/graphql", row.body, func(_ context.Context, method, path string, _ url.Values, body []byte) (*http.Response, error) {
				var read struct {
					Query     string
					Variables map[string]any
				}
				if method != http.MethodPost || path != "/graphql" || json.Unmarshal(body, &read) != nil || !strings.HasPrefix(read.Query, "query") || !strings.Contains(read.Query, row.collection+"(") || read.Variables["id"] != row.nodeID {
					t.Fatalf("recovery was not a query scoped to the written node: %s %s %s", method, path, body)
				}
				node := strings.TrimSuffix(row.node, "}") + `,"body":"note\n\n<!-- legion-key: 0123456789abcdef -->"}`
				return markerFixtureReply(200, fmt.Sprintf(`{"data":{"node":{"id":%q,"%s":{"nodes":[%s],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`, row.nodeID, row.collection, node)), nil
			})
			if body := string(markerFixtureBody(t, m)); !strings.Contains(body, "legion-key: 0123456789abcdef") {
				t.Fatalf("GraphQL input was not marked: %s", body)
			}
			if got := markerFixtureRecovered(t, m); got != row.want {
				t.Errorf("recovered %s, want %s", got, row.want)
			}
		})
	}
}

func TestGitHubWriteMarkerWorkflowDispatch(t *testing.T) {
	const root = "/repos/owner/example"
	const path = root + "/actions/workflows/ci.yml"
	const config = "run-name: ci ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      request_id:\n        type: string\n"
	for _, row := range []struct {
		name, config string
		enabled      bool
	}{
		{"literal interpolation", config, true},
		{"guarded stock format", strings.Replace(config, "ci ${{ inputs.request_id }}", "${{ inputs.request_id && format('ci {0}', inputs.request_id) || '' }}", 1), true},
		{"named stock format", "name: ci\n" + strings.Replace(config, "ci ${{ inputs.request_id }}", "${{ inputs.request_id && format('{0} {1}', github.workflow, inputs.request_id) || '' }}", 1), true},
		{"no run-name", strings.SplitN(config, "\n", 2)[1], false},
		{"literal string in expression", strings.Replace(config, "inputs.request_id", "'inputs.request_id'", 1), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := markerFixturePrepare(t, path+"/dispatches", `{"ref":"topic","inputs":{"keep":"value"}}`, func(_ context.Context, method, got string, q url.Values, _ []byte) (*http.Response, error) {
				if method != http.MethodGet {
					t.Fatalf("dispatch adapter issued %s", method)
				}
				switch got {
				case root + "/contents/.github/workflows/ci.yml":
					if q.Get("ref") != "topic" {
						t.Fatalf("workflow read at the wrong ref: %s", q.Encode())
					}
					return markerFixtureReply(200, markerWorkflowFixtureContent(row.config)), nil
				case path + "/runs":
					if q.Get("event") != "workflow_dispatch" {
						t.Fatalf("run lookup has no dispatch filter: %s", q.Encode())
					}
					return markerFixtureReply(200, `{"total_count":3,"workflow_runs":[{"id":1,"display_title":"ci 0123456789abcdef0","event":"workflow_dispatch","head_branch":"topic"},{"id":3,"display_title":"ci 0123456789abcdef","event":"workflow_dispatch","head_branch":"other"},{"id":2,"display_title":"ci 0123456789abcdef","event":"workflow_dispatch","head_branch":"topic"}]}`), nil
				default:
					t.Fatalf("unexpected dispatch read %q", got)
					return nil, nil
				}
			})
			if !row.enabled {
				if m != nil {
					t.Fatal("workflow without an exposed input was marked")
				}
				return
			}
			var payload struct{ Inputs map[string]string }
			if err := json.Unmarshal(markerFixtureBody(t, m), &payload); err != nil || payload.Inputs["request_id"] != markerFixture || payload.Inputs["keep"] != "value" {
				t.Fatalf("marked dispatch = %v %v", payload, err)
			}
			if body := markerFixtureRecovered(t, m); !strings.Contains(body, `"id":2`) {
				t.Errorf("unexpected recovered run %s", body)
			}
		})
	}
}

func TestGitHubWriteMarkerWorkflowUncertainRead(t *testing.T) {
	const path = "/repos/owner/example/actions/workflows/42"
	for _, row := range []struct {
		name, body string
		status     int
	}{
		{"denied workflow lookup", `{"message":"forbidden"}`, 403},
		{"workflow path outside workflow directory", `{"id":42,"path":"README.md"}`, 200},
		{"workflow ID does not match", `{"id":43,"path":".github/workflows/ci.yml"}`, 200},
	} {
		t.Run(row.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path+"/dispatches", nil)
			payload := []byte(`{"ref":"topic"}`)
			m, err := prepareGitHubWriteMarker(req, payload, githubGraphQL{}, func(_ context.Context, method, got string, _ url.Values, _ []byte) (*http.Response, error) {
				if method != http.MethodGet || got != path {
					t.Fatalf("unexpected workflow lookup: %s %s", method, got)
				}
				return markerFixtureReply(row.status, row.body), nil
			})
			if m != nil || err == nil {
				t.Errorf("prepare = %v, %v; want an inconclusive error", m, err)
			}
		})
	}
}

func TestGitHubWriteMarkerFullLinklessPageIsNotACompleteMiss(t *testing.T) {
	const path = "/repos/owner/example/issues/7/comments"
	reads := 0
	m := markerFixturePrepare(t, path, `{"body":"note"}`, func(_ context.Context, method, got string, q url.Values, _ []byte) (*http.Response, error) {
		reads++
		if method != http.MethodGet || got != path || q.Get("page") != fmt.Sprint(reads) || reads > 4 {
			t.Fatalf("read %d escaped its scope or bound: %s %s?%s", reads, method, got, q.Encode())
		}
		return markerFixtureReply(200, "["+strings.Repeat(`{"id":1,"body":"unrelated"},`, 29)+`{"id":2,"body":"unrelated"}]`), nil
	})
	markerFixtureBody(t, m)
	resp, err := m.recover(t.Context(), markerFixture)
	if resp != nil || err == nil || reads != 4 {
		t.Errorf("recovery = %v, %v after %d reads; want an inconclusive bounded lookup", resp, err, reads)
	}
}

func TestGitHubWriteMarkerGraphQLPartialErrorIsInconclusive(t *testing.T) {
	const payload = `{"query":"mutation($input: AddCommentInput!){addComment(input:$input){commentEdge{node{url}}}}","variables":{"input":{"subjectId":"I_7","body":"note"}}}`
	m := markerFixturePrepare(t, "/graphql", payload, func(context.Context, string, string, url.Values, []byte) (*http.Response, error) {
		return markerFixtureReply(200, `{"errors":[{"message":"forbidden"}],"data":{"node":{"id":"I_7","comments":{"nodes":[{"id":"IC_2","url":"https://example.invalid/comment/2","body":"note\n\n<!-- legion-key: 0123456789abcdef -->"}],"pageInfo":{"hasNextPage":false}}}}}`), nil
	})
	markerFixtureBody(t, m)
	resp, err := m.recover(t.Context(), markerFixture)
	if resp != nil || err == nil {
		t.Errorf("recovery = %v, %v; must not use partial GraphQL data", resp, err)
	}
}

func TestGitHubWriteMarkerStatusDescriptionBound(t *testing.T) {
	const path = "/repos/owner/example/statuses/" + markerFixtureSHA
	const suffix = " [legion-key:0123456789abcdef0123456789abcdef]"
	desc := strings.Repeat("é", 140-len(suffix))
	prepare := func(description string) *githubWriteMarker {
		return markerFixturePrepare(t, path, fmt.Sprintf(`{"description":%q,"state":"success"}`, description), func(context.Context, string, string, url.Values, []byte) (*http.Response, error) {
			t.Fatal("marking a status issued a read")
			return nil, nil
		})
	}
	if marker := prepare(desc + "x"); marker != nil {
		t.Fatal("description with no room for the production marker was marked")
	}
	m := prepare(desc)
	if m == nil {
		t.Fatal("description with exactly enough room was left unmarked")
	}
	payload, err := m.body("0123456789abcdef0123456789abcdef")
	var marked map[string]string
	if err != nil || json.Unmarshal(payload, &marked) != nil || marked["description"] != desc+suffix || marked["state"] != "success" {
		t.Fatalf("status payload = %v, %v", marked, err)
	}
	if _, present := marked["context"]; present {
		t.Error("marking a status changed its implicit context")
	}
}
