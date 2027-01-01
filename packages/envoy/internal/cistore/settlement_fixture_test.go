//go:build testhooks

package cistore_test

import (
	"context"
	"encoding/json"
	"fmt"
	natsgo "github.com/nats-io/nats.go"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

type fixtureName string

func (n *fixtureName) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err == nil {
		*n = fixtureName(name)
		return nil
	}
	var built struct {
		Repeat string `json:"repeat"`
		Times  int    `json:"times"`
		Then   string `json:"then"`
	}
	if err := json.Unmarshal(data, &built); err != nil {
		return err
	}
	*n = fixtureName(strings.Repeat(built.Repeat, built.Times) + built.Then)
	return nil
}

type fixtureStatus struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

type fixtureCommitStatus struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	CreatedAt   string `json:"created_at"`
	TargetURL   string `json:"target_url"`
	Description string `json:"description"`
}

type fixtureRun struct {
	Name       fixtureName `json:"name"`
	ID         uint64      `json:"id"`
	Conclusion string      `json:"conclusion"`
	AppID      uint64      `json:"app_id"`
}

type fixtureConcludedRun struct {
	Name       fixtureName `json:"name"`
	ID         uint64      `json:"id"`
	Conclusion string      `json:"conclusion"`
	Group      string      `json:"group"`
}

type fixtureRepository struct {
	ID     uint64 `json:"id"`
	NodeID string `json:"node_id"`
}

type settlementFixture struct {
	VerdictAppID string                       `json:"verdictAppId"`
	Repository   *fixtureRepository           `json:"repository"`
	CheckRuns    []map[string]json.RawMessage `json:"checkRuns"`
	Statuses     []fixtureCommitStatus        `json:"statuses"`
	Settlement   struct {
		RepositoryID     string                `json:"repository_id"`
		RepositoryNodeID string                `json:"repository_node_id"`
		CheckRuns        []fixtureRun          `json:"check_runs"`
		CheckRunsByApp   []fixtureRun          `json:"check_runs_by_app"`
		Failed           []fixtureName         `json:"failed"`
		Cancelled        []fixtureName         `json:"cancelled"`
		Skipped          []fixtureName         `json:"skipped"`
		Passed           *[]fixtureName        `json:"passed"`
		Statuses         []fixtureStatus       `json:"statuses"`
		ConcludedRuns    []fixtureConcludedRun `json:"concluded_runs"`
	} `json:"settlement"`
}

func readSettlementFixture(t *testing.T, file string) settlementFixture {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", file))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", file, err)
	}
	var fixture settlementFixture
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the fixture %s: %v", file, err)
	}
	return fixture
}

type fixtureHead struct {
	owner, repo, number, sha string
}

func TestTheListenerSettlesCheckRunsAsTheSharedFixtureSays(t *testing.T) {
	t.Parallel()
	fixture := readSettlementFixture(t, "listener-rules.json")
	if len(fixture.Settlement.Statuses) == 0 {
		t.Fatal("the shared fixture's settlement names no status")
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "42", sha: "abcdef1234567890abcdef1234567890abcdef12"},
		[]string{"pending"})
}

func TestTheListenerSettlesAFailedRunUnderASkippedRunAsItsFixtureSays(t *testing.T) {
	t.Parallel()
	fixture := readSettlementFixture(t, "failed-run-under-skipped-run.json")
	if len(fixture.Settlement.ConcludedRuns) == 0 {
		t.Fatal("the fixture's settlement names no concluded run")
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "43", sha: "1234567890abcdef1234567890abcdef12345678"}, nil)
}

func TestTheListenerSettlesRunsOfTwoAppsAsItsFixtureSays(t *testing.T) {
	t.Parallel()
	fixture := readSettlementFixture(t, "runs-of-two-apps.json")
	if len(fixture.Settlement.CheckRunsByApp) <= len(fixture.Settlement.CheckRuns) {
		t.Fatalf("the fixture's settlement names %d runs by App and %d check runs; want a name run by two Apps",
			len(fixture.Settlement.CheckRunsByApp), len(fixture.Settlement.CheckRuns))
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "44", sha: "fedcba0987654321fedcba0987654321fedcba09"}, nil)
}

func TestTheListenerSettlesWithTheRepositoryIDsOfItsDeliveriesAsItsFixtureSays(t *testing.T) {
	t.Parallel()
	fixture := readSettlementFixture(t, "repository-ids.json")
	if fixture.Repository == nil || fixture.Settlement.RepositoryID == "" || fixture.Settlement.RepositoryNodeID == "" {
		t.Fatalf("the fixture's deliveries carry the repository %+v and its settlement names the ids %q and %q; want both",
			fixture.Repository, fixture.Settlement.RepositoryID, fixture.Settlement.RepositoryNodeID)
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "45", sha: "0123456789abcdef0123456789abcdef01234567"}, nil)
}

