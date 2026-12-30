//go:build testhooks

package testserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type reportProviderReplayFixture struct {
	TaskWorkflowRig
	run         string
	submitter   TourCaller
	facts       report.Facts
	requestBody []byte
	providerMu  sync.Mutex
	reads       []int
}

func NewReportProviderReplayFixture(t *testing.T, number, providerStatus int) *reportProviderReplayFixture {
	t.Helper()
	rig := NewTaskWorkflowRig(t)
	route := rig.RequireMounted(t, http.MethodPut, "/issues/{key}/runs/{run}/reports")
	if !core.KeyedMethodForTest(route) || !route.RequiresRequestKey || !route.AnswerHoldsSecret || route.AuthorizeRequestKey == nil {
		t.Fatal("the mounted report PUT must require a key, authorize its submitter, and keep its answer out of the ordinary key cache")
	}
	rig.ServeRepositoryRead(apitest.SettlementRepo)
	SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.SettlementRepo)
	apitest.SeedExec(t, rig.Database, "record the protected default branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
	team := uuid.NewString()
	run := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-provider-report-"+uuid.NewString())
	binding := rig.Confirm(t, run, team, worker)
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	facts := report.Facts{
		Summary: "Completed the work at the bound revision", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: number, RepositoryID: repositoryID, PullID: pullID},
	}
	body, err := json.Marshal(report.Submission{Launch: 1, BindingID: binding, Facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where lower(repo) = lower($1) and number = $2`, apitest.SettlementRepo, number); got != 0 {
		t.Fatalf("Dispatch already observed %s#%d in %d rows, so the provider read would be optional", apitest.SettlementRepo, number, got)
	}
	f := &reportProviderReplayFixture{TaskWorkflowRig: rig, run: run, submitter: worker, facts: facts, requestBody: body}
	f.AnswerPull(providerStatus)
	return f
}

func (f *reportProviderReplayFixture) Request(t *testing.T, key string) *http.Request {
	t.Helper()
	request := f.ReportRequest(t, f.run, f.submitter, nil, key)
	request.Body = io.NopCloser(bytes.NewReader(f.requestBody))
	request.ContentLength = int64(len(f.requestBody))
	return request
}

func (f *reportProviderReplayFixture) AnswerPull(status int) {
	pull := f.facts.PullRequest
	path := fmt.Sprintf("/repos/%s/pulls/%d", pull.Repository, pull.Number)
	f.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) {
		f.providerMu.Lock()
		f.reads = append(f.reads, status)
		f.providerMu.Unlock()
		if status != http.StatusOK {
			routing.WriteJSON(w, status, map[string]string{"message": http.StatusText(status)})
			return
		}
		routing.WriteJSON(w, http.StatusOK, map[string]any{
			"id": pull.PullID, "number": pull.Number, "state": "open",
			"base": map[string]any{"ref": "main", "repo": map[string]any{"id": pull.RepositoryID, "full_name": pull.Repository}},
			"head": map[string]any{"ref": "legion/work", "sha": f.facts.Commit},
		})
	})
}

func (f *reportProviderReplayFixture) CheckProviderReads(t *testing.T, stage string, want ...int) {
	t.Helper()
	f.providerMu.Lock()
	defer f.providerMu.Unlock()
	if !slices.Equal(f.reads, want) {
		t.Errorf("%s: GitHub pull HTTP responses = %v, want %v", stage, f.reads, want)
	}
}

func (f *reportProviderReplayFixture) CheckEffects(t *testing.T, stage string, want int) {
	t.Helper()
	var receipts, events, acceptances, handoffs int
	err := f.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2),
		(select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'),
		(select count(*) from workflow_run_report_acceptances a join workflow_run_reports r on r.id = a.receipt_id
			where r.issue_key = $1 and r.run_id = $2),
		(select count(*) from handoffs where issue_key = $1)`, f.Issue.Key, f.run).Scan(&receipts, &events, &acceptances, &handoffs)
	if err != nil {
		t.Fatalf("%s: read report effects: %v", stage, err)
	}
	if receipts != want || events != want || acceptances != want || handoffs != want {
		t.Errorf("%s: got %d receipts, %d acceptance events, %d acceptance records and %d handoffs, want %d each",
			stage, receipts, events, acceptances, handoffs, want)
	}
}

func (f *reportProviderReplayFixture) CheckKeptRefusals(t *testing.T, key string, want int64) {
	t.Helper()
	if got := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_report_refusals
		where issue_key = $1 and run_id = $2 and request_key = $3`, f.Issue.Key, f.run, key); got != want {
		t.Errorf("the report key kept %d refusals, want %d", got, want)
	}
	if got := apitest.CountRows(t, f.Database, `select count(*) from request_keys
		where idempotency_key = $1 and (status is not null or response is not null)`, key); got != 0 {
		t.Errorf("the ordinary key cache kept %d report answers, want 0", got)
	}
}

func (f *reportProviderReplayFixture) RequireAcceptance(t *testing.T, answer *httptest.ResponseRecorder, key string) {
	t.Helper()
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the report after GitHub recovery", answer, http.StatusOK))
	if receipt.ID == "" || !receipt.ForLaunch(f.Issue.Key, f.run, 1, f.submitter.Token) ||
		receipt.Status != report.Accepted || !receipt.Facts.SameAs(f.facts) ||
		answer.Header().Get(contracts.IdempotencyKeyHeader) != key || apitest.Replayed(answer) {
		t.Fatalf("recovered submission returned %s with headers %v, want a new acceptance of the original report", answer.Body, answer.Header())
	}
	fields := apitest.DecodeBody[map[string]json.RawMessage](t, answer)
	if _, included := fields["write_recipients"]; included {
		t.Errorf("the accepted report includes write_recipients: %s", answer.Body)
	}
	pull := f.facts.PullRequest
	var linked bool
	err := f.Database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from workflow_run_reports r
		join workflow_run_report_acceptances a on a.receipt_id = r.id
		join events e on e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
		where r.id = $1 and a.request_key = $2 and a.submitter_session = $3
			and r.pull_repository_id = $4 and r.pull_request_id = $5
			and e.payload = jsonb_build_object('run', r.run_id::text, 'receipt', r.id::text)
	)`, receipt.ID, key, f.submitter.Token, pull.RepositoryID, pull.PullID).Scan(&linked)
	if err != nil || !linked {
		t.Fatalf("the receipt did not commit with the accepted key, confirmed GitHub IDs and its acceptance event: %v", err)
	}
}
