package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The work hold (`gates.hold: work`, steps 1 to 7 of its spec under `work`) and the start hold
// (`start`) as the outbox runs the rows the workflow writes for them: the close's messages and
// stops, every start of a phase worker of a held tree, the opening's starts, every row of a merger
// that is not at work, which waits under either value, and the starts and wakes of a merger at
// work, which no value of the hold holds. Each test runs the daemon's own engine, admission and
// outbox over a database of its own, with a supervisor whose claims live in the daemon's real
// store and whose runtime is the fake one, on a clock the test holds (heldClock): every deadline
// the daemon names is a timer the test fires.

// holdSentence is the sentence the close message adds under `work` after today's first one, which
// every opening task repeats after that first sentence (spec step 2). It is written out here, never
// read from the code under test.
const holdSentence = "The deployment holds the tree's work until every gated step stands open again: no phase " +
	"starts, and the daemon stops each phase worker but a merger at work, with its session kept, when its turn ends " +
	"or 2 minutes after this message."

// architectCloseEnding ends the close message under `work` to an architect, which the hold stops
// not. It is written out here, never read from the code under test.
const architectCloseEnding = "Your own work goes on, and a step that you report starts nothing until every gated step stands open again."

// holdGrace is how long after the close message reached a claim its turn is cut (spec step 3).
const holdGrace = 2 * time.Minute

// holdTree is the tree a work-hold rig holds: its root, which is its own tree and its one member,
// the Dispatch project of its issues, the document of its gated spec and the version a person
// approved, the phase the root stands in, the deployment's hold, the steps the deployment gates,
// the spec alone where steps is nil, and the version of the spec the root's phase holder and its
// architect took (took).
//
// By default took is the version whose approval opens the gate in the rig's cases. That is above
// the approved version, a state no writer of the told rows makes: each holder took that version,
// so the record owes it no news of that approval (record.OwedNews). The default stays so because
// the tester's opening-text cases pin the opening task word for word, with no news after its work
// (TestWorkHoldStartsAStopMadeWhileTheOpeningCommitsWithTheOpeningsTask among them). So in a
// default case the merger's start waits for no news (mergerWaitsForItsNews), a start carries no
// news, and the opening tells each live holder the open message with the words that nothing its
// issue holds changed since that version (openingDelivery, openedTo).
//
// A case that holds the news an opening's start carries seeds took at the approved version
// (withNews), as a phase's first start records it (record.Store.BaselineTold). Each approval of a
// later version then owes the holders its news, and the design_changes row that approval queues
// records what changed (outboxDispatch answers no changed section). The merger's start waits until
// that is recorded, and a start carries that news after its work (heldNews).
//
// deployment is the roles a step may name, as the deployment gives the rig's engine them
// (workflow.Config.Deployment), Legion's own where it sets none; the outbox judges each
// merge-forward message by the engine's (outbox.deployment), as attach wires it.
type holdTree struct {
	key, project, document string
	approved, took         int
	at                     phase.Phase
	hold                   config.Hold
	steps                  []record.DesignStep
	deployment             planwords.Deployment
}

// withNews is tree with its holders' told rows at the approved version, so each approval of a later
// version owes them its news (holdTree).
func (tree holdTree) withNews() holdTree {
	tree.took = tree.approved
	return tree
}

// legionTree is LEGION-208 standing in at under hold, its spec (artifact-208) approved at version
// 3, and version 4 taken by its holders.
func legionTree(at phase.Phase, hold config.Hold) holdTree {
	return holdTree{key: "LEGION-208", project: "LEGION", document: "artifact-208", approved: 3, took: 4, at: at, hold: hold}
}

// carriedTree is F3's root: ACME-2694 implementing, its spec (F3's document) approved at version
// 24, which Dispatch carried onto version 46 after an exact undo, version 46 taken by its holders.
func carriedTree() holdTree {
	return holdTree{key: "ACME-2694", project: "ACME", document: "aec8fb48-fd46-458a-99a3-a1b199a46b38", approved: 24, took: 46,
		at: phase.Implementing, hold: config.HoldWork}
}

type workHoldRig struct {
	t            *testing.T
	ctx          context.Context
	tree         holdTree
	tokenProject string
	pool         *store.Pool
	records      record.Store
	trees        *store.Store
	engine       *workflow.Engine
	admission    *admit.Admission
	sup          *supervisor
	rt           *fake.Runtime
	clock        *heldClock
	publisher    *holderPublisher
	runner       *outbox
	conns        map[claim.Role]*fake.Conn
	facts        int
	// refuseHoldRead, where set, refuses every read of a tree's work hold row while it is true, by
	// the claims of each supervisor a restart builds (supervise, refusedHoldRead).
	refuseHoldRead *atomic.Bool
}

func newWorkHoldRig(t *testing.T, tree holdTree) *workHoldRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	tokenProject, err := claim.ProjectToken(tree.project)
	if err != nil {
		t.Fatal(err)
	}
	approved := tree.approved
	if tree.steps == nil {
		tree.steps = config.DesignGateRootIssues.Steps()
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: tree.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: tree.project, Tree: tree.key, Title: "a held root", Phase: tree.at, Generation: 1, Status: workflow.PhaseStatus(tree.at),
			Rank: "U", LastDispatchSeq: 5}); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: tree.key, Step: record.DesignStepSpec, ArtifactID: tree.document,
			LatestVersion: tree.approved, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 3}, EverOpened: true}); err != nil {
			return err
		}
		// The root's phase holder and its architect took version took of the spec (holdTree).
		for _, audience := range []record.DesignAudience{record.AudienceHolder, record.AudienceArchitect} {
			if err := records.RaiseTold(ctx, tx, tree.key, audience, "", []record.NewsItem{{Step: record.DesignStepSpec, To: tree.took}},
				time.Now().UTC()); err != nil {
				return err
			}
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: tree.key, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + tree.key, HeadSHA: "head1", Failing: []string{}})
	}); err != nil {
		t.Fatalf("seed the held tree: %v", err)
	}
	holdSlot(t, pool, tree.key)
	trees, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(trees.Close)
	if _, err := trees.OpenTreeLifecycle(ctx, tokenProject, tree.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree of %s: %v", tree.key, err)
	}
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Second)}
	r := &workHoldRig{t: t, ctx: ctx, tree: tree, tokenProject: tokenProject, pool: pool, records: records, trees: trees,
		publisher: &holderPublisher{}, conns: map[claim.Role]*fake.Conn{}}
	r.supervise(clock)
	// The rig's gate is the record's alone: its Dispatch shows every document's approval standing
	// for its latest version, as standingDispatch does, so a member's first phase that the record's
	// open gate lets start passes its read of Dispatch (designGateStandsInDispatch).
	r.runner = &outbox{
		dispatchProject: tree.project, pool: pool, records: records, supervisor: r.sup, trees: trees, tokens: outboxTokens{},
		project: tokenProject, stateDir: t.TempDir(), notices: r.publisher,
		dispatch:   &outboxDispatch{approval: dispatch.Approval{State: "approved", DigestOwed: new(false)}},
		gatedSteps: tree.steps, now: func() time.Time { return r.clock.Now() }, log: quietLogger(),
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + tree.key}, nil
		},
	}
	r.deploy(tree.hold)
	return r
}

// deploy builds the rig's engine and admission under hold and the tree's deployment, as a boot
// builds them from the deployment's config, and has the outbox run under hold with them and judge
// each merge-forward message by the engine's deployment, as attach wires it. The engine reads the
// rig's clock, as the runner does, so the clock a restart puts in its place (restart) is the one
// every later fact reads.
func (r *workHoldRig) deploy(hold config.Hold) {
	r.t.Helper()
	podRecords, err := r.trees.PodRecordsOf(r.tree.project)
	if err != nil {
		r.t.Fatalf("read the pod records: %v", err)
	}
	r.tree.hold = hold
	r.engine = workflow.New(r.records, workflow.Config{Project: r.tree.project, Repositories: testRepositories,
		Steps: r.tree.steps, Hold: hold, Pods: podRecords, Linger: time.Hour, Clock: func() time.Time { return r.clock.Now() },
		Deployment: r.tree.deployment,
		Hooks: []workflow.Hook{{Name: "back-to-implementing", On: workflow.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer},
			Prompt: "Read the tester's report before you write anything."}}}, quietLogger())
	r.admission = admit.New(r.records, r.engine, 2, r.tree.project, quietLogger())
	r.runner.handlers, r.runner.gateHold, r.runner.deployment = []intake.Handler{r.engine, r.admission}, hold, r.engine.Deployment()
}

// supervise gives the rig a supervisor over the rig's store, on clock, as a daemon's boot builds
// one, with each agent connection the rig made registered again. Its machines tell the daemon of
// a work hold that ended under a claim it stopped, and of a hold's stop written after the claim's
// issue left the workflow, each of which applies its fact with the rig's handlers and logs on the
// runner's logger (workflowRuntime.workHoldEndedUnderStop, workHoldStopAfterLeave), as the boot
// wires them (openSupervision). Where the rig refuses reads of the work hold row (refuseHoldRead),
// its store refuses them.
func (r *workHoldRig) supervise(clock *heldClock) {
	sup, rt := newOutboxSupervisor(r.t, r.tokenProject, r.t.TempDir())
	sup.deps.Store, sup.deps.Clock = r.trees, clock
	if r.refuseHoldRead != nil {
		sup.deps.Store = refusedHoldRead{Store: r.trees, refuse: r.refuseHoldRead}
	}
	workflowOf := func() *workflowRuntime {
		return &workflowRuntime{pool: r.pool, handlers: []intake.Handler{r.engine, r.admission}, log: r.runner.log}
	}
	sup.deps.WorkHoldEndedUnderStop = func(c supervise.Claim, version int) { workflowOf().workHoldEndedUnderStop(c, version) }
	sup.deps.WorkHoldStopAfterLeave = func(c supervise.Claim, version int) { workflowOf().workHoldStopAfterLeave(c, version) }
	for role, conn := range r.conns {
		sup.deps.Conns.(*fake.Conns).Register(r.token(role), conn)
	}
	r.sup, r.rt, r.clock = sup, rt, clock
}

func (r *workHoldRig) token(role claim.Role) claim.Token {
	r.t.Helper()
	return r.tokenOf(r.tree.key, role)
}

func (r *workHoldRig) machine(role claim.Role) *supervise.Machine {
	r.t.Helper()
	machine, ok := r.sup.Machine(r.token(role))
	if !ok {
		r.t.Fatalf("no machine for the %s", role)
	}
	return machine
}

// conn is the agent connection of role's claim, made and registered the first time it is asked.
func (r *workHoldRig) conn(role claim.Role) *fake.Conn {
	if conn, ok := r.conns[role]; ok {
		return conn
	}
	conn := fake.NewConn()
	r.conns[role] = conn
	r.sup.deps.Conns.(*fake.Conns).Register(r.token(role), conn)
	return conn
}

func (r *workHoldRig) handle(role claim.Role, ev supervise.Event) {
	r.t.Helper()
	if err := r.machine(role).Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("the %s's %T: %v", role, ev, err)
	}
}

// create creates role's claim of the root as c describes it.
func (r *workHoldRig) create(role claim.Role, c supervise.Claim) *supervise.Machine {
	r.t.Helper()
	c.Token, c.Project, c.Tree, c.Issue, c.Role = r.token(role), r.tokenProject, r.tree.key, r.tree.key, role
	r.conn(role)
	machine, _, err := r.sup.Create(r.ctx, c, "")
	if err != nil {
		r.t.Fatalf("create the %s's claim: %v", role, err)
	}
	return machine
}

// live launches role's claim and makes its agent ready on a session of its own.
func (r *workHoldRig) live(role claim.Role) *supervise.Machine {
	r.t.Helper()
	machine := r.create(role, supervise.Claim{State: supervise.StateQueued})
	r.handle(role, supervise.RequestSpawn{Claim: r.token(role)})
	readyClaimAs(r.t, r.sup, r.token(role), role, "ses-"+string(role))
	return machine
}

// working is live with its agent in a turn.
func (r *workHoldRig) working(role claim.Role) *supervise.Machine {
	r.t.Helper()
	machine := r.live(role)
	r.handle(role, supervise.StreamTurnStart{Claim: r.token(role)})
	return machine
}

// released is role's claim as an idle release leaves it: suspended with the source `released`,
// its session intact, and nothing but a wake to bring its pod back.
func (r *workHoldRig) released(role claim.Role) *supervise.Machine {
	r.t.Helper()
	machine := r.create(role, supervise.Claim{Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl"})
	if !machine.Claim().Released() {
		r.t.Fatalf("the %s is %+v, want it released", role, machine.Claim())
	}
	return machine
}

// keptTask is the task a released worker holds unconfirmed in the rigs that give it one.
const keptTask = "Implement entry 1 of LEGION-208: cover the empty list."

// releasedWithATask is role's claim released while it held task, of the root's phase at entry,
// unconfirmed: its agent registered and its ready had not come when the release took its pod.
func (r *workHoldRig) releasedWithATask(role claim.Role, task string, entry int64) *supervise.Machine {
	r.t.Helper()
	machine := r.create(role, supervise.Claim{State: supervise.StateQueued})
	token := r.token(role)
	r.handle(role, supervise.RequestSpawn{Claim: token})
	generation := machine.Claim().Generation
	r.handle(role, supervise.StreamHello{Claim: token, Generation: generation})
	r.handle(role, supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-" + string(role),
		SessionFile: "/tmp/" + string(role) + ".jsonl"})
	r.handle(role, supervise.RequestDeliver{Claim: token, Task: task, ID: "outbox:9001", Row: 9001, Phase: r.tree.at,
		Generation: 1, Entry: entry})
	r.handle(role, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByReleased, Reason: "the issue's pod is released"})
	if c := machine.Claim(); !c.Released() || c.Pending == nil || c.Pending.Task != task {
		r.t.Fatalf("the %s is %+v, want it released holding its task", role, c)
	}
	return machine
}

// operatorSuspended is role's claim as an operator's suspension leaves it.
func (r *workHoldRig) operatorSuspended(role claim.Role) *supervise.Machine {
	r.t.Helper()
	return r.create(role, supervise.Claim{Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByOperator, Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl"})
}

// apply is one fact as the daemon applies it: through the engine and admission, in one
// transaction, under an id of its own.
func (r *workHoldRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	r.facts++
	result, err := intake.ApplyFact(r.ctx, r.pool, "test", fmt.Sprintf("%s-%d", id, r.facts), fact, r.engine, r.admission)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
	}
}

// close writes version of the root's spec, a version no person approved, which closes the gate.
func (r *workHoldRig) close(version int) {
	r.t.Helper()
	r.apply(fmt.Sprintf("version-%d", version), intake.DispatchArtifact{Key: r.tree.key, ArtifactID: r.tree.document,
		Kind: intake.DispatchArtifactVersion, Version: version})
}

// approve is a person's approval of version of the root's spec, at Dispatch's seq.
func (r *workHoldRig) approve(version int, seq int64) {
	r.t.Helper()
	r.apply(fmt.Sprintf("approved-%d", version), r.approval(version, seq))
}

// approval is the fact of a person's approval of version of the root's spec, at Dispatch's seq.
func (r *workHoldRig) approval(version int, seq int64) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: r.tree.key, ArtifactID: r.tree.document, Kind: intake.DispatchArtifactApproved,
		Version: version, Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: record.EventMark{Seq: seq}}
}

// carriedApproval is F3, Dispatch's carried approval of version 46 after an exact undo, as its
// events route served it (../workflow/testdata/dispatch-carried-approval.json), decoded as the
// daemon's catch-up decodes it.
func (r *workHoldRig) carriedApproval() intake.Fact {
	r.t.Helper()
	raw, err := os.ReadFile("../workflow/testdata/dispatch-carried-approval.json")
	if err != nil {
		r.t.Fatalf("read the captured carried approval: %v", err)
	}
	var captured struct {
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(raw, &captured); err != nil {
		r.t.Fatalf("decode the captured carried approval: %v", err)
	}
	fact, unread, err := intake.DecodeDispatchEvent(r.tree.project, r.tree.key, captured.Event)
	if err != nil || len(unread) > 0 {
		r.t.Fatalf("decode the captured carried approval's event = %v, unread %v", err, unread)
	}
	if artifact, ok := fact.(intake.DispatchArtifact); !ok || !artifact.CarriedApproval() || artifact.Version != 46 {
		r.t.Fatalf("the captured event decodes to %#v, want the carried approval of version 46", fact)
	}
	return fact
}

// runOnce is one drain of every row due now, the clock left where it stands.
func (r *workHoldRig) runOnce() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("drain the outbox: %v", err)
	}
}

// drain runs the outbox until what it holds stops moving: each pass runs every row due, and the
// clock then moves past the longest backoff a row can wait (64 seconds), so a row that waited
// runs again on the next pass.
func (r *workHoldRig) drain() {
	r.t.Helper()
	for range 8 {
		r.runOnce()
		r.clock.advance(65 * time.Second)
	}
}

// launches is how often the runtime started role's agent: its spawns and its resumes (launchesOf).
func (r *workHoldRig) launches(role claim.Role) int {
	return len(launchesOf(r.rt, r.token(role)))
}

// stored is role's claim of the root as the store holds it: its state and its suspension's source.
func (r *workHoldRig) stored(role claim.Role) (supervise.ClaimState, supervise.SuspendSource) {
	r.t.Helper()
	return r.storedStateOf(r.token(role))
}

// storedStateOf is the claim token as the store holds it: its state and its suspension's source.
func (r *workHoldRig) storedStateOf(token claim.Token) (supervise.ClaimState, supervise.SuspendSource) {
	r.t.Helper()
	var state, by string
	if err := r.pool.QueryRow(r.ctx, `select state, coalesce(suspended_by, '') from claims where token = $1`, string(token)).Scan(&state, &by); err != nil {
		r.t.Fatalf("read the stored claim %s: %v", token, err)
	}
	return supervise.ClaimState(state), supervise.SuspendSource(by)
}

// wantHeld is role's claim stopped by the hold, in its machine and in the store, its agent never
// started since launched counted.
func (r *workHoldRig) wantHeld(role claim.Role, launched int, when string) {
	r.t.Helper()
	if c := r.machine(role).Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByHold {
		r.t.Fatalf("%s the %s is %s by %q, want it stopped by the hold", when, role, c.State, c.SuspendedBy)
	}
	if state, by := r.stored(role); state != supervise.StateSuspended || by != supervise.SuspendedByHold {
		r.t.Fatalf("%s the %s is stored %s by %q, want it stopped by the hold", when, role, state, by)
	}
	if got := r.launches(role); got != launched {
		r.t.Fatalf("%s the runtime started the %s %d times, want %d: no turn starts while the gate is closed", when, role, got, launched)
	}
}

// wantStarted is role's claim started by the hold's opening: its agent launched once more than
// launched, and the one task it holds is task.
func (r *workHoldRig) wantStarted(role claim.Role, launched int, task string) {
	r.t.Helper()
	if got := r.launches(role); got != launched+1 {
		r.t.Fatalf("the runtime started the %s %d times since the gate opened, want once", role, got-launched)
	}
	c := r.machine(role).Claim()
	if c.WorkHeld() || c.State == supervise.StateSuspended {
		r.t.Fatalf("the started %s is %s by %q, want it running", role, c.State, c.SuspendedBy)
	}
	if c.Pending == nil || c.Pending.Task != task {
		r.t.Fatalf("the started %s holds the task %+v, want the one task\n%q", role, c.Pending, task)
	}
}

// closedSentence is today's first sentence of the close message at version of the root's spec.
func (r *workHoldRig) closedSentence(version int) string {
	return fmt.Sprintf("The design gate of %s closed: version %d of its spec document (%s) is with its reviewer, "+
		"so the design you are working to may change.", r.tree.key, version, r.tree.document)
}

// workerClose is the close message under `work` to a phase worker.
func (r *workHoldRig) workerClose(version int) string {
	return r.closedSentence(version) + " " + holdSentence + " End your turn now."
}

// startClose is the close message under `start` to every phase holder but a merger and to the
// root's architect: the phase goes on, and a merger that has not started waits.
func (r *workHoldRig) startClose(version int) string {
	return r.closedSentence(version) + " Your phase goes on; a merger that has not started waits until every gated step stands open again."
}

// mergerClose is the close message to a merger at work, under `start` and under `work`.
func (r *workHoldRig) mergerClose(version int) string {
	return r.closedSentence(version) + " Your phase goes on."
}

// openedMessage is today's open message at version of the root's spec.
func (r *workHoldRig) openedMessage(version int) string {
	return fmt.Sprintf("The design gate of %s opened: a person approved version %d of its spec document (%s), "+
		"and every step the deployment gates now stands open, so the design you are working to is the approved one. "+
		"A merge the closed gate held is released.", r.tree.key, version, r.tree.document)
}

// openedTo is the open role message at version of the root's spec as role's live claim is told it
// (openingDelivery): the open message, then the words that nothing its issue holds, or for the
// architect nothing the tree holds, changed since the version the rig's holders took (holdTree).
func (r *workHoldRig) openedTo(role claim.Role, version int) string {
	if role == claim.RoleArchitect {
		return fmt.Sprintf("%s Nothing the tree holds changed since version %d, which you took.", r.openedMessage(version), r.tree.took)
	}
	return fmt.Sprintf("%s Nothing your issue holds changed since version %d, which your phase took.", r.openedMessage(version), r.tree.took)
}

// heldNews is the news the root's phase holder in phase at is told of the spec from version from
// to version to, in a case whose holders took the approved version (withNews): the change list,
// which names no section, since the rig's Dispatch answers none (outboxDispatch.ArtifactChanges),
// and the rule its role's prompt carries.
func (r *workHoldRig) heldNews(at phase.Phase, from, to int) string {
	return fmt.Sprintf("The approved design of %[1]s changed for %[1]s, which you hold in %[2]s:\n"+
		"- The spec document (%[3]s): version %[5]d, since version %[4]d, which your phase last took.\n"+
		"  Dispatch named no changed section or block of it.\n"+
		"  Read it: `dispatch doc-read --issue %[1]s --artifact %[3]s --version %[5]d`\n\n"+
		"As your role's prompt says, read each named section and check at the new version: if your work is stale, "+
		"call `request_backward_move` with a reason that names the version and the change; if it is current, write a `dispatch comment` "+
		"on %[1]s that names the version and why; an issue whose pull request has merged never moves back.",
		r.tree.key, at, r.tree.document, from, to)
}

// opening is the sentences the one task of the opening starts with: the close message's two, that
// the hold stopped the turn, today's open message, and the check of what the turn already did.
func (r *workHoldRig) opening(closedAt, openedAt int) string {
	return r.closedSentence(closedAt) + " " + holdSentence + " The work hold stopped your turn. " + r.openedMessage(openedAt) +
		" Check what your turn already did: a tool call may not have finished."
}

// issue is the root as the record holds it now.
func (r *workHoldRig) issue() record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.pool, r.tree.key)
	if got == nil {
		r.t.Fatalf("%s is not recorded", r.tree.key)
	}
	return *got
}

// resumeTask is the resume task the engine sends the worker of the root's phase, as the record
// holds the root now (workflow.Engine.ResumeTask, the one place every resume is composed), read in a
// transaction that writes nothing.
func (r *workHoldRig) resumeTask() string {
	r.t.Helper()
	issue := r.issue()
	var task string
	r.inTx(func(tx pgx.Tx) error {
		s, err := r.engine.PromotedScope(r.ctx, tx, issue, workflow.RoleFor(issue.Phase))
		if err != nil {
			return err
		}
		task, err = r.engine.ResumeTask(r.ctx, tx, s)
		return err
	})
	return task
}

// bootRelaunch is the boot's relaunch of role's unfinished launch, as launchUnfinished makes it:
// the release of the uncertain launch (releaseUnfinishedClaim), which leaves the claim queued at
// its generation, and then the spawn of the released claim, with no fence holding it.
func (r *workHoldRig) bootRelaunch(role claim.Role) {
	r.t.Helper()
	boot, m, token := &supervision{log: quietLogger(), supervisor: r.sup}, r.machine(role), r.token(role)
	if released := boot.releaseUnfinishedClaim(r.ctx, token, m); released != releaseQueued {
		r.t.Fatalf("the boot's release of the unfinished launch of the %s ended %v, want it queued for its relaunch", role, released)
	}
	if err := m.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		r.t.Fatalf("the boot's relaunch of the %s: %v", role, err)
	}
}

// inTx runs write in one transaction of the rig's pool.
func (r *workHoldRig) inTx(write func(tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(_ context.Context, tx pgx.Tx) error { return write(tx) }); err != nil {
		r.t.Fatalf("write the record: %v", err)
	}
}

// asAFact runs write in one transaction as the engine's handlers run inside a fact: with the
// fact's settle opened before and run after (workflow.Engine.OpenFact, SettleFact), as admission
// calls the engine's exported writers.
func (r *workHoldRig) asAFact(write func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.engine.OpenFact(r.ctx), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := write(ctx, tx); err != nil {
			return err
		}
		return r.engine.SettleFact(ctx, tx)
	}); err != nil {
		r.t.Fatalf("write and settle the fact: %v", err)
	}
}

// enqueue queues payload for the root, due now.
func (r *workHoldRig) enqueue(payload record.OutboxPayload) {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, r.tree.key, payload, r.clock.Now()))
}

// rows is how many outbox rows of kind the root holds, and of the supervise op where kind is
// supervise and op is not empty, for role where role is not empty.
func (r *workHoldRig) rows(kind record.OutboxKind, op string, role claim.Role) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2
		and ($3 = '' or payload->>'op' = $3) and ($4 = '' or payload->>'role' = $4)`, r.tree.key, string(kind), op, string(role)).Scan(&n); err != nil {
		r.t.Fatalf("count the %s rows: %v", kind, err)
	}
	return n
}

// holdStops is every work-hold stop the outbox holds for role of the rig's tree root, oldest first
// (holdStopsOf).
func (r *workHoldRig) holdStops(role claim.Role) []record.SuperviseRequest {
	r.t.Helper()
	return r.holdStopsOf(r.tree.key, role)
}

// holdStopsOf is every work-hold stop the outbox holds for role of the issue key, oldest first.
func (r *workHoldRig) holdStopsOf(key string, role claim.Role) []record.SuperviseRequest {
	r.t.Helper()
	var stops []record.SuperviseRequest
	for _, request := range startRequestsOf(r.t, r.pool, key, "suspend") {
		if request.Role == role && request.SuspendedBy == supervise.SuspendedByHold {
			stops = append(stops, request)
		}
	}
	return stops
}

// startsOf is every start the outbox holds for role, oldest first.
func (r *workHoldRig) startsOf(role claim.Role) []record.SuperviseRequest {
	r.t.Helper()
	var starts []record.SuperviseRequest
	for _, request := range startRequestsOf(r.t, r.pool, r.tree.key, "start") {
		if request.Role == role {
			starts = append(starts, request)
		}
	}
	return starts
}

// newestRow is the id of the newest row the outbox holds, 0 for none.
func (r *workHoldRig) newestRow() int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		r.t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

// startsSince is how many starts of role, a wake's among them, the outbox holds for the root
// above the row id since.
func (r *workHoldRig) startsSince(role claim.Role, since int64) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2 and id > $3`, r.tree.key, string(role), since).Scan(&n); err != nil {
		r.t.Fatalf("count the %s's starts: %v", role, err)
	}
	return n
}

// armBackstop arms the release backstop of role, due a minute ago, and answers its id.
func (r *workHoldRig) armBackstop(role claim.Role) int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `insert into pod_wake_backstops (project, issue, role, release_id, due_at)
		values ($1, $2, $3, 0, $4) returning id`, r.tokenProject, r.tree.key, string(role), r.clock.Now().Add(-time.Minute)).Scan(&id); err != nil {
		r.t.Fatalf("arm the %s's backstop: %v", role, err)
	}
	return id
}

// awaitDrained waits until token's machine has handled every event posted to it
// (supervisor.drained), and fails t naming what after 30 seconds.
func awaitDrained(t *testing.T, sup *supervisor, token claim.Token, what string) {
	t.Helper()
	done := make(chan struct{})
	sup.drained(token, done)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("the machine of %s did not handle %s", token, what)
	}
}

// published is every message delivered to role's topic, in order.
func (r *workHoldRig) published(role claim.Role) []string {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(r.token(role))
	_, delivered := r.publisher.snapshot()
	var messages []string
	for _, publish := range delivered {
		if publish.topic == topic {
			messages = append(messages, publish.message)
		}
	}
	return messages
}

// heldAtTheClose is a tree under `work` whose gate the close at version 4 has just closed: the
// root's architect is at work, its tester holds its phase and its implementer works no phase, both
// released before the close, whose stops of them are queued and not made yet.
func heldAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Testing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleTester)
	r.released(claim.RoleImplementer)
	r.testerHoldsThePhase()
	r.close(4)
	return r
}

// stoppedTaskAtTheClose is a tree under `work` walking the plan `implementer tester`, whose task a
// its owner stopped at step 2 before the close at version 4 has just closed the gate: the root's
// architect is at work, and its implementer, released before the close, is the one worker the
// close stops, its stop queued and not made yet. The stop of the task stopped the tester's step
// (the daemon's own stop, which stands above the hold's), so a later version of the plan that
// restarts the task at step 1 starts the implementer alone.
func stoppedTaskAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Testing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.planned(r.tree.key, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning, "implementer", "tester")
	r.stopTask()
	r.close(4)
	return r
}

// heldParentAtTheClose is a tree under `work` walking the plan `implementer reviewer`, its root
// held before its retro for ownersChild, still implementing beneath it, when the close at version
// 4 has just closed the gate: the root's architect is at work, and its implementer, released
// before the close, is the one worker the close stops, its stop queued and not made yet. The
// child's leave is the last one beneath the root, which starts the root's retro
// (workflow's releaseHeldParents).
func heldParentAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Reviewing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.planned(r.tree.key, record.TaskPlace{Kind: record.PlaceRetro}, record.TaskRunning, "implementer", "reviewer")
	held, parent := r.issue(), r.tree.key
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutIssue(r.ctx, tx, held); err != nil {
			return err
		}
		return r.records.PutIssue(r.ctx, tx, record.Issue{Key: ownersChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: r.tree.project, Tree: r.tree.key, Parent: &parent, Title: "a child still at work", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 3})
	})
	r.close(4)
	return r
}

// childInDispatch writes ownersChild as the daemon's mirror of Dispatch reads it at seq: filed
// under the root in status by its architect and never released, so the daemon holds no record of
// it. Such a child sends the daemon no event, so what Dispatch shows of it reaches the mirror
// alone, which no settle of the engine reads and the admission pass does (admit's childrenWaits).
func (r *workHoldRig) childInDispatch(status string, seq int64) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutDispatchIssue(r.ctx, tx, record.DispatchReading{Key: ownersChild, Project: r.tree.project, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(r.tree.key), Blockers: record.Carry[[]string](nil)})
	})
}

// testerHoldsThePhase writes the tester's phases row of the root at entry 1: the tester holds the
// root's phase.
func (r *workHoldRig) testerHoldsThePhase() {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleTester, Claim: r.token(claim.RoleTester), Entry: 1})
	})
}

// testerAtWork is a tree under `work` whose root stands in testing, its architect live and its
// tester holding the phase at entry 1 (testerHoldsThePhase), in a turn.
func testerAtWork(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Testing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.testerHoldsThePhase()
	r.working(claim.RoleTester)
	return r
}

// testerMovesBack is the tester's move of the root back to implementing in its turn, which then
// ends, and the outbox drained of what the move queued: the implementer's start of its phase.
func (r *workHoldRig) testerMovesBack() {
	r.t.Helper()
	r.apply("back", intake.BackwardMove{Issue: r.tree.key, Requester: claim.RoleTester, To: phase.Implementing,
		Reason: "the empty list is not covered"})
	endTurn(r.ctx, r.t, r.machine(claim.RoleTester), r.token(claim.RoleTester))
	r.drain()
}

