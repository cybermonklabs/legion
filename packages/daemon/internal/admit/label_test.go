package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnUnrecordedRootInTriageWakesTheControllerWhenItCarriesTheLabel(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	apply(t, pool, admission, "created-unlabeled", intake.DispatchIssue{Key: "LEGION-300", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "triage", Title: "New", Rank: "A", HandedOver: false}, engineStub{})
	assertEffects(t, pool, nil)

	labeled := intake.DispatchIssue{Key: "LEGION-300", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "triage", Title: "New", Rank: "A", HandedOver: true}
	apply(t, pool, admission, "labeled", labeled, engineStub{})
	apply(t, pool, admission, "labeled", labeled, engineStub{})
	apply(t, pool, admission, "created-labeled", intake.DispatchIssue{Key: "LEGION-305", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "triage", Title: "Handed over at creation", Rank: "B", HandedOver: handed}, engineStub{})
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindControllerNotice, issue: "LEGION-300", payload: record.ControllerNotice{Kind: record.TriageNotice}},
		{kind: record.OutboxKindControllerNotice, issue: "LEGION-305", payload: record.ControllerNotice{Kind: record.TriageNotice}},
	})
	assertWaiting(t, pool, nil)
	if got := maybeIssue(t, pool, "LEGION-300"); got != nil {
		t.Fatalf("the root in triage was recorded: %#v", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonsLabelOnAnUnrecordedRootInTriageIsQueuedByTheDaemon(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))

	labelled := intake.DispatchIssue{Key: "LEGION-306", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "triage", Title: "Handed over by a person", Rank: "A", HandedOver: handed, LabelSetter: "user"}
	apply(t, pool, admission, "labelled-by-a-person", labelled, engineStub{})
	queued := []effect{
		{kind: record.OutboxKindDispatchStatus, issue: "LEGION-306", payload: record.PersonHandoverStatusWrite("todo", "triage")},
	}
	assertEffects(t, pool, queued)

	retitled := labelled
	retitled.Seq, retitled.Title = 3, "Retitled while the row is pending"
	apply(t, pool, admission, "retitled-by-a-person", retitled, engineStub{})
	apply(t, pool, admission, "redelivered-under-another-id", labelled, engineStub{})
	assertEffects(t, pool, queued)
	assertWaiting(t, pool, nil)
	if got := maybeIssue(t, pool, "LEGION-306"); got != nil {
		t.Fatalf("the root in triage was recorded: %#v", got)
	}
	if lines := personHandoverLines(t, &logged, "LEGION-306", "event"); lines != 1 {
		t.Fatalf("queued-a-person's-handover lines with source event = %d, want one; admission logged:\n%s", lines, logged.String())
	}
}

func personHandoverLines(t *testing.T, logged *bytes.Buffer, issue, source string) int {
	t.Helper()
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "admission: queued a person's handover" &&
			entry["issue"] == issue && entry["source"] == source {
			lines++
		}
	}
	return lines
}

func TestNoTriageWakeForAChildOrARecordedRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{"a child created in triage", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			apply(t, pool, admission, "child", intake.DispatchIssue{Key: "LEGION-301", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "triage", Title: "Child", Parent: "LEGION-300", Rank: "A", HandedOver: handed}, engineStub{})
		}},
		{"a recorded root set back to triage", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedWaiting(t, pool, "LEGION-302", "A")
			apply(t, pool, admission, "back", intake.DispatchIssue{Key: "LEGION-302", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "triage", Title: "waiting", Rank: "A", HandedOver: handed}, engineStub{})
		}},
		{"a child created in triage with a person's label", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			apply(t, pool, admission, "child", intake.DispatchIssue{Key: "LEGION-301", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "triage", Title: "Child", Parent: "LEGION-300", Rank: "A", HandedOver: handed, LabelSetter: "user"}, engineStub{})
		}},
		{"a recorded root a person set back to triage", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedWaiting(t, pool, "LEGION-302", "A")
			apply(t, pool, admission, "back", intake.DispatchIssue{Key: "LEGION-302", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "triage", Title: "waiting", Rank: "A", HandedOver: handed, LabelSetter: "user"}, engineStub{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			tc.run(t, pool, newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil))))
			assertEffects(t, pool, nil)
		})
	}
}

