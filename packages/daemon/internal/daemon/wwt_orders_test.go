package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Scratch test of INFRA-8609 (not for merge): orders of events around the wait that a stopped worker declared.

const (
	wwtS  = "S"  // a person stops worker 1
	wwtT  = "T"  // the time of the waits comes
	wwtFA = "FA" // blocker A finishes
	wwtFB = "FB" // blocker B finishes
	wwtOA = "OA" // blocker A opens again
	wwtOB = "OB" // blocker B opens again
	wwtD  = "D"  // the due event of each wait comes once more
	wwtR  = "R"  // a person retries worker 1
	wwtRF = "RF" // a person retries worker 1 in a fresh session
	wwtN  = "N"  // the engine queues new work for worker 1: an ordinary newer start
	wwtW  = "W"  // a start of worker 1 that brings news alone
	wwtX  = "X"  // another fact
	wwtZ  = "Z"  // the daemon starts again

	wwtParallel = 10
	wwtRandom   = 160
	wwtNewWork  = "WWT new work: look again at the first part."
)

var (
	wwtAlphabet = []string{wwtS, wwtT, wwtFA, wwtFB, wwtOA, wwtOB, wwtD, wwtR, wwtRF, wwtN, wwtW, wwtX, wwtZ}
	wwtKinds    = []string{"T", "B1", "B2"}
)

func wwtWaitID(n int) string { return fmt.Sprintf("wwt-wait-%d", n+1) }

func wwtSays(text string, n int) bool {
	id := wwtWaitID(n)
	return strings.Contains(text, "your wait "+id+" came") || strings.Contains(text, "declared your wait "+id+" is done")
}

func wwtIndex(e string) int {
	if strings.HasSuffix(e, "B") {
		return 1
	}
	return 0
}

// wwtModel is what the rules say: a stop with no start queued after it keeps the wait; a retry or new work queues such a
// start; the worker starts once its start is queued, no blocker of its issue is open, and its wait is over.
type wwtModel struct {
	kind      int
	open      [2]bool
	stopped   bool
	queued    bool
	timeCame  bool
	end       string // "", "msg" (the worker is to hear of it), "nomsg"
	fresh     bool
	freshPlay bool
	launches  int
	otherOver bool
}

func newWWTModel(kind int) *wwtModel {
	m := &wwtModel{kind: kind}
	for i := range kind {
		m.open[i] = true
	}
	return m
}

func (m *wwtModel) blockersDone() bool {
	if m.kind == 0 {
		return false
	}
	for i := range m.kind {
		if m.open[i] {
			return false
		}
	}
	return true
}

func (m *wwtModel) issueFree() bool { return m.kind == 0 || m.blockersDone() }
func (m *wwtModel) kept() bool      { return m.stopped && !m.queued }
func (m *wwtModel) over() bool      { return m.timeCame || m.blockersDone() }

func (m *wwtModel) allowed(e string) bool {
	switch e {
	case wwtS:
		return !m.kept()
	case wwtT:
		return !m.timeCame
	case wwtFA:
		return m.kind >= 1 && m.open[0]
	case wwtFB:
		return m.kind >= 2 && m.open[1]
	case wwtOA:
		return m.kind >= 1 && !m.open[0]
	case wwtOB:
		return m.kind >= 2 && !m.open[1]
	case wwtR, wwtRF:
		return m.stopped
	case wwtW:
		return m.kept()
	}
	return true
}

// apply moves the model, and says whether worker 1 is to be launched now.
func (m *wwtModel) apply(e string) bool {
	switch e {
	case wwtS:
		m.stopped, m.queued = true, false
	case wwtT:
		m.timeCame = true
	case wwtFA:
		m.open[0] = false
	case wwtFB:
		m.open[1] = false
	case wwtOA:
		m.open[0] = true
	case wwtOB:
		m.open[1] = true
	case wwtR, wwtRF:
		m.queued = true
		if e == wwtRF {
			m.fresh, m.freshPlay = true, true
			if m.end == "" {
				m.end = "nomsg"
			}
		}
	case wwtN:
		if m.stopped {
			m.queued = true
		}
		if m.end == "" {
			m.end = "nomsg"
		}
	}
	if m.end == "" && !m.kept() && m.over() {
		m.end = "msg"
	}
	if m.over() {
		m.otherOver = true
	}
	if m.stopped && m.queued && m.issueFree() && m.end != "" {
		m.stopped, m.queued = false, false
		m.launches++
		return true
	}
	return false
}

