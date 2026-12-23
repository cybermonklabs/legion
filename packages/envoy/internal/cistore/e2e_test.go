package cistore_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

const (
	// loopDebounce and loopTick are the summary loop's debounce and tick as cmd/listener runs it:
	// ENVOY_CI_DEBOUNCE's default and the loop's one-second tick.
	loopDebounce = 5 * time.Second
	loopTick     = time.Second
)

// loopClock is the fake clock a row's CI store and its summary loop run on (cistore.WithClock),
// and the counter of the passes that loop ended (cistore.SummaryPasses, for
// cistore.WithSummaryObserver). It stands at start, a whole second, until the row moves it, so
// each record written before the row moves it is stamped at start, where the loop's grid starts
// too.
type loopClock struct {
	fake   *clocktest.Fake
	start  time.Time
	passes *cistore.SummaryPasses
}

func newLoopClock() *loopClock {
	start := time.Date(2026, 9, 7, 3, 0, 0, 0, time.UTC)
	return &loopClock{fake: clocktest.New(start), start: start, passes: &cistore.SummaryPasses{}}
}

// options put a row's CI store and its summary loop on c: the store stamps its records and waits
// on c's fake (cistore.WithClock), and its loop reports each pass it ends to c's passes
// (cistore.WithSummaryObserver), which runTo waits on.
func (c *loopClock) options() []cistore.Option {
	return []cistore.Option{cistore.WithClock(c.fake), cistore.WithSummaryObserver(c.passes)}
}

// settle runs the summary loop as production's grid runs over a head whose records were all
// written at start, through each pass the loop arms (runTo). Once store's cache holds key's record
// as the CI bucket does (awaitCachedAsStored), so the loop's change feed has named the record's last
// write, and the loop has armed the grid's first instant, where its timer stands until the clock
// first moves since a wake the loop takes then arms no earlier one, it runs the loop up to just
// before the head's debounce runs out, by which no pass has claimed or settled the head, and then
// up to that instant, where the clock must stand: the pass there publishes the head's settlement.
// A loop that never wakes for the debounce leaves the clock short of it, and fails naming it.
func (c *loopClock) settle(t *testing.T, store *cistore.Store, conn *natsgo.Conn, key string) {
	t.Helper()
	awaitCachedAsStored(t, store, conn, key)
	c.fake.AwaitArmedAt(t, "the summary loop's first pass", c.start.Add(loopTick))
	due := c.start.Add(loopDebounce)
	c.runTo(t, due.Add(-time.Nanosecond))
	for _, st := range store.List() {
		if cistore.Key(st.Owner, st.Repo, st.Number, st.SHA) == key && (st.Claim != nil || st.SettledEmitted) {
			t.Fatalf("a summary pass claimed or settled %s before its debounce ran out at %s: claim %+v, settled %t",
				key, due.Format(time.RFC3339Nano), st.Claim, st.SettledEmitted)
		}
	}
	cistore.RunSummaryLoopAt(t, c.fake, c.passes, due, "the summary loop's pass at the head's debounce")
}

// settleAt runs the summary loop over a head whose last write landed at wrote, where settle runs
// it over one whose writes all landed at start: once store's cache holds key's record as the
// bucket does, it runs each pass the loop arms up to just before that write's debounce runs out,
// and then the pass at that instant, which publishes the head's settlement.
func (c *loopClock) settleAt(t *testing.T, store *cistore.Store, conn *natsgo.Conn, key string, wrote time.Time) {
	t.Helper()
	awaitCachedAsStored(t, store, conn, key)
	due := wrote.Add(loopDebounce)
	c.runTo(t, due.Add(-time.Nanosecond))
	cistore.RunSummaryLoopAt(t, c.fake, c.passes, due, "the summary loop's pass at the head's debounce after its later write")
}

// runTo runs the summary loop through each pass it arms up to until (cistore.RunSummaryLoopTo): it
// moves the clock only while the loop's timer is armed, and only to that timer's instant, earliest
// first, and returns once the loop arms nothing up to until, each pass the moves ran ended, and
// published what it publishes. While no record is being written the loop's timer is the one armed
// on the clock.
func (c *loopClock) runTo(t *testing.T, until time.Time) {
	t.Helper()
	cistore.RunSummaryLoopTo(t, c.fake, c.passes, until)
}

