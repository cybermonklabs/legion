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

// catchUpDelivery runs a queued catch-up through the root architect's delivery path.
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

func TestACatchUpDeliveredFromALegacyRowOmitsGateState(t *testing.T) {
	t.Parallel()
	d := newCatchUpDelivery(t)
	const root = "LEGION-1"
	oldGates := []record.CatchUpGate{
		{Step: record.DesignStepSpec, Gated: true, Artifact: "artifact-spec", Version: 7, Approved: 7, Open: true},
	}
	legacy := record.Notice{Kind: "catch-up", Role: "architect", Reason: "legacy queue-time reason",
		CatchUp: &record.CatchUp{Generation: 1, Launch: 1, CatchUpTree: record.CatchUpTree{
			HandedOver: true, Carried: true, Gates: oldGates, Issues: []record.CatchUpIssue{},
		}}}
	enqueueOutbox(t, d.pool, d.records, mustOutboxRow(t, root, legacy, d.now))
	d.write(t, "seed a frozen gate with a later draft", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.PutGate(ctx, tx, record.DesignGate{Issue: root, Step: record.DesignStepSpec,
			ArtifactID: "artifact-spec", LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 1}})
	})

	queued, published := d.deliver(t)
	if !queued.CatchUp.Carried || !reflect.DeepEqual(queued.CatchUp.Gates, oldGates) {
		t.Fatalf("legacy row lost the gate shape before delivery: %+v", queued.CatchUp)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want one catch-up", len(published))
	}
	delivered := published[0]
	if len(delivered.CatchUp.Gates) != 0 || delivered.CatchUp.Carried {
		t.Fatalf("the delivered catch-up reports legacy gate status: %+v", delivered.CatchUp)
	}
	if !strings.Contains(delivered.Reason, `Previously approved primary document "artifact-spec", version 7.`) ||
		strings.Contains(delivered.Reason, "version 8") || strings.Contains(delivered.Reason, legacy.Reason) {
		t.Fatalf("the catch-up lost the exact previous approval or reported the draft: %q", delivered.Reason)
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

// Delivery restates the hand-over that stands in the current generation, not the old gate carry.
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
		{name: "the handed-over root's old gate carry does not change the notice",
			before: &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1},
			after:  &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1, GateCarried: true},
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
	for _, source := range []string{"none", "legacy gate", "current approval"} {
		t.Run(source, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			ref := "dispatch://LEGION-1/spec"
			requested := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
			d.write(t, "record the earlier-release document", func(ctx context.Context, tx pgx.Tx) error {
				return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec,
					ArtifactID: "artifact-1", LatestVersion: 3})
			})
			d.write(t, "keep the person's changes request", func(ctx context.Context, tx pgx.Tx) error {
				return d.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: ref,
					Decision: record.DecisionDesignChangesRequested, Actor: "user:alice", At: requested, Seq: 10,
					Artifact: "artifact-1", Version: 3})
			})
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			approval := record.EventMark{Seq: 12, At: requested.Add(time.Hour)}
			switch source {
			case "legacy gate":
				version := 3
				d.write(t, "record the legacy approval", func(ctx context.Context, tx pgx.Tx) error {
					return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1",
						LatestVersion: version, ApprovedVersion: &version, ApprovedMark: approval})
				})
			case "current approval":
				d.write(t, "record the current approval", func(ctx context.Context, tx pgx.Tx) error {
					_, err := d.records.RecordDesignApproval(ctx, tx, "LEGION-1", "artifact-1", record.DesignStepSpec, 3, approval)
					return err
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
			if want := source == "none"; strings.Contains(delivered.Decided, ref) != want {
				t.Fatalf("the delivered catch-up names %q, want the changes request named: %t", delivered.Decided, want)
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
	keptReceiptSentence = "A person approved version 7 of the primary document"
	keptReceiptAsk      = "dispatch://LEGION-1/ask/ask-named"
)

func keptReceiptCatchUp(t *testing.T) (*catchUpDelivery, record.KeptApproval) {
	t.Helper()
	d := newCatchUpDelivery(t)
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}
	d.write(t, "keep the re-admission's approval", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.KeepReadmittedApproval(ctx, tx, "LEGION-1", pair)
	})
	keepDecision(t, d.pool, d.records, "LEGION-1", keptReceiptAsk, time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	if row, kept := readKeptApproval(t, d.pool, "LEGION-1"); !kept || row.claimedBy == 0 {
		t.Fatalf("the queued catch-up did not claim the approval: %+v (kept %t)", row, kept)
	}
	d.write(t, "import the legacy approval and its unsettled draft", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec,
			ArtifactID: pair.Artifact, LatestVersion: 9, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7},
			Verdict: &record.GateVerdict{Version: 8, Current: true}, ToldOpen: new(true)})
	})
	return d, pair
}

