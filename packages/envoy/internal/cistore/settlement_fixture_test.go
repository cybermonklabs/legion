package cistore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
)

// updateSharedNameFixture rewrites the settlements of
// packages/contracts/fixtures/checks-settlement/shared-name-apps.json from the fold's own output
// (settlesTheSharedNameSequence); the repository's Biome formats the file after.
var updateSharedNameFixture = flag.Bool("update", false, "rewrite the settlements of packages/contracts/fixtures/checks-settlement/shared-name-apps.json from the fold")

// fixtureName is a check name as packages/contracts/fixtures/checks-settlement writes it: a string,
// or {repeat, times, then}, repeat written times over and then then.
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

// fixtureStatus is a status of a settlement as a fixture writes it, and as the listener's payload
// carries it: decoded apart from cistore.StatusRef, so a field the listener leaves out of its
// payload is one this test misses.
type fixtureStatus struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

// fixtureRun is a check_runs entry of a settlement as a fixture writes it, and as the listener's
// payload carries it: the check's name, its run's id and GitHub's conclusion word of that run,
// decoded apart from cistore.CheckRunRef for the reason a status is (fixtureStatus).
type fixtureRun struct {
	Name       fixtureName `json:"name"`
	ID         uint64      `json:"id"`
	Conclusion string      `json:"conclusion"`
}

// fixtureConcludedRun is a concluded_runs entry of a settlement as a fixture writes it, and as the
// listener's payload carries it: the check's name, the id of the older run of that name that
// concluded, GitHub's conclusion word of that run and the group the listener puts it in, decoded
// apart from cistore.ConcludedRunRef for the reason a status is (fixtureStatus).
type fixtureConcludedRun struct {
	Name       fixtureName `json:"name"`
	ID         uint64      `json:"id"`
	Conclusion string      `json:"conclusion"`
	Group      string      `json:"group"`
}

// settlementFixture is a fixture of packages/contracts/fixtures/checks-settlement: GitHub's check
// runs and commit statuses on one head, and the settlement the listener publishes for them. Each
// group is a list of check names. Passed is compared only where the fixture writes it, since
// listener-rules.json leaves it out; an absent failed, cancelled or skipped group is an empty one,
// and absent concluded_runs are none.
type settlementFixture struct {
	VerdictAppID string                       `json:"verdictAppId"`
	CheckRuns    []map[string]json.RawMessage `json:"checkRuns"`
	Statuses     []map[string]any             `json:"statuses"`
	Settlement   struct {
		CheckRuns     []fixtureRun          `json:"check_runs"`
		Failed        []fixtureName         `json:"failed"`
		Cancelled     []fixtureName         `json:"cancelled"`
		Skipped       []fixtureName         `json:"skipped"`
		Passed        *[]fixtureName        `json:"passed"`
		Statuses      []fixtureStatus       `json:"statuses"`
		ConcludedRuns []fixtureConcludedRun `json:"concluded_runs"`
	} `json:"settlement"`
}

// readSettlementFixture reads the named file of packages/contracts/fixtures/checks-settlement.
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

// fixtureHead is the pull request head a fixture's check runs and statuses are delivered on.
type fixtureHead struct {
	owner, repo, number, sha string
}

// The listener settles a head's check runs and commit statuses as the shared fixtures of
// packages/contracts/fixtures/checks-settlement say. listener-rules.json (settlesAsTheFixtureSays):
// the settlement names each check's highest-id run with GitHub's conclusion word of that run, an
// unknown future word passed on as it is, its name cut as the store keys it, the failed, cancelled
// and skipped checks, a tester or architect run only from the verdict App, and each terminal
// status with its state and its created_at, apart from the check runs. shared-name-apps.json
// (settlesTheSharedNameSequence): two Apps' runs of one name, a neutral run and a pending status
// newer than a success, settled step by step by this build's fold, once by the build before, which
// the readers' own tests replay. The Legion daemon's pass that built a settlement from these
// fixtures went with its own periodic reads of GitHub. A rule changed
// here and not in the listener fails this test, and a reader looking for the daemon's half of these
// rules will not find one.
func TestTheListenerSettlesCheckRunsAsTheSharedFixtureSays(t *testing.T) {
	t.Run("listener-rules.json", func(t *testing.T) {
		fixture := readSettlementFixture(t, "listener-rules.json")
		if len(fixture.Settlement.Statuses) == 0 {
			t.Fatal("the shared fixture's settlement names no status")
		}
		// The record keeps a terminal status alone, so the fixture's pending one, which the
		// reconcile's mapping hands its writer, is never recorded there.
		settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "example-org", repo: "example-repo", number: "42", sha: "abcdef1234567890abcdef1234567890abcdef12"},
			[]string{"pending"}, false)
	})
	t.Run("shared-name-apps.json", settlesTheSharedNameSequence)
}