func TestAPersonsLabelQueuesATriageRootUnderAParentOfAnotherProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		parent string
		want   []effect
	}{
		{"a parent of another project", "OTHR-17", []effect{
			{kind: record.OutboxKindDispatchStatus, issue: "LEGION-307", payload: record.PersonHandoverStatusWrite("todo", "triage")},
		}},
		{"a parent of the same project", "LEGION-300", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

			apply(t, pool, admission, "labelled-by-a-person", intake.DispatchIssue{Key: "LEGION-307", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "triage",
				Title: "Handed over by a person", Parent: tc.parent, Rank: "A", HandedOver: handed, LabelSetter: "user"}, engineStub{})

			assertEffects(t, pool, tc.want)
			assertWaiting(t, pool, nil)
			if got := maybeIssue(t, pool, "LEGION-307"); got != nil {
				t.Fatalf("the issue in triage was recorded: %#v", got)
			}
		})
	}
}

func TestALateCreationOfARecordedRootWakesNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	apply(t, pool, admission, "todo", intake.DispatchIssue{Key: "LEGION-304", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "New", Rank: "A", HandedOver: handed}, engineStub{})
	before := effects(t, pool)

	apply(t, pool, admission, "created", intake.DispatchIssue{Key: "LEGION-304", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "triage", Title: "New", Rank: "A", HandedOver: handed}, engineStub{})
	if got := effects(t, pool); !reflect.DeepEqual(got, before) {
		t.Fatalf("outbox effects after the late creation = %#v, want those before it, %#v", got, before)
	}
}

func TestOnlyAnIssueCarryingTheLegionLabelIsAdmitted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))

	apply(t, pool, admission, "root-unlabeled", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: "someone else's", Rank: "A", HandedOver: false}, engineStub{})
	apply(t, pool, admission, "orphan-unlabeled", intake.DispatchIssue{Key: "LEGION-2", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: "a human's child", Parent: "LEGION-MISSING", Rank: "B"}, engineStub{})
	for _, key := range []string{"LEGION-1", "LEGION-2"} {
		if got := maybeIssue(t, pool, key); got != nil {
			t.Fatalf("unlabeled %s was recorded: %#v", key, got)
		}
	}
	assertSlots(t, pool, nil)
	assertEffects(t, pool, nil)

	apply(t, pool, admission, "root-labeled", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "handed over", Rank: "A", HandedOver: true}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: fixedNow}})
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindDispatchStatus, issue: "LEGION-1", payload: record.OrdinaryStatusWrite("in_progress", "todo", "")},
		{kind: record.OutboxKindSupervise, issue: "LEGION-1", payload: record.SuperviseRequest{Op: "start", Tree: "LEGION-1", Role: claim.RoleArchitect, Generation: 1,
			Task: architectStart(t, pool, admission, "LEGION-1", ""), Entry: 1}},
	})
}

func TestTheWaitingLineRanksOnlyLabeledRootsInDispatchOrder(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlotted(t, pool, "LEGION-ACTIVE", "A")

	for _, event := range []intake.DispatchIssue{
		{Key: "LEGION-TOP", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: "ranked first, not handed over", Rank: "0"},
		{Key: "LEGION-C", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: "rank C", Rank: "C", HandedOver: handed},
		{Key: "LEGION-B", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: "rank B", Rank: "B", HandedOver: handed},
	} {
		apply(t, pool, admission, "arrive-"+event.Key, event, engineStub{})
	}
	assertWaiting(t, pool, []string{"LEGION-B", "LEGION-C"})

	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: "LEGION-ACTIVE", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: "active", Rank: "A", HandedOver: handed}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-B", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{"LEGION-C"})
}

func TestAnUnlabeledChildOfAnAdmittedRootRunsInItsTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)

	apply(t, pool, admission, "root", intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: "root", Rank: "A", HandedOver: handed}, engine)
	apply(t, pool, admission, "child", intake.DispatchIssue{Key: "LEGION-2", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: "child", Parent: "LEGION-1", Rank: "B"}, engine)
	if got := issue(t, pool, "LEGION-2"); got.Tree != "LEGION-1" {
		t.Fatalf("unlabeled child = %#v, want it in LEGION-1's tree", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
}

func TestTakingTheLabelOffAWaitingRootDequeuesItButStopsNoRunningTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlotted(t, pool, "LEGION-ACTIVE", "A")
	seedWaiting(t, pool, "LEGION-NEXT", "B")
	registerController(t, pool)

	apply(t, pool, admission, "next-unlabeled", intake.DispatchIssue{Key: "LEGION-NEXT", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "next", Rank: "B"}, engineStub{})
	assertWaiting(t, pool, nil)
	apply(t, pool, admission, "active-unlabeled", intake.DispatchIssue{Key: "LEGION-ACTIVE", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "active", Rank: "A"}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-ACTIVE", Index: 0, AdmittedAt: fixedNow}})

	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: "LEGION-ACTIVE", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "done", Title: "active", Rank: "A"}, engineStub{})
	assertSlots(t, pool, nil)
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindControllerNotice, issue: "LEGION-ACTIVE", payload: record.ControllerNotice{Kind: record.SlotFreeNotice}},
	})

	apply(t, pool, admission, "next-labeled", intake.DispatchIssue{Key: "LEGION-NEXT", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "next", Rank: "B", HandedOver: handed}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-NEXT", Index: 0, AdmittedAt: fixedNow}})
}

