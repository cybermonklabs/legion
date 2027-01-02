package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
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
			supervisor: sup, project: "legion", gatedSteps: config.DesignGateRootIssues.Steps(), now: func() time.Time { return now },
			engine: workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}}
}

func (d *catchUpDelivery) write(t *testing.T, what string, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), d.pool, write); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (d *catchUpDelivery) putSpecGate(t *testing.T, artifact string, version int) {
	t.Helper()
	d.write(t, "register the spec gate", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: artifact, LatestVersion: version})
	})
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
			if strings.Contains(queued.Reason, "register_gate") {
				t.Fatalf("the queued catch-up asks to register a gate, and no route registers one: %q", queued.Reason)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			want := record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Artifact: "artifact-spec", Version: 8}
			if got := published[0].CatchUp.Gates; !reflect.DeepEqual(got, []record.CatchUpGate{want}) {
				t.Fatalf("the delivered catch-up states the gates %+v, want %+v: the architect is told the registration the "+
					"record holds when the notice is delivered, not the one it held when the row was queued", got, want)
			}
			if strings.Contains(published[0].Reason, "register_gate") {
				t.Fatalf("the delivered catch-up asks to register a gate, and no route registers one: %q", published[0].Reason)
			}
		})
	}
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
		t.Fatalf("the delivered catch-up carries the sentence %q, want %q as it was queued", delivered.CatchUp.Relaunch, sentence)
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

func TestASecondReadyOfAChildArchitectsLaunchWhoseCatchUpWasPublishedQueuesNoSecondCatchUp(t *testing.T) {
	t.Parallel()
	t.Run("the first launch", func(t *testing.T) { t.Parallel(); secondReadyOfAChildArchitect(t, supervise.EndedWork{}) })
	t.Run("a relaunch after its process died in a turn", func(t *testing.T) {
		t.Parallel()
		secondReadyOfAChildArchitect(t, supervise.EndedWork{Generation: 1, Cause: "the process died", Turn: true})
	})
}

func secondReadyOfAChildArchitect(t *testing.T, ended supervise.EndedWork) {
	t.Helper()
	d, architect := newReadyChildArchitect(t, ended)
	child := architect.Issue
	leased, queued := leaseCatchUp(t, d.pool, d.records, child, d.now)
	if says := queued.CatchUp.Relaunch != ""; says != ended.Tells() {
		t.Fatalf("the first catch-up says of the relaunch %q, want a sentence of it: %t", queued.CatchUp.Relaunch, ended.Tells())
	}
	if err := d.runner.notice(t.Context(), leased, queued); err != nil {
		t.Fatalf("deliver the first catch-up: %v", err)
	}
	d.write(t, "finish the published catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishOutbox(ctx, tx, leased.ID, leased.LeaseToken)
	})
	if published := d.publisher.published(); len(published) != 1 {
		t.Fatalf("the first catch-up was published %d times, want once", len(published))
	}

	if again := d.startFindsReady(t, 1, architect); len(again) != 0 {
		t.Fatalf("a start that finds the architect of %s ready after the catch-up of its launch was published queued %d catch-ups, "+
			"want none: the architect of this launch was told this generation and this tree already", child, len(again))
	}

	putOutboxIssue(t, d.pool, d.records, record.Issue{Key: "LEGION-4", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: architect.Tree, Parent: &child, Title: "Joined", Phase: phase.Accepting, Generation: 1, Status: "in_progress"})
	changed := d.startFindsReady(t, 2, architect)
	if len(changed) != 1 || !slices.ContainsFunc(changed[0].Issues, func(issue record.CatchUpIssue) bool { return issue.Key == "LEGION-4" }) {
		t.Fatalf("a start that finds the architect of %s ready after its tree gained LEGION-4 queued %+v, want one catch-up that lists it", child, changed)
	}

	architect.Generation, architect.EndedWork = 3, supervise.EndedWork{}
	if next := d.startFindsReady(t, 3, architect); len(next) != 1 || next[0].Launch != 3 {
		t.Fatalf("a start that finds the next launch of the architect of %s ready queued %+v, want one catch-up of launch 3", child, next)
	}
}