// ciBucket is the CI record bucket on conn through the jetstream package, whose calls take the
// test's deadline as their context (testnats.Context): nats.go's older KeyValue, Get and Keys take
// none, and end at a timeout of their own.
func ciBucket(t *testing.T, conn *natsgo.Conn) jetstream.KeyValue {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

// awaitCachedAsStored waits until store's cache holds key's record as the CI bucket holds it, so
// the summary loop's change feed has named the record's last write before the row moves the loop's
// clock: a pass that ran before the cache had that write would judge the record it replaced.
func awaitCachedAsStored(t *testing.T, store *cistore.Store, conn *natsgo.Conn, key string) {
	t.Helper()
	entry, err := ciBucket(t, conn).Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the record of %s: %v", key, err)
	}
	var stored cistore.State
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("decode the record of %s: %v", key, err)
	}
	snapshot := stored.Hash()
	testwait.Until(t, fmt.Sprintf("the cache to hold %s at generation %d, snapshot %s, last event %d", key, stored.Generation, snapshot, stored.LastEventAt), func() (string, bool) {
		for _, st := range store.List() {
			if cistore.Key(st.Owner, st.Repo, st.Number, st.SHA) == key {
				hash := st.Hash()
				return fmt.Sprintf("generation %d, snapshot %s, last event %d", st.Generation, hash, st.LastEventAt),
					st.Generation == stored.Generation && hash == snapshot && st.LastEventAt == stored.LastEventAt
			}
		}
		return "no record of " + key, false
	})
}

// nextMsg waits for sub's next message until the test binary's deadline less testwait's margin
// (testwait.Context), and fails the test naming what, the message it waited for, when none comes.
func nextMsg(t *testing.T, sub *natsgo.Subscription, what string) *natsgo.Msg {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("gave up waiting for %s: %v", what, err)
	}
	return msg
}

// TestEndToEndCheckRunToChecks drives the listener's real webhook, CI store,
// and NATS loop. CI webhooks publish nothing raw; one settled checks envelope
// is emitted for the PR after the quiet period. The store and its loop run at
// cmd/listener's debounce and tick on a fake clock the test moves (loopClock).
func TestEndToEndCheckRunToChecks(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)

	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	c := newLoopClock()
	store := openListener(t, client.Conn, c.options()...)

	const (
		secret = "s"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	handler := webhook.GitHubHandler(secret, "@legion", "", client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("e2e"))

	sub, err := client.Conn.SubscribeSync("notifications.github.example-org.example-repo.pr.42.checks")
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
	postEvent("pull_request", fmt.Sprintf(`{
		"action": "opened", "number": 42,
		"pull_request": {"head": {"sha": %q}, "updated_at": "2026-09-07T03:00:00Z"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
	}`, sha), "d0")

	post := func(name, status, conclusion, delivery string) {
		t.Helper()
		body := fmt.Sprintf(`{
			"action": "completed",
			"check_run": {"id": 1, "name": %q, "status": %q, "conclusion": %q, "completed_at": "2026-09-07T03:01:00Z", "head_sha": %q,
				"pull_requests": [{"number": 42}]},
			"sender": {"login": "ci", "type": "Bot"},
			"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
		}`, name, status, conclusion, sha)
		postEvent("check_run", body, delivery)
	}

	post("build", "completed", "success", "d1")
	post("lint", "completed", "failure", "d2")
	c.settle(t, store, client.Conn, cistore.Key("example-org", "example-repo", "42", sha))
	msg := nextMsg(t, sub, "the settled checks envelope of pull request 42")
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatalf("checks envelope not JSON: %v", err)
	}
	if env.Topic != "notifications.github.example-org.example-repo.pr.42.checks" {
		t.Fatalf("topic = %q", env.Topic)
	}
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	if sum.Kind != "checks" || sum.Passed.Count != 1 || sum.Failed.Count != 1 {
		t.Fatalf("unexpected checks summary: %+v", sum)
	}
}

