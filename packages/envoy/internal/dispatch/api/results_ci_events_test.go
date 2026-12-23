// results_ci_events_test.go holds both results routes (GET /api/v1/issues/{key}/results and GET
// /api/v2/issues/{key}/checks) to CI that reached Dispatch as production's does: GitHub's signed
// deliveries reach the listener's GitHub route (webhook.GitHubHandler), which publishes the copy of
// each on the notification stream, and Dispatch's CI intake (delivery.StartCIIntake) applies each
// copy into the CI record the routes read. Nothing here writes the record's tables itself.
package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// The test's open pull request #7 of acme/widgets and its head H.
const (
	ciLaneFedRepo   = "acme/widgets"
	ciLaneFedNumber = 7
	ciLaneFedHead   = "c1e7c1e7c1e7c1e7c1e7c1e7c1e7c1e7c1e7c1e7"
)

// The failed check run the lane delivers at the head: its name, which is c1's ci_check; its id; its
// GitHub Actions suite and that suite's workflow run; its output's title; when it completed; and its
// URL.
const (
	ciLaneFedCheck         = "unit-tests"
	ciLaneFedRunID         = int64(900101)
	ciLaneFedSuiteID       = int64(9001)
	ciLaneFedWorkflowRunID = int64(9002)
	ciLaneFedTitle         = "2 tests failed"
	ciLaneFedCompletedAt   = "2026-12-18T10:00:00Z"
	ciLaneFedRunURL        = "https://github.com/acme/widgets/runs/900101"
)

// GitHub Actions' App: its id and its slug, the actor a result derived from its run names.
const (
	ciLaneFedActionsApp     = int64(15368)
	ciLaneFedActionsAppSlug = "github-actions"
)

// ciLaneFedContext is the status context the lane delivers three statuses of at the head.
const ciLaneFedContext = "preview/deploy"

// ciLaneFedSecret is the webhook secret the listener's GitHub route checks each delivery's signature
// with.
const ciLaneFedSecret = "ci-lane-fed-webhook-secret"

// ciLaneFedListenerApp is the id of the listener's own App, the one App whose webhook may deliver a
// status the route copies onto the lane (webhook.WithStatusApp). Every delivery here comes through
// that App's webhook.
const ciLaneFedListenerApp = "901"

// ciLaneFedRig is the CI lane of one test: a NATS server of its own, whose notification stream the
// listener's publisher owns, as a shared listener's does; the listener's GitHub route with the copies
// of CI deliveries on (webhook.WithCICopies), publishing through that publisher; and Dispatch's CI
// intake, which delivers from its durable dispatch-ci into the CI record in the test server's
// database. A delivery the rig sends reaches the record only as production's does: signed, through
// the route, the stream and the intake. The route has no CI-lane stream of its own
// (webhook.WithCILane): Dispatch's intake reads the copies on the notification stream, not that
// stream.
type ciLaneFedRig struct {
	t         *testing.T
	pool      *store.Pool
	publisher *bus.Client
	route     http.Handler
}

