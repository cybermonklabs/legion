package daemon

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type catchUpDelivery struct {
	pool      *store.Pool
	records   record.Store
	publisher *hookPublisher
	runner    *outbox
	now       time.Time
}

func newCatchUpDelivery(t *testing.T) *catchUpDelivery {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := time.Now()
	publisher := &hookPublisher{}
	return &catchUpDelivery{pool: pool, records: records, publisher: publisher, now: now,
		runner: &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", now: func() time.Time { return now },
			engine: workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories,
				Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}}
}

func (d *catchUpDelivery) write(t *testing.T, what string, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), d.pool, write); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (d *catchUpDelivery) deliver(t *testing.T) (record.Notice, []record.Notice) {
	t.Helper()
	leased, queued := leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	if err := d.runner.notice(context.Background(), leased, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	var published []record.Notice
	for _, sent := range d.publisher.published() {
		published = append(published, sent.payload.(record.Notice))
	}
	return queued, published
}

func TestACatchUpListsAnIssueItsTreeGainedBeforeItsDelivery(t *testing.T) {
	t.Parallel()
	d := newCatchUpDelivery(t)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	root := "LEGION-1"
	putOutboxIssue(t, d.pool, d.records, record.Issue{Key: "LEGION-4", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Joined", Phase: phase.Accepting, Generation: 1, Status: "in_progress"})

	queued, published := d.deliver(t)
	if slices.ContainsFunc(queued.CatchUp.Issues, func(issue record.CatchUpIssue) bool { return issue.Key == "LEGION-4" }) || strings.Contains(queued.Reason, "LEGION-4") {
		t.Fatalf("the queued catch-up already names LEGION-4 (%+v, %q): the fixture adds it after the queueing", queued.CatchUp.Issues, queued.Reason)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	delivered := published[0]
	want := record.CatchUpIssue{Key: "LEGION-4", Parent: root, Title: "Joined", Phase: phase.Accepting, Status: "in_progress"}
	if !slices.Contains(delivered.CatchUp.Issues, want) {
		t.Fatalf("the delivered catch-up lists %+v, want it to list %+v: the tree is the one the record holds at the delivery", delivered.CatchUp.Issues, want)
	}
	if !strings.Contains(delivered.Reason, "waiting for your acceptance, which no worker gives: LEGION-4") {
		t.Fatalf("the delivered catch-up's reason is %q, want it to name LEGION-4 waiting for the architect's acceptance", delivered.Reason)
	}
}

func TestACatchUpKeepsTheRelaunchSentenceItWasQueuedWithWhenItIsDelivered(t *testing.T) {
	t.Parallel()
	const sentence = "Your previous process ended because the process died: gone. The subagent that you started stopped with that process."
	d := newCatchUpDelivery(t)
	d.write(t, "queue the relaunched architect's catch-up", func(ctx context.Context, tx pgx.Tx) error {
		root, err := d.records.Issue(ctx, tx, "LEGION-1")
		if err != nil || root == nil {
			return fmt.Errorf("read LEGION-1: %w", err)
		}
		return workflow.QueueCatchUp(ctx, tx, d.records, *root, 1, sentence, d.now)
	})
	root := "LEGION-1"
	putOutboxIssue(t, d.pool, d.records, record.Issue{Key: "LEGION-4", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Joined", Phase: phase.Accepting, Generation: 1, Status: "in_progress"})

	queued, published := d.deliver(t)
	if queued.CatchUp.Relaunch != sentence || !strings.HasPrefix(queued.Reason, sentence+"\n\n") {
		t.Fatalf("the queued catch-up holds the sentence %q and reasons %q, want it to keep %q and open with it", queued.CatchUp.Relaunch, queued.Reason, sentence)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	delivered := published[0]
	tree, ok := strings.CutPrefix(delivered.Reason, sentence+"\n\n")
	if !ok || !strings.HasPrefix(tree, "the tree of LEGION-1") || !strings.Contains(tree, "waiting for your acceptance, which no worker gives: LEGION-4") {
		t.Fatalf("the delivered catch-up reasons %q, want the relaunch's sentence as queued and then the tree as the delivery reads it, naming LEGION-4", delivered.Reason)
	}
	if delivered.CatchUp.Relaunch != sentence {
		t.Fatalf("the delivered catch-up carries the sentence %q, want %q for a re-held copy to keep", delivered.CatchUp.Relaunch, sentence)
	}
}

func TestACatchUpStatesTheHandOverItsRootRecordsWhenItIsDelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		before, after     *record.HandedOverRoot
		queued, delivered record.CatchUpTree
	}{
		{name: "the root is handed over after the queueing",
			after:  &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1},
			queued: record.CatchUpTree{}, delivered: record.CatchUpTree{HandedOver: true}},
		{name: "the root is handed over before the queueing",
			before: &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1},
			queued: record.CatchUpTree{HandedOver: true}, delivered: record.CatchUpTree{HandedOver: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			handOver := func(root *record.HandedOverRoot) {
				if root == nil {
					return
				}
				d.write(t, "record the hand-over of LEGION-1", func(ctx context.Context, tx pgx.Tx) error {
					return d.records.PutHandedOverRoot(ctx, tx, *root)
				})
			}
			handOver(tc.before)
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			handOver(tc.after)

			queued, published := d.deliver(t)
			if queued.CatchUp.HandedOver != tc.queued.HandedOver {
				t.Fatalf("the queued catch-up states handed over %t, want %t: the row holds the record of its queueing",
					queued.CatchUp.HandedOver, tc.queued.HandedOver)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			got := published[0].CatchUp
			if got.HandedOver != tc.delivered.HandedOver {
				t.Fatalf("the delivered catch-up states handed over %t, want %t: the architect is told the hand-over "+
					"the record holds when the notice is delivered, not the one it held when the row was queued",
					got.HandedOver, tc.delivered.HandedOver)
			}
		})
	}
}

func TestACatchUpWhoseRootAdvancedAGenerationBeforeItsDeliveryIsStillSuperseded(t *testing.T) {
	t.Parallel()
	d := newCatchUpDelivery(t)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	d.write(t, "re-admit the root at generation 2", func(ctx context.Context, tx pgx.Tx) error {
		stored, err := d.records.Issue(ctx, tx, "LEGION-1")
		if err != nil {
			return err
		}
		stored.Generation = 2
		return recordtest.WriteIssue(ctx, tx, d.records, *stored)
	})

	queued, published := d.deliver(t)
	if queued.CatchUp.Generation != 1 {
		t.Fatalf("the queued catch-up is of generation %d, want 1", queued.CatchUp.Generation)
	}
	if len(published) != 0 {
		t.Fatalf("the delivery published %+v, want nothing: a newer catch-up supersedes the one queued at generation 1", published)
	}
}

func TestACatchUpPublishesAndSettlesTheKeptDecisionsItNamedWhenItWasQueued(t *testing.T) {
	t.Parallel()
	d := newCatchUpDelivery(t)
	named, later := "dispatch://LEGION-1/ask/ask-named", "dispatch://LEGION-1/ask/ask-later"
	keepDecision(t, d.pool, d.records, "LEGION-1", named, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	keepDecision(t, d.pool, d.records, "LEGION-1", later, time.Date(2026, 10, 24, 9, 5, 0, 0, time.UTC))

	queued, published := d.deliver(t)
	if queued.CatchUp.Kept == nil || !strings.Contains(queued.CatchUp.Decided, named) || strings.Contains(queued.CatchUp.Decided, later) {
		t.Fatalf("the queued catch-up names %q (kept %+v), want it to name %s alone", queued.CatchUp.Decided, queued.CatchUp.Kept, named)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	delivered := published[0].CatchUp
	if delivered.Decided != queued.CatchUp.Decided || !reflect.DeepEqual(delivered.Kept, queued.CatchUp.Kept) {
		t.Fatalf("the delivered catch-up names %q (kept %+v), want what its row named, %q (kept %+v): the row's queueing claimed those decisions",
			delivered.Decided, delivered.Kept, queued.CatchUp.Decided, queued.CatchUp.Kept)
	}
	if delivered.Launch != queued.CatchUp.Launch || delivered.Generation != queued.CatchUp.Generation {
		t.Fatalf("the delivered catch-up is of launch %d at generation %d, want the row's, launch %d at generation %d",
			delivered.Launch, delivered.Generation, queued.CatchUp.Launch, queued.CatchUp.Generation)
	}
	left := keptDecisions(t, d.pool, d.records, "LEGION-1")
	if len(left) != 1 || left[0].Ref != later || left[0].ClaimedBy != 0 {
		t.Fatalf("kept after the publish = %s, want %s alone, unclaimed: the publish forgets what its row named and nothing else", keptRefs(left), later)
	}
}
