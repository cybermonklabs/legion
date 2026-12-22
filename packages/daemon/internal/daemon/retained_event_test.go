package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// detailDispatch answers IssueRow with the repository Dispatch resolves and counts the reads.
// It answers the read-back of each event a row shelved before it published it (events), and
// fails the test for any other, as outboxDispatch does.
type detailDispatch struct {
	outboxDispatch
	mu       sync.Mutex
	resolved map[string]string
	reads    int
	events   shelvedEvents
}

func (d *detailDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	return dispatch.Issue{Key: key, Status: "todo", Title: key, Rank: "A", HandedOver: true, ResolvedRepo: d.resolved[key]}, nil
}

func (d *detailDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.events.readOr(ctx, key, id, d.outboxDispatch.IssueEvent)
}

func (d *detailDispatch) readCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

// retainedIssueEnvelope is Dispatch's issue event id of key at seq as JetStream retains it, under
// the event id dispatch-<id>: written before Dispatch resolved repositories (resolvedRepo nil omits
// the field) or after it (the field set). A row shelves its event in its fake Dispatch
// (shelvedEvents.shelve) before it publishes it, as Dispatch stores an event before it publishes
// it.
func retainedIssueEnvelope(t *testing.T, key string, id, seq int64, status string, actor map[string]string, resolvedRepo *string) []byte {
	t.Helper()
	issue := map[string]any{"key": key, "status": status, "title": key, "rank": "A", "parent": nil, "labels": []string{"legion"}}
	if resolvedRepo != nil {
		issue["resolved_repo"] = *resolvedRepo
	}
	event, err := json.Marshal(map[string]any{"id": id, "issue_key": key, "seq": seq, "type": "issue.updated", "actor": actor, "notify": true, "payload": issue})
	if err != nil {
		t.Fatal(err)
	}
	eventID := fmt.Sprintf("dispatch-%d", id)
	envelope, err := json.Marshal(map[string]any{"event_id": eventID, "source": "dispatch", "source_event_id": fmt.Sprint(id), "topic": "issue",
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": "retained event", "payload": string(event), "trace_id": "retained"})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

// An event JetStream retained from before the Dispatch upgrade carries no resolved_repo, and keeps
// its actor: a session writing backlog on an admitted root is refused by the workflow's session
// fence whether its event names the repository or not. Neither event is terminated, so the boot
// snapshot admission holds behind it never stands in for the event's own, actor-bearing write. The
// daemon's preparation fills a recorded issue's missing repository from its record.
func TestARetainedEventKeepsTheSessionFenceOfItsActor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		retained bool
		prepared bool
	}{
		{"an event that names the repository", false, false},
		{"a retained event, applied from the record", true, false},
		{"a retained event, prepared by the daemon", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := record.Issue{Key: "LEGION-300", Tree: "LEGION-300", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "A", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true, LastDispatchSeq: 1}
			if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, root, phase.Planning); err != nil {
					return err
				}
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()}); err != nil {
					return err
				}
				// The tree runs, which its open lifecycle is what says (record.TreeLive): without
				// it admission would find a root at a running status with no tree of it running
				// and take it out (admit's unslotted), which is not the fence this test is about.
				return openTreeTx(ctx, tx, "LEGION", root.Tree)
			}); err != nil {
				t.Fatal(err)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			conn := testnats.Connect(t, workflowNATS(t))
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			// The consumers below read the event back from the fake, which serves the event the row
			// shelves before it publishes it and fails t for any other.
			client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{root.Key: "acme/gadgets"}}
			// AckWait is a hang guard, not the subject: the daemon's preparation reads the
			// issue's record from the store (prepareRepository, recordOf), and AckWait bounds that
			// read. At 1 s a read a loaded runner made slower was cut and its event naked, here
			// with the default 30 s NakDelay, so whether the event applied inside the row's wait
			// was the machine's to decide. hangGuardAckWait is longer than that wait.
			spec := intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
				AckWait: hangGuardAckWait(t), Logger: quietLogger(), ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent}
			if tc.prepared {
				w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: newRepositories("LEGION", ghrepo.Renames{})}
				spec.PrepareRepository = w.prepareRepository
			}
			consumers, err := intake.OpenConsumers(ctx, js, pool, spec)
			if err != nil {
				t.Fatal(err)
			}
			var resolved *string
			if !tc.retained {
				repo := "acme/widgets"
				resolved = &repo
			}
			ack, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-300.issue.updated",
				client.events.shelve(t, retainedIssueEnvelope(t, root.Key, 102, 2, "backlog", map[string]string{"kind": "session", "id": "outside-session"}, resolved)))
			if err != nil {
				t.Fatal(err)
			}
			reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{{Key: root.Key, Title: root.Title, Rank: "A", Status: "backlog", LastSeq: 2, HandedOver: true,
				ResolvedRepo: "acme/widgets"}}, int64(ack.Sequence), intake.DispatchConsumerPosition{})
			if !admission.Held() {
				t.Fatal("the boot summary is not held behind the retained event")
			}
			run, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- consumers.Run(run, engine, admission) }()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			var position intake.DispatchConsumerPosition
			testwait.Eventually(t, "the event is applied", func() bool {
				var err error
				position, err = consumers.DispatchPosition(ctx)
				return err == nil && position.Idle
			})
			if _, err := intake.ApplyFact(ctx, pool, "test", "release", position, engine, admission); err != nil {
				t.Fatal(err)
			}
			var got *record.Issue
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = records.Issue(ctx, tx, root.Key)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got.Status != root.Status || got.Phase != root.Phase || got.LingerUntil != nil || got.Repo != "acme/widgets" {
				t.Fatalf("after the session's backlog: status %s, phase %s, linger %v, repo %s; want the root running on acme/widgets",
					got.Status, got.Phase, got.LingerUntil, got.Repo)
			}
			if reads := client.readCount(); reads != 0 {
				t.Fatalf("Dispatch was read %d times for a recorded issue, want none", reads)
			}
		})
	}
}