// newCILaneFedRig starts the lane of the server whose database pool is pool, recorded active since
// long before any delivery (cieventstest.ActivateLongAgo): the NATS server and the listener's
// publisher, then the CI intake on a reservation of pool's lease pool, which it waits for until the
// intake has made its durable, so the stream keeps every copy published after for it.
func newCILaneFedRig(t *testing.T, pool *store.Pool) *ciLaneFedRig {
	t.Helper()
	cieventstest.ActivateLongAgo(t, pool)
	_, uri := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartCIIntake(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{uri}, bus.WithName(name))
	}, pool, storetest.RawLeases(t, pool), nil, delivery.CIWindow{})
	if err != nil {
		cancel()
		t.Fatalf("start the CI intake: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
	testwait.Until(t, "the CI intake to make its durable "+bus.DispatchCIDurable, func() (string, bool) {
		_, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		return fmt.Sprint(err), err == nil
	})
	route := webhook.GitHubHandler(ciLaneFedSecret, "@legion", "", publisher, ciLaneFedNoListenerRecord{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithCICopies(true), webhook.WithStatusApp(ciLaneFedListenerApp))
	return &ciLaneFedRig{t: t, pool: pool, publisher: publisher, route: route}
}

// deliver sends body to the listener's route as GitHub sends a delivery of event through the
// listener App's webhook: under a delivery GUID of its own, signed with the route's secret, with
// hook target headers that name that App. A delivery the route does not answer 200 fails the test.
func (r *ciLaneFedRig) deliver(event string, body map[string]any) {
	r.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		r.t.Fatalf("encode the %s delivery: %v", event, err)
	}
	postSignedDelivery(r.t, r.route, ciLaneFedSecret, event, uuid.NewString(), raw, map[string]string{
		"X-GitHub-Hook-Installation-Target-Type": "integration",
		"X-GitHub-Hook-Installation-Target-ID":   ciLaneFedListenerApp,
	})
}

// postSignedDelivery posts body to route, the listener's GitHub route, as GitHub posts a delivery
// of event under the delivery GUID id, signed with secret (X-Hub-Signature-256), with each of
// headers set too. A delivery the route does not answer 200 fails t.
func postSignedDelivery(t *testing.T, route http.Handler, secret, event, id string, body []byte, headers map[string]string) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook/github", bytes.NewReader(body))
	request.Header.Set("X-GitHub-Delivery", id)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	route.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("the listener's route answered the %s delivery %s %d: %s", event, id, response.Code, response.Body.String())
	}
}

// settle waits until the intake has applied and acknowledged every copy the route published: its
// durable holds no copy it has not delivered and none it has not acknowledged, and the intake
// acknowledges a copy only once the batch that applied it has committed. A copy the intake parked
// instead of applying fails the test, with its kind and its reason.
func (r *ciLaneFedRig) settle(what string) {
	r.t.Helper()
	testwait.Until(r.t, "the CI intake to apply "+what, func() (string, bool) {
		info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d copies not delivered, %d not acknowledged", info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0
	})
	var parked int
	var kinds string
	if err := r.pool.QueryRow(r.t.Context(),
		`select count(*), coalesce(string_agg(kind || ' ' || reason, ', '), '') from ci_event_parked`).Scan(&parked, &kinds); err != nil {
		r.t.Fatalf("read the copies the CI intake parked: %v", err)
	}
	if parked != 0 {
		r.t.Fatalf("the CI intake parked %d copies of %s (%s), want each applied", parked, what, kinds)
	}
}

// read is Dispatch's CI record of the head as its readers read it (cievents.StoreReader).
func (r *ciLaneFedRig) read() cievents.Head {
	r.t.Helper()
	head, err := cievents.StoreReader{Queryer: r.pool}.Read(r.t.Context(), ciLaneFedRepo, ciLaneFedHead)
	if err != nil {
		r.t.Fatalf("read Dispatch's CI record of %s at %s: %v", ciLaneFedRepo, ciLaneFedHead, err)
	}
	return head
}

// ciLaneFedNoListenerRecord is the listener's own CI record (webhook.CIRecorder; in a deployment the
// listener's cistore), which records nothing here. The results routes read Dispatch's record alone,
// and a listener record that stays empty cannot be where one of their answers came from.
type ciLaneFedNoListenerRecord struct{}

func (ciLaneFedNoListenerRecord) Record(context.Context, contracts.CIObservation) error { return nil }

func (ciLaneFedNoListenerRecord) RecordSuite(context.Context, contracts.CIObservation) error {
	return nil
}

func (ciLaneFedNoListenerRecord) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) error {
	return nil
}

func (ciLaneFedNoListenerRecord) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	return nil, nil
}

func (ciLaneFedNoListenerRecord) RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error) {
	return nil, nil
}

