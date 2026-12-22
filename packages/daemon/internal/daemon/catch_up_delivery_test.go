package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// catchUpDelivery is a root architect's catch-up between its queueing and its delivery: the
// notice tree of LEGION-1, its architect working, and the runner that delivers the row, which
// states the design gate the shipped deployment gates (the single step spec).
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
			supervisor: sup, project: "legion", gatedSteps: config.DesignGateRootIssues.Steps(), now: func() time.Time { return now },
			engine: workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}}
}

// write runs one write against the record between the queueing and the delivery.
func (d *catchUpDelivery) write(t *testing.T, what string, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), d.pool, write); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// putSpecGate registers LEGION-1's spec step on artifact at version, as register_gate records it.
func (d *catchUpDelivery) putSpecGate(t *testing.T, artifact string, version int) {
	t.Helper()
	d.write(t, "register the spec gate", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: artifact, LatestVersion: version})
	})
}

// deliver leases the one queued catch-up of LEGION-1 and runs it as a lane does, returning the
// payload the row holds and every notice the run published.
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

// The replay of dispatch://INFRA-2819. A catch-up was composed when the architect's claim was ready
// and delivered from the outbox later; meanwhile the architect registered its design gate again, so
// the delivered payload reported the gate at version 7 while read_record, five seconds on,
// reported version 8, registered about fifteen minutes before. The delivery composes the tree
// again inside its own read (readNoticeTree, workflow.TreeCatchUp), so the catch-up reports the
// registration it was delivered after: the document and its version, whether the step had a
// registration when the row was queued or none.
func TestACatchUpQueuedBeforeAGateRegistrationReportsTheRegistrationItIsDeliveredAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before func(*testing.T, *catchUpDelivery)
		queued record.CatchUpGate
	}{
		{name: "registered at a later version", before: func(t *testing.T, d *catchUpDelivery) { d.putSpecGate(t, "artifact-spec", 7) },
			queued: record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Artifact: "artifact-spec", Version: 7}},
		{name: "registered for the first time", before: func(*testing.T, *catchUpDelivery) {},
			queued: record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Unregistered: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			tc.before(t, d)
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			d.putSpecGate(t, "artifact-spec", 8)

			queued, published := d.deliver(t)
			if !reflect.DeepEqual(queued.CatchUp.Gates, []record.CatchUpGate{tc.queued}) {
				t.Fatalf("the queued catch-up states the gates %+v, want %+v: the row holds the record of its queueing", queued.CatchUp.Gates, tc.queued)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			want := record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Artifact: "artifact-spec", Version: 8}
			if got := published[0].CatchUp.Gates; !reflect.DeepEqual(got, []record.CatchUpGate{want}) {
				t.Fatalf("the delivered catch-up states the gates %+v, want %+v: the architect is told the registration the "+
					"record holds when the notice is delivered, not the one it held when the row was queued", got, want)
			}
		})
	}
}

// An issue that joins the tree while the catch-up waits in the outbox is in the catch-up the
// architect reads: the delivery lists the tree as it stands then, and its reason names the new
// issue when it waits in accepting for the architect's acceptance.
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

