package delivery

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

// A batch can omit or refuse a pull request after the open census identified
// it. The subject must stay visible without a passing readiness observation. A read
// whose batch omits the pull request ends its full read and renews the completion
// clock; a refused batch ends the read before that.
func TestReadinessBatchKeepsNewSubjects(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		name, wantError := "null_alias", "the batch did not answer #7"
		if refused {
			name, wantError = "refused_batch", "readiness batch deliberately refused"
		}
		t.Run(name, func(t *testing.T) {
			r, fake := newReadinessTestReconcileWithClock(t, censusPacingClock{clocktest.New(windowTestStart)})
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			reject := true
			batches := 0
			r.github = newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						t.Errorf("read the GraphQL request: %v", err)
						return
					}
					req.Body = io.NopCloser(bytes.NewReader(raw))
					var body struct{ Query string }
					if err := json.Unmarshal(raw, &body); err != nil {
						t.Errorf("decode the GraphQL request: %v", err)
						return
					}
					if reject && strings.Contains(body.Query, "p0:pullRequest(number:$n0)") && strings.Contains(body.Query, "statusCheckRollup") {
						batches++
						if refused {
							mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "FORBIDDEN", "message": wantError}}})
						} else {
							mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{"nameWithOwner": "acme/widgets", "p0": nil}, "rateLimit": map[string]any{"cost": 1}}})
						}
						return
					}
				}
				fake.app.mux.ServeHTTP(w, req)
			}})
			ctx := t.Context()
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			seeded := seedReadinessCoverage(t, r)
			if err := r.sweepGitHubReadiness(ctx); batches != 1 || err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("readiness batches=%d, sweep error=%v; want one batch and %q", batches, err, wantError)
			}
			s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", r.clock.Now())
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
			if i < 0 || s.PullRequests[i].Head != "head-7" || s.PullRequests[i].GitHubReadiness != nil {
				t.Fatalf("the refused batch lost the subject or recorded an observation: %+v", s.PullRequests)
			}
			if renewed := readinessCoverageRenewed(t, r, seeded); renewed == refused {
				t.Fatalf("%s: the completion clock is %s, renewed=%t; want it renewed only where the read ended its full read", name, s.GitHubReadinessCompleteAt, renewed)
			}
			reject = false
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("whole answer after the refused batch: %v", err)
			}
			if got := readGitHubReadinessTest(t, r); got["head"] != "head-7" || got["review"] != "APPROVED" {
				t.Fatalf("the whole answer did not make #7 readable: %v", got)
			}
		})
	}
}
