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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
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
	tasks := []map[string]any{{"id": "work", "role": "implementer", "merges": !bindPull}}
	if bindPull {
		tasks = append(tasks, map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"work"}})
	}
	f, team := prepareReportObservationReplayFixture(t, number, apitest.TaskWorkflowHead, nameOnly, tasks...)
	f.Github.RejectRequests(t)
	var binding string
	if bindPull {
		repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
		f.ObserveSignedPull(t, repositoryID, pullID)
		settlement := TaskSettlementFixture{TaskWorkflowRig: f.TaskWorkflowRig, Team: team}
		binding = settlement.ConfirmAt(t, f.run, f.submitter, f.facts.Commit)
	} else {
		binding = f.Confirm(t, f.run, team, f.submitter)
	}
	f.setReportBinding(t, binding)
	return f
}

func NewResultFirstReportObservationReplayFixture(t *testing.T) *reportObservationReplayFixture {
	t.Helper()
	f, team := prepareReportObservationReplayFixture(t, apitest.SettlementPull, apitest.NewHeadCommit, false,
		map[string]any{"id": "work", "role": "implementer", "merges": true})
	f.recordResultBeforePullEvent(t)
	f.Github.RejectRequests(t)
	f.setReportBinding(t, f.confirmAfterResult(t, team))
	return f
}