// The sentence of what the architect's last process ended, which the ready of a relaunch carried
// into its catch-up (workflow.QueueCatchUp's relaunch, dispatch://INFRA-3276 R3), stays in front
// of the reason the delivery composes again from the tree, unchanged: it says what ended before
// the launch, which no later read of the record restates, while the tree after it is the record
// at the delivery (dispatch://INFRA-2819). The row keeps the sentence for that (record.CatchUp's
// Relaunch), and the publish carries it, so a re-held copy, which carries only what the publish
// carried, keeps it for its own delivery.
func TestACatchUpKeepsTheRelaunchSentenceItWasQueuedWithWhenItIsDelivered(t *testing.T) {
	t.Parallel()
	const sentence = "Your previous process ended because the process died: gone. The subagent that you started stopped with that process."
	d := newCatchUpDelivery(t)
	d.write(t, "queue the relaunched architect's catch-up", func(ctx context.Context, tx pgx.Tx) error {
		root, err := d.records.Issue(ctx, tx, "LEGION-1")
		if err != nil || root == nil {
			return fmt.Errorf("read LEGION-1: %w", err)
		}
		return workflow.QueueCatchUp(ctx, tx, d.records, config.DesignGateRootIssues.Steps(), *root, 1, sentence, d.now)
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

// Whether a hand-over created the root at its generation (HandedOver) and whether its old root's
// gate came with it (Carried) are the record's at the delivery, as the gates and the issues are:
// they tell the architect whether its workers already run their phases and whether it registers a
// spec of its own, so a catch-up that stated them as they stood at its queueing would send it to
// decompose a tree that is already running, or to register a gate it carried. Each case moves one
// of them in the record (handed_over_roots, which workflow.TreeCatchUp reads) between the queueing
// and the delivery, at the root's own generation, so that nothing supersedes the row.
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
		{name: "the handed-over root's gate is carried after the queueing",
			before: &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1},
			after:  &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1, GateCarried: true},
			queued: record.CatchUpTree{HandedOver: true}, delivered: record.CatchUpTree{HandedOver: true, Carried: true}},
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
			if queued.CatchUp.HandedOver != tc.queued.HandedOver || queued.CatchUp.Carried != tc.queued.Carried {
				t.Fatalf("the queued catch-up states handed over %t, carried %t, want %t, %t: the row holds the record of its queueing",
					queued.CatchUp.HandedOver, queued.CatchUp.Carried, tc.queued.HandedOver, tc.queued.Carried)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			got := published[0].CatchUp
			if got.HandedOver != tc.delivered.HandedOver || got.Carried != tc.delivered.Carried {
				t.Fatalf("the delivered catch-up states handed over %t, carried %t, want %t, %t: the architect is told the hand-over "+
					"the record holds when the notice is delivered, not the one it held when the row was queued",
					got.HandedOver, got.Carried, tc.delivered.HandedOver, tc.delivered.Carried)
			}
		})
	}
}

// A catch-up whose root advanced a generation between its queueing and its delivery is superseded
// (catchUpSuperseded): the re-admission's start writes the fresh one. The fence reads the row's
// generation, as the row holds it, against the root's now, before the delivery composes the tree
// again, so the recomposition, which states the root's generation now, cannot hide the advance.
// Nothing is published.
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

// The decisions a catch-up's queueing named are the ones its delivery tells and settles. The
// queueing claimed them for its row (workflow.EnqueueNaming), and the publish forgets exactly what
// the row names (settleTold), so the delivery composes the tree again, keeps Kept as the row holds
// it, and writes Decided again from Kept alone, which names the same while no approval followed
// any of them. A decision kept after the queueing is no part of this telling: the catch-up does
// not name it, and it stays kept, unclaimed, for the architect's next start or catch-up to name.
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

