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

const ciRepairCensusRepo = "acme/repaired"

type ciRepairCensus struct {
	reads sync.Map
}

func (c *ciRepairCensus) record(r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/repos/"+ciRepairCensusRepo+"/") ||
		r.URL.Path == "/graphql" && r.Header.Get("User-Agent") == ciRepairUserAgent {
		c.reads.Store(r.Method+" "+r.URL.Path, r.Header.Get("User-Agent"))
	}
}

func (c *ciRepairCensus) drive(t *testing.T, natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter) {
	sha := strings.Repeat("e", 40)
	if err := natsClient.CreateCIDurable(t.Context(), bus.DispatchCIDurableConfig()); err != nil {
		t.Fatalf("create %s: %v", bus.DispatchCIDurable, err)
	}
	seedCIRepairReceipts(t, natsClient, database.Pool, sha)
	var instance string
	if err := database.Pool.QueryRow(t.Context(), `insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{fingerprint}', now() + interval '1 hour', $2) returning instance::text`,
		buildCommit, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register the repair's process: %v", err)
	}
	// The process repairs receipts by their key's claims, so the repair has drained.
	if _, err := database.Pool.Exec(t.Context(), `insert into server_process_ci_receipt_repair (instance, ci_receipt_repair)
		values ($1::uuid, 1)`, instance); err != nil {
		t.Fatalf("register the process's receipt repair: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update ci_repair_open set opened_at = clock_timestamp() - interval '70 minutes',
		opened_by = 'test', builds = array[$1::text]`, buildCommit); err != nil {
		t.Fatalf("open the CI repair fence 70 minutes ago: %v", err)
	}
	step, err := ciRepairStep(t.Context(), natsClient, database, app, apiBase, counted, nil, bus.Stream,
		func() (string, error) { return instance, nil }, nil)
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
	if _, sent := c.reads.Load(http.MethodPost + " /graphql"); !sent {
		t.Errorf("the repair's pass sent no GraphQL query for its status context, of %s at %s", ciRepairCensusRepo, sha)
	}
	// The step's client is metered: each of the five object reads above is counted under the
	// repository's installation before it is sent.
	var metered int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(calls), 0)::bigint from ci_repair_calls
		where installation_id <> 0`).Scan(&metered); err != nil {
		t.Fatalf("read the CI repair count: %v", err)
	}
	if metered < 5 {
		t.Errorf("the CI repair count holds %d requests under an installation, want at least the pass's 5 object reads", metered)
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
	if _, err := pool.Exec(t.Context(), `insert into ci_event_positions
		(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, 0, $3, $3)`, bus.DispatchCIDurable, stream.Epoch, stream.Now); err != nil {
		t.Fatal(err)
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