// A retained event of an unrecorded issue cannot be prepared while Dispatch is unavailable.
// Its first failure terminates that delivery. A fresh publication after recovery still reads
// the missing repository from Dispatch and applies the issue at its own sequence.
func TestARetainedEventOfAnUnrecordedIssueReadsItsRepositoryFromDispatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	const key = "LEGION-301"
	var unavailable atomic.Bool
	var failedReads atomic.Int32
	unavailable.Store(true)
	board, client := retainedIssueHTTP(t, key, 4, func() bool {
		if !unavailable.Load() {
			return false
		}
		failedReads.Add(1)
		return true
	})
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@release/v7.1"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	// AckWait is a hang guard, not the subject: it bounds the whole preparation, the store read of
	// the issue's record (recordOf) and the Dispatch read this row counts among them, so at 1 s a
	// preparation a loaded runner made slower was cut, naked and prepared again, and could read
	// Dispatch once more than the failed read and its retry the row counts. hangGuardAckWait is
	// longer than the row's wait.
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent})
	if err != nil {
		t.Fatal(err)
	}
	settlements := subscribeDispatchSettlements(t, js, "LEGION")
	publish := retainedIssuePublication(t, js, board, key, 103,
		retainedIssueEnvelope(t, key, 103, 4, "todo", map[string]string{"kind": "user", "id": "a-person"}, nil))
	first := publish()
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, engine, admission) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	requireDroppedDispatchDelivery(t, settlements, pool, "LEGION", first)
	if failed, reads := failedReads.Load(), board.idReadsOf(103); failed != 1 || len(reads) != 1 || reads[0].Issue != key {
		t.Fatalf("first delivery read back %v and got %d failed issue row reads; want one of each for %s", reads, failed, key)
	}
	if got := retainedIssueRecord(t, pool, records, key); got != nil {
		t.Fatalf("the failed preparation recorded %+v; want no issue", got)
	}

	unavailable.Store(false)
	fresh := publish()
	if fresh <= first {
		t.Fatalf("publication after Dispatch recovered has stream sequence %d; want a fresh message after %d", fresh, first)
	}
	dispatchHandled(t, js, "LEGION", fresh)
	got := retainedIssueRecord(t, pool, records, key)
	if got == nil {
		t.Fatal("the fresh publication did not record the issue")
	}
	if got.Repo != "acme/widgets" || got.DefaultBranch != "release/v7.1" || got.LastDispatchSeq != 4 {
		t.Fatalf("recorded %s on %s@%s at seq %d, want acme/widgets@release/v7.1 at the event's sequence 4", got.Key, got.Repo, got.DefaultBranch, got.LastDispatchSeq)
	}
	if reads := board.idReadsOf(103); len(reads) != 2 || reads[1].Issue != key {
		t.Fatalf("event read-backs = %v; want one for each publication of %s", reads, key)
	}
	if reads := board.pathReads("/api/v2/issues/" + key); reads != 1 {
		t.Fatalf("Dispatch got %d successful issue row reads; want one after recovery", reads)
	}
}