// A kept changes request a catch-up was queued naming, which the person's approval of that version
// followed while the row waited (on its wake pacing, or behind a failed forward), is not named by
// the catch-up the architect is delivered: Decided is written again at the delivery from the row's
// Kept, each decision asked of the gates the delivery's own read holds (workflow.SupersedingApproval),
// as the tree beside it is. What the row claimed is still the row's to settle, so Kept stays the
// row's and the publish forgets that row as it would have. The control is the same row delivered
// with no approval, which names the request.
func TestACatchUpDeliveredAfterAnApprovalNamesNoChangesRequestTheApprovalFollowed(t *testing.T) {
	t.Parallel()
	for _, approve := range []bool{true, false} {
		t.Run(fmt.Sprintf("approved before the delivery: %v", approve), func(t *testing.T) {
			d := newCatchUpDelivery(t)
			ref := "dispatch://LEGION-1/spec"
			requested := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
			d.putSpecGate(t, "artifact-1", 3)
			d.write(t, "keep the person's changes request", func(ctx context.Context, tx pgx.Tx) error {
				return d.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: ref,
					Decision: record.DecisionDesignChangesRequested, Actor: "user:alice", At: requested, Seq: 10})
			})
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			if approve {
				version := 3
				d.write(t, "approve version 3", func(ctx context.Context, tx pgx.Tx) error {
					return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1",
						LatestVersion: 3, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: 12, At: requested.Add(time.Hour)}})
				})
			}
			queued, published := d.deliver(t)
			if queued.CatchUp.Kept == nil || !strings.Contains(queued.CatchUp.Decided, ref) {
				t.Fatalf("the queued catch-up names %q (kept %+v), want it to name %s, which stood when it was queued", queued.CatchUp.Decided, queued.CatchUp.Kept, ref)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			delivered := published[0].CatchUp
			if names := strings.Contains(delivered.Decided, ref); names == approve {
				t.Fatalf("the delivered catch-up names %q, want the changes request named only while no approval followed it (approved: %v)",
					delivered.Decided, approve)
			}
			if !reflect.DeepEqual(delivered.Kept, queued.CatchUp.Kept) {
				t.Fatalf("the delivered catch-up keeps %+v, want what its row claimed, %+v, for the settling", delivered.Kept, queued.CatchUp.Kept)
			}
			if left := keptDecisions(t, d.pool, d.records, "LEGION-1"); len(left) != 0 {
				t.Fatalf("kept after the publish = %s, want nothing: the publish forgets what its row claimed", keptRefs(left))
			}
		})
	}
}

// fillWindowSentence is what a catch-up names the kept approval (7, 8) with, fillWindowAsk the
// person's decision the catch-up of a fill window (fillWindow) names beside it.
const (
	fillWindowSentence = "A person approved version 7 of the primary document"
	fillWindowAsk      = "dispatch://LEGION-1/ask/ask-named"
)

// fillWindowAsks is the version the queued approval task asks the architect to address.
func fillWindowAsks(version int) string {
	return fmt.Sprintf("version %d", version)
}

// fillWindow is a catch-up of LEGION-1 that waits for its delivery in a fill window. It is queued
// before the new generation registers the step, so it names the pair (7, 8) beside a person's
// decision and claims both rows. The step then registers in hash mode on the person's approval of
// 7, which Dispatch reports current for version 8, and is told open; version 9 is written and owes
// its digest, which leaves the step told open while its gate reads closed. There the told standing
// alone withholds the approval (workflow.KeptApprovalWithheld). gate is the spec gate as last
// written.
type fillWindow struct {
	*catchUpDelivery
	pair record.KeptApproval
	gate record.DesignGate
}

func newFillWindow(t *testing.T) *fillWindow {
	t.Helper()
	ctx := context.Background()
	w := &fillWindow{catchUpDelivery: newCatchUpDelivery(t),
		pair: record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}}
	w.write(t, "keep the re-admission's approval", func(ctx context.Context, tx pgx.Tx) error {
		return w.records.KeepReadmittedApproval(ctx, tx, "LEGION-1", w.pair)
	})
	keepDecision(t, w.pool, w.records, "LEGION-1", fillWindowAsk, time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, w.pool, w.records, "LEGION-1", 1, w.now)
	if row, kept := readKeptApproval(t, w.pool, "LEGION-1"); !kept || row.claimedBy == 0 {
		t.Fatalf("the kept approval after the queueing = %+v (kept %t), want its row claimed by the catch-up", row, kept)
	}
	// The step registers: Dispatch reports the approval of 7 current for version 8. No digest is
	// owed, so the write rule tells the step what the gate reads, open.
	w.gate = record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: w.pair.Artifact, LatestVersion: 8,
		ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}, Verdict: &record.GateVerdict{Version: 8, Current: true}}
	w.gate.ToldOpen = record.ToldOpenAfter(false, w.gate)
	if open, err := w.put(ctx, w.gate); err != nil || !record.GateOpen(open) || !record.ToldStanding(open) {
		t.Fatalf("the gate after the registration = %#v (%v), want it open on the approval of 7, and told open", open, err)
	}
	// Version 9 is written and owes its digest, which leaves the standing told as it was.
	told := record.ToldStanding(w.gate)
	w.gate.LatestVersion = 9
	w.gate.ToldOpen = record.ToldOpenAfter(told, w.gate)
	if window, err := w.put(ctx, w.gate); err != nil || record.GateOpen(window) || !record.ToldStanding(window) || !record.DigestOwed(window) {
		t.Fatalf("the gate after version 9 = %#v (%v), want it closed and told open while version 9 owes its digest", window, err)
	}
	return w
}