func TestACatchUpThatReplacesAnUnsentOneKeepsWhyTheArchitectWasRelaunched(t *testing.T) {
	t.Parallel()
	ended := supervise.EndedWork{Generation: 1, Cause: "the process died", Turn: true}
	d, architect := newReadyChildArchitect(t, ended)
	want := supervise.RelaunchSentence(ended)
	for row := range int64(2) {
		if queued := d.startFindsReady(t, row+1, architect); len(queued) != 1 || queued[0].Relaunch != want {
			t.Fatalf("start %d before the catch-up of the relaunch was sent left %+v queued, want one that says %q", row+1, queued, want)
		}
	}
	architect.Generation, architect.EndedWork = 3, supervise.EndedWork{}
	if next := d.startFindsReady(t, 3, architect); len(next) != 1 || next[0].Launch != 3 || next[0].Relaunch != "" {
		t.Fatalf("a start that finds the next launch ready left %+v queued, want one of launch 3 without the words on the launch before it", next)
	}
}

func TestAStartRightAfterThePublishOfAChildArchitectsCatchUpLeavesItsRow(t *testing.T) {
	t.Parallel()
	d, architect := newReadyChildArchitect(t, supervise.EndedWork{Generation: 1, Cause: "the process died", Turn: true})
	leased, queued := leaseCatchUp(t, d.pool, d.records, architect.Issue, d.now)
	if err := d.runner.notice(t.Context(), leased, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	d.startFindsReady(t, 1, architect)
	if rows := catchUpRows(t, d.pool, architect.Issue); len(rows) != 1 || rows[0].ID != leased.ID {
		t.Fatalf("a start between the publish of row %d and its end left the catch-ups %+v, want that row alone", leased.ID, rows)
	}
}

// newReadyChildArchitect is the architect of a child issue whose second launch reported ready, with its catch-up queued.
func newReadyChildArchitect(t *testing.T, ended supervise.EndedWork) (*catchUpDelivery, supervise.Claim) {
	t.Helper()
	d := newCatchUpDelivery(t)
	d.runner.handlers = []intake.Handler{d.runner.engine}
	root, child := "LEGION-1", "LEGION-2"
	architectClaim(t, d.runner.supervisor, child, supervise.StateWorking)
	architect := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Issue: child, Tree: root,
		Role: claim.RoleArchitect, Generation: 2, State: supervise.StateReady, EndedWork: ended}
	launch := &workflowRuntime{pool: d.pool, handlers: d.runner.handlers}
	if err := launch.applyTerminal(t.Context(), architect, supervise.StateReady); err != nil {
		t.Fatalf("report the launch of %s ready: %v", child, err)
	}
	if queued := catchUpRows(t, d.pool, child); len(queued) != 1 {
		t.Fatalf("the ready launch of %s queued %d catch-ups, want one", child, len(queued))
	}
	return d, architect
}

// startFindsReady runs the start row for the architect, which is ready already, and returns the catch-ups queued after it.
func (d *catchUpDelivery) startFindsReady(t *testing.T, row int64, architect supervise.Claim) []record.CatchUp {
	t.Helper()
	start := record.SuperviseRequest{Op: "start", Tree: architect.Tree, Role: claim.RoleArchitect, Generation: 1}
	if err := d.runner.catchUpRunningArchitect(t.Context(), record.OutboxRow{ID: row}, record.Issue{Key: architect.Issue, Tree: architect.Tree}, start, architect); err != nil {
		t.Fatalf("start row %d finds the architect of %s ready: %v", row, architect.Issue, err)
	}
	var queued []record.CatchUp
	for _, row := range catchUpRows(t, d.pool, architect.Issue) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode a queued catch-up of %s: %v", architect.Issue, err)
		}
		queued = append(queued, *payload.(record.Notice).CatchUp)
	}
	return queued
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

