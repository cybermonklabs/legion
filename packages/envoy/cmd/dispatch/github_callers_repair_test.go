package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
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

func (c *ciRepairCensus) drive(t *testing.T, natsClient *envoybustest.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter) {
	sha := strings.Repeat("e", 40)
	if err := envoybustest.ProvisionCIEvidence(natsClient.JS(), 1); err != nil {
		t.Fatalf("provision the CI evidence streams: %v", err)
	}
	seedCIRepairReceipts(t, natsClient, database.Pool, sha)
	step, err := ciRepairStep(natsClient, database, app, apiBase, counted, nil,
		cievents.DefaultWaits, metrics.New())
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
}

func (c *ciRepairCensus) lookAtASilentCommit(t *testing.T, natsClient *envoybustest.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter, runsEnded bool) {
	sha, number, at := strings.Repeat("d", 40), 7, time.Now().Add(-time.Hour)
	if runsEnded {
		sha, number = strings.Repeat("c", 40), 8
		if _, err := database.Pool.Exec(t.Context(), `insert into ci_silent_commits (repo, head_sha, message_at, counts_from, held, generation, judged_through,
			first_asked_at, asked_at, ended_at) values ($1, $2, $3, $3, true, 1, $3, $3, $3, $3)`, ciRepairCensusRepo, sha, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state, event_at) values ($1, ` + strconv.Itoa(number) + `, $2, 'open', $3)`,
		`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, conclusion, html_url, started_at,
			first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			values (` + strconv.Itoa(9700+number) + `, 1, $1, $2, 'test', 15368, 'github-actions', ` + strconv.Itoa(9600+number) + `, 'in_progress', '', 'https://github.com/acme/repaired/runs/9701', $3, $3, $3, $3, $3, 1, 1, 'silent')`,
		`insert into ci_head_evidence (repo, head_sha, generation, moved_at) values ($1, $2, 1, $3)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, ciRepairCensusRepo, sha, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update ci_event_positions set last_commit_at = now(), fetched_published_at = now() where durable = $1`, envoybustest.DispatchCIDurable); err != nil {
		t.Fatal(err)
	}
	step, err := ciRepairStep(natsClient, database, app, apiBase, counted, nil, cievents.DefaultWaits, metrics.New())
	if err != nil || step == nil {
		t.Fatalf("build the CI repair step: %v, %v", step, err)
	}
	step.Run(t.Context(), time.Now().Add(time.Minute))
}

func seedCIRepairReceipts(t *testing.T, client *envoybustest.Client, pool *store.Pool, sha string) {
	t.Helper()
	for range 5 {
		if _, err := client.JS().Publish(contracts.GitHubCICopyReferenceStreamSubject(
			contracts.GithubCICopySubject("acme", "repaired", contracts.GithubCheckRun, "completed")), []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.JS().PurgeStream(cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	stream, err := client.CIStreamInfo(t.Context(), cievidence.CopiesStream)
	if err != nil || stream.LastSeq < 5 || stream.FirstSeq <= 5 {
		t.Fatalf("read repair census stream: %+v, %v", stream, err)
	}
	receipts, err := client.CIStreamInfo(t.Context(), cievidence.ReceiptsStream)
	if err != nil {
		t.Fatalf("read the receipts stream: %v", err)
	}
	reader, err := client.CIConsumerInfoOn(t.Context(), cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || !reader.Exists {
		t.Fatalf("read the receipts durable: %+v, %v", reader, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_event_positions
		(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at, consumer_created)
		values ($1, 0, $2, 0, $5, $5, 0), ($3, 0, $4, 0, $5, $5, $6)`, envoybustest.DispatchCICopiesPosition, stream.Epoch,
		cievidence.ReceiptsDurable, receipts.Epoch, stream.Now, reader.Created); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values ($1,1,5,$2,$3,$3,'ready')`, stream.Epoch, int64(stream.LastSeq), stream.Now); err != nil {
		t.Fatal(err)
	}
	dueForAnyKind := stream.Now.Add(-30 * time.Minute)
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
			(repo,repository_id,head_sha,kind,object_id,context,attempt,delivery_guid,stream_epoch,raw_seq,received_at,raw_stream)
			values ($1,1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, ciRepairCensusRepo, sha, x.kind, x.id,
			x.name, x.attempt, fmt.Sprintf("repair-census-debt-%d", i), stream.Epoch, i+1, dueForAnyKind, cievidence.CopiesStream); err != nil {
			t.Fatal(err)
		}
	}
}
