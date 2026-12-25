package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	heldTaskRoot    = "LEGION-310"
	heldTaskChild   = "LEGION-311"
	heldTaskProject = "LEGION"
)

func TestADecisionHeldThroughFailedCardConfirmationReachesALaterDirectStart(t *testing.T) {
	t.Parallel()
	clock := &heldClock{at: time.Now()}
	r := newHeldTaskRig(t, func(r *heldTaskRig) { r.sup.deps.Clock = clock })
	machine, found := r.sup.Machine(r.token)
	if !found {
		t.Fatal("no architect claim")
	}
	ref := "dispatch://" + heldTaskRoot + "/ask/failed-card-confirmation"
	keepDecision(t, r.pool, r.records, heldTaskRoot, ref, r.at)
	var first supervise.RequestDeliver
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		task, named, err := r.engine.ParkedDecisionTask(ctx, tx, r.root)
		if err != nil {
			return err
		}
		kept, err := keptJSON(named)
		first = supervise.RequestDeliver{Claim: r.token, ID: "failed-confirmation", Task: task,
			Phase: r.root.Phase, Generation: r.root.Generation, Kept: kept}
		return err
	}); err != nil {
		t.Fatalf("compose the architect's first task: %v", err)
	}
	r.handleTaskEvent(machine, first)
	cards := tasksOf(r.sup).to(r.token)
	if len(cards) != 1 || cards[0].EventID == "" || !strings.Contains(cards[0].Message, ref) {
		t.Fatalf("the first publication must carry the kept decision %s, got %+v", ref, cards)
	}
	if _, err := r.pool.Exec(r.ctx, `create function refuse_kept_confirmation() returns trigger language plpgsql as $$
		begin raise exception 'planted kept confirmation failure'; end $$;
		create trigger refuse_kept_confirmation before delete on parked_decisions for each row execute function refuse_kept_confirmation()`); err != nil {
		t.Fatalf("plant the confirmation write failure: %v", err)
	}
	r.handleTaskEvent(machine, supervise.StreamTurnStart{Claim: r.token})
	err := machine.Handle(r.ctx, supervise.StreamCardTaken{Claim: r.token, EventID: cards[0].EventID})
	testwait.Returns(t, "the refused card confirmation to finish", machine.Wait)
	if err == nil || !strings.Contains(err.Error(), "planted kept confirmation failure") {
		t.Fatalf("the first card's confirmation must reach the PostgreSQL refusal, got %v", err)
	}
	pending := r.storedDelivery()
	held := keptDecisions(t, r.pool, r.records, heldTaskRoot)
	if pending == nil || pending.ID != first.ID || !pending.ConfirmedAt.IsZero() ||
		len(held) != 1 || held[0].Ref != ref || held[0].HeldBy.Claim != string(r.token) || held[0].HeldBy.Delivery != first.ID {
		t.Fatalf("failed confirmation must keep %s held by unconfirmed delivery %s, got delivery %+v and decisions %+v",
			ref, first.ID, pending, held)
	}

	inside := "dispatch://" + heldTaskRoot + "/ask/kept-during-refusal"
	keepDecision(t, r.pool, r.records, heldTaskRoot, inside, r.at.Add(time.Minute))
	r.readmit()
	r.enqueueStart()
	starts := startRequestsOf(t, r.pool, heldTaskRoot)
	if len(starts) != 1 || !strings.Contains(starts[0].Task, inside) || strings.Contains(starts[0].Task, ref) {
		t.Fatalf("the start composed during the failed confirmation must carry %s alone, got %+v", inside, starts)
	}

	if _, err := r.pool.Exec(r.ctx, "drop trigger refuse_kept_confirmation on parked_decisions"); err != nil {
		t.Fatalf("allow the store to confirm tasks again: %v", err)
	}
	clock.advance(r.sup.deps.Timeouts.Probe)
	retired, err := machine.RetireStoppedTask(r.ctx, first.Phase, first.Generation, first.Entry)
	if err != nil || !retired || r.storedDelivery() != nil {
		t.Fatalf("retire the unconfirmed task: retired=%t, delivery=%+v, error=%v", retired, r.storedDelivery(), err)
	}
	after := "dispatch://" + heldTaskRoot + "/ask/kept-after-retirement"
	keepDecision(t, r.pool, r.records, heldTaskRoot, after, r.at.Add(2*time.Minute))
	r.runRow(r.enqueueStart())
	cards = tasksOf(r.sup).to(r.token)
	if len(cards) != 2 || cards[1].EventID == "" || cards[1].EventID == cards[0].EventID ||
		!strings.Contains(cards[1].Message, after) || !strings.Contains(cards[1].Message, ref) {
		t.Fatalf("the later direct publication must carry the released decision %s with %s, got %+v", ref, after, cards)
	}
}