// waitOnTheChild is the admission pass's stop of the root for ownersChild, open at todo
// (workflow.Engine.StopForChildren), which moves the root into awaiting_children.
func (r *workHoldRig) waitOnTheChild() {
	r.t.Helper()
	stopped := r.issue()
	r.asAFact(func(ctx context.Context, tx pgx.Tx) error {
		moved, err := r.engine.StopForChildren(ctx, tx, stopped, []record.OpenChild{{Key: ownersChild, Status: "todo"}}, nil)
		if err == nil && !moved {
			err = fmt.Errorf("the admission pass's stop left %s in %s, want it moved into awaiting_children", stopped.Key, stopped.Phase)
		}
		return err
	})
}

// pullRequestMerged records the root's pull request, number 42 at head1, merged.
func (r *workHoldRig) pullRequestMerged() {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPullRequest(r.ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: r.tree.key, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + r.tree.key, HeadSHA: "head1", Failing: []string{}})
	})
}

// heldForAFiledChildAtTheClose is heldParentAtTheClose's tree with no issue beneath its root: the
// root is held before its retro for ownersChild, filed under it in Dispatch and still at todo
// (childInDispatch), when the close at version 4 has just closed the gate. The root's architect
// is at work, and its implementer, released before the close, is the one worker the close stops,
// its stop queued and not made yet. The child's close reaches the mirror alone, so the admission
// pass that reads it next is what starts the root's retro (admit's childrenWaits,
// workflow.Engine.StartHeldRetro).
func heldForAFiledChildAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Reviewing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.planned(r.tree.key, record.TaskPlace{Kind: record.PlaceRetro}, record.TaskRunning, "implementer", "reviewer")
	held := r.issue()
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	r.inTx(func(tx pgx.Tx) error { return r.records.PutIssue(r.ctx, tx, held) })
	r.childInDispatch("todo", 1)
	r.close(4)
	return r
}

// awaitingChildrenAtTheClose is a tree under `work` whose root the admission pass's stop moved out
// of the middle of its testing into awaiting_children (workflow.Engine.StopForChildren), holding
// the start of testing for ownersChild, filed under it in Dispatch and still at todo
// (childInDispatch), when the close at version 4 has just closed the gate: the root's architect is
// at work, and its tester, released before the close, is the one worker the close stops, its stop
// queued and not made yet. The child's close reaches the mirror alone, so the admission pass that
// reads it next is what takes the root back to testing, the first step of today's line after the
// implementer's (record.ReturnStep), and starts the tester (admit's childrenWaits,
// workflow.Engine.ReturnFromChildren).
func awaitingChildrenAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Testing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleTester)
	r.testerHoldsThePhase()
	r.childInDispatch("todo", 1)
	r.waitOnTheChild()
	r.close(4)
	return r
}

// readyTaskAtTheClose is a tree under `work` with a two-task plan: task a runs at its single
// implementer step on the issue's own branch, and task b needs a and waits at no act for its
// tester step. The root's architect is at work, and its implementer and tester, released before
// the close, are stopped by the close at version 4. Completing task a moves a to done and calls
// workflow's startReady, which assigns task b's branch (legion/LEGION-208.b) and queues a start
// of the tester for task b.
func readyTaskAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.released(claim.RoleTester)
	r.inTx(func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: r.tree.key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: r.clock.Now()}
		tasks := []record.PlanTask{
			{Issue: r.tree.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
			{Issue: r.tree.key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test task b.", Needs: []string{"a"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: r.tree.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: "implementer"},
			{Issue: r.tree.key, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleTester), Type: "testing", Agent: "tester"},
		}
		if err := r.records.PutPlan(r.ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := r.records.AssignTaskBranch(r.ctx, tx, r.tree.key, 1, "a"); err != nil {
			return err
		}
		if err := r.records.MoveTask(r.ctx, tx, r.tree.key, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer, Claim: r.token(claim.RoleImplementer),
			StepTask: "a", StepPlace: 1, Entry: 1})
	})
	r.close(4)
	return r
}

// waitingStepAtTheClose is a tree under `work` with a plan of three tasks: task a runs at its
// tester step on the issue's own branch, task b stands at its tester step on its own branch
// (legion/LEGION-208.b) waiting for the tester agent (StepWaitAgent, waited_starts), and task c
// needs a and b and waits as the unique merging task. The root's architect is at work, and its
// tester, released before the close, is stopped by the close at version 4. Completing task a frees
// the tester, so SettleFact runs workflow's handOnAgents -> handOn and queues a start of the
// tester for task b.
func waitingStepAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Testing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleTester)
	r.inTx(func(tx pgx.Tx) error {
		at := r.clock.Now()
		version := record.PlanVersion{Issue: r.tree.key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: at}
		tasks := []record.PlanTask{
			{Issue: r.tree.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Test task a.", State: record.TaskWaiting},
			{Issue: r.tree.key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test task b.", State: record.TaskWaiting},
			{Issue: r.tree.key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Review task c.", Needs: []string{"a", "b"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: r.tree.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleTester), Type: "testing", Agent: "tester"},
			{Issue: r.tree.key, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleTester), Type: "testing", Agent: "tester"},
			{Issue: r.tree.key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RoleReviewer), Type: "review", Agent: "reviewer"},
		}
		if err := r.records.PutPlan(r.ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			if _, err := r.records.AssignTaskBranch(r.ctx, tx, r.tree.key, 1, id); err != nil {
				return err
			}
			if err := r.records.MoveTask(r.ctx, tx, r.tree.key, 1, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		if err := r.records.SetStepWait(r.ctx, tx, r.tree.key, 1, "b", record.StepWaitAgent, &at); err != nil {
			return err
		}
		if err := r.records.KeepWaitedStart(r.ctx, tx, r.tree.key, 1, "b", record.WaitedStart{StepWaitFrom: phase.Implementing}); err != nil {
			return err
		}
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleTester, Claim: r.token(claim.RoleTester),
			StepTask: "a", StepPlace: 1, Entry: 1})
	})
	r.close(4)
	return r
}

// securityReviewer is a role the deployment of deploymentStepAtTheClose defines and Legion's own
// roles do not name (claim.IsDeploymentRole).
const securityReviewer claim.Role = "security-reviewer"

// deploymentStepAtTheClose is a tree under `work` of a deployment that defines the
// security-reviewer (holdTree.deployment), whose root walks the plan `implementer
// security-reviewer` and stands at step 2, the security-reviewer's, at entry 1 of its phases row,
// when the close at version 4 has just closed the gate: the root's architect is at work, and the
// security-reviewer, released before the close, is the one worker the close stops, its stop
// queued and not made yet.
func deploymentStepAtTheClose(t *testing.T) *workHoldRig {
	t.Helper()
	tree := legionTree(phase.Step, config.HoldWork)
	roles := planwords.BuiltinRoles()
	roles[string(securityReviewer)] = planwords.RoleDef{Name: string(securityReviewer), Type: planwords.TypeReview}
	tree.deployment = planwords.Deployment{Roles: roles}
	r := newWorkHoldRig(t, tree)
	r.live(claim.RoleArchitect)
	r.released(securityReviewer)
	r.inTx(func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: r.tree.key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: r.token(claim.RoleArchitect), GivenAt: r.clock.Now()}
		task := record.PlanTask{Issue: r.tree.key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", Merges: true,
			State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: r.tree.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation,
				Agent: "implementer"},
			{Issue: r.tree.key, Generation: 1, Task: "a", Position: 2, Role: string(securityReviewer), Type: planwords.TypeReview,
				Agent: claim.Agent(securityReviewer)},
		}
		if err := r.records.PutPlan(r.ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		if err := r.records.MoveTask(r.ctx, tx, r.tree.key, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: securityReviewer, Claim: r.token(securityReviewer),
			StepTask: "a", StepPlace: 2, Entry: 1})
	})
	r.close(4)
	return r
}

// cutoverMergerRepaired is the cutover's repair of the merger the `awaiting_merge` cutover left
// released in r, whose merger's phase row holds a READY head: the repair writes the merger's start.
func cutoverMergerRepaired(r *workHoldRig) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleMerger, Claim: r.token(claim.RoleMerger),
			HandoffCommit: "head1"})
	})
	r.apply("cutover", intake.CutoverMergerRepair{})
}

// I3: every writer of a start row or a wake of a phase worker the plan lists, driven against a
// tree under the hold, starts no turn of a role but the merger while the gate is closed, and each
// runs once the gate opens: the role it was for is started, once, with the one task the opening
// gives it, and nothing it wrote is left waiting. A writer acts after the close's stops were made,
// or where it says so before them (early), in the window in which the hold's stop of a released
// worker is queued and not made yet. The merger's writers are covered separately under both
// values: mergerThatHasNotStartedWaits and mergerGoesOnWhileTheGateIsClosed.
func TestWorkHoldHoldsEveryStartOfAPhaseWorker(t *testing.T) {
	t.Parallel()
	type writer struct {
		name  string
		early bool
		act   func(r *workHoldRig)
		// starts is the role whose start, or wake, the writer's act queues itself, which a writer
		// that queued none would leave nothing to hold: empty for a writer whose row the test
		// queues by hand, one whose rows are left's, and one that queues no row at all.
		starts claim.Role
		// writesNone is the role whose start the writer's act writes no row of at all, because it
		// reads that role's claim stopped by the hold: admission's repair and sweep pass such a claim
		// over, and so does the task of a worker's ready. The opening's start is the role's one task.
		writesNone claim.Role
		// left are the rows the writer queued that wait for the gate, by kind, which must all have
		// run once it opens.
		left []record.OutboxKind
		// rig is the tree the writer acts in, heldAtTheClose where it is nil, and held is every
		// phase worker of it the hold stops and its opening starts, the tester and the implementer
		// where held is nil.
		rig  func(t *testing.T) *workHoldRig
		held []claim.Role
		// afterOpening is a request of the writer's that a claim the opening does not start reaches
		// once the gate is open, and that is taken then.
		afterOpening func(r *workHoldRig)
		// controllerHolds is the role whose claim the controller's suspension holds once the gate
		// opens: a start of it the tree queued before the close, which the opening writes in place
		// of only for a claim it starts, waits for the controller's resume (supervise's StartedBy,
		// RuleHoldError) and runs once afterOpening has made it.
		controllerHolds claim.Role
		// registers is the role the writer's left row is addressed to, which waits once the gate
		// opens until the launch the opening started registers its session: a held message is
		// published only to a launch that has registered (deliverHeld), so the role comes ready
		// before the left row is to have run.
		registers claim.Role
	}
	writers := []writer{
		{name: "a transition (a move back), and the hook prompt it fires", act: func(r *workHoldRig) {
			r.apply("back", intake.BackwardMove{Issue: r.tree.key, Requester: claim.RoleTester, To: phase.Implementing,
				Reason: "the empty list is not covered"})
			if got := r.rows(record.OutboxKindSupervise, "start", claim.RoleImplementer); got != 1 {
				r.t.Fatalf("the move back queued %d starts of the implementer, want its one", got)
			}
			if got := r.rows(record.OutboxKindHookPrompt, "", ""); got != 1 {
				r.t.Fatalf("the move back queued %d hook prompts, want the hook's one", got)
			}
		}, left: []record.OutboxKind{record.OutboxKindHookPrompt}},
		{name: "StartPromotedWorker", starts: claim.RoleTester, act: func(r *workHoldRig) {
			r.asAFact(func(ctx context.Context, tx pgx.Tx) error {
				s, err := r.engine.PromotedScope(ctx, tx, r.issue(), claim.RoleTester)
				if err != nil {
					return err
				}
				_, err = r.engine.StartPromotedWorker(ctx, tx, s, claim.RoleTester, false)
				return err
			})
		}},
		{name: "SendOwedEntry", starts: claim.RoleTester, act: func(r *workHoldRig) {
			row := record.PhaseRow{Issue: r.tree.key, Role: claim.RoleTester, Claim: r.token(claim.RoleTester), Entry: 2,
				EntryTask: "Test entry 2 of LEGION-208."}
			r.inTx(func(tx pgx.Tx) error { return r.records.PutPhase(r.ctx, tx, row) })
			r.asAFact(func(ctx context.Context, tx pgx.Tx) error {
				s, err := r.engine.PromotedScope(ctx, tx, r.issue(), claim.RoleTester)
				if err != nil {
					return err
				}
				return r.engine.SendOwedEntry(ctx, tx, s, claim.RoleTester, row)
			})
		}},
		{name: "the held phase's retry", starts: claim.RoleTester, act: func(r *workHoldRig) {
			r.apply("restart", intake.RestartPhase{Issue: r.tree.key, Role: claim.RoleTester})
		}},
		{name: "the boot", act: func(r *workHoldRig) { r.apply("boot", intake.DaemonBooted{}) }},
		{name: "admission's pass: owed entries and slotted workers", writesNone: claim.RoleTester, act: func(r *workHoldRig) {
			r.inTx(func(tx pgx.Tx) error {
				return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleTester, Claim: r.token(claim.RoleTester),
					Entry: 2, EntryTask: "Test entry 2 of LEGION-208."})
			})
			r.apply("tick", intake.ControllerTick{})
		}},
		{name: "startMidPhaseMembers' start of a role that works no phase", act: func(r *workHoldRig) {
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleImplementer, Generation: 1})
		}},
		{name: "a CI settlement's wake", early: true, starts: claim.RoleTester, act: func(r *workHoldRig) {
			r.apply("settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head1", Generation: 1,
				Snapshot: "head1-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}})
		}},
		{name: "the release backstop's wake", early: true, starts: claim.RoleTester, act: func(r *workHoldRig) {
			r.apply("backstop", intake.PodBackstopDue{ID: r.armBackstop(claim.RoleTester), Issue: r.tree.key, Role: claim.RoleTester})
		}},
		{name: "a listener's wake", early: true, starts: claim.RoleTester, act: func(r *workHoldRig) {
			r.apply("listener", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(r.token(claim.RoleTester)),
				At: r.clock.Now(), Report: "report-1"})
		}},
		{name: "a wake row of a delivery", early: true, act: func(r *workHoldRig) {
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleTester, Generation: 1,
				WakeKind: pods.WakeRoleMessage, Task: "A message reached your role."})
		}},
		{name: "wakeForDelivery and deliverHeld: a merge forward's ask", act: func(r *workHoldRig) {
			r.putMergeForward("")
			r.enqueue(record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "head1", Base: "main",
				Phase: phase.Testing, PullRequest: 42, Why: record.ConflictCheckNotGreen})
		}, left: []record.OutboxKind{record.OutboxKindMergeForward}, registers: claim.RoleImplementer},
		{name: "a hook prompt's wake", act: func(r *workHoldRig) {
			r.enqueue(record.HookPrompt{Hook: "back-to-testing", Role: claim.RoleTester, From: phase.Reviewing, To: phase.Testing, Count: 1,
				Counts: map[string]int{"reviewing-testing": 1}, PullRequest: "acme/widgets#42", Prompt: "Test the empty list first."})
		}, left: []record.OutboxKind{record.OutboxKindHookPrompt}},
		{name: "readyWorkerTask", writesNone: claim.RoleTester, act: func(r *workHoldRig) {
			r.apply("ready", intake.ClaimReady{Issue: r.tree.key, Role: claim.RoleTester, Launch: r.machine(claim.RoleTester).Claim().Generation})
		}},
		{name: "a pause's resume of a spawn it owed", act: func(r *workHoldRig) {
			pauses := &projectPause{supervisor: r.sup, log: quietLogger()}
			for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer} {
				pauses.resumeOwedSpawn(r.token(role), 7)
				awaitDrained(r.t, r.sup, r.token(role), "the pause's resume")
			}
		}},
		{name: "a later version of the plan that restarts a stopped task at its first step", rig: stoppedTaskAtTheClose,
			held: []claim.Role{claim.RoleImplementer}, starts: claim.RoleImplementer, act: func(r *workHoldRig) {
				r.apply("plan-3", r.laterPlan("implementer", "tester"))
			}},
		{name: "the retro of a held parent, which the leave of the last issue beneath it starts", rig: heldParentAtTheClose,
			held: []claim.Role{claim.RoleImplementer}, starts: claim.RoleImplementer, act: func(r *workHoldRig) {
				r.apply("child-done", intake.DispatchIssue{Key: ownersChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
					Status: "done", Title: "a child still at work", Parent: r.tree.key, Rank: "V"})
			}},
		{name: "StartHeldRetro, which admission's pass makes once the filed child that held the parent closes", rig: heldForAFiledChildAtTheClose,
			held: []claim.Role{claim.RoleImplementer}, starts: claim.RoleImplementer, act: func(r *workHoldRig) {
				r.childInDispatch("done", 2)
				r.apply("tick", intake.ControllerTick{})
			}},
		{name: "ReturnFromChildren into testing, which admission's pass makes once the last open child closes", rig: awaitingChildrenAtTheClose,
			held: []claim.Role{claim.RoleTester}, starts: claim.RoleTester, act: func(r *workHoldRig) {
				r.childInDispatch("done", 2)
				r.apply("tick", intake.ControllerTick{})
			}},
		{name: "the silence repair", writesNone: claim.RoleTester, act: func(r *workHoldRig) {
			r.apply("silent", intake.WorkerSilent{Issue: r.tree.key, Role: claim.RoleTester, Generation: 1,
				LastStep: r.clock.Now().Add(-time.Hour), Bound: 30 * time.Minute})
		}},
		{name: "a news-only start", act: func(r *workHoldRig) {
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, News: true})
		}},
		{name: "the resume of an idle release the outbox cancelled", act: func(r *workHoldRig) {
			resume, err := r.runner.releaseResume(r.tree.key, r.tree.key)(claim.RoleImplementer, 1, store.DroppedWake{})
			if err != nil {
				r.t.Fatalf("build the cancelled release's resume: %v", err)
			}
			enqueueOutbox(r.t, r.pool, r.records, record.OutboxRow{Kind: record.OutboxKind(resume.Kind), Issue: r.tree.key,
				Payload: resume.Payload, NextAt: r.clock.Now()})
		}},
		// The controller's agent actions (api's agentDoor) and claimstart's restart of a retired
		// phase worker (restartWorkedPhase): each is refused 409 HELD_BY_WORK_HOLD while the gate
		// is closed, whatever suspended the worker, and writes no start row; once the gate opens,
		// the claim the opening does not start — one the controller took over from the hold, or one
		// its stop retired — is started by the same request.
		{name: "the controller's resume of a held worker it took over (agent door)", held: []claim.Role{claim.RoleImplementer},
			writesNone: claim.RoleTester, controllerHolds: claim.RoleTester, act: func(r *workHoldRig) {
				theControllerTakesOver(r, claim.RoleTester)
				refusedByTheHold(r, agentResume, claim.RoleTester)
			}, afterOpening: func(r *workHoldRig) { takenOnceOpen(r, agentResume, claim.RoleTester) }},
		{name: "the controller's fresh session of a held worker it took over (agent door)", held: []claim.Role{claim.RoleImplementer},
			writesNone: claim.RoleTester, controllerHolds: claim.RoleTester, act: func(r *workHoldRig) {
				theControllerTakesOver(r, claim.RoleTester)
				refusedByTheHold(r, agentFreshSession, claim.RoleTester)
			}, afterOpening: func(r *workHoldRig) { takenOnceOpen(r, agentFreshSession, claim.RoleTester) }},
		{name: "the controller's resume, fresh session and retry of a worker the hold stopped (agent door)",
			writesNone: claim.RoleTester, act: func(r *workHoldRig) {
				refusedByTheHold(r, agentResume, claim.RoleTester)
				refusedByTheHold(r, agentFreshSession, claim.RoleTester)
				refusedByTheHold(r, agentRetry, claim.RoleTester)
			}},
		{name: "the controller's retry of a held worker its stop retired (claimstart's phase restart)", held: []claim.Role{claim.RoleImplementer},
			writesNone: claim.RoleTester, act: func(r *workHoldRig) {
				theControllerStops(r, claim.RoleTester)
				refusedByTheHold(r, agentRetry, claim.RoleTester)
				refusedByTheHold(r, agentFreshSession, claim.RoleTester)
			}, afterOpening: func(r *workHoldRig) { takenOnceOpen(r, agentRetry, claim.RoleTester) }},
		{name: "startReady, which starts a waiting task once its need finishes", rig: readyTaskAtTheClose,
			held: []claim.Role{claim.RoleImplementer, claim.RoleTester}, starts: claim.RoleTester, act: func(r *workHoldRig) {
				r.apply("complete-a", intake.HandoffComplete{Generation: 1, Issue: r.tree.key, Role: claim.RoleImplementer,
					Claim: r.token(claim.RoleImplementer), Summary: "implemented a", Commit: "head1", HandoffRecord: "impl-a", HandoffVersion: 1})
			}, afterOpening: func(r *workHoldRig) {
				wantBranch := "legion/" + r.tree.key + ".b"
				if p := r.machine(claim.RoleTester).Claim().Pending; p == nil || p.PlanTask != "b" || p.Branch != wantBranch {
					r.t.Fatalf("tester's pending delivery after the opening = %+v, want PlanTask \"b\" and Branch %q", p, wantBranch)
				}
			}},
		{name: "handOn, which starts a step waiting for its agent once that agent finishes", rig: waitingStepAtTheClose,
			held: []claim.Role{claim.RoleTester}, starts: claim.RoleTester, act: func(r *workHoldRig) {
				r.apply("complete-a", intake.HandoffComplete{Generation: 1, Issue: r.tree.key, Role: claim.RoleTester,
					Claim: r.token(claim.RoleTester), Verdict: "pass", Summary: "tested a", Commit: "head1", HandoffRecord: "test-a", HandoffVersion: 1})
			}, afterOpening: func(r *workHoldRig) {
				wantBranch := "legion/" + r.tree.key + ".b"
				if p := r.machine(claim.RoleTester).Claim().Pending; p == nil || p.PlanTask != "b" || p.Branch != wantBranch {
					r.t.Fatalf("tester's pending delivery after the opening = %+v, want PlanTask \"b\" and Branch %q", p, wantBranch)
				}
			}},
		// The merge forward at a step (dispatch://INFRA-4333): a head in conflict at the step of a
		// role the deployment defines tells that role to hold (workflow's mergeForwardWorker), a
		// message deliverHeld delivers, which wakes a released role; the hold's fence holds it as
		// it holds the role's start.
		{name: "deliverHeld: a merge forward's hold to the role of a deployment's step", rig: deploymentStepAtTheClose,
			held: []claim.Role{securityReviewer}, act: func(r *workHoldRig) {
				r.putMergeForward("")
				r.enqueue(record.MergeForwardMessage{Role: securityReviewer, Step: record.MergeForwardHold, Head: "head1", Base: "main",
					Phase: phase.Step, PullRequest: 42, Why: record.ConflictCheckNotGreen})
			}, left: []record.OutboxKind{record.OutboxKindMergeForward}, registers: securityReviewer},
	}
	for _, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			rig, held := heldAtTheClose, []claim.Role{claim.RoleTester, claim.RoleImplementer}
			if w.rig != nil {
				rig = w.rig
			}
			if w.held != nil {
				held = w.held
			}
			r := rig(t)
			act := func() {
				t.Helper()
				since := r.newestRow()
				w.act(r)
				if w.starts != "" && r.startsSince(w.starts, since) == 0 {
					t.Fatalf("the writer queued no start of the %s, want the one it writes", w.starts)
				}
				if w.writesNone != "" {
					if got := r.startsSince(w.writesNone, since); got != 0 {
						t.Fatalf("the writer queued %d starts of the %s, want none: the hold has its claim stopped", got, w.writesNone)
					}
				}
			}
			if w.early {
				act()
			}
			r.drain()
			if !w.early {
				act()
				r.drain()
			}
			for _, role := range held {
				r.wantHeld(role, 0, "while the gate is closed")
			}
			for _, kind := range w.left {
				if got := r.rows(kind, "", ""); got != 1 {
					t.Fatalf("the outbox holds %d %s rows while the gate is closed, want the writer's one waiting", got, kind)
				}
			}

			r.approve(4, 12)
			r.drain()
			opening := r.opening(4, 4)
			for _, role := range held {
				if got := r.launches(role); got != 1 {
					t.Fatalf("the runtime started the %s %d times once the gate opened, want once", role, got)
				}
				c := r.machine(role).Claim()
				if c.WorkHeld() || c.State == supervise.StateSuspended || c.Pending == nil || !strings.HasPrefix(c.Pending.Task, opening+"\n\n") {
					t.Fatalf("the %s once the gate opened is %s by %q holding %+v, want it started with one task behind the opening's sentences",
						role, c.State, c.SuspendedBy, c.Pending)
				}
			}
			if w.registers != "" {
				if got := r.rows(record.OutboxKindMergeForward, "", ""); got == 0 {
					t.Fatalf("the writer's row to the %s ran before its launch registered, want it waiting for that launch", w.registers)
				}
				readyClaimAs(t, r.sup, r.token(w.registers), w.registers, "ses-"+string(w.registers))
				r.drain()
			}
			for _, kind := range append(w.left, record.OutboxKindSupervise) {
				got := r.rows(kind, "", "")
				if kind == record.OutboxKindSupervise && w.controllerHolds != "" {
					got -= r.rows(kind, "start", w.controllerHolds)
				}
				if got != 0 {
					t.Fatalf("the outbox still holds %d %s rows once the gate opened, want every one run", got, kind)
				}
			}
			if w.afterOpening != nil {
				w.afterOpening(r)
			}
			if w.controllerHolds != "" {
				if got := r.rows(record.OutboxKindSupervise, "start", w.controllerHolds); got != 0 {
					t.Fatalf("the outbox still holds %d starts of the %s after the controller's request, want every one run", got, w.controllerHolds)
				}
			}
		})
	}
}

// H9: the hold stops no architect, and holds none of its starts. Under `work`, with the gate
// closed, the root's live architect is told the close and that its own work goes on, and is given
// no stop; and a start of the architect launches it while the gate stays closed, where the start
// of a phase worker of the same tree, queued beside it, waits.
func TestWorkHoldStartsAnArchitect(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.close(4)
	r.drain()
	want := r.closedSentence(4) + " " + holdSentence + " " + architectCloseEnding
	if got := r.published(claim.RoleArchitect); len(got) != 1 || got[0] != want {
		t.Fatalf("the architect was told %q, want the close for an architect, %q", got, want)
	}
	if stops := r.holdStops(claim.RoleArchitect); len(stops) != 0 {
		t.Fatalf("the hold queued the stops %+v of the architect, want none", stops)
	}
	if c := r.machine(claim.RoleArchitect).Claim(); c.State != supervise.StateReady || c.SuspensionHeld {
		t.Fatalf("the architect is %s, a stop held %v; want it ready and not stopped", c.State, c.SuspensionHeld)
	}

	// The root's architect started again beside the first start of the tree's implementer, neither
	// of which holds a live claim: the architect launches with the gate closed, and the implementer
	// waits for the gate.
	r.handle(claim.RoleArchitect, supervise.RequestSuspend{Claim: r.token(claim.RoleArchitect), By: supervise.SuspendedByDaemon,
		Reason: "the root's architect is taken down for the test"})
	launched := r.launches(claim.RoleArchitect)
	r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleArchitect, Generation: 1, Task: "Write the design."})
	r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
		Task: "Implement LEGION-208.", NeedsSlot: true})
	r.drain()
	if got := r.launches(claim.RoleArchitect); got != launched+1 {
		t.Fatalf("the architect's start launched it %d times with the gate closed, want once: the hold holds no architect", got-launched)
	}
	if got := r.rows(record.OutboxKindSupervise, "start", claim.RoleArchitect); got != 0 {
		t.Fatalf("the architect's start still waits (%d rows), want it run", got)
	}
	if got := r.launches(claim.RoleImplementer); got != 0 {
		t.Fatalf("the implementer's start launched it %d times with the gate closed, want it held", got)
	}
	if got := r.rows(record.OutboxKindSupervise, "start", claim.RoleImplementer); got != 1 {
		t.Fatalf("the implementer's start left %d rows with the gate closed, want it waiting", got)
	}
}

// H48: under `work` the hold's one start fence (startWaitsForTheHold) decides by the role alone
// (claim.HeldByWorkHold), not by Legion's six roles (claim.Roles), which claim.IsPhaseWorker reads
// and would let a role outside them through. While the gate is closed it holds the start of a role
// that list does not name, a role a deployment defines (claim.IsDeploymentRole), with the same
// routine wait it gives each role of the list but the architect and the merger, and it holds
// neither the architect's start, nor the controller's, nor the merger's at this fence. A merger
// that is not at work waits at mergerWaitsForTheDesignGate instead (H2 (a) and (e)). Once the gate
// opens, the start of the role no list names goes. The fence is read directly, as each start row
// and each wake of a released claim reads it.
func TestWorkHoldHoldsTheStartOfARoleNoListNames(t *testing.T) {
	t.Parallel()
	const unlisted claim.Role = "security-reviewer"
	if claim.IsBuiltin(unlisted) || claim.IsPhaseWorker(unlisted) || !claim.IsDeploymentRole(unlisted) {
		t.Fatalf("the %s is one of claim.Roles %v, a phase worker %v, a deployment's role %v; want a role a deployment defines, which claim.Roles does not name and claim.IsPhaseWorker does not take",
			unlisted, claim.IsBuiltin(unlisted), claim.IsPhaseWorker(unlisted), claim.IsDeploymentRole(unlisted))
	}
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.close(4)
	r.drain()
	held := []claim.Role{unlisted}
	for _, role := range claim.Roles {
		if role != claim.RoleArchitect && role != claim.RoleMerger {
			held = append(held, role)
		}
	}
	for _, role := range held {
		want := fmt.Sprintf("the %s of %s waits for the work hold of its tree to end: version 4 of the spec document (%s) of %s closed the design gate",
			role, r.tree.key, r.tree.document, r.tree.key)
		if err := r.runner.startWaitsForTheHold(r.ctx, r.issue(), role, false); !routineWait(err) || err.Error() != want {
			t.Fatalf("the fence of a start of the %s with the gate closed = %v, want the work hold's routine wait %q", role, err, want)
		}
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleController, claim.RoleMerger} {
		if err := r.runner.startWaitsForTheHold(r.ctx, r.issue(), role, false); err != nil {
			t.Fatalf("the fence of a start of the %s with the gate closed = %v, want nil: the hold holds no %s", role, err, role)
		}
	}

	r.approve(4, 12)
	r.drain()
	if err := r.runner.startWaitsForTheHold(r.ctx, r.issue(), unlisted, false); err != nil {
		t.Fatalf("the fence of a start of the %s once the gate opened = %v, want nil: the opening lets it go", unlisted, err)
	}
}