func settlesAsTheFixtureSays(t *testing.T, fixture settlementFixture, head fixtureHead, wantUnrecorded []string) {
	t.Helper()
	names := func(list []fixtureName) []string {
		out := []string{}
		for _, name := range list {
			out = append(out, string(name))
		}
		return out
	}
	wantRuns := fixture.Settlement.CheckRuns
	wantFailed, wantCancelled := names(fixture.Settlement.Failed), names(fixture.Settlement.Cancelled)
	wantSkipped := names(fixture.Settlement.Skipped)
	var wantPassed []string
	if fixture.Settlement.Passed != nil {
		wantPassed = names(*fixture.Settlement.Passed)
	}
	wantStatuses := fixture.Settlement.Statuses
	if slices.ContainsFunc(wantStatuses, func(status fixtureStatus) bool { return status.CreatedAt == "" }) {
		t.Fatalf("the fixture's settlement names a status with no created_at: %+v", wantStatuses)
	}

	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	c := newLoopClock()
	store := openListener(t, client.Conn, append(c.options(), cistore.WithVerdictApp(fixture.VerdictAppID))...)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("reconcile"), cistore.NewVerifyWatch(logging.New("reconcile")), cistore.WithWriterClock(c.fake))
	if err != nil {
		t.Fatalf("open the reconcile's writer: %v", err)
	}
	const secret = "s"
	handler := webhook.GitHubHandler(secret, "@legion", fixture.VerdictAppID, client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("fixture"))
	sub, err := client.Conn.SubscribeSync(contracts.GithubSubject(head.owner, head.repo, "pr."+head.number+".checks"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Unsubscribe()
	postEvent := func(event, body, delivery string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sign(secret, []byte(body)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("handler status = %d, body=%s", rr.Code, rr.Body.String())
		}
	}
	repository := fmt.Sprintf(`{"name": %q, "owner": {"login": %q}}`, head.repo, head.owner)
	if ids := fixture.Repository; ids != nil {
		repository = fmt.Sprintf(`{"id": %d, "node_id": %q, "name": %q, "owner": {"login": %q}}`, ids.ID, ids.NodeID, head.repo, head.owner)
	}
	postEvent("pull_request", fmt.Sprintf(`{
		"action": "opened", "number": %s,
		"pull_request": {"head": {"sha": %q}, "updated_at": "2026-10-28T08:00:00Z"},
		"repository": %s
	}`, head.number, head.sha, repository), "d0")
	ciHead := contracts.CIHead{Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha}
	var unrecorded []string
	for _, status := range fixture.Statuses {
		observation, ok := contracts.NormalizeStatusObservation(contracts.StatusObservation{
			Owner: head.owner, Repo: head.repo, Number: head.number, SHA: head.sha,
			Context: status.Context, State: status.State, CreatedAt: status.CreatedAt,
			URL: status.TargetURL, Description: status.Description,
		})
		if !ok {
			unrecorded = append(unrecorded, status.State)
			continue
		}
		if changed, err := writer.RecordHeadEvidence(ctx, ciHead, nil, []contracts.StatusObservation{observation}); err != nil || !changed {
			t.Fatalf("record the status %s: changed %v, %v", observation.Context, changed, err)
		}
	}
	if !slices.Equal(unrecorded, wantUnrecorded) {
		t.Fatalf("the fixture's statuses the mapping recorded none of are in states %v, want %v", unrecorded, wantUnrecorded)
	}
	for i, run := range fixture.CheckRuns {
		var name fixtureName
		if err := json.Unmarshal(run["name"], &name); err != nil {
			t.Fatalf("decode a run's name: %v", err)
		}
		run["name"], _ = json.Marshal(string(name))
		run["head_sha"], _ = json.Marshal(head.sha)
		run["pull_requests"] = json.RawMessage(`[{"number": ` + head.number + `}]`)
		checkRun, _ := json.Marshal(run)
		postEvent("check_run", `{"action": "completed", "check_run": `+string(checkRun)+`,
			"sender": {"login": "ci", "type": "Bot"},
			"repository": `+repository+`}`, fmt.Sprintf("d%d", i+1))
	}

	c.settle(t, store, client.Conn, cistore.Key(head.owner, head.repo, head.number, head.sha))
	msg := nextMsg(t, sub, fmt.Sprintf("the settlement of %s/%s#%s at %s", head.owner, head.repo, head.number, head.sha))
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatalf("checks envelope not JSON: %v", err)
	}
	var last cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &last); err != nil {
		t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	var settled struct {
		CheckRuns      []fixtureRun          `json:"check_runs"`
		CheckRunsByApp []fixtureRun          `json:"check_runs_by_app"`
		Statuses       []fixtureStatus       `json:"statuses"`
		ConcludedRuns  []fixtureConcludedRun `json:"concluded_runs"`
	}
	if err := json.Unmarshal([]byte(env.Payload), &settled); err != nil {
		t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	wantConcluded := fixture.Settlement.ConcludedRuns
	passedDiffers := fixture.Settlement.Passed != nil && !slices.Equal(last.Passed.Checks, wantPassed)
	if !slices.Equal(settled.CheckRuns, wantRuns) || !slices.Equal(settled.CheckRunsByApp, fixture.Settlement.CheckRunsByApp) ||
		!slices.Equal(last.Failed.Checks, wantFailed) || !slices.Equal(last.Cancelled.Checks, wantCancelled) ||
		!slices.Equal(last.Skipped.Checks, wantSkipped) || passedDiffers || !slices.Equal(settled.Statuses, wantStatuses) ||
		!slices.Equal(settled.ConcludedRuns, wantConcluded) ||
		last.RepositoryID != fixture.Settlement.RepositoryID || last.RepositoryNodeID != fixture.Settlement.RepositoryNodeID {
		t.Fatalf("the listener's settlement\nruns %v\nruns by App %v\nfailed %v\ncancelled %v\nskipped %v\npassed %v\nstatuses %v\nconcluded runs %v\nrepository ids %q %q\n"+
			"want the fixture's\nruns %v\nruns by App %v\nfailed %v\ncancelled %v\nskipped %v\npassed %v (compared only where the fixture writes it)\nstatuses %v\nconcluded runs %v\nrepository ids %q %q",
			settled.CheckRuns, settled.CheckRunsByApp, last.Failed.Checks, last.Cancelled.Checks, last.Skipped.Checks, last.Passed.Checks, settled.Statuses, settled.ConcludedRuns,
			last.RepositoryID, last.RepositoryNodeID,
			wantRuns, fixture.Settlement.CheckRunsByApp, wantFailed, wantCancelled, wantSkipped, wantPassed, wantStatuses, wantConcluded,
			fixture.Settlement.RepositoryID, fixture.Settlement.RepositoryNodeID)
	}
	if fixture.Settlement.RepositoryID == "" && (strings.Contains(env.Payload, `"repository_id"`) || strings.Contains(env.Payload, `"repository_node_id"`)) {
		t.Fatalf("a settlement of deliveries that name no repository id names one: %s", env.Payload)
	}
}

const (
	idsRepositoryID     = "1296269"
	idsRepositoryNodeID = "MDEwOlJlcG9zaXRvcnkxMjk2MjY5"
	idsVerdictAppID     = "271000"
)

type idsRig struct {
	head   fixtureHead
	store  *cistore.Store
	writer *cistore.Writer
	client *bus.Client
	clock  *loopClock
	post   func(checkRun string, delivery string)
}

func openIDsRig(t *testing.T, head fixtureHead) idsRig {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(client.Close)
	c := newLoopClock()
	store := openListener(t, client.Conn, append(c.options(), cistore.WithVerdictApp(idsVerdictAppID))...)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("reconcile"), cistore.NewVerifyWatch(logging.New("reconcile")), cistore.WithWriterClock(c.fake))
	if err != nil {
		t.Fatalf("open the reconcile's writer: %v", err)
	}
	const secret = "s"
	handler := webhook.GitHubHandler(secret, "@legion", idsVerdictAppID, client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	loopCtx, loopCancel := context.WithCancel(context.Background())
	t.Cleanup(loopCancel)
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("ids"))
	repository := fmt.Sprintf(`{"id": %s, "node_id": %q, "name": %q, "owner": {"login": %q}}`, idsRepositoryID, idsRepositoryNodeID, head.repo, head.owner)
	post := func(checkRun, delivery string) {
		t.Helper()
		body := `{"action": "completed", "check_run": ` + checkRun + `, "sender": {"login": "ci", "type": "Bot"}, "repository": ` + repository + `}`
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", sign(secret, []byte(body)))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("handler status = %d, body=%s", rr.Code, rr.Body.String())
		}
	}
	return idsRig{head: head, store: store, writer: writer, client: client, clock: c, post: post}
}