func TestAKeptDecisionToldByALateCardTakeIsToldOnce(t *testing.T) {
	t.Parallel()
	r := newHeldTaskRig(t)
	firstRef := "dispatch://" + heldTaskRoot + "/ask/late-card-take"
	keepDecision(t, r.pool, r.records, heldTaskRoot, firstRef, r.at)
	r.runRow(r.enqueueStart())
	machine, found := r.sup.Machine(r.token)
	if !found {
		t.Fatal("no architect claim")
	}
	cards := tasksOf(r.sup).to(r.token)
	if len(cards) != 1 || cards[0].EventID == "" || !strings.Contains(cards[0].Message, firstRef) {
		t.Fatalf("the first publication must carry %s, got %+v", firstRef, cards)
	}
	first := cards[0]
	r.handleTaskEvent(machine, supervise.StreamTurnStart{Claim: r.token})
	if held := keptDecisions(t, r.pool, r.records, heldTaskRoot); len(held) != 1 || held[0].Ref != firstRef || held[0].HeldBy.Delivery != first.DeliveryID {
		t.Fatalf("before the card take the decision must remain held by that delivery, got %+v", held)
	}
	r.handleTaskEvent(machine, supervise.StreamCardTaken{Claim: r.token, EventID: first.EventID})
	if p := r.storedDelivery(); p == nil || p.ID != first.DeliveryID || p.ConfirmedAt.IsZero() {
		t.Fatalf("the store must confirm the first card after its late take, got %+v", p)
	}
	if kept := keptDecisions(t, r.pool, r.records, heldTaskRoot); len(kept) != 0 {
		t.Errorf("the late take must consume its kept decision, got %s", keptRefs(kept))
	}
	r.handleTaskEvent(machine, supervise.StreamTurnEnd{Claim: r.token})
	if p := r.storedDelivery(); p != nil {
		t.Fatalf("the first turn ended with its task still pending: %+v", p)
	}

	laterRef := "dispatch://" + heldTaskRoot + "/ask/after-late-card-take"
	keepDecision(t, r.pool, r.records, heldTaskRoot, laterRef, r.at.Add(time.Minute))
	r.readmit()
	r.runRow(r.enqueueStart())
	cards = tasksOf(r.sup).to(r.token)
	if len(cards) != 2 || cards[1].EventID == "" || cards[1].EventID == first.EventID || !strings.Contains(cards[1].Message, laterRef) {
		t.Fatalf("the next direct publication must be a new card carrying %s, got %+v", laterRef, cards)
	}
	if strings.Contains(cards[1].Message, firstRef) {
		t.Errorf("the next direct start repeated the decision %s", firstRef)
	}
	r.handleTaskEvent(machine, supervise.StreamTurnStart{Claim: r.token})
	r.handleTaskEvent(machine, supervise.StreamCardTaken{Claim: r.token, EventID: cards[1].EventID})
	r.handleTaskEvent(machine, supervise.StreamTurnEnd{Claim: r.token})

	before := machine.Claim()
	if before.Locator == nil {
		t.Fatal("no running architect locator before relaunch")
	}
	r.handleTaskEvent(machine, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *before.Locator, Kind: runtime.Gone, At: time.Now(),
	}})
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	r.bootArchitect(machine, "the relaunched architect")
	after := machine.Claim()
	if after.Generation <= before.Generation || !supervise.SaidReady(after.State) {
		t.Fatalf("the architect did not reach ready at a later launch: before=%d after=%d state=%s",
			before.Generation, after.Generation, after.State)
	}
	ready := &workflowRuntime{pool: r.pool, records: r.records, log: quietLogger(), handlers: []intake.Handler{r.engine, r.admission}}
	if err := ready.applyTerminal(r.ctx, after, supervise.StateReady); err != nil {
		t.Fatalf("apply ready for launch %d: %v", after.Generation, err)
	}
	var current bool
	for _, row := range catchUpRows(t, r.pool, heldTaskRoot) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		if notice, ok := payload.(record.Notice); ok && notice.CatchUp != nil && notice.CatchUp.Launch == after.Generation {
			current = true
		}
	}
	if !current {
		t.Fatalf("no catch-up was queued for the relaunched architect at launch %d", after.Generation)
	}
	if count := namingRef(catchUpsNaming(t, r.pool, heldTaskRoot, 0, firstRef)); count != 0 {
		t.Fatalf("%d catch-ups repeated the decision %s after its direct take", count, firstRef)
	}
}