// H48, for a start under way at the close: the close lists the role of each open
// step of a member that the hold holds, a role the deployment defines among them (workflow's
// treeClaims), by its own token whether or not the store holds a claim of it, so it stops the
// first start of such a role that read the gate open before the close and creates its claim only
// after it, as it stops a start under way of Legion's own roles
// (TestWorkHoldStopsAStartPastTheFenceAtItsReady). The root stands at step 2 of its task, the
// step of the security-reviewer, a role the deployment defines, and the close commits while that
// role's first start provisions its workspace, before its claim exists. The close writes the
// hold's stop of the role, the stop holds the launch at its ready before any task, and the
// opening starts the role once, with the close's sentences and the opening's in front of its
// work. The negative control is treeClaims listing a role claim.Roles does not name only where the
// store holds its claim: the close then writes no stop of the role, and the row fails at the check
// that one is queued.
func TestWorkHoldStopsTheFirstStartOfADeploymentRoleUnderWayAtTheClose(t *testing.T) {
	t.Parallel()
	const role claim.Role = "security-reviewer"
	const task = "Review the widget for security, step 2 of task a of LEGION-208."
	r := newWorkHoldRig(t, legionTree(phase.Step, config.HoldWork))
	r.inTx(func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: r.tree.key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: r.token(claim.RoleArchitect), GivenAt: r.clock.Now()}
		plan := record.PlanTask{Issue: r.tree.key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", Merges: true,
			State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: r.tree.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: "implementer"},
			{Issue: r.tree.key, Generation: 1, Task: "a", Position: 2, Role: string(role), Type: "review", Agent: claim.Agent(role)},
		}
		if err := r.records.PutPlan(r.ctx, tx, version, []record.PlanTask{plan}, steps); err != nil {
			return err
		}
		if err := r.records.MoveTask(r.ctx, tx, r.tree.key, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: role, Claim: r.token(role), Entry: 1, EntryTask: task})
	})
	if got := r.issue().WorkerAt(phase.Step); got != role {
		t.Fatalf("the root's running role at step = %q, want the %s", got, role)
	}
	r.conn(role)
	closed := r.closeWhileProvisioning(4)
	r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: role, Generation: 1, Phase: phase.Step, Task: task, Entry: 1})
	r.runOnce()
	if !closed() {
		t.Fatalf("the %s's start provisioned no workspace, so the close was never made", role)
	}
	if got := r.launches(role); got != 1 {
		t.Fatalf("the start launched the %s %d times, want once: it read the gate open before the close", role, got)
	}
	if stops := r.holdStops(role); len(stops) != 1 || stops[0].HoldVersion != 4 {
		t.Fatalf("the close left the stops %+v of the %s, want one naming version 4: its first start was under way", stops, role)
	}
	r.runOnce()
	readyClaimAs(t, r.sup, r.token(role), role, "ses-"+string(role))
	r.wantHeld(role, 1, "at its ready")
	if prompts := r.conn(role).Prompts(); len(prompts) != 0 {
		t.Fatalf("the %s was prompted %+v with the gate closed, want nothing: the hold stops it before any task", role, prompts)
	}
	r.drain()
	r.wantHeld(role, 1, "after the drain")

	r.approve(4, 12)
	r.drain()
	if got := r.launches(role); got != 2 {
		t.Fatalf("the runtime started the %s %d times since the gate opened, want once", role, got-1)
	}
	c := r.machine(role).Claim()
	if c.WorkHeld() || c.State == supervise.StateSuspended {
		t.Fatalf("the started %s is %s by %q, want it running", role, c.State, c.SuspendedBy)
	}
	if c.Pending == nil || !strings.HasPrefix(c.Pending.Task, r.opening(4, 4)+"\n\n") || !strings.Contains(c.Pending.Task, task) {
		t.Fatalf("the started %s holds the task %+v, want the opening's sentences and then its work, %q", role, c.Pending, task)
	}
}

// mergingWithAReleasedMerger is a tree in merging under hold whose merger's pod was released
// while its pull request sat in the merge queue, its architect at work. Its merger is at work
// (the outbox's mergerAtWork): its issue stands in merging, and its claim took and retired the
// task of merging entry 1 (supervise.Claim.ServedEntry) of the issue's run, past every entry its
// phases row names.
func mergingWithAReleasedMerger(t *testing.T, hold config.Hold) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Merging, hold))
	r.live(claim.RoleArchitect)
	r.releasedMergerOfEntry1()
	return r
}

// releasedMergerOfEntry1 creates the merger's claim of the root as an idle release left it after
// the claim took and retired the task of merging entry 1 of the issue's run
// (supervise.Claim.ServedEntry): suspended with the source `released`, its session kept.
func (r *workHoldRig) releasedMergerOfEntry1() *supervise.Machine {
	r.t.Helper()
	return r.create(claim.RoleMerger, supervise.Claim{Generation: 1, ServingGeneration: 1, GivenEntry: 1, ServedEntry: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased, Session: "ses-merger", SessionFile: "/tmp/merger.jsonl"})
}

// mergerGoesOnWhileTheGateIsClosed covers H2 (b) and (c), H15 and H16, and I3's writers for a
// merger already at work. The close neither wakes a released merger nor stops it. Work that
// wakes or resumes a released merger at work, including CI settlement and merge-queue removal,
// runs while the gate is closed. A merger in a turn at the close is told "Your phase goes on."
// and goes on merging.
func mergerGoesOnWhileTheGateIsClosed(t *testing.T, hold config.Hold) {
	t.Helper()
	merger := claim.RoleMerger
	t.Run("a merger in a turn at the close", func(t *testing.T) {
		r := newWorkHoldRig(t, legionTree(phase.Merging, hold))
		r.working(merger)
		r.close(4)
		r.drain()
		if got := r.published(merger); len(got) != 1 || got[0] != r.mergerClose(4) {
			t.Fatalf("the merger in a turn was told %q, want %q", got, r.mergerClose(4))
		}
		if stops := r.holdStops(merger); len(stops) != 0 {
			t.Fatalf("the outbox holds the stops %+v of the merger, want none: the merger is at work", stops)
		}
		if c := r.machine(merger).Claim(); c.State != supervise.StateWorking || c.WorkHeld() || c.SuspensionHeld {
			t.Fatalf("the merger is %s, held %v, a stop held %v; want it at work and not stopped", c.State, c.WorkHeld(), c.SuspensionHeld)
		}
		if got := r.launches(merger); got != 1 {
			t.Fatalf("the close started the merger again (%d launches), want just its original launch", got)
		}
		r.recordMergersMerge()
	})
	for _, w := range []struct {
		name      string
		setup     func(t *testing.T, hold config.Hold) *workHoldRig
		act       func(r *workHoldRig)
		delivered bool
	}{
		{name: "a CI settlement's wake", act: func(r *workHoldRig) {
			r.apply("settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head1", Generation: 1,
				Snapshot: "head1-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}})
		}},
		{name: "a merge-queue removal", delivered: true, act: func(r *workHoldRig) {
			r.enqueue(record.MergeQueueRemoval{Number: 42, Head: "head1"})
		}},
		{name: "a merge forward's hold", delivered: true, act: func(r *workHoldRig) {
			r.mergerForwardMessage(record.MergeForwardHold)
		}},
		{name: "a merge forward's landed", delivered: true, act: func(r *workHoldRig) {
			r.mergerForwardMessage(record.MergeForwardLanded)
		}},
		{name: "the release backstop's wake", act: func(r *workHoldRig) {
			r.apply("backstop", intake.PodBackstopDue{ID: r.armBackstop(merger), Issue: r.tree.key, Role: merger})
		}},
		{name: "a listener's wake", act: func(r *workHoldRig) {
			r.apply("listener", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(r.token(merger)),
				At: r.clock.Now(), Report: "report-1"})
		}},
		{name: "a hook prompt", delivered: true, act: func(r *workHoldRig) {
			r.enqueue(record.HookPrompt{Hook: "merge-reminder", Role: merger, From: phase.Retro, To: phase.Merging,
				Count: 1, Counts: map[string]int{"retro-merging": 1}, PullRequest: "acme/widgets#42", Prompt: "Read the latest checks."})
		}},
		{name: "a retry of an entry its claim already took", act: func(r *workHoldRig) {
			r.mergerEntry(1, "")
			r.apply("restart", intake.RestartPhase{Issue: r.tree.key, Role: merger})
		}},
		{name: "a retry of an entry whose pending task a turn confirmed",
			setup: func(t *testing.T, hold config.Hold) *workHoldRig {
				r := newWorkHoldRig(t, legionTree(phase.Merging, hold))
				at := r.clock.Now()
				r.create(merger, supervise.Claim{Generation: 1, ServingGeneration: 1, GivenEntry: 1, ServedEntry: 0,
					State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
					Session: "ses-merger", SessionFile: "/tmp/merger.jsonl",
					Pending: &supervise.Delivery{ID: "outbox:1", Task: "Merge the pull request.",
						Generation: 1, Entry: 1, Phase: phase.Merging, QueuedAt: at, DeliveredAt: at, ConfirmedAt: at}})
				return r
			},
			act: func(r *workHoldRig) {
				r.mergerEntry(1, "")
				r.apply("restart", intake.RestartPhase{Issue: r.tree.key, Role: merger})
			}},
		{name: "a start of its phase", act: func(r *workHoldRig) {
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: merger, Generation: 1, Phase: phase.Merging,
				Task: "Merge the pull request."})
		}},
		{name: "the cutover's repair of a merger it left released", act: cutoverMergerRepaired},
	} {
		t.Run(w.name, func(t *testing.T) {
			setup := w.setup
			if setup == nil {
				setup = mergingWithAReleasedMerger
			}
			r := setup(t, hold)
			r.close(4)
			r.drain()
			if got := r.launches(merger); got != 0 {
				t.Fatalf("the close woke the released merger %d times, want none: no close message wakes it", got)
			}
			if got := r.published(merger); len(got) != 0 {
				t.Fatalf("the released merger was told %q, want nothing", got)
			}
			if stops := r.holdStops(merger); len(stops) != 0 {
				t.Fatalf("the outbox holds the stops %+v of the merger, want none: the merger is at work", stops)
			}
			w.act(r)
			r.runOnce()
			if got := r.launches(merger); got != 1 {
				t.Fatalf("%s launched the released merger %d times with the gate closed, want once: the merger is at work", w.name, got)
			}
			r.clock.advance(65 * time.Second)
			readyClaimAs(t, r.sup, r.token(merger), merger, "ses-merger")
			r.drain()
			if w.delivered {
				if got := r.published(merger); len(got) != 1 {
					t.Fatalf("%s delivered %q while the gate was closed, want one message", w.name, got)
				}
			}
			if c := r.machine(merger).Claim(); c.State == supervise.StateSuspended || c.WorkHeld() || c.SuspensionHeld {
				t.Fatalf("the woken merger is %s by %q, held %v, a stop held %v; want it running and not stopped",
					c.State, c.SuspendedBy, c.WorkHeld(), c.SuspensionHeld)
			}
			if stops := r.holdStops(merger); len(stops) != 0 {
				t.Fatalf("the outbox holds the stops %+v of the woken merger, want none", stops)
			}
			if got := r.launches(merger); got != 1 {
				t.Fatalf("the runtime started the merger %d times, want the one wake", got)
			}
			r.recordMergersMerge()
		})
	}
}

func (r *workHoldRig) putMergeForward(landed string) *record.MergeForward {
	r.t.Helper()
	forward := &record.MergeForward{Head: "head1", Landed: landed, Base: "main", Phase: phase.Testing,
		Why: record.ConflictCheckNotGreen, AskedAt: r.clock.Now()}
	head := forward.Head
	if landed != "" {
		head = landed
	}
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPullRequest(r.ctx, tx, record.PullRequest{State: record.PullRequestOpen,
			Issue: r.tree.key, Repo: "acme/widgets", Number: 42, Branch: "legion/" + r.tree.key,
			HeadSHA: head, Failing: []string{}, MergeForward: forward})
	})
	return forward
}

func (r *workHoldRig) mergerForwardMessage(step record.MergeForwardStep) {
	r.t.Helper()
	landed := ""
	if step == record.MergeForwardLanded {
		landed = "head2"
	}
	forward := r.putMergeForward(landed)
	r.enqueue(record.MergeForwardMessage{Role: claim.RoleMerger, Step: step, Head: forward.Head,
		Landed: forward.Landed, Base: forward.Base, Phase: phase.Merging, PullRequest: 42, Why: forward.Why})
}

// H16, I3: under `start` a released merger at work is woken for its own work while the gate is
// closed, and never for the close message (mergerGoesOnWhileTheGateIsClosed).
func TestStartHoldWakesAReleasedMergerForItsWork(t *testing.T) {
	t.Parallel()
	mergerGoesOnWhileTheGateIsClosed(t, config.HoldStart)
}

// H16, I3: under `work` too a released merger at work is woken for its own work while the gate is
// closed, never for the close message, and the hold stops no merger
// (mergerGoesOnWhileTheGateIsClosed).
func TestWorkHoldWakesAReleasedMergerForItsWork(t *testing.T) {
	t.Parallel()
	mergerGoesOnWhileTheGateIsClosed(t, config.HoldWork)
}

func (r *workHoldRig) mergerEntry(entry int64, handoff string) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleMerger,
			Claim: r.token(claim.RoleMerger), Entry: entry, EntryTask: "Merge the pull request.", HandoffCommit: handoff})
	})
}

// Report the merge as a GitHub fact once the test has observed the merger running. The rig
// runs a fake worker, not GitHub's merge queue.
func (r *workHoldRig) recordMergersMerge() {
	r.t.Helper()
	r.apply("merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, HeadSHA: "head1", MergeSHA: "merge1"})
	r.inTx(func(tx pgx.Tx) error {
		pr, err := r.records.PullRequestRow(r.ctx, tx, r.tree.key)
		if err != nil {
			return err
		}
		if pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge1" {
			r.t.Fatalf("pull request after the merge fact = %+v, want recorded merged at merge1", pr)
		}
		return nil
	})
}

func TestStartHoldKeepsAnUnstartedMergerWaiting(t *testing.T) {
	t.Parallel()
	mergerThatHasNotStartedWaits(t, config.HoldStart)
}

func TestWorkHoldKeepsAnUnstartedMergerWaiting(t *testing.T) {
	t.Parallel()
	mergerThatHasNotStartedWaits(t, config.HoldWork)
}

// H2 (a) and I3: each writer starts a merger whose claim has not taken the merging task. Its
// start waits while the record is closed, then still waits if Dispatch's approval does not
// stand. The same row runs within the retry backoff once both agree. A claim that took and
// retired an earlier entry's task serves that entry until a turn confirms the next one
// (supervise.Claim.ServingAt), so its delivered and unconfirmed task of entry 2 leaves it behind
// its entry.
func mergerThatHasNotStartedWaits(t *testing.T, hold config.Hold) {
	t.Helper()
	merger := claim.RoleMerger
	behind := func(r *workHoldRig, by supervise.SuspendSource) {
		r.mergerEntry(1, "")
		r.create(merger, supervise.Claim{Generation: 1, State: supervise.StateSuspended, SuspendedBy: by,
			Session: "ses-merger", SessionFile: "/tmp/merger.jsonl"})
	}
	for _, tc := range []struct {
		name       string
		at         phase.Phase
		hasPending bool
		act        func(*workHoldRig)
	}{
		{name: "transition into merging", at: phase.Retro, act: (*workHoldRig).retroHandsOff},
		{name: "retry of the merging entry", at: phase.Merging, act: func(r *workHoldRig) {
			r.mergerEntry(1, "")
			r.apply("retry", intake.RestartPhase{Issue: r.tree.key, Role: merger})
		}},
		{name: "retry of an entry whose pending task is unconfirmed", at: phase.Merging, hasPending: true, act: func(r *workHoldRig) {
			r.mergerEntry(2, "")
			at := r.clock.Now()
			r.create(merger, supervise.Claim{Generation: 1, ServingGeneration: 1, GivenEntry: 2, ServedEntry: 1,
				State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
				Session: "ses-merger", SessionFile: "/tmp/merger.jsonl",
				Pending: &supervise.Delivery{ID: "outbox:1", Task: "Merge the pull request.",
					Generation: 1, Entry: 2, Phase: phase.Merging, QueuedAt: at, DeliveredAt: at}})
			r.apply("retry", intake.RestartPhase{Issue: r.tree.key, Role: merger})
		}},
		{name: "boot resumes a claim behind its entry", at: phase.Merging, act: func(r *workHoldRig) {
			behind(r, supervise.SuspendedByDaemon)
			r.apply("boot", intake.DaemonBooted{})
		}},
		{name: "admission sends the owed entry", at: phase.Merging, act: func(r *workHoldRig) {
			behind(r, supervise.SuspendedByReleased)
			r.apply("tick", intake.ControllerTick{})
		}},
		{name: "cutover repair sends the owed entry", at: phase.Merging, act: func(r *workHoldRig) {
			behind(r, supervise.SuspendedByReleased)
			r.mergerEntry(1, "head1")
			r.apply("cutover", intake.CutoverMergerRepair{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(tc.at, hold))
			r.close(4)
			tc.act(r)
			starts := r.startsOf(merger)
			if len(starts) != 1 || starts[0].Entry == 0 || starts[0].WakeKind != "" || starts[0].News {
				t.Fatalf("starts = %+v, want one start carrying an untaken merging entry", starts)
			}
			r.wantMergerStartOnBackoff("waits for the design gate")

			// Open the record before Dispatch shows the approval standing.
			client := r.runner.dispatch.(*outboxDispatch)
			standing := client.approval
			client.approval = dispatch.Approval{State: "pending", LatestVersion: 4}
			r.approve(4, 12)
			r.clock.advance(record.RetryBackoffMost)
			r.wantMergerStartOnBackoff("waits for Dispatch to show the approval")

			client.approval = standing
			r.clock.advance(record.RetryBackoffMost)
			r.runOnce()
			if got := r.launches(merger); got != 1 {
				t.Fatalf("the merger launched %d times within the backoff after the opening, want once", got)
			}
			if tc.hasPending {
				readyClaimAs(t, r.sup, r.token(merger), merger, "ses-merger")
				r.takeTheTask(merger)
				r.clock.advance(record.RetryBackoffMost)
				r.runOnce()
			}
			if got := r.rows(record.OutboxKindSupervise, "start", merger); got != 0 {
				t.Fatalf("the outbox still holds %d merger starts after opening, want none", got)
			}
			r.recordMergersMerge()
		})
	}
	for _, step := range record.DesignSteps {
		t.Run(string(step)+" gate", func(t *testing.T) {
			tree := legionTree(phase.Merging, hold)
			tree.steps = []record.DesignStep{step}
			r := newWorkHoldRig(t, tree)
			r.mergerEntry(1, "")
			artifact := "gated-" + string(step)
			gate := record.DesignGate{Issue: r.tree.key, Step: step, ArtifactID: artifact,
				ApprovedVersion: new(3), LatestVersion: 4, EverOpened: true}
			putOutboxGate(t, r.pool, r.records, gate)
			putOutboxTold(t, r.pool, r.records, r.tree.key, map[record.DesignStep]int{step: 4})
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: merger, Generation: 1,
				Phase: phase.Merging, Entry: 1, Task: "Merge the pull request."})
			r.wantMergerStartOnBackoff("waits for the design gate")
			gate.ApprovedVersion = new(4)
			putOutboxGate(t, r.pool, r.records, gate)
			r.clock.advance(record.RetryBackoffMost)
			r.runOnce()
			if got := r.launches(merger); got != 1 {
				t.Fatalf("after the %s gate opened the merger launched %d times, want once", step, got)
			}
			r.recordMergersMerge()
		})
	}
}

func (r *workHoldRig) wantMergerStartOnBackoff(reason string) {
	r.t.Helper()
	r.runOnce()
	if got := r.launches(claim.RoleMerger); got != 0 {
		r.t.Fatalf("the unstarted merger launched %d times, want no launch: %s", got, reason)
	}
	var last string
	var next time.Time
	if err := r.pool.QueryRow(r.ctx, `select last_error, next_at from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'merger'`, r.tree.key).Scan(&last, &next); err != nil {
		r.t.Fatalf("read merger start retry: %v", err)
	}
	if !strings.Contains(last, reason) || !next.After(r.clock.Now()) || next.After(r.clock.Now().Add(record.RetryBackoffMost)) {
		r.t.Fatalf("merger start wait = %q, next try %s; want %q on the retry backoff after %s", last, next, reason, r.clock.Now())
	}
}

// liveMergerAtWork launches the merger's claim of the root, which took and retired the task of
// merging entry 1 of the issue's run (supervise.Claim.ServedEntry), the entry its phases row names,
// and makes its agent ready on a session of its own: a merger at work (the outbox's mergerAtWork).
func (r *workHoldRig) liveMergerAtWork() *supervise.Machine {
	r.t.Helper()
	merger := claim.RoleMerger
	r.mergerEntry(1, "")
	machine := r.create(merger, supervise.Claim{State: supervise.StateQueued, ServingGeneration: 1, GivenEntry: 1, ServedEntry: 1})
	r.handle(merger, supervise.RequestSpawn{Claim: r.token(merger)})
	readyClaimAs(r.t, r.sup, r.token(merger), merger, "ses-merger")
	return machine
}

// H2 (d): a news-only start to a merger at work waits while the record is closed. It sends the
// news once the record opens, even though Dispatch still reports no standing approval. A news-only
// start to a merger that is not at work, whose live claim has taken no task of the issue's run
// (supervise.Claim.ServingAt), waits as every row of such a merger waits
// (mergerWaitsForTheDesignGate): while the record is closed, and then until Dispatch shows the
// approval standing.
func TestGatesHoldMergerNewsOnlyWaitsOnTheRecord(t *testing.T) {
	t.Parallel()
	underBothGateHolds(t, func(t *testing.T, hold config.Hold) {
		for _, tc := range []struct {
			name   string
			atWork bool
		}{{name: "a merger at work", atWork: true}, {name: "a merger not at work"}} {
			t.Run(tc.name, func(t *testing.T) {
				merger := claim.RoleMerger
				r := newWorkHoldRig(t, legionTree(phase.Merging, hold).withNews())
				if tc.atWork {
					r.liveMergerAtWork()
				} else {
					r.live(merger)
				}
				r.close(4)
				client := r.runner.dispatch.(*outboxDispatch)
				standing := client.approval
				client.approval = dispatch.Approval{State: "pending", LatestVersion: 4}
				r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: merger, Generation: 1, Phase: phase.Merging, News: true})
				r.runOnce()
				if last := r.newsOnlyStartWait(); !strings.Contains(last, "waits for the design gate") {
					t.Fatalf("news-only start while the record is closed = %q; want it waiting for the design gate", last)
				}
				r.approve(4, 12)
				r.drain()
				if !tc.atWork {
					if last := r.newsOnlyStartWait(); !strings.Contains(last, "waits for Dispatch to show the approval") {
						t.Fatalf("news-only start to a merger not at work with the record open = %q; want it waiting for Dispatch", last)
					}
					client.approval = standing
					r.drain()
				}
				if got := r.rows(record.OutboxKindSupervise, "start", merger); got != 0 {
					t.Fatalf("%d merger news starts still wait with the gate open, want none", got)
				}
				if pending := r.machine(merger).Claim().Pending; pending == nil || !pending.NewsOnly ||
					!strings.Contains(pending.Task, "A merge the closed gate held is released.") {
					t.Fatalf("the merger's pending delivery = %+v, want its news and the opening", pending)
				}
			})
		}
	})
}

// newsOnlyStartWait is the last error of the merger's news-only start the outbox holds.
func (r *workHoldRig) newsOnlyStartWait() string {
	r.t.Helper()
	var last string
	if err := r.pool.QueryRow(r.ctx, `select last_error from outbox where issue = $1 and kind = 'supervise'
		and payload->>'news' = 'true' and payload->>'role' = 'merger'`, r.tree.key).Scan(&last); err != nil {
		r.t.Fatalf("read the merger's news-only start: %v", err)
	}
	return last
}

// mergerMovedBack is a tree under hold whose root moved back out of merging and has come forward
// to retro again: the merger's claim of the earlier merging entry, 1, took and retired that
// entry's task (supervise.Claim.ServedEntry) and was released, and the merger's phases row still
// stands on that entry. The retro's handoff moves the root into merging again (reenterMerging).
func mergerMovedBack(t *testing.T, hold config.Hold) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, legionTree(phase.Retro, hold))
	r.mergerEntry(1, "")
	r.releasedMergerOfEntry1()
	return r
}

// retroHandsOff is the implementer's handoff of the retro of r's root, which moves the root into
// merging (workflow's TriggerRetroCompleted) and writes the merger's start of its entry.
func (r *workHoldRig) retroHandsOff() {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer,
			Claim: r.token(claim.RoleImplementer)})
	})
	r.apply("retro-done", intake.HandoffComplete{Issue: r.tree.key, Role: claim.RoleImplementer,
		Claim: r.token(claim.RoleImplementer), Generation: 1, Commit: "head1", Summary: "Retro done."})
}

// reenterMerging is the retro's handoff of r's root, which moves it into merging again
// (retroHandsOff): the transition raises the merger's phases row to entry 2 and writes the start
// of that entry (workflow's enter).
func (r *workHoldRig) reenterMerging() {
	r.t.Helper()
	r.retroHandsOff()
	if at := r.issue().Phase; at != phase.Merging {
		r.t.Fatalf("the retro's handoff left %s in %s, want it in merging", r.tree.key, at)
	}
	var entries []int64
	for _, start := range r.startsOf(claim.RoleMerger) {
		if start.Entry != 0 {
			entries = append(entries, start.Entry)
		}
	}
	if len(entries) != 1 || entries[0] != 2 {
		r.t.Fatalf("the merger's starts of an entry carry %v, want the one start of entry 2", entries)
	}
}

// settlementWake is the wake row a CI settlement writes for r's released merger (workflow's
// wakeRow): a start of the issue's run that names no phase and no entry, marked with the
// settlement's kind.
func settlementWake(r *workHoldRig) record.SuperviseRequest {
	const detail = "head1 settled"
	return record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleMerger, Generation: 1,
		Task: workflow.WakeTask(pods.WakeChecks, detail, workflow.StoppedByRelease), WakeKind: pods.WakeChecks, WakeDetail: detail}
}

// wantMergerNotWoken fails the test unless r's merger is still released and was never launched,
// and every row of the root whose kind is in kinds, the merger's starts among them where kinds
// names supervise, last waited for the design gate.
func (r *workHoldRig) wantMergerNotWoken(when string, kinds ...record.OutboxKind) {
	r.t.Helper()
	if got := r.launches(claim.RoleMerger); got != 0 {
		r.t.Fatalf("%s the merger was launched %d times with the gate closed, want none: it is not at work", when, got)
	}
	if c := r.machine(claim.RoleMerger).Claim(); !c.Released() {
		r.t.Fatalf("%s the merger is %s by %q, want it still released", when, c.State, c.SuspendedBy)
	}
	for _, kind := range kinds {
		rows := r.outboxRowsOf(kind)
		if len(rows) == 0 {
			r.t.Fatalf("%s the outbox holds no %s row, want each waiting for the design gate", when, kind)
		}
		for _, row := range rows {
			if !strings.Contains(row.last, "waits for the design gate") {
				r.t.Fatalf("%s the %s row %s last answered %q, want it waiting for the design gate", when, kind, row.payload, row.last)
			}
		}
	}
}

// heldRow is a row the outbox holds, as a failure names it: its payload and its last error.
type heldRow struct{ payload, last string }