const (
	fillWindowSentence = "A person approved version 7 of the primary document"
	fillWindowAsk      = "dispatch://LEGION-1/ask/ask-named"
)

func fillWindowAsks(version int) string {
	return fmt.Sprintf("version %d", version)
}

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
	w.gate = record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: w.pair.Artifact, LatestVersion: 8,
		ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}, Verdict: &record.GateVerdict{Version: 8, Current: true}}
	w.gate.ToldOpen = record.ToldOpenAfter(false, w.gate)
	if open, err := w.put(ctx, w.gate); err != nil || !record.GateOpen(open) || !record.ToldStanding(open) {
		t.Fatalf("the gate after the registration = %#v (%v), want it open on the approval of 7, and told open", open, err)
	}
	told := record.ToldStanding(w.gate)
	w.gate.LatestVersion = 9
	w.gate.ToldOpen = record.ToldOpenAfter(told, w.gate)
	if window, err := w.put(ctx, w.gate); err != nil || record.GateOpen(window) || !record.ToldStanding(window) || !record.DigestOwed(window) {
		t.Fatalf("the gate after version 9 = %#v (%v), want it closed and told open while version 9 owes its digest", window, err)
	}
	return w
}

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

type forwardStore struct {
	fakeRoleListener
	mu        sync.Mutex
	answers   []error
	stored    map[string]record.Notice
	publishes []record.Notice
	keys      []string
}

func (l *forwardStore) Publish(_ context.Context, _, _ string, payload any, key string) (notify.Published, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	notice := unmarked(payload).(record.Notice)
	l.publishes = append(l.publishes, notice)
	l.keys = append(l.keys, key)
	var answer error
	if len(l.answers) > 0 {
		answer = l.answers[0]
		l.answers = l.answers[1:]
	}
	var notDelivered notify.ErrNotDelivered
	if errors.As(answer, &notDelivered) && notDelivered.Reason == fault.EnvoyReceiptTimeout {
		return notify.Published{}, answer
	}
	if _, repeat := l.stored[key]; !repeat {
		if l.stored == nil {
			l.stored = map[string]record.Notice{}
		}
		l.stored[key] = notice
	}
	return notify.Published{}, answer
}

func (l *forwardStore) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return l.Publish(ctx, topic, message, payload, key)
}

func (l *forwardStore) read(key string) (record.Notice, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	notice, stored := l.stored[key]
	return notice, stored
}

func (l *forwardStore) sent() []record.Notice {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.publishes)
}

func (l *forwardStore) sentKeys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.keys)
}