func (r idsRig) key() string {
	return cistore.Key(r.head.owner, r.head.repo, r.head.number, r.head.sha)
}

func (r idsRig) run(name string, id uint64, appID string) contracts.CIObservation {
	return contracts.CIObservation{Owner: r.head.owner, Repo: r.head.repo, Number: r.head.number, SHA: r.head.sha,
		AppID: appID, CheckName: name, CheckRunID: id, SuiteID: "7001", URL: "https://github.com/runs/" + strconv.FormatUint(id, 10),
		Status: "completed", Conclusion: "success", StartedAt: "2026-12-24T09:00:00Z", CompletedAt: "2026-12-24T09:01:00Z",
		ObservedAt: "2026-12-24T09:01:00Z"}
}

func (r idsRig) delivered(run contracts.CIObservation) string {
	return fmt.Sprintf(`{"id": %d, "name": %q, "status": %q, "conclusion": %q, "started_at": %q, "completed_at": %q, "html_url": %q,
		"head_sha": %q, "app": {"id": %s}, "check_suite": {"id": %s}, "pull_requests": [{"number": %s}]}`,
		run.CheckRunID, run.CheckName, run.Status, run.Conclusion, run.StartedAt, run.CompletedAt, run.URL, run.SHA, run.AppID, run.SuiteID, r.head.number)
}