func prepareReportObservationReplayFixture(t *testing.T, number int, head string, nameOnly bool, tasks ...map[string]any) (*reportObservationReplayFixture, string) {
	t.Helper()
	rig := NewTaskWorkflowRig(t)
	route := rig.RequireMounted(t, http.MethodPut, "/issues/{key}/runs/{run}/reports")
	if !usecases.KeyedMethodForTest(route) || !route.RequiresRequestKey || !route.AnswerHoldsSecret || route.AuthorizeRequestKey == nil {
		t.Fatal("the mounted report PUT must require a key, authorize its submitter, and keep its answer out of the ordinary key cache")
	}
	rig.ServeRepositoryRead(apitest.SettlementRepo)
	SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.SettlementRepo)
	apitest.SeedExec(t, rig.Database, "record the protected default branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	rig.SetPlan(t, tasks...)
	team := uuid.NewString()
	run := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-pull-report-"+uuid.NewString())
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	facts := report.Facts{
		Summary: "Completed the work at the bound revision", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: number, RepositoryID: repositoryID, PullID: pullID},
	}
	if nameOnly {
		facts.PullRequest.RepositoryID, facts.PullRequest.PullID = 0, 0
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where lower(repo) = lower($1) and number = $2`, apitest.SettlementRepo, number); got != 0 {
		t.Fatalf("Dispatch already observed %s#%d in %d rows", apitest.SettlementRepo, number, got)
	}
	return &reportObservationReplayFixture{TaskWorkflowRig: rig, run: run, submitter: worker, facts: facts}, team
}

func (f *reportObservationReplayFixture) setReportBinding(t *testing.T, binding string) {
	t.Helper()
	body, err := json.Marshal(report.Submission{Launch: 1, BindingID: binding, Facts: f.facts})
	if err != nil {
		t.Fatal(err)
	}
	f.requestBody = body
}

func (f *reportObservationReplayFixture) recordResultBeforePullEvent(t *testing.T) {
	t.Helper()
	f.recordResultOn(t, f.TaskWorkflowRig)
}

// recordResultOn posts a pass of the task issue's check k1 at the reported commit from recorder's
// issue, the task issue itself or a descendant, before any pull_request event.
func (f *reportObservationReplayFixture) recordResultOn(t *testing.T, recorder TaskWorkflowRig) {
	t.Helper()
	pull, head := f.facts.PullRequest, f.facts.Commit
	verification := f.IssueDocument(t, f.Issue.Key, "verification.md", apitest.TourChecks)
	f.RequireMounted(t, http.MethodPost, "/issues/{key}/results")
	commitPath := fmt.Sprintf("/repos/%s/commits/%s", pull.Repository, head)
	var verificationReads, pullReads atomic.Int64
	f.Github.Answer(http.MethodGet, commitPath, func(w http.ResponseWriter, _ *http.Request) {
		verificationReads.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintln(w, head)
	})
	updatedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	title := f.Issue.Key + ": Pull discovered while recording the result"
	repository := map[string]any{"id": pull.RepositoryID, "full_name": pull.Repository}
	f.Github.Answer(http.MethodGet, commitPath+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		pullReads.Add(1)
		core.WriteJSON(w, http.StatusOK, []any{map[string]any{
			"id": pull.PullID, "number": pull.Number, "state": "open", "title": title,
			"body": "Add support for a configurable widget.", "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", pull.Repository, pull.Number),
			"user": map[string]any{"login": "example-author"}, "updated_at": updatedAt,
			"head": map[string]any{"sha": head, "ref": "legion/work", "repo": repository},
			"base": map[string]any{"ref": "main", "repo": repository},
		}})
	})
	f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/commits", pull.Repository, pull.Number), func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, []any{map[string]any{
			"sha": head, "commit": map[string]any{"message": "Add widget support"},
		}})
	})

	answer := recorder.Call(t, http.MethodPost, "/results", TourPerson("alice"), apitest.ResultBody("k1", "pass", head, nil))
	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the before-merge result", answer, http.StatusCreated)).Result
	if result.ID == "" || apitest.CountRows(t, f.Database, `select count(*) from check_results
		where id = $1 and issue_key = $2 and check_issue_key = $3 and check_artifact_id = $4
			and check_block_id = 'k1' and verdict = 'pass' and commit_sha = $5`, result.ID, recorder.Issue.Key, f.Issue.Key, verification.ID, head) != 1 {
		t.Fatalf("the result POST on %s returned %+v, want a committed pass of %s's k1 at %s", recorder.Issue.Key, result, f.Issue.Key, head)
	}
	verified, lookedUp := verificationReads.Load(), pullReads.Load()
	t.Logf("before signed pull_request delivery: result=%s head=%s GitHub commit verification GET %s calls=%d; GitHub result read-through GET %s/pulls calls=%d",
		result.ID, head, commitPath, verified, commitPath, lookedUp)
	if verified == 0 || lookedUp != 0 {
		t.Errorf("the result must verify its commit and must not look up a pull request for a task's commit")
	}
	f.checkPullHeadApplications(t, "before the signed webhook", "", 0)
	if observed := f.readReportPullHead(t, "after the result"); observed != nil {
		t.Errorf("recording the result stored a pull head before any pull_request webhook: %+v", observed)
	}
	f.checkCommitReadMark(t, "after the result", 0)
}

// CheckTaskCheckResultDiscovery records a pass of a task issue's check before any pull_request
// event, from that issue or from a child that does not run as tasks, and requires that the result
// read no pull request from GitHub and leave no pull identity.
func CheckTaskCheckResultDiscovery(t *testing.T, childRecords bool) {
	t.Helper()
	f, _ := prepareReportObservationReplayFixture(t, apitest.SettlementPull, apitest.NewHeadCommit, false,
		map[string]any{"id": "work", "role": "implementer", "merges": true})
	recorder := f.TaskWorkflowRig
	const childRepo = "acme/gadgets"
	var childVerification, childDiscovery atomic.Int64
	if childRecords {
		created := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(f.Issue.Key), "title": "Record the parent's check from a child",
			"parent": f.Issue.Key, "force": true,
		}, "alice")
		recorder.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the child issue", created, http.StatusCreated))
		f.ServeRepositoryRead(childRepo)
		updated := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+recorder.Issue.Key,
			map[string]any{"repo": childRepo}, "alice")
		apitest.WantStatus(t, "set the child's own repository", updated, http.StatusOK)
		childCommit := fmt.Sprintf("/repos/%s/commits/%s", childRepo, f.facts.Commit)
		f.Github.Answer(http.MethodGet, childCommit, func(w http.ResponseWriter, _ *http.Request) {
			childVerification.Add(1)
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintln(w, f.facts.Commit)
		})
		f.Github.Answer(http.MethodGet, childCommit+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
			childDiscovery.Add(1)
			core.WriteJSON(w, http.StatusOK, []any{})
		})
	}
	checkTasks, err := legionkit.RunsTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil || !checkTasks {
		t.Fatalf("check issue %s runs as tasks=%t (%v), want true", f.Issue.Key, checkTasks, err)
	}
	recorderTasks, err := legionkit.RunsTaskWorkflow(t.Context(), f.Database.Pool, recorder.Issue.Key)
	if err != nil || recorderTasks == childRecords {
		t.Fatalf("recording issue %s runs as tasks=%t (%v), want %t", recorder.Issue.Key, recorderTasks, err, !childRecords)
	}
	t.Logf("before recording: check issue=%s runs as tasks=%t, recording issue=%s runs as tasks=%t",
		f.Issue.Key, checkTasks, recorder.Issue.Key, recorderTasks)
	f.recordResultOn(t, recorder)
	if childRecords {
		t.Logf("child repository %s: commit verification GETs=%d pull discovery GETs=%d",
			childRepo, childVerification.Load(), childDiscovery.Load())
		if childVerification.Load() != 0 || childDiscovery.Load() != 0 {
			t.Errorf("the result read the check's commit in the child's repository %s", childRepo)
		}
	}
	pull := f.facts.PullRequest
	identity, err := workflowstore.ReadNamedPullIdentity(t.Context(), f.Database.Pool, f.Issue.Key, pull.Repository, pull.Number)
	t.Logf("named task pull reader before any pull_request event: %s#%d repository_id=%d pull_id=%d attributed=%t",
		pull.Repository, pull.Number, identity.RepositoryID, identity.PullID, identity.Attributed)
	if err != nil || identity.RepositoryID != 0 || identity.PullID != 0 {
		t.Errorf("the named reader took an identity no pull_request event gave: %+v (%v)", identity, err)
	}
}

func (f *reportObservationReplayFixture) checkCommitReadMark(t *testing.T, stage string, want int64) {
	t.Helper()
	pull := f.facts.PullRequest
	got := apitest.CountRows(t, f.Database, `select count(*) from pull_request_commit_read_heads
		where repo = lower($1) and number = $2`, pull.Repository, pull.Number)
	t.Logf("%s %s#%d commit-read marks=%d", stage, pull.Repository, pull.Number, got)
	if got != want {
		t.Errorf("%s: %s#%d has %d commit-read marks, want %d", stage, pull.Repository, pull.Number, got, want)
	}
}

func (f *reportObservationReplayFixture) confirmAfterResult(t *testing.T, team string) string {
	t.Helper()
	settlement := TaskSettlementFixture{TaskWorkflowRig: f.TaskWorkflowRig, Team: team}
	answer, binding := settlement.LaunchAt(t, f.run, f.submitter, f.facts.Commit)
	pull := f.facts.PullRequest
	t.Logf("launch before the signed webhook for %s#%d at %s returned HTTP %d", pull.Repository, pull.Number, f.facts.Commit, answer.Code)
	if answer.Code == http.StatusServiceUnavailable {
		apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
		if count := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_launches
			where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, f.run); count != 0 {
			t.Fatalf("the pending named launch committed %d rows", count)
		}
		binding = f.Confirm(t, f.run, team, f.submitter)
		f.CheckLaunchPull(t, 0, 0)
		return binding
	}
	apitest.WantStatus(t, "confirm the named launch with result evidence alone", answer, http.StatusOK)
	var placement report.Placement
	if err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1 and binding_id = $3`, f.Issue.Key, f.run, binding).Scan(&placement); err != nil {
		t.Fatalf("read the launch confirmed with result evidence alone: %v", err)
	}
	t.Logf("stored launch before the signed webhook: run=%s binding=%s placement=%+v exact_pull_ids=%t",
		f.run, binding, placement, placement.RepositoryID == pull.RepositoryID && placement.PullID == pull.PullID)
	if placement.Repository != pull.Repository || placement.RepositoryID != pull.RepositoryID || placement.Revision != f.facts.Commit ||
		placement.PullRequest != pull.Number || placement.PullID != 0 {
		t.Errorf("stored launch placement before the webhook = %+v, want the requested pull and head with pull ID 0", placement)
	}
	return binding
}