func TestAnUnreadCatchUpGivesNoWithheldApprovalBack(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"the stored notice", "the answer to the next send"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w := newFillWindow(t)
			first, queued := leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
			if err := w.runner.notice(ctx, first, queued); err != nil {
				t.Fatalf("deliver the first catch-up: %v", err)
			}
			sent := w.publisher.published()[0].payload.(record.Notice)
			mustNotName(t, "the first catch-up", sent.CatchUp.Decided, fillWindowSentence)
			w.keptUnclaimed(t, "the first catch-up withheld it")
			w.write(t, "finish the first catch-up", func(ctx context.Context, tx pgx.Tx) error {
				return w.records.FinishOutbox(ctx, tx, first.ID, first.LeaseToken)
			})
			if err := w.digest(ctx); err != nil {
				t.Fatal(err)
			}
			keptCatchUp(t, w.pool, w.records, "LEGION-1", 2, w.now)
			second, later := leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
			if err := w.runner.notice(ctx, second, later); err != nil {
				t.Fatalf("deliver the later catch-up: %v", err)
			}
			mustName(t, "the later catch-up", w.publisher.published()[1].payload.(record.Notice).CatchUp.Decided, fillWindowSentence)
			if row, kept := readKeptApproval(t, w.pool, "LEGION-1"); kept {
				t.Fatalf("the approval is still owed as %+v once the later catch-up told it", row)
			}
			w.write(t, "finish the later catch-up", func(ctx context.Context, tx pgx.Tx) error {
				return w.records.FinishOutbox(ctx, tx, second.ID, second.LeaseToken)
			})

			var err error
			if route == "the stored notice" {
				err = w.runner.unreadKept(ctx, reportedNotice{issue: "LEGION-1", notice: queued, key: queued.PublishKey(first)}, listenerwire.ReasonRecipientRefused)
			} else {
				tree := treeSnapshot{}
				tree.root.Key = "LEGION-1"
				err = w.runner.noticeUnread(ctx, first, queued, tree, "legion-legion-1-architect", "ended")
			}
			if err != nil {
				t.Fatalf("end the first catch-up by %s: %v", route, err)
			}
			if owed := keptDecisions(t, w.pool, w.records, "LEGION-1"); len(owed) != 1 {
				t.Errorf("the daemon owes %s, want the one decision that the first catch-up named", keptRefs(owed))
			}
			if row, kept := readKeptApproval(t, w.pool, "LEGION-1"); kept {
				t.Errorf("the approval is owed again as %+v, which the first catch-up never named and a later one told", row)
			}
		})
	}
}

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
	if sent[1].CatchUp.Decided != sent[0].CatchUp.Decided {
		t.Fatalf("the retry named %q, want the first publish's text again, %q: a retry composed again is a second message to the listener",
			sent[1].CatchUp.Decided, sent[0].CatchUp.Decided)
	}
	mustNotName(t, "the retry the daemon saw answered", sent[1].CatchUp.Decided, fillWindowSentence)
	w.keptUnclaimed(t, "the forward the session holds withheld it")
}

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

type pinFailsOnce struct {
	record.Store
	failed atomic.Bool
}

func (s *pinFailsOnce) KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, first record.FirstPublish,
	withholding *record.Withholding) (record.FirstPublish, error) {
	if s.failed.CompareAndSwap(false, true) {
		return record.FirstPublish{}, errors.New("the pin's transaction did not commit")
	}
	return s.Store.KeepFirstPublish(ctx, tx, id, leaseToken, first, withholding)
}

