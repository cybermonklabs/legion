package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const mainPathProject = "LEGION"

const (
	mainPathRoot = "LEGION-451"
	mainPathAsk  = "ask-1"
)

type rootHearsCall struct {
	claim    claim.Token
	delivery supervise.Delivery
	hears    bool
}

type rootHearsCalls struct {
	mu    sync.Mutex
	calls []rootHearsCall
}

func (a *rootHearsCalls) wrap(answer func(context.Context, supervise.Claim, supervise.Delivery) (bool, error)) func(context.Context, supervise.Claim, supervise.Delivery) (bool, error) {
	return func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		hears, err := answer(ctx, c, d)
		if err != nil {
			return hears, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.calls = append(a.calls, rootHearsCall{claim: c.Token, delivery: d, hears: hears})
		return hears, nil
	}
}

func (a *rootHearsCalls) about(id string) []rootHearsCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	var asked []rootHearsCall
	for _, call := range a.calls {
		if call.delivery.ID == id {
			asked = append(asked, call)
		}
	}
	return asked
}

func (a *rootHearsCalls) all() []rootHearsCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]rootHearsCall(nil), a.calls...)
}

type mainPathRig struct {
	t         *testing.T
	ctx       context.Context
	key       string
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	trees     *store.Store
	sup       *supervisor
	runner    *outbox
	conn      *fake.Conn
	token     claim.Token
	asked     *rootHearsCalls
	ran       int64
	seq       int64
	tick      int
}

func newMainPathRig(t *testing.T, wired bool) *mainPathRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: mainPathProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, mainPathProject, quietLogger())
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	trees := outboxTreeStore(t, pool, mainPathRoot)
	sup.deps.Store = keptClaimStore{Store: trees}
	asked := &rootHearsCalls{}
	if wired {
		sup.deps.RootHears = asked.wrap((&workflowRuntime{pool: pool, records: records}).rootHears)
	}
	sup.deps.RootTask = (&workflowRuntime{pool: pool, records: records, gatedSteps: config.DesignGateRootIssues.Steps()}).rootTask
	conn := fake.NewConn()
	token := mustClaimToken(t, mainPathRoot, claim.RoleArchitect)
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	return &mainPathRig{
		t: t, ctx: ctx, key: mainPathRoot, pool: pool, records: records, engine: engine, admission: admission,
		trees: trees, sup: sup, conn: conn, token: token, asked: asked, seq: 10,
		runner: &outbox{
			log: quietLogger(), pool: pool, dispatchProject: mainPathProject, records: records, supervisor: sup,
			notices: &outboxPublisher{}, handlers: []intake.Handler{engine, admission},
			tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
			acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + mainPathRoot}, nil
			}},
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		},
	}
}

func (r *mainPathRig) waitingRoot() record.Issue {
	return record.Issue{Key: r.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: mainPathProject, Tree: r.key, Title: "root", Phase: phase.Admitted, Generation: 1,
		Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 5}
}

func (r *mainPathRig) put(issue record.Issue) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, issue)
}

func (r *mainPathRig) issue() record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.pool, r.key)
	if got == nil {
		r.t.Fatalf("%s is not recorded", r.key)
	}
	return *got
}

func (r *mainPathRig) nextSeq() int64 {
	r.seq++
	return r.seq
}

func (r *mainPathRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	applyFact(r.t, r.pool, "test", id, fact, r.engine, r.admission)
}

func (r *mainPathRig) admitPass() {
	r.t.Helper()
	r.tick++
	r.apply(fmt.Sprintf("tick-%d", r.tick), intake.ControllerTick{})
}

func (r *mainPathRig) decide(ask string) string {
	r.t.Helper()
	ref := fmt.Sprintf("dispatch://%s/ask/%s", r.key, ask)
	r.apply("ask-answered:"+ask, intake.DispatchAskClosed{Key: r.key, Ask: ask, Kind: record.AskQuestion, State: "answered",
		Actor: alice, Mark: record.EventMark{Seq: r.nextSeq()}})
	kept := keptDecisions(r.t, r.pool, r.records, r.key)
	if len(kept) != 1 || kept[0].Ref != ref {
		r.t.Fatalf("kept after a person answered %s = %#v, want the one decision kept for %s's next start", ask, kept, r.key)
	}
	return ref
}