// The listener settles a real head of this repository as
// packages/contracts/fixtures/checks-settlement/held-back-suites-skip.json says: the 54 check runs
// GitHub holds on cybermonklabs/legion's head 4198cda5 (pull request #4464), captured with the
// command the fixture's about names, go through the handler, store and summary loop the shared
// fixture's do (settlesAsTheFixtureSays). The head's held-back suites skipped, so the settlement
// names 28 checks skipped, envoy-go-race and dispatch-memory among them, each in the skipped group
// and each with the word skipped, the others passed and none failed or cancelled; pr-title ran
// twice and is named once, by its later run. A skipped check is what GitHub sends for a suite this
// repository holds back, so a rule that read one as anything else would fail here first.
func TestTheListenerSettlesACapturedHeadAsItsFixtureSays(t *testing.T) {
	fixture := readSettlementFixture(t, "held-back-suites-skip.json")
	if len(fixture.Settlement.Skipped) == 0 || len(fixture.Settlement.CheckRuns) >= len(fixture.CheckRuns) {
		t.Fatalf("the captured fixture's settlement names %d skipped checks and %d runs of its %d; want skipped checks and a name that ran twice",
			len(fixture.Settlement.Skipped), len(fixture.Settlement.CheckRuns), len(fixture.CheckRuns))
	}
	settlesAsTheFixtureSays(t, fixture, fixtureHead{owner: "cybermonklabs", repo: "legion", number: "4464", sha: "4198cda5fd0ae76e055089846f40f7be0d10dcf4"}, nil, false)
}

// The listener settles a head where a job's newest run skipped over an older run of its name that
// concluded otherwise as packages/contracts/fixtures/checks-settlement/failed-run-under-skipped-run.json
// says: with graph-only CI a pull_request workflow run skips a job that a workflow_dispatch run of
// the same head runs, and the skipped job's run can have the higher id. check_runs and the groups
// name each check's newest run, as for every head, so no check is failed, and concluded_runs names
// the older run each skipped check keeps, with its group, whichever of the two runs arrived first.
// A neutral run newer than a failed one decides its check alone, and a neutral run under a skipped
// one is named in the group skipped, where the listener puts a neutral run. It runs on both paths
// a run takes into the record: the record's own fold, and the head's evidence record.
func TestTheListenerSettlesAFailedRunUnderASkippedRunAsItsFixtureSays(t *testing.T) {
	fixture := readSettlementFixture(t, "failed-run-under-skipped-run.json")
	if len(fixture.Settlement.ConcludedRuns) == 0 {
		t.Fatal("the fixture's settlement names no concluded run")
	}
	head := fixtureHead{owner: "example-org", repo: "example-repo", number: "43", sha: "1234567890abcdef1234567890abcdef12345678"}
	t.Run("fold", func(t *testing.T) { settlesAsTheFixtureSays(t, fixture, head, nil, false) })
	t.Run("evidence", func(t *testing.T) { settlesAsTheFixtureSays(t, fixture, head, nil, true) })
}

