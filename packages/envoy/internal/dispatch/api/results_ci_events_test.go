// The results and checks routes read the CI record after a signed GitHub delivery
// reaches the listener's webhook and Dispatch applies its dedicated copy.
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

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

const (
	ciLaneFedRepo   = "acme/widgets"
	ciLaneFedNumber = 7
	ciLaneFedHead   = "c1e7c1e7c1e7c1e7c1e7c1e7c1e7c1e7c1e7c1e7"
)

const (
	ciLaneFedCheck         = "unit-tests"
	ciLaneFedRunID         = int64(900101)
	ciLaneFedSuiteID       = int64(9001)
	ciLaneFedWorkflowRunID = int64(9002)
	ciLaneFedTitle         = "2 tests failed"
	ciLaneFedCompletedAt   = "2026-12-18T10:00:00Z"
	ciLaneFedRunURL        = "https://github.com/acme/widgets/runs/900101"
)

const (
	ciLaneFedActionsApp     = int64(15368)
	ciLaneFedActionsAppSlug = "github-actions"
)

const ciLaneFedContext = "preview/deploy"

const ciLaneFedSecret = "ci-lane-fed-webhook-secret"

const ciLaneFedListenerApp = "901"

type ciLaneFedRig struct {
	t         *testing.T
	pool      *store.Pool
	publisher *bus.Client
	route     http.Handler
}

func newCILaneFedRig(t *testing.T, pool *store.Pool) *ciLaneFedRig {
	t.Helper()
	cieventstest.ActivateLongAgo(t, pool)
	_, uri := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	if err := bustest.ProvisionCIEvidence(publisher.JS(), 1); err != nil {
		t.Fatal(err)
	}
	copyInfo, err := publisher.JS().StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartDedicatedCIIntake(ctx, func(name string) (*bus.Client, error) {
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
		_, err := publisher.JS().ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		return fmt.Sprint(err), err == nil
	})
	route := webhook.GitHubHandler(ciLaneFedSecret, "@legion", "", publisher, ciLaneFedNoListenerRecord{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithCICopies(true, func() int64 { return bus.StreamEpoch(copyInfo.Created) }, func(context.Context) {}),
		webhook.WithStatusApp(ciLaneFedListenerApp))
	return &ciLaneFedRig{t: t, pool: pool, publisher: publisher, route: route}
}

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

func (r *ciLaneFedRig) settle(what string) {
	r.t.Helper()
	testwait.Until(r.t, "the CI intake to apply "+what, func() (string, bool) {
		info, err := r.publisher.JS().ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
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

func (r *ciLaneFedRig) read() cievents.Head {
	r.t.Helper()
	head, err := cievents.StoreReader{Queryer: r.pool}.Read(r.t.Context(), ciLaneFedRepo, ciLaneFedHead)
	if err != nil {
		r.t.Fatalf("read Dispatch's CI record of %s at %s: %v", ciLaneFedRepo, ciLaneFedHead, err)
	}
	return head
}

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

func ciLaneFedRepository() map[string]any {
	return map[string]any{"id": 4207, "name": "widgets", "full_name": ciLaneFedRepo, "owner": map[string]any{"login": "acme"}, "default_branch": "main"}
}

func ciLaneFedPullRequest() map[string]any {
	return map[string]any{"number": ciLaneFedNumber, "head": map[string]any{"sha": ciLaneFedHead, "ref": "feature"}, "base": map[string]any{"ref": "main"}}
}

func ciLaneFedActionsAppObject() map[string]any {
	return map[string]any{"id": ciLaneFedActionsApp, "slug": ciLaneFedActionsAppSlug}
}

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

const ciLaneFedSuiteCreatedAt = "2026-12-18T09:55:00Z"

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

type ciLaneFedStatusStep struct {
	name      string
	id        int64
	state     string
	createdAt time.Time
}

func ciLaneFedStatusSteps() []ciLaneFedStatusStep {
	at := func(minute int) time.Time { return time.Date(2026, time.December, 18, 10, minute, 0, 0, time.UTC) }
	return []ciLaneFedStatusStep{
		{name: "the first status", id: 7001, state: "pending", createdAt: at(2)},
		{name: "the second status", id: 7002, state: "success", createdAt: at(3)},
		{name: "the third status", id: 7003, state: "failure", createdAt: at(4)},
	}
}

func ciLaneFedStatus(step ciLaneFedStatusStep) map[string]any {
	at := step.createdAt.Format(time.RFC3339)
	return map[string]any{
		"id": step.id, "sha": ciLaneFedHead, "name": ciLaneFedRepo, "context": ciLaneFedContext, "state": step.state,
		"target_url": fmt.Sprintf("https://preview.example/acme/widgets/%d", step.id), "description": "The preview is " + step.state,
		"created_at": at, "updated_at": at, "branches": []any{}, "repository": ciLaneFedRepository(),
	}
}

func ciLaneFedNamed(problems []string, name string) bool {
	return slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, name+":") })
}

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
			{"ci job URL", ci.URL, ciLaneFedRunURL},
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
