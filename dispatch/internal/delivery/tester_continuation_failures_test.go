package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestReadinessRollupFailureClassesKeepSubjectsUnread(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"invalid cursor", "rate limit", "canceled continuation"} {
		t.Run(mode, func(t *testing.T) {
			r, fake := newReadinessTestReconcileWithClock(t, censusPacingClock{clocktest.New(windowTestStart)})
			pull := readinessTestPull("MERGEABLE", "base")
			cursor := "page-0"
			if mode == "invalid cursor" {
				cursor = ""
			}
			pull["statusCheckRollup"] = map[string]any{"commit": map[string]any{"oid": "head-7"},
				"contexts": map[string]any{"totalCount": 2, "pageInfo": map[string]any{"hasNextPage": true, "endCursor": cursor},
					"nodes": []any{map[string]any{"__typename": "CheckRun", "id": "run-1", "databaseId": 1,
						"name": "ci-ok", "status": "COMPLETED", "conclusion": "SUCCESS",
						"checkSuite": map[string]any{"app": map[string]any{"databaseId": 15368}}}}}}
			fake.pulls = []map[string]any{pull}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			passCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			continued := 0
			r.github = newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						t.Errorf("read request: %v", err)
						return
					}
					req.Body = io.NopCloser(bytes.NewReader(raw))
					var body struct{ Query string }
					if err := json.Unmarshal(raw, &body); err != nil {
						t.Errorf("decode request: %v", err)
						return
					}
					if strings.Contains(body.Query, "object(oid:$oid)") && strings.Contains(body.Query, "contexts(first:100,after:$after)") {
						continued++
						switch mode {
						case "rate limit":
							w.Header().Set("X-RateLimit-Remaining", "0")
							w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
							mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded for installation"}}})
						case "canceled continuation":
							cancel()
							<-req.Context().Done()
						default:
							t.Errorf("unexpected continuation for %s", mode)
						}
						return
					}
				}
				fake.app.mux.ServeHTTP(w, req)
			}})
			seeded := seedReadinessCoverage(t, r)
			err := r.sweepGitHubReadiness(passCtx)
			wantContinuations := 1
			if mode == "invalid cursor" {
				wantContinuations = 0
			}
			if err == nil || continued != wantContinuations {
				t.Fatalf("mode=%s continuations=%d want=%d sweep error=%v; want incomplete coverage", mode, continued, wantContinuations, err)
			}
			t.Logf("the pass reports %s: %v", mode, err)
			read, err := readWindowOf(t.Context(), r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
			if i < 0 || read.PullRequests[i].Facts == nil {
				t.Fatalf("approved #7 vanished after %s: %+v", mode, read.PullRequests)
			}
			if got := read.PullRequests[i].Facts.GitHubReadiness; got != nil && got.HeadChecks != nil {
				t.Fatalf("%s recorded a partial check rollup as read: %+v", mode, got)
			}
			s, err := NewAttributor().LoadEveryWindowSnapshot(t.Context(), r.pool, "acme/widgets", r.clock.Now())
			if err != nil {
				t.Fatal(err)
			}
			if renewed, want := readinessCoverageRenewed(t, r, seeded), mode != "canceled continuation"; renewed != want {
				t.Fatalf("%s left the completion clock at %v, renewed=%t; want it renewed only where the read ended its full read", mode, s.GitHubReadinessCompleteAt, renewed)
			}
		})
	}
}