func TestACatchUpDeliversAndSettlesAKeptApprovalDespiteTheLegacyStanding(t *testing.T) {
	t.Parallel()
	d, pair := keptReceiptCatchUp(t)
	queued, published := d.deliver(t)
	if queued.CatchUp.Kept == nil || queued.CatchUp.Kept.KeptApproval != pair {
		t.Fatalf("the queued catch-up holds %+v, want the original receipt %+v", queued.CatchUp.Kept, pair)
	}
	mustName(t, "the queued catch-up", queued.CatchUp.Decided, keptReceiptSentence, "version 8", keptReceiptAsk)
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want one catch-up", len(published))
	}
	delivered := published[0].CatchUp
	mustName(t, "the delivered catch-up", delivered.Decided, keptReceiptSentence, "version 9", keptReceiptAsk)
	if !reflect.DeepEqual(delivered.Kept, queued.CatchUp.Kept) {
		t.Fatalf("the delivered catch-up keeps %+v, want what its row claimed, %+v", delivered.Kept, queued.CatchUp.Kept)
	}
	if row, kept := readKeptApproval(t, d.pool, "LEGION-1"); kept {
		t.Fatalf("the delivered approval was not settled: %+v", row)
	}
	if left := keptDecisions(t, d.pool, d.records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("the delivered ordinary decision was not settled: %v", keptRefs(left))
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

func (l *forwardStore) sent() ([]record.Notice, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.publishes), len(l.stored)
}

func TestACatchUpRetryPreservesAnApprovalOmittedByAnEarlierRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d, pair := keptReceiptCatchUp(t)
	lost := errors.New("the listener stored the forward but the reply was lost")
	listener := &forwardStore{answers: []error{lost}}
	d.runner.notices = listener

	leased, queued := leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	older, markKey := queued.Published(leased.ID)
	publishKey := queued.PublishKey(leased)
	oldText := *older.CatchUp
	oldText.Decided = keptReceiptAsk
	older.CatchUp = &oldText
	d.write(t, "import the earlier release's pre-publish receipt", func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := d.records.MarkProcessed(ctx, tx, record.KeptApprovalWithheldSource, markKey)
		if err == nil && !fresh {
			t.Fatal("the old publish already had a withholding receipt")
		}
		return err
	})
	if _, err := listener.Publish(ctx, "", "", older, publishKey); !errors.Is(err, lost) {
		t.Fatalf("the old listener returned %v, want the lost reply", err)
	}
	d.write(t, "retry after the upgrade", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.RetryOutbox(ctx, tx, leased.ID, leased.LeaseToken, d.now, lost.Error(), record.OutboxRetryWait{})
	})
	leased, queued = leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	if err := d.runner.notice(ctx, leased, queued); err != nil {
		t.Fatalf("retry the catch-up: %v", err)
	}
	sent, forwarded := listener.sent()
	if len(sent) != 2 || forwarded != 1 {
		t.Fatalf("the listener received %d publishes and stored %d forwards, want two attempts at one forward", len(sent), forwarded)
	}
	mustName(t, "the retry", sent[1].CatchUp.Decided, keptReceiptSentence, "version 9", keptReceiptAsk)
	stored, found := listener.read(publishKey)
	if !found || stored.CatchUp.Decided != keptReceiptAsk {
		t.Fatalf("the session received %+v, want the earlier forward that did not name the approval", stored.CatchUp)
	}
	want := keptApprovalRow{approved: pair.Approved, latest: pair.Latest}
	if row, kept := readKeptApproval(t, d.pool, "LEGION-1"); !kept || row != want {
		t.Fatalf("kept approval after retry = %+v (kept %t), want it still available: %+v", row, kept, want)
	}
	if left := keptDecisions(t, d.pool, d.records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("the ordinary decision from the earlier forward was not settled: %v", keptRefs(left))
	}
}

func TestACatchUpDoesNotSpendAReplacementApprovalKeptDuringPublish(t *testing.T) {
	t.Parallel()
	d, pair := keptReceiptCatchUp(t)
	replacement := pair
	replacement.Approved, replacement.Latest = 8, 10
	d.publisher.hook = func() error {
		return store.Transact(t.Context(), d.pool, func(ctx context.Context, tx pgx.Tx) error {
			return d.records.KeepReadmittedApproval(ctx, tx, "LEGION-1", replacement)
		})
	}
	_, published := d.deliver(t)
	d.publisher.ranHook(t)
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want one catch-up", len(published))
	}
	mustName(t, "the published catch-up", published[0].CatchUp.Decided, keptReceiptSentence, keptReceiptAsk)
	want := keptApprovalRow{approved: replacement.Approved, latest: replacement.Latest}
	if row, kept := readKeptApproval(t, d.pool, "LEGION-1"); !kept || row != want {
		t.Fatalf("kept approval after publishing the earlier receipt = %+v (kept %t), want %+v", row, kept, want)
	}
	if left := keptDecisions(t, d.pool, d.records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("the ordinary decision was not settled: %v", keptRefs(left))
	}
}