func (ciLaneFedNoListenerRecord) RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error) {
	return 0, nil
}

// ciLaneFedRepository is the repository member of each delivery: acme/widgets as GitHub names it.
func ciLaneFedRepository() map[string]any {
	return map[string]any{"id": 4207, "name": "widgets", "full_name": ciLaneFedRepo, "owner": map[string]any{"login": "acme"}, "default_branch": "main"}
}

// ciLaneFedPullRequest is the pull request member a CI delivery of the head lists: #7, whose head is
// the head.
func ciLaneFedPullRequest() map[string]any {
	return map[string]any{"number": ciLaneFedNumber, "head": map[string]any{"sha": ciLaneFedHead, "ref": "feature"}, "base": map[string]any{"ref": "main"}}
}

// ciLaneFedActionsAppObject is the app member of a run or a suite of GitHub Actions.
func ciLaneFedActionsAppObject() map[string]any {
	return map[string]any{"id": ciLaneFedActionsApp, "slug": ciLaneFedActionsAppSlug}
}

// ciLaneFedFailedRun is the check_run delivery of the failed run: completed with the conclusion
// failure, named ciLaneFedCheck, of GitHub Actions, in suite ciLaneFedSuiteID at the head, created
// when its workflow run started (ciLaneFedSuiteCreatedAt), its output titled ciLaneFedTitle with no
// summary, completed at ciLaneFedCompletedAt.
func ciLaneFedFailedRun() map[string]any {
	return map[string]any{
		"action": "completed", "repository": ciLaneFedRepository(),
		"check_run": map[string]any{
			"id": ciLaneFedRunID, "name": ciLaneFedCheck, "head_sha": ciLaneFedHead, "status": "completed", "conclusion": "failure",
			"started_at": "2026-12-18T09:58:00Z", "completed_at": ciLaneFedCompletedAt, "html_url": ciLaneFedRunURL,
			"app": ciLaneFedActionsAppObject(), "output": map[string]any{"title": ciLaneFedTitle, "summary": nil},
			"check_suite": map[string]any{"id": ciLaneFedSuiteID, "head_branch": "feature", "head_sha": ciLaneFedHead, "created_at": ciLaneFedSuiteCreatedAt}, "pull_requests": []any{ciLaneFedPullRequest()},
		},
	}
}

// ciLaneFedSuiteCreatedAt is when GitHub created the failed run's suite: when its workflow run
// started (ciLaneFedWorkflowRun).
const ciLaneFedSuiteCreatedAt = "2026-12-18T09:55:00Z"

// ciLaneFedSuite is the check_suite delivery of the failed run's suite: completed, of GitHub Actions,
// at the head, created at ciLaneFedSuiteCreatedAt, counting one run in its newest attempt.
func ciLaneFedSuite() map[string]any {
	return map[string]any{
		"action": "completed", "repository": ciLaneFedRepository(),
		"check_suite": map[string]any{
			"id": ciLaneFedSuiteID, "head_sha": ciLaneFedHead, "head_branch": "feature", "status": "completed", "conclusion": "failure",
			"latest_check_runs_count": 1, "app": ciLaneFedActionsAppObject(), "created_at": ciLaneFedSuiteCreatedAt, "updated_at": "2026-12-18T10:01:30Z",
			"pull_requests": []any{ciLaneFedPullRequest()},
		},
	}
}

// ciLaneFedWorkflowRun is the workflow_run delivery of the suite's workflow run: attempt 1 of a
// pull_request run of .github/workflows/ci.yaml whose check suite is ciLaneFedSuiteID, completed.
func ciLaneFedWorkflowRun() map[string]any {
	return map[string]any{
		"action": "completed", "repository": ciLaneFedRepository(),
		"workflow_run": map[string]any{
			"id": ciLaneFedWorkflowRunID, "name": "CI", "run_attempt": 1, "check_suite_id": ciLaneFedSuiteID, "head_sha": ciLaneFedHead,
			"head_branch": "feature", "path": ".github/workflows/ci.yaml", "event": "pull_request", "status": "completed", "conclusion": "failure",
			"run_started_at": ciLaneFedSuiteCreatedAt, "updated_at": "2026-12-18T10:01:00Z", "html_url": "https://github.com/acme/widgets/actions/runs/9002",
			"pull_requests": []any{ciLaneFedPullRequest()},
		},
	}
}