type wwtOrder struct {
	name   string
	kind   int
	events []string
}

func wwtAllowed(kind int, events []string) bool {
	m := newWWTModel(kind)
	for _, e := range events {
		if !m.allowed(e) {
			return false
		}
		m.apply(e)
	}
	return true
}

func wwtOrders() []wwtOrder {
	var orders []wwtOrder
	var grow func(kind int, prefix []string, depth int)
	grow = func(kind int, prefix []string, depth int) {
		if slices.Contains(prefix, wwtS) {
			orders = append(orders, wwtOrder{name: fmt.Sprintf("ex-%s:%s", wwtKinds[kind], strings.Join(prefix, "-")), kind: kind,
				events: slices.Clone(prefix)})
		}
		if depth == 0 {
			return
		}
		for _, e := range wwtAlphabet {
			next := append(slices.Clone(prefix), e)
			if wwtAllowed(kind, next) {
				grow(kind, next, depth-1)
			}
		}
	}
	for kind := range wwtKinds {
		grow(kind, nil, 3)
	}
	// The owner's order: the time passes and a person retries while a blocker is open; the due event comes again and the
	// daemon starts again before the blocker is done.
	for kind := 1; kind < len(wwtKinds); kind++ {
		for _, events := range [][]string{
			{wwtS, wwtT, wwtR, wwtD, wwtZ, wwtD},
			{wwtS, wwtT, wwtR, wwtZ},
			{wwtS, wwtT, wwtR, wwtD, wwtD, wwtX},
			{wwtS, wwtT, wwtR, wwtZ, wwtZ, wwtD},
			{wwtS, wwtR, wwtT, wwtD, wwtZ, wwtD},
			{wwtS, wwtT, wwtD, wwtR, wwtZ, wwtD},
			{wwtS, wwtT, wwtZ, wwtR, wwtD, wwtX},
			{wwtS, wwtT, wwtR, wwtR, wwtD, wwtZ},
			{wwtS, wwtT, wwtR, wwtD, wwtZ, wwtD, wwtFA},
			{wwtS, wwtT, wwtR, wwtW, wwtD, wwtZ},
		} {
			if wwtAllowed(kind, events) {
				orders = append(orders, wwtOrder{name: fmt.Sprintf("own-%s:%s", wwtKinds[kind], strings.Join(events, "-")), kind: kind, events: events})
			}
		}
	}
	rng := rand.New(rand.NewPCG(8609, 2))
	for i := 0; i < wwtRandom; {
		kind := rng.IntN(len(wwtKinds))
		m := newWWTModel(kind)
		var events []string
		length := 4 + rng.IntN(7)
		for len(events) < length {
			e := wwtAlphabet[rng.IntN(len(wwtAlphabet))]
			if !m.allowed(e) {
				continue
			}
			events = append(events, e)
			m.apply(e)
		}
		if !slices.Contains(events, wwtS) {
			continue
		}
		orders = append(orders, wwtOrder{name: fmt.Sprintf("rnd-%03d-%s:%s", i, wwtKinds[kind], strings.Join(events, "-")), kind: kind, events: events})
		i++
	}
	return orders
}

func TestWWTOrders(t *testing.T) {
	orders := wwtOrders()
	t.Logf("WWT: %d orders", len(orders))
	work := make(chan wwtOrder)
	var wg sync.WaitGroup
	for range wwtParallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for o := range work {
				t.Run(o.name, func(t *testing.T) { runWWTOrder(t, o) })
			}
		}()
	}
	for _, o := range orders {
		work <- o
	}
	close(work)
	wg.Wait()
}

type wwtPrompt struct{ session, text string }