// put writes LEGION-1's spec gate, and returns it as the record holds it.
func (w *fillWindow) put(ctx context.Context, gate record.DesignGate) (record.DesignGate, error) {
	var gates map[record.DesignStep]record.DesignGate
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := w.records.PutGate(ctx, tx, gate); err != nil {
			return err
		}
		var err error
		gates, err = w.records.GatesOf(ctx, tx, gate.Issue)
		return err
	})
	return gates[record.DesignStepSpec], err
}

// digest writes the digest of version 9, which reports the approval of 7 not current: version 9
// owes no digest then, so the write rule tells the step what the gate reads, closed. It answers an
// error rather than failing the test, so that it can be the operation a publish runs
// (hookPublisher.hook).
func (w *fillWindow) digest(ctx context.Context) error {
	told := record.ToldStanding(w.gate)
	w.gate.Verdict = &record.GateVerdict{Version: 9, Current: false}
	w.gate.ToldOpen = record.ToldOpenAfter(told, w.gate)
	closed, err := w.put(ctx, w.gate)
	if err != nil {
		return fmt.Errorf("write the digest of version 9: %w", err)
	}
	if record.GateOpen(closed) || record.ToldStanding(closed) || record.DigestOwed(closed) {
		return fmt.Errorf("the gate after the digest of version 9 = %#v, want it closed and told closed", closed)
	}
	return nil
}

// keptUnclaimed fails the test unless the decision the catch-up named is forgotten and the kept
// approval's row stands as the pair (7, 8), claimed and held by nothing, after the settle; why says
// why the row stands.
func (w *fillWindow) keptUnclaimed(t *testing.T, why string) {
	t.Helper()
	if left := keptDecisions(t, w.pool, w.records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("kept after the publish = %s, want nothing: the publish forgets the decision its text named", keptRefs(left))
	}
	want := keptApprovalRow{approved: w.pair.Approved, latest: w.pair.Latest}
	if row, kept := readKeptApproval(t, w.pool, "LEGION-1"); !kept || row != want {
		t.Fatalf("the kept approval after the settle = %+v (kept %t), want its row standing as %+v, claimed and held by nothing: %s",
			row, kept, want, why)
	}
}

