package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestGitHubMarkedWriteIntent(t *testing.T) {
	const comments = "/repos/zed/widget/issues/7/comments"
	const sha = "abcdef0123456789abcdef0123456789abcdef01"
	const commit = "/repos/zed/widget/commits/" + sha + "/statuses"
	const status = "/repos/zed/widget/statuses/" + sha
	const commentBody = `{"body":"one comment"}`
	const statusBody = `{"state":"success","context":"required-check","description":"build passed"}`

	for _, tc := range []struct {
		name, path, readPath, field, body string
		first                             int
		readsBeforeVisible                int
		second, third                     int
		wantPosts, wantReads              int
		changed                           bool
	}{
		{"different body is a new unkeyed intent", comments, comments, "body", commentBody, 502, 0, 201, 0, 2, 0, true},
		{"recovery uses a fresh read", comments, comments, "body", commentBody, 502, 0, 200, 0, 1, 1, false},
		{"lost connection cannot create twice", comments, comments, "body", commentBody, 0, 0, 200, 0, 1, 1, false},
		{"commit status is not resent after timeout", status, commit, "description", statusBody, 0, 2, 409, 0, 1, 1, false},
		{"a missed lookup is not proof of non-application", comments, comments, "body", commentBody, 502, 1, 409, 200, 1, 2, false},
		{"a GitHub conflict that wrote nothing can proceed", comments, comments, "body", commentBody, 409, 0, 201, 0, 2, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRuledRig(t, githubRules(), Options{
				GitHubAPIHost: boundHost, GitHubWriteCheck: allowFixtureGitHubWrite,
				GitHubWriteIntents: storetest.Open(t),
			})
			r.useGitHubAppGrant()
			r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
				workerName: {
					Type: "github-app", GitHubValue: githubname.ValueInstallations,
					Slots: map[string]string{githubAcmeSlot: githubAcmeToken, githubZedSlot: githubZedToken},
					GitHubScopes: map[string]secrets.TokenScope{
						githubAcmeSlot: {Account: "acme", InstallationID: 1},
						githubZedSlot:  {Account: "zed", InstallationID: 2},
					},
				},
			})
			var mu sync.Mutex
			var posts, reads int
			var marked string
			r.answerWith(func(w http.ResponseWriter, req *http.Request, got proxyrulestest.Request) bool {
				if req.Method == http.MethodGet && req.URL.Path == "/repos/zed/widget" {
					_, _ = fmt.Fprint(w, `{"full_name":"zed/widget","private":false}`)
					return true
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case req.Method == http.MethodPost && req.URL.Path == tc.path:
					posts++
					var fields map[string]string
					if err := json.Unmarshal([]byte(got.Body), &fields); err != nil {
						t.Error(err)
					}
					if tc.field == "description" && fields["context"] != "required-check" {
						t.Error("marking the status changed its required check context")
					}
					if req.Header.Get("Idempotency-Key") != "" || req.Header.Get("X-Idempotency-Key") != "" {
						t.Error("an unsupported idempotency header reached GitHub")
					}
					if posts == 1 {
						marked = fields[tc.field]
						if tc.first == 0 {
							panic(http.ErrAbortHandler)
						}
						w.Header().Set("X-Original-Only", "first response")
						w.WriteHeader(tc.first)
						_, _ = fmt.Fprint(w, `{"message":"first write reply"}`)
						return true
					}
					w.Header().Set("Location", "/fresh-create")
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprint(w, `{"id":9}`)
					return true
				case req.Method == http.MethodGet && req.URL.Path == tc.readPath:
					reads++
					if reads <= tc.readsBeforeVisible {
						_, _ = fmt.Fprint(w, `[]`)
						return true
					}
					w.Header().Set("ETag", `"fresh-read"`)
					_, _ = fmt.Fprintf(w, `[{"id":7,"%s":%q,"context":"required-check","url":"https://api.github.com/repos/zed/widget/issues/comments/7"}]`, tc.field, marked)
					return true
				case req.Method == http.MethodGet && req.URL.Path == "/repos/zed/widget/issues/comments/7":
					w.Header().Set("ETag", `"fresh-read"`)
					_, _ = fmt.Fprintf(w, `{"id":7,"body":%q}`, marked)
					return true
				default:
					return false
				}
			})

			call := func(body string) (*http.Response, string) {
				return r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+tc.path, body,
					"Authorization", "token "+workerPlaceholder, "Content-Type", "application/json", "Idempotency-Key", "unused-caller-key")
			}
			first, _ := call(tc.body)
			wantFirst := tc.first
			if wantFirst == 0 {
				wantFirst = http.StatusBadGateway
			}
			if first.StatusCode != wantFirst {
				t.Fatalf("setup write received %d, want %d", first.StatusCode, wantFirst)
			}
			if tc.first != 0 && first.Header.Get("X-Original-Only") != "first response" {
				t.Error("first request did not get GitHub's original response header")
			}
			secondBody := tc.body
			if tc.changed {
				secondBody = `{"body":"a different comment"}`
			}
			check := func(answer *http.Response, text string, want int) {
				if answer.StatusCode != want {
					t.Errorf("retry got %d: %s, want %d", answer.StatusCode, text, want)
				}
				if want == 200 && (answer.Header.Get("X-Original-Only") != "" || !strings.Contains(text, `"id":7`)) {
					t.Errorf("recovery did not return the fresh object: %s, %v", text, answer.Header)
				}
				if want == 201 && answer.Header.Get("Location") != "/fresh-create" {
					t.Error("a new write did not retain the response's Location header")
				}
			}
			second, text := call(secondBody)
			check(second, text, tc.second)
			if tc.third != 0 {
				third, text := call(tc.body)
				check(third, text, tc.third)
			}
			mu.Lock()
			defer mu.Unlock()
			if !strings.Contains(marked, "legion-key:") {
				t.Errorf("the first write did not carry a recovery marker: %q", marked)
			}
			if posts != tc.wantPosts || reads != tc.wantReads {
				t.Errorf("GitHub received %d writes and %d marker lookups, want %d and %d", posts, reads, tc.wantPosts, tc.wantReads)
			}
		})
	}
}