func TestAHeldTaskIsSentWithoutTheDecisionsAHandOverGaveToTheChild(t *testing.T) {
	t.Parallel()
	rig := newHeldTaskRig(t)
	rig.waitForSlot()
	onTheRoot := rig.decide(heldTaskRoot)
	onTheChild := rig.decide(heldTaskChild)
	rig.runRow(rig.enqueueStart())
	pending := rig.pending()
	if pending == nil || !strings.Contains(pending.Task, onTheRoot) || !strings.Contains(pending.Task, onTheChild) {
		t.Fatalf("the architect's held task = %#v, want the start's task naming %s and %s", pending, onTheRoot, onTheChild)
	}
	if tasks := tasksOf(rig.sup).to(rig.token); len(tasks) != 0 {
		t.Fatalf("the lingering root's architect was published %#v, want the task held while nobody hears it", tasks)
	}
	held := keptDecisions(t, rig.pool, rig.records, heldTaskRoot)
	if len(held) != 2 {
		t.Fatalf("%s keeps %s, want both decisions standing, held by the task the claim took: a held task's decisions are "+
			"told at its own confirmation, not when it is queued", heldTaskRoot, keptRefs(held))
	}
	for _, kept := range held {
		if kept.HeldBy.Claim != string(rig.token) || kept.HeldBy.Delivery != pending.ID {
			t.Fatalf("%s keeps %#v, want it held by the delivery the claim queued the task as", heldTaskRoot, kept)
		}
	}

	rig.linger()
	rig.handOver()
	if kept := keptDecisions(t, rig.pool, rig.records, heldTaskChild); len(kept) != 1 || kept[0].Ref != onTheChild {
		t.Fatalf("the handed-over child keeps %s, want the one decision the held task named of it", keptRefs(kept))
	}

	rig.readmit()
	rig.runRow(rig.enqueueStart())
	tasks := tasksOf(rig.sup).to(rig.token)
	if len(tasks) != 1 {
		t.Fatalf("the architect was published %d tasks, want the held task sent once once its root ran again: %#v", len(tasks), tasks)
	}
	if !strings.Contains(tasks[0].Message, onTheRoot) {
		t.Fatalf("the task %q does not name %s, the decision still owed to this root", tasks[0].Message, onTheRoot)
	}
	if strings.Contains(tasks[0].Message, onTheChild) {
		t.Fatalf("the task %q names %s, which the hand-over gave to %s's own architect", tasks[0].Message, onTheChild, heldTaskChild)
	}
	sent := rig.storedDelivery()
	if sent == nil || sent.Task != tasks[0].Message {
		t.Fatalf("the stored task = %#v, want the text the publish carried", sent)
	}
	if named := rig.named(*sent); len(named.Decisions) != 1 || named.Decisions[0].Ref != onTheRoot {
		t.Fatalf("the stored task names %#v, want %s alone", named.Decisions, onTheRoot)
	}
	restored := rig.restoredPending()
	if restored == nil || restored.Task != tasks[0].Message {
		t.Fatalf("the task a restart restores = %#v, want the one this send carried", restored)
	}
}