func (r idsRig) stored(t *testing.T) cistore.State {
	t.Helper()
	awaitCachedAsStored(t, r.store, r.client.Conn, r.key())
	for _, st := range r.store.List() {
		if cistore.Key(st.Owner, st.Repo, st.Number, st.SHA) == r.key() {
			return st
		}
	}
	t.Fatalf("the store holds no record of %s", r.key())
	return cistore.State{}
}

func TestAWebhookOfARunDispatchAlreadyReadGivesTheSettlementTheRepositoryIDs(t *testing.T) {
	t.Parallel()
	r := openIDsRig(t, fixtureHead{owner: "example-org", repo: "example-repo", number: "46", sha: "1111111111111111111111111111111111111111"})
	run := r.run("build", 600, contracts.GithubActionsAppID)
	if changed, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || !changed {
		t.Fatalf("Dispatch's read of the run: changed %v, %v", changed, err)
	}
	if st := r.stored(t); st.Webhook || st.RepositoryID != "" {
		t.Fatalf("after Dispatch's read the record has the webhook mark %v and the repository id %q, want neither", st.Webhook, st.RepositoryID)
	}
	r.post(r.delivered(run), "d1")
	st := r.stored(t)
	if !st.Webhook || len(st.Checks) != 1 {
		t.Fatalf("the webhook of the run Dispatch read left the webhook mark %v and %d checks, want the mark and the one run", st.Webhook, len(st.Checks))
	}
	if sum := cistore.SummaryOf(st); sum.RepositoryID != idsRepositoryID || sum.RepositoryNodeID != idsRepositoryNodeID {
		t.Fatalf("the settlement of the record the webhook marked names the repository ids %q %q, want the webhook's %q %q",
			sum.RepositoryID, sum.RepositoryNodeID, idsRepositoryID, idsRepositoryNodeID)
	}
}

func TestARejectedVerdictRunGivesTheRecordTheRepositoryIDsOfItsDelivery(t *testing.T) {
	t.Parallel()
	r := openIDsRig(t, fixtureHead{owner: "example-org", repo: "example-repo", number: "47", sha: "2222222222222222222222222222222222222222"})
	if changed, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{r.run("build", 700, contracts.GithubActionsAppID)}); err != nil || !changed {
		t.Fatalf("Dispatch's read of the head's run: changed %v, %v", changed, err)
	}
	r.post(r.delivered(r.run("tester", 701, contracts.GithubActionsAppID)), "d1")
	st := r.stored(t)
	if len(st.DroppedRuns["7001"]) != 1 {
		t.Fatalf("the webhook of a tester run another App than the verdict App made left the dropped runs %v, want run 701", st.DroppedRuns)
	}
	if st.RepositoryID != idsRepositoryID || st.RepositoryNodeID != idsRepositoryNodeID {
		t.Fatalf("the record the rejected run's delivery changed holds the repository ids %q %q, want the delivery's %q %q",
			st.RepositoryID, st.RepositoryNodeID, idsRepositoryID, idsRepositoryNodeID)
	}
	if sum := cistore.SummaryOf(st); sum.RepositoryID != idsRepositoryID || sum.RepositoryNodeID != idsRepositoryNodeID {
		t.Fatalf("the record's settlement names the repository ids %q %q, want %q %q", sum.RepositoryID, sum.RepositoryNodeID, idsRepositoryID, idsRepositoryNodeID)
	}
}

