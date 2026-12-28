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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

const (
	loopDebounce = 5 * time.Second
	loopTick     = time.Second
)

type loopClock struct {
	fake   *clocktest.Fake
	start  time.Time
	passes *cistore.SummaryPasses
}

func newLoopClock() *loopClock {
	start := time.Date(2026, 9, 7, 3, 0, 0, 0, time.UTC)
	return &loopClock{fake: clocktest.New(start), start: start, passes: &cistore.SummaryPasses{}}
}

func (c *loopClock) options() []cistore.Option {
	return []cistore.Option{cistore.WithClock(c.fake), cistore.WithSummaryObserver(c.passes)}
}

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

func (c *loopClock) settleAt(t *testing.T, store *cistore.Store, conn *natsgo.Conn, key string, wrote time.Time) {
	t.Helper()
	awaitCachedAsStored(t, store, conn, key)
	due := wrote.Add(loopDebounce)
	c.runTo(t, due.Add(-time.Nanosecond))
	cistore.RunSummaryLoopAt(t, c.fake, c.passes, due, "the summary loop's pass at the head's debounce after its later write")
}

func (c *loopClock) runTo(t *testing.T, until time.Time) {
	t.Helper()
	cistore.RunSummaryLoopTo(t, c.fake, c.passes, until)
}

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

func nextMsg(t *testing.T, sub *natsgo.Subscription, what string) *natsgo.Msg {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("gave up waiting for %s: %v", what, err)
	}
	return msg
}

func TestEndToEndCheckRunToChecks(t *testing.T) {
	t.Parallel()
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

func TestEndToEndACheckRunWithNoPullRequestIsAttributedByItsSuiteHeadBranch(t *testing.T) {
	t.Parallel()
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
			"completed_at": "2026-09-07T03:01:00Z", "head_sha": %q, "app": {"id": 15368},
			"check_suite": {"id": 900, "head_branch": "refs/pull/42/head"},
			"pull_requests": []},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, sha), "d1")
	postEvent("check_suite", fmt.Sprintf(`{
		"action": "completed",
		"check_suite": {"id": 900, "head_sha": %q, "head_branch": "refs/pull/42/head", "status": "completed",
			"conclusion": "failure", "updated_at": "2026-09-07T03:01:00Z", "app": {"id": 15368},
			"latest_check_runs_count": 1, "pull_requests": []},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, sha), "d1-suite")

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

func TestEndToEndACodeHeadSettlesAfterASkippedHandoffHead(t *testing.T) {
	t.Parallel()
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

type heldE2E struct {
	c      *loopClock
	store  *cistore.Store
	conn   *natsgo.Conn
	checks *natsgo.Subscription
	post   func(event, body, delivery string)
}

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
			"completed_at": "2026-09-07T03:01:00Z", "head_sha": %q, "app": {"id": 15368},
			"check_suite": {"id": 900, "head_branch": "feature/x"},
			"pull_requests": [{"number": %s}]},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, runID, name, sha, number), delivery)
	r.post("check_suite", fmt.Sprintf(`{
		"action": "completed",
		"check_suite": {"id": 900, "head_sha": %q, "head_branch": "feature/x", "status": "completed",
			"conclusion": "success", "updated_at": "2026-09-07T03:01:00Z", "app": {"id": 15368},
			"latest_check_runs_count": 1, "pull_requests": [{"number": %s}]},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, sha, number), delivery+"-suite")
}

func (r *heldE2E) postUnattributed(name, sha string, runID int, delivery string) {
	r.post("check_run", fmt.Sprintf(`{
		"action": "completed",
		"check_run": {"id": %d, "name": %q, "status": "completed", "conclusion": "failure",
			"completed_at": "2026-09-07T03:02:00Z", "head_sha": %q, "app": {"id": 15368},
			"check_suite": {"id": 901, "head_branch": "feature/x"},
			"pull_requests": []},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, runID, name, sha), delivery)
	r.post("check_suite", fmt.Sprintf(`{
		"action": "completed",
		"check_suite": {"id": 901, "head_sha": %q, "head_branch": "feature/x", "status": "completed",
			"conclusion": "failure", "updated_at": "2026-09-07T03:02:00Z", "app": {"id": 15368},
			"latest_check_runs_count": 1, "pull_requests": []},
		"sender": {"login": "ci", "type": "Bot"},
		"repository": {"name": "example-repo", "owner": {"login": "example-org"}, "default_branch": "main"}
	}`, sha), delivery+"-suite")
}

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

func TestEndToEndACheckRunNamingNoPullRequestSettlesTheRecordHeldForItsCommit(t *testing.T) {
	t.Parallel()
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

func TestEndToEndACheckRunNamingNoPullRequestAtAnUnheldCommitRecordsNothing(t *testing.T) {
	t.Parallel()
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
	// The loop publishes on this connection too, so a settlement of its ended passes comes before the marker.
	const marker = "marker: published once the loop's passes ended"
	if err := r.conn.Publish("notifications.github.example-org.example-repo.pr.42.checks", []byte(marker)); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	if msg := nextMsg(t, r.checks, "the marker published once the loop's passes ended"); string(msg.Data) != marker {
		t.Fatalf("the loop published %s on %s after a delivery at a commit no record names, want no settlement", msg.Data, msg.Subject)
	}
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
