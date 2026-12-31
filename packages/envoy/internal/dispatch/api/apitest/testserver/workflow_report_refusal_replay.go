//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
	"github.com/cybermonklabs/legion/packages/envoy/webhooktest"
)

type reportObservationReplayFixture struct {
	TaskWorkflowRig
	run         string
	submitter   TourCaller
	facts       report.Facts
	requestBody []byte
}

func NewReportObservationReplayFixture(t *testing.T, number int, nameOnly bool) *reportObservationReplayFixture {
	return newReportObservationReplayFixture(t, number, nameOnly, false)
}

func NewBoundReportObservationReplayFixture(t *testing.T) *reportObservationReplayFixture {
	return newReportObservationReplayFixture(t, apitest.SettlementPull, false, true)
}

func newReportObservationReplayFixture(t *testing.T, number int, nameOnly, bindPull bool) *reportObservationReplayFixture {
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
	tasks := []map[string]any{{"id": "work", "role": "implementer", "merges": !bindPull}}
	if bindPull {
		tasks = append(tasks, map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"work"}})
	}
	rig.SetPlan(t, tasks...)
	team := uuid.NewString()
	run := rig.Take(t, "work", team)
	rig.Github.RejectRequests(t)
	worker := rig.Worker(t, "session-pull-report-"+uuid.NewString())
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	facts := report.Facts{
		Summary: "Completed the work at the bound revision", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: number, RepositoryID: repositoryID, PullID: pullID},
	}
	if nameOnly {
		facts.PullRequest.RepositoryID, facts.PullRequest.PullID = 0, 0
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where lower(repo) = lower($1) and number = $2`, apitest.SettlementRepo, number); got != 0 {
		t.Fatalf("Dispatch already observed %s#%d in %d rows", apitest.SettlementRepo, number, got)
	}
	f := &reportObservationReplayFixture{TaskWorkflowRig: rig, run: run, submitter: worker, facts: facts}
	var binding string
	if bindPull {
		f.ObserveSignedPull(t, repositoryID, pullID)
		settlement := TaskSettlementFixture{TaskWorkflowRig: rig, Team: team}
		binding = settlement.ConfirmAt(t, run, worker, facts.Commit)
	} else {
		binding = rig.Confirm(t, run, team, worker)
	}
	body, err := json.Marshal(report.Submission{Launch: 1, BindingID: binding, Facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	f.requestBody = body
	return f
}

func (f *reportObservationReplayFixture) CheckLaunchPull(t *testing.T, number int, pullID int64) {
	t.Helper()
	var placement report.Placement
	if err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, f.run).Scan(&placement); err != nil {
		t.Fatal(err)
	}
	repositoryID := apitest.TestRepositoryIDOf(apitest.SettlementRepo)
	if placement.Repository != apitest.SettlementRepo || placement.RepositoryID != repositoryID ||
		placement.PullRequest != number || placement.PullID != pullID {
		t.Fatalf("stored placement = %+v, want repository ID %d, number %d, and pull ID %d", placement, repositoryID, number, pullID)
	}
}

func (f *reportObservationReplayFixture) Request(t *testing.T, key string) *http.Request {
	t.Helper()
	request := f.ReportRequest(t, f.run, f.submitter, nil, key)
	request.Body = io.NopCloser(bytes.NewReader(f.requestBody))
	request.ContentLength = int64(len(f.requestBody))
	return request
}

func (f *reportObservationReplayFixture) RequestWithRepositoryID(t *testing.T, key string, repositoryID int64) *http.Request {
	t.Helper()
	var submission report.Submission
	if err := json.Unmarshal(f.requestBody, &submission); err != nil {
		t.Fatal(err)
	}
	submission.PullRequest.RepositoryID = repositoryID
	return f.ReportRequest(t, f.run, f.submitter, submission, key)
}

func (f *reportObservationReplayFixture) ObservePull(t *testing.T, repositoryID, pullID int64) {
	t.Helper()
	f.ObservePullAt(t, repositoryID, pullID, time.Now().UTC())
}

func (f *reportObservationReplayFixture) ObservePullAt(t *testing.T, repositoryID, pullID int64, at time.Time) {
	t.Helper()
	pull := f.facts.PullRequest
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
		Repo: pull.Repository, Number: pull.Number, PullRepositoryID: repositoryID, PullRequestID: pullID,
		HeadSHA: f.facts.Commit, HeadRef: "legion/work", BaseRef: "main", State: "open", FromEvent: true,
		VerifiedHeadRepository: pull.Repository,
		IssueKey:               &f.Issue.Key, AttributionSource: "title", AttributionComplete: true, EventAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
}

// ObserveSignedPull waits for the repository's intake to store a pull from the GitHub webhook.
func (f *reportObservationReplayFixture) ObserveSignedPull(t *testing.T, repositoryID, pullID int64) {
	t.Helper()
	pull := f.facts.PullRequest
	owner, name, _ := strings.Cut(pull.Repository, "/")
	_, natsURL := testnats.Start(t)
	publisher, err := envoybustest.ConnectOwningStream([]string{natsURL}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	t.Cleanup(publisher.Close)

	github := f.intakeGitHub(t)
	callers, err := f.Database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the intake lease pool: %v", err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intake lease callers: %v", err)
	}
	deps := api.ServerDepsForTest(f.Served)
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
		},
		Pool: f.Database.Pool, Leases: leases, GitHub: github, Broker: deps.Events, Attributor: deps.Attributor,
	}, delivery.WithIntakeRepository(pull.Repository))
	if err != nil {
		cancel()
		t.Fatalf("start the repository's delivery intake: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	js := publisher.JS()
	wait := natsgo.Context(testwait.Context(t))
	const stream, durable = testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable
	testwait.Until(t, "the delivery intake to bind before the webhook", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("push bound = %t", info.PushBound), info.PushBound
	})

	at := time.Now().UTC().Format(time.RFC3339)
	repository := map[string]any{"id": repositoryID, "full_name": pull.Repository, "name": name, "owner": map[string]any{"login": owner}}
	body, err := json.Marshal(map[string]any{
		"action": "opened", "number": pull.Number, "repository": repository,
		"pull_request": map[string]any{
			"id": pullID, "number": pull.Number, "state": "open", "title": f.Issue.Key + ": Add widget support",
			"body": "Add support for a configurable widget.", "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", pull.Repository, pull.Number),
			"user": map[string]any{"login": "example-author"}, "updated_at": at,
			"head": map[string]any{"sha": f.facts.Commit, "ref": "legion/work", "repo": repository},
			"base": map[string]any{"ref": "main", "repo": repository},
		},
	})
	if err != nil {
		t.Fatalf("encode the pull_request webhook: %v", err)
	}
	const secret = "report-pull-webhook-test"
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	apitest.PostSignedDelivery(t, route, secret, "pull_request", uuid.NewString(), body, nil)
	subject := contracts.GithubResourceSubject(owner, name, "pr", fmt.Sprint(pull.Number))
	stored, err := js.GetLastMsg(stream, subject, wait)
	if err != nil {
		t.Fatalf("read the signed pull_request envelope on %s: %v", subject, err)
	}
	testwait.Until(t, "the delivery intake to acknowledge the pull_request webhook", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("acknowledged through sequence %d, want %d", info.AckFloor.Stream, stored.Sequence),
			info.AckFloor.Stream >= stored.Sequence
	})

	var gotRepositoryID, gotPullID int64
	var gotIssue, gotHead string
	var complete bool
	err = f.Database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
		coalesce(issue_key, ''), head_sha, attribution_complete from pull_request_heads where repo = $1 and number = $2`,
		pull.Repository, pull.Number).Scan(&gotRepositoryID, &gotPullID, &gotIssue, &gotHead, &complete)
	if err != nil {
		t.Fatalf("read the signed webhook observation for %s#%d: %v", pull.Repository, pull.Number, err)
	}
	if gotRepositoryID != repositoryID || gotPullID != pullID {
		t.Fatalf("webhook observation for %s#%d stored repository ID %d and pull request ID %d, want %d and %d",
			pull.Repository, pull.Number, gotRepositoryID, gotPullID, repositoryID, pullID)
	}
	if gotIssue != f.Issue.Key || gotHead != f.facts.Commit || !complete {
		t.Fatalf("webhook observation for %s#%d at %s credited %q (complete %t), want %s at %s with complete attribution",
			pull.Repository, pull.Number, gotHead, gotIssue, complete, f.Issue.Key, f.facts.Commit)
	}
}

