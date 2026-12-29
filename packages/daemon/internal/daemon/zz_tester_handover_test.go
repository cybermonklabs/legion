package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// testerSends answers the first send as the case says and takes every later one, as the role service does
// for a session that reads it.
type testerSends struct {
	fakeRoleListener
	mu     sync.Mutex
	answer func(outboxPublish) (notify.Published, error)
	read   []outboxPublish
}

func (p *testerSends) Publish(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	sent := outboxPublish{topic: topic, message: message, key: key, payload: payload}
	p.mu.Lock()
	answer := p.answer
	p.answer = nil
	if answer == nil {
		p.read = append(p.read, sent)
	}
	p.mu.Unlock()
	if answer != nil {
		return answer(sent)
	}
	return notify.Published{}, nil
}

func (p *testerSends) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.Publish(ctx, topic, message, payload, key)
}

type testerBetween struct {
	*heldTaskRig
	sends *testerSends
	ref   string
	busy  int64
	facts int
	crash bool // the daemon stops after a row ran and before it finishes it
	first outboxPublish
	lost  int64 // the row whose answer was lost, which can wait on after its stored notice
}

func newTesterBetween(t *testing.T) *testerBetween {
	t.Helper()
	c := &testerBetween{heldTaskRig: newHeldTaskRig(t), sends: &testerSends{}, ref: "dispatch://" + heldTaskRoot + "/ask/ask-between"}
	c.runner.notices = c.sends
	keepDecision(t, c.pool, c.records, heldTaskRoot, c.ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	c.readyFact()
	return c
}

func (c *testerBetween) machine() *supervise.Machine {
	c.t.Helper()
	machine, found := c.sup.Machine(c.token)
	if !found {
		c.t.Fatal("the architect has no claim")
	}
	return machine
}

func (c *testerBetween) settle() {
	c.t.Helper()
	testwait.Returns(c.t, "the architect's machine's decisions in flight to end", c.machine().Wait)
}

// readyFact tells the workflow that the architect's launch is ready, which queues its catch-up.
func (c *testerBetween) readyFact() {
	c.t.Helper()
	c.facts++
	applyFact(c.t, c.pool, terminalSource, fmt.Sprintf("tester-ready-%s-%d", c.root.Key, c.facts),
		intake.ClaimReady{Issue: c.root.Key, Role: claim.RoleArchitect, Launch: c.machine().Claim().Generation}, c.engine, c.admission)
}

// run leases an outbox row and runs it as the outbox does. A row that must wait keeps its place.
func (c *testerBetween) run(id int64) error {
	c.t.Helper()
	var row record.OutboxRow
	if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		claimed, ok, err := c.records.ClaimRow(ctx, tx, id, time.Now().Add(time.Minute), 10*time.Minute)
		if err == nil && !ok {
			err = fmt.Errorf("outbox row %d was not claimed", id)
		}
		row = claimed
		return err
	}); err != nil {
		c.t.Fatal(err)
	}
	if err := c.runner.execute(c.ctx, row); err != nil {
		if _, unleased := c.pool.Exec(c.ctx, "update outbox set lease_token = '', lease_until = null where id = $1", id); unleased != nil {
			c.t.Fatalf("release row %d: %v", id, unleased)
		}
		return err
	}
	if c.crash {
		if _, err := c.pool.Exec(c.ctx, "update outbox set lease_token = '', lease_until = null where id = $1", id); err != nil {
			c.t.Fatalf("lapse the lease of row %d: %v", id, err)
		}
		return nil
	}
	if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		return c.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	}); err != nil {
		c.t.Fatalf("finish row %d: %v", id, err)
	}
	c.settle()
	return nil
}

// drain runs every queued catch-up but the one whose send is unanswered, and says how many had to wait.
func (c *testerBetween) drain() (waits []error) {
	c.t.Helper()
	for _, row := range catchUpRows(c.t, c.pool, c.root.Key) {
		if row.ID == c.busy {
			continue
		}
		if err := c.run(row.ID); err != nil {
			waits = append(waits, fmt.Errorf("row %d: %w", row.ID, err))
		}
	}
	return waits
}

