package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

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
	statusSeq int64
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
	if issue.Key == r.key {
		r.statusSeq = issue.LastDispatchSeq
	}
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

func (r *mainPathRig) moveFact(status string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: r.key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
		Status: status, StatusChanged: true, Title: "root", Rank: "A", HandedOver: true,
		TaskRootHistory: &intake.TaskRootHistoryRead{After: r.statusSeq, Through: seq}}
	if status == "todo" {
		fact.PersonActor = alice.ID
	}
	return fact
}

func (r *mainPathRig) park() {
	r.t.Helper()
	fact := r.moveFact("backlog", r.nextSeq())
	r.apply("backlog", fact)
	if got := r.issue(); got.Status != "backlog" || !got.Lingers() || got.LastDispatchSeq != fact.Seq {
		r.t.Fatalf("the parked root = %+v, want it lingering in backlog at revision %d", got, fact.Seq)
	}
	r.statusSeq = fact.Seq
}

func (r *mainPathRig) handBack() uint64 {
	r.t.Helper()
	before := r.issue().Generation
	fact := r.moveFact("todo", r.nextSeq())
	r.apply("todo-again", fact)
	got := r.issue()
	if got.Generation != before+1 || got.Status != "in_progress" || got.DispatchStatus != "todo" ||
		got.Lingers() || got.ReadmittedSeq != fact.Seq || got.LastDispatchSeq != fact.Seq {
		r.t.Fatalf("the root after a person's todo = %+v, want generation %d admitted from move %d", got, before+1, fact.Seq)
	}
	r.statusSeq = fact.Seq
	return got.Generation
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

func (r *mainPathRig) queuedArchitectStart(generation uint64, entry int64) entryStartRow {
	r.t.Helper()
	starts := roleStartRows(r.t, r.pool, r.key, claim.RoleArchitect)
	if len(starts) != 1 || starts[0].row.ID <= r.ran ||
		starts[0].request.Generation != generation || starts[0].request.Entry != entry {
		r.t.Fatalf("queued architect starts of %s = %+v, want one after row %d at generation %d entry %d",
			r.key, starts, r.ran, generation, entry)
	}
	return starts[0]
}

func (r *mainPathRig) recordedStartDelivery(start entryStartRow) *supervise.Delivery {
	r.t.Helper()
	recorded := r.recordedClaim()
	pending := recorded.Pending
	if recorded.LastStartRow != start.row.ID || pending == nil || pending.ID == "" ||
		pending.Generation != start.request.Generation || pending.Entry != start.request.Entry {
		r.t.Fatalf("the architect recorded start row %d and delivery %+v, want row %d with a delivery at generation %d entry %d",
			recorded.LastStartRow, pending, start.row.ID, start.request.Generation, start.request.Entry)
	}
	return pending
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

func (r *mainPathRig) recordedClaim() supervise.Claim {
	r.t.Helper()
	recorded, found, err := r.trees.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		r.t.Fatalf("read the architect claim %s: found=%t, err=%v", r.token, found, err)
	}
	return recorded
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
	run  func(r *mainPathRig) mainPathPrompt
}

type mainPathPrompt struct {
	deliveryID string
	replyIssue string
	markers    []string
}

func firstFixtureMarker(message string, markers ...string) string {
	for _, token := range strings.FieldsFunc(message, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_:/", r)
	}) {
		token = strings.Trim(token, ":")
		if slices.Contains(markers, token) {
			return token
		}
	}
	return ""
}

func (p mainPathPrompt) markerOf(message string) string {
	if p.replyIssue != "" {
		opening, _, complete := strings.Cut(strings.TrimSpace(message), ".")
		if !complete || firstFixtureMarker(opening, p.replyIssue) != p.replyIssue {
			return ""
		}
		message = opening
	}
	return firstFixtureMarker(message, p.markers...)
}

var mainPaths = []mainPath{
	{"a fresh admission's start reaches the architect it launches", freshAdmissionPath},
	{"a re-admission's start reaches the architect it resumes", readmissionPath},
	{"an answered root's resume reaches its live architect", answeredResumePath},
	{"a person's act already in the record resumes the architect in place", toldInPlacePath},
}