// settlesAsTheFixtureSays delivers a fixture's check runs and statuses on head and fails unless
// the listener settles them as the fixture says. Each run is delivered as its check_run webhook
// through the real handler, configured with the fixture's verdict App, into the real CI store;
// each status the reconcile's mapping gives goes to a writer of the same bucket, and the states of
// the statuses the mapping gives none of or the record keeps none of are wantUnrecorded. The
// store, the writer and the summary loop run at cmd/listener's debounce and tick on one fake clock
// the test moves past the debounce once every delivery is in the cache (loopClock), so the loop
// settles the head once, on all of them. That settlement must name the fixture's check_runs
// entries, each with its name, its run's id and GitHub's conclusion word of that run, the fixture's
// failed, cancelled and skipped checks, its passed ones where it writes them, its statuses and its
// concluded_runs. With evidence the store and the writer share a CI evidence bucket
// (fixtureEvidenceBucket), so every delivery reaches the record through the head's evidence record.
func settlesAsTheFixtureSays(t *testing.T, fixture settlementFixture, head fixtureHead, wantUnrecorded []string, evidence bool) {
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
	storeOptions := c.options()
	writerOptions := []cistore.WriterOption{cistore.WithWriterClock(c.fake)}
	if evidence {
		bucket := fixtureEvidenceBucket(t, client)
		storeOptions = append(storeOptions, cistore.WithEvidenceBucket(bucket))
		writerOptions = append(writerOptions, cistore.WithWriterEvidenceBucket(bucket))
	}
	store := openListener(t, client.Conn, storeOptions...)
	// The reconcile's writer, which records the statuses Dispatch reads of GitHub into the same
	// bucket the listener's store settles from, and stamps them on the same clock.
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("reconcile"), cistore.NewVerifyWatch(logging.New("reconcile")), writerOptions...)
	if err != nil {
		t.Fatalf("open the reconcile's writer: %v", err)
	}
	const secret = "s"
	handler := webhook.GitHubHandler(secret, "@legion", fixture.VerdictAppID, client, store, webhook.NewBodyBudget(webhook.DefaultBodyBudget, nil))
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
	postEvent("pull_request", fmt.Sprintf(`{
		"action": "opened", "number": %s,
		"pull_request": {"head": {"sha": %q}, "updated_at": "2026-10-28T08:00:00Z"},
		"repository": %s
	}`, head.number, head.sha, repository), "d0")
	// Each status goes through the reconcile's mapping into its writer, as Dispatch's CI reconcile
	// records what it reads of GitHub: the listener drops every status webhook. They are recorded
	// before the check runs, so the settlement that names every run already holds them. The writer
	// takes every mapped status, and the record keeps a terminal one alone, so a status of another
	// state changes nothing.
	var unrecorded []string
	for _, status := range fixture.Statuses {
		observation, ok := contracts.GithubStatusObservation(status, head.owner, head.repo, head.number, head.sha)
		if !ok {
			unrecorded = append(unrecorded, fmt.Sprint(status["state"]))
			continue
		}
		changed, err := writer.RecordStatus(ctx, observation)
		if err != nil {
			t.Fatalf("record the status %s: %v", observation.Context, err)
		}
		if !changed {
			unrecorded = append(unrecorded, fmt.Sprint(status["state"]))
		}
	}
	if !slices.Equal(unrecorded, wantUnrecorded) {
		t.Fatalf("the fixture's statuses the record keeps none of are in states %v, want %v", unrecorded, wantUnrecorded)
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
	// settled is the same payload's check runs, statuses and concluded runs, read apart from
	// cistore.CheckRunRef, cistore.StatusRef and cistore.ConcludedRunRef (fixtureRun, fixtureStatus,
	// fixtureConcludedRun).
	var settled struct {
		CheckRuns     []fixtureRun          `json:"check_runs"`
		Statuses      []fixtureStatus       `json:"statuses"`
		ConcludedRuns []fixtureConcludedRun `json:"concluded_runs"`
	}
	if err := json.Unmarshal([]byte(env.Payload), &settled); err != nil {
		t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	wantConcluded := fixture.Settlement.ConcludedRuns
	passedDiffers := fixture.Settlement.Passed != nil && !slices.Equal(last.Passed.Checks, wantPassed)
	if !slices.Equal(settled.CheckRuns, wantRuns) || !slices.Equal(last.Failed.Checks, wantFailed) || !slices.Equal(last.Cancelled.Checks, wantCancelled) ||
		!slices.Equal(last.Skipped.Checks, wantSkipped) || passedDiffers || !slices.Equal(settled.Statuses, wantStatuses) ||
		!slices.Equal(settled.ConcludedRuns, wantConcluded) {
		t.Fatalf("the listener's settlement\nruns %v\nfailed %v\ncancelled %v\nskipped %v\npassed %v\nstatuses %v\nconcluded runs %v\n"+
			"want the fixture's\nruns %v\nfailed %v\ncancelled %v\nskipped %v\npassed %v (compared only where the fixture writes it)\nstatuses %v\nconcluded runs %v",
			settled.CheckRuns, last.Failed.Checks, last.Cancelled.Checks, last.Skipped.Checks, last.Passed.Checks, settled.Statuses, settled.ConcludedRuns,
			wantRuns, wantFailed, wantCancelled, wantSkipped, wantPassed, wantStatuses, wantConcluded)
	}
}

// sharedNameFixture is packages/contracts/fixtures/checks-settlement/shared-name-apps.json: one
// head, and its steps, each the deliveries it makes and the settlement it ends with.
type sharedNameFixture struct {
	About string `json:"about"`
	Head  struct {
		Owner  string `json:"owner"`
		Repo   string `json:"repo"`
		Number string `json:"number"`
		SHA    string `json:"sha"`
	} `json:"head"`
	Steps []sharedNameStep `json:"steps"`
}

// sharedNameStep is one step of the shared-name fixture: check runs the listener's GitHub webhook
// takes, commit statuses and a read of the head's runs Dispatch's writer takes, whose summary loop
// settles the head after them (settledBy: listener, this build's; build before, the build before
// this one's), and the payload of the settlement it published.
type sharedNameStep struct {
	About      string            `json:"about"`
	CheckRuns  []json.RawMessage `json:"checkRuns,omitempty"`
	Statuses   []json.RawMessage `json:"statuses,omitempty"`
	Read       []json.RawMessage `json:"read,omitempty"`
	SettledBy  string            `json:"settledBy"`
	Settlement json.RawMessage   `json:"settlement"`
}

// fixturePublisher keeps every envelope a summary pass publishes.
type fixturePublisher struct {
	mu        sync.Mutex
	envelopes []contracts.Envelope
}

func (p *fixturePublisher) Publish(env contracts.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.envelopes = append(p.envelopes, env)
	return nil
}

// since is every envelope p took after its first n.
func (p *fixturePublisher) since(n int) []contracts.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.envelopes[n:])
}

