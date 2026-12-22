package main

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// ciRepairCensusRepo is the repository of the CI repair row's head, which no other row reads.
const ciRepairCensusRepo = "acme/repaired"

// ciRepairCensus is the ci_repair row of TestEveryGitHubCallerCountsUnderItsOwnKind: reads holds
// the reads the census's fake GitHub was sent of the row's repository, by method and path, so the
// row shows each of the repair's readers sent its request.
type ciRepairCensus struct {
	reads sync.Map
}

// record keeps r's method, path and User-Agent where r reads ciRepairCensusRepo, or is a GraphQL
// query of the repair's client, whose repository is in its body alone.
func (c *ciRepairCensus) record(r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/repos/"+ciRepairCensusRepo+"/") ||
		r.URL.Path == "/graphql" && r.Header.Get("User-Agent") == ciRepairUserAgent {
		c.reads.Store(r.Method+" "+r.URL.Path, r.Header.Get("User-Agent"))
	}
}

// drive seeds the needs of seedCIRepairNeeds, runs one pass of the CI repair step built as
// startup_delivery.go builds it (ciRepairStep), on a client that counts its calls on counted and
// asks apiBase, and fails where a reader sent no request or sent it without ciRepairUserAgent.
func (c *ciRepairCensus) drive(t *testing.T, natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter) {
	sha := seedCIRepairNeeds(t, database.Pool)
	if err := natsClient.CreateCIDurable(t.Context(), bus.DispatchCIDurableConfig()); err != nil {
		t.Fatalf("create %s: %v", bus.DispatchCIDurable, err)
	}
	step, err := ciRepairStep(natsClient, database, app, apiBase, counted, cievents.DefaultWaits, metrics.New())
	if err != nil || step == nil {
		t.Fatalf("build the CI repair step: %v, %v", step, err)
	}
	step.Run(t.Context(), time.Now().Add(time.Minute))
	for _, read := range []string{"/check-runs/9101", "/check-suites/9200", "/actions/runs/9450", "/actions/runs/9500/attempts/2",
		"/check-suites/9300/check-runs"} {
		agent, sent := c.reads.Load(http.MethodGet + " /repos/" + ciRepairCensusRepo + read)
		if !sent {
			t.Errorf("the repair's pass sent no GET %s of %s", read, ciRepairCensusRepo)
		} else if agent != ciRepairUserAgent {
			t.Errorf("the repair's GET %s carried User-Agent %q, want %q", read, agent, ciRepairUserAgent)
		}
	}
	// The status context ci/marked is read by one GraphQL query, which the store names by its
	// User-Agent alone: the query's commit is in its body.
	if _, sent := c.reads.Load(http.MethodPost + " /graphql"); !sent {
		t.Errorf("the repair's pass sent no GraphQL query for its status context, of %s at %s", ciRepairCensusRepo, sha)
	}
}

// seedCIRepairNeeds stores, at the head of an open pull request of ciRepairCensusRepo, one object of
// each need whose reader the CI repair row drives, each owed since an hour before: an unresolved
// run (need 4, its read), a suite stored from a marker (need 5), a short completed suite (need 3,
// its runs' listing), a completed GitHub Actions suite with no workflow run (need 8, the run its
// run's URL names), a workflow run with attempts 1 and 3 (need 7, attempt 2), and a status context
// stored from a marker (need 5, its newest status, which one GraphQL query reads by the context's
// name: Commit.status.context(name:), StatusContextJSON). It answers the head.
func seedCIRepairNeeds(t *testing.T, pool *store.Pool) string {
	t.Helper()
	sha := strings.Repeat("e", 40)
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state, event_at) values ($1, 21, $2, 'open', now())`,
		`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status,
			conclusion, html_url, unresolved, unresolved_at, first_stored_at, last_delivery_at, last_message_at, stream_seq,
			stream_epoch, delivery)
		values (9101, 1, $1, $2, 'flaky', 9999, 'other-ci', 9100, 'completed', 'failure', 'https://ci.example/9101', true,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 1, 1, 'r1'),
		(9301, 1, $1, $2, 'listed', 9999, 'other-ci', 9300, 'completed', 'success', 'https://ci.example/9301', false, null,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 2, 1, 'r2'),
		(9401, 1, $1, $2, 'actions', 15368, 'github-actions', 9400, 'completed', 'success',
			'https://github.com/' || $1 || '/actions/runs/9450/job/9401', false, null,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 3, 1, 'r3')`,
		`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion,
			latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, body_omitted, first_stored_at,
			last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (9200, 1, $1, $2, 9999, 'other-ci', 'queued', '', 0, true, now() - interval '1 hour', null, true,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 4, 1, 's1'),
		(9300, 1, $1, $2, 9999, 'other-ci', 'completed', 'success', 2, true, now() - interval '1 hour', 1, false,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 5, 1, 's2'),
		(9400, 1, $1, $2, 15368, 'github-actions', 'completed', 'success', 1, true, now() - interval '1 hour', 1, false,
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 6, 1, 's3')`,
		`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion,
			run_started_at, updated_at, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (9500, 1, 9510, $1, $2, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', now() - interval '2 hours',
			now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours', 7, 1, 'w1'),
		(9500, 3, 9510, $1, $2, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', now() - interval '1 hour',
			now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 8, 1, 'w3')`,
		`insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_delivery_at,
			last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, 'ci/marked', true, now() - interval '1 hour', now() - interval '1 hour', now() - interval '1 hour', 9, 1, 'c1')`,
	} {
		if _, err := pool.Exec(t.Context(), statement, ciRepairCensusRepo, sha); err != nil {
			t.Fatalf("seed the CI repair row's needs: %v\n%s", err, statement)
		}
	}
	return sha
}