// claim (supervise.Claim.DeliveredRows) so no retry gives it again, and a publish would tell this
func TestAHeldTaskNamingOnlyTheHandedOverChildsDecisionsIsRetired(t *testing.T) {
	t.Parallel()
	rig := newHeldTaskRig(t)
	rig.waitForSlot()
	onTheChild := rig.decide(heldTaskChild)
	rig.runRow(rig.enqueueStart())
	if pending := rig.pending(); pending == nil || !strings.Contains(pending.Task, onTheChild) {
		t.Fatalf("the architect's held task = %#v, want the start's task naming %s", pending, onTheChild)
	}

	rig.linger()
	rig.handOver()
	if kept := keptDecisions(t, rig.pool, rig.records, heldTaskChild); len(kept) != 1 || kept[0].Ref != onTheChild {
		t.Fatalf("the handed-over child keeps %s, want the one decision the held task named of it", keptRefs(kept))
	}

	rig.readmit()
	rig.runRow(rig.enqueueStart())
	if tasks := tasksOf(rig.sup).to(rig.token); len(tasks) != 0 {
		t.Fatalf("the architect was published %#v, want a task that names nothing of its own tree retired rather than sent", tasks)
	}
	if pending := rig.pending(); pending != nil {
		t.Fatalf("the claim still holds %#v, want the held task retired", pending)
	}
	if stored := rig.storedDelivery(); stored != nil {
		t.Fatalf("the store still holds %#v, want the retired task gone from it", stored)
	}
}