// outboxRowsOf is each row of kind the outbox holds for the root, oldest first.
func (r *workHoldRig) outboxRowsOf(kind record.OutboxKind) []heldRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload::text, last_error from outbox where issue = $1 and kind = $2 order by id`,
		r.tree.key, string(kind))
	if err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	defer rows.Close()
	var held []heldRow
	for rows.Next() {
		var row heldRow
		if err := rows.Scan(&row.payload, &row.last); err != nil {
			r.t.Fatalf("read a %s row: %v", kind, err)
		}
		held = append(held, row)
	}
	return held
}

// H2 (e): a merger whose issue moved back out of merging after its claim took its last task is
// not at work, while the root stands out of merging and, once the root enters merging again, until
// its claim takes the task of the current entry, so no row of it goes on while the gate is closed,
// whatever the row's kind (mergerMovedBack: its released claim served entry 1). The gate closes
// while the root stands in retro. Each case hands the merger one row before the root enters
// merging again and one after, when the merger's phases row stands on entry 2 beside the start of
// that entry: the row and the start each wait for the design gate, and the merger is never
// launched. Before the move no CI settlement wakes the merger, since the workflow wakes the
// workers of the open phase, so that case queues the wake row a settlement writes. After the move
// a settlement takes no wake of its own, since that row still waits (store's StartQueued), so the
// one wake row stands. A merge-queue message (deliverHeld) and a delivery's wake (wakeForDelivery)
// are handed to their executors before the move, as a merge-queue removal and a hook prompt hand
// them, since a removal of an issue out of merging ends undelivered, and each answers a wait for
// the gate; after it the rows themselves run. At the opening each runs once: the merger is
// launched once, takes the task of entry 2, is told the row's message once, and merges. The
// negative control lets every wake of a merger through the gate: designGateHoldsStart passes each
// wake row (record.SuperviseRequest.WakeKind), and deliveryWake wakes each released merger with no
// read of the gate. Under it the wake row, the held message and the delivery's wake each launch the
// released merger while the gate is closed.
func mergerThatMovedBackWaits(t *testing.T, hold config.Hold) {
	t.Helper()
	merger := claim.RoleMerger
	removal := record.MergeQueueRemoval{Number: 42, Head: "head1"}
	prompt := record.HookPrompt{Hook: "merge-reminder", Role: merger, From: phase.Retro, To: phase.Merging,
		Count: 1, Counts: map[string]int{"retro-merging": 1}, PullRequest: "acme/widgets#42", Prompt: "Read the latest checks."}
	for _, tc := range []struct {
		name string
		// before hands the merger its row with the root in retro and after with the root in
		// merging again; each answers the error of a row it hands an executor itself, and nil
		// where it queues the row.
		before, after func(r *workHoldRig) error
		// waits is whether before hands its row to an executor itself, which answers a wait for
		// the gate.
		waits bool
		// kind is the kind of the row after queues.
		kind record.OutboxKind
		// told is the message the merger's session is told once at the opening, "" for none.
		told func(r *workHoldRig) string
	}{
		{name: "a CI settlement's wake", kind: record.OutboxKindSupervise,
			before: func(r *workHoldRig) error {
				r.enqueue(settlementWake(r))
				return nil
			},
			after: func(r *workHoldRig) error {
				r.apply("settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head1", Generation: 1,
					Snapshot: "head1-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}})
				return nil
			}},
		{name: "a merge-queue message", kind: record.OutboxKindMergeQueueRemoval, waits: true,
			before: func(r *workHoldRig) error {
				return r.runner.deliverHeld(r.ctx, record.OutboxRow{ID: 9003, Issue: r.tree.key}, heldMessage{issue: r.issue(),
					token: r.token(merger), role: merger, what: "the merge-queue removal of " + r.tree.key,
					message: removal.Message(r.tree.key, "acme/widgets"), attributes: []any{"issue", r.tree.key},
					claimEnded: "the removal finished undelivered", delivered: "the removal delivered"})
			},
			after: func(r *workHoldRig) error {
				r.enqueue(removal)
				return nil
			},
			told: func(r *workHoldRig) string { return removal.Message(r.tree.key, "acme/widgets") }},
		{name: "a delivery's wake", kind: record.OutboxKindHookPrompt, waits: true,
			before: func(r *workHoldRig) error {
				_, _, err := r.runner.wakeForDelivery(r.ctx, r.token(merger), "the hook prompt of "+r.tree.key, 0)
				return err
			},
			after: func(r *workHoldRig) error {
				r.enqueue(prompt)
				return nil
			},
			told: func(r *workHoldRig) string { return prompt.Message(r.tree.key) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := mergerMovedBack(t, hold)
			r.close(4)
			r.drain()
			r.wantMergerNotWoken("after the close")
			switch err := tc.before(r); {
			case !tc.waits && err != nil:
				t.Fatalf("%s with the root in retro = %v, want its row queued", tc.name, err)
			case tc.waits && (!errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for the design gate")):
				t.Fatalf("%s with the root in retro = %v, want it waiting for the design gate", tc.name, err)
			}
			r.runOnce()
			r.wantMergerNotWoken("with the root in retro")

			r.reenterMerging()
			if err := tc.after(r); err != nil {
				t.Fatalf("%s with the root in merging again = %v, want its row queued", tc.name, err)
			}
			kinds := []record.OutboxKind{record.OutboxKindSupervise}
			if tc.kind == record.OutboxKindSupervise {
				if got := r.wakesOf(merger); got != 1 {
					t.Fatalf("the outbox holds %d wake rows of the merger after the CI settlement, want the one queued before the move", got)
				}
			} else {
				kinds = append(kinds, tc.kind)
			}
			r.drain()
			r.wantMergerNotWoken("with the root in merging again", kinds...)

			r.approve(4, 12)
			r.drain()
			if got := r.launches(merger); got != 1 {
				t.Fatalf("the opening launched the merger %d times, want once", got)
			}
			readyClaimAs(t, r.sup, r.token(merger), merger, "ses-merger")
			r.drain()
			// A wake row that ran before the start of entry 2 handed the merger its task first,
			// and the start's task waits until a turn takes that one (supervise's queue).
			if p := r.machine(merger).Claim().Pending; p != nil && p.Entry != 2 {
				r.takeTheTask(merger)
				r.drain()
			}
			if got := r.launches(merger); got != 1 {
				t.Fatalf("the runtime started the merger %d times, want the one launch", got)
			}
			if got := r.rows(record.OutboxKindSupervise, "start", merger); got != 0 {
				t.Fatalf("the outbox still holds %d merger starts after the opening, want none: %v", got, r.outboxRowsOf(record.OutboxKindSupervise))
			}
			if got := r.rows(tc.kind, "", ""); got != 0 {
				t.Fatalf("the outbox still holds %d %s rows after the opening, want none", got, tc.kind)
			}
			if c := r.machine(merger).Claim(); c.GivenEntry != 2 || c.State == supervise.StateSuspended {
				t.Fatalf("the merger is %s, given entry %d; want it running with the task of entry 2", c.State, c.GivenEntry)
			}
			if tc.told != nil {
				want, n := tc.told(r), 0
				for _, message := range r.published(merger) {
					if message == want {
						n++
					}
				}
				if n != 1 {
					t.Fatalf("the merger was told %q, want %q once", r.published(merger), want)
				}
			}
			r.recordMergersMerge()
		})
	}
}

// wakesOf is how many wake rows of role (record.SuperviseRequest.WakeKind) the outbox holds for
// the root.
func (r *workHoldRig) wakesOf(role claim.Role) int {
	r.t.Helper()
	n := 0
	for _, start := range r.startsOf(role) {
		if start.WakeKind != "" {
			n++
		}
	}
	return n
}

func TestStartHoldKeepsAMergerThatMovedBackWaiting(t *testing.T) {
	t.Parallel()
	mergerThatMovedBackWaits(t, config.HoldStart)
}

func TestWorkHoldKeepsAMergerThatMovedBackWaiting(t *testing.T) {
	t.Parallel()
	mergerThatMovedBackWaits(t, config.HoldWork)
}

// H2's rule of a merger at work (the outbox's mergerAtWork): its issue stands in merging, and its
// claim serves the issue's run at the entry the merger's phases row names, or a later one, as
// supervise.Claim.ServingAt reads the claim. A claim that retired an entry serves it until a turn
// confirms a later task, so a confirmed task of a lower entry, or an unconfirmed one of the
// entry, leaves it behind; a claim that retired none serves the task it holds of the issue's run
// and phase; and a claim kept from an earlier run serves none of this one. Each arm is pinned: a
// claim that served an entry between 0 and the row's is not at work, so a rule that read any
// served entry as at work fails here.
func TestGatesHoldMergerAtWorkServesTheCurrentMergingEntry(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	task := func(entry int64, delivered, confirmed bool) *supervise.Delivery {
		d := &supervise.Delivery{ID: "outbox:1", Task: "Merge the pull request.", Generation: 1, Entry: entry, Phase: phase.Merging, QueuedAt: at}
		if delivered {
			d.DeliveredAt = at
		}
		if confirmed {
			d.ConfirmedAt = at
		}
		return d
	}
	merging := record.Issue{Key: "LEGION-208", Phase: phase.Merging, Generation: 1}
	retro, nextRun := merging, merging
	retro.Phase, nextRun.Generation = phase.Retro, 2
	for _, tc := range []struct {
		name  string
		issue record.Issue
		entry int64
		held  supervise.Claim
		found bool
		want  bool
	}{
		{name: "no claim found", issue: merging, entry: 1, held: supervise.Claim{ServingGeneration: 1, ServedEntry: 1}},
		{name: "a claim that served the entry", issue: merging, entry: 1, found: true, want: true,
			held: supervise.Claim{ServingGeneration: 1, ServedEntry: 1}},
		{name: "a claim that served a later entry", issue: merging, entry: 1, found: true, want: true,
			held: supervise.Claim{ServingGeneration: 1, ServedEntry: 2}},
		{name: "a claim that served the entry, its issue moved back out of merging", issue: retro, entry: 1, found: true,
			held: supervise.Claim{ServingGeneration: 1, ServedEntry: 1}},
		{name: "a claim that served an earlier entry, its issue in merging again", issue: merging, entry: 2, found: true,
			held: supervise.Claim{ServingGeneration: 1, ServedEntry: 1}},
		{name: "a claim that served an earlier entry and holds the entry's task a turn confirmed", issue: merging, entry: 2,
			found: true, want: true, held: supervise.Claim{ServingGeneration: 1, ServedEntry: 1, Pending: task(2, true, true)}},
		{name: "a claim that served an earlier entry and holds the entry's task unconfirmed", issue: merging, entry: 2, found: true,
			held: supervise.Claim{ServingGeneration: 1, ServedEntry: 1, Pending: task(2, true, false)}},
		{name: "a claim that holds a lower entry's task a turn confirmed", issue: merging, entry: 2, found: true,
			held: supervise.Claim{ServingGeneration: 1, Pending: task(1, true, true)}},
		{name: "a fresh claim that holds the entry's task, not yet sent", issue: merging, entry: 1, found: true, want: true,
			held: supervise.Claim{Pending: task(1, false, false)}},
		{name: "a fresh claim that holds a wake's task of no phase", issue: merging, found: true,
			held: supervise.Claim{Pending: &supervise.Delivery{ID: "outbox:2", Task: "A CI settlement woke you.", Generation: 1, QueuedAt: at}}},
		{name: "a fresh claim that holds no task", issue: merging, found: true},
		{name: "a claim kept from an earlier run", issue: nextRun, entry: 1, found: true,
			held: supervise.Claim{ServingGeneration: 1, ServedEntry: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mergerAtWork(tc.issue, tc.entry, tc.held, tc.found); got != tc.want {
				run, served := tc.held.ServingAt(tc.issue.Generation, tc.issue.Phase)
				t.Fatalf("mergerAtWork = %t (the claim serves run %d at entry %d; the issue is at run %d in %s, the row on entry %d), want %t",
					got, run, served, tc.issue.Generation, tc.issue.Phase, tc.entry, tc.want)
			}
		})
	}
}

// askedOfTheImplementer records r's pull request #42 at head1 with the merge forward of head1 onto
// main asked of the implementer in testing, and answers that ask's message as the workflow queues
// it (workflow's mergeForward).
func askedOfTheImplementer(r *workHoldRig) record.MergeForwardMessage {
	r.t.Helper()
	r.putMergeForward("")
	return record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "head1", Base: "main",
		Phase: phase.Testing, PullRequest: 42, Why: record.ConflictCheckNotGreen}
}

// toldOnly fails the test unless role's topic was told message and nothing else.
func (r *workHoldRig) toldOnly(role claim.Role, message string) {
	r.t.Helper()
	if got := r.published(role); len(got) != 1 || got[0] != message {
		r.t.Fatalf("the %s was told %q, want %q alone", role, got, message)
	}
}

// A held message (deliverHeld: a merge forward's message and a merge-queue removal) reads the
// gate through the one fence that holds its role's start (startWaitsForTheHold), so it holds a
// released role as that role's own start is held, and no other; the wake of a released merger
// reads the gate too, at the fence of a merger not at work (deliveryWake,
// releasedMergerWaitsForTheDesignGate). Under `start` the fence holds no role for the gate, since
// every running phase goes on: with the gate closed, a merge forward's ask to a released
// implementer wakes it, and the ask reaches the woken implementer's session. Under `work` that ask
// waits while the gate is closed: its attempt before the hold's stop of the released implementer
// is made meets the fence's routine wait and wakes nothing, and its row then waits through the
// stop. The opening starts the implementer, and the ask reaches the session of that launch. Under
// both values a merge-queue removal to a released merger at work (mergingWithAReleasedMerger), a
// row that goes to the merger alone, wakes it and reaches its session, and so does a held message
// to a released architect, whose start no value holds. No row's message goes to an architect, so
// the test hands the architect's message to deliverHeld as each of those rows' executors hands its
// own. A merger that is not at work is H2 (e)'s (mergerThatMovedBackWaits).
func TestStartHoldWakesAReleasedWorkerForAHeldMessageAndWorkHoldsItUntilTheOpening(t *testing.T) {
	t.Parallel()
	for _, hold := range []config.Hold{config.HoldStart, config.HoldWork} {
		t.Run(string(hold)+": a merge forward's ask to a released implementer", func(t *testing.T) {
			implementer := claim.RoleImplementer
			r := newWorkHoldRig(t, legionTree(phase.Testing, hold))
			r.released(implementer)
			// The listener names the session it stored each publish for, as its 200 does
			// (notify.Publisher.Publish): the implementer's, which each launch of it registers. So
			// the ask's end reads the launch it reached, and asks that launch nothing again
			// (workflow.MergeForwardAskEnded).
			r.publisher.holdBy(func() string { return "ses-implementer" })
			ask := askedOfTheImplementer(r)
			r.close(4)
			if hold == config.HoldWork {
				// The hold's stop of the released implementer is queued and not made yet, so this
				// attempt reads the implementer released, and the fence itself holds it.
				want := fmt.Sprintf("the merge-forward ask of %[1]s does not wake the released implementer: the implementer of %[1]s "+
					"waits for the work hold of its tree to end: version 4 of the spec document (%[2]s) of %[1]s closed the design gate",
					r.tree.key, r.tree.document)
				if err := r.runner.execute(r.ctx, mustOutboxRow(t, r.tree.key, ask, r.clock.Now())); !routineWait(err) || err.Error() != want {
					t.Fatalf("the ask's attempt before the hold's stop = %v, want the work hold's routine wait %q", err, want)
				}
				if got := r.launches(implementer); got != 0 {
					t.Fatalf("the ask's attempt before the hold's stop started the implementer %d times, want none", got)
				}
			}
			r.drain()
			r.enqueue(ask)
			r.runOnce()
			if hold == config.HoldWork {
				r.drain()
				r.wantHeld(implementer, 0, "while the gate is closed")
				if got := r.published(implementer); len(got) != 0 {
					t.Fatalf("the implementer was told %q while the gate is closed, want nothing", got)
				}
				if got := r.rows(record.OutboxKindMergeForward, "", ""); got != 1 {
					t.Fatalf("the outbox holds %d merge-forward rows while the gate is closed, want the ask waiting", got)
				}
				r.approve(4, 12)
				r.drain()
			}
			if got := r.launches(implementer); got != 1 {
				t.Fatalf("the runtime started the released implementer %d times, want once", got)
			}
			r.clock.advance(65 * time.Second)
			readyClaimAs(t, r.sup, r.token(implementer), implementer, "ses-implementer")
			r.drain()
			r.toldOnly(implementer, ask.Message(r.tree.key, "acme/widgets"))
			if got := r.rows(record.OutboxKindMergeForward, "", ""); got != 0 {
				t.Fatalf("the outbox still holds %d merge-forward rows, want the ask delivered and finished", got)
			}
		})
		t.Run(string(hold)+": a merge-queue removal to a released merger", func(t *testing.T) {
			merger := claim.RoleMerger
			r := mergingWithAReleasedMerger(t, hold)
			r.close(4)
			r.drain()
			removal := record.MergeQueueRemoval{Number: 42, Head: "head1"}
			r.enqueue(removal)
			r.runOnce()
			if got := r.launches(merger); got != 1 {
				t.Fatalf("the removal started the released merger %d times with the gate closed, want once", got)
			}
			r.clock.advance(65 * time.Second)
			readyClaimAs(t, r.sup, r.token(merger), merger, "ses-merger")
			r.drain()
			r.toldOnly(merger, removal.Message(r.tree.key, "acme/widgets"))
		})
		t.Run(string(hold)+": a held message to a released architect", func(t *testing.T) {
			architect := claim.RoleArchitect
			r := newWorkHoldRig(t, legionTree(phase.Testing, hold))
			r.released(architect)
			r.close(4)
			r.drain()
			if got := r.launches(architect); got != 0 {
				t.Fatalf("the close started the released architect %d times, want none", got)
			}
			m := heldMessage{issue: r.issue(), token: r.token(architect), role: architect, what: "the held message of " + r.tree.key,
				message: r.tree.key + ": a message the daemon holds for the architect's session.", attributes: []any{"issue", r.tree.key},
				claimEnded: "the held message finished undelivered: the architect's claim has failed or retired",
				delivered:  "the held message delivered to the architect"}
			// deliverHeld reads two things of its row: the id, which keys the publish, and the pause
			// that held the row (record.OutboxRow.HeldByPause), which held none of this one.
			row := record.OutboxRow{ID: 9002, Issue: r.tree.key}
			want := "the held message of " + r.tree.key + " waits for its architect's released pod to come back"
			if err := r.runner.deliverHeld(r.ctx, row, m); err == nil || err.Error() != want {
				t.Fatalf("the message's first attempt with the gate closed = %v, want the wake's wait %q", err, want)
			}
			if got := r.launches(architect); got != 1 {
				t.Fatalf("the message started the released architect %d times with the gate closed, want once", got)
			}
			r.clock.advance(65 * time.Second)
			readyClaimAs(t, r.sup, r.token(architect), architect, "ses-architect")
			if err := r.runner.deliverHeld(r.ctx, row, m); err != nil {
				t.Fatalf("the message's attempt once the woken architect is ready = %v, want it delivered", err)
			}
			r.toldOnly(architect, m.message)
		})
	}
}

// Spec step 4: a project's pause and its resume end no work hold. The resume posts the end of
// the pause to every machine, resumes each spawn the pause owed, wakes every lane and applies an
// admission pass; the claims the hold stopped stay stopped through all of it, and the opening
// starts each of them.
func TestWorkHoldIsNotEndedByAPauseResume(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.working(claim.RoleImplementer)
	r.released(claim.RoleTester)
	r.close(4)
	r.drain()
	endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
	r.drain()
	r.wantHeld(claim.RoleImplementer, 1, "after the close")
	r.wantHeld(claim.RoleTester, 0, "after the close")

	st := r.trees
	podRecords, err := st.PodRecordsOf(r.tree.project)
	if err != nil {
		t.Fatal(err)
	}
	pauses := &projectPause{store: st, records: projectRecords{Store: r.records, project: r.tree.project}, pods: podRecords,
		project: r.tree.project, token: r.tokenProject, now: r.clock.Now, log: quietLogger(),
		workflow: &workflowRuntime{pool: r.pool, records: r.records, handlers: r.runner.handlers}, supervisor: r.sup}
	pauses.workflow.outboxWake.Store(r.runner)
	if pauses.service, err = pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: r.tree.project,
		Config: config.Config{}, Effects: pauses, Log: quietLogger(), Now: r.clock.Now}); err != nil {
		t.Fatalf("build the pause service: %v", err)
	}
	// The pause as the service's own transaction writes it, its flag set from it as the outbox's
	// sweep sets it; nothing of the tree is live to stop. The service refuses a pause of its own
	// under this rig's runtime (pause.Unavailable), not a resume.
	if _, _, err := st.Pause(r.ctx, store.PauseRequest{Project: r.tree.project, By: pauseOperator, Reason: "the model provider is down",
		At: r.clock.Now(), StopRow: pause.StopRow}); err != nil {
		t.Fatalf("pause the project: %v", err)
	}
	if err := pauses.service.Refresh(r.ctx); err != nil {
		t.Fatalf("set the pause's flag: %v", err)
	}
	r.drain()
	// The resume posts the end of the pause to every machine and runs the rest of its effects
	// (projectPause.Resumed); each spawn a pause owed is resumed by rule besides.
	ended, _, err := pauses.service.Resume(r.ctx, pauseOperator)
	if err != nil {
		t.Fatalf("resume the project: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		pauses.resumeOwedSpawn(r.token(role), ended.ID)
		awaitDrained(t, r.sup, r.token(role), "the resume")
	}
	r.drain()
	r.wantHeld(claim.RoleImplementer, 1, "after the pause's resume")
	r.wantHeld(claim.RoleTester, 0, "after the pause's resume")

	r.approve(4, 12)
	r.drain()
	opening := r.opening(4, 4)
	r.wantStarted(claim.RoleImplementer, 1, opening+"\n\n"+r.resumeTask())
	r.wantStarted(claim.RoleTester, 0, opening+"\n\n"+"The issue's other roles may ask you questions.")
}

// H14, check a3d61f8e: a released phase worker that is not a merger is not woken at the close; the
// hold takes it over its release at once, its session and its pending task kept. A CI settlement's
// task, the release backstop's wake and a hook prompt during the hold start none of it, and the
// opening starts it with one task that starts with the close message's sentences and carries the
// task it kept. The hold outlasts the hour a kept role message waits for a session of its role
// (keptRoleMessageHoldBound), and the hook prompt is still delivered at the opening: a claim the
// hold holds counts as a start that is coming (wakeComing).
func TestWorkHoldKeepsAReleasedWorkerStoppedUntilTheOpening(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer,
			Claim: r.token(claim.RoleImplementer), Entry: 1, EntryTask: keptTask})
	})
	r.releasedWithATask(claim.RoleImplementer, keptTask, 1)
	launched := r.launches(claim.RoleImplementer)

	r.close(4)
	if got := r.rows(record.OutboxKindRoleMessage, "", ""); got != 0 {
		t.Fatalf("the close queued %d role messages, want none: a released worker that is not a merger is not woken", got)
	}
	r.drain()
	r.wantHeld(claim.RoleImplementer, launched, "after the close")

	// A CI settlement of the head, the release backstop coming due, and a hook prompt for the role,
	// whose topic no session holds while the hold has its claim stopped.
	r.publisher.setAbsent(notify.RoleTopicPrefix + string(r.token(claim.RoleImplementer)))
	r.apply("settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head1", Generation: 1,
		Snapshot: "head1-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}})
	backstop := r.armBackstop(claim.RoleImplementer)
	r.apply("backstop", intake.PodBackstopDue{ID: backstop, Issue: r.tree.key, Role: claim.RoleImplementer})
	r.enqueue(firedHook)
	r.drain()

	r.wantHeld(claim.RoleImplementer, launched, "after a settlement, a backstop and a hook prompt")
	if c := r.machine(claim.RoleImplementer).Claim(); c.Pending == nil || c.Pending.Task != keptTask || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the held implementer holds %+v, want the task it kept, unconfirmed", c.Pending)
	}
	if got := r.rows(record.OutboxKindHookPrompt, "", ""); got != 1 {
		t.Fatalf("the hook prompt ran with the role held (%d rows left), want it waiting for the opening", got)
	}
	r.clock.advance(keptRoleMessageHoldBound + time.Minute)
	r.drain()
	if got := r.rows(record.OutboxKindHookPrompt, "", ""); got != 1 {
		t.Fatalf("the hook prompt's row ended past its hour with the role held (%d rows left), want it waiting for the opening", got)
	}

	r.publisher.setAbsent()
	r.approve(4, 12)
	r.drain()
	r.wantStarted(claim.RoleImplementer, launched, r.opening(4, 4)+"\n\n"+keptTask)
	if got := r.published(claim.RoleImplementer); len(got) != 1 || got[0] != firedHook.Message(r.tree.key) {
		t.Fatalf("the implementer was told %q once the gate opened, want the hook's prompt", got)
	}
}

// Spec step 3, H8, check a3d61f8e: the close message reaches a phase worker in a turn, and its
// stop is posted then, 2 minutes on: the worker is stopped by the hold when its turn ends, or its
// turn is cut 2 minutes after the message reached it, its session kept.
func TestWorkHoldStopsALiveWorkerAtItsTurnsEndOrTwoMinutesAfterTheMessage(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"its turn ends", "2 minutes after the message"} {
		t.Run(end, func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
			r.working(claim.RoleImplementer)
			r.close(4)
			reached := r.clock.Now()
			r.runOnce()
			if got := r.published(claim.RoleImplementer); len(got) != 1 || got[0] != r.workerClose(4) {
				t.Fatalf("the implementer was told %q, want the work close, %q", got, r.workerClose(4))
			}
			stops := r.holdStops(claim.RoleImplementer)
			if len(stops) != 1 || !stops[0].Deadline.Equal(reached.Add(holdGrace)) || !stops[0].TurnAfter.Equal(reached) {
				t.Fatalf("the implementer's stops are %+v, want one cut at %s, 2 minutes after the message reached it", stops, reached.Add(holdGrace))
			}
			r.runOnce()
			if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateWorking || !c.WorkHeld() {
				t.Fatalf("the implementer once its stop ran is %s, held %v; want it at work with the stop held", c.State, c.WorkHeld())
			}
			switch end {
			case "its turn ends":
				endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
			default:
				if fired := r.clock.fire(holdGrace); fired != 1 {
					t.Fatalf("fired %d timers at the 2 minutes, want the stop's one", fired)
				}
			}
			r.wantHeld(claim.RoleImplementer, 1, "after the stop")
			if c := r.machine(claim.RoleImplementer).Claim(); c.Session != "ses-implementer" {
				t.Fatalf("the stopped implementer holds the session %q, want its own kept", c.Session)
			}
			r.drain()
			if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
				t.Fatalf("the stop still waits as %+v once made, want it done", stops)
			}
		})
	}
}

// Spec step 3, H32, check a3d61f8e: a gate that opens again before a stop is made stops nothing
// more. The stop a message would have posted is not posted, and a stop held for a turn is
// dropped, the turn going on; a released worker's stop not yet run takes nothing over. A close
// message that meets the open gate before its publish is not published, so the worker is told
// the opening alone (TestGatesHoldPublishesNoCloseMessageOnceTheGateOpensAgain). A turn that ends
// after the opening committed and before the stop's row runs again makes no stop either
// (TestWorkHoldMakesNoStopWhenTheTurnEndsAfterTheOpening).
func TestWorkHoldMakesNoStopOnceTheGateOpensAgain(t *testing.T) {
	t.Parallel()
	t.Run("before the message reached the worker", func(t *testing.T) {
		r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
		r.working(claim.RoleImplementer)
		r.released(claim.RoleTester)
		r.close(4)
		r.approve(4, 12)
		r.drain()
		if got := r.published(claim.RoleImplementer); len(got) != 1 || got[0] != r.openedTo(claim.RoleImplementer, 4) {
			t.Fatalf("the implementer was told %q, want the opening alone: the close message met the open gate before its publish", got)
		}
		if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
			t.Fatalf("the outbox holds the stops %+v of the implementer, want none posted once the gate opened", stops)
		}
		endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
		if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateIdle || c.WorkHeld() {
			t.Fatalf("the implementer after its turn is %s, held %v; want it idle and not stopped", c.State, c.WorkHeld())
		}
		if c := r.machine(claim.RoleTester).Claim(); !c.Released() {
			t.Fatalf("the released tester is %s by %q, want it still released: its stop was not made", c.State, c.SuspendedBy)
		}
	})
	t.Run("with the stop held for the worker's turn", func(t *testing.T) {
		r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
		r.working(claim.RoleImplementer)
		r.close(4)
		r.runOnce()
		r.runOnce()
		if c := r.machine(claim.RoleImplementer).Claim(); !c.WorkHeld() || c.State != supervise.StateWorking {
			t.Fatalf("the implementer is %s, held %v; want its stop held for its turn", c.State, c.WorkHeld())
		}
		r.approve(4, 12)
		r.drain()
		if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || c.SuspensionHeld {
			t.Fatalf("the implementer reads held %v, a stop held %v once the gate opened; want the stop dropped", c.WorkHeld(), c.SuspensionHeld)
		}
		endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
		r.clock.fire(holdGrace)
		if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateIdle {
			t.Fatalf("the implementer after its turn and the 2 minutes is %s by %q, want it idle", c.State, c.SuspendedBy)
		}
		if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
			t.Fatalf("the stop still waits as %+v, want it finished unmade", stops)
		}
	})
}

// Spec step 3 ("A stop that the daemon has not made when the gate opens again is not made"), row
// H32 and check a3d61f8e ("A gate that opens again before a stop is made stops nothing more"),
// for the order the tester's whole-daemon drive met: the close's stop is held for the worker's
// turn, the opening commits, and the turn ends before the stop row's next attempt reads the
// opening. The stop was not made when the gate opened, so the turn's end makes none: the claim
// ends its turn idle with its process, and nothing stops and relaunches it.
func TestWorkHoldMakesNoStopWhenTheTurnEndsAfterTheOpening(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.working(claim.RoleImplementer)
	launched := r.launches(claim.RoleImplementer)
	r.close(4)
	r.runOnce()
	r.runOnce()
	if c := r.machine(claim.RoleImplementer).Claim(); !c.WorkHeld() || c.State != supervise.StateWorking {
		t.Fatalf("before the opening the implementer is %s, held %v; want its stop held for its turn", c.State, c.WorkHeld())
	}
	r.approve(4, 12)
	endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
	if c := r.machine(claim.RoleImplementer).Claim(); c.State == supervise.StateSuspended {
		t.Fatalf("the implementer's turn ended after the gate opened again, and the turn's end stopped it by %q: "+
			"a stop the daemon had not made when the gate opened was made", c.SuspendedBy)
	}
	r.drain()
	if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateIdle || c.WorkHeld() || c.SuspensionHeld {
		t.Fatalf("after the drain the implementer is %s by %q, held %v, a stop held %v; want it idle and not stopped",
			c.State, c.SuspendedBy, c.WorkHeld(), c.SuspensionHeld)
	}
	if state, by := r.stored(claim.RoleImplementer); state == supervise.StateSuspended {
		t.Fatalf("the implementer is stored suspended by %q, want it never stopped", by)
	}
	if got := r.launches(claim.RoleImplementer); got != launched {
		t.Fatalf("the runtime started the implementer %d times since the close, want none: its process was never to be stopped", got-launched)
	}
}

// openingHeldOpen applies a person's approval of version at Dispatch's seq, as approve does, with
// one more handler after the engine's and admission's. That handler holds the opening's
// transaction open: when this returns, the opening took the tree's work hold row, read the tree's
// claims and deleted the row, and it commits only once the test calls commit. opened answers the
// apply's error once it has returned. The test's cleanup commits a transaction the test left open.
func (r *workHoldRig) openingHeldOpen(version int, seq int64) (commit func(), opened <-chan error) {
	r.t.Helper()
	inside, release := make(chan struct{}), make(chan struct{})
	held := applyFunc(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
		close(inside)
		<-release
		return intake.Result{}, nil
	})
	opened = r.inBackground(func() error {
		result, err := intake.ApplyFact(r.ctx, r.pool, "test", fmt.Sprintf("approved-%d-held-open", version), r.approval(version, seq),
			r.engine, r.admission, held)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("the approval was refused: %+v", result.Refusal)
		}
		return err
	})
	commit = sync.OnceFunc(func() { close(release) })
	r.t.Cleanup(commit)
	select {
	case <-inside:
	case err := <-opened:
		r.t.Fatalf("the approval returned %v before its transaction was held open", err)
	}
	return commit, opened
}

// inBackground runs call on a goroutine of its own and answers its error once it returns. The
// test's cleanup waits for it, so no call outlives the rig's database.
func (r *workHoldRig) inBackground(call func() error) <-chan error {
	done, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		done <- call()
	}()
	r.t.Cleanup(func() { <-finished })
	return done
}

// waitsOrReturns waits until a backend of the rig's database waits for a lock, or done answers
// first. It reports whether done answered, and its error.
func (r *workHoldRig) waitsOrReturns(what string, done <-chan error) (returned bool, err error) {
	r.t.Helper()
	testwait.Eventually(r.t, what+" to wait for a lock or return", func() bool {
		select {
		case err = <-done:
			returned = true
			return true
		default:
			return waitingOnARowLock(r.t, r.pool)
		}
	})
	return returned, err
}

// Spec step 3 ("A stop that the daemon has not made when the gate opens again is not made"), row
// H32, for a turn that ends while the opening's transaction is open. The close's stop is held for
// the implementer's turn. The opening has taken the tree's work hold row, read the claims and
// deleted the row, and it has not committed. The turn ends then: its decision waits for the row
// until the opening commits, and then reads no row, so it makes no stop. The implementer ends its
// turn idle with its process. It is never stopped and never started again.
func TestWorkHoldMakesNoStopWhenTheTurnEndsWhileTheOpeningCommits(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	machine, token := r.working(claim.RoleImplementer), r.token(claim.RoleImplementer)
	launched := r.launches(claim.RoleImplementer)
	r.close(4)
	r.runOnce()
	r.runOnce()
	if c := machine.Claim(); !c.WorkHeld() || c.State != supervise.StateWorking {
		t.Fatalf("before the opening the implementer is %s, held %v; want its stop held for its turn", c.State, c.WorkHeld())
	}

	commit, opened := r.openingHeldOpen(4, 12)
	pending := machine.Claim().Pending
	ended := r.inBackground(func() error {
		if err := machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
			return err
		}
		if pending == nil || pending.ConfirmedAt.IsZero() {
			return nil
		}
		return machine.Handle(r.ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: pending.ID, AgentInvoked: true})
	})
	t.Cleanup(commit)
	returned, err := r.waitsOrReturns("the implementer's turn end", ended)
	if returned {
		t.Errorf("the implementer's turn end returned (%v) while the opening's transaction held the tree's work hold row; want it to wait for the opening's commit", err)
	}
	commit()
	if err := <-opened; err != nil {
		t.Fatalf("apply the approval: %v", err)
	}
	if !returned {
		err = <-ended
	}
	if err != nil {
		t.Fatalf("end the implementer's turn: %v", err)
	}

	r.drain()
	if c := machine.Claim(); c.State != supervise.StateIdle || c.WorkHeld() || c.SuspensionHeld {
		t.Fatalf("after the drain the implementer is %s by %q, held %v, a stop held %v; want it idle and not stopped",
			c.State, c.SuspendedBy, c.WorkHeld(), c.SuspensionHeld)
	}
	if state, by := r.stored(claim.RoleImplementer); state != supervise.StateIdle {
		t.Fatalf("the implementer is stored %s by %q, want it idle", state, by)
	}
	if stops := r.rt.CallsOf("Suspend"); len(stops) != 0 {
		t.Fatalf("the runtime was asked %d stops, want none: the implementer's process was never to be stopped", len(stops))
	}
	if got := r.launches(claim.RoleImplementer); got != launched {
		t.Fatalf("the runtime started the implementer %d times since the close, want none", got-launched)
	}
}

// Spec step 3 ("A stop that the daemon has not made when the gate opens again is not made"), H33,
// for a stop the outbox makes at once. The released tester's stop row posts the stop under `work`,
// and the opening's transaction holds the tree's work hold row: it read the tester released and
// deleted the row, and it has not committed. The stop's decision waits for the row until the
// opening commits, and then reads no row, so it makes no stop. The tester stays released, nothing
// starts it, and the row finishes with one line that names the tester and the version that closed
// the gate.
func TestWorkHoldMakesNoStopOfAReleasedWorkerWhileTheOpeningCommits(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	r.released(claim.RoleTester)
	r.close(4)
	if stops := r.holdStops(claim.RoleTester); len(stops) != 1 {
		t.Fatalf("after the close the tester's stops are %+v, want its one row", stops)
	}

	commit, opened := r.openingHeldOpen(4, 12)
	ran := r.inBackground(func() error { return r.runner.RunOnce(r.ctx) })
	t.Cleanup(commit)
	returned, err := r.waitsOrReturns("the tester's stop row", ran)
	if returned {
		t.Errorf("the tester's stop row returned (%v) while the opening's transaction held the tree's work hold row; want its stop to wait for the opening's commit", err)
	}
	commit()
	if err := <-opened; err != nil {
		t.Fatalf("apply the approval: %v", err)
	}
	if !returned {
		err = <-ran
	}
	if err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}

	if c := r.machine(claim.RoleTester).Claim(); !c.Released() {
		t.Fatalf("the tester is %s by %q, want it still released: the hold's stop was not made", c.State, c.SuspendedBy)
	}
	if state, by := r.stored(claim.RoleTester); state != supervise.StateSuspended || by != supervise.SuspendedByReleased {
		t.Fatalf("the tester is stored %s by %q, want it still released", state, by)
	}
	if stops := r.holdStops(claim.RoleTester); len(stops) != 0 {
		t.Fatalf("the tester's stops are %+v, want the row finished", stops)
	}
	unmade := loggedMessages(t, logs.String(), "outbox: the design gate opened again before the work hold's stop was made; the stop is not made")
	if len(unmade) != 1 || unmade[0]["role"] != string(claim.RoleTester) || unmade[0]["version"] != float64(4) {
		t.Fatalf("the stop row logged %v, want one line naming the tester and version 4", unmade)
	}
	r.drain()
	if got := r.startsSince(claim.RoleTester, 0); got != 0 {
		t.Fatalf("the outbox holds %d starts of the tester, want none", got)
	}
	if got := r.launches(claim.RoleTester); got != 0 {
		t.Fatalf("the runtime started the tester %d times, want none", got)
	}
	if c := r.machine(claim.RoleTester).Claim(); !c.Released() {
		t.Fatalf("after the drain the tester is %s by %q, want it still released", c.State, c.SuspendedBy)
	}
}

// heldStopWrite is the rig's store with the work hold's stop of one claim held at its write: the
// decision that makes the stop has read the tree's work hold row, closes writing there and waits
// until proceed closes. Every other call goes straight to the store.
type heldStopWrite struct {
	supervise.Store
	token            claim.Token
	writing, proceed chan struct{}
}

func (s heldStopWrite) PutClaim(ctx context.Context, c supervise.Claim) error {
	if c.Token == s.token && c.State == supervise.StateSuspended && c.SuspendedBy == supervise.SuspendedByHold {
		select {
		case <-s.writing:
		default:
			close(s.writing)
		}
		<-s.proceed
	}
	return s.Store.PutClaim(ctx, c)
}

// heldReadAfterStop is the rig's store with the read of the tree's work hold row after the work
// hold's stop of one claim held: once the store has taken that stop's write, the next lock on a
// tree's work hold row closes reading and waits until proceed closes. That lock is the read after
// the stop (supervise's holdReadAfterStop). Every other call goes straight to the store.
type heldReadAfterStop struct {
	supervise.Store
	token            claim.Token
	written          *atomic.Bool
	reading, proceed chan struct{}
}

func (s heldReadAfterStop) PutClaim(ctx context.Context, c supervise.Claim) error {
	err := s.Store.PutClaim(ctx, c)
	if err == nil && c.Token == s.token && c.State == supervise.StateSuspended && c.SuspendedBy == supervise.SuspendedByHold {
		s.written.Store(true)
	}
	return err
}

func (s heldReadAfterStop) WorkHoldStands(ctx context.Context, tree, issue string) (supervise.WorkHoldReading, error) {
	if s.written.CompareAndSwap(true, false) {
		close(s.reading)
		<-s.proceed
	}
	return s.Store.WorkHoldStands(ctx, tree, issue)
}

// Spec step 7, H33, the other order: the released tester's stop is made and committed before the
// opening reads the claims. The stop's decision read the tree's work hold row in a transaction of
// its own (supervise's readHoldForStop), and the read of the row after the stop waits here. So the
// opening waits for no lock: it reads the tester stopped by the hold, queues its start and
// commits. The read after the stop then finds the row gone and the daemon is told, but the
// opening's start covers the tester, so the tester is started once, with the opening's own task.
func TestWorkHoldOpeningStartsAStopCommittedBeforeIt(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	read := heldReadAfterStop{Store: r.trees, token: r.token(claim.RoleTester), written: &atomic.Bool{},
		reading: make(chan struct{}), proceed: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(read.proceed) })
	r.sup.deps.Store = read
	r.released(claim.RoleTester)
	r.close(4)

	ran := r.inBackground(func() error { return r.runner.RunOnce(r.ctx) })
	t.Cleanup(letGo)
	select {
	case <-read.reading:
	case err := <-ran:
		t.Fatalf("the tester's stop row returned %v before it read the row after its stop", err)
	}
	if state, by := r.stored(claim.RoleTester); state != supervise.StateSuspended || by != supervise.SuspendedByHold {
		t.Fatalf("before the opening the tester is stored %s by %q, want its stop committed", state, by)
	}
	opened := r.inBackground(func() error {
		result, err := intake.ApplyFact(r.ctx, r.pool, "test", "approved-4-after-the-stop", r.approval(4, 12), r.engine, r.admission)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("the approval was refused: %+v", result.Refusal)
		}
		return err
	})
	t.Cleanup(letGo)
	returned, err := r.waitsOrReturns("the opening", opened)
	if !returned {
		t.Fatal("the opening waits for a lock while the tester's stop row runs, want it to commit at once: the stop's decision let the tree's work hold row go once it read it")
	}
	if err != nil {
		t.Fatalf("apply the approval: %v", err)
	}
	if got := r.startsSince(claim.RoleTester, 0); got != 1 {
		t.Fatalf("the opening queued %d starts of the tester, want one: it reads the tester stopped by the hold", got)
	}

	letGo()
	if err := <-ran; err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
	r.drain()
	r.wantStarted(claim.RoleTester, 0, r.opening(4, 4)+"\n\n"+"The issue's other roles may ask you questions.")
	if stops := r.holdStops(claim.RoleTester); len(stops) != 0 {
		t.Fatalf("after the drain the tester's stops are %+v, want the row finished", stops)
	}
}

// Spec step 7, H33, for the one order the decision's read leaves: the released tester's stop is
// decided before the opening commits and written after it. The stop's decision reads the tree's
// work hold row standing in a transaction of its own (supervise's readHoldForStop), and the stop's
// write waits here. The opening waits for no lock: it reads the tester released, queues no start
// of it, deletes the row and commits. The stop is then made. The read of the row after the stop's
// write finds the row gone (supervise's holdReadAfterStop), so the daemon starts the tester at
// once, once, with the opening's task.
func TestWorkHoldStartsAStopDecidedBeforeTheOpeningCommitsWithTheOpeningsTask(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	write := heldStopWrite{Store: r.trees, token: r.token(claim.RoleTester), writing: make(chan struct{}), proceed: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(write.proceed) })
	r.sup.deps.Store = write
	r.released(claim.RoleTester)
	r.close(4)

	ran := r.inBackground(func() error { return r.runner.RunOnce(r.ctx) })
	t.Cleanup(letGo)
	select {
	case <-write.writing:
	case err := <-ran:
		t.Fatalf("the tester's stop row returned %v before it wrote the stop", err)
	}
	opened := r.inBackground(func() error {
		result, err := intake.ApplyFact(r.ctx, r.pool, "test", "approved-4-before-the-stop-is-written", r.approval(4, 12), r.engine, r.admission)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("the approval was refused: %+v", result.Refusal)
		}
		return err
	})
	t.Cleanup(letGo)
	returned, err := r.waitsOrReturns("the opening", opened)
	if !returned {
		t.Fatal("the opening waits for a lock while the stop's decision writes the stop, want it to commit at once: the decision let the tree's work hold row go once it read it")
	}
	if err != nil {
		t.Fatalf("apply the approval: %v", err)
	}
	if got := r.startsSince(claim.RoleTester, 0); got != 0 {
		t.Fatalf("the opening queued %d starts of the tester, want none: it read the tester released", got)
	}

	letGo()
	if err := <-ran; err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
	if got := r.startsSince(claim.RoleTester, 0); got != 1 {
		t.Fatalf("after the stop the outbox holds %d starts of the tester, want one: the read of the row after the stop finds the hold ended", got)
	}
	r.drain()
	r.wantStarted(claim.RoleTester, 0, r.opening(4, 4)+"\n\n"+"The issue's other roles may ask you questions.")
	if stops := r.holdStops(claim.RoleTester); len(stops) != 0 {
		t.Fatalf("after the drain the tester's stops are %+v, want the row finished", stops)
	}
}

// A decision of another source that calls the runtime while the opening runs holds no lock on the
// tree's work hold row. The close's stop is held for the turn its message starts in the ready
// implementer, so each decision of the implementer reads the tree's work hold row (supervise's
// readHoldForStop). The daemon's own suspension of the implementer, as a linger or a move out of
// the workflow asks it, stops the implementer's process, and the runtime holds that stop. The
// opening commits meanwhile and waits for no lock: the decision's read ended with its own
// transaction. The opening takes the row for update under the lock every fact takes, so a decision
// that held the row across the runtime's stop would hold every fact of the daemon until the stop
// returned.
func TestWorkHoldOpeningWaitsForNoRuntimeCallOfAnotherDecision(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	token := r.token(claim.RoleImplementer)
	slow := slowProcessStop{Runtime: r.rt, token: token, stopping: make(chan struct{}), proceed: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(slow.proceed) })
	t.Cleanup(letGo)
	r.sup.deps.Runtime = slow
	machine := r.live(claim.RoleImplementer)
	r.close(4)
	r.runOnce()
	r.runOnce()
	if c := machine.Claim(); !c.WorkHeld() || c.State == supervise.StateSuspended {
		t.Fatalf("before the opening the implementer is %s, held %v; want its hold stop held for the turn its message starts", c.State, c.WorkHeld())
	}

	stopped := r.inBackground(func() error {
		return machine.Handle(r.ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: "LEGION-208 lingers"})
	})
	select {
	case <-slow.stopping:
	case err := <-stopped:
		t.Fatalf("the daemon's suspension of the implementer returned %v before the runtime stopped its process", err)
	}
	opened := r.inBackground(func() error {
		result, err := intake.ApplyFact(r.ctx, r.pool, "test", "approved-4-while-another-stop-runs", r.approval(4, 12), r.engine, r.admission)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("the approval was refused: %+v", result.Refusal)
		}
		return err
	})
	t.Cleanup(letGo)
	returned, err := r.waitsOrReturns("the opening", opened)
	if !returned {
		t.Fatal("the opening waits for a lock while the daemon's suspension of the implementer waits on the runtime's stop, want it to commit at once")
	}
	if err != nil {
		t.Fatalf("apply the approval: %v", err)
	}

	letGo()
	if err := <-stopped; err != nil {
		t.Fatalf("suspend the implementer: %v", err)
	}
	if state, by := r.stored(claim.RoleImplementer); state != supervise.StateSuspended || by != supervise.SuspendedByDaemon {
		t.Fatalf("the implementer is stored %s by %q, want it suspended by the daemon", state, by)
	}
}

// refusedHoldRead is the rig's store with every read of a tree's work hold row refused while
// refuse is set: the decision that asks for it goes on without its read (supervise's
// readHoldForStop), so a stop held over its claim is made on no read of the row. Every other call
// goes straight to the store.
type refusedHoldRead struct {
	supervise.Store
	refuse *atomic.Bool
}

func (s refusedHoldRead) WorkHoldStands(ctx context.Context, tree, issue string) (supervise.WorkHoldReading, error) {
	if s.refuse.Load() {
		return supervise.WorkHoldEnded, errors.New("the database did not answer")
	}
	return s.Store.WorkHoldStands(ctx, tree, issue)
}

// Spec step 7, the backstop of a stop made with no read of the tree's work hold row (the stop
// asked again, supervise's readHoldForStop). The close's stop is held for the implementer's turn,
// and the opening commits while the turn runs, so it reads the implementer working and starts
// nothing of it. The turn's end is refused its read of the row, so it makes the held stop on no
// read, after the opening. The read of the row after that stop is refused too (supervise's
// holdReadAfterStop), so the turn's end answers that read's error and the daemon is not told. The
// stop's row then posts the stop again. Its decision reads no row and finds the implementer
// stopped by the hold, so the daemon applies the fact of the hold's end (intake.WorkHoldOpened).
// The row logs that the stop was made after the gate opened again, naming the implementer and the
// version that closed the gate. The fact starts the implementer once, with the opening's task:
// the close message's sentences naming version 4, that the hold stopped the turn, today's open
// message naming the person's approval of version 4, and the check of the turn.
func TestWorkHoldStartsAStopMadeWithoutTheLockAfterTheOpening(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	refuse := &atomic.Bool{}
	r.sup.deps.Store = refusedHoldRead{Store: r.trees, refuse: refuse}
	machine, token := r.working(claim.RoleImplementer), r.token(claim.RoleImplementer)
	launched := r.launches(claim.RoleImplementer)
	r.close(4)
	r.runOnce()
	r.runOnce()
	if c := machine.Claim(); !c.WorkHeld() || c.State != supervise.StateWorking {
		t.Fatalf("before the opening the implementer is %s, held %v; want its stop held for its turn", c.State, c.WorkHeld())
	}

	beforeTheOpening := r.newestRow()
	r.approve(4, 12)
	// The opening's message reaches the working implementer. The stop's row waits on its backoff.
	r.runOnce()
	if got := r.startsSince(claim.RoleImplementer, beforeTheOpening); got != 0 {
		t.Fatalf("the opening queued %d starts of the implementer, want none: it read the implementer working", got)
	}
	refuse.Store(true)
	pending := machine.Claim().Pending
	if err := machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err == nil || !strings.Contains(err.Error(), "the database did not answer") {
		t.Fatalf("the implementer's turn end answered %v, want the refused read of the row after its stop", err)
	}
	refuse.Store(false)
	if pending != nil && !pending.ConfirmedAt.IsZero() {
		// The prompt's result behind the turn's end, as endTurn sends it.
		if err := machine.Handle(r.ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: pending.ID, AgentInvoked: true}); err != nil {
			t.Fatalf("report the end of the prompt the implementer ran: %v", err)
		}
	}
	r.wantHeld(claim.RoleImplementer, launched, "after its turn's end made the stop under no lock")

	r.clock.advance(65 * time.Second)
	r.runOnce()
	made := loggedMessages(t, logs.String(), "outbox: the work hold's stop was made after the design gate opened again")
	if len(made) != 1 || made[0]["role"] != string(claim.RoleImplementer) || made[0]["version"] != float64(4) {
		t.Fatalf("the stop's row logged %v, want one line naming the implementer and version 4", made)
	}
	r.drain()
	r.wantStarted(claim.RoleImplementer, launched, r.opening(4, 4)+"\n\n"+r.resumeTask())
	if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
		t.Fatalf("after the drain the implementer's stops are %+v, want the row finished", stops)
	}
}

// slowProcessStop is the rig's runtime with the process stop of one claim held: the stop closes
// stopping and waits until proceed closes, as the Sandbox runtime's stop waits on the pod's
// launcher for up to the boot timeout and the stop grace. Every other call goes straight to the
// fake.
type slowProcessStop struct {
	*fake.Runtime
	token             claim.Token
	stopping, proceed chan struct{}
}

func (s slowProcessStop) Suspend(ctx context.Context, loc runtime.Locator) error {
	if loc.Claim == s.token {
		select {
		case <-s.stopping:
		default:
			close(s.stopping)
		}
		<-s.proceed
	}
	return s.Runtime.Suspend(ctx, loc)
}

// R2 ("approving the version or undoing the change releases the work") and spec step 7 (the
// opening "starts each claim that the hold stopped"), for the hold's stop made now whose lock on
// the tree's work hold row the database ends while the decision runs. The implementer reads the
// close message and ends the turn it started, so the stop's row asks for the stop at once. The
// process stop takes longer than the store's idle bound (store.idleBound, 30 s), so Postgres ends
// the lock's idle transaction, and the person's approval commits the opening while the process is
// still being stopped: the opening reads the implementer live and starts nothing of it. The stop
// is then written. A claim the hold stopped while no hold stands must still be started; it must
// not wait, stopped by a hold that has ended, for the next boot of the daemon.
func TestWorkHoldStartsAStopMadeNowWhoseLockTheDatabaseEnded(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	token := r.token(claim.RoleImplementer)
	slow := slowProcessStop{Runtime: r.rt, token: token, stopping: make(chan struct{}), proceed: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(slow.proceed) })
	t.Cleanup(letGo)
	r.sup.deps.Runtime = slow
	machine := r.live(claim.RoleImplementer)
	launched := r.launches(claim.RoleImplementer)
	r.close(4)
	r.runOnce()
	if got := r.published(claim.RoleImplementer); len(got) != 1 || got[0] != r.workerClose(4) {
		t.Fatalf("the implementer was told %q, want the work close", got)
	}
	// The turn the close message starts, ended as the message asks, before the stop's row runs.
	r.clock.advance(time.Second)
	r.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	endTurn(r.ctx, t, machine, token)

	ran := r.inBackground(func() error { return r.runner.RunOnce(r.ctx) })
	select {
	case <-slow.stopping:
	case err := <-ran:
		t.Fatalf("the implementer's stop row returned %v before it stopped the process", err)
	}
	opened := r.inBackground(func() error {
		result, err := intake.ApplyFact(r.ctx, r.pool, "test", "approved-4-during-the-stop", r.approval(4, 12), r.engine, r.admission)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("the approval was refused: %+v", result.Refusal)
		}
		return err
	})
	select {
	case err := <-opened:
		if err != nil {
			t.Fatalf("apply the approval: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the opening still waits 60 s into the process stop: the database did not end the stop decision's lock on the tree's work hold row")
	}
	letGo()
	if err := <-ran; err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
	r.drain()
	r.clock.advance(65 * time.Second)
	r.drain()

	var holds int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from work_holds where tree = $1`, r.tree.key).Scan(&holds); err != nil {
		t.Fatalf("read the work holds: %v", err)
	}
	if holds != 0 {
		t.Fatalf("the tree keeps %d work hold rows after the opening, want none", holds)
	}
	if state, by := r.stored(claim.RoleImplementer); state == supervise.StateSuspended && by == supervise.SuspendedByHold {
		t.Fatalf("after the opening and the drain the implementer is stored suspended by %q with no work hold standing, "+
			"%d stop rows and %d starts queued, and the runtime started it %d times since the stop: nothing starts it before the next boot",
			by, len(r.holdStops(claim.RoleImplementer)), r.startsSince(claim.RoleImplementer, 0), r.launches(claim.RoleImplementer)-launched)
	}
}