// answerInBacklog applies a person's answer on an ask of the root while it is in backlog. The daemon keeps
// no copy of it: Dispatch keeps it for the root's next architect, which reads it there.
func (r *mainPathRig) answerInBacklog(ask string) {
	r.t.Helper()
	r.apply("ask-answered:"+ask, intake.DispatchAskClosed{Key: r.key, Ask: ask, Kind: record.AskQuestion, State: "answered",
		Actor: alice, Mark: record.EventMark{Seq: r.nextSeq()}})
	if kept := keptDecisions(r.t, r.pool, r.records, r.key); len(kept) != 0 {
		r.t.Fatalf("kept after a person answered %s on the root in backlog = %#v, want no decision kept", ask, kept)
	}
}

// rootMoved applies a move of the root to status as the issue worker does: with the move its event
// shows, and the read of the root's event log since the last event its record took, which found no
// verified close. A root that has begun work waits for that read.
func (r *mainPathRig) rootMoved(id, status string) {
	r.t.Helper()
	seq := r.nextSeq()
	r.apply(id, intake.DispatchIssue{Key: r.key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
		Status: status, StatusChanged: true, Title: "root", Rank: "A", HandedOver: true,
		TaskRootHistory: &intake.TaskRootHistoryRead{After: r.issue().LastDispatchSeq, Through: seq}})
}

func (r *mainPathRig) park() {
	r.t.Helper()
	r.rootMoved("backlog", "backlog")
	if got := r.issue(); got.Status != "backlog" || !got.Lingers() {
		r.t.Fatalf("the parked root = %+v, want it out of the workflow with its tree lingering", got)
	}
}

func (r *mainPathRig) handBack() {
	r.t.Helper()
	before := r.issue().Generation
	r.rootMoved("todo-again", "todo")
	got := r.issue()
	if got.Generation != before+1 || got.Status != "in_progress" || got.Lingers() {
		r.t.Fatalf("the re-admitted root = %+v, want generation %d running again", got, before+1)
	}
}

func (r *mainPathRig) runStarts() {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect' and id > $2 order by id`,
		r.key, r.ran)
	if err != nil {
		r.t.Fatalf("read the architect's start rows: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		r.t.Fatalf("scan the architect's start rows: %v", err)
	}
	if len(queued) == 0 {
		r.t.Fatalf("no architect start row of %s past row %d: the path queued none", r.key, r.ran)
	}
	for _, row := range queued {
		row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
		switch err := r.runner.execute(r.ctx, row); {
		case errors.Is(err, wait.ErrWaiting):
			r.waitMachine()
			continue
		case err != nil:
			r.t.Fatalf("run the architect start row %d: %v", row.ID, err)
		}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.FinishOutbox(r.ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			r.t.Fatalf("finish the architect start row %d: %v", row.ID, err)
		}
		r.ran = row.ID
		r.waitMachine()
	}
}

func (r *mainPathRig) runSuspend() {
	r.t.Helper()
	var row record.OutboxRow
	if err := r.pool.QueryRow(r.ctx, `select id, kind, issue, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session' and payload->>'role' = 'architect' order by id desc limit 1`,
		r.key).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		r.t.Fatalf("read the architect's suspend row: %v", err)
	}
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	if err := r.runner.execute(r.ctx, row); err != nil {
		r.t.Fatalf("run the architect suspend row %d: %v", row.ID, err)
	}
	r.waitMachine()
	if got := r.machine().Claim().State; got != supervise.StateQueued {
		r.t.Fatalf("the architect after its tree's suspend = %s, want %s", got, supervise.StateQueued)
	}
}

func (r *mainPathRig) machine() *supervise.Machine {
	r.t.Helper()
	machine, found := r.sup.Machine(r.token)
	if !found {
		r.t.Fatalf("%s has no architect claim", r.key)
	}
	return machine
}

