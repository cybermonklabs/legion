package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

type detailDispatch struct {
	outboxDispatch
	mu        sync.Mutex
	resolved  map[string]string
	seq       int64
	failures  int
	reads     int
	withdrawn atomic.Bool
	events    shelvedEvents
}

func (d *detailDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	if d.failures > 0 {
		d.failures--
		return dispatch.Issue{}, errors.New("Dispatch is restarting")
	}
	if d.withdrawn.Load() {
		return dispatch.Issue{Key: key, Status: "backlog", Title: key, Rank: "A", ResolvedRepo: d.resolved[key], LastSeq: d.seq + 1}, nil
	}
	return dispatch.Issue{Key: key, Status: "todo", Title: key, Rank: "A", HandedOver: true, ResolvedRepo: d.resolved[key], LastSeq: d.seq}, nil
}

func (d *detailDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.events.readOr(ctx, key, id, d.outboxDispatch.IssueEvent)
}

func (d *detailDispatch) readCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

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

func TestARetainedSessionBacklogIsAppliedWithoutAReversal(t *testing.T) {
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
			client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{root.Key: "acme/gadgets"}}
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
			const eventID = 102
			ack, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-300.issue.updated",
				client.events.shelve(t, retainedIssueEnvelope(t, root.Key, eventID, 2, "backlog", map[string]string{"kind": "session", "id": "outside-session"}, resolved)))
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
				if err := testwait.Receive(t, "the consumers to return after the cancel", done); err != nil {
					t.Error(err)
				}
			})
			var position intake.DispatchConsumerPosition
			testwait.Eventually(t, "the Dispatch consumer to become idle", func() bool {
				var err error
				position, err = consumers.DispatchPosition(ctx)
				return err == nil && position.Idle
			})
			if _, err := intake.ApplyFact(ctx, pool, "test", "release", position, engine, admission); err != nil {
				t.Fatal(err)
			}
			var got *record.Issue
			var reversals map[string]bool
			var replayed bool
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = records.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				replayed, err = records.Processed(ctx, tx, "dispatch", intake.DispatchEventID(eventID))
				if err != nil {
					return err
				}
				reversals, err = record.ReassertedStatuses(ctx, records, tx, root.Key)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !replayed {
				t.Fatal("the retained Dispatch event has no applied receipt; the boot summary alone cannot prove replay")
			}
			if len(reversals) != 0 {
				t.Fatalf("after the session's backlog: queued status reversals %v, want none", reversals)
			}
			if got.Status != "backlog" || got.Phase != phase.Done || got.LingerUntil == nil || got.Repo != "acme/widgets" {
				t.Fatalf("after the session's backlog: status %s, phase %s, linger %v, repo %s; want backlog, done, a linger deadline and acme/widgets",
					got.Status, got.Phase, got.LingerUntil, got.Repo)
			}
			if reads := client.readCount(); reads != 0 {
				t.Fatalf("Dispatch was read %d times for a recorded issue, want none", reads)
			}
		})
	}
}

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
	client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{"LEGION-301": "acme/widgets"}, seq: 4, failures: 1}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@release/v7.1"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-301.issue.updated",
		client.events.shelve(t, retainedIssueEnvelope(t, "LEGION-301", 103, 4, "todo", map[string]string{"kind": "user", "id": "a-person"}, nil))); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, engine, admission) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the consumers to return after the cancel", done); err != nil {
			t.Error(err)
		}
	})
	var got *record.Issue
	testwait.Eventually(t, "the retained event records its issue", func() bool {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got, err = records.Issue(ctx, tx, "LEGION-301")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got != nil
	})
	if got.Repo != "acme/widgets" || got.DefaultBranch != "release/v7.1" || got.LastDispatchSeq != 4 {
		t.Fatalf("recorded %s on %s@%s at seq %d, want acme/widgets@release/v7.1 at the event's sequence 4", got.Key, got.Repo, got.DefaultBranch, got.LastDispatchSeq)
	}
	if reads := client.readCount(); reads != 2 {
		t.Fatalf("Dispatch was read %d times, want the failed read and its retry", reads)
	}
}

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
	client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{"LEGION-310": "acme/widgets"}, seq: 5}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@main"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	var mu sync.Mutex
	var applied []intake.DispatchIssue
	failOnce := applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		issue, _ := fact.(intake.DispatchIssue)
		mu.Lock()
		defer mu.Unlock()
		applied = append(applied, issue)
		if len(applied) == 1 {
			client.withdrawn.Store(true)
			return intake.Result{}, errors.New("the database is restarting")
		}
		return intake.Result{}, nil
	})
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent})
	if err != nil {
		t.Fatal(err)
	}
	resolved := "acme/widgets"
	if _, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-310.issue.updated",
		client.events.shelve(t, retainedIssueEnvelope(t, "LEGION-310", 110, 5, "todo", map[string]string{"kind": "user", "id": "a-person"}, &resolved))); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, failOnce, engine, admission) }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			cancel()
			testwait.Receive(t, "the consumers to return after the cancel", done)
		}
	})
	testwait.Eventually(t, "the event applied again after its failed apply", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(applied) >= 2
	})
	cancel()
	if err := testwait.Receive(t, "the consumers to return after the cancel", done); err != nil {
		t.Fatal(err)
	}
	stopped = true
	mu.Lock()
	again := applied[1]
	mu.Unlock()
	if again.Status != "backlog" || again.HandedOver || again.Seq != 6 {
		t.Fatalf("the redelivery applied %s handed over %t at seq %d, want backlog, the label off, at seq 6, as Dispatch now shows it", again.Status, again.HandedOver, again.Seq)
	}
	var got *record.Issue
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = records.Issue(ctx, tx, "LEGION-310")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("LEGION-310 = %s %s, want nothing recorded: the person withdrew it before its event was applied", got.Status, got.Phase)
	}
}

func hangGuardAckWait(t *testing.T) time.Duration {
	deadline, bounded := t.Deadline()
	if !bounded {
		return 2 * testwait.DefaultSpan
	}
	return time.Until(deadline)
}

type applyFunc func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error)

func (f applyFunc) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return f(ctx, tx, fact)
}