// ciLaneFedStatusStep is one status of ciLaneFedContext the lane delivers at the head: name says
// which of the three it is, then its GitHub id, its state and its created_at.
type ciLaneFedStatusStep struct {
	name      string
	id        int64
	state     string
	createdAt time.Time
}

// ciLaneFedStatusSteps are the three statuses, each newer than the one before by created_at and by
// GitHub's id, so each replaces the one before in the context's row.
func ciLaneFedStatusSteps() []ciLaneFedStatusStep {
	at := func(minute int) time.Time { return time.Date(2026, time.December, 18, 10, minute, 0, 0, time.UTC) }
	return []ciLaneFedStatusStep{
		{name: "the first status", id: 7001, state: "pending", createdAt: at(2)},
		{name: "the second status", id: 7002, state: "success", createdAt: at(3)},
		{name: "the third status", id: 7003, state: "failure", createdAt: at(4)},
	}
}

// ciLaneFedStatus is the status delivery of step: its id, state and created_at, of ciLaneFedContext
// at the head.
func ciLaneFedStatus(step ciLaneFedStatusStep) map[string]any {
	at := step.createdAt.Format(time.RFC3339)
	return map[string]any{
		"id": step.id, "sha": ciLaneFedHead, "name": ciLaneFedRepo, "context": ciLaneFedContext, "state": step.state,
		"target_url": fmt.Sprintf("https://preview.example/acme/widgets/%d", step.id), "description": "The preview is " + step.state,
		"created_at": at, "updated_at": at, "branches": []any{}, "repository": ciLaneFedRepository(),
	}
}

// ciLaneFedNamed reports whether one of problems is named name: each problem begins with its name and
// a colon.
func ciLaneFedNamed(problems []string, name string) bool {
	return slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, name+":") })
}

