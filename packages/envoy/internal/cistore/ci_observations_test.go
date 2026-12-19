package cistore_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
)

// Each check observation a webhook delivery brings, through the listener's real webhook route and
// CI record, counts once in envoy_ci_observations_total by what the record's rules decided: new for
// a check run or a suite the record did not hold, transition for a held one whose state the record
// took as new, and repeat for one the record already holds or refuses. An older concluded run
// under a newer skipped run is a transition when it becomes the retained concluded run, and its
// redelivery is a repeat. Each value starts at 0, before any delivery.
func TestEachCheckObservationIsCountedNewTransitionOrRepeat(t *testing.T) {
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	store := openListener(t, client.Conn)

	const (
		secret = "s"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	met := metrics.New()
	handler := webhook.GitHubHandler(secret, "@legion", "", client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithSeries(webhook.NewSeries(met)))
	counts := func() map[string]string {
		t.Helper()
		scrape := httptest.NewRecorder()
		met.Handler().ServeHTTP(scrape, httptest.NewRequest("GET", "/metrics", nil))
		got := map[string]string{}
		for _, outcome := range []string{"new", "transition", "repeat", "other"} {
			prefix := fmt.Sprintf("envoy_ci_observations_total{outcome=%q} ", outcome)
			for line := range strings.Lines(scrape.Body.String()) {
				if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), prefix); ok {
					got[outcome] = value
				}
			}
		}
		return got
	}
	if got := counts(); got["new"] != "0" || got["transition"] != "0" || got["repeat"] != "0" || got["other"] != "0" {
		t.Fatalf("before any delivery the observations read %v; want each outcome at 0", got)
	}

	type delivery struct{ event, body string }
	run := func(id int, name, status, conclusion, at string) delivery {
		timestamps := fmt.Sprintf(`"started_at": %q`, at)
		if status == "completed" {
			timestamps = fmt.Sprintf(`"completed_at": %q`, at)
		}
		return delivery{"check_run", fmt.Sprintf(`{
			"action": %q,
			"check_run": {"id": %d, "name": %q, "status": %q, "conclusion": %q, %s,
				"head_sha": %q, "check_suite": {"id": 9100}, "app": {"id": 15368}, "pull_requests": [{"number": 42}]},
			"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
		}`, status, id, name, status, conclusion, timestamps, sha)}
	}
	suite := func(conclusion, at string) delivery {
		return delivery{"check_suite", fmt.Sprintf(`{
			"action": "completed",
			"check_suite": {"id": 9200, "status": "completed", "conclusion": %q, "updated_at": %q,
				"latest_check_runs_count": 1, "head_sha": %q, "app": {"id": 15368}, "pull_requests": [{"number": 42}]},
			"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
		}`, conclusion, at, sha)}
	}
	firstBuild, firstSuite := run(10, "build", "in_progress", "", "2026-11-22T02:50:00Z"), suite("success", "2026-11-22T03:00:00Z")
	for i, step := range []struct {
		name     string
		delivery delivery
		outcome  string
	}{
		{"a first run of build", firstBuild, "new"},
		{"the same delivery again", firstBuild, "repeat"},
		{"the run completed", run(10, "build", "completed", "success", "2026-11-22T02:55:00Z"), "transition"},
		{"an older run of build", run(9, "build", "completed", "failure", "2026-11-22T02:56:00Z"), "repeat"},
		{"a first run of lint", run(11, "lint", "completed", "success", "2026-11-22T02:57:00Z"), "new"},
		{"a first suite", firstSuite, "new"},
		{"the same suite again", firstSuite, "repeat"},
		{"the suite at a newer time and another conclusion", suite("failure", "2026-11-22T03:05:00Z"), "transition"},
		{"a first skipped run of go-tests", run(13, "go-tests", "completed", "skipped", "2026-11-22T03:07:00Z"), "new"},
		{"an older failed run under the skipped run", run(12, "go-tests", "completed", "failure", "2026-11-22T03:06:00Z"), "transition"},
		{"the retained failed run again", run(12, "go-tests", "completed", "failure", "2026-11-22T03:06:00Z"), "repeat"},
		{"a newer passed run replaces both", run(14, "go-tests", "completed", "success", "2026-11-22T03:08:00Z"), "transition"},
	} {
		before := counts()
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(step.delivery.body))
		req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%d", i))
		req.Header.Set("X-GitHub-Event", step.delivery.event)
		req.Header.Set("X-Hub-Signature-256", sign(secret, []byte(step.delivery.body)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("%s: the delivery answered %d, body=%s", step.name, rr.Code, rr.Body.String())
		}
		after := counts()
		for _, outcome := range []string{"new", "transition", "repeat", "other"} {
			want := before[outcome]
			if outcome == step.outcome {
				want = fmt.Sprint(atoi(t, before[outcome]) + 1)
			}
			if after[outcome] != want {
				t.Fatalf("%s: %s reads %q after the delivery, from %q; want %q (the observations read %v)", step.name, outcome, after[outcome], before[outcome], want, after)
			}
		}
	}
	if got := counts(); got["new"] != "4" || got["transition"] != "4" || got["repeat"] != "4" || got["other"] != "0" {
		t.Fatalf("after every delivery the observations read %v; want new 4, transition 4, repeat 4, other 0", got)
	}
}

// atoi is value, a count the scrape wrote, as an int.
func atoi(t *testing.T, value string) int {
	t.Helper()
	var n int
	if _, err := fmt.Sscan(value, &n); err != nil {
		t.Fatalf("the count %q is no number: %v", value, err)
	}
	return n
}