// A catch-up that claimed the kept approval and is delivered in a fill window does not name it,
// and its row stays kept. The catch-up is queued before the new generation registers the step, so
// it names the pair (7, 8) beside a person's decision and claims both rows. The step then
// registers in hash mode on the person's approval of 7, which Dispatch reports current for version
// 8, and is told open; version 9 is written and owes its digest, which leaves the step told open
// while its gate reads closed (fillWindow). There the told standing alone withholds the approval
// (workflow.KeptApprovalWithheld): the delivery writes Decided again without the sentence, and
// Kept stays the row's. The settle forgets the decision the text named and leaves the approval's
// row standing, claimed and held by nothing (settleTold). The digest of version 9 then reports
// the approval not current and the step is told closed, and the next catch-up names the pair at
// version 9.
func TestACatchUpDeliveredInAFillWindowKeepsTheKeptApprovalItWithholds(t *testing.T) {
	t.Parallel()
	w := newFillWindow(t)

	queued, published := w.deliver(t)
	if queued.CatchUp.Kept == nil || queued.CatchUp.Kept.KeptApproval != w.pair ||
		!strings.Contains(queued.CatchUp.Decided, fillWindowSentence) || !strings.Contains(queued.CatchUp.Decided, fillWindowAsks(8)) {
		t.Fatalf("the queued catch-up names %q (kept %+v), want it to ask approval of version 8 and to keep the pair %+v",
			queued.CatchUp.Decided, queued.CatchUp.Kept, w.pair)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	delivered := published[0].CatchUp
	mustNotName(t, "the catch-up delivered in the fill window", delivered.Decided, fillWindowSentence)
	mustName(t, "the catch-up delivered in the fill window", delivered.Decided, fillWindowAsk)
	if !reflect.DeepEqual(delivered.Kept, queued.CatchUp.Kept) {
		t.Fatalf("the delivered catch-up keeps %+v, want what its row claimed, %+v", delivered.Kept, queued.CatchUp.Kept)
	}
	w.keptUnclaimed(t, "the text delivered did not name it")

	if err := w.digest(context.Background()); err != nil {
		t.Fatal(err)
	}
	keptCatchUp(t, w.pool, w.records, "LEGION-1", 2, w.now)
	catchUps := catchUpRows(t, w.pool, "LEGION-1")
	decoded, err := record.DecodeOutboxPayload(catchUps[len(catchUps)-1])
	if err != nil {
		t.Fatalf("decode the next catch-up: %v", err)
	}
	next := decoded.(record.Notice).CatchUp
	if next.Launch != 2 {
		t.Fatalf("the newest catch-up of LEGION-1 is of launch %d, want the one queued after the digest, of launch 2", next.Launch)
	}
	mustName(t, "the next catch-up", next.Decided, fillWindowSentence, fillWindowAsks(9))
	if next.Kept == nil || next.Kept.KeptApproval != w.pair {
		t.Fatalf("the next catch-up keeps %+v, want the pair as it was kept, %+v", next.Kept, w.pair)
	}
}

// forwardStore is the listener as a repeat of a dedupe key meets it: the first publish under a key
// is the forward it stores for the architect's session, and every later publish under that key is
// answered from that stored forward, with nothing new sent (forwardRepeat,
// packages/envoy/cmd/listener/confirmed.go). answers is what each publish is answered, in turn,
// and nil once they run out, so an answer can be an error for a publish whose forward was stored,
// as a client timeout or a reset loses the listener's 200. Its role read is fakeRoleListener's.
type forwardStore struct {
	fakeRoleListener
	mu        sync.Mutex
	answers   []error
	stored    map[string]record.Notice
	publishes []record.Notice
}

func (l *forwardStore) Publish(_ context.Context, _, _ string, payload any, key string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	notice := payload.(record.Notice)
	l.publishes = append(l.publishes, notice)
	if _, repeat := l.stored[key]; !repeat {
		if l.stored == nil {
			l.stored = map[string]record.Notice{}
		}
		l.stored[key] = notice
	}
	if len(l.answers) == 0 {
		return "", nil
	}
	answer := l.answers[0]
	l.answers = l.answers[1:]
	return "", answer
}

func (l *forwardStore) PublishKept(ctx context.Context, topic, message string, payload any, key string) (bool, error) {
	_, err := l.Publish(ctx, topic, message, payload, key)
	return false, err
}

// read is the notice the architect's session holds under key, the forward stored first, and
// whether there is one.
func (l *forwardStore) read(key string) (record.Notice, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	notice, stored := l.stored[key]
	return notice, stored
}

// sent is every notice published to the listener, in order, repeats included.
func (l *forwardStore) sent() []record.Notice {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.publishes)
}