// A failed apply of an unrecorded admission terminates that delivery. When a person withdraws
// the issue and the old admission is explicitly published again, preparation must use the
// current backlog row, not the old admission. Nothing is recorded.
func TestAnAdmissionWhoseApplyFailedIsAppliedAsDispatchNowShowsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	const key = "LEGION-310"
	board, client := retainedIssueHTTP(t, key, 5, nil)
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@main"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	// Fail the first admission transaction as a database error would, after it reads Dispatch.
	var mu sync.Mutex
	var applied []intake.DispatchIssue
	failOnce := applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		issue, ok := fact.(intake.DispatchIssue)
		if !ok || issue.Key != key {
			return intake.Result{}, nil
		}
		mu.Lock()
		defer mu.Unlock()
		applied = append(applied, issue)
		if len(applied) == 1 {
			return intake.Result{}, errors.New("the database is restarting")
		}
		return intake.Result{}, nil
	})
	appliedFact := func(count int) intake.DispatchIssue {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(applied) != count {
			t.Fatalf("the admission reached apply %d times; want %d", len(applied), count)
		}
		return applied[count-1]
	}
	// AckWait is a hang guard, not the subject, for the reason of the row above: it bounds the
	// preparation's store read of the issue's record (recordOf), so at 1 s whether the row's
	// preparations were cut was the machine's to decide. hangGuardAckWait is longer than the
	// row's wait.
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent})
	if err != nil {
		t.Fatal(err)
	}
	settlements := subscribeDispatchSettlements(t, js, "LEGION")
	resolved := "acme/widgets"
	publish := retainedIssuePublication(t, js, board, key, 110,
		retainedIssueEnvelope(t, key, 110, 5, "todo", map[string]string{"kind": "user", "id": "a-person"}, &resolved))
	first := publish()
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, failOnce, engine, admission) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	requireDroppedDispatchDelivery(t, settlements, pool, "LEGION", first)
	initial := appliedFact(1)
	if initial.Status != "todo" || !initial.HandedOver || initial.Seq != 5 {
		t.Fatalf("the failed apply saw %s handed over %t at seq %d; want the original admission at seq 5", initial.Status, initial.HandedOver, initial.Seq)
	}
	if reads := board.idReadsOf(110); len(reads) != 1 || reads[0].Issue != key {
		t.Fatalf("first delivery read back %v; want one event read for %s before apply failed", reads, key)
	}
	if reads := board.pathReads("/api/v2/issues/" + key); reads != 1 {
		t.Fatalf("Dispatch got %d issue row reads before apply failed; want one", reads)
	}
	if got := retainedIssueRecord(t, pool, records, key); got != nil {
		t.Fatalf("the failed apply recorded %+v; want no issue", got)
	}

	board.place(key, "backlog", "", false)
	board.sequence(key, "A", 6)
	fresh := publish()
	if fresh <= first {
		t.Fatalf("publication after the person withdrew the issue has stream sequence %d; want a fresh message after %d", fresh, first)
	}
	dispatchHandled(t, js, "LEGION", fresh)
	again := appliedFact(2)
	if again.Status != "backlog" || again.HandedOver || again.Seq != 6 {
		t.Fatalf("the fresh delivery applied %s handed over %t at seq %d, want backlog, the label off, at seq 6, as Dispatch now shows it", again.Status, again.HandedOver, again.Seq)
	}
	if reads := board.idReadsOf(110); len(reads) != 2 || reads[1].Issue != key {
		t.Fatalf("event read-backs = %v; want one for each publication of %s", reads, key)
	}
	if reads := board.pathReads("/api/v2/issues/" + key); reads != 2 {
		t.Fatalf("Dispatch got %d issue row reads; want one before each apply", reads)
	}
	var appliedMarker bool
	if err := pool.QueryRow(testwait.Context(t), `select exists (
		select 1 from processed_events where source = 'dispatch' and event_id = 'dispatch-110'
	)`).Scan(&appliedMarker); err != nil {
		t.Fatalf("read the fresh delivery's processed marker: %v", err)
	}
	if !appliedMarker {
		t.Fatal("the fresh delivery did not commit the withdrawn issue's observation")
	}
	if got := retainedIssueRecord(t, pool, records, key); got != nil {
		t.Fatalf("LEGION-310 = %s %s, want nothing recorded: the person withdrew it before its event was applied", got.Status, got.Phase)
	}
}