func TestTheHeldTaskOfARootAHandOverCarriedInKeepsItsPhaseWhenADecisionLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-312"
	steps := config.DesignGateRootIssues.Steps()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: heldTaskProject, Tree: key, Title: "Carried", Phase: phase.Implementing,
		Generation: 2, Status: "in_progress", Rank: "A", LastDispatchSeq: 1})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: key, Generation: 2})
	}); err != nil {
		t.Fatalf("record %s as a root a hand-over created at generation 2: %v", key, err)
	}
	root := readIssue(t, pool, key)
	if root == nil || root.HandedOverFrom != "" {
		t.Fatalf("the carried root = %+v, want it recorded with the hand-over mark cleared, as its promotion leaves it", root)
	}

	token := mustClaimToken(t, key, claim.RoleArchitect)
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	kept := record.DecisionMark{Issue: key, Ref: "dispatch://" + key + "/ask/ask-0001", Decision: record.DecisionAskAnswered,
		Actor: "user:alice", At: at}
	replaced := record.DecisionMark{Issue: key, Ref: "dispatch://" + key + "/ask/ask-0002", Decision: record.DecisionAskAnswered,
		Actor: "user:alice", At: at.Add(time.Minute)}
	named := record.KeptDecisions{Decisions: []record.DecisionMark{kept, replaced}}
	if _, err := pool.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, held_by_claim, held_by_delivery)
		values ($1, $2, $3, $4, $5, $6, 'outbox:7'), ($1, $7, $3, $4, $8, null, null)`,
		key, kept.Ref, string(kept.Decision), kept.Actor, kept.At, string(token), replaced.Ref, at.Add(time.Hour)); err != nil {
		t.Fatalf("keep the decisions of %s, the first held by the architect's task: %v", key, err)
	}
	decided, _ := workflow.KeptDecisionsTask(workflow.KeptGates{}, steps, key, named)
	derived := workflow.ArchitectStartTask(workflow.ArchitectStart{Root: *root, Carried: true, Gate: record.TreeGate{Steps: steps},
		Decided: decided})
	if !strings.Contains(derived, workflow.ArchitectCarriedPhaseLabel) {
		t.Fatalf("the derived task = %q, want the carried shape: the case's premise", derived)
	}
	const reworded = " A later release's own closing words."
	held := derived + reworded
	encoded, err := json.Marshal(named)
	if err != nil {
		t.Fatalf("encode what the held task names: %v", err)
	}

	w := &workflowRuntime{pool: pool, records: records, gatedSteps: steps}
	narrow := func(entry int64) string {
		t.Helper()
		task, _, _, err := w.rootTask(ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key, Role: claim.RoleArchitect},
			supervise.Delivery{ID: "outbox:7", Task: held, Kept: encoded, Entry: entry})
		if err != nil {
			t.Fatalf("narrow the held task of %s at entry %d: %v", key, entry, err)
		}
		return task
	}
	stays, _ := workflow.KeptDecisionsTask(workflow.KeptGates{}, steps, key, record.KeptDecisions{Decisions: []record.DecisionMark{kept}})
	task := narrow(1)
	want := workflow.ArchitectStartTask(workflow.ArchitectStart{Root: *root, Carried: true, Gate: record.TreeGate{Steps: steps},
		Decided: stays})
	if task != want {
		t.Fatalf("the narrowed task of the carried root = %q, want %q: the take-the-phase-up instruction, naming the one decision the task still holds", task, want)
	}
	if strings.Contains(task, replaced.Ref) || strings.Contains(task, reworded) {
		t.Fatalf("the narrowed task %q still names %s, which a newer decision replaced, or keeps the held text's own words", task, replaced.Ref)
	}
	if task := narrow(0); task != stays {
		t.Fatalf("the narrowed task of a held task of no entry = %q, want the decisions' own text %q", task, stays)
	}
}

func TestTheHeldTaskOfAnEarlierReleaseNamesNoApprovalOfTheDecisionsStepWhenItIsNarrowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-313"
	steps := config.DesignGateRootIssues.Steps()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: heldTaskProject, Tree: key, Title: "Kept of an earlier release",
		Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1})

	token := mustClaimToken(t, key, claim.RoleArchitect)
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	kept := record.DecisionMark{Issue: key, Ref: "dispatch://" + key + "/ask/ask-0001", Decision: record.DecisionAskAnswered,
		Actor: "user:alice", At: at}
	replaced := record.DecisionMark{Issue: key, Ref: "dispatch://" + key + "/ask/ask-0002", Decision: record.DecisionAskAnswered,
		Actor: "user:alice", At: at.Add(time.Minute)}
	const earlierStep = record.DesignStep("decisions")
	if earlierStep.Valid() {
		t.Fatalf("the step %q is one this release records: the case's premise", earlierStep)
	}
	named := record.KeptDecisions{Decisions: []record.DecisionMark{kept, replaced},
		KeptApproval: record.KeptApproval{Step: earlierStep, Approved: 3, Latest: 5}}
	if _, err := pool.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, held_by_claim, held_by_delivery)
		values ($1, $2, $3, $4, $5, $6, 'outbox:9'), ($1, $7, $3, $4, $8, null, null)`,
		key, kept.Ref, string(kept.Decision), kept.Actor, kept.At, string(token), replaced.Ref, at.Add(time.Hour)); err != nil {
		t.Fatalf("keep the decisions of %s, the first held by the architect's task: %v", key, err)
	}
	encoded, err := json.Marshal(named)
	if err != nil {
		t.Fatalf("encode what the held task names: %v", err)
	}

	w := &workflowRuntime{pool: pool, records: records, gatedSteps: steps}
	task, rewritten, _, err := w.rootTask(ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key, Role: claim.RoleArchitect},
		supervise.Delivery{ID: "outbox:9", Task: "The task an earlier release wrote.", Kept: encoded})
	if err != nil {
		t.Fatalf("narrow the held task of %s: %v", key, err)
	}
	want, _ := workflow.KeptDecisionsTask(workflow.KeptGates{}, steps, key, record.KeptDecisions{Decisions: []record.DecisionMark{kept}})
	if task != want {
		t.Fatalf("the narrowed task = %q, want %q: the one decision the task still holds, and no approval of the step %q",
			task, want, earlierStep)
	}
	var holds record.KeptDecisions
	if err := json.Unmarshal(rewritten, &holds); err != nil {
		t.Fatalf("decode what the narrowed delivery holds: %v (%s)", err, rewritten)
	}
	if holds.KeptApproval != (record.KeptApproval{}) || len(holds.Decisions) != 1 || holds.Decisions[0].Ref != kept.Ref {
		t.Fatalf("the narrowed delivery holds %+v, want the one decision %s and no approval", holds, kept.Ref)
	}
}

type heldTaskRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	trees     *store.Store
	sup       *supervisor
	runner    *outbox
	conn      *fake.Conn
	token     claim.Token
	root      record.Issue
	child     record.Issue
	at        time.Time
	decided   int
}

type heldTaskOption func(*heldTaskRig)