// A catch-up whose first publish the listener stored, but whose answer the daemon lost, keeps the
// kept approval that publish withheld, although the retry the daemon sees answered names it. The
// catch-up is delivered in a fill window (fillWindow), so its text withholds the approval, and the
// listener answers that publish with an error after it stored the forward: the row retries, and
// nothing is told. Before the retry, the digest of version 9 reports the approval not current and
// the step is told closed, so the retry writes Decided again naming the pair at version 9. The
// listener answers that repeat of the key from the forward it stored, so the architect's session
// holds only the first text, which withheld the approval. The delivery marked the key withheld
// before that first publish (withheldKept), so the settle after the telling forgets the decision
// and leaves the approval's row standing, claimed and held by nothing, for the next start or ready
// to name (settleTold). A mark written with the telling would answer for the retry's text, which
// named the approval, and the settle would forget its row untold.
func TestACatchUpWhoseFirstAnswerIsLostKeepsTheKeptApprovalItsStoredForwardWithheld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newFillWindow(t)
	listener := &forwardStore{answers: []error{errors.New(`Post "http://listener/v1/publish": read: connection reset by peer`)}}
	w.runner.notices = listener

	leased, queued := leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
	key := queued.PublishKey(leased)
	lost := w.runner.notice(ctx, leased, queued)
	if lost == nil {
		t.Fatal("the delivery whose answer was lost finished, want it to fail so that the row retries")
	}
	stored, held := listener.read(key)
	if !held {
		t.Fatalf("the listener stored no forward under %s", key)
	}
	mustNotName(t, "the forward the listener stored", stored.CatchUp.Decided, fillWindowSentence)
	mustName(t, "the forward the listener stored", stored.CatchUp.Decided, fillWindowAsk)

	// The lane retries the row whose run failed, and the digest of version 9 settles the step
	// before the retry.
	w.write(t, "retry the catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return w.records.RetryOutbox(ctx, tx, leased.ID, leased.LeaseToken, w.now, lost.Error(), nil)
	})
	if err := w.digest(ctx); err != nil {
		t.Fatal(err)
	}
	leased, queued = leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
	if err := w.runner.notice(ctx, leased, queued); err != nil {
		t.Fatalf("retry the catch-up: %v", err)
	}
	sent := listener.sent()
	if len(sent) != 2 {
		t.Fatalf("the listener was sent %d publishes, want the first and its retry", len(sent))
	}
	mustName(t, "the retry the daemon saw answered", sent[1].CatchUp.Decided, fillWindowSentence, fillWindowAsks(9))
	w.keptUnclaimed(t, "the forward the session holds withheld it")
}

// A catch-up whose owed digest settles while its publish is in flight keeps the kept approval its
// text withheld. The catch-up is delivered in a fill window (fillWindow), so the attempt the daemon
// sees answered read the gates before the settle and withholds the approval. During the publish,
// the digest of version 9 reports the approval not current and the step is told closed, so the
// gates as the settle finds them are those of an approval the text named. The delivery marked the
// key withheld before the publish (withheldKept), and the settle reads that mark, not the gates:
// it forgets the decision the text named and leaves the approval's row standing, claimed and held
// by nothing (settleTold).
func TestACatchUpWhoseDigestSettlesDuringItsPublishKeepsTheKeptApprovalItWithheld(t *testing.T) {
	t.Parallel()
	w := newFillWindow(t)
	w.publisher.hook = func() error { return w.digest(context.Background()) }

	_, published := w.deliver(t)
	w.publisher.ranHook(t)
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	mustNotName(t, "the catch-up published while its digest settled", published[0].CatchUp.Decided, fillWindowSentence)
	mustName(t, "the catch-up published while its digest settled", published[0].CatchUp.Decided, fillWindowAsk)
	w.keptUnclaimed(t, "the text delivered, read before the digest, did not name it")
}