func freshAdmissionPath(r *mainPathRig) mainPathPrompt {
	r.put(r.waitingRoot())
	ref := r.decide(mainPathAsk)
	r.admitPass()
	if got := r.issue(); got.Status != "in_progress" || got.Generation != 1 {
		r.t.Fatalf("the admitted root = %+v, want generation 1 running", got)
	}
	r.runStarts()
	pending := r.machine().Claim().Pending
	if pending == nil || firstFixtureMarker(pending.Task, ref) != ref {
		r.t.Fatalf("the architect's pending task = %#v, want the start's task naming %s", pending, ref)
	}
	r.bringUp()
	return mainPathPrompt{deliveryID: pending.ID, markers: []string{ref}}
}

func readmissionPath(r *mainPathRig) mainPathPrompt {
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	r.takeTheTask()
	r.park()
	r.runSuspend()
	ref := r.decide(mainPathAsk)
	r.handBack()
	r.runStarts()
	pending := r.machine().Claim().Pending
	if pending == nil || firstFixtureMarker(pending.Task, ref) != ref {
		r.t.Fatalf("the resumed architect's pending task = %#v, want the re-admission's task naming %s", pending, ref)
	}
	r.bringUp()
	return mainPathPrompt{deliveryID: pending.ID, markers: []string{ref}}
}

func answeredResumePath(r *mainPathRig) mainPathPrompt {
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
	start := r.queuedArchitectStart(1, 1)
	if waiting := start.request.Awaiting; waiting == nil || waiting.Ask != mainPathAsk || waiting.AnsweredBy != record.AnsweredByAsk {
		r.t.Fatalf("architect resume row %d records answer %+v, want an answer to %q", start.row.ID, waiting, mainPathAsk)
	}
	r.runStarts()
	return mainPathPrompt{deliveryID: r.recordedStartDelivery(start).ID, markers: []string{mainPathAsk}}
}