func newHeldTaskRig(t *testing.T, options ...heldTaskOption) *heldTaskRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: heldTaskProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	trees := outboxTreeStore(t, pool, heldTaskRoot)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = keptClaimStore{Store: trees}
	answers := &workflowRuntime{pool: pool, records: records, engine: engine}
	sup.deps.RootHears = answers.rootHears
	sup.deps.RootTask = answers.rootTask
	conn := fake.NewConn()
	token := mustClaimToken(t, heldTaskRoot, claim.RoleArchitect)
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	parent := heldTaskRoot
	rig := &heldTaskRig{
		t: t, ctx: ctx, pool: pool, records: records, engine: engine,
		admission: admit.New(records, engine, 2, heldTaskProject, quietLogger()),
		trees:     trees, sup: sup, conn: conn, token: token,
		at: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC),
		root: record.Issue{Key: heldTaskRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: heldTaskProject, Tree: heldTaskRoot, Title: "Root", Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", Rank: "A", LastDispatchSeq: 1},
		child: record.Issue{Key: heldTaskChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: heldTaskProject, Tree: heldTaskRoot, Parent: &parent, Title: "Child", Phase: phase.Planning,
			Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1},
	}
	rig.runner = &outbox{
		log: quietLogger(), pool: pool, dispatchProject: heldTaskProject, records: records, supervisor: sup,
		notices: &outboxPublisher{}, handlers: []intake.Handler{engine, rig.admission}, engine: engine, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + heldTaskRoot}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	rig.put(rig.root)
	rig.put(rig.child)
	for _, option := range options {
		option(rig)
	}
	rig.launchArchitect()
	return rig
}

func (r *heldTaskRig) put(issue record.Issue) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, issue)
}

func (r *heldTaskRig) launchArchitect() {
	r.t.Helper()
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: heldTaskRoot,
		Issue: heldTaskRoot, Role: claim.RoleArchitect, State: supervise.StateQueued}, "")
	if err != nil {
		r.t.Fatalf("create the architect claim: %v", err)
	}
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token}); err != nil {
		r.t.Fatalf("spawn the architect: %v", err)
	}
	r.bootArchitect(machine, "the architect")
	if got := machine.Claim().State; !supervise.SaidReady(got) {
		r.t.Fatalf("the architect after its ready = %s, want a claim that can be published a task", got)
	}
}

func (r *heldTaskRig) bootArchitect(machine *supervise.Machine, who string) {
	r.t.Helper()
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.token, Generation: launch},
		supervise.RequestRegister{Claim: r.token, Generation: launch, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: r.token, Generation: launch, Session: "ses-architect"},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s: %v", ev, who, err)
		}
	}
	testwait.Returns(r.t, who+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *heldTaskRig) handleTaskEvent(machine *supervise.Machine, ev supervise.Event) {
	r.t.Helper()
	if err := machine.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for the architect: %v", ev, err)
	}
	testwait.Returns(r.t, "the architect's machine decisions to finish", machine.Wait)
}

func (r *heldTaskRig) decide(issue string) string {
	r.t.Helper()
	r.decided++
	ref := fmt.Sprintf("dispatch://%s/ask/ask-%04d", issue, r.decided)
	r.at = r.at.Add(time.Minute)
	outcome := record.RelayNone
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(r.ctx, tx, heldTaskRoot)
		if err != nil || stored == nil {
			return err
		}
		outcome, err = record.RelayParkedDecision(r.ctx, tx, r.records, issue, *stored, true,
			record.ParkedDecision{Ref: ref, Decision: record.DecisionAskAnswered,
				Actor: "user:alice", At: r.at}, record.Notice{}, nil)
		return err
	}); err != nil {
		r.t.Fatalf("keep the decision %s: %v", ref, err)
	}
	if outcome != record.RelayKept && outcome != record.RelaySent {
		r.t.Fatalf("the decision %s on %s was not kept: outcome %v", ref, issue, outcome)
	}
	return ref
}

func (r *heldTaskRig) waitForSlot() {
	r.t.Helper()
	r.root.Status, r.root.HandedOver, r.root.LingerUntil = "todo", true, nil
	r.put(r.root)
}

func (r *heldTaskRig) linger() {
	r.t.Helper()
	until := time.Now()
	r.root.Phase, r.root.Status, r.root.LingerUntil = phase.Done, "done", &until
	r.put(r.root)
}