func (r *mainPathRig) launchArchitect() {
	r.t.Helper()
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.key, Issue: r.key,
		Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		r.t.Fatalf("create the architect claim: %v", err)
	}
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token}); err != nil {
		r.t.Fatalf("spawn the architect: %v", err)
	}
	r.bringUp()
}

func (r *mainPathRig) bringUp() {
	r.t.Helper()
	machine := r.machine()
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.token, Generation: launch},
		supervise.RequestRegister{Claim: r.token, Generation: launch, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: r.token, Generation: launch, Session: "ses-architect"},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for the architect: %v", ev, err)
		}
	}
	r.waitMachine()
	if got := machine.Claim().State; !supervise.SaidReady(got) {
		r.t.Fatalf("the architect after its ready = %s, want a claim that can be prompted", got)
	}
}

func (r *mainPathRig) takeTheTask() {
	r.t.Helper()
	machine := r.machine()
	pending := machine.Claim().Pending
	if pending == nil {
		return
	}
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token, DeliveryID: pending.ID},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: pending.ID, AgentInvoked: true},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for the architect: %v", ev, err)
		}
	}
	r.waitMachine()
	if got := machine.Claim().Pending; got != nil {
		r.t.Fatalf("the architect holds %#v after the turn its task ran, want the task retired", got)
	}
}

func (r *mainPathRig) recordClaim() {
	r.t.Helper()
	if _, err := r.trees.PutClaim(r.ctx, r.machine().Claim()); err != nil {
		r.t.Fatalf("persist the architect claim: %v", err)
	}
}

func (r *mainPathRig) waitMachine() {
	r.t.Helper()
	if machine, found := r.sup.Machine(r.token); found {
		testwait.Returns(r.t, "the architect's machine's decisions in flight to end", machine.Wait)
	}
}

func (r *mainPathRig) prompts() []fake.Prompt { return r.conn.Prompts() }

type mainPath struct {
	name string
	run  func(r *mainPathRig) string
}

var mainPaths = []mainPath{
	{"a fresh admission's start reaches the architect it launches", freshAdmissionPath},
	{"a re-admission's start reaches the architect it resumes", readmissionPath},
	{"an answered root's resume reaches its live architect", answeredResumePath},
	{"a person's act already in the record resumes the architect in place", toldInPlacePath},
}

func freshAdmissionPath(r *mainPathRig) string {
	r.put(r.waitingRoot())
	ref := r.decide(mainPathAsk)
	r.admitPass()
	if got := r.issue(); got.Status != "in_progress" || got.Generation != 1 {
		r.t.Fatalf("the admitted root = %+v, want generation 1 running", got)
	}
	r.runStarts()
	if pending := r.machine().Claim().Pending; pending == nil || !strings.Contains(pending.Task, ref) {
		r.t.Fatalf("the architect's pending task = %#v, want the start's task naming %s", pending, ref)
	}
	r.bringUp()
	return ref
}

// readmittedMainPathTask is the first task of LEGION-451's architect once a person's todo re-admits
// the root from backlog at generation 2, after the architect took generation 1's task.
const readmittedMainPathTask = "LEGION-451 is yours and its tree ran at an earlier generation and is open again at generation 2, " +
	"holding an admission slot. Re-admission cleared the old generation and its design gate with it. " +
	"Take it up in this turn, as your role says: claim it in Dispatch, then request approval of its primary document in Dispatch again. " +
	"Dispatch reads that approval itself, so there is nothing to register. Decompose nothing anew. " +
	"Its own first phase starts only once its design gate opens again. " +
	"Read the tree's questions, answers and approvals in Dispatch before continuing."

func readmissionPath(r *mainPathRig) string {
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	r.takeTheTask()
	r.park()
	r.runSuspend()
	r.answerInBacklog(mainPathAsk)
	r.handBack()
	r.runStarts()
	if pending := r.machine().Claim().Pending; pending == nil || pending.Task != readmittedMainPathTask {
		r.t.Fatalf("the resumed architect's pending task = %#v, want the re-admission's task %q", pending, readmittedMainPathTask)
	}
	r.bringUp()
	return readmittedMainPathTask
}