type fixtureRound struct {
	CheckRuns    []map[string]any           `json:"checkRuns"`
	WorkflowRuns []map[string]any           `json:"workflowRuns"`
	WorkflowJobs []map[string]any           `json:"workflowJobs"`
	CheckSuites  []map[string]any           `json:"checkSuites"`
	Settlement   map[string]json.RawMessage `json:"settlement"`
}

func publishSharedRounds(t *testing.T, name string) []*natsgo.Msg {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", name))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		VerdictAppID string `json:"verdictAppId"`
		fixtureRound
		Rounds []fixtureRound `json:"rounds"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Rounds) == 0 {
		fixture.Rounds = []fixtureRound{fixture.fixtureRound}
	}
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c := newLoopClock()
	store := openListener(t, client.Conn, append(c.options(), cistore.WithVerdictApp(fixture.VerdictAppID), cistore.WithVerify(false))...)
	loopCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("fixture"))
	const sha = "abcdef1234567890abcdef1234567890abcdef12"
	sub, err := client.Conn.SubscribeSync(contracts.GithubSubject("example-org", "example-repo", "pr.42.checks"))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	const secret = "s"
	handler := webhook.GitHubHandler(secret, "@legion", fixture.VerdictAppID, client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	delivery := 0
	post := func(event string, object map[string]any) {
		t.Helper()
		delivery++
		object["head_sha"] = sha
		object["pull_requests"] = []any{map[string]any{"number": 42}}
		body := map[string]any{
			"action": "completed", event: object,
			"repository": map[string]any{"name": "example-repo", "owner": map[string]any{"login": "example-org"}},
			"sender":     map[string]any{"login": "ci", "type": "Bot"},
		}
		if event == "workflow_run" {
			body["workflow"] = map[string]any{"name": object["name"]}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(string(raw)))
		req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("shared-%d", delivery))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sign(secret, raw))
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		if result.Code != 200 {
			t.Fatalf("%s delivery: %d %s", event, result.Code, result.Body.String())
		}
	}
	key := cistore.Key("example-org", "example-repo", "42", sha)
	var published []*natsgo.Msg
	for i, round := range fixture.Rounds {
		wrote := c.fake.Now()
		for _, of := range []struct {
			event   string
			objects []map[string]any
		}{{"check_run", round.CheckRuns}, {"workflow_run", round.WorkflowRuns}, {"workflow_job", round.WorkflowJobs}, {"check_suite", round.CheckSuites}} {
			for _, object := range of.objects {
				post(of.event, object)
			}
		}
		if i == 0 {
			c.settle(t, store, client.Conn, key)
		} else {
			c.settleAt(t, store, client.Conn, key, wrote)
		}
		msg := nextMsg(t, sub, fmt.Sprintf("the settlement of round %d of %s", i, name))
		var env contracts.Envelope
		if err := json.Unmarshal(msg.Data, &env); err != nil {
			t.Fatal(err)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		for field, expected := range round.Settlement {
			var got, want any
			if err := json.Unmarshal(payload[field], &got); err != nil {
				t.Fatalf("emitted field %s of round %d: %v", field, i, err)
			}
			if err := json.Unmarshal(expected, &want); err != nil {
				t.Fatalf("fixture field %s of round %d: %v", field, i, err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("round %d published %s = %s, fixture says %s", i, field, payload[field], expected)
			}
		}
		published = append(published, msg)
	}
	return published
}

func TestTheListenerPublishesDistinctWorkflowRunsAsTheSharedFixtureSays(t *testing.T) {
	t.Parallel()
	msg := publishSharedRounds(t, "distinct-workflow-runs.json")[0]
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.PayloadSummary, "1 passed") || !strings.Contains(env.PayloadSummary, "1 failed") {
		t.Fatalf("contradictory outcomes missing from headline: %s", env.PayloadSummary)
	}
	t.Logf("published fixture envelope: %s", msg.Data)
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		outputs = os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	}
	if outputs != "" {
		if err := os.WriteFile(filepath.Join(outputs, "distinct-workflow-runs-envelope.json"), msg.Data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheListenerPublishesAReplacedRunWithNoEndAsTheSharedFixtureSays(t *testing.T) {
	t.Parallel()
	publishSharedRounds(t, "replaced-run-with-no-end.json")
}

func TestTheListenerPublishesARerunOfFailedJobsAsTheSharedFixtureSays(t *testing.T) {
	t.Parallel()
	publishSharedRounds(t, "rerun-of-failed-jobs.json")
}