// R2 and spec step 7, for the hold's stop made now while the opening commits. The decision of the
// stop read the tree's work hold row and let the lock go before the runtime stops the process
// (supervise's readHoldForStop). The rig's runtime holds the implementer's process stop, far
// short of the store's idle bound, and the person's approval commits the opening meanwhile
// without waiting for the row: the opening reads the implementer live and queues no start of it.
// Once the stop is written, the implementer's machine reads the row again, finds it gone, and the
// daemon applies the fact of the hold's end at once (workflowRuntime.workHoldEndedUnderStop), so a
// start of the implementer is queued before the stop's row has finished. The daemon's line names
// the issue, the role and version 4, and the drain starts the implementer once, with the
// opening's task, which names version 4 and carries today's open message.
func TestWorkHoldStartsAStopMadeWhileTheOpeningCommits(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	token := r.token(claim.RoleImplementer)
	slow := slowProcessStop{Runtime: r.rt, token: token, stopping: make(chan struct{}), proceed: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(slow.proceed) })
	t.Cleanup(letGo)
	r.sup.deps.Runtime = slow
	machine := r.live(claim.RoleImplementer)
	launched := r.launches(claim.RoleImplementer)
	r.close(4)
	r.runOnce()
	// The turn the close message starts, ended as the message asks, before the stop's row runs.
	r.clock.advance(time.Second)
	r.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	endTurn(r.ctx, t, machine, token)

	beforeTheOpening := r.newestRow()
	ran := r.inBackground(func() error { return r.runner.RunOnce(r.ctx) })
	select {
	case <-slow.stopping:
	case err := <-ran:
		t.Fatalf("the implementer's stop row returned %v before it stopped the process", err)
	}
	opened := r.inBackground(func() error {
		result, err := intake.ApplyFact(r.ctx, r.pool, "test", "approved-4-while-the-process-stops", r.approval(4, 12), r.engine, r.admission)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("the approval was refused: %+v", result.Refusal)
		}
		return err
	})
	// The process stop is let go before the cleanup waits for either call, so a failure below
	// leaves no call waiting on the other.
	t.Cleanup(letGo)
	select {
	case err := <-opened:
		if err != nil {
			t.Fatalf("apply the approval: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the opening still waits 20 s into the process stop: the stop's decision holds its lock on the tree's work hold row across the stop")
	}
	if got := r.startsSince(claim.RoleImplementer, beforeTheOpening); got != 0 {
		t.Fatalf("the opening queued %d starts of the implementer, want none: it read the implementer live", got)
	}

	letGo()
	if err := <-ran; err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
	if got := r.startsSince(claim.RoleImplementer, beforeTheOpening); got != 1 {
		t.Fatalf("after the stop the outbox holds %d starts of the implementer, want one: the read of the row after the stop finds the hold ended", got)
	}
	ended := loggedMessages(t, logs.String(), "the work hold ended under a claim it stopped; the hold's opening starts the claim")
	if len(ended) != 1 || ended[0]["issue"] != r.tree.key || ended[0]["role"] != string(claim.RoleImplementer) || ended[0]["version"] != float64(4) {
		t.Fatalf("the daemon logged %v, want one line naming %s, the implementer and version 4", ended, r.tree.key)
	}
	r.drain()
	r.wantStarted(claim.RoleImplementer, launched, r.opening(4, 4)+"\n\n"+r.resumeTask())
	if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
		t.Fatalf("after the drain the implementer's stops are %+v, want the row finished", stops)
	}
}

// Spec step 7 ("The task says that the work hold stopped its turn, and names the version that
// closed the gate. It carries today's open message.") and check a3d61f8e ("starts each held claim
// ... with the resume task", the task the daemon composes for the opening, which starts with the
// close message's sentences), for the stop made while the opening commits: the opening reads the
// implementer live, the stop is written after it, and the daemon starts the implementer once the
// read after the stop finds the hold ended. That start is the opening's start of a claim the hold
// stopped, after a person's approval of version 4, and its task must say so: the close message's
// sentences naming version 4, that the hold stopped the turn, today's open message naming the
// person's approval of version 4, and the check of the turn. It must not tell the worker that the
// deployment no longer holds the tree's work: the deployment still holds it under `work`.
func TestWorkHoldStartsAStopMadeWhileTheOpeningCommitsWithTheOpeningsTask(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	token := r.token(claim.RoleImplementer)
	slow := slowProcessStop{Runtime: r.rt, token: token, stopping: make(chan struct{}), proceed: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(slow.proceed) })
	t.Cleanup(letGo)
	r.sup.deps.Runtime = slow
	machine := r.live(claim.RoleImplementer)
	launched := r.launches(claim.RoleImplementer)
	r.close(4)
	r.runOnce()
	r.clock.advance(time.Second)
	r.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	endTurn(r.ctx, t, machine, token)

	ran := r.inBackground(func() error { return r.runner.RunOnce(r.ctx) })
	select {
	case <-slow.stopping:
	case err := <-ran:
		t.Fatalf("the implementer's stop row returned %v before it stopped the process", err)
	}
	opened := r.inBackground(func() error {
		result, err := intake.ApplyFact(r.ctx, r.pool, "test", "approved-4-while-the-process-stops-task", r.approval(4, 12), r.engine, r.admission)
		if err == nil && result.Refusal != nil {
			err = fmt.Errorf("the approval was refused: %+v", result.Refusal)
		}
		return err
	})
	t.Cleanup(letGo)
	select {
	case err := <-opened:
		if err != nil {
			t.Fatalf("apply the approval: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the opening still waits 20 s into the process stop")
	}
	letGo()
	if err := <-ran; err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
	r.drain()
	r.wantStarted(claim.RoleImplementer, launched, r.opening(4, 4)+"\n\n"+r.resumeTask())
}

// Spec step 4, H22 to H24, check a3d61f8e: with the tester stopped by the hold and the implementer
// in the turn its stop is held for, a task, a notice, a wake, a CI settlement, admission's slot
// repair, and a daemon restart during the drain and after it leave every claim the hold stopped
// stopped. A restart during the drain posts the stop again with the deadline it stored.
func TestWorkHoldLeavesEveryHeldClaimStopped(t *testing.T) {
	t.Parallel()
	held := func(t *testing.T) *workHoldRig {
		t.Helper()
		r := newWorkHoldRig(t, legionTree(phase.Testing, config.HoldWork))
		r.working(claim.RoleImplementer)
		r.released(claim.RoleTester)
		r.close(4)
		r.runOnce()
		r.runOnce()
		r.wantHeld(claim.RoleTester, 0, "after the close")
		if c := r.machine(claim.RoleImplementer).Claim(); !c.WorkHeld() || c.State != supervise.StateWorking {
			t.Fatalf("the implementer is %s, held %v; want its stop held for its turn", c.State, c.WorkHeld())
		}
		return r
	}
	for _, tc := range []struct {
		name string
		act  func(r *workHoldRig)
	}{
		{name: "a task", act: func(r *workHoldRig) {
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
				Task: "Test the empty list.", NeedsSlot: true})
		}},
		{name: "a notice", act: func(r *workHoldRig) {
			r.enqueue(record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing})
		}},
		{name: "a wake", act: func(r *workHoldRig) {
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleTester, Generation: 1,
				WakeKind: pods.WakeDelivery})
		}},
		{name: "a CI settlement", act: func(r *workHoldRig) {
			r.apply("settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head1", Generation: 1,
				Snapshot: "head1-snapshot", CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}}, Failing: []string{"build"}})
		}},
		{name: "admission's slot repair", act: func(r *workHoldRig) { r.apply("tick", intake.ControllerTick{}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := held(t)
			tc.act(r)
			r.drain()
			r.wantHeld(claim.RoleTester, 0, "after "+tc.name)
			if c := r.machine(claim.RoleImplementer).Claim(); !c.WorkHeld() {
				t.Fatalf("after %s the implementer is %s by %q, held %v; want its stop still held", tc.name, c.State, c.SuspendedBy, c.WorkHeld())
			}
		})
	}
	t.Run("a daemon restart during the drain", func(t *testing.T) {
		r := held(t)
		deadline := r.holdStops(claim.RoleImplementer)[0].Deadline
		r.clock.advance(30 * time.Second)
		r.restart()
		// One pass posts the stops again after the restart, before the clock moves on.
		r.runOnce()
		left := deadline.Sub(r.clock.Now())
		if live, _ := r.clock.armed(left); live != 1 {
			t.Fatalf("after the restart %d timers are armed for the %s left of the stored deadline, want the stop's one", live, left)
		}
		if fired := r.clock.fire(left); fired != 1 {
			t.Fatalf("fired %d timers at the stored deadline, want the stop's one", fired)
		}
		r.drain()
		r.wantHeld(claim.RoleTester, 0, "after the restart")
		r.wantHeld(claim.RoleImplementer, 0, "after the restart and the stored deadline")
	})
	t.Run("a daemon restart after it", func(t *testing.T) {
		r := held(t)
		endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
		r.drain()
		r.restart()
		r.drain()
		r.wantHeld(claim.RoleTester, 0, "after the restart")
		r.wantHeld(claim.RoleImplementer, 0, "after the restart")
	})
}

// restart is a daemon restart: a new supervisor restores every claim of the project from the store
// on a clock of its own at the same moment, the outbox runs on it, and the boot's fact is applied.
func (r *workHoldRig) restart() {
	r.t.Helper()
	r.restartBeforeTheBoot()
	r.apply("boot", intake.DaemonBooted{})
}

// restartBeforeTheBoot is restart without the boot's fact. The daemon applies that fact beside the
// outbox (serve, workflowRuntime.runBooted), so an outbox row can run before it.
func (r *workHoldRig) restartBeforeTheBoot() {
	r.t.Helper()
	claims, err := r.trees.Claims(r.ctx)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	r.sup.stop()
	r.supervise(&heldClock{at: r.clock.Now()})
	if _, err := r.sup.restore(r.ctx, ofProject(claims, r.tokenProject)); err != nil {
		r.t.Fatalf("restore the claims: %v", err)
	}
	r.runner.supervisor = r.sup
}

// A restart into `start` while the close's stop of a released tester is still queued. The daemon
// applies the boot's fact beside the outbox, so the stop's row runs before the boot ends the tree's
// hold, and the tree's work hold row still stands. Under `start` the hold holds no running work,
// so the row makes no stop (holdStop) and finishes with one line that names the tester and the
// version. The boot then ends the hold and finds no claim that the hold stopped. The tester stays
// released, and no start tells it that the deployment no longer holds the tree's work.
func TestWorkHoldMakesNoStopAfterARestartIntoStartBeforeTheBoot(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	r.released(claim.RoleTester)
	r.close(4)
	if stops := r.holdStops(claim.RoleTester); len(stops) != 1 {
		t.Fatalf("after the close the tester's stops are %+v, want its one row", stops)
	}

	r.restartBeforeTheBoot()
	r.deploy(config.HoldStart)
	r.runOnce()

	if c := r.machine(claim.RoleTester).Claim(); !c.Released() {
		t.Errorf("before the boot the tester is %s by %q, want it still released: `start` holds no running work", c.State, c.SuspendedBy)
	}
	if stops := r.holdStops(claim.RoleTester); len(stops) != 0 {
		t.Errorf("the tester's stops are %+v, want the row finished", stops)
	}
	unmade := loggedMessages(t, logs.String(), "outbox: the deployment's hold is no longer `work`, which holds no running work; the work hold's stop is not made")
	if len(unmade) != 1 || unmade[0]["role"] != string(claim.RoleTester) || unmade[0]["version"] != float64(4) {
		t.Errorf("the stop row logged %v, want one line naming the tester and version 4", unmade)
	}

	r.apply("boot", intake.DaemonBooted{})
	for _, start := range startRequestsOf(t, r.pool, r.tree.key, "start") {
		if start.Role == claim.RoleTester {
			t.Errorf("the boot queued a start of the tester with the task %q, want none: the hold never stopped it", start.Task)
		}
	}
	r.drain()
	if got := r.launches(claim.RoleTester); got != 0 {
		t.Errorf("the runtime started the tester %d times, want none", got)
	}
	if c := r.machine(claim.RoleTester).Claim(); !c.Released() {
		t.Errorf("after the boot the tester is %s by %q, want it still released", c.State, c.SuspendedBy)
	}
	if state, by := r.stored(claim.RoleTester); state != supervise.StateSuspended || by != supervise.SuspendedByReleased {
		t.Errorf("the tester is stored %s by %q, want it still released", state, by)
	}
}

// Spec step 7, H10, H11, H17, check a3d61f8e: the opening — a person's approval, or
// Dispatch's carried approval after an exact undo (F3) — starts each claim the hold stopped, and
// no other, with one task: the phase's holder its phase's resume task behind the opening's
// sentences, a claim that holds no phase that the issue's other roles may ask it questions. The
// live architect and the operator's suspended reviewer are started by nothing.
func TestWorkHoldOpeningStartsEachHeldClaimAndNoOther(t *testing.T) {
	t.Parallel()
	for _, opening := range []string{"a person's approval", "Dispatch's carried approval after an exact undo"} {
		t.Run(opening, func(t *testing.T) {
			r := newWorkHoldRig(t, carriedTree())
			r.live(claim.RoleArchitect)
			r.working(claim.RoleImplementer)
			r.released(claim.RoleTester)
			r.operatorSuspended(claim.RoleReviewer)
			r.close(45)
			r.close(46)
			r.drain()
			endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
			r.drain()
			r.wantHeld(claim.RoleImplementer, 1, "after the close")
			r.wantHeld(claim.RoleTester, 0, "after the close")
			architect, reviewer := r.launches(claim.RoleArchitect), r.launches(claim.RoleReviewer)

			if opening == "a person's approval" {
				r.approve(46, 1457)
			} else {
				r.apply("carried", r.carriedApproval())
			}
			r.drain()
			sentences := r.opening(45, 46)
			r.wantStarted(claim.RoleImplementer, 1, sentences+"\n\n"+r.resumeTask())
			r.wantStarted(claim.RoleTester, 0, sentences+"\n\n"+"The issue's other roles may ask you questions.")
			if got := r.launches(claim.RoleArchitect); got != architect {
				t.Fatalf("the opening started the live architect %d times, want none", got-architect)
			}
			if got := r.launches(claim.RoleReviewer); got != reviewer {
				t.Fatalf("the opening started the operator's suspended reviewer %d times, want none", got-reviewer)
			}
			if c := r.machine(claim.RoleReviewer).Claim(); c.SuspendedBy != supervise.SuspendedByOperator {
				t.Fatalf("the reviewer is suspended by %q, want it still the operator's", c.SuspendedBy)
			}
		})
	}
}