type wwtRig struct {
	*pauseDaemonRig
	model        *wwtModel
	order        wwtOrder
	blockerKeys  []string
	workerClaims []supervise.Claim
	factSeq      int64
	sessionID    string
	sessionFile  string
	freshPlays   int
	plays        int
	agentShim    *shim
	heardMu      sync.Mutex
	heardList    []wwtPrompt
	heardAtStop  int
	trail        []string
}

func runWWTOrder(t *testing.T, o wwtOrder) {
	r := newWWTRig(t, o)
	for _, e := range o.events {
		r.wStep(e)
	}
	r.wClose()
}

func newWWTRig(t *testing.T, o wwtOrder) *wwtRig {
	t.Helper()
	r := &wwtRig{pauseDaemonRig: newPauseDaemonRig(t, wwtTune), model: newWWTModel(o.kind), order: o, factSeq: 100}
	r.o.outboxSweep = 300 * time.Millisecond
	for n := range o.kind {
		r.blockerKeys = append(r.blockerKeys, r.issue(8+n))
	}
	for n := range 2 {
		key := r.issue(n + 1)
		worker := r.running(key, claim.RoleImplementer, supervise.StateIdle)
		// A relaunch on another role profile than the first launch starts the step again, and the wait ends with the old run.
		worker.LaunchProfile = runtime.RebuiltRoleProfile
		worker.SessionRun.Profile = worker.LaunchProfile
		r.workerClaims = append(r.workerClaims, worker)
		r.seed(r.root(key, phase.Implementing), worker, r.running(key, claim.RoleArchitect, supervise.StateIdle))
		if o.kind > 0 {
			r.wBlockedBy(key)
		}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := recordtest.SeedEntry(ctx, tx, r.records, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement " + key + "."}, time.Time{})
			return err
		}); err != nil {
			t.Fatalf("enter the step of %s: %v", key, err)
		}
	}
	r.sessionID, r.sessionFile = r.workerClaims[0].Session, r.workerClaims[0].SessionFile
	r.boot()
	for n, worker := range r.workerClaims {
		run := openRunOf(t, r.pool, r.records, worker.Issue, worker.Token)
		now := r.clock.Now().UTC()
		r.applyFact("api", "wait-declared:"+worker.Issue, intake.WaitDeclared{Run: run.Ref, Claim: worker.Token, Generation: worker.Generation,
			Session: worker.Session, ID: wwtWaitID(n), WaitingOn: "the merge window", At: now, WakeAt: now.Add(time.Hour), TakenEntry: run.Entry.Entry})
	}
	for n := range r.workerClaims {
		if wait, _ := r.wWait(n); wait == nil || wait.EndedAt != nil || len(wait.Blockers) != o.kind {
			t.Fatalf("UNKNOWN: the declared wait of worker %d is %+v, want it standing with %d blockers", n+1, wait, o.kind)
		}
	}
	return r
}

func (r *wwtRig) wIssues() []string {
	return []string{r.workerClaims[0].Issue, r.workerClaims[1].Issue}
}

func (r *wwtRig) wBlockedBy(key string) {
	r.t.Helper()
	blockers := slices.Clone(r.blockerKeys)
	for _, b := range blockers {
		r.board.place(b, "in_progress", "", false)
	}
	r.board.block(key, blockers)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: r.project, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry(blockers)}); err != nil {
			return err
		}
		for _, b := range blockers {
			if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: b, Project: r.project, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("mirror what %s waits on: %v", key, err)
	}
}

func (r *wwtRig) wBlocker(key, status, kind string) {
	r.t.Helper()
	r.factSeq++
	r.board.place(key, status, "", false)
	r.board.sequence(key, "V", r.factSeq)
	r.applyFact("dispatch", fmt.Sprintf("wwt-blocker-%d", r.factSeq), intake.DispatchIssue{Key: key, Seq: r.factSeq,
		Type: kind, Status: status, Title: key, Rank: "V"})
}