// ciLaneFedFailureProblems is every way check, c1 as route answers it, differs from c1 failed from
// the failed run, each named by what differs: its ci member (ci state, ci case, ci run, ci result,
// ci commit, ci repo, ci line, ci detail), its one derived result (derived result) and that result's
// fields (result id, result verdict, result role, result run, result commit, observed, actor,
// created_at, commit stands), and its pass that stands (pass stands). None means c1 read failed.
func ciLaneFedFailureProblems(route string, check displaymodel.CheckBlock) []string {
	var problems []string
	add := func(name, format string, args ...any) {
		problems = append(problems, name+": "+route+": "+fmt.Sprintf(format, args...))
	}
	if ci := check.CI; ci == nil {
		add("ci state", "c1 carries no ci member, want the state %s", model.CIStateFail)
	} else {
		for _, field := range []struct{ name, got, want string }{
			{"ci state", ci.State, model.CIStateFail},
			{"ci case", ci.Case, "failure"},
			{"ci run", ci.Run, ciLaneFedCheck},
			{"ci result", ci.Result, fmt.Sprintf("ci-run:%d", ciLaneFedRunID)},
			{"ci commit", ci.Commit, ciLaneFedHead},
			{"ci repo", ci.Repo, ciLaneFedRepo},
			{"ci line", ci.Line, ciVerdictLineOf("c1", ciLaneFedCheck, model.CIStateFail, ciLaneFedHead)},
		} {
			if field.got != field.want {
				add(field.name, "c1's ci member holds %q, want %q", field.got, field.want)
			}
		}
		if !strings.Contains(ci.Detail, "concluded failure") || !strings.Contains(ci.Detail, ciLaneFedHead) {
			add("ci detail", "c1's ci detail %q does not say the run concluded failure at %s", ci.Detail, ciLaneFedHead)
		}
	}
	if len(check.Results) != 1 {
		add("derived result", "c1 holds %d results (%+v), want the one derived from run %d", len(check.Results), check.Results, ciLaneFedRunID)
	} else {
		result := check.Results[0]
		completed, err := time.Parse(time.RFC3339, ciLaneFedCompletedAt)
		if err != nil {
			add("created_at", "parse the run's completion %q: %v", ciLaneFedCompletedAt, err)
		}
		for _, field := range []struct{ name, got, want string }{
			{"result id", result.ID, fmt.Sprintf("ci-run:%d", ciLaneFedRunID)},
			{"result verdict", result.Verdict, model.CIStateFail},
			{"result role", result.Role, "ci"},
			{"result run", result.Run, ciLaneFedCheck},
			{"result commit", result.CommitSHA, ciLaneFedHead},
			{"observed", result.Observed, "conclusion: failure\n" + ciLaneFedTitle + "\n" + ciLaneFedRunURL},
			{"actor", result.Actor.Kind + " " + result.Actor.ID, "github_app " + ciLaneFedActionsAppSlug},
		} {
			if field.got != field.want {
				add(field.name, "c1's derived result holds %q, want %q", field.got, field.want)
			}
		}
		if !result.CreatedAt.Equal(completed) {
			add("created_at", "c1's derived result was made at %s, want %s, when the run completed", result.CreatedAt.Format(time.RFC3339), ciLaneFedCompletedAt)
		}
		if result.CommitStands == nil || result.CommitStands.Answer != model.CommitAtBasis || result.CheckWordsMoved == nil || *result.CheckWordsMoved {
			add("commit stands", "c1's derived result stands %+v with the check's words moved %v, want at the head it was read at, the words unmoved",
				result.CommitStands, result.CheckWordsMoved)
		}
	}
	if check.PassStands.Answer != model.PassStandsNo {
		add("pass stands", "c1's pass_stands is %+v, want %s: a failed run leaves no pass standing", check.PassStands, model.PassStandsNo)
	}
	return problems
}

// ciLaneFedStatusProblems is every way head, Dispatch's CI record of the head, differs from what it
// must hold of ciLaneFedContext once step has landed, each named by what differs, judged by the
// context's row (Head.Statuses) alone: no status (the record holds no status of the context) and
// not in its place (the row holds another status than step's, by GitHub id, state or created_at).
// None means the record holds step's status alone.
func ciLaneFedStatusProblems(head cievents.Head, step ciLaneFedStatusStep) []string {
	var held []cievidence.Status
	for _, status := range head.Statuses {
		if status.Context == ciLaneFedContext {
			held = append(held, status)
		}
	}
	switch {
	case len(held) == 0:
		return []string{fmt.Sprintf("no status: Dispatch's record holds no status of %s at %s, want status %d, %s",
			ciLaneFedContext, ciLaneFedHead, step.id, step.name)}
	case len(held) > 1:
		return []string{fmt.Sprintf("not in its place: Dispatch's record holds %d statuses of %s at %s (%+v), want status %d alone, %s",
			len(held), ciLaneFedContext, ciLaneFedHead, held, step.id, step.name)}
	}
	status := held[0]
	if status.ID != step.id || string(status.State) != step.state || !status.CreatedAt.Equal(step.createdAt) {
		return []string{fmt.Sprintf("not in its place: the context holds status %d, %s at %s, want status %d, %s at %s, %s",
			status.ID, status.State, status.CreatedAt.Format(time.RFC3339), step.id, step.state, step.createdAt.Format(time.RFC3339), step.name)}
	}
	return nil
}