// The architect works the phase admitted, and the hold never holds an architect (phase.RoleFor,
// which answers the architect there): a root standing at admitted while its architect writes the
// design keeps its architect at work through the hold and is started by nothing at the opening,
// and a worker of it the hold stopped — here an implementer whose pod was released before the
// close — holds no phase of the issue, so the opening gives it the one task of a claim that holds
// none (workflow's openHeldClaims) rather than the phase's work.
func TestWorkHoldOpensAWorkerOfAnIssueAtAdmittedWithNoPhase(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Admitted, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.close(4)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 0, "after the close")
	if c := r.machine(claim.RoleArchitect).Claim(); c.State != supervise.StateReady || c.WorkHeld() {
		t.Fatalf("the architect of the root at admitted is %s, held %v; want it at work and not held", c.State, c.WorkHeld())
	}
	architect := r.launches(claim.RoleArchitect)

	r.approve(4, 12)
	r.drain()
	r.wantStarted(claim.RoleImplementer, 0, r.opening(4, 4)+"\n\n"+"The issue's other roles may ask you questions.")
	if got := r.launches(claim.RoleArchitect); got != architect {
		t.Fatalf("the opening started the root's architect %d times, want none: the hold never held it", got-architect)
	}
}

// closeWhileProvisioning has the rig's next workspace provision commit the close at version before
// it provisions: the close of a start that read the gate open (the outbox's startWaitsForTheHold)
// and has not created its claim yet. It answers whether the close was made.
func (r *workHoldRig) closeWhileProvisioning(version int) func() bool {
	provision := r.runner.provision
	closed := false
	r.runner.provision = func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
		if !closed {
			closed = true
			r.close(version)
		}
		return provision(ctx, request)
	}
	return func() bool { return closed }
}

// Spec step 1 ("no phase starts"), for a start that read the gate open before the close and
// launches its claim after it. The outbox reads the gate once before a start acts, and then
// provisions, creates and launches the claim with no second read. Here the close commits while the
// implementer's first start provisions its workspace, between that read and the claim's creation,
// so the close reads no claim of the implementer, live or released. It writes the hold's stop of
// the role all the same, since a start of it is under way, and the stop runs once the start's
// lease ends: it stops the launching implementer at its ready, before the implementer takes any
// task. The opening starts it once, with the start's task behind the opening's sentences.
func TestWorkHoldStopsAStartPastTheFenceAtItsReady(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer,
			Claim: r.token(claim.RoleImplementer), Entry: 1, EntryTask: keptTask})
	})
	r.conn(claim.RoleImplementer)
	closed := r.closeWhileProvisioning(4)
	r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Task: keptTask, Entry: 1})
	r.runOnce()
	if !closed() {
		t.Fatal("the implementer's start provisioned no workspace, so the close was never made")
	}
	if got := r.launches(claim.RoleImplementer); got != 1 {
		t.Fatalf("the start launched the implementer %d times, want once: it read the gate open before the close", got)
	}
	if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 || stops[0].HoldVersion != 4 {
		t.Fatalf("the close left the stops %+v of the implementer, want one naming version 4: a start of it was under way", stops)
	}
	r.runOnce()
	if c := r.machine(claim.RoleImplementer).Claim(); c.State == supervise.StateSuspended || !c.WorkHeld() {
		t.Fatalf("once its stop ran the implementer is %s by %q, held %v; want its launch going on with the stop held for its ready",
			c.State, c.SuspendedBy, c.WorkHeld())
	}
	readyClaimAs(t, r.sup, r.token(claim.RoleImplementer), claim.RoleImplementer, "ses-implementer")
	r.wantHeld(claim.RoleImplementer, 1, "at its ready")
	if prompts := r.conn(claim.RoleImplementer).Prompts(); len(prompts) != 0 {
		t.Fatalf("the implementer was prompted %+v with the gate closed, want nothing: the hold stops it before any task", prompts)
	}
	r.drain()
	r.wantHeld(claim.RoleImplementer, 1, "after the drain")
	if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
		t.Fatalf("the stop still waits as %+v once made, want it done", stops)
	}

	r.approve(4, 12)
	r.drain()
	r.wantStarted(claim.RoleImplementer, 1, r.opening(4, 4)+"\n\n"+keptTask)
}

// Spec step 3 ("stops each of its phase workers within 2 minutes"), for a claim the close reads
// neither live nor reached by a message, which a start that read the gate open launches after the
// close: a start that creates the claim, and a wake of a released worker that is not a merger. The
// close writes the stop of either with the deadline 2 minutes after the close and no turn, as
// every other stop of the hold stores its deadline in its row. The hold at the ready lives in
// memory alone: a daemon restart after the stop's first attempt forgets it, and a first attempt
// whose read of the tree's work hold row the store refuses holds nothing. Either way the ready
// comes first, the implementer is sent its task and starts its turn, and the stop's next attempt
// meets a working claim. It cuts the turn at the deadline the row stores, with the implementer's
// session kept, so no phase turn runs to its end under the closed gate.
func TestWorkHoldCutsAStartPastTheFenceAtTheDeadlineOfTheClose(t *testing.T) {
	t.Parallel()
	for _, start := range []string{"a start that creates the claim", "a wake of a released worker"} {
		for _, miss := range []string{"a restart before its ready", "a first attempt whose read the store refused"} {
			t.Run(start+"/"+miss, func(t *testing.T) {
				r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
				refuse := &atomic.Bool{}
				var store supervise.Store = refusedHoldRead{Store: r.trees, refuse: refuse}
				r.inTx(func(tx pgx.Tx) error {
					return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer,
						Claim: r.token(claim.RoleImplementer), Entry: 1, EntryTask: keptTask})
				})
				deadline := r.clock.Now().Add(holdGrace)
				closed := func() bool { return false }
				if start == "a start that creates the claim" {
					r.sup.deps.Store = store
					r.conn(claim.RoleImplementer)
					closed = r.closeWhileProvisioning(4)
					r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleImplementer, Generation: 1,
						Phase: phase.Implementing, Task: keptTask, Entry: 1})
				} else {
					r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleImplementer, Generation: 1,
						WakeKind: pods.WakeDelivery})
					made := &atomic.Bool{}
					r.sup.deps.Store = closeAtAStart{Store: store, token: r.token(claim.RoleImplementer), row: r.newestRow(), made: made,
						act: func() { r.close(4) }}
					closed = made.Load
					r.releasedWithATask(claim.RoleImplementer, keptTask, 1)
				}
				r.runOnce()
				if !closed() {
					t.Fatal("the close was never made while the start ran")
				}
				stops := r.holdStops(claim.RoleImplementer)

				switch miss {
				case "a restart before its ready":
					r.runOnce()
					if c := r.machine(claim.RoleImplementer).Claim(); c.State == supervise.StateSuspended || !c.WorkHeld() {
						t.Fatalf("once its stop ran the implementer is %s by %q, held %v; want the stop held for its ready",
							c.State, c.SuspendedBy, c.WorkHeld())
					}
					r.restart()
				default:
					refuse.Store(true)
					r.runOnce()
					refuse.Store(false)
					if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() {
						t.Fatalf("the stop whose read the store refused left the implementer %s, held %v; want nothing held", c.State, c.WorkHeld())
					}
				}
				token := r.token(claim.RoleImplementer)
				launched := r.launches(claim.RoleImplementer)
				readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
				r.machine(claim.RoleImplementer).Wait()
				if prompts := r.conn(claim.RoleImplementer).Prompts(); len(prompts) != 1 || !strings.HasSuffix(prompts[0].Message, keptTask) {
					t.Fatalf("at its ready the implementer was prompted %+v, want its task: no stop met the ready", prompts)
				}
				r.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})

				r.clock.advance(65 * time.Second)
				r.runOnce()
				left := deadline.Sub(r.clock.Now())
				if live, _ := r.clock.armed(left); live != 1 {
					t.Fatalf("once the stop met the implementer's turn, %d timers are armed for the %s left of the close's 2 minutes, want the stop's one",
						live, left)
				}
				if fired := r.clock.fire(left); fired != 1 {
					t.Fatalf("fired %d timers at the close's 2 minutes, want the stop's one", fired)
				}
				r.wantHeld(claim.RoleImplementer, launched, "2 minutes after the close")
				if c := r.machine(claim.RoleImplementer).Claim(); c.Session != "ses-implementer" {
					t.Fatalf("the stopped implementer holds the session %q, want its own kept", c.Session)
				}
				if len(stops) != 1 || !stops[0].Deadline.Equal(deadline) || !stops[0].TurnAfter.IsZero() || stops[0].HoldVersion != 4 {
					t.Fatalf("the close left the stops %+v of the implementer, want one cut at %s, waiting for no turn, naming version 4",
						stops, deadline)
				}
			})
		}
	}
}

// closeAtAStart is the rig's store with one act run at the claim write that records a start of
// one claim (supervise.Machine.StartedBy), once: the start read the gate open and has not brought
// the claim back yet. Every other call goes straight to the store.
type closeAtAStart struct {
	supervise.Store
	token claim.Token
	row   int64
	made  *atomic.Bool
	act   func()
}

func (s closeAtAStart) PutClaim(ctx context.Context, c supervise.Claim) error {
	if c.Token == s.token && c.LastStartRow == s.row && s.made.CompareAndSwap(false, true) {
		s.act()
	}
	return s.Store.PutClaim(ctx, c)
}

// Spec step 7 ("names the version that closed the gate. It carries today's open message."), for a
// start of the opening that is still queued across a second close and a second opening. The
// opening of version 4 queues a start of each claim the hold stopped, and neither runs before the
// close of version 5. They wait at the fence, the opening of version 5 writes no second start, and
// each start then gives the words of the newest opening, built when it runs: the close of version
// 5 and the approval of version 5, once.
func TestWorkHoldOpeningStartQueuedAcrossAnotherCloseGivesTheNewestOpening(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.working(claim.RoleImplementer)
	r.released(claim.RoleTester)
	r.close(4)
	r.drain()
	endTurn(r.ctx, t, r.machine(claim.RoleImplementer), r.token(claim.RoleImplementer))
	r.drain()
	r.wantHeld(claim.RoleImplementer, 1, "after the first close")
	r.wantHeld(claim.RoleTester, 0, "after the first close")

	r.approve(4, 12)
	r.close(5)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 1, "after the second close")
	r.wantHeld(claim.RoleTester, 0, "after the second close")
	r.approve(5, 13)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if got := r.startsSince(role, 0); got != 1 {
			t.Fatalf("after the second opening the outbox holds %d starts of the %s, want the first opening's one", got, role)
		}
	}
	r.drain()
	opening := r.opening(5, 5)
	r.wantStarted(claim.RoleImplementer, 1, opening+"\n\n"+r.resumeTask())
	r.wantStarted(claim.RoleTester, 0, opening+"\n\n"+"The issue's other roles may ask you questions.")
}

// Spec step 7 ("one task"), for a start of the opening that carries no phase work and a newer
// start of the same role that carries its phase's. The opening starts the implementer, which
// holds no phase then, with the task of a claim that holds none, and that start waits on its
// backoff. A move back then gives the implementer its phase, and that start runs first: it does
// not give way to the opening's start, and starts the implementer with one task, the phase's work
// behind the opening's sentences. The opening's start then meets a claim the hold no longer
// holds, and finishes without acting, and admission owes the implementer nothing more.
func TestWorkHoldGivesOneTaskWhenAPhaseStartMeetsAnOpeningStartWithNoPhase(t *testing.T) {
	t.Parallel()
	r := heldAtTheClose(t)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 0, "after the close")
	r.approve(4, 12)
	r.startOnBackoff(claim.RoleImplementer)
	r.runOnce()

	r.apply("back", intake.BackwardMove{Issue: r.tree.key, Requester: claim.RoleTester, To: phase.Implementing,
		Reason: "the empty list is not covered"})
	var work string
	for _, start := range startRequestsOf(t, r.pool, r.tree.key, "start") {
		if start.Role == claim.RoleImplementer && start.Opening == "" {
			work = start.Task
		}
	}
	if work == "" {
		t.Fatal("the move back queued no start of the implementer's phase")
	}
	r.runOnce()
	r.clock.advance(11 * time.Minute)
	r.drain()
	r.apply("tick", intake.ControllerTick{})
	r.drain()

	r.wantStarted(claim.RoleImplementer, 0, r.opening(4, 4)+"\n\n"+work)
	if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
		t.Fatalf("the outbox still holds %d starts of the implementer, want none", got)
	}
	readyClaimAs(t, r.sup, r.token(claim.RoleImplementer), claim.RoleImplementer, "ses-implementer")
	r.drain()
	if prompts := r.conn(claim.RoleImplementer).Prompts(); len(prompts) != 1 || !strings.HasSuffix(prompts[0].Message, work) {
		t.Fatalf("the implementer was prompted %+v, want one task, its phase's work", prompts)
	}
}

// notConfirmedOnce is the listener with the first publish to topic unconfirmed
// (notify.ErrNotDelivered), which the outbox retries on the row's backoff, and every other publish
// answered as holderPublisher answers it.
type notConfirmedOnce struct {
	*holderPublisher
	topic  string
	missed bool
}

func (p *notConfirmedOnce) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	if topic == p.topic && !p.missed {
		p.missed = true
		return "", fmt.Errorf("publish to %s: listener returned 504: %w", topic,
			notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-implementer", EventID: key})
	}
	return p.holderPublisher.Publish(ctx, topic, message, payload, key)
}

// A close message that meets its tree's gate open again before its publish is not published, and
// posts no stop. A live worker's close message whose publish its holder did not confirm finds the
// gate open at its retry: the worker is told the opening alone. So does the architect's close
// message under `work`, which carries no stop: it is marked as a close message
// (record.RoleMessage.Close).
func TestGatesHoldPublishesNoCloseMessageOnceTheGateOpensAgain(t *testing.T) {
	t.Parallel()
	const unpublished = "outbox role message finished unpublished: the design gate opened again before its close message was published"
	t.Run("a retried close to a live worker", func(t *testing.T) {
		r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
		logs := &testlog.Buffer{}
		r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
		r.working(claim.RoleImplementer)
		implementer := r.token(claim.RoleImplementer)
		r.runner.notices = &notConfirmedOnce{holderPublisher: r.publisher, topic: notify.RoleTopicPrefix + string(implementer)}
		r.close(4)
		r.runOnce()
		if got := r.published(claim.RoleImplementer); len(got) != 0 {
			t.Fatalf("the implementer was told %q, want the close unconfirmed and retried", got)
		}
		r.approve(4, 12)
		r.runOnce()
		r.clock.advance(65 * time.Second)
		r.runOnce()

		if got := r.published(claim.RoleImplementer); len(got) != 1 || got[0] != r.openedTo(claim.RoleImplementer, 4) {
			t.Fatalf("the implementer was told %q, want the opening alone", got)
		}
		if got := r.rows(record.OutboxKindRoleMessage, "", ""); got != 0 {
			t.Fatalf("the outbox still holds %d role messages, want the close finished", got)
		}
		if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
			t.Fatalf("the outbox holds the stops %+v of the implementer, want none", stops)
		}
		if lines := loggedMessages(t, logs.String(), unpublished); len(lines) != 1 || lines[0]["role"] != string(implementer) {
			t.Fatalf("the outbox logged %v, want one line naming the implementer", lines)
		}
		if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateWorking || c.WorkHeld() {
			t.Fatalf("the implementer is %s, held %v; want it at work and not stopped", c.State, c.WorkHeld())
		}
	})
	t.Run("a retried close to a live architect under work", func(t *testing.T) {
		r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
		logs := &testlog.Buffer{}
		r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
		r.live(claim.RoleArchitect)
		architect := r.token(claim.RoleArchitect)
		r.runner.notices = &notConfirmedOnce{holderPublisher: r.publisher, topic: notify.RoleTopicPrefix + string(architect)}
		r.close(4)
		r.runOnce()
		if got := r.published(claim.RoleArchitect); len(got) != 0 {
			t.Fatalf("the architect was told %q, want the close unconfirmed and retried", got)
		}
		r.approve(4, 12)
		r.runOnce()
		r.clock.advance(65 * time.Second)
		r.runOnce()

		// The opening sends the architect a notice of the approval on its topic too, so the
		// role messages are read apart from it: the opening is told, and the close never is.
		closed := r.closedSentence(4) + " " + holdSentence + " " + architectCloseEnding
		told := r.published(claim.RoleArchitect)
		opened := false
		for _, message := range told {
			if message == closed {
				t.Fatalf("the architect was told %q, want no close: the gate opened before the close was published", told)
			}
			opened = opened || message == r.openedTo(claim.RoleArchitect, 4)
		}
		if !opened {
			t.Fatalf("the architect was told %q, want the opening", told)
		}
		if got := r.rows(record.OutboxKindRoleMessage, "", ""); got != 0 {
			t.Fatalf("the outbox still holds %d role messages, want the close finished", got)
		}
		if lines := loggedMessages(t, logs.String(), unpublished); len(lines) != 1 || lines[0]["role"] != string(architect) {
			t.Fatalf("the outbox logged %v, want one line naming the architect", lines)
		}
	})
}

// A close message reads its tree's standing gate at the head of each attempt (closeOutrun), and
// an issue the record does not hold names no tree to read. Under both `gates.hold` words the
// attempt is an error, as every read of an issue the daemon keeps no record of is: the row stays
// queued for its next attempt with that error, is not published, and is not finished as a close
// whose gate opened again.
func TestGatesHoldKeepsTheCloseMessageOfAnIssueTheRecordDoesNotHold(t *testing.T) {
	t.Parallel()
	const unpublished = "outbox role message finished unpublished: the design gate opened again before its close message was published"
	for _, hold := range []config.Hold{config.HoldStart, config.HoldWork} {
		t.Run(string(hold), func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Implementing, hold))
			logs := &testlog.Buffer{}
			r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
			const unrecorded = "LEGION-299"
			token, err := claim.NewToken(r.tokenProject, unrecorded, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, unrecorded,
				record.RoleMessage{Role: string(token), Body: r.startClose(4), Close: true}, r.clock.Now()))
			r.runOnce()

			var rows, attempts int
			var lastError string
			if err := r.pool.QueryRow(r.ctx, `select count(*), coalesce(max(attempts), 0), coalesce(max(last_error), '') from outbox
				where issue = $1 and kind = $2`, unrecorded, string(record.OutboxKindRoleMessage)).Scan(&rows, &attempts, &lastError); err != nil {
				t.Fatalf("read the close message of %s: %v", unrecorded, err)
			}
			if rows != 1 || attempts != 1 || !strings.Contains(lastError, unrecorded+" is not recorded") {
				t.Fatalf("the close message of %s left %d rows after %d attempts with the error %q, want it queued with the error that the issue is not recorded",
					unrecorded, rows, attempts, lastError)
			}
			if lines := loggedMessages(t, logs.String(), unpublished); len(lines) != 0 {
				t.Fatalf("the outbox logged %v, want no close finished as one whose gate opened again", lines)
			}
			topic := notify.RoleTopicPrefix + string(token)
			_, delivered := r.publisher.snapshot()
			for _, publish := range delivered {
				if publish.topic == topic {
					t.Fatalf("the close message of %s was published to %s, want nothing published", unrecorded, topic)
				}
			}
		})
	}
}