func answeredResumePath(r *mainPathRig) string {
	root := r.waitingRoot()
	root.Status, root.Phase = "in_progress", phase.AwaitingPerson
	root.Awaiting = &record.Awaiting{Ask: mainPathAsk, Since: record.EventMark{Seq: 10}}
	r.put(root)
	r.launchArchitect()
	r.recordClaim()
	r.apply("ask-answered", intake.DispatchAskClosed{Key: r.key, Ask: mainPathAsk, Kind: record.AskQuestion, State: "answered",
		Actor: alice, Mark: record.EventMark{Seq: r.nextSeq()}})
	got := r.issue()
	if got.Phase != phase.Admitted || got.Status != "in_progress" || got.Awaiting != nil || got.HandoutSeq == 0 {
		r.t.Fatalf("the resumed root = %+v, want it admitted and running again on the resume's handout", got)
	}
	r.runStarts()
	return fmt.Sprintf("A person answered your ask %s on %s", mainPathAsk, r.key)
}

func toldInPlacePath(r *mainPathRig) string {
	const child = "LEGION-452"
	r.put(r.waitingRoot())
	parent := r.key
	r.put(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: mainPathProject, Tree: r.key, Parent: &parent, Title: "child", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 5})
	r.admitPass()
	r.runStarts()
	r.bringUp()
	r.takeTheTask()
	r.recordClaim()
	for _, ask := range []string{"ask-a", "ask-b"} {
		r.apply("opened:"+ask, intake.DispatchAskOpened{Key: r.key, Ask: ask, Kind: record.AskQuestion,
			AuthorSession: "ses-architect", Mark: record.EventMark{Seq: r.nextSeq()}})
	}
	r.apply("replied:ask-a", intake.DispatchAskReply{Key: r.key, Ask: "ask-a", WaitingOn: "agent", Actor: alice,
		Mark: record.EventMark{Seq: r.nextSeq()}})
	if got := r.issue(); got.DeclaredSeq == 0 || got.AwaitingPerson() {
		r.t.Fatalf("the root while a child of its tree is in a phase = %+v, want it admitted with its hand-back declared", got)
	}
	r.apply("child-backlog", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated",
		Status: "backlog", Title: "child", Parent: r.key, Rank: "B"})
	if got := r.issue(); got.Phase != phase.Admitted || got.AwaitingPerson() {
		r.t.Fatalf("the root told in place = %+v, want it admitted, holding its slot", got)
	}
	r.runStarts()
	return fmt.Sprintf("A person answered or replied in the thread of ask %s on %s", "ask-a", r.key)
}