func TestReconcileAdmitsOnlyLabeledRoots(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedWaiting(t, pool, "LEGION-GONE", "0")
	until := fixedNow.Add(time.Hour)
	putIssue(t, pool, record.Issue{Key: "LEGION-LINGER", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "lingering", Tree: "LEGION-LINGER", Phase: phase.Done, Generation: 3, Status: "done", Rank: "1", LingerUntil: &until, HandedOver: true})

	reconcile(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-GONE", ResolvedRepo: "acme/widgets", Title: "LEGION-GONE", Status: "todo", Rank: "0"},
		{Key: "LEGION-LINGER", ResolvedRepo: "acme/widgets", Title: "lingering", Status: "todo", Rank: "1"},
		{Key: "LEGION-OTHER", ResolvedRepo: "acme/widgets", Title: "someone else's", Status: "todo", Rank: "A", HandedOver: false},
		{Key: "LEGION-MINE", ResolvedRepo: "acme/widgets", Title: "handed over", Status: "todo", Rank: "B", HandedOver: true},
	})
	if got := maybeIssue(t, pool, "LEGION-OTHER"); got != nil {
		t.Fatalf("unlabeled LEGION-OTHER was recorded: %#v", got)
	}
	if got := issue(t, pool, "LEGION-LINGER"); got.Generation != 3 || got.LingerUntil == nil {
		t.Fatalf("unlabeled lingering root = %#v, want generation 3, still lingering", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-MINE", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
}

// If this test fails because it is brittle, delete it.
func TestReconcileQueuesAPersonsLabelOnAnUnrecordedRootInTriage(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	boot := func() {
		listed := []intake.DispatchIssue{
			intake.ListedIssue(dispatch.IssueSummary{Key: "LEGION-310", ResolvedRepo: "acme/widgets", Title: "labelled by a person while the daemon was down", Status: "triage", Rank: "A", HandedOver: true, LastSeq: 2}),
			intake.ListedIssue(dispatch.IssueSummary{Key: "LEGION-311", ResolvedRepo: "acme/widgets", Title: "labelled by a session", Status: "triage", Rank: "B", HandedOver: true, LastSeq: 2}),
		}
		listed[0].LabelSetter, listed[1].LabelSetter = "user", "session"
		if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			ctx, settle := intake.OpenSettlers(ctx, admission)
			if _, err := admission.Reconcile(ctx, tx, listed, 2, intake.DispatchConsumerPosition{AckFloorStream: 2, Idle: true}); err != nil {
				return err
			}
			return settle(ctx, tx)
		}); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		drainRank(t, pool, admission)
	}

	boot()
	queued := []effect{
		{kind: record.OutboxKindDispatchStatus, issue: "LEGION-310", payload: record.PersonHandoverStatusWrite("todo", "triage")},
	}
	assertEffects(t, pool, queued)
	assertWaiting(t, pool, nil)
	for _, key := range []string{"LEGION-310", "LEGION-311"} {
		if got := maybeIssue(t, pool, key); got != nil {
			t.Fatalf("the listed root in triage %s was recorded: %#v", key, got)
		}
	}

	boot()
	assertEffects(t, pool, queued)
	if lines := personHandoverLines(t, &logged, "LEGION-310", "listing"); lines != 1 {
		t.Fatalf("queued-a-person's-handover lines with source listing = %d, want one across two boots; admission logged:\n%s", lines, logged.String())
	}
	if lines := personHandoverLines(t, &logged, "LEGION-311", "listing"); lines != 0 {
		t.Fatalf("a session's label was logged as a person's handover; admission logged:\n%s", logged.String())
	}
}