func TestACatchUpComposedAgainSettlesTheKeptApprovalByTheTextDelivered(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("publish notice to the architect: listener returned 404 Not Found: %w", notify.ErrPublishRefused)
	timedOut := notify.ErrNotDelivered{Reason: fault.EnvoyReceiptTimeout}
	for _, tc := range []struct {
		name     string
		answers  []error
		pinFails bool
		reheld   bool
		later    int
	}{
		{name: "refused in its fill window", answers: []error{refused}},
		{name: "refused in its fill window and again after the digest, delivered after a later version", answers: []error{refused, refused}, later: 10},
		{name: "its pin failed in its fill window", pinFails: true},
		{name: "copied in its fill window by an earlier release, its copy composed after the digest", answers: []error{timedOut}, reheld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w := newFillWindow(t)
			listener := &forwardStore{answers: tc.answers}
			w.runner.notices = listener
			if tc.pinFails {
				w.runner.records = &pinFailsOnce{Store: w.records}
			}

			leased, queued := leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
			err := w.runner.notice(ctx, leased, queued)
			switch {
			case err == nil:
				t.Fatal("the first attempt finished, want it to fail so that the row retries")
			case tc.reheld:
				earlierCopy{issue: "LEGION-1", sent: listener.sent()[0], key: listener.sentKeys()[0], of: leased.ID, due: w.now}.
					inPlaceOfItsNotice(t, w.pool, w.records)
			default:
				w.write(t, "retry the catch-up", func(ctx context.Context, tx pgx.Tx) error {
					return w.records.RetryOutbox(ctx, tx, leased.ID, leased.LeaseToken, w.now, err.Error(), nil)
				})
			}
			if err := w.digest(ctx); err != nil {
				t.Fatal(err)
			}
			for attempt := 2; ; attempt++ {
				leased, queued = leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now.Add(time.Minute))
				err := w.runner.notice(ctx, leased, queued)
				if err == nil {
					break
				}
				if attempt == 3 {
					t.Fatalf("attempt %d after the digest = %v, want it delivered", attempt, err)
				}
				w.write(t, "retry the catch-up", func(ctx context.Context, tx pgx.Tx) error {
					return w.records.RetryOutbox(ctx, tx, leased.ID, leased.LeaseToken, w.now, err.Error(), nil)
				})
				if tc.later != 0 {
					told := record.ToldStanding(w.gate)
					w.gate.LatestVersion = tc.later
					w.gate.ToldOpen = record.ToldOpenAfter(told, w.gate)
					if _, err := w.put(ctx, w.gate); err != nil {
						t.Fatalf("register version %d: %v", tc.later, err)
					}
				}
			}
			sent := listener.sent()
			if want := len(tc.answers) + 1; len(sent) != want {
				t.Fatalf("the listener was sent %d publishes, want %d", len(sent), want)
			}
			if !tc.pinFails {
				mustNotName(t, "the attempt composed in the fill window", sent[0].CatchUp.Decided, fillWindowSentence)
			}
			asked := 9
			if tc.later != 0 {
				asked = tc.later
			}
			keys := listener.sentKeys()
			refusals := 0
			for _, answer := range tc.answers {
				if errors.Is(answer, notify.ErrPublishRefused) {
					refusals++
				}
			}
			delivered := record.AfterRefusals(queued.PublishKey(leased), refusals)
			if keys[len(keys)-1] != delivered {
				t.Fatalf("the delivered attempt went out under %s, want %s", keys[len(keys)-1], delivered)
			}
			stored, held := listener.read(delivered)
			if !held {
				t.Fatalf("the listener holds no forward under %s, the key of the delivered attempt", delivered)
			}
			mustName(t, "the forward the listener holds under the delivered key", stored.CatchUp.Decided, fillWindowSentence, fillWindowAsks(asked))
			if row, standing := readKeptApproval(t, w.pool, "LEGION-1"); standing {
				t.Fatalf("the delivered text named %q, and the kept approval still stands as %+v: a later catch-up asks for it again",
					fillWindowSentence, row)
			}
			if left := keptDecisions(t, w.pool, w.records, "LEGION-1"); len(left) != 0 {
				t.Fatalf("kept after the delivery = %s, want nothing: the delivered text named it", keptRefs(left))
			}

			const later = "dispatch://LEGION-1/ask/later"
			keepDecision(t, w.pool, w.records, "LEGION-1", later, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
			w.write(t, "keep a later approval", func(ctx context.Context, tx pgx.Tx) error {
				return w.records.KeepReadmittedApproval(ctx, tx, "LEGION-1", record.KeptApproval{Step: record.DesignStepSpec,
					Artifact: w.pair.Artifact, Approved: 9, Latest: 10})
			})
			if err := w.runner.settleTold(ctx, leased, queued); err != nil {
				t.Fatalf("settle the delivered catch-up again: %v", err)
			}
			if row, standing := readKeptApproval(t, w.pool, "LEGION-1"); !standing || row.approved != 9 || row.latest != 10 {
				t.Fatalf("after the settle ran again the kept approval = %+v (kept %t), want the later approval of 9 standing", row, standing)
			}
			if left := keptDecisions(t, w.pool, w.records, "LEGION-1"); len(left) != 1 || left[0].Ref != later {
				t.Fatalf("after the settle ran again kept = %s, want %s alone", keptRefs(left), later)
			}
		})
	}
}
