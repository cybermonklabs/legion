package cistore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// GitHub's `status` event names a commit and no pull request. Signed `status` deliveries of the
// App's webhook through the real webhook handler, wired to a listener's CI store over a CI evidence
// bucket on a NATS server of the test's own, are each answered 200 once the head's evidence record
// holds what they carry, and the store's revision loop publishes the record on the revisions
// stream, which a durable reads as Dispatch's does. Before any pull request names the head:
//
//   - the revision carries the context's newest status, pending, whole: its id, context, state,
//     created_at, target URL, description and creator, the delivery's sender; it is not complete,
//     since no read of GitHub answered it;
//   - a redelivery of that status, and an older status of its context in another state, change
//     nothing: the evidence record's sequence stays;
//   - the CI bucket holds no pull request's record and no read request: a status alone asks
//     Dispatch for no read of GitHub.
//
// A check run that names pull request 7 then writes that pull request's record from the evidence
// record: its statuses hold the context's newest terminal status, the success, and its
// all_statuses the newest in any state, the pending status with its creator. The revision of that
// change carries the run and the same pending status.
func TestAStatusEventReachesItsHeadsEvidenceBeforeAPullRequestNamesTheHead(t *testing.T) {
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	// Closed after the revision loop's own cleanup, which t.Cleanup runs first.
	t.Cleanup(client.Close)
	evidence := fixtureEvidenceBucket(t, client)
	store := openListener(t, client.Conn, cistore.WithEvidenceBucket(evidence))
	durable := startRevisions(t, client, store)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("reconcile"), cistore.NewVerifyWatch(logging.New("reconcile")),
		cistore.WithWriterEvidenceBucket(evidence))
	if err != nil {
		t.Fatalf("open a writer of the buckets: %v", err)
	}
	const secret, app = "s", "901"
	handler := webhook.GitHubHandler(secret, "@legion", "", app, client, store, webhook.NewBodyBudget(webhook.DefaultBodyBudget, nil))
	post := func(event, delivery, body string) {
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
	}
	const sha = "0123456789abcdef0123456789abcdef01234567"
	head := cievidence.Head{Owner: "acme", Repo: "widgets", SHA: sha}
	// status is a delivery shaped from GitHub's documented status payload, which writes its times
	// with an offset.
	status := func(id int64, state, description, at string) string {
		return fmt.Sprintf(`{
			"id": %d, "sha": %q, "name": "acme/widgets",
			"target_url": "https://ci.example.com/acme/widgets/%d", "context": "ci/preview",
			"description": %q, "state": %q,
			"commit": {"sha": %q}, "branches": [{"name": "feature", "commit": {"sha": %q}}],
			"created_at": %q, "updated_at": %q,
			"sender": {"login": "preview-bot[bot]", "id": 41, "type": "Bot"},
			"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
		}`, id, sha, id, description, state, sha, sha, at, at)
	}
	pending := status(4021, "pending", "The preview build is running", "2026-11-17T05:05:00+00:00")
	post("status", "d-success", status(4020, "success", "The preview build passed", "2026-11-17T05:00:00+00:00"))
	post("status", "d-pending", pending)
	wantPending := cievidence.Status{
		ID: 4021, Context: "ci/preview", State: cievidence.StatePending, CreatedAt: time.Date(2026, 11, 17, 5, 5, 0, 0, time.UTC),
		TargetURL: "https://ci.example.com/acme/widgets/4021", Description: "The preview build is running",
		CreatorLogin: "preview-bot[bot]", CreatorID: 41,
	}

	seq := evidenceSeq(t, writer, head)
	before := revisionAt(t, durable, head, seq)
	if before.Complete || before.AnswersRead || len(before.Record.CheckRuns) != 0 {
		t.Fatalf("the revision of the statuses alone is complete %t, answers a read %t, carries runs %+v; want none of them",
			before.Complete, before.AnswersRead, before.Record.CheckRuns)
	}
	requireStatuses(t, "the revision of the statuses alone", before.Record.Statuses, wantPending)
	post("status", "d-pending", pending)
	post("status", "d-older", status(4019, "failure", "The preview build failed", "2026-11-17T04:55:00+00:00"))
	if again := evidenceSeq(t, writer, head); again != seq {
		t.Fatalf("a redelivered status and an older one moved the evidence record from %d to %d, want no change", seq, again)
	}
	keys, err := ciBucket(t, client.Conn).Keys(testnats.Context(t))
	if err != nil && !errors.Is(err, jetstream.ErrNoKeysFound) {
		t.Fatalf("list the CI bucket: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("the CI bucket holds %v after status deliveries that name no pull request; want neither a pull request's record nor a read request", keys)
	}

	post("check_run", "d-run", `{
		"action": "completed",
		"check_run": {
			"id": 4101, "name": "build", "status": "completed", "conclusion": "success", "head_sha": "`+sha+`",
			"started_at": "2026-11-17T05:01:00Z", "completed_at": "2026-11-17T05:04:00Z",
			"html_url": "https://github.com/acme/widgets/runs/4101", "app": {"id": 15368, "slug": "github-actions"},
			"check_suite": {"id": 5101}, "output": {"title": "build", "summary": "built"}, "pull_requests": [{"number": 7}]
		},
		"sender": {"login": "github-actions[bot]", "type": "Bot"},
		"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
	}`)
	entry, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key(head.Owner, head.Repo, "7", head.SHA))
	if err != nil {
		t.Fatalf("read pull request 7's record after a check run named it: %v", err)
	}
	var record cistore.State
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode pull request 7's record: %v", err)
	}
	terminal := record.Statuses["ci/preview"]
	terminal.ObservedAt = 0
	if want := (cistore.Status{Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T05:00:00Z",
		URL: "https://ci.example.com/acme/widgets/4020", Description: "The preview build passed"}); len(record.Statuses) != 1 || terminal != want {
		t.Fatalf("pull request 7's record keeps the statuses %+v, want the context's newest terminal one, %+v", record.Statuses, want)
	}
	if record.Ext == nil || len(record.Ext.AllStatuses) != 1 {
		t.Fatalf("pull request 7's record keeps no newest status of each context: %+v", record.Ext)
	}
	newest := record.Ext.AllStatuses["ci/preview"]
	newest.ObservedAt = 0
	if want := (cistore.NewestStatus{Status: cistore.Status{Context: "ci/preview", State: "pending", CreatedAt: "2026-11-17T05:05:00Z",
		URL: "https://ci.example.com/acme/widgets/4021", Description: "The preview build is running"}, CreatorLogin: "preview-bot[bot]", CreatorID: 41}); newest != want {
		t.Fatalf("pull request 7's record keeps %+v as the context's newest status, want %+v", newest, want)
	}
	associated := evidenceSeq(t, writer, head)
	after := revisionAt(t, durable, head, associated)
	if len(after.Record.CheckRuns) != 1 || after.Record.CheckRuns[0].ID != 4101 {
		t.Fatalf("the revision of the check run carries the runs %+v, want run 4101", after.Record.CheckRuns)
	}
	requireStatuses(t, "the revision of the check run", after.Record.Statuses, wantPending)
}

