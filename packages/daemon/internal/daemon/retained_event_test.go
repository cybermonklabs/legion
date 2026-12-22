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
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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

// detailDispatch answers IssueRow with each issue's row as Dispatch shows it: in todo, handed
// to Legion, at sequence seq, on its resolved repository, or, once withdrawn, moved to backlog with
// the label off at the next sequence. It refuses the first failures reads with Dispatch's trouble,
// and counts the reads. It answers the read-back of each event a row shelved before it published
// it (events), and fails the test for any other, as outboxDispatch does.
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
				AckWait: hangGuardAckWait(t), Logger: quietLogger(), ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
				ReadDispatchLog: dispatchtest.NoStoredEventLogReader(t, "the retained event's consumers"),
				RepairGitHub:    githubtest.NoCoverageRepair(t, "the retained event's consumers")}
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

// A retained event of an issue the daemon has not recorded is applied with the repository
// Dispatch resolves for it now, read from the issue's row, and with the event's own actor. A
// read Dispatch fails leaves the event unapplied and retried, and the retry applies the issue as
// that row shows it, at its sequence; it is never applied with no repository, and never
// dropped for the boot snapshot to stand in for.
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
	// The consumers below read the event back from the fake, which serves the event the row shelves
	// before it publishes it and fails t for any other.
	client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{"LEGION-301": "acme/widgets"}, seq: 4, failures: 1}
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
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
		ReadDispatchLog: dispatchtest.NoStoredEventLogReader(t, "the retained event's consumers"),
		RepairGitHub:    githubtest.NoCoverageRepair(t, "the retained event's consumers")})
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
		if err := <-done; err != nil {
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

// An admission event whose apply fails is delivered again behind the issue's newer events, as one
// whose preparation failed is. A person who withdrew the issue in between (backlog, the label off)
// is not overruled: the redelivery is applied as Dispatch now shows the issue, which records
// nothing, whatever failed before.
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
	// The consumers below read the event back from the fake, which serves the event the row shelves
	// before it publishes it and fails t for any other.
	client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{"LEGION-310": "acme/widgets"}, seq: 5}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@main"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	// The first apply fails, as a database error would, while the person withdraws the issue; each
	// apply's fact is kept.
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
	// AckWait is a hang guard, not the subject, for the reason of the row above: it bounds the
	// preparation's store read of the issue's record (recordOf), so at 1 s whether the row's
	// preparations were cut was the machine's to decide. hangGuardAckWait is longer than the
	// row's wait.
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
		ReadDispatchLog: dispatchtest.NoStoredEventLogReader(t, "the retained event's consumers"),
		RepairGitHub:    githubtest.NoCoverageRepair(t, "the retained event's consumers")})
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
			<-done
		}
	})
	testwait.Eventually(t, "the event applied again after its failed apply", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(applied) >= 2
	})
	// Stopping the consumer waits for the redelivery's transaction to end.
	cancel()
	if err := <-done; err != nil {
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