// The work hold's stop of a claim that runs nothing yet and is not gone. A queued claim and a
// claim whose launch is uncertain after a restart can still launch: a start that passed the fence
// before the close spawns a queued claim, and the boot's relaunch releases an uncertain launch to
// queued and spawns it with no fence (launchUnfinished). So the stop waits for the launch on
// its row's backoff. That wait is routine: the row logs no error, and no warning however long the
// hold stands, where a wait that is not routine is a warning from its seventh attempt
// (waitWarnAttempts). The claim's own start waits at the hold's fence meanwhile. Once the gate
// opens, the stop's next decision reads no work hold row, and the row finishes with the one line
// that says the stop is not made.
func TestWorkHoldStopOfAClaimThatRunsNothingIsNoError(t *testing.T) {
	t.Parallel()
	const unmade = "outbox: the design gate opened again before the work hold's stop was made; the stop is not made"
	for _, state := range []supervise.ClaimState{supervise.StateQueued, supervise.StateLaunchUncertain} {
		t.Run(string(state), func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
			logs := &testlog.Buffer{}
			r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
			r.create(claim.RoleImplementer, supervise.Claim{Generation: 1, ServingGeneration: 1, State: state,
				Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"})
			r.publisher.setAbsent(notify.RoleTopicPrefix + string(r.token(claim.RoleImplementer)))
			r.enqueue(record.SuperviseRequest{Op: "start", Tree: r.tree.key, Role: claim.RoleImplementer, Generation: 1,
				Phase: phase.Implementing, Task: "Implement the plan."})
			r.close(4)
			r.runOnce()
			if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 {
				t.Fatalf("the close message left the stops %+v of the implementer, want one", stops)
			}
			var stop int64
			if err := r.pool.QueryRow(r.ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'suspend'`,
				r.tree.key).Scan(&stop); err != nil {
				t.Fatalf("read the stop's row: %v", err)
			}
			// The lines the outbox logged of the stop's row alone, the start's row waiting beside it.
			ofTheStop := func(msg string) []map[string]any {
				var lines []map[string]any
				for _, line := range loggedMessages(t, logs.String(), msg) {
					if line["row"] == float64(stop) {
						lines = append(lines, line)
					}
				}
				return lines
			}
			// Eight attempts of the stop, 65 seconds apart: past the seventh, from which a wait that
			// is not routine is logged as a warning.
			r.drain()
			if lines := ofTheStop("outbox row failed"); len(lines) != 0 {
				t.Fatalf("the outbox logged %v, want the stop's row never failed", lines)
			}
			waits := ofTheStop("outbox row waits")
			if len(waits) == 0 {
				t.Fatal("the outbox logged no wait of the stop's row, want its first attempt's")
			}
			for _, line := range waits {
				if line["level"] != slog.LevelInfo.String() {
					t.Fatalf("the outbox logged the stop's wait as %v, want each line at INFO: the wait is routine", line)
				}
			}
			if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 {
				t.Fatalf("the stop of the %s implementer left %+v, want it waiting for the launch", state, stops)
			}
			if got := r.rows(record.OutboxKindSupervise, "start", claim.RoleImplementer); got != 1 {
				t.Fatalf("the implementer's start left %d rows, want it waiting at the hold's fence", got)
			}
			if c := r.machine(claim.RoleImplementer).Claim(); c.State != state {
				t.Fatalf("the implementer is %s, want it still %s", c.State, state)
			}

			r.approve(4, 12)
			r.runOnce()
			if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
				t.Fatalf("the stop still waits as %+v once the gate opened, want it finished", stops)
			}
			if lines := ofTheStop(unmade); len(lines) != 1 || lines[0]["role"] != string(claim.RoleImplementer) || lines[0]["version"] != float64(4) {
				t.Fatalf("the stop's row logged %v, want one line that its stop is not made, naming the implementer and version 4", lines)
			}
			if lines := ofTheStop("outbox row failed"); len(lines) != 0 {
				t.Fatalf("the outbox logged %v, want the stop's row never failed", lines)
			}
		})
	}
}

// unresponsiveHolder is the listener with every publish to topic refused as a holder past its live
// window and inside its gone horizon (notify.ErrHolderUnresponsive), and every other publish
// answered as holderPublisher answers it.
type unresponsiveHolder struct {
	*holderPublisher
	topic string
}

func (p *unresponsiveHolder) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	if topic == p.topic {
		return "", fmt.Errorf("publish to %s: listener returned 404: %w", topic, notify.ErrHolderUnresponsive)
	}
	return p.holderPublisher.Publish(ctx, topic, message, payload, key)
}

// Spec step 3, for a worker whose holder the listener reports unresponsive: its session
// is not dead and can still be in a turn. The close message to it does not wait for that session
// with its stop unposted: the row ends, and the stop is posted with its deadline 2 minutes on, so
// the worker's turn is cut then, its session kept.
func TestWorkHoldStopsAWorkerWhoseHolderIsUnresponsive(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.working(claim.RoleImplementer)
	launched := r.launches(claim.RoleImplementer)
	r.runner.notices = &unresponsiveHolder{holderPublisher: r.publisher, topic: notify.RoleTopicPrefix + string(r.token(claim.RoleImplementer))}
	r.close(4)
	reached := r.clock.Now()
	r.runOnce()
	stops := r.holdStops(claim.RoleImplementer)
	if len(stops) != 1 || !stops[0].Deadline.Equal(reached.Add(holdGrace)) {
		t.Fatalf("the close message to the unresponsive holder left the stops %+v, want one cut at %s", stops, reached.Add(holdGrace))
	}
	if got := r.rows(record.OutboxKindRoleMessage, "", ""); got != 0 {
		t.Fatalf("the outbox still holds %d role messages, want the close finished", got)
	}
	r.runOnce()
	if fired := r.clock.fire(holdGrace); fired != 1 {
		t.Fatalf("fired %d timers at the 2 minutes, want the stop's one", fired)
	}
	r.wantHeld(claim.RoleImplementer, launched, "2 minutes after the close message")
}

// A close message whose stop a newer close outran. The close of version 4 reaches the
// working implementer unconfirmed, and its row waits on its backoff. The gate opens, the open
// message reaches the implementer, and the close of version 5 reaches it with its own stop. The
// version 4 row then meets the standing hold of version 5: it is not published, so the implementer
// is not told the older close after the newer one, and it posts no second stop.
func TestWorkHoldPublishesNoCloseThatANewerCloseOutran(t *testing.T) {
	t.Parallel()
	const outran = "outbox role message finished unpublished: a newer close of the design gate stands"
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	r.working(claim.RoleImplementer)
	implementer := r.token(claim.RoleImplementer)
	r.runner.notices = &notConfirmedOnce{holderPublisher: r.publisher, topic: notify.RoleTopicPrefix + string(implementer)}
	r.close(4)
	r.runOnce()
	r.approve(4, 12)
	r.runOnce()
	r.close(5)
	r.runOnce()
	r.clock.advance(65 * time.Second)
	r.runOnce()

	if got := r.published(claim.RoleImplementer); len(got) != 2 || got[0] != r.openedTo(claim.RoleImplementer, 4) || got[1] != r.workerClose(5) {
		t.Fatalf("the implementer was told %q, want the opening and then the close of version 5 alone", got)
	}
	if got := r.rows(record.OutboxKindRoleMessage, "", ""); got != 0 {
		t.Fatalf("the outbox still holds %d role messages, want the older close finished", got)
	}
	if lines := loggedMessages(t, logs.String(), outran); len(lines) != 1 || lines[0]["role"] != string(implementer) {
		t.Fatalf("the outbox logged %v, want one line naming the implementer", lines)
	}
	for _, stop := range r.holdStops(claim.RoleImplementer) {
		if stop.HoldVersion != 5 {
			t.Fatalf("the outbox holds the stop %+v, want only the stop of version 5", stop)
		}
	}
}

// Spec step 7 ("one task"), for a claim that an opening started and a later close stopped before
// any turn took the opening's task. The holders took the approved version 3 (withNews). The
// opening of version 4 starts the implementer, with the news of version 4 after its work, and the
// close of version 5 reaches it while it launches: its close message meets no session that holds
// the role, and its stop is held until the implementer's ready and made there, before the
// implementer takes the task. The claim keeps that task, the first opening's sentences in front of
// its work, and the daemon restarts, so the claim is read back from the store. The opening of
// version 5 then starts it with one task: the newest opening's sentences once, then the work once,
// and not the first opening's sentences behind them, then the news the claim is owed now, of
// version 5, in place of the kept task's news of version 4.
func TestWorkHoldOpeningOverAnEarlierOpeningsTaskGivesTheNewestSentencesOnce(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork).withNews())
	token := r.token(claim.RoleImplementer)
	r.working(claim.RoleImplementer)
	r.close(4)
	r.drain()
	endTurn(r.ctx, t, r.machine(claim.RoleImplementer), token)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 1, "after the first close")

	r.approve(4, 12)
	r.runOnce()
	work := r.resumeTask()
	if c := r.machine(claim.RoleImplementer).Claim(); c.State == supervise.StateSuspended || c.Pending == nil ||
		c.Pending.Task != r.opening(4, 4)+"\n\n"+work+"\n\n"+r.heldNews(phase.Implementing, 3, 4) {
		t.Fatalf("after the first opening the implementer is %s by %q holding %+v, want it launching with the first opening's task",
			c.State, c.SuspendedBy, c.Pending)
	}
	r.publisher.setAbsent(notify.RoleTopicPrefix + string(token))
	r.close(5)
	r.drain()
	readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
	r.publisher.setAbsent()
	r.drain()
	r.wantHeld(claim.RoleImplementer, 2, "after the second close")
	if prompts := r.conn(claim.RoleImplementer).Prompts(); len(prompts) != 0 {
		t.Fatalf("the implementer was prompted %+v with the gate closed, want nothing: the stop is made at its ready", prompts)
	}
	if c := r.machine(claim.RoleImplementer).Claim(); c.Pending == nil || c.Pending.Task != r.opening(4, 4)+"\n\n"+work+"\n\n"+r.heldNews(phase.Implementing, 3, 4) ||
		c.Pending.Opening != r.opening(4, 4) {
		t.Fatalf("the stopped implementer keeps %+v, want the first opening's task, marked with its sentences", c.Pending)
	}
	// The restart's supervisor runs on a runtime of its own, whose launches count from none.
	r.restart()
	if c := r.machine(claim.RoleImplementer).Claim(); c.Pending == nil || c.Pending.Opening != r.opening(4, 4) {
		t.Fatalf("after the restart the implementer keeps %+v, want the first opening's task read back marked with its sentences", c.Pending)
	}
	launched := r.launches(claim.RoleImplementer)

	r.approve(5, 13)
	r.drain()
	r.wantStarted(claim.RoleImplementer, launched, r.opening(5, 5)+"\n\n"+work+"\n\n"+r.heldNews(phase.Implementing, 3, 5))
}

// launchingWithATask is the implementer's claim as a start leaves it once it spawned the claim
// with its task, the task of the root's phase at entry 1, which no turn has taken: stored
// launching at generation 1, before the daemon recorded its process. A restart in that instant
// restores it launch_uncertain (supervisor.restore). The implementer's phases row names it at
// that entry.
func (r *workHoldRig) launchingWithATask() *supervise.Machine {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer,
			Claim: r.token(claim.RoleImplementer), Entry: 1, EntryTask: keptTask})
	})
	machine := r.create(claim.RoleImplementer, supervise.Claim{Generation: 1, State: supervise.StateLaunching})
	r.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: r.token(claim.RoleImplementer), Task: keptTask, ID: "outbox:9001",
		Row: 9001, Phase: r.tree.at, Generation: 1, Entry: 1})
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Locator != nil || c.Pending == nil || c.Pending.Task != keptTask {
		r.t.Fatalf("the implementer is %s with the process %+v, holding %+v; want it launching with no process, holding its task",
			c.State, c.Locator, c.Pending)
	}
	return machine
}

// The work hold's stop holds the relaunch of a launch that a restart left uncertain. A start
// spawned the implementer with its task, and the daemon stored the claim launching before it
// recorded the process. The close message meets no session that holds the role, and its stop
// holds the launch until the agent's ready. The daemon then restarts: the hold at the ready lived
// in memory, and the claim is restored launch_uncertain. The stop's next attempt runs before the
// boot's relaunch and is refused there, so it waits on its row's backoff. The relaunch releases
// the claim and spawns it with nothing holding it (launchUnfinished), and the implementer
// reaches its ready, is sent its task and starts its turn. The stop's next attempt, at most a
// backoff of 64 seconds later, meets that turn and cuts it at the deadline the row stores, 2
// minutes after the message, or at once where the deadline has passed. A first attempt after the
// restart whose read the store refused is asked again on its backoff, and the attempt after it
// meets the uncertain launch as above. The row is a restart's own.
func TestWorkHoldStopsTheRelaunchOfAnUncertainLaunchWithinTheBackoffOfItsReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		late, refused bool
	}{
		{name: "the ready before the deadline"},
		{name: "the ready past the deadline", late: true},
		{name: "a first attempt whose read the store refused", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
			r.refuseHoldRead = &atomic.Bool{}
			token := r.token(claim.RoleImplementer)
			r.launchingWithATask()
			r.publisher.setAbsent(notify.RoleTopicPrefix + string(token))
			r.close(4)
			deadline := r.clock.Now().Add(holdGrace)
			r.runOnce()
			r.runOnce()
			if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateLaunching || !c.WorkHeld() {
				t.Fatalf("before the restart the implementer is %s, held %v; want its stop held for its ready", c.State, c.WorkHeld())
			}

			r.restart()
			if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateLaunchUncertain || c.WorkHeld() {
				t.Fatalf("after the restart the implementer is %s, held %v; want its launch uncertain and nothing held", c.State, c.WorkHeld())
			}
			r.refuseHoldRead.Store(tc.refused)
			r.clock.advance(2 * time.Second)
			r.runOnce()
			r.refuseHoldRead.Store(false)
			if tc.refused {
				r.clock.advance(2 * time.Second)
				r.runOnce()
			}
			if tc.late {
				r.clock.advance(holdGrace)
				r.runOnce()
			}
			if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 {
				t.Fatalf("the stop that met the uncertain launch left %+v, want it waiting for the relaunch", stops)
			}

			r.bootRelaunch(claim.RoleImplementer)
			if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateLaunching || c.WorkHeld() {
				t.Fatalf("after the boot's relaunch the implementer is %s, held %v; want it launching with nothing held", c.State, c.WorkHeld())
			}
			launched := r.launches(claim.RoleImplementer)
			readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
			r.machine(claim.RoleImplementer).Wait()
			if prompts := r.conn(claim.RoleImplementer).Prompts(); len(prompts) != 1 || !strings.HasSuffix(prompts[0].Message, keptTask) {
				t.Fatalf("at its ready the relaunched implementer was prompted %+v, want its task: nothing held its relaunch", prompts)
			}
			r.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})

			r.clock.advance(record.RetryBackoffMost + time.Second)
			r.runOnce()
			if c := r.machine(claim.RoleImplementer).Claim(); !c.WorkHeld() {
				t.Fatalf("a backoff after its ready the implementer is %s, held %v; want the stop to have met its turn", c.State, c.WorkHeld())
			}
			left := max(0, deadline.Sub(r.clock.Now()))
			if live, _ := r.clock.armed(left); live != 1 {
				t.Fatalf("once the stop met the turn, %d timers are armed for the %s left of the 2 minutes, want the stop's one", live, left)
			}
			if fired := r.clock.fire(left); fired != 1 {
				t.Fatalf("fired %d timers at the 2 minutes, want the stop's one", fired)
			}
			r.wantHeld(claim.RoleImplementer, launched, "at the deadline of the stop")
			if c := r.machine(claim.RoleImplementer).Claim(); c.Session != "ses-implementer" {
				t.Fatalf("the stopped implementer holds the session %q, want its own kept", c.Session)
			}
		})
	}
}

// The work hold's stop that lands between the two calls of the boot's relaunch of
// an uncertain launch (launchUnfinished): the release, which leaves the claim queued at the
// generation it had (supervise.Claim.ReleasedLaunch), and the spawn. A start spawned the
// implementer with its task, the close message met no session that holds the role and queued its
// stop, and the daemon restarted before the stop's first attempt, so the claim is restored
// launch_uncertain. The stop's first attempt meets the claim the release left queued, and waits
// for its launch on its row's backoff rather than finish. Its next attempt meets the spawned
// launch and holds it until the agent's ready, where the hold stops the implementer before it
// takes its task. A second restart between the release and the spawn makes the claim an uncertain
// launch again, which the stop waits for in the same way, and the next boot's relaunch is stopped
// at its ready. A first attempt between the two calls whose read the store refused is asked again
// on its backoff, and the attempt after it meets the queued claim as above.
func TestWorkHoldStopsTheBootsReleasedLaunchAtItsReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		restart, refused bool
	}{
		{name: "a stop between the release and the spawn"},
		{name: "a restart between the release and the spawn", restart: true},
		{name: "a first attempt whose read the store refused", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
			r.refuseHoldRead = &atomic.Bool{}
			token := r.token(claim.RoleImplementer)
			r.launchingWithATask()
			r.publisher.setAbsent(notify.RoleTopicPrefix + string(token))
			r.close(4)
			r.runOnce()
			if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 {
				t.Fatalf("the close message left the stops %+v of the implementer, want one", stops)
			}
			r.restart()
			machine := r.machine(claim.RoleImplementer)
			if c := machine.Claim(); c.State != supervise.StateLaunchUncertain {
				t.Fatalf("after the restart the implementer is %s, want its launch uncertain", c.State)
			}

			// The relaunch's first call: the release.
			if released, err := machine.ReleaseUncertainLaunch(r.ctx); err != nil || !released {
				t.Fatalf("release the implementer's uncertain launch = %t, %v; want it released to queued", released, err)
			}
			r.refuseHoldRead.Store(tc.refused)
			r.runOnce()
			r.refuseHoldRead.Store(false)
			if tc.refused {
				r.clock.advance(record.RetryBackoffMost + time.Second)
				r.runOnce()
			}
			if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 {
				t.Fatalf("the stop that met the released launch left %+v, want it waiting for the spawn", stops)
			}
			if c := machine.Claim(); c.State != supervise.StateQueued {
				t.Fatalf("between the release and the spawn the implementer is %s, want it queued", c.State)
			}

			if tc.restart {
				r.restart()
				if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateLaunchUncertain {
					t.Fatalf("after the second restart the implementer is %s, want its launch uncertain again", c.State)
				}
				r.clock.advance(record.RetryBackoffMost + time.Second)
				r.runOnce()
				if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 {
					t.Fatalf("the stop that met the uncertain launch left %+v, want it waiting for the relaunch", stops)
				}
				r.bootRelaunch(claim.RoleImplementer)
			} else {
				// The relaunch's second call: the spawn, with nothing holding the claim.
				r.handle(claim.RoleImplementer, supervise.RequestSpawn{Claim: token})
			}
			if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateLaunching || c.WorkHeld() {
				t.Fatalf("after the spawn the implementer is %s, held %v; want it launching with nothing held yet", c.State, c.WorkHeld())
			}
			launched := r.launches(claim.RoleImplementer)
			r.clock.advance(record.RetryBackoffMost + time.Second)
			r.runOnce()
			if c := r.machine(claim.RoleImplementer).Claim(); !c.WorkHeld() || c.State == supervise.StateSuspended {
				t.Fatalf("once the stop met the launch the implementer is %s, held %v; want the stop held for its ready", c.State, c.WorkHeld())
			}
			readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
			r.machine(claim.RoleImplementer).Wait()
			r.wantHeld(claim.RoleImplementer, launched, "at its ready")
			if prompts := r.conn(claim.RoleImplementer).Prompts(); len(prompts) != 0 {
				t.Fatalf("the implementer was prompted %+v with the gate closed, want nothing: the hold stops it before its task", prompts)
			}
			if c := r.machine(claim.RoleImplementer).Claim(); c.Pending == nil || c.Pending.Task != keptTask {
				t.Fatalf("the stopped implementer holds %+v, want the task it kept", c.Pending)
			}
		})
	}
}

// openedBeforeGatesRead is the runner's record store with act run once, armed, right before the
// next read of a tree's design gates: the opening commits after the attempt opened its
// transaction and before that transaction's first read. Every other call goes straight to the
// store.
type openedBeforeGatesRead struct {
	record.Store
	armed *atomic.Bool
	act   func()
}

func (s openedBeforeGatesRead) GatesOf(ctx context.Context, tx pgx.Tx, issue string) (map[record.DesignStep]record.DesignGate, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.act()
	}
	return s.Store.GatesOf(ctx, tx, issue)
}

// A close message reads its tree's standing gate and the tree's record of its work hold in one
// REPEATABLE READ transaction (closeOutrun), so both reads come from one snapshot. The snapshot
// starts at the transaction's first read, the read of the gate. Here the opening commits after
// the close message's attempt opened its transaction and right before that read. The snapshot
// holds the opening, so the gate reads open: the close is not published, the implementer is told
// the opening alone, and no stop is posted. A daemon restart or a failed attempt cannot change the
// outcome: the next attempt reads the opening committed, and the open gate ends the row
// (TestGatesHoldPublishesNoCloseMessageOnceTheGateOpensAgain).
func TestWorkHoldPublishesNoCloseWhoseHoldEndedAfterItReadTheGate(t *testing.T) {
	t.Parallel()
	const unpublished = "outbox role message finished unpublished: the design gate opened again before its close message was published"
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	r.working(claim.RoleImplementer)
	implementer := r.token(claim.RoleImplementer)
	r.close(4)
	armed := &atomic.Bool{}
	armed.Store(true)
	r.runner.records = openedBeforeGatesRead{Store: r.records, armed: armed, act: func() { r.approve(4, 12) }}
	r.runOnce()
	if armed.Load() {
		t.Fatal("the close message's attempt read no design gate, so the opening was never made")
	}
	r.drain()

	if got := r.published(claim.RoleImplementer); len(got) != 1 || got[0] != r.openedTo(claim.RoleImplementer, 4) {
		t.Fatalf("the implementer was told %q, want the opening alone: the hold ended before the close was published", got)
	}
	if got := r.rows(record.OutboxKindRoleMessage, "", ""); got != 0 {
		t.Fatalf("the outbox still holds %d role messages, want the close finished", got)
	}
	if stops := r.holdStops(claim.RoleImplementer); len(stops) != 0 {
		t.Fatalf("the outbox holds the stops %+v of the implementer, want none", stops)
	}
	if lines := loggedMessages(t, logs.String(), unpublished); len(lines) != 1 || lines[0]["role"] != string(implementer) {
		t.Fatalf("the outbox logged %v, want one line naming the implementer", lines)
	}
	if c := r.machine(claim.RoleImplementer).Claim(); c.State != supervise.StateWorking || c.WorkHeld() {
		t.Fatalf("the implementer is %s, held %v; want it at work and not stopped", c.State, c.WorkHeld())
	}
}

// Each gated step numbers the versions of its own document, so a close message's stop names the
// step and the version of the close that sent it (record.HoldStop), and a close message is
// outrun where the hold that stands names another step or another version (closeOutrun). The
// deployment gates the Verification document and the spec. The close of version 4 of the spec
// reaches the working implementer unconfirmed, and its row waits on its backoff. The spec's
// approval opens the gate, and the open message reaches the implementer. Version 2 of the
// Verification document closes the gate again, and its close message reaches the implementer
// with its own stop. The spec's row then meets the standing hold of the criteria step at version
// 2, a version below its own 4: it is not published, and it posts no stop.
func TestWorkHoldPublishesNoCloseOfAnotherDocumentThatANewerCloseOutran(t *testing.T) {
	t.Parallel()
	const outran = "outbox role message finished unpublished: a newer close of the design gate stands"
	const criteria = "artifact-208-criteria"
	tree := legionTree(phase.Implementing, config.HoldWork)
	tree.steps = []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}
	r := newWorkHoldRig(t, tree)
	logs := &testlog.Buffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	approved := 1
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: r.tree.key, Step: record.DesignStepCriteria, ArtifactID: criteria,
			LatestVersion: 1, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 2}, EverOpened: true}); err != nil {
			return err
		}
		// The holders took the approved Verification document too, so the spec's opening owes
		// them no news of it (holdTree).
		for _, audience := range []record.DesignAudience{record.AudienceHolder, record.AudienceArchitect} {
			if err := r.records.RaiseTold(r.ctx, tx, r.tree.key, audience, "",
				[]record.NewsItem{{Step: record.DesignStepCriteria, To: approved}}, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	r.working(claim.RoleImplementer)
	implementer := r.token(claim.RoleImplementer)
	r.runner.notices = &notConfirmedOnce{holderPublisher: r.publisher, topic: notify.RoleTopicPrefix + string(implementer)}
	r.close(4)
	r.runOnce()
	r.approve(4, 12)
	r.runOnce()
	r.apply("criteria-version-2", intake.DispatchArtifact{Key: r.tree.key, ArtifactID: criteria, Kind: intake.DispatchArtifactVersion, Version: 2})
	r.runOnce()
	r.clock.advance(65 * time.Second)
	r.runOnce()

	criteriaClose := "The design gate of LEGION-208 closed: version 2 of its criteria document (" + criteria + ") is with its reviewer, " +
		"so the design you are working to may change. " + holdSentence + " End your turn now."
	if got := r.published(claim.RoleImplementer); len(got) != 2 || got[0] != r.openedTo(claim.RoleImplementer, 4) || got[1] != criteriaClose {
		t.Fatalf("the implementer was told %q, want the opening and then the close of the criteria step alone", got)
	}
	if got := r.rows(record.OutboxKindRoleMessage, "", ""); got != 0 {
		t.Fatalf("the outbox still holds %d role messages, want the spec's close finished", got)
	}
	if lines := loggedMessages(t, logs.String(), outran); len(lines) != 1 || lines[0]["role"] != string(implementer) ||
		lines[0]["step"] != string(record.DesignStepSpec) || lines[0]["version"] != float64(4) ||
		lines[0]["standingStep"] != string(record.DesignStepCriteria) || lines[0]["standing"] != float64(2) {
		t.Fatalf("the outbox logged %v, want one line naming the implementer, the spec at version 4 and the criteria at version 2", lines)
	}
	for _, stop := range r.holdStops(claim.RoleImplementer) {
		if stop.HoldVersion != 2 {
			t.Fatalf("the outbox holds the stop %+v, want only the stop of the criteria's close", stop)
		}
	}
}

// The work hold's stop that a close message's publish queues (postHoldStop) is a supervise row the
// outbox writes in a transaction of its own, outside any fact, so that transaction opens the commit
// scope itself (outbox.committing), as every writer of a row must (projectRecords.wakeOnCommit).
// Without the scope the records wake the supervise lane at the write, inside the transaction: the
// lane looks before the stop's row is there, finds nothing, and the stop waits for the outbox's
// sweep. A tester's drive of the work hold saw the whole daemon log "outbox row written outside a
// commit scope" from postHoldStop at every close of that drive.
func TestWorkHoldStopRowWakesItsLaneOnlyOnceItCommits(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	logs := &testlog.Buffer{}
	var mu sync.Mutex
	var seen []int
	r.runner.records = projectRecords{Store: r.records, project: r.tree.project, log: slog.New(slog.NewJSONHandler(logs, nil)),
		wake: func(_ string, kind record.OutboxKind) {
			if kind != record.OutboxKindSupervise {
				return
			}
			visible := len(r.holdStops(claim.RoleImplementer))
			mu.Lock()
			seen = append(seen, visible)
			mu.Unlock()
		}}
	r.working(claim.RoleImplementer)
	r.close(4)
	r.runOnce()

	if stops := r.holdStops(claim.RoleImplementer); len(stops) != 1 {
		t.Fatalf("the implementer's stops are %+v, want the one the close message's publish queued", stops)
	}
	if lines := loggedLines(t, logs.String(), "outbox row written outside a commit scope; its lane is woken at once"); len(lines) != 0 {
		t.Errorf("the hold's stop was written outside a commit scope: %v", lines)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("no wake of the supervise lane followed the stop's write")
	}
	for _, visible := range seen {
		if visible != 1 {
			t.Fatalf("the supervise lane was woken with %v stops visible, want each wake to find the committed stop", seen)
		}
	}
}

// An operator's act overrides the work hold, and the daemon drops no instruction without saying
// so: the opening keeps an operator's task queued behind the hold's stop, the claim takes it first,
// and the opening's task follows it (supervise.Machine.EndHold), end to end through the outbox. The
// operator gives the implementer a task while its turn runs, the close's stop is held for that
// turn, and the turn's end stops the claim with the operator's task kept. The opening's start then
// starts the claim with that task, and the start's own delivery waits behind it on its row's
// backoff (supervise's queue, ErrDeliveryPending). The implementer is prompted with the operator's
// task alone, and once that task's turn is over, with one task that names the version that closed
// the gate and carries today's open message. A daemon restart between the two deliveries leaves
// the opening's task owed, and the start's next attempt delivers it once.
func TestWorkHoldOpeningGivesTheOperatorsTaskFirstAndItsOwnTaskAfter(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "no restart"
		if restart {
			name = "a daemon restart between the two deliveries"
		}
		t.Run(name, func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
			token := r.token(claim.RoleImplementer)
			r.working(claim.RoleImplementer)
			r.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: token, Task: heldOperatorTask})
			r.close(4)
			r.runOnce()
			r.runOnce()
			endTurn(r.ctx, t, r.machine(claim.RoleImplementer), token)
			r.wantHeld(claim.RoleImplementer, 1, "after the close")
			if kept := r.machine(claim.RoleImplementer).Claim().Pending; kept == nil || kept.Task != heldOperatorTask {
				t.Fatalf("the stopped implementer keeps %+v, want the operator's task", kept)
			}

			r.approve(4, 12)
			r.drain()
			if got := r.startsSince(claim.RoleImplementer, 0); got != 1 {
				t.Fatalf("after the opening the outbox holds %d starts of the implementer, want the opening's start waiting behind the operator's task", got)
			}
			readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
			machine := r.machine(claim.RoleImplementer)
			machine.Wait()
			prompts := r.conn(claim.RoleImplementer).Prompts()
			if len(prompts) != 1 || !strings.HasSuffix(prompts[0].Message, heldOperatorTask) || strings.Contains(prompts[0].Message, r.openedMessage(4)) {
				t.Fatalf("at its ready the implementer was prompted %+v, want the operator's task alone", prompts)
			}
			taken := machine.Claim().Pending
			if taken == nil || taken.Task != heldOperatorTask {
				t.Fatalf("the implementer holds %+v once prompted, want the operator's task", taken)
			}
			r.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token, DeliveryID: taken.ID})
			endTurn(r.ctx, t, machine, token)
			if restart {
				r.restart()
			}

			r.wantPrompts("after the operator's turn", heldOperatorTask, r.opening(4, 4)+"\n\n"+r.resumeTask())
			if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
				t.Fatalf("the outbox still holds %d starts of the implementer, want the opening's start finished", got)
			}
		})
	}
}

// The opening's start of a claim that holds its member's phase and that kept an operator's task
// is a phase start, so a later phase start of the same role takes its row's place
// (record.Store.EnqueueStart): here the operator's restart of the implementer's phase. That later
// start keeps the opening's sentences (record.Store.EnqueueStart's keepOpening), so the role keeps
// one start and one task, and the worker is told that the hold stopped its turn and that the gate
// opened once, in front of the restart's work, after the operator's task. The opening settled the
// holder's told row as told when it wrote its start, so nothing else would tell it. The restart is
// queued in two places: while the opening's start, its first attempt past, waits behind the
// operator's task with the hold ended (the later start goes on as that start's retry would,
// continuesTheOpening), and before the opening's start's first attempt (the later start ends the
// hold itself).
func TestWorkHoldOpeningSentencesSurviveALaterStartOfTheSameRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// firstAttempt is whether the opening's start makes its first attempt before the restart is
		// queued.
		firstAttempt bool
	}{
		{name: "queued while the opening's start waits behind the operator's task", firstAttempt: true},
		{name: "queued before the opening's start's first attempt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := heldWithAnOperatorsTask(t, legionTree(phase.Implementing, config.HoldWork), false)
			token := r.token(claim.RoleImplementer)
			r.approve(4, 12)
			if tc.firstAttempt {
				r.runOnce()
				if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || c.LastStartRow == 0 || !supervise.KeptOperatorTask(c.Pending) {
					t.Fatalf("after the opening's first attempt the implementer is %s by %q at start row %d holding %+v, want the hold ended and the operator's task kept: the case's own premise",
						c.State, c.SuspendedBy, c.LastStartRow, c.Pending)
				}
			}
			r.apply("restart", intake.RestartPhase{Issue: r.tree.key, Role: claim.RoleImplementer})
			var work string
			for _, start := range startRequestsOf(t, r.pool, r.tree.key, "start") {
				if start.Role == claim.RoleImplementer {
					work = supervise.OpeningWork(start.Task, start.Opening)
				}
			}
			if got := r.startsSince(claim.RoleImplementer, 0); got != 1 || !strings.Contains(work, "the operator retried this phase's worker") {
				t.Fatalf("after the restart the outbox holds %d starts of the implementer, the last with the work %q, want the restart's start alone, in the opening's start's place",
					got, work)
			}
			r.drain()
			if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || !supervise.KeptOperatorTask(c.Pending) || c.Pending.Task != heldOperatorTask {
				t.Fatalf("the implementer is %s by %q holding %+v, want the hold ended and the operator's task first", c.State, c.SuspendedBy, c.Pending)
			}
			readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
			r.wantPrompts("at its ready", heldOperatorTask)
			r.takeTheTask(claim.RoleImplementer)
			r.wantPrompts("after the operator's turn", heldOperatorTask, r.opening(4, 4)+"\n\n"+work)
			if told := r.conn(claim.RoleImplementer).Prompts()[1].Message; strings.Count(told, r.openedMessage(4)) != 1 {
				t.Fatalf("the restart's task tells the gate's open message %d times, want once:\n%s", strings.Count(told, r.openedMessage(4)), told)
			}
			if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
				t.Fatalf("the outbox still holds %d starts of the implementer, want the restart's start finished", got)
			}
		})
	}
}

// openingOwed is whether the told row of the root's phase holder owes the gate's opening
// (record.DesignTold.OpeningOwed), false where no such row stands. Each agent owns its own record,
// so the row is the record of the agent of the root's one open step (workflow.OpenRoleSteps): that
// agent's own row, or the issue's own record (agent "") where the agent has none, the row the store
// settles for it (the SQL function design_news_recipient).
func (r *workHoldRig) openingOwed() bool {
	r.t.Helper()
	steps := workflow.OpenRoleSteps(r.issue())
	if len(steps) != 1 {
		r.t.Fatalf("%s runs the open steps %+v, want the one step of its phase holder", r.tree.key, steps)
	}
	var owed bool
	err := r.pool.QueryRow(r.ctx, `select opening_owed from design_news_told where issue = $1 and audience = $2
		and agent = design_news_recipient($1, $2, $3)`, r.tree.key, string(record.AudienceHolder), string(steps[0].Agent)).Scan(&owed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read the told row of %s's %s %s: %v", r.tree.key, steps[0].Role, steps[0].Agent, err)
	}
	return owed
}

// heldOperatorTask is the task an operator gives the implementer in the rigs of heldWithAnOperatorsTask.
const heldOperatorTask = "Read the daemon log of the last hour and report what failed."

// noPhaseOpeningWork is the work the opening's start gives a claim it stopped that holds no phase
// (workflow's openHeldClaims), written out here.
const noPhaseOpeningWork = "The issue's other roles may ask you questions."

// heldWithAnOperatorsTask is tree, a root in testing under `work`, whose implementer holds no phase
// and kept an operator's task when the close stopped it: the operator gave the task while the
// implementer's turn ran, and the close's stop, held for that turn, was made at the turn's end.
// With testerStopped, the tester, the holder of the phase, is released before the close, so the
// close stops it too.
func heldWithAnOperatorsTask(t *testing.T, tree holdTree, testerStopped bool) *workHoldRig {
	t.Helper()
	r := newWorkHoldRig(t, tree)
	if testerStopped {
		r.released(claim.RoleTester)
		r.testerHoldsThePhase()
	}
	token := r.token(claim.RoleImplementer)
	r.working(claim.RoleImplementer)
	r.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: token, Task: heldOperatorTask})
	r.close(4)
	r.runOnce()
	r.runOnce()
	endTurn(r.ctx, t, r.machine(claim.RoleImplementer), token)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 1, "after the close")
	if kept := r.machine(claim.RoleImplementer).Claim().Pending; kept == nil || kept.Task != heldOperatorTask {
		t.Fatalf("the stopped implementer keeps %+v, want the operator's task", kept)
	}
	return r
}

// openedWithItsStartOnBackoff is a person's approval of version 4, which opens the gate, with the
// opening's start of the implementer, which carries no phase work, put on its backoff, and one
// pass of the outbox after it.
func (r *workHoldRig) openedWithItsStartOnBackoff() {
	r.t.Helper()
	r.approve(4, 12)
	r.startOnBackoff(claim.RoleImplementer)
	r.runOnce()
}

// startOnBackoff puts every start the outbox holds for role, the opening's start after an
// approval, on a backoff that ends ten minutes after the rig's clock (outbox.next_at), so a pass
// of the outbox before then leaves it waiting.
func (r *workHoldRig) startOnBackoff(role claim.Role) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2 where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $3`, r.tree.key, r.clock.Now().Add(10*time.Minute),
		string(role)); err != nil {
		r.t.Fatalf("put the %s's opening start on its backoff: %v", role, err)
	}
}

// movedBack applies a tester's move of the root back to implementing, and answers the task of the
// start of the implementer's phase that the move queued.
func (r *workHoldRig) movedBack() string {
	r.t.Helper()
	r.apply("back", intake.BackwardMove{Issue: r.tree.key, Requester: claim.RoleTester, To: phase.Implementing,
		Reason: "the empty list is not covered"})
	var work string
	for _, start := range startRequestsOf(r.t, r.pool, r.tree.key, "start") {
		if start.Role == claim.RoleImplementer && start.Opening == "" {
			work = start.Task
		}
	}
	if work == "" {
		r.t.Fatal("the move back queued no start of the implementer's phase")
	}
	return work
}

// takeTheTask has role's agent take the task its claim holds: the turn that task's prompt starts,
// and that turn's end.
func (r *workHoldRig) takeTheTask(role claim.Role) {
	r.t.Helper()
	machine := r.machine(role)
	pending := machine.Claim().Pending
	if pending == nil {
		r.t.Fatalf("the %s holds no task to take", role)
	}
	r.handle(role, supervise.StreamTurnStart{Claim: r.token(role), DeliveryID: pending.ID})
	endTurn(r.ctx, r.t, machine, r.token(role))
}

// wantPrompts is the implementer prompted with len(suffixes) tasks after a drain, each ending with
// its suffix in order, and a second drain prompting nothing more.
func (r *workHoldRig) wantPrompts(when string, suffixes ...string) {
	r.t.Helper()
	for _, pass := range []string{"a drain", "a second drain"} {
		r.drain()
		r.machine(claim.RoleImplementer).Wait()
		prompts := r.conn(claim.RoleImplementer).Prompts()
		ok := len(prompts) == len(suffixes)
		for i := 0; ok && i < len(suffixes); i++ {
			ok = strings.HasSuffix(prompts[i].Message, suffixes[i])
		}
		if !ok {
			r.t.Fatalf("%s, after %s, the implementer was prompted %+v, want %d tasks ending\n%q", when, pass, prompts, len(suffixes), suffixes)
		}
	}
}

// An operator's act overrides the work hold, and the daemon drops no instruction without saying
// so: a claim the hold stopped that kept an operator's task gets that task first, then the
// opening's task, then the task of a phase start written after the opening
// (supervise.Machine.EndHold, openingGoesFirst). The tester holds the phase at the opening, and
// the close stopped it, so the opening settles the issue's holder row as told: the opening's start
// of the implementer, which carries no phase work, is the one carrier of the opening's sentences.
// A move back then gives the implementer its phase. That phase start waits while the claim is
// stopped, and again after the opening's start ended the hold, while that start's task waits
// behind the operator's task; it never records itself first, which would finish the opening's
// start. The implementer is prompted with the operator's task, then with the task that names
// version 4 and carries today's open message, then with its phase work, and nothing more. A
// daemon restart while the phase start waits changes nothing.
func TestWorkHoldOpeningStartGoesBeforeAPhaseStartBehindAnOperatorsTask(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "no restart"
		if restart {
			name = "a daemon restart while the phase start waits"
		}
		t.Run(name, func(t *testing.T) {
			r := heldWithAnOperatorsTask(t, legionTree(phase.Testing, config.HoldWork), true)
			r.openedWithItsStartOnBackoff()
			if r.openingOwed() {
				t.Fatal("after the opening the holder's told row owes the opening, want it settled by the tester's own start")
			}
			work := r.movedBack()
			r.runOnce()
			if c := r.machine(claim.RoleImplementer).Claim(); !c.WorkHeld() {
				t.Fatalf("the phase start ended the hold (the implementer is %s by %q), want it waiting for the opening's start", c.State, c.SuspendedBy)
			}
			r.clock.advance(11 * time.Minute)
			r.drain()
			if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || c.Pending == nil || c.Pending.Task != heldOperatorTask {
				t.Fatalf("the implementer is %s by %q holding %+v, want the hold ended by the opening's start and the operator's task kept", c.State, c.SuspendedBy, c.Pending)
			}
			if got := r.startsSince(claim.RoleImplementer, 0); got != 2 {
				t.Fatalf("the outbox holds %d starts of the implementer, want the opening's start and the phase start waiting", got)
			}
			readyClaimAs(t, r.sup, r.token(claim.RoleImplementer), claim.RoleImplementer, "ses-implementer")
			opening := r.opening(4, 4) + "\n\n" + noPhaseOpeningWork
			r.wantPrompts("at its ready", heldOperatorTask)
			r.takeTheTask(claim.RoleImplementer)
			if restart {
				r.restart()
			}
			r.wantPrompts("after the operator's turn", heldOperatorTask, opening)
			r.takeTheTask(claim.RoleImplementer)
			r.wantPrompts("after the opening's turn", heldOperatorTask, opening, work)
			if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
				t.Fatalf("the outbox still holds %d starts of the implementer, want none", got)
			}
		})
	}
}

// The same order where the phase holder's told row owes the opening: the tester, the holder of the
// phase, has no claim and is owed the news of version 4 (withNews), so the opening leaves its told
// row owing the opening. The move back makes the implementer the holder, and each agent owns its
// own row: the opening's start of the implementer settles the implementer's row as told and gives
// the opening's sentences, with the news of version 4 after its work, once. The phase start's task
// after it carries neither.
func TestWorkHoldOpeningStartGoesBeforeAPhaseStartBehindAnOperatorsTaskWithTheNews(t *testing.T) {
	t.Parallel()
	r := heldWithAnOperatorsTask(t, legionTree(phase.Testing, config.HoldWork).withNews(), false)
	r.openedWithItsStartOnBackoff()
	if !r.openingOwed() {
		t.Fatal("after the opening the holder's told row owes no opening, want it owed to the holder owed news")
	}
	work := r.movedBack()
	r.runOnce()
	r.clock.advance(11 * time.Minute)
	r.drain()
	readyClaimAs(t, r.sup, r.token(claim.RoleImplementer), claim.RoleImplementer, "ses-implementer")
	r.wantPrompts("at its ready", heldOperatorTask)
	r.takeTheTask(claim.RoleImplementer)
	opening := r.opening(4, 4) + "\n\n" + noPhaseOpeningWork + "\n\n" + r.heldNews(phase.Implementing, 3, 4)
	r.wantPrompts("after the operator's turn", heldOperatorTask, opening)
	if r.openingOwed() {
		t.Fatal("the holder's told row still owes the opening once the opening's start gave its sentences")
	}
	r.takeTheTask(claim.RoleImplementer)
	r.wantPrompts("after the opening's turn", heldOperatorTask, opening, work)
	if prompts := r.conn(claim.RoleImplementer).Prompts(); strings.Contains(prompts[2].Message, r.openedMessage(4)) ||
		strings.Contains(prompts[2].Message, "The approved design of") {
		t.Fatalf("the phase work's prompt is %q, want no second opening and no second news", prompts[2].Message)
	}
}

// The opening's start of the implementer runs before the move back, so its first attempt ends the
// hold while the implementer holds no phase: it settles no holder row (settleHeldOpening), and the
// tester's told row still owes the opening, as the tester has no claim and is owed the news of
// version 4 (withNews). The move back then makes the implementer the holder, and the opening's
// start's retry settles the implementer's own row as told before it reads its news (startNewsOf,
// retriesItsStart). So the one task gives today's open message once, in the opening's sentences,
// with the news of version 4 after its work and no second gate sentence in front of that news.
func TestWorkHoldOpeningStartsRetryTellsTheOpeningOnceToAHolderOfANewPhase(t *testing.T) {
	t.Parallel()
	r := heldWithAnOperatorsTask(t, legionTree(phase.Testing, config.HoldWork).withNews(), false)
	r.approve(4, 12)
	r.runOnce()
	if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || c.LastStartRow == 0 {
		t.Fatalf("the implementer is %s by %q at start row %d, want the hold ended by the opening's start", c.State, c.SuspendedBy, c.LastStartRow)
	}
	if !r.openingOwed() {
		t.Fatal("after the opening's first attempt the holder's told row owes no opening, want it still owed: the implementer held no phase")
	}
	work := r.movedBack()
	readyClaimAs(t, r.sup, r.token(claim.RoleImplementer), claim.RoleImplementer, "ses-implementer")
	r.wantPrompts("at its ready", heldOperatorTask)
	r.takeTheTask(claim.RoleImplementer)
	opening := r.opening(4, 4) + "\n\n" + noPhaseOpeningWork + "\n\n" + r.heldNews(phase.Implementing, 3, 4)
	r.wantPrompts("after the operator's turn", heldOperatorTask, opening)
	if told := r.conn(claim.RoleImplementer).Prompts()[1].Message; strings.Count(told, r.openedMessage(4)) != 1 {
		t.Fatalf("the opening's task tells the gate's open message %d times, want once:\n%s", strings.Count(told, r.openedMessage(4)), told)
	}
	if r.openingOwed() {
		t.Fatal("the holder's told row still owes the opening once the opening's task told it")
	}
	r.takeTheTask(claim.RoleImplementer)
	r.wantPrompts("after the opening's turn", heldOperatorTask, opening, work)
}

// Where no start of the opening of the claim is queued — its stop was made after the opening read
// the claim and the fact that starts it has not been applied yet, or a newer stop or run undid that
// start; here its row is deleted — a phase start that carries no opening's sentences ends the hold
// over the operator's task itself, and takes the opening on (startOfAHeldClaim). It settles the
// told row of the implementer, the holder by then, as told (startNewsOf), and writes the opening's
// sentences on its own row, marked as a start that took them on (record.Store.TakeOnOpening), so
// the later attempt that delivers its task behind the operator's task gives them again. The
// implementer is prompted with the operator's task, and then with the phase work behind the
// opening's sentences, which say that the hold stopped its turn and carry the gate's open message
// once, with the news of version 4 after the work.
func TestWorkHoldPhaseStartWithNoOpeningStartQueuedGivesTheOpeningsSentences(t *testing.T) {
	t.Parallel()
	r := heldWithAnOperatorsTask(t, legionTree(phase.Testing, config.HoldWork).withNews(), false)
	r.openedWithItsStartOnBackoff()
	if _, err := r.pool.Exec(r.ctx, `delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = $2 and coalesce(payload->>'opening', '') <> ''`, r.tree.key, string(claim.RoleImplementer)); err != nil {
		t.Fatalf("delete the implementer's opening start: %v", err)
	}
	if !r.openingOwed() {
		t.Fatal("after the opening the holder's told row owes no opening, want it owed to the holder owed news")
	}
	work := r.movedBack()
	r.runOnce()
	r.clock.advance(11 * time.Minute)
	r.drain()
	if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || c.Pending == nil || c.Pending.Task != heldOperatorTask {
		t.Fatalf("the implementer is %s by %q holding %+v, want the hold ended and the operator's task kept", c.State, c.SuspendedBy, c.Pending)
	}
	if r.openingOwed() {
		t.Fatal("the phase start that ended the hold left the opening owed, want it settled as told: its task carries the opening's sentences")
	}
	waiting := r.startsOf(claim.RoleImplementer)
	if len(waiting) != 1 || !waiting[0].TookOpening || waiting[0].Opening == "" || supervise.OpeningWork(waiting[0].Task, waiting[0].Opening) != work {
		t.Fatalf("the implementer's starts behind the operator's task are %+v, want the phase start alone, carrying the opening's sentences in front of its work %q and marked as a start that took them on",
			waiting, work)
	}
	readyClaimAs(t, r.sup, r.token(claim.RoleImplementer), claim.RoleImplementer, "ses-implementer")
	r.wantPrompts("at its ready", heldOperatorTask)
	r.takeTheTask(claim.RoleImplementer)
	r.wantPrompts("after the operator's turn", heldOperatorTask, r.opening(4, 4)+"\n\n"+work+"\n\n"+r.heldNews(phase.Implementing, 3, 4))
	if told := r.conn(claim.RoleImplementer).Prompts()[1].Message; strings.Count(told, r.openedMessage(4)) != 1 {
		t.Fatalf("the phase start's task tells the gate's open message %d times, want once:\n%s", strings.Count(told, r.openedMessage(4)), told)
	}
	if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
		t.Fatalf("the outbox still holds %d starts of the implementer, want the phase start finished", got)
	}
}

// Spec step 7 ("the daemon starts each claim that the hold stopped"), for a claim whose start of the
// opening a move back of its issue overtakes before that start runs. The close stopped the
// reviewer, which holds its issue's phase, so the opening writes it a start that carries its
// phase's work behind the opening's sentences, and that start waits on its backoff. The reviewer
// then moves the issue back to implementing, and the move's start of the implementer takes the
// issue's pending phase start out (record.Store.EnqueueStart). Where no lane holds the reviewer's
// start, the move writes the reviewer a start of the opening that holds no phase in its place
// (keepOpening). Where a lane holds it, the move's start is written beside it, and the reviewer's
// start, which then serves a phase the issue has left, goes on at the phase fence as that same
// start (openingOfALeftPhase). Either way the reviewer is started once, with the opening's
// sentences in front of the work of a claim that holds no phase, and no start of it is left.
func TestWorkHoldOpeningStartsAClaimWhoseStartAMoveBackOvertook(t *testing.T) {
	t.Parallel()
	for _, leased := range []bool{false, true} {
		name := "no lane holds the opening's start"
		if leased {
			name = "a lane holds the opening's start"
		}
		t.Run(name, func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Reviewing, config.HoldWork))
			r.live(claim.RoleArchitect)
			r.released(claim.RoleReviewer)
			r.inTx(func(tx pgx.Tx) error {
				return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleReviewer, Claim: r.token(claim.RoleReviewer), Entry: 1})
			})
			r.close(4)
			r.drain()
			r.wantHeld(claim.RoleReviewer, 0, "after the close")

			r.approve(4, 12)
			later := r.clock.Now().Add(10 * time.Minute)
			lease := ""
			var leaseUntil *time.Time
			if leased {
				lease, leaseUntil = "a-lane", &later
			}
			if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2, lease_token = $3, lease_until = $4 where issue = $1
				and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $5`, r.tree.key, later, lease, leaseUntil,
				string(claim.RoleReviewer)); err != nil {
				t.Fatalf("put the reviewer's opening start on its backoff: %v", err)
			}
			r.apply("back", intake.BackwardMove{Issue: r.tree.key, Requester: claim.RoleReviewer, To: phase.Implementing,
				Reason: "the empty list is not covered"})
			reviewer := r.startsOf(claim.RoleReviewer)
			if len(reviewer) != 1 || reviewer[0].Opening == "" || (reviewer[0].Phase == phase.Reviewing) != leased {
				t.Fatalf("after the move back the reviewer's starts are %+v, want one start of the opening: the one the opening wrote where a lane holds it, else one that holds no phase",
					reviewer)
			}
			r.clock.advance(11 * time.Minute)
			r.drain()
			r.wantStarted(claim.RoleReviewer, 0, r.opening(4, 4)+"\n\n"+noPhaseOpeningWork)
			if got := r.startsSince(claim.RoleReviewer, 0); got != 0 {
				t.Fatalf("the outbox still holds %d starts of the reviewer, want none", got)
			}
		})
	}
}

// An operator's own resume of a claim the hold stopped overrides the hold (spec step 5), and a start
// written for work of its own still owes the claim that work. The opening writes the stopped
// implementer a start that carries its phase's work behind the opening's sentences, and that start
// waits on its backoff. An operator resumes the implementer, so the hold no longer holds it, and
// the operator's restart of its phase then takes that start's place, taking the opening on
// (record.Store.EnqueueStart's keepOpening). The restart's start meets a claim the hold no longer
// holds and continues no start of the opening, so it goes on as an ordinary start of its own work
// (openingTakenOff): the implementer is prompted once, with the restart's work and no opening's
// sentences, and no start of it is left.
func TestWorkHoldStartThatTookTheOpeningOnGivesItsOwnWorkToAClaimAnOperatorResumed(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer, Claim: r.token(claim.RoleImplementer), Entry: 1})
	})
	r.close(4)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 0, "after the close")

	r.approve(4, 12)
	r.startOnBackoff(claim.RoleImplementer)
	r.handle(claim.RoleImplementer, supervise.RequestResume{Claim: r.token(claim.RoleImplementer), By: supervise.SuspendedByOperator})
	if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() {
		t.Fatalf("after the operator's resume the implementer is %s by %q, want the hold no longer holding it", c.State, c.SuspendedBy)
	}
	r.apply("restart", intake.RestartPhase{Issue: r.tree.key, Role: claim.RoleImplementer})
	restart := r.startsOf(claim.RoleImplementer)
	if len(restart) != 1 || !restart[0].TookOpening || !strings.Contains(restart[0].Task, "the operator retried this phase's worker") {
		t.Fatalf("after the restart the implementer's starts are %+v, want the restart's start alone, in the opening's start's place, with the opening taken on",
			restart)
	}
	work := supervise.OpeningWork(restart[0].Task, restart[0].Opening)
	r.clock.advance(11 * time.Minute)
	r.drain()
	readyClaimAs(t, r.sup, r.token(claim.RoleImplementer), claim.RoleImplementer, "ses-implementer")
	r.wantPrompts("at its ready", work)
	if told := r.conn(claim.RoleImplementer).Prompts()[0].Message; strings.Contains(told, "The work hold stopped your turn.") {
		t.Fatalf("the implementer the operator resumed was told that the hold stopped its turn:\n%s", told)
	}
	if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
		t.Fatalf("the outbox still holds %d starts of the implementer, want the restart's start finished", got)
	}
}

// actBeforeHoldRead is the runner's record store with act run once, armed, right before the next
// read of a tree's record of its work hold (record.Store.TreeWorkHold). Every other call goes
// straight to the store.
type actBeforeHoldRead struct {
	record.Store
	armed *atomic.Bool
	act   func()
}

func (s actBeforeHoldRead) TreeWorkHold(ctx context.Context, tx pgx.Tx, tree string) (*record.WorkHold, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.act()
	}
	return s.Store.TreeWorkHold(ctx, tx, tree)
}

// A start that took the work hold's opening on asks once, on one read of the claim before its
// news, whether it goes on as a start of the opening (openingGoesOn), and both steps that read that
// answer decide on it (openingTakenOff, openingStartFindsNoHold). The opening writes the stopped
// implementer a start that carries its phase's work behind the opening's sentences, and that start
// waits on its backoff. The operator's restart of the phase takes that start's place while the
// hold still holds the implementer, and takes the opening on (record.Store.EnqueueStart's
// keepOpening). The restart's start reads the claim held, so it keeps the opening's sentences. An
// operator then resumes the implementer while that start reads its news, right before the start
// reads its tree's record of the work hold (settleHeldOpening). The start goes on by its one
// answer: the implementer is given the restart's work behind the opening's sentences, is prompted
// with that whole task once at its ready, and no start of it is left. A second read of the claim
// after the news would find the hold no longer holding it, and the start would finish without
// acting, its work lost.
func TestWorkHoldStartThatTookTheOpeningOnKeepsItsWorkWhenAnOperatorResumesDuringItsNews(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer, Claim: r.token(claim.RoleImplementer), Entry: 1})
	})
	r.close(4)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 0, "after the close")

	r.approve(4, 12)
	r.startOnBackoff(claim.RoleImplementer)
	r.apply("restart", intake.RestartPhase{Issue: r.tree.key, Role: claim.RoleImplementer})
	restart := r.startsOf(claim.RoleImplementer)
	if len(restart) != 1 || !restart[0].TookOpening || !strings.Contains(restart[0].Task, "the operator retried this phase's worker") {
		t.Fatalf("after the restart the implementer's starts are %+v, want the restart's start alone, in the opening's start's place, with the opening taken on",
			restart)
	}
	work := supervise.OpeningWork(restart[0].Task, restart[0].Opening)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 0, "with the restart's start on its backoff")

	token := r.token(claim.RoleImplementer)
	armed := &atomic.Bool{}
	armed.Store(true)
	r.runner.records = actBeforeHoldRead{Store: r.records, armed: armed, act: func() {
		r.handle(claim.RoleImplementer, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
	}}
	r.clock.advance(2 * time.Minute)
	r.runOnce()
	if armed.Load() {
		t.Fatal("the restart's start read no work hold record of its tree, so the operator never resumed the implementer")
	}
	if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || c.Pending == nil || c.Pending.Opening == "" || c.Pending.Task != r.opening(4, 4)+"\n\n"+work {
		t.Fatalf("after the restart's start the implementer is %s by %q holding %+v, want the hold ended by the operator's resume and the restart's work given behind the opening's sentences",
			c.State, c.SuspendedBy, c.Pending)
	}
	if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
		t.Fatalf("the outbox still holds %d starts of the implementer, want the restart's start finished", got)
	}
	readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
	r.wantPrompts("at its ready", r.opening(4, 4)+"\n\n"+work)
}

// The opening's own start of a claim the hold stopped is written for no work of its own, so it
// reads the claim once, after its news (openingGoesOn), and a start that took the opening on alone
// decides on its one read before its news (openingTakenOff). The opening writes the stopped
// implementer a start that carries its phase's work behind the opening's sentences, and that start
// waits on its backoff. An operator resumes the implementer while that start reads its news, right
// before the start reads its tree's record of the work hold (settleHeldOpening). An operator's act
// overrides the hold, so the claim the operator took over is owed no task of the opening: the
// start's read after its news finds the hold no longer holding the implementer, and the row
// finishes without acting (openingStartFindsNoHold). The implementer holds no task of the opening,
// is prompted with nothing at its ready, and no start of it is left. A start that decided on its
// read before its news would give the worker the operator resumed a second task, "The work hold
// stopped your turn." in front of its phase's work.
func TestWorkHoldOpeningStartGivesNoSecondTaskWhenAnOperatorResumesDuringItsNews(t *testing.T) {
	t.Parallel()
	r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
	r.live(claim.RoleArchitect)
	r.released(claim.RoleImplementer)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer, Claim: r.token(claim.RoleImplementer), Entry: 1})
	})
	r.close(4)
	r.drain()
	r.wantHeld(claim.RoleImplementer, 0, "after the close")

	r.approve(4, 12)
	r.startOnBackoff(claim.RoleImplementer)
	opening := r.startsOf(claim.RoleImplementer)
	if len(opening) != 1 || opening[0].Opening == "" || opening[0].TookOpening || opening[0].Phase != phase.Implementing {
		t.Fatalf("after the approval the implementer's starts are %+v, want the opening's start alone, of its phase, with the opening's sentences it was written with",
			opening)
	}
	r.drain()
	r.wantHeld(claim.RoleImplementer, 0, "with the opening's start on its backoff")

	token := r.token(claim.RoleImplementer)
	armed := &atomic.Bool{}
	armed.Store(true)
	r.runner.records = actBeforeHoldRead{Store: r.records, armed: armed, act: func() {
		r.handle(claim.RoleImplementer, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
	}}
	r.clock.advance(2 * time.Minute)
	r.runOnce()
	if armed.Load() {
		t.Fatal("the opening's start read no work hold record of its tree, so the operator never resumed the implementer")
	}
	if c := r.machine(claim.RoleImplementer).Claim(); c.WorkHeld() || (c.Pending != nil && c.Pending.Opening != "") {
		t.Fatalf("after the opening's start the implementer is %s by %q holding %+v, want the hold ended by the operator's resume and no task of the opening",
			c.State, c.SuspendedBy, c.Pending)
	}
	if got := r.startsSince(claim.RoleImplementer, 0); got != 0 {
		t.Fatalf("the outbox still holds %d starts of the implementer, want the opening's start finished", got)
	}
	readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
	r.wantPrompts("at its ready")
}

// H14, check a3d61f8e: a hook prompt the work hold kept past its hour reaches a worker whose
// opening gives it an operator's task first. The close stopped the implementer while it kept an
// operator's task, and a hook prompt for its role is queued during the hold, which lasts more than
// the hour such a prompt waits for a session of its role (keptRoleMessageHoldBound). The opening's
// start ends the hold, and the claim takes the operator's task first while that start, whose own
// task waits behind it, stays queued (supervise.Machine.EndHold): the claim is not held, its
// pending task carries no opening's sentences, and its last ready predates the prompt's row. The
// row still waits, as a claim the opening started whose first turn has not taken its first task
// counts as a start that is coming (wakeComing), and once a session holds the role the prompt is
// delivered, once: no hook-prompt-undelivered notice, and no message on the issue names it.
func TestWorkHoldKeepsAHookPromptPastItsHourWhileTheOpeningGivesTheOperatorsTaskFirst(t *testing.T) {
	t.Parallel()
	r := heldWithAnOperatorsTask(t, legionTree(phase.Testing, config.HoldWork), false)
	token := r.token(claim.RoleImplementer)
	r.publisher.setAbsent(notify.RoleTopicPrefix + string(token))
	r.enqueue(firedHook)
	r.drain()
	if got := r.rows(record.OutboxKindHookPrompt, "", ""); got != 1 {
		t.Fatalf("the hook prompt ran with the role held (%d rows left), want it waiting for the opening", got)
	}
	var made time.Time
	if err := r.pool.QueryRow(r.ctx, `select created_at from outbox where issue = $1 and kind = $2`, r.tree.key,
		string(record.OutboxKindHookPrompt)).Scan(&made); err != nil {
		t.Fatalf("read when the hook prompt's row was made: %v", err)
	}
	r.clock.advance(keptRoleMessageHoldBound + time.Minute)
	r.drain()
	if got := r.rows(record.OutboxKindHookPrompt, "", ""); got != 1 {
		t.Fatalf("the hook prompt's row ended past its hour with the role held (%d rows left), want it waiting for the opening", got)
	}

	r.approve(4, 12)
	r.drain()
	c := r.machine(claim.RoleImplementer).Claim()
	if c.WorkHeld() || !supervise.KeptOperatorTask(c.Pending) || c.Pending.Task != heldOperatorTask || c.Pending.Opening != "" {
		t.Fatalf("after the opening the implementer is %s by %q holding %+v, want the hold ended and the operator's task first, with no opening's sentences",
			c.State, c.SuspendedBy, c.Pending)
	}
	if !c.LastReady.Before(made) {
		t.Fatalf("the implementer's last ready is %s, want it before the hook prompt's row was made at %s", c.LastReady, made)
	}
	if got := r.startsSince(claim.RoleImplementer, 0); got != 1 {
		t.Fatalf("after the opening the outbox holds %d starts of the implementer, want the opening's start waiting behind the operator's task", got)
	}
	if got := r.rows(record.OutboxKindHookPrompt, "", ""); got != 1 {
		t.Fatalf("the hook prompt's row ended past its hour once the opening gave the operator's task first (%d rows left, the architect told %q), want it waiting for the session",
			got, undeliveredNotices(t, r.pool, r.publisher))
	}

	readyClaimAs(t, r.sup, token, claim.RoleImplementer, "ses-implementer")
	r.publisher.setAbsent()
	r.wantPrompts("at its ready", heldOperatorTask)
	if got := r.published(claim.RoleImplementer); len(got) != 2 || got[0] != r.workerClose(4) || got[1] != firedHook.Message(r.tree.key) {
		t.Fatalf("the implementer was told %q, want the close message and, once a session held its role, the hook's prompt once", got)
	}
	if got := r.rows(record.OutboxKindHookPrompt, "", ""); got != 0 {
		t.Fatalf("the hook prompt's row is still queued (%d rows) after its delivery", got)
	}
	if notices := undeliveredNotices(t, r.pool, r.publisher); len(notices) != 0 {
		t.Fatalf("the architect was told of undelivered hook prompts %q, want none", notices)
	}
	for _, body := range issueMessages(t, r.pool) {
		if strings.Contains(body, firedHook.Prompt) {
			t.Fatalf("the issue holds a message naming the hook prompt as undelivered:\n%s", body)
		}
	}
	r.takeTheTask(claim.RoleImplementer)
	r.wantPrompts("after the operator's turn", heldOperatorTask, r.opening(4, 4)+"\n\n"+noPhaseOpeningWork)
}

// releasedMember creates role's claim of issue, a member of the root's tree, as an idle release
// leaves it: suspended with the source `released`, its session intact. It answers the claim's
// token.
func (r *workHoldRig) releasedMember(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token := r.tokenOf(issue, role)
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	session := "ses-" + issue + "-" + string(role)
	if _, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: r.tokenProject, Tree: r.tree.key, Issue: issue, Role: role,
		Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: session, SessionFile: "/tmp/" + session + ".jsonl"}, ""); err != nil {
		r.t.Fatalf("create the %s's claim of %s: %v", role, issue, err)
	}
	return token
}

// wantSuspendedBy is the claim token suspended by by, in its machine and in the store, holding no
// task and its agent never started: the hold's own stop of a released worker keeps none, and the
// daemon's suspension retires the task of the phase it ends.
func (r *workHoldRig) wantSuspendedBy(token claim.Token, by supervise.SuspendSource, when string) {
	r.t.Helper()
	machine, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("%s: no machine for %s", when, token)
	}
	c := machine.Claim()
	if c.State != supervise.StateSuspended || c.SuspendedBy != by || c.WorkHeld() != (by == supervise.SuspendedByHold) {
		r.t.Fatalf("%s %s is %s by %q, held by the hold %v, want it suspended by %q", when, token, c.State, c.SuspendedBy, c.WorkHeld(), by)
	}
	if state, stored := r.storedStateOf(token); state != supervise.StateSuspended || stored != by {
		r.t.Fatalf("%s %s is stored %s by %q, want it suspended by %q", when, token, state, stored, by)
	}
	if c.Pending != nil {
		r.t.Fatalf("%s %s holds %+v, want no task", when, token, c.Pending)
	}
	if got := len(launchesOf(r.rt, token)); got != 0 {
		r.t.Fatalf("%s the runtime started %s %d times, want none", when, token, got)
	}
}

// sentToClaim is how many rows the outbox holds for issue above row since that start role's claim
// or message it: the starts and the tasks the opening sends a claim, and its messages.
func (r *workHoldRig) sentToClaim(issue string, role claim.Role, since int64) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and id > $2 and
		((kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $3) or (kind = 'role_message' and payload->>'role' = $4))`,
		issue, since, string(role), string(r.tokenOf(issue, role))).Scan(&n); err != nil {
		r.t.Fatalf("count the rows sent to the %s's claim of %s: %v", role, issue, err)
	}
	return n
}