// restart ends the architect's process and brings the architect back in a new launch. With start, the task
// of its start is queued first and given to the new launch; otherwise its catch-up alone tells it.
func (c *testerBetween) restart(start bool) {
	c.t.Helper()
	machine, before := c.machine(), c.machine().Claim()
	if err := machine.Handle(c.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *before.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		c.t.Fatalf("end the architect's process: %v", err)
	}
	c.settle()
	died := machine.Claim()
	if died.State != supervise.StateLaunching && died.State != supervise.StateQueued {
		c.t.Fatalf("the architect whose process ended is %s, want it on its way back", died.State)
	}
	if start || died.State == supervise.StateQueued {
		if err := c.run(c.enqueueStart()); err != nil {
			c.t.Fatalf("run the architect's start: %v", err)
		}
	}
	c.sup.deps.Conns.(*fake.Conns).Register(c.token, c.conn)
	c.boot()
	c.settle()
	if after := machine.Claim(); after.Generation <= before.Generation || !supervise.SaidReady(after.State) {
		c.t.Fatalf("the architect is %s in launch %d after its restart, want it ready in a launch after %d", after.State, after.Generation, before.Generation)
	}
	c.readyFact()
}

// confirm runs the turn of the task that the architect was sent, if it holds one.
func (c *testerBetween) confirm() {
	c.t.Helper()
	machine := c.machine()
	pending := machine.Claim().Pending
	if pending == nil {
		return
	}
	for _, ev := range []supervise.Event{supervise.StreamTurnStart{Claim: c.token}, supervise.StreamTurnEnd{Claim: c.token},
		supervise.StreamPromptResult{Claim: c.token, DeliveryID: pending.ID, AgentInvoked: true}} {
		if err := machine.Handle(c.ctx, ev); err != nil {
			c.t.Fatalf("handle %T: %v", ev, err)
		}
		c.settle()
	}
	if left := machine.Claim().Pending; left != nil {
		c.t.Fatalf("the architect still holds %+v after its turn", left)
	}
}

// told counts the prompts and the read catch-ups that name the decision.
func (c *testerBetween) told() (times int) {
	c.t.Helper()
	for _, prompt := range c.conn.Prompts() {
		if strings.Contains(prompt.Message, c.ref) {
			times++
		}
	}
	c.sends.mu.Lock()
	defer c.sends.mu.Unlock()
	for _, sent := range c.sends.read {
		text, err := json.Marshal(sent.payload)
		if err != nil {
			c.t.Fatal(err)
		}
		if strings.Contains(string(text), c.ref) && strings.HasSuffix(sent.topic, string(c.token)) {
			times++
		}
	}
	return times
}

func (c *testerBetween) apply(reason string) error {
	payload, err := json.Marshal(c.first.payload)
	if err != nil {
		return err
	}
	exception := listenerwire.RoleLaneException{OriginalTopic: c.first.topic, EventID: "tester-event", Reason: reason, PayloadSummary: c.first.message,
		Payload: string(payload), DedupeKey: c.first.key, Source: "agent"}
	reported, ours, err := c.runner.exceptionNotice(c.ctx, exception)
	if err != nil || !ours || reported.notice.CatchUp == nil || reported.notice.CatchUp.Kept == nil {
		return fmt.Errorf("PREMISE: the daemon reads the stored notice as its own catch-up %t with %+v: %w", ours, reported.notice.CatchUp, err)
	}
	id := "tester-stored-" + c.first.key
	result, err := intake.ApplyFact(pg.Worker(c.ctx, pg.ClassFacts), c.pool, intake.KeptNoticeSource, id, intake.KeptNotice{ID: id, Exception: exception},
		storedNotices{w: &workflowRuntime{outbox: c.runner}}, c.engine, c.admission)
	if err == nil && result.Refusal != nil {
		err = fmt.Errorf("refused: %+v", result.Refusal)
	}
	return err
}

func (c *testerBetween) stored(reason string) {
	c.t.Helper()
	if err := c.apply(reason); err != nil {
		c.t.Fatalf("apply the stored notice: %v", err)
	}
	marked, err := store.ReadOnly(c.ctx, c.pool, "read the unread mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return c.records.Processed(ctx, tx, record.KeptUnreadSource, record.OutboxKey(c.busyOrFirst()))
	})
	if err != nil || !marked {
		c.t.Fatalf("PREMISE: the stored notice did not reach its catch-up: marked %t, %v", marked, err)
	}
}

func (c *testerBetween) busyOrFirst() int64 {
	source, _, _, ok := record.ParseOutboxKey(c.first.key)
	if !ok {
		c.t.Fatalf("the key %q names no row", c.first.key)
	}
	return source
}

func (c *testerBetween) owed() []record.ParkedDecision {
	c.t.Helper()
	return keptDecisions(c.t, c.pool, c.records, c.root.Key)
}