// ciReadProblems is every CI read counter, the GitHub a results server reads, took, each named by
// its kind (ciReadKinds); or, for a counter that took no request at all, the one problem UNKNOWN,
// since a count of zero would then claim what the counter never saw. None means the counter saw the
// server's requests and none of them read CI.
func ciReadProblems(counter *githubtest.Counter) []string {
	summary := counter.Summary()
	if summary == "UNKNOWN" {
		return []string{"UNKNOWN: GitHub took no request at all, so its count cannot say that no request read CI"}
	}
	var problems []string
	for _, kind := range ciReadKinds {
		if asked := counter.Count(kind); asked != 0 {
			problems = append(problems, fmt.Sprintf("%s: GitHub took %d requests of kind %s (%s), want none", kind, asked, kind, summary))
		}
	}
	return problems
}

// TestAFailedCheckRunFromTheCILaneReadsFailedInBothResultsRoutesWithNoCIRead: CI reaches the
// results routes through the CI lane alone. An issue holds c1 (ci_check unit-tests) on open pull
// request #7 of acme/widgets at head H. The lane takes one whole head, each part a signed delivery to
// the listener's GitHub route: a check_run completed failure, named unit-tests, of App 15368
// (github-actions), in suite 9001 at H, titled "2 tests failed", completed at 2026-12-18T10:00:00Z;
// the check_suite 9001, completed, of App 15368, at H, counting one run; and the workflow_run of
// check suite 9001 at H, a pull_request run, attempt 1, completed. The route publishes the copy of
// each on the notification stream, and Dispatch's CI intake applies the copies into the record in
// the server's database. In GET /api/v1/issues/{key}/results and GET /api/v2/issues/{key}/checks
// alike, c1 then reads failed from that run: its ci member names the run, the case failure and the
// derived result, whose observed text is "conclusion: failure\n2 tests failed\n<the run's
// html_url>", whose actor is {github_app, github-actions} and whose created_at is
// 2026-12-18T10:00:00Z. The GitHub the server reads took no request of kind check_runs,
// check_suites or statuses, nor of any other kind that reads CI (ciReadKinds), and its Summary is
// not UNKNOWN: it took the server's other requests (probeGitHubOf).
//
// The lane also takes three statuses of one context at H, each newer than the one before by
// created_at and by GitHub's id. Once each lands, the context's row in Dispatch's record holds that
// status alone, by its GitHub id, state and created_at.
//
// Negative controls, each of which fails the test unless its check names the fault: an empty record
// (both routes read before the lane delivers anything; the record of H before any status; a record
// with no row); the record after the second status, read as the third status's (not in its place);
// a GitHub that took no request (UNKNOWN); and a check_runs, a check_suites and a statuses read sent
// to the server's GitHub. Mutant: a results read that asks GitHub for the head's CI (a GitHub
// fallback; a CI read; fails).
func TestAFailedCheckRunFromTheCILaneReadsFailedInBothResultsRoutesWithNoCIRead(t *testing.T) {
	t.Parallel()
	options, github := resultsGitHubCountedOptions(t, map[string]bool{ciLaneFedRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, ciLaneFedRepo)
	lane := newCILaneFedRig(t, database.Pool)
	issue := issueInRepository(t, handler, "RESLN", ciLaneFedRepo, "A failed check run from the CI lane")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+ciLaneFedCheck+`"`))
	writeHead(t, database, ciLaneFedRepo, ciLaneFedNumber, ciLaneFedHead, "open", issue.Key)

	// Negative control, an empty record: before the lane delivers anything, the record holds no row of
	// H, and the check of c1's answer names its state and its missing result in both routes.
	if empty := lane.read(); empty.Known {
		t.Fatalf("Dispatch's CI record holds a row of %s (%+v) before the lane delivered anything, so the control reads no empty record", ciLaneFedHead, empty)
	}
	for _, route := range ciReadsRoutes {
		problems := ciLaneFedFailureProblems(route.name, route.checks(t, handler, issue.Key)["c1"])
		for _, name := range []string{"ci state", "derived result"} {
			if !ciLaneFedNamed(problems, name) {
				t.Errorf("negative control, an empty record: the check of c1 in %s names no %q problem (%q), so it cannot tell a failed run from no record",
					route.name, name, problems)
			}
		}
	}

	lane.deliver("check_run", ciLaneFedFailedRun())
	lane.deliver("check_suite", ciLaneFedSuite())
	lane.deliver("workflow_run", ciLaneFedWorkflowRun())
	lane.settle("the failed run's head")
	whole := lane.read()
	if runs := len(whole.Runs); !whole.Known || !whole.Whole() || runs != 1 || whole.Runs[0].ID != ciLaneFedRunID {
		t.Fatalf("after the lane delivered the head whole, Dispatch's record of %s is known %t with %d runs (%+v) and the gaps %+v, want run %d alone and no gap",
			ciLaneFedHead, whole.Known, runs, whole.Runs, whole.Missing, ciLaneFedRunID)
	}

	steps := ciLaneFedStatusSteps()
	observed := make([]cievents.Head, len(steps))
	for index, step := range steps {
		lane.deliver("status", ciLaneFedStatus(step))
		lane.settle(step.name)
		observed[index] = lane.read()
		for _, problem := range ciLaneFedStatusProblems(observed[index], step) {
			t.Errorf("after %s: %s", step.name, problem)
		}
	}
	for _, control := range []struct {
		name string
		head cievents.Head
		step ciLaneFedStatusStep
		want string
	}{
		{"an empty record, one with no row", cievents.Head{}, steps[0], "no status"},
		{"an empty record, the record of the head before any status", whole, steps[0], "no status"},
		{"the record after the second status, read as the third status's", observed[1], steps[2], "not in its place"},
	} {
		if problems := ciLaneFedStatusProblems(control.head, control.step); !ciLaneFedNamed(problems, control.want) {
			t.Errorf("negative control, %s: the check of the status's row names no %q problem (%q), so it cannot see that fault",
				control.name, control.want, problems)
		}
	}

	for _, route := range ciReadsRoutes {
		for _, problem := range ciLaneFedFailureProblems(route.name, route.checks(t, handler, issue.Key)["c1"]) {
			t.Error(problem)
		}
	}
	for _, problem := range ciReadProblems(github) {
		t.Errorf("the results reads and the lane: %s", problem)
	}

	// Negative controls of the count: a GitHub that took no request answers UNKNOWN, and a
	// check_runs, a check_suites and a statuses read, sent to the server's own GitHub after the reads
	// above, are each named.
	if problems := ciReadProblems(githubtest.NewCounter(t, githubtest.Spec{Handle: http.NotFound})); !ciLaneFedNamed(problems, "UNKNOWN") {
		t.Errorf("negative control, a GitHub that took no request: the count names no UNKNOWN problem (%q), so an empty count would read as no CI read", problems)
	}
	client := github.HTTPClient(func(context.Context) string { return "negative-control" })
	reads := map[githubtest.Kind]string{
		githubtest.CheckRuns:   "/repos/" + ciLaneFedRepo + "/commits/" + ciLaneFedHead + "/check-runs",
		githubtest.CheckSuites: "/repos/" + ciLaneFedRepo + "/commits/" + ciLaneFedHead + "/check-suites",
		githubtest.Statuses:    "/repos/" + ciLaneFedRepo + "/commits/" + ciLaneFedHead + "/status",
	}
	for kind, path := range reads {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, github.URL()+path, nil)
		if err != nil {
			t.Fatalf("make the %s read of the control: %v", kind, err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("send the %s read of the control: %v", kind, err)
		}
		_ = response.Body.Close()
	}
	problems := ciReadProblems(github)
	for kind := range reads {
		if !ciLaneFedNamed(problems, string(kind)) {
			t.Errorf("negative control, a %s read of GitHub: the count names no %q problem (%q), so it cannot see that read", kind, kind, problems)
		}
	}
}