func TestARootThatMainsCodeResumesGetsItsTaskWithRootHearsWired(t *testing.T) {
	t.Parallel()
	for _, path := range mainPaths {
		t.Run(path.name, func(t *testing.T) {
			sent := map[bool]int{}
			for _, wired := range []bool{true, false} {
				rig := newMainPathRig(t, wired)
				want := path.run(rig)
				prompts := rig.prompts()
				carried := 0
				for _, prompt := range prompts {
					if strings.Contains(prompt.Message, want) {
						carried++
					}
				}
				if len(prompts) == 0 || carried != 1 || !strings.Contains(prompts[len(prompts)-1].Message, want) {
					t.Fatalf("RootHears wired=%t: the architect was prompted %d times with %+v, want its last prompt, and only it, carrying %q",
						wired, len(prompts), prompts, want)
				}
				sent[wired] = len(prompts)
				if !wired {
					if asked := rig.asked.all(); len(asked) != 0 {
						t.Fatalf("main's own behaviour asked RootHears %+v, want nothing asked with no answer wired", asked)
					}
					continue
				}
				asked := rig.asked.about(prompts[len(prompts)-1].DeliveryID)
				if len(asked) == 0 {
					t.Fatalf("the task prompted as %s was never put to RootHears; every root architect's task of a run is",
						prompts[len(prompts)-1].DeliveryID)
				}
				for _, call := range asked {
					if !call.hears || call.claim != rig.token || call.delivery.Phase != "" || call.delivery.Generation == 0 {
						t.Fatalf("RootHears answered %#v, want yes for the root architect's phase-less task of a run", call)
					}
				}
			}
			if sent[true] != sent[false] {
				t.Fatalf("the architect was prompted %d times with RootHears wired and %d times with main's own behaviour; "+
					"a task of a root that has an architect to hear it is sent either way", sent[true], sent[false])
			}
		})
	}

	t.Run("a task of a parked root is held, then superseded by the start of the root's next run", func(t *testing.T) {
		rig := newMainPathRig(t, true)
		rig.put(rig.waitingRoot())
		ref := rig.decide(mainPathAsk)
		rig.admitPass()
		rig.runStarts()
		rig.park()
		rig.bringUp()
		pending := rig.machine().Claim().Pending
		if pending == nil || !strings.Contains(pending.Task, ref) || !pending.DeliveredAt.IsZero() {
			t.Fatalf("the parked root's task = %#v, want it pending and unsent on the ready claim", pending)
		}
		if got := rig.prompts(); len(got) != 0 {
			t.Fatalf("the architect of a parked root was prompted %+v, want nothing: no run of the root owns it", got)
		}
		refused := rig.asked.about(pending.ID)
		if len(refused) == 0 {
			t.Fatalf("the held task was never put to RootHears; asked %+v", rig.asked.all())
		}
		for _, call := range refused {
			if call.hears {
				t.Fatalf("RootHears answered yes for %#v while %s is parked and lingering, want no", call, rig.key)
			}
		}

		rig.handBack()
		rig.runStarts()
		const freshTask = "LEGION-451 is yours and its tree is open at generation 2, holding an admission slot while nothing in it runs. " +
			"Take it up in this turn, as your role says: claim it in Dispatch, have its root spec written and the work divided into tasks " +
			"or necessary independent children, then request approval of its primary document in Dispatch. " +
			"Dispatch reads that approval itself, so there is nothing to register. Nothing else starts this tree, and no message is coming. " +
			"Read the tree's questions, answers and approvals in Dispatch before continuing."
		prompts := rig.prompts()
		if len(prompts) != 1 || prompts[0].DeliveryID == pending.ID ||
			!strings.Contains(prompts[0].Message, freshTask) || strings.Contains(prompts[0].Message, ref) {
			t.Fatalf("after the re-admission the architect was prompted %+v, want generation 2's own task %q alone, not the held task %s",
				prompts, freshTask, pending.ID)
		}
		if now := rig.machine().Claim().Pending; now == nil || now.ID != prompts[0].DeliveryID || now.Generation != 2 {
			t.Fatalf("after the re-admission the architect holds %#v, want generation 2's task %s in the held task's place",
				now, prompts[0].DeliveryID)
		}
		if asked := rig.asked.about(pending.ID); len(asked) != len(refused) {
			t.Fatalf("RootHears was asked about the held task %s after the re-admission (%+v), want it retired unsent",
				pending.ID, asked[len(refused):])
		}
		asked := rig.asked.about(prompts[0].DeliveryID)
		if len(asked) == 0 {
			t.Fatalf("the task prompted as %s was never put to RootHears; every root architect's task of a run is", prompts[0].DeliveryID)
		}
		for _, call := range asked {
			if !call.hears {
				t.Fatalf("RootHears answered no for %#v after the root was admitted again, want yes", call)
			}
		}
		kept := keptDecisions(t, rig.pool, rig.records, rig.key)
		if len(kept) != 1 || kept[0].Ref != ref || kept[0].HeldBy.Claim != "" || kept[0].ClaimedBy == 0 {
			t.Fatalf("%s keeps %#v, want %s held by no delivery and claimed by the catch-up that names it", rig.key, kept, ref)
		}
		named := false
		for _, row := range catchUpRows(t, rig.pool, rig.key) {
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode the catch-up %d of %s: %v", row.ID, rig.key, err)
			}
			notice, ok := payload.(record.Notice)
			named = named || (ok && row.ID == kept[0].ClaimedBy && notice.CatchUp != nil && strings.Contains(notice.CatchUp.Decided, ref))
		}
		if !named {
			t.Fatalf("no catch-up of %s claims and names %s, want the one the re-admission's start wrote", rig.key, ref)
		}
	})
}