// startRevisions makes the revisions stream as the hub declares it and Dispatch's durable on it,
// as no serving process makes either, and starts store's revision loop sending on it
// (cistore.StartRevisionLoop). The test's end stops the loop.
func startRevisions(t *testing.T, client *bus.Client, store *cistore.Store) jetstream.Consumer {
	t.Helper()
	js, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{Name: cievidence.RevisionsStream, Subjects: []string{cievidence.RevisionsSubjects},
		Retention: jetstream.InterestPolicy, Discard: jetstream.DiscardNew, Duplicates: 2 * time.Minute, MaxBytes: 8 << 20,
		Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	durable, err := js.CreateOrUpdateConsumer(testnats.Context(t), cievidence.RevisionsStream, jetstream.ConsumerConfig{
		Durable: cievidence.DispatchDurable, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: cievidence.RevisionsSubjects,
	})
	if err != nil {
		t.Fatalf("make Dispatch's durable: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	loop, err := cistore.StartRevisionLoop(ctx, store, cistore.RevisionLoopConfig{Revisions: js, Send: true})
	if err != nil {
		cancel()
		t.Fatalf("start the revision loop: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the revision loop to stop", loop.Done())
	})
	return durable
}

// evidenceSeq is the sequence of head's evidence record as the stream's leader holds it, which
// fails the test where the bucket holds no record of head.
func evidenceSeq(t *testing.T, writer *cistore.Writer, head cievidence.Head) uint64 {
	t.Helper()
	seq, err := writer.EvidenceSeq(testwait.Context(t), head)
	if err != nil || seq == 0 {
		t.Fatalf("the evidence record of %s is at %d (%v), want a record", head, seq, err)
	}
	return seq
}

// revisionAt takes the revisions durable delivers, each decoded as a reader decodes it
// (cievidence.DecodeRevision) and acknowledged, until one carries head's record at seq, and answers
// it. A revision of another head or past seq fails the test.
func revisionAt(t *testing.T, durable jetstream.Consumer, head cievidence.Head, seq uint64) cievidence.Revision {
	t.Helper()
	for {
		batch, err := durable.Fetch(1, jetstream.FetchContext(testwait.Context(t)))
		if err != nil {
			t.Fatalf("pull Dispatch's durable: %v", err)
		}
		for msg := range batch.Messages() {
			revision, err := cievidence.DecodeRevision(msg.Subject(), msg.Data())
			if err != nil {
				t.Fatalf("the durable took a message that is no revision: %v", err)
			}
			if err := msg.DoubleAck(testwait.Context(t)); err != nil {
				t.Fatalf("acknowledge %s: %v", msg.Subject(), err)
			}
			if revision.Head() != head || revision.Seq > seq {
				t.Fatalf("the durable took the revision %d of %s, waiting for the revision %d of %s", revision.Seq, revision.Head(), seq, head)
			}
			if revision.Seq == seq {
				return revision
			}
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("pull Dispatch's durable: %v", err)
		}
	}
}

// requireStatuses fails the test unless statuses is want alone, its created_at the same moment.
func requireStatuses(t *testing.T, what string, statuses []cievidence.Status, want cievidence.Status) {
	t.Helper()
	if len(statuses) != 1 {
		t.Fatalf("%s carries the statuses %+v, want %+v alone", what, statuses, want)
	}
	got := statuses[0]
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("%s carries a status created at %s, want %s", what, got.CreatedAt, want.CreatedAt)
	}
	got.CreatedAt = want.CreatedAt
	if got != want {
		t.Fatalf("%s carries the status %+v, want %+v", what, got, want)
	}
}