func TestTakeoverDoesNotCountTheFormerArchitectsCatchUpAsTheReceivers(t *testing.T) {
	t.Parallel()
	const old, receiver = "LEGION-1", "LEGION-9"
	const ref = "dispatch://LEGION-1/ask/ask-before-takeover"
	for _, name := range []string{"the recipient is unchanged", "the recipient moves while a row waits",
		"the recipient joins while a receipt settles", "a final timeout arrives after the old row is gone"} {
		t.Run(name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			putOutboxIssue(t, d.pool, d.records, record.Issue{Key: receiver, Tree: receiver, Project: "LEGION",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Title: "Receiving root", Phase: phase.Implementing, Status: "in_progress", Generation: 1})
			keepDecision(t, d.pool, d.records, old, ref, d.now)
			keptCatchUp(t, d.pool, d.records, old, 1, d.now)
			row, notice := leaseCatchUp(t, d.pool, d.records, old, d.now)
			if notice.CatchUp.Kept == nil || !strings.Contains(notice.CatchUp.Decided, ref) {
				t.Fatalf("the former architect's catch-up did not claim %s: %+v", ref, notice.CatchUp)
			}
			if before := keptDecisions(t, d.pool, d.records, old); len(before) != 1 || before[0].ClaimedBy != row.ID {
				t.Fatalf("the decision before takeover = %+v, want it claimed by outbox row %d", before, row.ID)
			}
			move := func(ctx context.Context, tx pgx.Tx) error {
				if err := d.records.PutIssueManager(ctx, tx, old, record.Manager{Tree: receiver, ManagedAway: true,
					Operation: "9eda9698-67bc-45c7-817a-e95bc570b506"}); err != nil {
					return err
				}
				if name != "the recipient joins while a receipt settles" {
					return nil
				}
				stored, err := d.records.Issue(ctx, tx, old)
				if err != nil {
					return err
				}
				if err := d.records.MoveTakeoverEnvironment(ctx, tx, *stored, receiver, stored.Project); err != nil {
					return err
				}
				return d.records.DeleteIssueManagers(ctx, tx, []string{old})
			}

			if name == "the recipient joins while a receipt settles" {
				d.publisher.hook = func() error { return store.Transact(t.Context(), d.pool, move) }
				if err := d.runner.notice(t.Context(), row, notice); err != nil {
					t.Fatalf("deliver the original catch-up: %v", err)
				}
				d.publisher.ranHook(t)
				if sent := d.publisher.published(); len(sent) != 1 || sent[0].topic != architectTopic(t, old) {
					t.Fatalf("published notices = %+v, want the original architect's receipt only", sent)
				}
				if kept := keptDecisions(t, d.pool, d.records, receiver); len(kept) != 1 || kept[0].Ref != ref || kept[0].ClaimedBy != 0 {
					t.Errorf("decisions owed to the receiver after the original receipt = %+v, want %s unclaimed", kept, ref)
				}
				return
			}

			destination, wantNamed := old, false
			if name != "the recipient is unchanged" {
				d.write(t, "move the original recipient under the receiver", move)
				destination, wantNamed = receiver, true
			}
			if name == "a final timeout arrives after the old row is gone" {
				if _, err := d.pool.Exec(t.Context(), "delete from outbox where id = $1", row.ID); err != nil {
					t.Fatalf("finish the undelivered row: %v", err)
				}
				_, key := notice.Published(row.ID)
				if err := d.runner.spentKept(t.Context(), old, 0, key); err != nil {
					t.Fatalf("settle the final receipt timeout: %v", err)
				}
			} else {
				keptCatchUp(t, d.pool, d.records, destination, 1, d.now)
			}
			naming := catchUpsNaming(t, d.pool, destination, row.ID, ref)
			if len(naming) != 1 {
				t.Fatalf("%s catch-ups after the original = %+v, want exactly one", destination, naming)
			}
			for id, names := range naming {
				if names != wantNamed {
					t.Errorf("catch-up row %d for %s names %s = %t, want %t", id, destination, ref, names, wantNamed)
				}
				if wantNamed {
					if kept := keptDecisions(t, d.pool, d.records, destination); len(kept) != 1 || kept[0].ClaimedBy != id {
						t.Errorf("before the new receipt, kept decisions = %+v, want %s held by row %d", kept, ref, id)
					}
				}
			}
		})
	}
}