// A check run GitHub names no pull request for still belongs to one: its check suite's head
// branch is the ref that pull request's head is fetched by. The listener records it under that
// number, and the settlement it publishes for the number names the failed check among its
// failing checks. The store and its loop run at cmd/listener's debounce and tick on a fake clock
// the test moves (loopClock).
func TestEndToEndACheckRunWithNoPullRequestIsAttributedByItsSuiteHeadBranch(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)

	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	c := newLoopClock()
	store := openListener(t, client.Conn, c.options()...)

	const (
		secret = "s"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	handler := webhook.GitHubHandler(secret, "@legion", "", client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("e2e"))

	sub, err := client.Conn.SubscribeSync("notifications.github.example-org.example-repo.pr.42.checks")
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
	postEvent("pull_request", fmt.Sprintf(`{
		"action": "opened", "number": 42,
		"pull_request": {"head": {"sha": %q}, "updated_at": "2026-09-07T03:00:00Z"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
	}`, sha), "d0")
	postEvent("check_run", fmt.Sprintf(`{
		"action": "completed",
		"check_run": {"id": 126934155799, "name": "ci-ok", "status": "completed", "conclusion": "failure",
			"completed_at": "2026-09-07T03:01:00Z", "head_sha": %q,
			"check_suite": {"id": 900, "head_branch": "refs/pull/42/head"},
			"pull_requests": []},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, sha), "d1")

	c.settle(t, store, client.Conn, cistore.Key("example-org", "example-repo", "42", sha))
	msg := nextMsg(t, sub, "the settlement of the pull request the head branch names")
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatalf("checks envelope not JSON: %v", err)
	}
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	if sum.Number != "42" || sum.SHA != sha || sum.Failed.Count != 1 ||
		len(sum.Failed.Checks) != 1 || sum.Failed.Checks[0] != "ci-ok" ||
		len(sum.FailingChecks) != 1 || sum.FailingChecks[0].Name != "ci-ok" {
		t.Fatalf("settlement = %+v, want pull request 42 at %s failing ci-ok", sum, sha)
	}

	// Publishing the settlement follows the durable write, not delivery to the local cache.
	entry, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key("example-org", "example-repo", "42", sha))
	if err != nil {
		t.Fatalf("read the durable CI record: %v", err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("decode the durable CI record: %v", err)
	}
	if check, ok := state.Checks["ci-ok"]; !ok || check.Conclusion != "failure" || check.Status != "completed" {
		t.Fatalf("the record of 42 at %s holds checks %+v, want ci-ok failed", sha, state.Checks)
	}
}

// A handoff push can carry GitHub's skip-checks trailer, so the pull request's new head runs no CI,
// and the code head it replaced settles afterwards. That settlement is published, carrying the
// code head's SHA, though the code head is no longer the pull request's head. The store and its
// loop run at cmd/listener's debounce and tick on a fake clock the test moves (loopClock).
func TestEndToEndACodeHeadSettlesAfterASkippedHandoffHead(t *testing.T) {
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	c := newLoopClock()
	store := openListener(t, client.Conn, c.options()...)
	const (
		secret  = "s"
		code    = "c0de000000000000000000000000000000000000"
		handoff = "4a4d0ff000000000000000000000000000000000"
	)
	handler := webhook.GitHubHandler(secret, "@legion", "", client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("e2e"))
	sub, err := client.Conn.SubscribeSync("notifications.github.example-org.example-repo.pr.42.checks")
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
	pullRequest := func(action, head, updatedAt, delivery string) {
		t.Helper()
		postEvent("pull_request", fmt.Sprintf(`{
			"action": %q, "number": 42,
			"pull_request": {"head": {"sha": %q}, "updated_at": %q},
			"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
		}`, action, head, updatedAt), delivery)
	}
	pullRequest("opened", code, "2026-09-07T03:00:00Z", "d0")
	postEvent("check_run", fmt.Sprintf(`{
		"action": "created",
		"check_run": {"id": 1, "name": "build", "status": "in_progress", "head_sha": %q, "pull_requests": [{"number": 42}]},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
	}`, code), "d1")
	// The handoff head replaces the code head while its run is still going, and starts none.
	pullRequest("synchronize", handoff, "2026-09-07T03:00:30Z", "d2")
	postEvent("check_run", fmt.Sprintf(`{
		"action": "completed",
		"check_run": {"id": 1, "name": "build", "status": "completed", "conclusion": "success", "completed_at": "2026-09-07T03:01:00Z",
			"head_sha": %q, "pull_requests": [{"number": 42}]},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
	}`, code), "d3")
	c.settle(t, store, client.Conn, cistore.Key("example-org", "example-repo", "42", code))
	msg := nextMsg(t, sub, "the code head's settlement")
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatalf("checks envelope not JSON: %v", err)
	}
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	if sum.SHA != code || sum.Passed.Count != 1 || sum.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want the code head %s passing", sum, code)
	}
}

// heldE2E is the listener's real webhook, CI store and summary loop of a row that drives a CI
// delivery naming no pull request: the handler posts signed deliveries, the loop runs on the row's
// fake clock (loopClock), and checks is every settlement published for example-org/example-repo.
type heldE2E struct {
	c      *loopClock
	store  *cistore.Store
	conn   *natsgo.Conn
	checks *natsgo.Subscription
	post   func(event, body, delivery string)
}

// startHeldE2E starts that rig on a NATS server of the test's own.
func startHeldE2E(t *testing.T) *heldE2E {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(client.Close)
	c := newLoopClock()
	store := openListener(t, client.Conn, c.options()...)
	const secret = "s"
	handler := webhook.GitHubHandler(secret, "@legion", "", client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	loopCtx, loopCancel := context.WithCancel(context.Background())
	t.Cleanup(loopCancel)
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("e2e"))
	checks, err := client.Conn.SubscribeSync("notifications.github.example-org.example-repo.pr.*.checks")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = checks.Unsubscribe() })
	return &heldE2E{c: c, store: store, conn: client.Conn, checks: checks, post: func(event, body, delivery string) {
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
	}}
}

// openPullRequest posts the pull request's opened delivery and the completed check run of name at
// sha that lists it.
func (r *heldE2E) openPullRequest(t *testing.T, number, sha, name string, runID int, delivery string) {
	t.Helper()
	r.post("pull_request", fmt.Sprintf(`{
		"action": "opened", "number": %s,
		"pull_request": {"head": {"sha": %q}, "updated_at": "2026-09-07T03:00:00Z"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}}
	}`, number, sha), delivery+"-pr")
	r.post("check_run", fmt.Sprintf(`{
		"action": "completed",
		"check_run": {"id": %d, "name": %q, "status": "completed", "conclusion": "success",
			"completed_at": "2026-09-07T03:01:00Z", "head_sha": %q,
			"check_suite": {"id": 900, "head_branch": "feature/x"},
			"pull_requests": [{"number": %s}]},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, runID, name, sha, number), delivery)
}