// send runs the first catch-up, whose send is answered as given after what comes before the answer.
func (c *testerBetween) send(taken notify.Published, refused error, before ...func()) {
	c.t.Helper()
	rows := catchUpRows(c.t, c.pool, c.root.Key)
	if len(rows) != 1 || !strings.Contains(string(rows[0].Payload), c.ref) {
		c.t.Fatalf("PREMISE: the ready architect has the catch-ups %+v, want one that names %s", rows, c.ref)
	}
	c.busy = rows[0].ID
	c.sends.answer = func(sent outboxPublish) (notify.Published, error) {
		c.first = sent
		for _, step := range before {
			step()
		}
		return taken, refused
	}
	if err := c.run(c.busy); err != nil {
		c.t.Fatalf("send the first catch-up: %v", err)
	}
	c.busy = 0
	if c.first.key == "" {
		c.t.Fatal("PREMISE: the first catch-up was not published")
	}
}

// oweNothing holds once the architect was told: nothing names the decision any more, and one more restart
// tells it nothing.
func (c *testerBetween) oweNothing(want int) {
	c.t.Helper()
	if waits := c.drain(); len(waits) != 0 {
		c.t.Errorf("AFTER BOTH ENDS: a queued catch-up could not go: %v", waits)
	}
	c.confirm()
	if times := c.told(); times != want {
		c.t.Errorf("AFTER BOTH ENDS: the architect was told %s %d times, want %d", c.ref, times, want)
	}
	if owed := c.owed(); len(owed) != 0 {
		c.t.Errorf("AFTER BOTH ENDS: the daemon owes %+v, want nothing", owed)
	}
	c.restart(true)
	c.confirm()
	if waits := c.drain(); len(waits) != 0 {
		c.t.Errorf("ONE MORE RESTART: a queued catch-up could not go: %v", waits)
	}
	if times := c.told(); times != want {
		c.t.Errorf("ONE MORE RESTART: the architect was told %s %d times in all, want %d", c.ref, times, want)
	}
	if owed := c.owed(); len(owed) != 0 {
		c.t.Errorf("ONE MORE RESTART: the daemon owes %+v, want nothing", owed)
	}
}

// boot registers the architect's process under a session of its own.
func (c *testerBetween) boot() {
	c.t.Helper()
	machine, session := c.machine(), "ses-"+string(c.token)
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: c.token, Generation: launch},
		supervise.RequestRegister{Claim: c.token, Generation: launch, Session: session, SessionFile: "/tmp/" + session + ".jsonl"},
		supervise.RequestReady{Claim: c.token, Generation: launch, Session: session},
	} {
		if err := machine.Handle(c.ctx, ev); err != nil {
			c.t.Fatalf("handle %T for the architect of %s: %v", ev, c.root.Key, err)
		}
	}
	c.settle()
}

// testerHandover is an old root whose catch-up names a decision on its child, and the tree of its own that the
// child becomes: old tells as the first tree's architect hears, young as the child's does.
type testerHandover struct {
	*testerBetween
	young *testerBetween
	start int64
}

func newTesterHandover(t *testing.T) *testerHandover {
	t.Helper()
	c := &testerBetween{heldTaskRig: newHeldTaskRig(t), sends: &testerSends{}, ref: "dispatch://" + heldTaskChild + "/ask/ask-between"}
	c.runner.notices = c.sends
	keepDecision(t, c.pool, c.records, heldTaskChild, c.ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	c.readyFact()
	return &testerHandover{testerBetween: c}
}

// handsOver closes the old root and applies the todo that makes its child a root of its own, as Dispatch sends it.
func (h *testerHandover) handsOver() {
	h.t.Helper()
	h.linger()
	if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
		return h.records.PutHandover(ctx, tx, record.Handover{Issue: heldTaskChild, Tree: h.root.Tree, Generation: h.root.Generation})
	}); err != nil {
		h.t.Fatalf("record the hand-over: %v", err)
	}
	seq := h.child.LastDispatchSeq + 1
	applyFact(h.t, h.pool, "dispatch", fmt.Sprintf("tester-hand-over:%d", seq), intake.DispatchIssue{Key: heldTaskChild, ResolvedRepo: "acme/widgets",
		Seq: seq, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: h.child.Title, Parent: heldTaskRoot, Rank: h.child.Rank,
		HandedOver: true, DaemonActor: true}, h.engine, h.admission)
	child := readIssue(h.t, h.pool, heldTaskChild)
	if child == nil || child.Tree != heldTaskChild {
		h.t.Fatalf("PREMISE: the handed-over child is %+v, want a tree of its own", child)
	}
	rig := *h.heldTaskRig
	rig.token, rig.conn, rig.root = mustClaimToken(h.t, heldTaskChild, claim.RoleArchitect), fake.NewConn(), *child
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, rig.conn)
	h.young = &testerBetween{heldTaskRig: &rig, sends: h.sends, ref: h.ref}
	h.t.Logf("BETWEEN: the child is %s %s at generation %d", child.Phase, child.Status, child.Generation)
}

