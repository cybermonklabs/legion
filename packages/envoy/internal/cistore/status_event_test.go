package cistore_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
)

// statusSHA is the commit the `status` deliveries of these tests name, and statusApp the App whose
// webhook the listener serves (webhook.WithStatusApp).
const (
	statusSHA = "0123456789abcdef0123456789abcdef01234567"
	statusApp = "901"
)

// statusRig is a listener's GitHub route wired to its CI store, on a NATS server of the test's own.
type statusRig struct {
	client *bus.Client
	store  *cistore.Store
	post   func(t *testing.T, event, delivery, app, body string)
}

// newStatusRig opens a listener's CI store and the GitHub route that serves the webhook of
// statusApp. Its post signs body and delivers it as the webhook of the App app delivers, and fails
// the test unless the route answers 200.
func newStatusRig(t *testing.T) *statusRig {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(client.Close)
	store := openListener(t, client.Conn)
	const secret = "s"
	handler := webhook.GitHubHandler(secret, "@legion", "", client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithStatusApp(statusApp))
	return &statusRig{client: client, store: store, post: func(t *testing.T, event, delivery, app, body string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/webhook/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-Hub-Signature-256", sign(secret, []byte(body)))
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", app)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("%s delivery %s answered %d, want 200; body=%s", event, delivery, rr.Code, rr.Body.String())
		}
	}}
}

// statusDelivery is a `status` delivery of context ci/preview on statusSHA, shaped from GitHub's
// documented status payload, which writes its times with an offset. branches is the delivery's
// list of the branches that contain the commit, as JSON.
func statusDelivery(id int, state, at, branches string) string {
	return fmt.Sprintf(`{
		"id": %d, "sha": %q, "name": "acme/widgets",
		"target_url": "https://ci.example.com/acme/widgets/%d", "context": "ci/preview",
		"description": "The preview build is %s", "state": %q,
		"commit": {"sha": %q}, "branches": %s,
		"created_at": %q, "updated_at": %q,
		"sender": {"login": "preview-bot[bot]", "id": 41, "type": "Bot"},
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
	}`, id, statusSHA, id, state, state, statusSHA, branches, at, at)
}

// atTheHead is a branches list in which the branch feature is at statusSHA.
const atTheHead = `[{"name": "feature", "commit": {"sha": "` + statusSHA + `"}}]`

// checkRunOfSeven is a check_run delivery of statusSHA that names pull request 7, which makes that
// pull request's record.
const checkRunOfSeven = `{
	"action": "completed",
	"check_run": {
		"id": 4101, "name": "build", "status": "completed", "conclusion": "success", "head_sha": "` + statusSHA + `",
		"started_at": "2026-11-17T05:01:00Z", "completed_at": "2026-11-17T05:04:00Z",
		"html_url": "https://github.com/acme/widgets/runs/4101", "app": {"id": 15368, "slug": "github-actions"},
		"check_suite": {"id": 5101}, "output": {"title": "build", "summary": "built"}, "pull_requests": [{"number": 7}]
	},
	"sender": {"login": "github-actions[bot]", "type": "Bot"},
	"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
}`

// openSeven posts checkRunOfSeven, and waits until the store's copy holds the record it made as
// the bucket holds it: a status goes only onto a record the copy holds (Store.RecordStatusHeld).
func (r *statusRig) openSeven(t *testing.T) {
	t.Helper()
	r.post(t, "check_run", "d-run", statusApp, checkRunOfSeven)
	awaitCachedAsStored(t, r.store, r.client.Conn, cistore.Key("acme", "widgets", "7", statusSHA))
}

// recordOfSeven is pull request 7's record at statusSHA as the CI bucket holds it.
func (r *statusRig) recordOfSeven(t *testing.T) cistore.State {
	t.Helper()
	entry, err := ciBucket(t, r.client.Conn).Get(testnats.Context(t), cistore.Key("acme", "widgets", "7", statusSHA))
	if err != nil {
		t.Fatalf("read pull request 7's record: %v", err)
	}
	var record cistore.State
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode pull request 7's record: %v", err)
	}
	return record
}

// requireStatus fails the test unless record holds want alone, its time of taking aside.
func requireStatus(t *testing.T, what string, record cistore.State, want cistore.Status) {
	t.Helper()
	got := record.Statuses["ci/preview"]
	got.ObservedAt = 0
	if len(record.Statuses) != 1 || got != want {
		t.Fatalf("after %s pull request 7's record keeps the statuses %+v, want %+v alone", what, record.Statuses, want)
	}
}