// TestAPersonsLabelReadBeforeTheDaemonsHandoverWriteQueuesNoSecondHandover: the outbox wrote the
// handover of a person's label on an unrecorded root in triage and finished its row, and the daemon
// has not yet taken the todo's event. A listing or an event read before the write still shows the
// label on triage: it queues nothing. A listing read past the write's reading queues it again.
func TestAPersonsLabelReadBeforeTheDaemonsHandoverWriteQueuesNoSecondHandover(t *testing.T) {
	t.Parallel()
	const key = "LEGION-312"
	for _, source := range []string{"listing", "event"} {
		t.Run("the "+source+" at 2", func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			var logged bytes.Buffer
			admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
			listing := func(seq int64) {
				t.Helper()
				listed := intake.ListedIssue(dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: "labelled by a person", Status: "triage", Rank: "A", HandedOver: true, LastSeq: seq})
				listed.LabelSetter = "user"
				if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
					if err := testpg.TakeExclusive(ctx, tx); err != nil {
						return err
					}
					ctx, settle := intake.OpenSettlers(ctx, admission)
					if _, err := admission.Recover(ctx, tx, []intake.DispatchIssue{listed}, seq, intake.DispatchConsumerPosition{AckFloorStream: seq, Idle: true}); err != nil {
						return err
					}
					return settle(ctx, tx)
				}); err != nil {
					t.Fatalf("the listing of %s at %d: %v", key, seq, err)
				}
				drainRank(t, pool, admission)
			}
			queued := []effect{{kind: record.OutboxKindDispatchStatus, issue: key, payload: record.PersonHandoverStatusWrite("todo", "triage")}}

			listing(2)
			assertEffects(t, pool, queued)
			var row int64
			if err := pool.QueryRow(context.Background(), `delete from outbox where issue = $1 and kind = $2 returning id`,
				key, string(record.OutboxKindDispatchStatus)).Scan(&row); err != nil {
				t.Fatalf("finish the handover row of %s: %v", key, err)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if _, _, err := record.NewStore().RecordOwnWriteAsker(context.Background(), tx, record.OwnWriteAsker{
					Issue: key, ReadingSeq: 2, Status: "todo", Operation: fmt.Sprintf("legion:outbox:%d", row)}); err != nil {
					t.Fatalf("record the outbox's write of %s at 2: %v", key, err)
				}
			})

			if source == "listing" {
				listing(2)
			} else {
				apply(t, pool, admission, "labelled-by-a-person", intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
					Status: "triage", Title: "labelled by a person", Rank: "A", HandedOver: handed, LabelSetter: "user"}, engineStub{})
			}
			assertEffects(t, pool, nil)
			if listed, event := personHandoverLines(t, &logged, key, "listing"), personHandoverLines(t, &logged, key, "event"); listed != 1 || event != 0 {
				t.Fatalf("after the outbox wrote the handover of %s read at 2, the %s at 2 left %d queues from a listing and %d from an event; want the first listing's one; admission logged:\n%s",
					key, source, listed, event, logged.String())
			}
			if got := maybeIssue(t, pool, key); got != nil {
				t.Fatalf("the root in triage was recorded: %#v", got)
			}

			listing(4)
			assertEffects(t, pool, queued)
		})
	}
}

func TestReadmissionWaitsForTheLabel(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	until := fixedNow.Add(time.Hour)
	lingering := record.Issue{Key: "LEGION-LINGER", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "lingering", Tree: "LEGION-LINGER", Phase: phase.Done, Generation: 3, Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1, HandedOver: true}
	putIssue(t, pool, lingering)

	apply(t, pool, admission, "todo-unlabeled", intake.DispatchIssue{Key: lingering.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: lingering.Title, Rank: lingering.Rank}, engine)
	if got := issue(t, pool, lingering.Key); got.Generation != 3 || got.LingerUntil == nil || got.Phase != phase.Done {
		t.Fatalf("root set to todo without the label = %#v, want generation 3, done, still lingering", got)
	}
	assertSlots(t, pool, nil)
	assertEffects(t, pool, nil)

	apply(t, pool, admission, "labeled", intake.DispatchIssue{Key: lingering.Key, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: lingering.Title, Rank: lingering.Rank, HandedOver: handed}, engine)
	if got := issue(t, pool, lingering.Key); got.Generation != 4 || got.LingerUntil != nil || got.Phase != phase.Admitted {
		t.Fatalf("root once labeled = %#v, want generation 4, admitted, no linger", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: lingering.Key, Index: 0, AdmittedAt: fixedNow}})
}