// H27: a member of a held tree that a person moves out of the workflow, to the
// backlog, the icebox or triage, is taken over by the daemon's own suspension. The close stopped
// a phase worker of the member, so its claim stands suspended by the hold. The move is the real
// Dispatch fact, so the engine's leave writes the daemon's suspend row for the claim, and the
// outbox runs it: the claim is suspended by the daemon, not by the hold. The gate's opening then
// sends that claim no start, no task and no message, and still starts the claim the hold stopped
// of the root, which stayed.
func TestWorkHoldGivesWayToTheDaemonsSuspensionOfAMemberMovedOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run(status, func(t *testing.T) {
			r := newWorkHoldRig(t, legionTree(phase.Implementing, config.HoldWork))
			r.live(claim.RoleArchitect)
			r.released(claim.RoleTester)
			parent := r.tree.key
			putOutboxIssue(t, r.pool, r.records, record.Issue{Key: ownersChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: r.tree.project, Tree: r.tree.key, Parent: &parent, Title: "a child whose worker the hold stops", Phase: phase.Implementing,
				Generation: 1, Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: "V",
				LastDispatchSeq: 3})
			holdSlot(t, r.pool, ownersChild)
			worker := r.releasedMember(ownersChild, claim.RoleImplementer)

			r.close(4)
			r.drain()
			r.wantHeld(claim.RoleTester, 0, "after the close")
			r.wantSuspendedBy(worker, supervise.SuspendedByHold, "after the close")

			r.apply("child-"+status, intake.DispatchIssue{Key: ownersChild, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated",
				Status: status, Title: "a child whose worker the hold stops", Parent: r.tree.key, Rank: "V"})
			var suspends []record.SuperviseRequest
			for _, request := range startRequestsOf(t, r.pool, ownersChild, "suspend") {
				if request.Role == claim.RoleImplementer {
					suspends = append(suspends, request)
				}
			}
			if len(suspends) != 1 || suspends[0].SuspendedBy == supervise.SuspendedByHold || suspends[0].Reason != ownersChild+" is "+status {
				t.Fatalf("the move to %s wrote the implementer's suspend rows %+v, want one by the daemon for %q", status, suspends, ownersChild+" is "+status)
			}
			r.drain()
			r.wantSuspendedBy(worker, supervise.SuspendedByDaemon, "after the move to "+status)

			opened := r.newestRow()
			r.approve(4, 12)
			if sent := r.sentToClaim(ownersChild, claim.RoleImplementer, opened); sent != 0 {
				t.Fatalf("the opening queued %d starts or messages for the claim the daemon suspended, want none", sent)
			}
			r.drain()
			r.wantStarted(claim.RoleTester, 0, r.opening(4, 4)+"\n\n"+"The issue's other roles may ask you questions.")
			r.wantSuspendedBy(worker, supervise.SuspendedByDaemon, "after the opening")
			topic := notify.RoleTopicPrefix + string(worker)
			_, delivered := r.publisher.snapshot()
			for _, publish := range delivered {
				if publish.topic == topic {
					t.Fatalf("the opening sent the claim the daemon suspended the message %q, want none", publish.message)
				}
			}
		})
	}
}

// A held task (task_held) and the work hold are separate holds; neither releases the other.
//  1. Retrying a held task (intake.RetryOrEscalate) while the work hold stands clears task_held
//     and queues its worker's start, but the tree's work hold stays standing and the start waits
//     at startWaitsForTheHold until the gate opens.
//  2. Opening the work hold while a task is held by task_held starts the running task on its own
//     branch and leaves the held task in TaskHeld, giving its worker only a no-phase opening start.
func TestWorkHoldAndHeldTaskNeverReleaseEachOther(t *testing.T) {
	t.Parallel()
	const wantBranch = "legion/LEGION-208.b"
	setup := func(t *testing.T) *workHoldRig {
		t.Helper()
		r := newWorkHoldRig(t, legionTree(phase.Testing, config.HoldWork))
		r.live(claim.RoleArchitect)
		r.released(claim.RoleImplementer)
		r.released(claim.RoleTester)
		r.inTx(func(tx pgx.Tx) error {
			version := record.PlanVersion{Issue: r.tree.key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: r.clock.Now()}
			tasks := []record.PlanTask{
				{Issue: r.tree.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Implement task a.", State: record.TaskWaiting},
				{Issue: r.tree.key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test task b.", State: record.TaskWaiting},
				{Issue: r.tree.key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Review task c.", Needs: []string{"a", "b"}, State: record.TaskWaiting},
			}
			steps := []record.PlanStep{
				{Issue: r.tree.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: "implementer"},
				{Issue: r.tree.key, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleTester), Type: "testing", Agent: "tester"},
				{Issue: r.tree.key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RoleReviewer), Type: "review", Agent: "reviewer"},
			}
			if err := r.records.PutPlan(r.ctx, tx, version, tasks, steps); err != nil {
				return err
			}
			for _, id := range []string{"a", "b"} {
				if _, err := r.records.AssignTaskBranch(r.ctx, tx, r.tree.key, 1, id); err != nil {
					return err
				}
				if err := r.records.MoveTask(r.ctx, tx, r.tree.key, 1, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
					return err
				}
			}
			if err := r.records.HoldTask(r.ctx, tx, r.tree.key, 1, "a", record.HoldEscalated); err != nil {
				return err
			}
			if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleImplementer, Claim: r.token(claim.RoleImplementer),
				StepTask: "a", StepPlace: 1, Entry: 1}); err != nil {
				return err
			}
			return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: r.tree.key, Role: claim.RoleTester, Claim: r.token(claim.RoleTester),
				StepTask: "b", StepPlace: 1, Entry: 1})
		})
		r.close(4)
		r.drain()
		r.wantHeld(claim.RoleImplementer, 0, "after the close")
		r.wantHeld(claim.RoleTester, 0, "after the close")
		return r
	}

	t.Run("retrying a held task leaves the work hold standing", func(t *testing.T) {
		r := setup(t)
		r.apply("retry-a", intake.RetryOrEscalate{Issue: r.tree.key, Decision: intake.RetryDecision, Task: "a"})
		r.drain()
		var hold *record.WorkHold
		var plan *record.StoredPlan
		r.inTx(func(tx pgx.Tx) error {
			var err error
			if hold, err = r.records.TreeWorkHold(r.ctx, tx, r.tree.key); err != nil {
				return err
			}
			plan, err = r.records.Plan(r.ctx, tx, r.tree.key, 1)
			return err
		})
		if hold == nil || !hold.Standing() {
			t.Fatalf("work hold after retrying held task a = %+v, want it still standing", hold)
		}
		if taskA, _ := plan.TaskOf("a"); taskA.State != record.TaskRunning {
			t.Fatalf("task a after retry = %s, want running", taskA.State)
		}
		r.wantHeld(claim.RoleImplementer, 0, "after retrying task a while the work hold stands")
		r.wantHeld(claim.RoleTester, 0, "after retrying task a while the work hold stands")
	})

	t.Run("opening the work hold leaves task_held held", func(t *testing.T) {
		r := setup(t)
		r.approve(4, 12)
		r.drain()
		var hold *record.WorkHold
		var plan *record.StoredPlan
		r.inTx(func(tx pgx.Tx) error {
			var err error
			if hold, err = r.records.TreeWorkHold(r.ctx, tx, r.tree.key); err != nil {
				return err
			}
			plan, err = r.records.Plan(r.ctx, tx, r.tree.key, 1)
			return err
		})
		if hold != nil && hold.Standing() {
			t.Fatalf("work hold after approval = %+v, want it ended", hold)
		}
		if taskA, _ := plan.TaskOf("a"); taskA.State != record.TaskHeld || taskA.HoldReason != record.HoldEscalated {
			t.Fatalf("task a after the work hold opened = %s (%q), want held (%q)", taskA.State, taskA.HoldReason, record.HoldEscalated)
		}
		if p := r.machine(claim.RoleTester).Claim().Pending; p == nil || p.PlanTask != "b" || p.Branch != wantBranch ||
			!strings.HasPrefix(p.Task, r.opening(4, 4)+"\n\n") {
			t.Fatalf("tester's pending delivery after opening = %+v, want PlanTask \"b\", Branch %q behind the opening", p, wantBranch)
		}
		if p := r.machine(claim.RoleImplementer).Claim().Pending; p == nil || p.Phase != "" ||
			p.Task != r.opening(4, 4)+"\n\n"+noPhaseOpeningWork {
			t.Fatalf("implementer's pending delivery after opening = %+v, want the no-phase opening start alone", p)
		}
	})
}