// postUnattributed posts the completed check run of name at sha as GitHub sends one of a merged
// pull request's head: no pull request listed, and the check suite's head branch the branch's own.
func (r *heldE2E) postUnattributed(name, sha string, runID int, delivery string) {
	r.post("check_run", fmt.Sprintf(`{
		"action": "completed",
		"check_run": {"id": %d, "name": %q, "status": "completed", "conclusion": "failure",
			"completed_at": "2026-09-07T03:02:00Z", "head_sha": %q,
			"check_suite": {"id": 901, "head_branch": "feature/x"},
			"pull_requests": []},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, runID, name, sha), delivery)
}

// settlement is the subject and the summary of the next settlement on the rig's subscription.
func (r *heldE2E) settlement(t *testing.T, what string) (string, cistore.Summary) {
	t.Helper()
	msg := nextMsg(t, r.checks, what)
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatalf("checks envelope not JSON: %v", err)
	}
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("checks payload not JSON: %v\n%s", err, env.Payload)
	}
	return msg.Subject, sum
}

// GitHub lists only open pull requests on a check run, so a run that ends, or is rerun, after its
// pull request merges arrives with no pull request named. The listener records it onto the record
// it holds of that commit, and the summary loop settles that record again, on the pull request's
// own subject, naming the run. The head is a SHA-256 repository's commit, 64 hexadecimal digits,
// which some of Legion's repositories use: every key the listener writes takes it as it takes a
// SHA-1 repository's 40.
func TestEndToEndACheckRunNamingNoPullRequestSettlesTheRecordHeldForItsCommit(t *testing.T) {
	r := startHeldE2E(t)
	const (
		sha     = "0f1e2d3c4b5a69780f1e2d3c4b5a69780f1e2d3c4b5a69780f1e2d3c4b5a6978"
		subject = "notifications.github.example-org.example-repo.pr.42.checks"
	)
	key := cistore.Key("example-org", "example-repo", "42", sha)
	r.openPullRequest(t, "42", sha, "build", 1, "d1")
	r.c.settle(t, r.store, r.conn, key)
	if got, sum := r.settlement(t, "the settlement of pull request 42"); got != subject || sum.Number != "42" || sum.Passed.Count != 1 {
		t.Fatalf("the first settlement on %s = %+v, want pull request 42 passing build on %s", got, sum, subject)
	}
	r.postUnattributed("lint", sha, 2, "d2")
	posted := r.c.fake.Now()
	r.c.settleAt(t, r.store, r.conn, key, posted)
	got, sum := r.settlement(t, "the settlement of pull request 42 after the run that named no pull request")
	if got != subject || sum.Number != "42" || sum.SHA != sha || sum.Failed.Count != 1 || len(sum.FailingChecks) != 1 || sum.FailingChecks[0].Name != "lint" {
		t.Fatalf("the second settlement on %s = %+v, want pull request 42 at %s failing lint, the run that named no pull request, on %s", got, sum, sha, subject)
	}
	runs := map[string]cistore.CheckRunRef{}
	for _, run := range sum.CheckRuns {
		runs[run.Name] = run
	}
	if lint := runs["lint"]; lint.ID != 2 || lint.Conclusion != "failure" || runs["build"].ID != 1 {
		t.Fatalf("the second settlement names the runs %+v, want lint's run 2 failed beside build's run 1", sum.CheckRuns)
	}
}

// A CI delivery that names no pull request, at a commit the listener holds no record of, records
// nothing and settles nothing: the listener makes no record keyed by no pull request, which the
// summary loop could never settle on a pull request's subject and which would hold every push and
// merge-queue commit for the bucket's whole age. The settlement of another pull request's own
// commit, which the same rig publishes first, is the control.
func TestEndToEndACheckRunNamingNoPullRequestAtAnUnheldCommitRecordsNothing(t *testing.T) {
	r := startHeldE2E(t)
	const (
		held   = "abcdef1234567890abcdef1234567890abcdef12"
		unheld = "1234567890abcdef1234567890abcdef12345678"
	)
	r.openPullRequest(t, "42", held, "build", 1, "d1")
	r.c.settle(t, r.store, r.conn, cistore.Key("example-org", "example-repo", "42", held))
	if _, sum := r.settlement(t, "the settlement of pull request 42"); sum.Number != "42" || sum.Passed.Count != 1 {
		t.Fatalf("the settlement of the held commit = %+v, want pull request 42 passing build", sum)
	}
	r.postUnattributed("lint", unheld, 2, "d2")
	posted := r.c.fake.Now()
	keys, err := ciBucket(t, r.conn).Keys(testnats.Context(t))
	if err != nil {
		t.Fatalf("list the bucket's keys: %v", err)
	}
	for _, key := range keys {
		if strings.Contains(key, unheld) {
			t.Fatalf("the bucket holds %q after a delivery at a commit no record names, want no record of %s", key, unheld)
		}
	}
	r.c.runTo(t, posted.Add(2*loopDebounce))
	if msg, err := r.checks.NextMsg(10 * time.Millisecond); err == nil {
		t.Fatalf("the loop published %s after a delivery at a commit no record names, want no settlement", msg.Subject)
	}
}

func TestEndToEndAWorkflowRunNamingNoPullRequestFoldsIntoHeldRecords(t *testing.T) {
	r := startHeldE2E(t)
	held, other, unheld := strings.Repeat("ab", 32), strings.Repeat("cd", 32), strings.Repeat("ef", 32)
	r.openPullRequest(t, "42", held, "build", 1, "d1")
	r.openPullRequest(t, "43", held, "lint", 2, "d2")
	r.openPullRequest(t, "44", other, "test", 3, "d3")
	keys := []string{
		cistore.Key("example-org", "example-repo", "42", held),
		cistore.Key("example-org", "example-repo", "43", held),
		cistore.Key("example-org", "example-repo", "44", other),
	}
	for _, key := range keys {
		awaitCachedAsStored(t, r.store, r.conn, key)
	}
	postWorkflow := func(sha, delivery string) {
		r.post("workflow_run", fmt.Sprintf(`{
			"action": "completed",
			"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"},
			"workflow_run": {"id": 500, "name": "CI", "check_suite_id": 900, "head_sha": %q,
				"event": "pull_request", "path": ".github/workflows/ci.yml", "run_attempt": 2,
				"run_started_at": "2026-09-07T03:00:00Z", "status": "completed", "conclusion": "success",
				"pull_requests": []}
		}`, sha), delivery)
	}
	postWorkflow(held, "d4")
	bucket := ciBucket(t, r.conn)
	wantAttempt := cistore.Attempt{Number: 2, StartedAt: "2026-09-07T03:00:00Z"}
	for _, key := range keys {
		entry, err := bucket.Get(testnats.Context(t), key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		var state cistore.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			t.Fatalf("decode %s: %v", key, err)
		}
		facts, ok := state.SuiteFacts["900"]
		if key == keys[2] {
			if ok {
				t.Fatalf("workflow run at %s changed the record of another commit: %+v", held, facts)
			}
			continue
		}
		if !ok || facts.Path != ".github/workflows/ci.yml" || facts.Event != "pull_request" ||
			facts.RunID != "500" || len(facts.Attempts) != 1 || facts.Attempts[0] != wantAttempt {
			t.Fatalf("%s stored suite facts %+v, want pull_request run 500 of ci.yml at attempt %+v", key, facts, wantAttempt)
		}
	}
	postWorkflow(unheld, "d5")
	allKeys, err := bucket.Keys(testnats.Context(t))
	if err != nil {
		t.Fatalf("list records after workflow delivery at an unheld commit: %v", err)
	}
	for _, key := range allKeys {
		if strings.HasSuffix(key, "."+unheld) {
			t.Fatalf("workflow delivery at an unheld commit created record %s", key)
		}
	}
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
