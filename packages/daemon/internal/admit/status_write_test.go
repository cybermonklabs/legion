package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestADispatchDepartureOfARunningRootStartsItsLinger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status string
		actor  string
	}{
		{status: "done"},
		{status: "backlog", actor: "ses-controller"},
		{status: "icebox", actor: "ses-operator"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedSlotted(t, pool, "LEGION-1", "A")
			seedSlotted(t, pool, "LEGION-9", "Z")
			inTx(t, pool, func(tx pgx.Tx) {
				records, ctx := record.NewStore(), context.Background()
				root, err := records.Issue(ctx, tx, "LEGION-1")
				if err != nil {
					t.Fatalf("read root: %v", err)
				}
				root.Phase, root.Status, root.DispatchStatus, root.LastDispatchSeq = phase.Merging, "retro", "retro", 1
				if err := seedPut(ctx, tx, records, *root); err != nil {
					t.Fatalf("put root: %v", err)
				}
				for _, c := range []struct{ token, tree, issue, role, session string }{
					{"legion-legion-legion-1-implementer", "LEGION-1", "LEGION-1", "implementer", "ses-impl"},
					{"legion-legion-legion-1-architect", "LEGION-1", "LEGION-1", "architect", "ses-arch"},
					{"legion-legion-legion-9-implementer", "LEGION-9", "LEGION-9", "implementer", "ses-other"},
				} {
					if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
						launch_failures, prompt_failures, prompt_retires, uncertain_streak)
						values ($1, 'legion', $2, $3, $4, 1, $5, '/tmp/impl.jsonl', 'working', 0, 0, 0, 0)`, c.token, c.tree, c.issue, c.role, c.session); err != nil {
						t.Fatalf("put claim: %v", err)
					}
				}
			})

			kind := "issue.updated"
			if tc.status == record.DoneStatus {
				kind = "issue.closed"
			}
			apply(t, pool, admission, "dispatch-departure", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: kind,
				Status: tc.status, Title: "LEGION-1", Rank: "A", HandedOver: true, ActorSession: tc.actor, StatusChanged: true}, engine)
			got := issue(t, pool, "LEGION-1")
			if got.Phase != phase.Done || got.Status != tc.status || got.LingerUntil == nil || got.LastDispatchSeq != 2 {
				t.Fatalf("root after Dispatch moved it to %s = %#v; want phase done, lingering, at sequence 2", tc.status, got)
			}
			rows := rowsFor(effects(t, pool), "LEGION-1")
			if writes := payloadsOf[record.StatusWrite](rows); len(writes) != 0 {
				t.Fatalf("queued status writes = %+v; want none after the Dispatch departure", writes)
			}
			for _, notice := range payloadsOf[record.Notice](rows) {
				if notice.Kind == "status-reasserted" {
					t.Fatalf("unexpected status reassertion notice %+v", notice)
				}
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-9", Index: 1, AdmittedAt: fixedNow}})
		})
	}
}

func TestADispatchMoveWhileWaitingOrLingering(t *testing.T) {
	t.Parallel()
	until := fixedNow.Add(time.Hour)
	parent := "LEGION-1"
	for _, tc := range []struct {
		name   string
		issues []record.Issue
		slots  []string
		key    string
		status string
		taken  func(t *testing.T, pool *pgxpool.Pool)
		// neverMerged are the closed issues a person confirmed never merged (D17): a todo on a
		// closed issue with no merge in its record runs as today only on that confirmation.
		neverMerged []string
	}{
		{name: "a running tree's child parked", key: "LEGION-2", status: "backlog",
			issues: []record.Issue{
				{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1},
				{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-2", Tree: "LEGION-1", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1},
			},
			slots: []string{"LEGION-1"},
			taken: func(t *testing.T, pool *pgxpool.Pool) {
				if got := issue(t, pool, "LEGION-2"); got.Phase != phase.Done || got.Status != "backlog" {
					t.Fatalf("child after a person's backlog = %#v, want it parked", got)
				}
			}},
		{name: "a root waiting for its slot parked", key: "LEGION-5", status: "backlog",
			issues: []record.Issue{
				{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1},
				{Key: "LEGION-5", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-5", Tree: "LEGION-5", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1},
			},
			slots: []string{"LEGION-1"},
			taken: func(t *testing.T, pool *pgxpool.Pool) { assertWaiting(t, pool, nil) }},
		{name: "a lingering root set back to todo", key: "LEGION-5", status: "todo",
			issues: []record.Issue{
				{Key: "LEGION-5", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-5", Tree: "LEGION-5", Phase: phase.Done, Generation: 1, Status: "done", Rank: "B", HandedOver: true, LingerUntil: &until, LastDispatchSeq: 1},
			},
			neverMerged: []string{"LEGION-5"},
			taken: func(t *testing.T, pool *pgxpool.Pool) {
				if got := issue(t, pool, "LEGION-5"); got.Generation != 2 || got.LingerUntil != nil {
					t.Fatalf("lingering root after a person's todo = %#v, want it re-admitted at generation 2", got)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				issues  []record.Issue
				slots   []record.Slot
				effects []effect
			}
			write := func(actor string) (*pgxpool.Pool, result) {
				pool := migratedPool(t)
				admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
				engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
				for _, seeded := range tc.issues {
					putIssue(t, pool, seeded)
				}
				confirmNeverMerged(t, pool, tc.neverMerged...)
				inTx(t, pool, func(tx pgx.Tx) {
					for i, key := range tc.slots {
						if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: key, Index: i, AdmittedAt: fixedNow}); err != nil {
							t.Fatalf("seed slot: %v", err)
						}
					}
				})
				apply(t, pool, admission, "written", intake.DispatchIssue{Key: tc.key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: tc.status, Title: tc.key,
					Parent: deref(tc.issues[len(tc.issues)-1].Parent), Rank: "B", HandedOver: true, ActorSession: actor}, engine)
				var got result
				for _, seeded := range tc.issues {
					got.issues = append(got.issues, withoutMovement(issue(t, pool, seeded.Key)))
				}
				got.slots, got.effects = slots(t, pool), effects(t, pool)
				return pool, got
			}
			personPool, person := write("")
			tc.taken(t, personPool)
			_, sessionActor := write("ses-outsider")
			if !reflect.DeepEqual(sessionActor, person) {
				t.Fatalf("the Dispatch %s on %s from a session = %+v; want %+v", tc.status, tc.key, sessionActor, person)
			}
		})
	}
}

// An edit can still show the previous Dispatch status while a phase write is in flight.
func TestOnlyAChangeFromTheStatusDispatchLastShowedIsAStatusWrite(t *testing.T) {
	t.Parallel()
	type step struct {
		actor, status, title  string
		daemon, statusChanged bool
	}
	inFlightWrite := record.OrdinaryStatusWrite("testing", "in_progress", "")
	inFlight := &inFlightWrite
	for _, tc := range []struct {
		name     string
		queued   *record.StatusWrite
		finished bool
		legacy   []record.StatusWrite
		steps    []step
		ends     bool
		rows     []record.StatusWrite
	}{
		{name: "rename while the phase write is queued", queued: inFlight,
			steps: []step{{actor: "ses-outsider", status: "in_progress", title: "renamed"}}, rows: []record.StatusWrite{*inFlight}},
		{name: "rename sent before the phase write landed but applied after it finished", queued: inFlight, finished: true,
			steps: []step{{actor: "ses-outsider", status: "in_progress", title: "renamed"}}},
		{name: "Dispatch parks while the phase write is queued", queued: inFlight,
			steps: []step{{actor: "ses-outsider", status: "backlog", title: "renamed", statusChanged: true}}, ends: true},
		{name: "Dispatch parks over two previously queued set-backs",
			legacy: []record.StatusWrite{record.ReassertStatusWrite("in_progress", "backlog", 1), record.ReassertStatusWrite("in_progress", "icebox", 2)},
			steps:  []step{{status: "backlog", title: "renamed", statusChanged: true}}, ends: true},
		{name: "Dispatch parks after the correction echoed and before its row finishes",
			legacy: []record.StatusWrite{record.ReassertStatusWrite("in_progress", "backlog", 1)},
			steps:  []step{{status: "in_progress", title: "LEGION-1", daemon: true, statusChanged: true}, {status: "backlog", title: "renamed", statusChanged: true}}, ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedSlotted(t, pool, "LEGION-1", "A")
			root := issue(t, pool, "LEGION-1")
			root.Status, root.DispatchStatus, root.LastDispatchSeq = "in_progress", "in_progress", 2
			firstSeq := int64(3)
			if tc.queued != nil {
				root.Phase, root.Status = phase.Testing, tc.queued.Status
			}
			if len(tc.legacy) > 0 {
				root.DispatchStatus = tc.legacy[len(tc.legacy)-1].ObservedStatus
			}
			putIssue(t, pool, root)
			inTx(t, pool, func(tx pgx.Tx) {
				if tc.queued != nil && !tc.finished {
					seedQueuedStatusWrite(t, tx, root.Key, *tc.queued)
				}
				for _, write := range tc.legacy {
					seedQueuedStatusWrite(t, tx, root.Key, write)
				}
			})

			for i, s := range tc.steps {
				seq := firstSeq + int64(i)
				apply(t, pool, admission, "event-"+strconv.FormatInt(seq, 10), intake.DispatchIssue{Key: root.Key, ResolvedRepo: root.Repo, Seq: seq,
					Type: "issue.updated", Title: s.title, Status: s.status, Rank: root.Rank, HandedOver: true,
					ActorSession: s.actor, DaemonActor: s.daemon, StatusChanged: s.statusChanged}, engine)
			}
			got := issue(t, pool, "LEGION-1")
			rows := payloadsOf[record.StatusWrite](rowsFor(effects(t, pool), root.Key))
			if !reflect.DeepEqual(rows, tc.rows) {
				t.Fatalf("queued status writes = %+v; want %+v", rows, tc.rows)
			}
			last := tc.steps[len(tc.steps)-1]
			if got.LastDispatchSeq != firstSeq+int64(len(tc.steps)-1) || got.Title != last.title || got.DispatchStatus != last.status {
				t.Fatalf("root = %#v; want the final Dispatch observation %+v", got, last)
			}
			if tc.ends {
				if got.Phase != phase.Done || got.Status != "backlog" || got.LingerUntil == nil {
					t.Fatalf("root after the Dispatch backlog = %#v; want it lingering at backlog", got)
				}
				assertSlots(t, pool, nil)
				return
			}
			if got.Phase != root.Phase || got.LingerUntil != nil || got.Status != root.Status {
				t.Fatalf("root after the edit = %#v; want phase %s and status %s kept, not lingering", got, root.Phase, root.Status)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func seedQueuedStatusWrite(t *testing.T, tx pgx.Tx, key string, write record.StatusWrite) {
	t.Helper()
	row, err := record.NewOutboxRow(key, write, fixedNow)
	if err != nil {
		t.Fatalf("build the queued status write: %v", err)
	}
	if err := record.NewStore().Enqueue(t.Context(), tx, row); err != nil {
		t.Fatalf("queue the status write: %v", err)
	}
}

// A delayed edit can still show the old status after the outbox has finished its correction.
func TestAnEditReachesTheSameOutcomeWhetherOrNotTheSetBackHasFinished(t *testing.T) {
	t.Parallel()
	for _, editor := range []struct{ name, actor string }{{"the outside session", "ses-outsider"}, {"a person", ""}} {
		t.Run("edited by "+editor.name, func(t *testing.T) {
			type outcome struct {
				root   record.Issue
				slots  []record.Slot
				writes []record.StatusWrite
			}
			run := func(finished bool) outcome {
				pool := migratedPool(t)
				admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
				seedSlotted(t, pool, "LEGION-1", "A")
				root := issue(t, pool, "LEGION-1")
				root.Status, root.DispatchStatus, root.LastDispatchSeq = "in_progress", "backlog", 3
				putIssue(t, pool, root)
				setBack := record.ReassertStatusWrite("in_progress", "backlog", 3)
				if !finished {
					inTx(t, pool, func(tx pgx.Tx) { seedQueuedStatusWrite(t, tx, root.Key, setBack) })
				}
				apply(t, pool, admission, "delayed-edit", intake.DispatchIssue{Key: root.Key, ResolvedRepo: root.Repo, Seq: 4, Type: "issue.updated",
					Status: "backlog", Title: "renamed", Rank: root.Rank, HandedOver: true, ActorSession: editor.actor}, admission.engine)
				return outcome{root: withoutMovement(issue(t, pool, root.Key)), slots: slots(t, pool),
					writes: payloadsOf[record.StatusWrite](rowsFor(effects(t, pool), root.Key))}
			}
			queued, finished := run(false), run(true)
			if queued.root.Phase != phase.Admitted || queued.root.LingerUntil != nil || queued.root.Status != "in_progress" ||
				queued.root.Title != "renamed" || queued.root.LastDispatchSeq != 4 {
				t.Fatalf("with the set-back queued, the edit left %+v; want the tree running at in_progress with the newer title and sequence", queued)
			}
			if want := []record.StatusWrite{record.ReassertStatusWrite("in_progress", "backlog", 3)}; !reflect.DeepEqual(queued.writes, want) || len(finished.writes) != 0 {
				t.Fatalf("queued status writes = %+v, finished status writes = %+v; want %+v and none", queued.writes, finished.writes, want)
			}
			queued.writes, finished.writes = nil, nil
			if !reflect.DeepEqual(finished, queued) {
				t.Fatalf("with the set-back finished, the edit left %+v; with it queued, %+v: want the same", finished, queued)
			}
		})
	}
}

// A person parks a tree the daemon has just admitted, while the promotion's in_progress is still on
// its way to Dispatch, and sets it back to todo: that todo changes Dispatch's status from the backlog
// before it, so it re-admits the tree, and the promotion's write, queued over the todo Dispatch showed
// then, does not land over the park.
func TestAParkAndATodoWhileThePromotionsWriteIsOnItsWayRunTheTreeAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	putIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-1", Tree: "LEGION-1", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	write := func(seq int64, status string) {
		apply(t, pool, admission, "person-"+strconv.FormatInt(seq, 10), intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: "LEGION-1", Rank: "A", HandedOver: true}, engine)
	}
	write(2, "todo")
	if got := issue(t, pool, "LEGION-1"); got.Status != "in_progress" || got.Generation != 1 {
		t.Fatalf("root after promotion = %#v, want generation 1 promoted to in_progress", got)
	}
	write(3, "backlog")
	write(4, "todo")
	got := issue(t, pool, "LEGION-1")
	if got.Generation != 2 || got.LingerUntil != nil || got.Phase != phase.Admitted {
		t.Fatalf("root after the park and todo = %#v, want generation 2 re-admitted and not lingering", got)
	}
	var writes []record.StatusWrite
	for _, effect := range effects(t, pool) {
		if payload, ok := effect.payload.(record.StatusWrite); ok {
			writes = append(writes, payload)
		}
	}
	if want := []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "todo", "")}; !reflect.DeepEqual(writes, want) {
		t.Fatalf("queued status writes %+v, want only the new generation's promotion %+v", writes, want)
	}
}