// retainedIssueHTTP serves the stored event and current issue row through the real Dispatch client.
func retainedIssueHTTP(t *testing.T, key string, seq int64, unavailable func() bool) (*liveDispatch, *dispatch.HTTPClient) {
	t.Helper()
	board := &liveDispatch{t: t, project: "LEGION", issues: map[string]liveDispatchIssue{}, readPaths: map[string]int{}}
	board.show(key, "todo")
	board.sequence(key, "A", seq)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unavailable != nil && r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+key &&
			r.URL.RawQuery == "exclude=artifacts" && unavailable() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"code":"SERVICE_UNAVAILABLE","error":"Dispatch is restarting"}`)
			return
		}
		board.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return board, dispatch.New(server.URL, transport)
}

// retainedIssuePublication stores the old event once. Each call publishes a new JetStream
// message bearing the same Dispatch event ID, not a redelivery of the first stream message.
func retainedIssuePublication(t *testing.T, js jetstream.JetStream, board *liveDispatch, key string, id int64, envelope []byte) func() uint64 {
	t.Helper()
	var wire struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(envelope, &wire); err != nil {
		t.Fatalf("decode the retained envelope: %v", err)
	}
	board.storeEvent(key, id, json.RawMessage(wire.Payload))
	return func() uint64 {
		t.Helper()
		ack, err := js.Publish(testwait.Context(t), "notifications.dispatch.issue."+key+".issue.updated", envelope)
		if err != nil {
			t.Fatalf("publish the retained event for %s: %v", key, err)
		}
		return ack.Sequence
	}
}

func retainedIssueRecord(t *testing.T, pool *store.Pool, records record.Store, key string) *record.Issue {
	t.Helper()
	var issue *record.Issue
	if err := store.Transact(testwait.Context(t), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = records.Issue(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read the Legion record of %s: %v", key, err)
	}
	return issue
}

func subscribeDispatchSettlements(t *testing.T, js jetstream.JetStream, project string) *nats.Subscription {
	t.Helper()
	conn := js.Conn()
	advisory, err := conn.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.*.ENVOY_NOTIFICATIONS.legion-go-" + project + "-dispatch")
	if err != nil {
		t.Fatalf("subscribe to Dispatch settlement advisories: %v", err)
	}
	t.Cleanup(func() { _ = advisory.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the settlement subscription: %v", err)
	}
	return advisory
}

// Term and Ack both advance the floor. Only the broker's Term advisory proves the failed
// message was terminated, and its delivery count distinguishes dropping it from giving up later.
func requireDroppedDispatchDelivery(t *testing.T, advisory *nats.Subscription, pool *store.Pool, project string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	report, err := advisory.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("read the broker's Term or Nak advisory for stream message %d: %v", seq, err)
	}
	var settlement struct {
		StreamSeq  uint64 `json:"stream_seq"`
		Deliveries uint64 `json:"deliveries"`
	}
	if err := json.Unmarshal(report.Data, &settlement); err != nil {
		t.Fatalf("decode the broker settlement advisory: %v", err)
	}
	consumer := "legion-go-" + project + "-dispatch"
	want := "$JS.EVENT.ADVISORY.CONSUMER.MSG_TERMINATED.ENVOY_NOTIFICATIONS." + consumer
	if report.Subject != want || settlement.StreamSeq != seq || settlement.Deliveries != 1 {
		t.Fatalf("broker reported %s for stream message %d after %d deliveries; want %s for %d on delivery 1",
			report.Subject, settlement.StreamSeq, settlement.Deliveries, want, seq)
	}
	var failure, notice bool
	if err := pool.QueryRow(ctx, `select
		exists (select 1 from intake_failures where consumer = $1 and stream_seq = $2),
		exists (select 1 from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'event-given-up')
			or exists (select 1 from processed_events where source = 'intake-given-up-notice')`,
		consumer, int64(seq)).Scan(&failure, &notice); err != nil {
		t.Fatalf("read failure and notice records for stream message %d: %v", seq, err)
	}
	if failure || notice {
		t.Fatalf("first termination of stream message %d left an intake failure row (%t) or a give-up notice (%t); want neither", seq, failure, notice)
	}
}

// hangGuardAckWait is the AckWait of a test's intake consumers whose preparation reads the store:
// a hang guard that only a hung read reaches. It is longer than a row's own wait for the event's
// effect, testwait.Eventually, which gives up at the end of its span, testwait.DefaultSpan, or 30 s
// before the test binary's deadline when that is sooner: it is all that is left of that deadline,
// and twice testwait.DefaultSpan under -timeout 0, which sets no deadline. So a read that hangs
// fails the row by the row's own line, naming what it waited for, while the read is still held,
// and never by the guard cutting the read and a nak bringing the event back.
func hangGuardAckWait(t *testing.T) time.Duration {
	deadline, bounded := t.Deadline()
	if !bounded {
		return 2 * testwait.DefaultSpan
	}
	return time.Until(deadline)
}

// applyFunc is an intake.Handler of one function.
type applyFunc func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error)

func (f applyFunc) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return f(ctx, tx, fact)
}