func (r *wwtRig) wApply(source string, fact intake.Fact) {
	r.t.Helper()
	r.factSeq++
	r.pauseDaemonRig.mu.Lock()
	apply := r.apply
	r.pauseDaemonRig.mu.Unlock()
	result, err := apply(r.ctx, source, fmt.Sprintf("wwt-fact-%d", r.factSeq), fact)
	if err != nil || result.Refusal != nil {
		r.t.Logf("WWT: %T answered %v, refusal %+v", fact, err, result.Refusal)
	}
}

func (r *wwtRig) wDo(e string) {
	r.t.Helper()
	w := r.workerClaims[0]
	switch e {
	case wwtS:
		r.handle(w.Token, supervise.RequestStop{Claim: w.Token, By: supervise.AskedByOperator, Asked: true})
		r.eventually("the stop of worker 1", func() bool {
			held := r.claim(w.Token)
			return held.State == supervise.StateQueued && held.StopHolds()
		})
	case wwtT:
		r.clock.advance(time.Hour + time.Second)
	case wwtFA, wwtFB:
		r.wBlocker(r.blockerKeys[wwtIndex(e)], "done", "issue.closed")
	case wwtOA, wwtOB:
		r.wBlocker(r.blockerKeys[wwtIndex(e)], "in_progress", "issue.updated")
	case wwtD:
		for n, worker := range r.workerClaims {
			r.wApply("outbox", intake.WaitDue{Issue: worker.Issue, ID: wwtWaitID(n)})
		}
	case wwtR, wwtRF:
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(w.Token)+"/retry",
			api.RetryRequest{FreshSession: e == wwtRF}, true)
		r.t.Logf("WWT: the retry %s answered %d: %.300s", e, status, body)
		if status != http.StatusAccepted && status != http.StatusOK {
			r.red("retry-refused", "the retry %s of the stopped worker answered %d: %s", e, status, body)
		}
	case wwtN:
		payload := record.SuperviseRequest{Op: "start", Tree: w.Issue, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, Task: wwtNewWork}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return workflow.StartOrOwe(ctx, tx, r.records, w.Issue, payload, time.Now().UTC())
		}); err != nil {
			r.t.Fatalf("UNKNOWN: queue new work for worker 1: %v", err)
		}
		r.wApply("api", intake.ControllerTick{})
	case wwtW:
		r.enqueue(w.Issue, record.SuperviseRequest{Op: "start", Tree: w.Issue, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, News: true})
		r.wApply("api", intake.ControllerTick{})
	case wwtX:
		r.wApply("api", intake.ControllerTick{})
	case wwtZ:
		r.agentShim = nil
		r.restart()
	default:
		r.t.Fatalf("UNKNOWN: no event %q", e)
	}
}

