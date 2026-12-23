package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// Drive the real repair client with already-proved receipt debts. The intake's
// stock-broker loss proof is exercised in the delivery tests.
func (c *ciRepairCensus) drive(t *testing.T, natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter) {
	sha := strings.Repeat("e", 40)
	if err := natsClient.CreateCIDurable(t.Context(), bus.DispatchCIDurableConfig()); err != nil {
		t.Fatalf("create %s: %v", bus.DispatchCIDurable, err)
	}
	seedCIRepairReceipts(t, natsClient, database.Pool, sha)
	step, err := ciRepairStep(natsClient, database, app, apiBase, counted)
	if err != nil || step == nil {
		t.Fatalf("build the CI repair step: %v, %v", step, err)
	}
	step.Run(t.Context(), time.Now().Add(time.Minute))
	for _, read := range []string{"/check-runs/9101", "/check-suites/9200", "/actions/jobs/9450", "/actions/runs/9500/attempts/2"} {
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

func seedCIRepairReceipts(t *testing.T, client *bus.Client, pool *store.Pool, sha string) {
	t.Helper()
	for range 5 {
		if _, err := client.JS().Publish(contracts.GithubSubject("acme", "repaired", "ci.check_run.completed"), []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	stream, err := client.NotificationStreamInfo(t.Context())
	if err != nil || stream.LastSeq < 5 {
		t.Fatalf("read repair census stream: %+v, %v", stream, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values ($1,1,5,$2,$3,$3,'ready')`, stream.Epoch, int64(stream.LastSeq), stream.Now); err != nil {
		t.Fatal(err)
	}
	for i, x := range []struct {
		kind    string
		id      int64
		attempt int
		name    string
	}{
		{contracts.GithubCheckRun, 9101, 0, ""},
		{contracts.GithubCheckSuite, 9200, 0, ""},
		{contracts.GithubWorkflowJob, 9450, 0, ""},
		{contracts.GithubWorkflowRun, 9500, 2, ""},
		{contracts.GithubStatusKind, 0, 0, "ci/marked"},
	} {
		if _, err := pool.Exec(t.Context(), `insert into ci_receipt_debts
			(repo,repository_id,head_sha,kind,object_id,context,attempt,delivery_guid,stream_epoch,raw_seq,received_at)
			values ($1,1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, ciRepairCensusRepo, sha, x.kind, x.id,
			x.name, x.attempt, fmt.Sprintf("repair-census-debt-%d", i), stream.Epoch, i+1, stream.Now); err != nil {
			t.Fatal(err)
		}
	}
}
