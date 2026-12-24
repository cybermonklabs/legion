package cistore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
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
	fixture := readSettlementFixture(t, "listener-rules.json")
	if len(fixture.Settlement.Statuses) == 0 {
		t.Fatal("the shared fixture's settlement names no status")
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "42", sha: "abcdef1234567890abcdef1234567890abcdef12"},
		[]string{"pending"})
}

func TestTheListenerSettlesAFailedRunUnderASkippedRunAsItsFixtureSays(t *testing.T) {
	fixture := readSettlementFixture(t, "failed-run-under-skipped-run.json")
	if len(fixture.Settlement.ConcludedRuns) == 0 {
		t.Fatal("the fixture's settlement names no concluded run")
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "43", sha: "1234567890abcdef1234567890abcdef12345678"}, nil)
}

func TestTheListenerSettlesRunsOfTwoAppsAsItsFixtureSays(t *testing.T) {
	fixture := readSettlementFixture(t, "runs-of-two-apps.json")
	if len(fixture.Settlement.CheckRunsByApp) <= len(fixture.Settlement.CheckRuns) {
		t.Fatalf("the fixture's settlement names %d runs by App and %d check runs; want a name run by two Apps",
			len(fixture.Settlement.CheckRunsByApp), len(fixture.Settlement.CheckRuns))
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "44", sha: "fedcba0987654321fedcba0987654321fedcba09"}, nil)
}

func TestTheListenerSettlesWithTheRepositoryIDsOfItsDeliveriesAsItsFixtureSays(t *testing.T) {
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
		if changed, err := writer.RecordStatus(ctx, observation); err != nil || !changed {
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