// wRows reads the attempts of each row that the outbox can try now; a leased row reads -1.
func (r *wwtRig) wRows() map[int64]int {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, attempts, lease_token <> '' from outbox where issue = any($1) and kind = any($2)
		and coalesce(payload->>'needsSlot', '') <> 'true'`, r.wIssues(), []string{string(record.OutboxKindSupervise), string(record.OutboxKindWaitDue)})
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	found := map[int64]int{}
	for rows.Next() {
		var id int64
		var attempts int
		var leased bool
		if err := rows.Scan(&id, &attempts, &leased); err != nil {
			r.t.Fatalf("read the outbox: %v", err)
		}
		if leased {
			attempts = -1
		}
		found[id] = attempts
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	return found
}

// wSettle makes every row of both issues due twice, and waits each time until the outbox has tried each row once.
func (r *wwtRig) wSettle() {
	r.t.Helper()
	for range 2 {
		before := r.wRows()
		r.makeDue(record.OutboxKindWaitDue, r.wIssues()...)
		r.makeDue(record.OutboxKindSupervise, r.wIssues()...)
		deadline := time.Now().Add(8 * time.Second)
		for {
			now := r.wRows()
			tried := true
			for id, n := range before {
				if m, ok := now[id]; ok && (m < 0 || m <= n) {
					tried = false
				}
			}
			if tried {
				break
			}
			if time.Now().After(deadline) {
				r.t.Logf("WWT: UNKNOWN: rows not tried again within 8 s: before %v, now %v", before, now)
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		for _, w := range r.workerClaims {
			r.settled(w.Token)
		}
	}
}

func (r *wwtRig) wLaunches() int { return len(r.rt.launchesOf(r.workerClaims[0].Token)) }

func (r *wwtRig) wPlay() {
	r.t.Helper()
	w := r.workerClaims[0]
	if r.agentShim != nil {
		_ = r.agentShim.conn.Close()
		r.agentShim = nil
	}
	launch := lastLaunch(r.t, r.rt.Runtime, w.Token)
	agent := r.dialShim(launch.BootToken)
	r.awaitState(w.Token, supervise.StateShimConnected, "worker 1's shim said hello")
	if r.model.freshPlay {
		r.freshPlays++
		r.sessionID, r.sessionFile = fmt.Sprintf("ses-wwt-fresh-%d", r.freshPlays), fmt.Sprintf("/sessions/wwt-fresh-%d.jsonl", r.freshPlays)
		r.model.freshPlay = false
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: r.sessionID, OmpSessionFile: r.sessionFile, AgentID: r.sessionID, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		r.red("register", "worker 1's register as %s = %d; body %s", r.sessionID, status, body)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatalf("decode the registration %s: %v", body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: w.Token,
		SessionID: r.sessionID, Secret: registration.Secret, Generation: launch.Generation}, false); status != http.StatusNoContent {
		r.red("ready", "worker 1's ready = %d; body %s", status, body)
	}
	_ = agent.conn.SetReadDeadline(time.Time{})
	r.agentShim = agent
	go r.wServe(agent, r.sessionID)
}

// wServe plays the agent's process: it answers each frame, and each prompt with a whole turn.
func (r *wwtRig) wServe(agent *shim, session string) {
	var line []byte
	for {
		part, err := agent.lines.ReadBytes('\n')
		line = append(line, part...)
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		line = nil
		if err != nil {
			continue
		}
		var reply []shimwire.Frame
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			streaming := false
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			r.heardMu.Lock()
			r.heardList = append(r.heardList, wwtPrompt{session: session, text: f.Message})
			r.heardMu.Unlock()
			reply = append(reply, shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}, shimwire.AgentStart{},
				shimwire.AgentEnd{}, shimwire.PromptResult{ID: f.ID, AgentInvoked: true})
		}
		for _, out := range reply {
			if agent.writer.WriteFrame(out) != nil {
				return
			}
		}
	}
}

// wHeard counts the prompts of worker 1 that tell of the end of its wait, and those of them in a fresh session.
func (r *wwtRig) wHeard() (all, fresh, prompts int) {
	r.heardMu.Lock()
	defer r.heardMu.Unlock()
	for _, p := range r.heardList {
		if wwtSays(p.text, 0) {
			all++
			if strings.HasPrefix(p.session, "ses-wwt-fresh") {
				fresh++
			}
		}
	}
	return all, fresh, len(r.heardList)
}

// wOwed says whether worker n holds the word of its wait, or the outbox holds it: each is a hearing still to come.
func (r *wwtRig) wOwed(n int) int {
	r.t.Helper()
	worker := r.workerClaims[n]
	pending := 0
	if held := r.claim(worker.Token); held.Pending != nil && held.Pending.WaitID == wwtWaitID(n) {
		pending = 1
	}
	rows := r.count(`select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'waitId' = $2`, worker.Issue, wwtWaitID(n))
	return max(pending, rows)
}

func (r *wwtRig) wWait(n int) (*record.RunWait, string) {
	r.t.Helper()
	worker := r.workerClaims[n]
	var run record.Run
	var found bool
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, found, err = r.records.RunOfClaim(ctx, tx, worker.Issue, 1, worker.Token)
		return err
	}); err != nil {
		r.t.Fatalf("read the run of worker %d: %v", n+1, err)
	}
	if !found {
		return nil, "no run"
	}
	return run.Wait, fmt.Sprintf("run %v", run.Mark)
}

func wwtWaitText(wait *record.RunWait) string {
	switch {
	case wait == nil:
		return "none"
	case wait.EndedAt == nil:
		return "stands"
	}
	return "ended: " + wait.EndCause
}

func (r *wwtRig) wSnap() string {
	r.t.Helper()
	held := r.claim(r.workerClaims[0].Token)
	wait, run := r.wWait(0)
	other, _ := r.wWait(1)
	all, fresh, prompts := r.wHeard()
	pending := "none"
	if held.Pending != nil {
		pending = fmt.Sprintf("wait %q task %.40q", held.Pending.WaitID, held.Pending.Task)
	}
	rows, err := r.pool.Query(r.ctx, `select id, coalesce(payload->>'op', ''), coalesce(payload->>'waitId', ''), coalesce(payload->>'news', ''),
		coalesce(payload->>'needsSlot', ''), attempts from outbox where issue = $1 and kind = 'supervise' order by id`, r.workerClaims[0].Issue)
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	var starts []string
	for rows.Next() {
		var id int64
		var op, waitID, news, slot string
		var attempts int
		if err := rows.Scan(&id, &op, &waitID, &news, &slot, &attempts); err != nil {
			r.t.Fatalf("read the outbox: %v", err)
		}
		starts = append(starts, fmt.Sprintf("%d:%s/w=%s/n=%s/s=%s/a=%d", id, op, waitID, news, slot, attempts))
	}
	return fmt.Sprintf("worker 1 %s stop=%t launches=%d pending=%s; its wait %s (%s); heard %d (fresh %d) of %d prompts, owed %d; other's wait %s, owed %d; rows %v; model %+v",
		held.State, held.StopHolds(), r.wLaunches(), pending, wwtWaitText(wait), run, all, fresh, prompts, r.wOwed(0), wwtWaitText(other),
		r.wOwed(1), starts, *r.model)
}

func (r *wwtRig) red(check, format string, args ...any) {
	r.t.Helper()
	r.t.Fatalf("RED %s: %s | order %s | after %s | %s", check, fmt.Sprintf(format, args...), r.order.name, strings.Join(r.trail, "-"), r.wSnap())
}

func (r *wwtRig) wStep(e string) {
	r.t.Helper()
	if !r.model.allowed(e) {
		r.t.Fatalf("UNKNOWN: the order %s takes %s where the model allows it not", r.order.name, e)
	}
	r.trail = append(r.trail, e)
	r.wDo(e)
	launch := r.model.apply(e)
	r.wSettle()
	if launch {
		for range 8 {
			if r.wLaunches() >= r.model.launches {
				break
			}
			r.wSettle()
		}
	}
	if got := r.wLaunches(); got != r.model.launches {
		r.red("launch", "worker 1 was launched %d times, want %d", got, r.model.launches)
	}
	if r.wLaunches() > r.plays {
		r.plays = r.wLaunches()
		r.wPlay()
		r.wQuiet()
	}
	if e == wwtS {
		r.heardAtStop, _, _ = r.wHeard()
	}
	r.wCheck()
	r.t.Logf("WWT: after %s: %s", strings.Join(r.trail, "-"), r.wSnap())
}

// wQuiet settles until worker 1 has been prompted nothing new for two passes.
func (r *wwtRig) wQuiet() {
	r.t.Helper()
	_, _, last := r.wHeard()
	for still := 0; still < 2; {
		r.wSettle()
		time.Sleep(200 * time.Millisecond)
		if _, _, now := r.wHeard(); now != last {
			last, still = now, 0
			continue
		}
		still++
	}
}

func (r *wwtRig) wCheck() {
	r.t.Helper()
	m := r.model
	held := r.claim(r.workerClaims[0].Token)
	if m.stopped && (held.State != supervise.StateQueued || !held.StopHolds()) {
		r.red("stop", "worker 1 is %s and its stop holds: %t, want it queued under its stop", held.State, held.StopHolds())
	}
	all, _, _ := r.wHeard()
	if m.stopped && all != r.heardAtStop {
		r.red("heard-under-stop", "worker 1 heard of its wait %d times under its stop, %d before it", all, r.heardAtStop)
	}
	if owed := r.wOwed(0); all+owed > 1 {
		r.wQuiet()
		all, _, _ = r.wHeard()
		if owed = r.wOwed(0); all+owed > 1 {
			r.red("twice", "worker 1 heard of its wait %d times and is owed %d more", all, owed)
		}
	}
	wait, _ := r.wWait(0)
	switch {
	case wait == nil:
		r.red("wait", "worker 1 holds no run")
	case m.end == "" && wait.EndedAt != nil:
		r.red("wait-ended", "the wait of worker 1 ended (%s), want it standing", wait.EndCause)
	case m.end != "" && wait.EndedAt == nil:
		r.red("wait-stands", "the wait of worker 1 stands, want it ended (%s)", m.end)
	case m.end == "msg" && !m.fresh && wait.EndCause != record.WaitTimeCame && wait.EndCause != record.WaitBlockersFinished:
		r.red("end-cause", "the wait of worker 1 ended by %q, want its time or its blockers", wait.EndCause)
	case m.end == "nomsg" && !m.fresh && (wait.EndCause == record.WaitTimeCame || wait.EndCause == record.WaitBlockersFinished):
		r.red("end-cause", "the wait of worker 1 ended by %q, want an end that tells nothing", wait.EndCause)
	}
	other, _ := r.wWait(1)
	owed := r.wOwed(1)
	switch {
	case other == nil:
		r.red("other", "worker 2 holds no run")
	case m.otherOver && (other.EndedAt == nil || owed != 1):
		r.red("other-wakes", "worker 2's wait is %s and it holds %d words of it, want it ended and woken once", wwtWaitText(other), owed)
	case !m.otherOver && other.EndedAt != nil:
		r.red("other-stands", "worker 2's wait is %s, want it standing", wwtWaitText(other))
	}
}

// wClose lifts the stop as a person does, brings every end of the wait, and checks what worker 1 heard; then brings the end
// once more and starts the daemon again, which must add nothing.
func (r *wwtRig) wClose() {
	r.t.Helper()
	r.trail = append(r.trail, "|")
	if r.model.kept() {
		r.wStep(wwtR)
	}
	for i := range r.model.kind {
		if r.model.open[i] {
			r.wStep([]string{wwtFA, wwtFB}[i])
		}
	}
	if !r.model.timeCame {
		r.wStep(wwtT)
	}
	if r.model.stopped {
		r.red("closing", "UNKNOWN: the model holds worker 1 stopped after the closing")
	}
	r.wQuiet()
	all, fresh, _ := r.wHeard()
	owed := r.wOwed(0)
	want := 0
	if r.model.end == "msg" {
		want = 1
	}
	switch {
	case r.model.fresh && fresh != 0:
		r.red("fresh-heard", "worker 1 heard of the wait of its old session %d times in a fresh session", fresh)
	case r.model.fresh && all+owed > 1:
		r.red("twice", "worker 1 heard of its wait %d times and is owed %d", all, owed)
	case !r.model.fresh && all+owed != want:
		r.red("heard", "worker 1 heard of its wait %d times and is owed %d, want %d in all", all, owed, want)
	}
	wait, _ := r.wWait(0)
	if wait == nil || wait.EndedAt == nil {
		r.red("closing-wait", "the wait of worker 1 is %s after the closing, want it ended", wwtWaitText(wait))
	}
	ended := *wait.EndedAt
	r.trail = append(r.trail, "|")
	r.wStep(wwtD)
	if r.model.kind > 0 {
		r.wBlocker(r.blockerKeys[0], "done", "issue.closed")
	}
	r.wStep(wwtZ)
	r.wStep(wwtD)
	r.wQuiet()
	again, _, _ := r.wHeard()
	if now := r.wOwed(0); again != all || now > owed {
		r.red("again", "after the end came again and the daemon started again, worker 1 heard %d and is owed %d, before %d and %d", again, now, all, owed)
	}
	if later, _ := r.wWait(0); later == nil || later.EndedAt == nil || !later.EndedAt.Equal(ended) {
		r.red("again", "the wait of worker 1 is %s after the end came again, before it ended at %v", wwtWaitText(later), ended)
	}
	r.t.Logf("WWT: GREEN %s", r.order.name)
}