func (r *heldTaskRig) readmit() {
	r.t.Helper()
	r.root.Generation++
	r.root.TreeGeneration = r.root.Generation
	r.root.Phase, r.root.Status, r.root.LingerUntil = phase.Admitted, "in_progress", nil
	readmitOutboxRoot(r.t, r.pool, r.records, r.root)
}

func (r *heldTaskRig) enqueueStart() int64 {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		task, named, err := r.engine.ParkedDecisionTask(r.ctx, tx, r.root)
		if err != nil {
			return err
		}
		return r.engine.EnqueueNaming(r.ctx, tx, r.root.Key, r.root.Key, record.SuperviseRequest{Op: "start",
			Tree: r.root.Tree, Role: claim.RoleArchitect, Generation: r.root.Generation, Task: task, Kept: named},
			named, time.Now())
	}); err != nil {
		r.t.Fatalf("enqueue the architect start of generation %d: %v", r.root.Generation, err)
	}
	var id int64
	if err := r.pool.QueryRow(r.ctx, "select max(id) from outbox").Scan(&id); err != nil {
		r.t.Fatalf("read the start row just enqueued: %v", err)
	}
	return id
}

func (r *heldTaskRig) runRow(id int64) {
	r.t.Helper()
	var row record.OutboxRow
	if err := r.pool.QueryRow(r.ctx, "select id, kind, issue, payload from outbox where id = $1",
		id).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		r.t.Fatalf("read outbox row %d: %v", id, err)
	}
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	if err := r.runner.execute(r.ctx, row); err != nil {
		r.t.Fatalf("run outbox row %d: %v", row.ID, err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(r.ctx, tx, row.ID, row.LeaseToken)
	}); err != nil {
		r.t.Fatalf("finish outbox row %d: %v", row.ID, err)
	}
	if machine, found := r.sup.Machine(r.token); found {
		testwait.Returns(r.t, "the architect's machine's decisions in flight to end", machine.Wait)
	}
}

func (r *heldTaskRig) handOver() {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutHandover(r.ctx, tx, record.Handover{Issue: heldTaskChild, Tree: r.root.Tree,
			Generation: r.root.Generation})
	}); err != nil {
		r.t.Fatalf("record the hand-over of %s: %v", heldTaskChild, err)
	}
	seq := r.child.LastDispatchSeq + 1
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("hand-over:%s:%d", heldTaskChild, seq),
		intake.DispatchIssue{Key: heldTaskChild, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: "todo", Title: r.child.Title, Parent: heldTaskRoot, Rank: r.child.Rank, HandedOver: true},
		r.engine, r.admission)
	carried := readIssue(r.t, r.pool, heldTaskChild)
	if carried == nil || carried.Tree != heldTaskChild {
		r.t.Fatalf("the handed-over child = %+v, want a tree of its own", carried)
	}
	r.child = *carried
}

func (r *heldTaskRig) pending() *supervise.Delivery {
	r.t.Helper()
	machine, found := r.sup.Machine(r.token)
	if !found {
		r.t.Fatalf("%s has no architect claim", heldTaskRoot)
	}
	return machine.Claim().Pending
}

func (r *heldTaskRig) storedDelivery() *supervise.Delivery {
	r.t.Helper()
	c, found, err := r.trees.ReadClaim(r.ctx, r.token)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	if !found {
		r.t.Fatalf("%s has no stored architect claim", heldTaskRoot)
	}
	return c.Pending
}

func (r *heldTaskRig) restoredPending() *supervise.Delivery {
	r.t.Helper()
	stored, err := snapshotClaims(r.ctx, r.trees, "legion")
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps = r.sup.deps
	tasksOf(sup).heldThrough(sup)
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	machine, found := sup.Machine(r.token)
	if !found {
		r.t.Fatalf("the restored daemon has no architect claim of %s", heldTaskRoot)
	}
	return machine.Claim().Pending
}

func (r *heldTaskRig) named(d supervise.Delivery) record.KeptDecisions {
	r.t.Helper()
	var kept record.KeptDecisions
	if len(d.Kept) == 0 {
		return kept
	}
	if err := json.Unmarshal(d.Kept, &kept); err != nil {
		r.t.Fatalf("decode what the task names: %v", err)
	}
	return kept
}