func TestALabelAddedToAReopenedChildOfALingeringTreeAdmitsItAsAnOrphan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lingering bool
	}{
		{name: "lingering tree", lingering: true},
		{name: "live tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child = "LEGION-1", "LEGION-2"
			seedSlotted(t, pool, root, "A")
			parent := root
			inTx(t, pool, func(tx pgx.Tx) {
				records, ctx := record.NewStore(), context.Background()
				rootIssue, err := records.Issue(ctx, tx, root)
				if err != nil {
					t.Fatalf("read root: %v", err)
				}
				childIssue := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", LastDispatchSeq: 2}
				if tc.lingering {
					until := fixedNow.Add(time.Hour)
					rootIssue.Phase, rootIssue.Status, rootIssue.LingerUntil = phase.Done, "done", &until
					childIssue.Phase, childIssue.Status = phase.Done, "done"
					if err := records.ReleaseSlot(ctx, tx, root); err != nil {
						t.Fatalf("release root slot: %v", err)
					}
				}
				for _, put := range []error{seedPut(ctx, tx, records, *rootIssue), seedPut(ctx, tx, records, childIssue)} {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
			})
			if tc.lingering {
				confirmNeverMerged(t, pool, child)
			}

			if tc.lingering {
				apply(t, pool, admission, "reopened-unlabeled", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "child", Parent: root, Rank: "B", StatusChanged: true}, engine)
				if got := issue(t, pool, child); got.Tree != root {
					t.Fatalf("child reopened without the label = %#v, want it kept in %s's tree", got, root)
				}
				assertSlots(t, pool, nil)
			}
			apply(t, pool, admission, "labeled", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: "child", Parent: root, Rank: "B", HandedOver: handed}, engine)
			got := issue(t, pool, child)
			if !tc.lingering {
				if got.Tree != root {
					t.Fatalf("labeled child of a live tree = %#v, want it kept in %s's tree", got, root)
				}
				assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
				return
			}
			if got.Tree != child || got.Phase != phase.Admitted {
				t.Fatalf("labeled orphan = %#v, want its own admitted root", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestReadmissionReentersAChildStrandedTodoWithoutTheLabel(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-LINGER", "LEGION-2"
	until := fixedNow.Add(time.Hour)
	parent := root
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "lingering", Tree: root, Phase: phase.Done, Generation: 3, Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1, HandedOver: true})
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "child", Tree: root, Parent: &parent, Phase: phase.Done, Generation: 2, Status: "done", Rank: "B", LastDispatchSeq: 1})
	confirmNeverMerged(t, pool, root, child)

	apply(t, pool, admission, "child-reopened-unlabeled", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "child", Parent: root, Rank: "B"}, engine)
	if got := issue(t, pool, child); got.Tree != root || got.Phase != phase.Done || got.Status != "todo" {
		t.Fatalf("child reopened without the label = %#v, want it left todo, phase done, in %s's tree", got, root)
	}

	apply(t, pool, admission, "root-readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "lingering", Rank: "A", HandedOver: handed}, engine)

	got := issue(t, pool, child)
	if got.Tree != root {
		t.Fatalf("child after the root's re-admission = %#v, want it kept in %s's tree, not its own", got, root)
	}
	if got.Phase != phase.Admitted || got.Generation != 3 {
		t.Fatalf("child after the root's re-admission = %#v, want phase admitted, generation 3", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
}

func TestPromotingAWaitingRootReentersAChildStrandedWhileItsLabelWasOff(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedSlotted(t, pool, "LEGION-750", "A")
	const root, child = "LEGION-WAIT", "LEGION-CHILD"
	parent := root
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: root, Tree: root, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1})
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "child", Tree: root, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "done", Rank: "C", LastDispatchSeq: 1})
	confirmNeverMerged(t, pool, child)

	apply(t, pool, admission, "root-unlabeled", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: root, Rank: "B"}, engine)
	assertWaiting(t, pool, nil)

	apply(t, pool, admission, "child-reopened-unlabeled", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "child", Parent: root, Rank: "C"}, engine)
	if got := issue(t, pool, child); got.Tree != root || got.Phase != phase.Done || got.Status != "todo" {
		t.Fatalf("child reopened without the label while its root's tree is not live = %#v, want it left todo, phase done, in %s's tree", got, root)
	}

	apply(t, pool, admission, "root-relabeled", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: root, Rank: "B", HandedOver: handed}, engine)
	if got := issue(t, pool, child); got.Phase != phase.Done {
		t.Fatalf("child before its root is promoted = %#v, want it still phase done", got)
	}

	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: "LEGION-750", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: "LEGION-750", Rank: "A"}, engine)
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	got := issue(t, pool, child)
	if got.Tree != root || got.Phase != phase.Admitted || got.Generation != 2 {
		t.Fatalf("child after its root is promoted = %#v, want phase admitted, generation 2, kept in %s's tree", got, root)
	}
}