func (f *reportObservationReplayFixture) intakeGitHub(t *testing.T) *githubapp.Client {
	t.Helper()
	pull := f.facts.PullRequest
	const token = "example-intake-reader"
	commitsPath := fmt.Sprintf("/repos/%s/pulls/%d/commits", pull.Repository, pull.Number)
	base := githubtest.Server(t, githubtest.Spec{Token: token, Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != commitsPath {
			githubtest.Unexpected(t, w, r)
			return
		}
		core.WriteJSON(w, http.StatusOK, []any{map[string]any{
			"sha": f.facts.Commit, "commit": map[string]any{"message": "Add widget support"},
		}})
	}})
	client, err := githubapp.NewRepositoryReader(base, func(_ context.Context, owner, name string) (string, int64, time.Time, error) {
		if owner+"/"+name != pull.Repository {
			return "", 0, time.Time{}, fmt.Errorf("the intake requested credentials for %s/%s", owner, name)
		}
		return token, apitest.TourInstallation, time.Now().Add(time.Hour), nil
	})
	if err != nil {
		t.Fatalf("open the intake's GitHub client: %v", err)
	}
	return client
}

func (f *reportObservationReplayFixture) CheckEffects(t *testing.T, stage string, want int) {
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
	t.Logf("%s receipts=%d acceptance_events=%d acceptance_records=%d handoffs=%d", stage, receipts, events, acceptances, handoffs)
}

func (f *reportObservationReplayFixture) CheckKeptRefusals(t *testing.T, key string, want int64) {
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

func (f *reportObservationReplayFixture) RequireAcceptance(t *testing.T, answer *httptest.ResponseRecorder, key string) report.Receipt {
	t.Helper()
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the report with a recorded pull", answer, http.StatusOK))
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
	repositoryID, pullID := apitest.TestPullIDs(pull.Repository, pull.Number)
	var linked bool
	err := f.Database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from workflow_run_reports r
		join workflow_run_report_acceptances a on a.receipt_id = r.id
		join events e on e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
		where r.id = $1 and a.request_key = $2 and a.submitter_session = $3
			and r.pull_repository_id = $4 and r.pull_request_id = $5
			and e.payload = jsonb_build_object('run', r.run_id::text, 'receipt', r.id::text)
	)`, receipt.ID, key, f.submitter.Token, repositoryID, pullID).Scan(&linked)
	if err != nil || !linked {
		t.Fatalf("the receipt did not commit with the accepted key, recorded pull IDs and its acceptance event: %v", err)
	}
	return receipt
}