// fixtureEvidenceBucket makes the CI evidence bucket on client's server, in memory, as a
// deployment provisions it, and opens it as the listener's store and Dispatch's writer are given it.
func fixtureEvidenceBucket(t *testing.T, client *bus.Client) bus.KeyValue {
	t.Helper()
	js, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: cievidence.EvidenceBucketName, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("make the evidence bucket: %v", err)
	}
	evidence, err := bus.OpenKeyValue(testnats.Context(t), client.Conn, writerJS(t, client.Connection()), cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatalf("open the evidence bucket: %v", err)
	}
	return evidence
}

// settlesTheSharedNameSequence delivers each step of the shared-name fixture on its head, a minute
// after the one before on one fake clock, to this build's listener store and Dispatch's writer of
// one CI bucket and one evidence bucket: its check runs through the listener's real GitHub webhook,
// its statuses and its read of the head's runs through the writer. After each step the summary
// loop that settledBy names settles the head: this build's, one pass at a debounce of zero, which
// must publish one settlement; or the build before's, whose settlement is its own of the record as
// this build wrote it (cistore.BuildBeforesSettlement), after which the record is left as that
// loop's mark leaves it (no Ext, schema 1, marked settled, its emitted count one more). Each
// settlement must be the step's, as JSON; with -update the fixture's settlements are written from
// these instead.
func settlesTheSharedNameSequence(t *testing.T) {
	path := filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "shared-name-apps.json")
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the shared-name fixture: %v", err)
	}
	var fixture sharedNameFixture
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared-name fixture: %v", err)
	}
	head := fixture.Head
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	evidence := fixtureEvidenceBucket(t, client)
	fake := clocktest.New(time.Date(2026, 12, 7, 11, 15, 0, 0, time.UTC))
	stamps := clocktest.WithNow(clock.Real(), fake.Now)
	store := openListener(t, client.Conn, cistore.WithEvidenceBucket(evidence), cistore.WithClock(stamps))
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("reconcile"), cistore.NewVerifyWatch(logging.New("reconcile")),
		cistore.WithWriterEvidenceBucket(evidence), cistore.WithWriterClock(stamps))
	if err != nil {
		t.Fatalf("open the reconcile's writer: %v", err)
	}
	const secret = "s"
	handler := webhook.GitHubHandler(secret, "@legion", "", client, store, webhook.NewBodyBudget(webhook.DefaultBodyBudget, nil))
	repository := fmt.Sprintf(`{"name": %q, "owner": {"login": %q}}`, head.Repo, head.Owner)
	key := cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
	object := func(t *testing.T, raw json.RawMessage) map[string]any {
		t.Helper()
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return decoded
	}
	pub := &fixturePublisher{}
	delivery := 0
	for i, step := range fixture.Steps {
		fake.Advance(time.Minute)
		for _, raw := range step.Statuses {
			observation, ok := contracts.GithubStatusObservation(object(t, raw), head.Owner, head.Repo, head.Number, head.SHA)
			if !ok {
				t.Fatalf("step %d: no status of %s", i, raw)
			}
			if _, err := writer.RecordStatus(ctx, observation); err != nil {
				t.Fatalf("step %d: record the status %s: %v", i, observation.Context, err)
			}
		}
		for _, raw := range step.CheckRuns {
			run := object(t, raw)
			run["pull_requests"] = json.RawMessage(`[{"number": ` + head.Number + `}]`)
			checkRun, err := json.Marshal(run)
			if err != nil {
				t.Fatal(err)
			}
			body := `{"action": "completed", "check_run": ` + string(checkRun) + `, "sender": {"login": "ci", "type": "Bot"}, "repository": ` + repository + `}`
			delivery++
			req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
			req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d%d", delivery))
			req.Header.Set("X-GitHub-Event", "check_run")
			req.Header.Set("X-Hub-Signature-256", sign(secret, []byte(body)))
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != 200 {
				t.Fatalf("step %d: handler status = %d, body=%s", i, rr.Code, rr.Body.String())
			}
		}
		if step.Read != nil {
			var read []contracts.CIObservation
			for _, raw := range step.Read {
				observation, ok := contracts.GithubCIObservation("check_run", object(t, raw), head.Owner, head.Repo, head.Number)
				if !ok {
					t.Fatalf("step %d: no run of %s", i, raw)
				}
				read = append(read, observation)
			}
			if _, err := writer.RecordRuns(ctx, read); err != nil {
				t.Fatalf("step %d: record the read: %v", i, err)
			}
		}

		var settled json.RawMessage
		switch step.SettledBy {
		case "listener":
			awaitCachedAsStored(t, store, client.Conn, key)
			before := len(pub.since(0))
			cistore.RunSummaryPass(t, store, pub, 0, logging.New("fixture"))
			published := pub.since(before)
			if len(published) != 1 {
				t.Fatalf("step %d (%s): this build's pass published %d settlements, want one", i, step.About, len(published))
			}
			settled = json.RawMessage(published[0].Payload)
		case "build before":
			settled = settleAsTheBuildBeforeDoes(t, ciBucket(t, client.Conn), key)
		default:
			t.Fatalf("step %d settled by %q, want listener or build before", i, step.SettledBy)
		}
		if *updateSharedNameFixture {
			fixture.Steps[i].Settlement = settled
			continue
		}
		var got, want any
		if err := json.Unmarshal(settled, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(step.Settlement, &want); err != nil || want == nil {
			t.Fatalf("step %d (%s): the fixture holds no settlement (%v); write it with -update", i, step.About, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("step %d (%s): the fold settles\n%s\nthe fixture says\n%s", i, step.About, settled, step.Settlement)
		}
	}
	if *updateSharedNameFixture {
		var written bytes.Buffer
		encoder := json.NewEncoder(&written)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(fixture); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, written.Bytes(), 0o644); err != nil {
			t.Fatalf("write the shared-name fixture: %v", err)
		}
	}
}

// settleAsTheBuildBeforeDoes settles key's record of kv as the build before's summary loop does:
// it answers the payload that loop publishes of the record (cistore.BuildBeforesSettlement), and
// leaves the record as that loop's mark does (packages/envoy/internal/cistore/testdata/main-build/
// verified-and-marked.json, captured): in the build before's State, with no Ext and schema 1,
// marked settled, its emitted count one more and no claim, at the generation it stood at.
func settleAsTheBuildBeforeDoes(t *testing.T, kv jetstream.KeyValue, key string) json.RawMessage {
	t.Helper()
	entry, err := kv.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatal(err)
	}
	st.Ext, st.Claim = nil, nil
	payload, err := json.Marshal(cistore.BuildBeforesSettlement(st))
	if err != nil {
		t.Fatal(err)
	}
	st.SettledEmitted, st.EmittedCount, st.Schema = true, st.EmittedCount+1, 1
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Update(testnats.Context(t), key, raw, entry.Revision()); err != nil {
		t.Fatalf("settle %s as the build before: %v", key, err)
	}
	return payload
}