func toldInPlacePath(r *mainPathRig) mainPathPrompt {
	const child = "LEGION-452"
	const answeredAsk, unansweredAsk = "ask-a", "ask-b"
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
	for _, ask := range []string{answeredAsk, unansweredAsk} {
		r.apply("opened:"+ask, intake.DispatchAskOpened{Key: r.key, Ask: ask, Kind: record.AskQuestion,
			AuthorSession: "ses-architect", Mark: record.EventMark{Seq: r.nextSeq()}})
	}
	r.apply("replied:"+answeredAsk, intake.DispatchAskReply{Key: r.key, Ask: answeredAsk, WaitingOn: "agent", Actor: alice,
		Mark: record.EventMark{Seq: r.nextSeq()}})
	if got := r.issue(); got.DeclaredSeq == 0 || got.AwaitingPerson() {
		r.t.Fatalf("the root while a child of its tree is in a phase = %+v, want it admitted with its hand-back declared", got)
	}
	r.apply("child-backlog", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated",
		Status: "backlog", Title: "child", Parent: r.key, Rank: "B"})
	if got := r.issue(); got.Phase != phase.Admitted || got.AwaitingPerson() {
		r.t.Fatalf("the root told in place = %+v, want it admitted, holding its slot", got)
	}
	start := r.queuedArchitectStart(1, 2)
	if waiting := start.request.Awaiting; waiting == nil || waiting.Ask != unansweredAsk ||
		waiting.AnsweredBy != record.AnsweredByReply || waiting.AnsweredDetail != answeredAsk {
		r.t.Fatalf("architect resume row %d records answer %+v, want the reply to %q with %q still awaiting an answer",
			start.row.ID, waiting, answeredAsk, unansweredAsk)
	}
	r.runStarts()
	return mainPathPrompt{deliveryID: r.recordedStartDelivery(start).ID, replyIssue: r.key, markers: []string{answeredAsk, unansweredAsk}}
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
				if len(prompts) == 0 {
					t.Fatalf("RootHears wired=%t: the architect was sent no prompts, want delivery %q", wired, want.deliveryID)
				}
				marker := want.markers[0]
				delivered, carried := 0, 0
				for _, prompt := range prompts {
					if prompt.DeliveryID == want.deliveryID {
						delivered++
					}
					if want.markerOf(prompt.Message) == marker {
						carried++
					}
				}
				last := prompts[len(prompts)-1]
				if last.DeliveryID != want.deliveryID || delivered != 1 {
					t.Fatalf("RootHears wired=%t: last delivery was %q and delivery %q was sent %d times, want it sent once and last",
						wired, last.DeliveryID, want.deliveryID, delivered)
				}
				if lastMarker := want.markerOf(last.Message); lastMarker != marker || carried != 1 {
					t.Fatalf("RootHears wired=%t: last delivery %q first names %q in %q and %d prompts first name %q, want only the last prompt to name it first",
						wired, last.DeliveryID, lastMarker, last.Message, carried, marker)
				}
				sent[wired] = len(prompts)
				if !wired {
					if asked := rig.asked.all(); len(asked) != 0 {
						t.Fatalf("main's own behaviour asked RootHears %+v, want nothing asked with no answer wired", asked)
					}
					continue
				}
				asked := rig.asked.about(last.DeliveryID)
				if len(asked) == 0 {
					t.Fatalf("the task prompted as %s was never put to RootHears; every root architect's task of a run is",
						last.DeliveryID)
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
		if pending == nil || pending.Generation != 1 || pending.Entry != 1 ||
			!strings.Contains(pending.Task, ref) || !pending.DeliveredAt.IsZero() {
			t.Fatalf("the parked root's task = %#v, want generation 1 entry 1 pending and unsent on the ready claim", pending)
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

		parked := rig.issue()
		todo := rig.moveFact("todo", rig.seq+1)
		todo.TaskRootHistory.Through = todo.Seq - 1
		rig.apply("todo-with-truncated-history", todo)
		if got := rig.issue(); got.Status != "backlog" || got.DispatchStatus != "backlog" || !got.Lingers() ||
			got.Generation != parked.Generation || got.LastDispatchSeq != parked.LastDispatchSeq || got.ReadmittedSeq != parked.ReadmittedSeq {
			t.Fatalf("the root after todo with history through %d = %+v, want it still parked at revision %d in generation %d",
				todo.TaskRootHistory.Through, got, parked.LastDispatchSeq, parked.Generation)
		}
		if starts := roleStartRows(t, rig.pool, rig.key, claim.RoleArchitect); len(starts) != 0 {
			t.Fatalf("todo with truncated history queued architect starts %+v, want none", starts)
		}

		generation := rig.handBack()
		starts := roleStartRows(t, rig.pool, rig.key, claim.RoleArchitect)
		if len(starts) != 1 || starts[0].row.ID <= rig.ran || starts[0].request.Generation != generation ||
			starts[0].request.Entry != pending.Entry+1 || starts[0].request.Task == "" {
			t.Fatalf("architect starts = %+v, want one start after row %d for generation %d entry %d",
				starts, rig.ran, generation, pending.Entry+1)
		}
		rig.runStarts()
		prompts := rig.prompts()
		if len(prompts) != 1 || prompts[0].DeliveryID == "" || prompts[0].DeliveryID == pending.ID ||
			strings.Contains(prompts[0].Message, ref) {
			t.Fatalf("after re-admission the architect was prompted %+v, want one new delivery with no reference to %s", prompts, ref)
		}
		recorded := rig.recordedClaim()
		if now := recorded.Pending; recorded.LastStartRow != starts[0].row.ID || now == nil || now.ID != prompts[0].DeliveryID ||
			now.Generation != generation || now.Entry != pending.Entry+1 {
			t.Fatalf("after re-admission the architect recorded start row %d and delivery %#v, want row %d and delivery %s of generation %d entry %d",
				recorded.LastStartRow, now, starts[0].row.ID, prompts[0].DeliveryID, generation, pending.Entry+1)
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