// starts runs the start of the child's own architect that the admission queued.
func (h *testerHandover) starts() {
	h.t.Helper()
	if err := h.pool.QueryRow(h.ctx, `select id from outbox where issue = $1 and payload->>'op' = 'start' and payload->>'role' = 'architect'
		order by id desc limit 1`, heldTaskChild).Scan(&h.start); err != nil {
		h.t.Fatalf("PREMISE: the admission queued no start of the child's architect: %v", err)
	}
	if err := h.young.run(h.start); err != nil {
		h.t.Fatalf("run the start of the child's architect: %v", err)
	}
	if pending := h.young.machine().Claim().Pending; pending == nil || !strings.Contains(pending.Task, h.ref) {
		h.t.Fatalf("PREMISE: the start of the child's architect holds %+v, want a task that names %s", pending, h.ref)
	}
}

// reads lets the child's architect start and read its start's task.
func (h *testerHandover) reads() {
	h.t.Helper()
	h.starts()
	h.young.boot()
	h.young.confirm()
	if times := h.young.told(); times != 1 {
		h.t.Fatalf("PREMISE: the start told the child's architect %d times, want once", times)
	}
}

// onceInAll counts what the child's architect reads until nothing more is owed. A decision that waits for the
// next start is told late and not lost, so only the count after that start decides.
func (h *testerHandover) onceInAll() {
	h.t.Helper()
	h.young.drain()
	h.young.confirm()
	if h.young.told() == 0 {
		h.t.Logf("BETWEEN: the decision waits for the next start of the child's architect")
	}
	h.young.restart(true)
	h.young.confirm()
	if waits := h.young.drain(); len(waits) != 0 {
		h.t.Errorf("LEFT WAITING: a queued catch-up could not go: %v", waits)
	}
	if times := h.young.told(); times != 1 {
		h.t.Errorf("TOLD IN ALL: the child's architect was told %s %d times, want once", h.ref, times)
	}
	if owed := h.young.owed(); len(owed) != 0 {
		h.t.Errorf("STILL OWED: the daemon owes %+v, want nothing", owed)
	}
}

func TestTesterAHandedOverChildHearsTheDecisionOnce(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		for name, drive := range map[string]func(h *testerHandover, reason string){
			"control: no notice comes": func(h *testerHandover, _ string) {
				h.send(notify.Published{}, nil, h.handsOver)
				h.reads()
			},
			"control: handed over after the settlement, then the notice, then the start": func(h *testerHandover, reason string) {
				h.send(notify.Published{}, nil)
				h.handsOver()
				h.stored(reason)
				if err := h.pool.QueryRow(h.ctx, "select max(id) from outbox where issue = $1 and payload->>'op' = 'start'", heldTaskChild).Scan(&h.start); err != nil {
					h.t.Fatalf("PREMISE: the admission queued no start: %v", err)
				}
				if err := h.young.run(h.start); err != nil {
					h.t.Fatalf("run the start: %v", err)
				}
				h.young.boot()
				h.young.confirm()
			},
			"handed over and told during the send, then the notice": func(h *testerHandover, reason string) {
				h.send(notify.Published{}, nil, h.handsOver, h.reads)
				h.stored(reason)
			},
			"handed over during the send and told after the answer, then the notice": func(h *testerHandover, reason string) {
				h.send(notify.Published{}, nil, h.handsOver)
				h.reads()
				h.stored(reason)
			},
			"the start holds the decision and is not sent, then the notice": func(h *testerHandover, reason string) {
				h.send(notify.Published{}, nil, h.handsOver)
				h.starts()
				h.stored(reason)
				h.young.boot()
				h.young.confirm()
			},
			"the start is sent and not confirmed, then the notice": func(h *testerHandover, reason string) {
				h.send(notify.Published{}, nil, h.handsOver)
				h.starts()
				h.young.boot()
				h.stored(reason)
				h.young.confirm()
			},
		} {
			t.Run(reason+", "+name, func(t *testing.T) {
				t.Parallel()
				h := newTesterHandover(t)
				drive(h, reason)
				h.onceInAll()
			})
		}
	}
}