func (f *reportObservationReplayFixture) checkPullHeadApplications(t *testing.T, stage, deliveryID string, want int64) {
	t.Helper()
	got := apitest.CountRows(t, f.Database, `select count(*) from applied_deliveries
		where effect = 'pull_request_head' and ($1 = '' or delivery_id = $1)`, deliveryID)
	t.Logf("%s pull_request_head applications=%d delivery=%q", stage, got, deliveryID)
	if got != want {
		t.Errorf("%s: got %d pull_request_head applications, want %d", stage, got, want)
	}
}

func (f *reportObservationReplayFixture) readReportPullHead(t *testing.T, stage string) *delivery.PullRequestHead {
	t.Helper()
	pull := f.facts.PullRequest
	head := delivery.PullRequestHead{Repo: pull.Repository, Number: pull.Number}
	err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
		issue_key, head_sha, attribution_source, attribution_complete, title, event_at, checked_at
		from pull_request_heads where lower(repo) = lower($1) and number = $2`, pull.Repository, pull.Number).
		Scan(&head.PullRepositoryID, &head.PullRequestID, &head.IssueKey, &head.HeadSHA, &head.AttributionSource, &head.AttributionComplete,
			&head.Title, &head.EventAt, &head.CheckedAt)
	if err == pgx.ErrNoRows {
		t.Logf("%s %s#%d has no stored head", stage, pull.Repository, pull.Number)
		return nil
	}
	if err != nil {
		t.Fatalf("%s: read %s#%d from pull_request_heads: %v", stage, pull.Repository, pull.Number, err)
	}
	issue := ""
	if head.IssueKey != nil {
		issue = *head.IssueKey
	}
	t.Logf("%s %s#%d repository_id=%d pull_id=%d head=%s issue=%q attribution_source=%q attribution_complete=%t title=%q event_at=%v checked_at=%v",
		stage, pull.Repository, pull.Number, head.PullRepositoryID, head.PullRequestID, head.HeadSHA, issue,
		head.AttributionSource, head.AttributionComplete, head.Title, head.EventAt, head.CheckedAt)
	return &head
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
	publisher, err := envoybustest.ConnectOwningStream([]string{natsURL}, envoybustest.WithName("listener-publisher"), envoybustest.WithLogger(envoybustest.Logger(t)))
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
	intakeLog := envoybustest.Logger(t)
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name), envoybustest.WithLogger(intakeLog))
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

	at := time.Now().UTC().Truncate(time.Second)
	title := f.Issue.Key + ": Add widget support"
	repository := map[string]any{"id": repositoryID, "full_name": pull.Repository, "name": name, "owner": map[string]any{"login": owner}}
	body, err := json.Marshal(map[string]any{
		"action": "opened", "number": pull.Number, "repository": repository,
		"pull_request": map[string]any{
			"id": pullID, "number": pull.Number, "state": "open", "title": title,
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
	deliveryID := uuid.NewString()
	apitest.PostSignedDelivery(t, route, secret, "pull_request", deliveryID, body, nil)
	subject := contracts.GithubResourceSubject(owner, name, "pr", fmt.Sprint(pull.Number))
	stored, err := js.GetLastMsg(stream, subject, wait)
	if err != nil {
		t.Fatalf("read the signed pull_request envelope on %s: %v", subject, err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(stored.Data, &envelope); err != nil || envelope.Source != "github" ||
		envelope.SourceEventID != deliveryID || envelope.Topic != subject {
		t.Fatalf("the envelope at sequence %d does not name signed pull_request delivery %s on %s: %v", stored.Sequence, deliveryID, subject, err)
	}
	testwait.Until(t, "the delivery intake to acknowledge the pull_request webhook", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("acknowledged through sequence %d, want %d", info.AckFloor.Stream, stored.Sequence),
			info.AckFloor.Stream >= stored.Sequence
	})

	t.Logf("signed pull_request delivery=%s acknowledged at stream sequence %d", deliveryID, stored.Sequence)
	f.checkPullHeadApplications(t, "after the signed webhook", deliveryID, 1)
	head := f.readReportPullHead(t, "after signed pull_request intake")
	if head == nil {
		t.Fatalf("the signed webhook did not store %s#%d", pull.Repository, pull.Number)
	}
	if head.PullRepositoryID != repositoryID || head.PullRequestID != pullID {
		t.Fatalf("webhook observation for %s#%d stored repository ID %d and pull request ID %d, want %d and %d",
			pull.Repository, pull.Number, head.PullRepositoryID, head.PullRequestID, repositoryID, pullID)
	}
	if head.IssueKey == nil || *head.IssueKey != f.Issue.Key || head.HeadSHA != f.facts.Commit || !head.AttributionComplete {
		t.Fatalf("webhook observation for %s#%d lacks complete attribution to %s at %s", pull.Repository, pull.Number, f.Issue.Key, f.facts.Commit)
	}
	if head.Title != title || head.EventAt == nil || !head.EventAt.Equal(at) {
		t.Errorf("stored pull head does not carry the title %q and timestamp %v from signed delivery %s", title, at, deliveryID)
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