// GitHub's `status` event names a commit and no pull request. Signed `status` deliveries of the
// App's webhook through the real webhook handler, wired to a listener's CI store on a NATS server
// of the test's own, are each answered 200. Before any pull request names the head, the listener
// keeps nothing of them: a status goes only onto the records the store already holds of its commit
// (Store.RecordStatusHeld), so the CI bucket holds no pull request's record, and no read request,
// since a status alone asks Dispatch for no read of GitHub.
//
// A check run that names pull request 7 then makes that pull request's record, which holds no
// status of the earlier deliveries. The next status of the App's webhook goes onto that record:
// the context's newest terminal status, the success, with GitHub's id of it. A newer pending
// status, an older failure, the success delivered again, and a newer failure through another App's
// webhook change nothing.
func TestAStatusEventReachesItsHeadsEvidenceBeforeAPullRequestNamesTheHead(t *testing.T) {
	r := newStatusRig(t)
	r.post(t, "status", "d-success", statusApp, statusDelivery(4020, "success", "2026-11-17T05:00:00+00:00", atTheHead))
	r.post(t, "status", "d-pending", statusApp, statusDelivery(4021, "pending", "2026-11-17T05:05:00+00:00", atTheHead))
	if keys, err := ciBucket(t, r.client.Conn).Keys(testnats.Context(t)); !errors.Is(err, jetstream.ErrNoKeysFound) {
		t.Fatalf("the CI bucket holds %v (%v) after status deliveries that name no pull request; want neither a pull request's record nor a read request", keys, err)
	}

	r.openSeven(t)
	if record := r.recordOfSeven(t); len(record.Statuses) != 0 || record.Checks["build"].CheckRunID == 0 {
		t.Fatalf("pull request 7's record holds the checks %+v and the statuses %+v, want the run 4101 and no status of the deliveries before it", record.Checks, record.Statuses)
	}

	success := statusDelivery(4022, "success", "2026-11-17T05:10:00+00:00", atTheHead)
	r.post(t, "status", "d-success-after", statusApp, success)
	want := cistore.Status{ID: "4022", Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T05:10:00+00:00",
		URL: "https://ci.example.com/acme/widgets/4022", Description: "The preview build is success"}
	written := r.recordOfSeven(t)
	requireStatus(t, "a success of the App's webhook", written, want)
	for _, step := range []struct{ what, delivery, app, body string }{
		{"a newer pending status", "d-pending-after", statusApp, statusDelivery(4023, "pending", "2026-11-17T05:15:00+00:00", atTheHead)},
		{"an older failure", "d-older", statusApp, statusDelivery(4019, "failure", "2026-11-17T04:55:00+00:00", atTheHead)},
		{"the success delivered again", "d-success-after", statusApp, success},
		{"a newer failure through another App's webhook", "d-other-app", "902", statusDelivery(4024, "failure", "2026-11-17T05:20:00+00:00", atTheHead)},
	} {
		r.post(t, "status", step.delivery, step.app, step.body)
		record := r.recordOfSeven(t)
		requireStatus(t, step.what, record, want)
		if record.Generation != written.Generation {
			t.Fatalf("%s moved pull request 7's record from generation %d to %d, want no change", step.what, written.Generation, record.Generation)
		}
	}
}

// A `status` delivery that lists the branches containing its commit, none of them at it
// (contracts.StatusObservation.NoBranchHead), says that no pull request from a branch of the
// repository was at the commit when GitHub made the status: it writes no pull request's record,
// though the store holds pull request 7's record of that commit. A delivery whose list has a branch
// at the commit goes onto that record.
func TestAStatusOnACommitNoBranchHeadsWritesNoPullRequestRecord(t *testing.T) {
	r := newStatusRig(t)
	r.openSeven(t)
	before := r.recordOfSeven(t)

	const movedOn = `[{"name": "main", "commit": {"sha": "fedcba9876543210fedcba9876543210fedcba98"}}]`
	r.post(t, "status", "d-moved-on", statusApp, statusDelivery(4030, "failure", "2026-11-17T05:10:00+00:00", movedOn))
	if record := r.recordOfSeven(t); len(record.Statuses) != 0 || record.Generation != before.Generation {
		t.Fatalf("a status of a commit no branch is at left pull request 7's record at generation %d (was %d) holding %+v, want it unchanged with no status",
			record.Generation, before.Generation, record.Statuses)
	}

	r.post(t, "status", "d-at-head", statusApp, statusDelivery(4031, "success", "2026-11-17T05:11:00+00:00", atTheHead))
	requireStatus(t, "a status of a commit a branch is at", r.recordOfSeven(t), cistore.Status{ID: "4031", Context: "ci/preview", State: "success",
		CreatedAt: "2026-11-17T05:11:00+00:00", URL: "https://ci.example.com/acme/widgets/4031", Description: "The preview build is success"})
}
