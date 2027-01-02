package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Scratch test of INFRA-8609, not for merge: a worker that runs nothing starts only with the admission slot of its issue.

const (
	fjtS  = "S"  // a person stops worker 1
	fjtE  = "E"  // the daemon ends the session of worker 1
	fjtRF = "RF" // a person retries worker 1 in a fresh session
	fjtCF = "CF" // the controller asks for a fresh session of worker 1
	fjtR  = "R"  // a person retries worker 1
	fjtFA = "FA" // blocker A finishes
	fjtFB = "FB" // blocker B finishes
	fjtOA = "OA" // blocker A opens again
	fjtOB = "OB" // blocker B opens again
	fjtFF = "FF" // the issue that holds the only slot gives it up
	fjtT  = "T"  // the time of the waits comes
	fjtN  = "N"  // new work for worker 1
	fjtZ  = "Z"  // the daemon starts again
	fjtX  = "X"  // another fact

	fjtParallel = 10
	fjtShards   = 8
	fjtRandom   = 120
	fjtNewWork  = "FJT new work: look again at the first part."
	fjtWaitText = "the merge window of fjt"
)

// fjtKind is how an order begins. Each begins with worker 1 idle; failed begins with it failed.
type fjtKind struct {
	name     string
	blockers int
	declared bool // the worker waits, so its issue gave its slot up; else the issue holds its slot
	open     bool // the blockers are open at the start
	full     bool // another issue holds the only slot
	failed   bool
	ended    bool // the daemon has ended its session
}

var fjtKinds = map[string]fjtKind{
	"T":  {name: "T", declared: true},
	"B1": {name: "B1", blockers: 1, declared: true, open: true},
	"B2": {name: "B2", blockers: 2, declared: true, open: true},
	"H":  {name: "H", blockers: 1},
	"F":  {name: "F", declared: true, full: true},
	"L":  {name: "L", blockers: 1, open: true, full: true},
	"KL": {name: "KL", blockers: 1, open: true, full: true, failed: true},
	"KT": {name: "KT", declared: true, failed: true},
	"KB": {name: "KB", blockers: 1, declared: true, open: true, failed: true},
	"KH": {name: "KH", blockers: 1, failed: true},
	"GB": {name: "GB", blockers: 1, declared: true, open: true, ended: true},
	"GH": {name: "GH", blockers: 1, ended: true},
}

func fjtWaitID(n int) string { return fmt.Sprintf("fjt-wait-%d", n+1) }

type fjtModel struct {
	kind     fjtKind
	open     [2]bool
	full     bool
	down     string // "", "stop", "end", "fail"
	queued   bool   // a retry or new work came after the worker went down
	timeCame bool
	end      string // "", "msg" (the worker is to hear of it), "nomsg"
	fresh    bool   // the session that declared the wait is left behind
	forgot   bool   // the next launch is in a new session
	retried  bool   // a retry came since the last launch
	news     bool   // new work came since the last launch
	launches int
	other    bool // the wait of worker 2 is over
}

func newFJTModel(kind fjtKind) *fjtModel {
	m := &fjtModel{kind: kind, full: kind.full}
	for i := range kind.blockers {
		m.open[i] = kind.open
	}
	if kind.failed {
		m.down = "fail"
	}
	if kind.ended {
		m.down = "end"
	}
	if !kind.declared {
		m.end, m.timeCame = "nomsg", true
	}
	return m
}

func (m *fjtModel) anyOpen() bool { return m.open[0] || m.open[1] }

// free says that the issue can get a slot. An issue whose declared wait ended gets its slot back also where all are taken
// (admit.capHold: DeclaredWaitReturns); one that only its blockers kept from its slot waits for a free one.
func (m *fjtModel) free() bool { return !m.anyOpen() && (!m.full || m.kind.declared) }
func (m *fjtModel) kept() bool { return m.down == "stop" && !m.queued }
func (m *fjtModel) over() bool { return m.timeCame || m.kind.blockers > 0 && !m.anyOpen() }
func (m *fjtModel) soft() bool { return m.down == "end" || m.down == "fail" }

func (m *fjtModel) allowed(e string) bool {
	switch e {
	case fjtS:
		return !m.kept()
	case fjtE:
		return m.down == ""
	case fjtT:
		return !m.timeCame
	case fjtFA:
		return m.kind.blockers >= 1 && m.open[0]
	case fjtFB:
		return m.kind.blockers >= 2 && m.open[1]
	case fjtOA:
		return m.kind.blockers >= 1 && !m.open[0]
	case fjtOB:
		return m.kind.blockers >= 2 && !m.open[1]
	case fjtFF:
		return m.full
	case fjtR, fjtRF, fjtCF:
		return m.down != ""
	}
	return true
}

func (m *fjtModel) apply(e string) {
	switch e {
	case fjtS:
		m.down, m.queued = "stop", false
	case fjtE:
		m.down, m.queued = "end", false
	case fjtT:
		m.timeCame = true
	case fjtFA:
		m.open[0] = false
	case fjtFB:
		m.open[1] = false
	case fjtOA:
		m.open[0] = true
	case fjtOB:
		m.open[1] = true
	case fjtFF:
		m.full = false
	case fjtR:
		m.queued, m.retried = true, true
	case fjtRF, fjtCF:
		m.queued, m.retried, m.fresh, m.forgot = true, true, true, true
		if m.end == "" {
			m.end = "nomsg"
		}
	case fjtN:
		m.news = true
		if m.down != "" {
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
		m.other = true
	}
}

// likelyStarts is for the generator alone: it says that the worker probably runs again, so that the next events fit.
func (m *fjtModel) likelyStarts() {
	if m.down != "" && m.queued && m.free() && m.end != "" {
		m.ran()
	}
}

func (m *fjtModel) ran() {
	m.launches++
	m.down, m.queued, m.forgot, m.retried, m.news = "", false, false, false, false
}

type fjtOrder struct {
	name   string
	kind   fjtKind
	events []string
}

func fjtGrow(kind fjtKind, alphabet []string, depth int, keep func([]string) bool, add func([]string)) {
	var grow func(prefix []string)
	grow = func(prefix []string) {
		if len(prefix) > 0 && keep(prefix) {
			add(slices.Clone(prefix))
		}
		if len(prefix) == depth {
			return
		}
		m := newFJTModel(kind)
		for _, e := range prefix {
			m.apply(e)
			m.likelyStarts()
		}
		for _, e := range alphabet {
			if m.allowed(e) {
				grow(append(slices.Clone(prefix), e))
			}
		}
	}
	grow(nil)
}

func fjtOrders() []fjtOrder {
	var orders []fjtOrder
	seen := map[string]bool{}
	add := func(set string, kind fjtKind, events []string) {
		id := kind.name + ":" + strings.Join(events, "-")
		if seen[id] {
			return
		}
		seen[id] = true
		orders = append(orders, fjtOrder{name: fmt.Sprintf("q%d.%s.%s", len(orders)%fjtShards, set, id), kind: kind, events: events})
	}
	// A retry in a fresh session comes after the worker went down, at the start for a failed one.
	after := func(down, fresh string) func([]string) bool {
		return func(events []string) bool {
			at := 0
			if down != "" {
				if at = slices.Index(events, down); at < 0 {
					return false
				}
			}
			return slices.Contains(events[at:], fresh)
		}
	}
	exhaust := func(set, kind string, depth int, down, fresh string, alphabet ...string) {
		k := fjtKinds[kind]
		fjtGrow(k, alphabet, depth, after(down, fresh), func(events []string) { add(set, k, events) })
	}
	exhaust("ex", "B1", 4, fjtS, fjtRF, fjtS, fjtRF, fjtR, fjtFA, fjtOA, fjtT, fjtN, fjtZ, fjtX)
	exhaust("ex", "B2", 4, fjtS, fjtRF, fjtS, fjtRF, fjtR, fjtFA, fjtFB, fjtOA, fjtT, fjtN, fjtZ, fjtX)
	exhaust("ex", "T", 4, fjtS, fjtRF, fjtS, fjtRF, fjtR, fjtT, fjtN, fjtZ, fjtX)
	exhaust("ex", "H", 4, fjtS, fjtRF, fjtS, fjtRF, fjtR, fjtFA, fjtOA, fjtN, fjtZ)
	exhaust("ex", "F", 4, fjtS, fjtRF, fjtS, fjtRF, fjtR, fjtFF, fjtT, fjtN, fjtZ)
	for _, kind := range []string{"B1", "T", "H", "F"} {
		exhaust("ctl", kind, 3, fjtS, fjtCF, fjtS, fjtCF, fjtR, fjtRF, fjtFA, fjtFF, fjtT)
	}
	for _, kind := range []string{"B1", "T", "H", "F"} {
		exhaust("end", kind, 3, fjtE, fjtRF, fjtE, fjtS, fjtRF, fjtR, fjtFA, fjtFF, fjtT, fjtZ, fjtX)
	}
	for _, kind := range []string{"KB", "KT", "KH"} {
		exhaust("fail", kind, 3, "", fjtRF, fjtS, fjtRF, fjtR, fjtFA, fjtT, fjtZ, fjtX)
	}
	exhaust("word", "B1", 3, fjtE, fjtT, fjtE, fjtT, fjtR, fjtX)
	exhaust("word", "KB", 2, "", fjtT, fjtT, fjtR, fjtX)
	// The retry in the worker's own session, as the control of the rig.
	for _, kind := range []string{"B1", "T", "H", "F"} {
		exhaust("own", kind, 2, fjtS, fjtR, fjtS, fjtR, fjtFA, fjtFF, fjtT)
	}
	rng := rand.New(rand.NewPCG(8609, 20270102))
	alphabet := []string{fjtS, fjtS, fjtS, fjtE, fjtRF, fjtRF, fjtRF, fjtCF, fjtR, fjtFA, fjtFB, fjtOA, fjtOB, fjtFF, fjtT, fjtN, fjtZ, fjtX}
	kinds := []string{"B1", "B1", "B2", "B2", "T", "H", "F", "KB"}
	for i := 0; i < fjtRandom; {
		kind := fjtKinds[kinds[rng.IntN(len(kinds))]]
		m := newFJTModel(kind)
		var events []string
		length := 5 + rng.IntN(7)
		for len(events) < length {
			e := alphabet[rng.IntN(len(alphabet))]
			if !m.allowed(e) {
				continue
			}
			events = append(events, e)
			m.apply(e)
			m.likelyStarts()
		}
		if !slices.Contains(events, fjtRF) && !slices.Contains(events, fjtCF) {
			continue
		}
		add("rnd", kind, events)
		i++
	}
	// The issue is blocked, or it is not and waits because another issue holds the only slot.
	exhaust("full", "L", 4, fjtS, fjtRF, fjtS, fjtRF, fjtFA, fjtOA, fjtFF)
	exhaust("full", "L", 3, fjtS, fjtRF, fjtS, fjtRF, fjtR, fjtFA, fjtFF, fjtN, fjtZ, fjtX)
	exhaust("full", "L", 3, fjtS, fjtCF, fjtS, fjtCF, fjtFA, fjtFF)
	exhaust("full", "L", 3, fjtE, fjtRF, fjtE, fjtRF, fjtFA, fjtFF)
	exhaust("full", "KL", 3, "", fjtRF, fjtS, fjtRF, fjtFA, fjtFF)
	return orders
}

func TestFJTOrders(t *testing.T) {
	orders := fjtOrders()
	t.Logf("FJT: %d orders", len(orders))
	work := make(chan fjtOrder)
	var wg sync.WaitGroup
	for range fjtParallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for o := range work {
				t.Run(o.name, func(t *testing.T) { runFJTOrder(t, o) })
			}
		}()
	}
	for _, o := range orders {
		work <- o
	}
	close(work)
	wg.Wait()
}

func runFJTOrder(t *testing.T, o fjtOrder) {
	r := newFJTRig(t, o.kind, o.name, nil)
	for _, e := range o.events {
		if !r.model.allowed(e) {
			r.trail = append(r.trail, "("+e+")")
			continue
		}
		r.step(e)
	}
	r.closing()
	t.Logf("FJT: GREEN %s | %s", o.name, strings.Join(r.trail, "-"))
}

type fjtPrompt struct {
	session, text string
	launch        int
}

type fjtRig struct {
	*pauseDaemonRig
	model    *fjtModel
	name     string
	blockers []string
	workers  []supervise.Claim
	filler   *supervise.Claim
	factSeq  int64
	session  string
	file     string
	freshN   int
	shim     *shim
	trail    []string
	answer   string // what the last retry's answer got wrong

	launchMu sync.Mutex
	slotAt   [2][]string  // for each launch of each worker: "slot", "none" or why it is unknown
	word     map[int]bool // the launches of an ended or failed worker that the word of its wait made without a slot

	heardMu sync.Mutex
	heard   []fjtPrompt
}

func newFJTRig(t *testing.T, kind fjtKind, name string, shape func(*fjtRig)) *fjtRig {
	t.Helper()
	tune := func(cfg *config.Config) {
		if kind.full {
			cfg.AdmissionCap = 1
		}
	}
	r := &fjtRig{pauseDaemonRig: newPauseDaemonRig(t, tune), model: newFJTModel(kind), name: name, factSeq: 100}
	r.o.outboxSweep = 300 * time.Millisecond
	seen := func(context.Context) error { r.seesLaunch(); return nil }
	r.rt.OnSpawn, r.rt.OnResume = seen, seen
	for n := range kind.blockers {
		r.blockers = append(r.blockers, r.issue(8+n))
	}
	count := 2
	if kind.full || !kind.declared {
		count = 1
	}
	for n := range count {
		worker := r.seedWorker(r.issue(n+1), kind.failed && n == 0, kind.ended && n == 0)
		r.workers = append(r.workers, worker)
	}
	if kind.full {
		blockers := r.blockers
		r.blockers = nil // nothing blocks the issue that holds the only slot
		filler := r.seedWorker(r.issue(5), false, false)
		r.filler, r.blockers = &filler, blockers
	}
	r.session, r.file = r.workers[0].Session, r.workers[0].SessionFile
	if kind.failed {
		// The seed of the step queues its start, which would start the failed worker as the daemon boots, before any event.
		if _, err := r.pool.Exec(r.ctx, `delete from outbox where kind = 'supervise' and issue = $1`, r.workers[0].Issue); err != nil {
			t.Fatal(err)
		}
	}
	if shape != nil {
		shape(r)
	}
	r.boot()
	if kind.declared {
		for n, worker := range r.workers {
			r.declares(worker, fjtWaitID(n), fjtWaitText, time.Hour)
		}
		for n := range r.workers {
			if wait := r.waitOf(n); wait == nil || wait.EndedAt != nil || len(wait.Blockers) != kind.blockers {
				t.Fatalf("UNKNOWN: the declared wait of worker %d is %+v, want it standing with %d blockers", n+1, wait, kind.blockers)
			}
		}
		given := testwait.Holds(8*time.Second, 400*time.Millisecond, func() bool {
			if !r.slot(r.workers[0].Issue) {
				return true
			}
			r.tick()
			return false
		})
		if !given && kind.full && kind.declared {
			if _, err := r.pool.Exec(r.ctx, `delete from slots where issue = $1`, r.workers[0].Issue); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				r.tick()
				time.Sleep(300 * time.Millisecond)
			}
			given = !r.slot(r.workers[0].Issue)
		}
		t.Logf("FJT: the issue of worker 1 gave its slot up for its wait: %t", given)
		if !given && (kind.open || kind.full) {
			t.Fatalf("UNKNOWN: the issue of worker 1 holds a slot after its wait was declared")
		}
	} else if kind.open {
		if !testwait.Holds(8*time.Second, 400*time.Millisecond, func() bool {
			if !r.slot(r.workers[0].Issue) {
				return true
			}
			r.tick()
			return false
		}) {
			t.Fatalf("UNKNOWN: the blocked issue of worker 1 still holds a slot")
		}
	} else if !r.slot(r.workers[0].Issue) {
		t.Fatalf("UNKNOWN: the issue of worker 1 holds no slot at the start")
	}
	if kind.full && !r.slot(r.filler.Issue) {
		t.Fatalf("UNKNOWN: the other issue does not hold the only slot")
	}
	return r
}

func (r *fjtRig) seedWorker(key string, failed, ended bool) supervise.Claim {
	r.t.Helper()
	worker := r.running(key, claim.RoleImplementer, supervise.StateIdle)
	worker.LaunchProfile = runtime.RebuiltRoleProfile
	worker.SessionRun.Profile = worker.LaunchProfile
	if ended {
		worker.State, worker.Locator, worker.BootTokenHash = supervise.StateQueued, nil, nil
	}
	if failed {
		worker.State, worker.Locator, worker.BootTokenHash = supervise.StateFailed, nil, nil
		worker.Failure, worker.FailureCause, worker.FailedAt = "its process died", supervise.CauseDied, time.Now().UTC()
		worker.Budgets = supervise.Budgets{Deaths: 3}
	}
	r.seed(r.root(key, phase.Implementing), worker, r.running(key, claim.RoleArchitect, supervise.StateIdle))
	if len(r.blockers) > 0 {
		r.blockedBy(key)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, r.records, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement " + key + "."}, time.Time{})
		return err
	}); err != nil {
		r.t.Fatalf("enter the step of %s: %v", key, err)
	}
	return worker
}

func (r *fjtRig) declares(worker supervise.Claim, id, on string, ahead time.Duration) {
	r.t.Helper()
	run := openRunOf(r.t, r.pool, r.records, worker.Issue, worker.Token)
	now := r.clock.Now().UTC()
	r.applyFact("api", "wait-declared:"+id, intake.WaitDeclared{Run: run.Ref, Claim: worker.Token, Generation: worker.Generation,
		Session: worker.Session, ID: id, WaitingOn: on, At: now, WakeAt: now.Add(ahead), TakenEntry: run.Entry.Entry})
}

func (r *fjtRig) blockedBy(key string) {
	r.t.Helper()
	status := "done"
	if r.model.kind.open {
		status = "in_progress"
	}
	for _, b := range r.blockers {
		r.board.place(b, status, "", false)
	}
	r.board.block(key, slices.Clone(r.blockers))
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: r.project, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry(slices.Clone(r.blockers))}); err != nil {
			return err
		}
		for _, b := range r.blockers {
			if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: b, Project: r.project, Seq: 1,
				Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("mirror what %s waits on: %v", key, err)
	}
}

func (r *fjtRig) blocker(n int, status, kind string) {
	r.t.Helper()
	key := r.blockers[n]
	r.factSeq++
	r.board.place(key, status, "", false)
	r.board.sequence(key, "V", r.factSeq)
	r.applyFact("dispatch", fmt.Sprintf("fjt-blocker-%d", r.factSeq), intake.DispatchIssue{Key: key, Seq: r.factSeq,
		Type: kind, Status: status, Title: key, Rank: "V"})
}

func (r *fjtRig) tick() {
	r.t.Helper()
	r.factSeq++
	r.pauseDaemonRig.mu.Lock()
	apply := r.apply
	r.pauseDaemonRig.mu.Unlock()
	if result, err := apply(r.ctx, "api", fmt.Sprintf("fjt-tick-%d", r.factSeq), intake.ControllerTick{}); err != nil || result.Refusal != nil {
		r.t.Logf("FJT: the tick answered %v, refusal %+v", err, result.Refusal)
	}
}

// seesLaunch runs as the runtime is asked for a process: it reads whether the issue holds its slot at that moment.
func (r *fjtRig) seesLaunch() {
	calls := r.rt.Calls()
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	for n, w := range r.workers {
		made := 0
		for _, call := range calls {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == w.Token {
				made++
			}
		}
		for len(r.slotAt[n]) < made {
			var held int
			at := "none"
			if err := r.pool.QueryRow(context.Background(), `select count(*) from slots where issue = $1`, w.Issue).Scan(&held); err != nil {
				at = "unknown: " + err.Error()
			} else if held > 0 {
				at = "slot"
			}
			r.slotAt[n] = append(r.slotAt[n], at)
		}
	}
}

func (r *fjtRig) slotsAtLaunch(n int) []string {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	return slices.Clone(r.slotAt[n])
}

func (r *fjtRig) slot(issue string) bool {
	r.t.Helper()
	return r.count(`select count(*) from slots where issue = $1`, issue) > 0
}

func (r *fjtRig) grant() string {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants", map[string]any{}, true)
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); err != nil || status != http.StatusOK || grant.GrantID == "" {
		r.t.Fatalf("UNKNOWN: the controller's grant = %d %s (%v)", status, body, err)
	}
	return grant.GrantID
}

// retry asks for worker 1 again, and returns the status and what the answer says of the phase.
func (r *fjtRig) retry(e string) (status int, note, body string) {
	r.t.Helper()
	w := r.workers[0]
	var raw []byte
	if e == fjtCF {
		status, raw = r.d.request(http.MethodPost, "/legion/v1/claims/fresh-session",
			api.ClaimRequest{GrantID: r.grant(), Issue: w.Issue, Role: string(w.Role)}, false)
	} else {
		status, raw = r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(w.Token)+"/retry",
			api.RetryRequest{FreshSession: e == fjtRF}, true)
	}
	var said struct {
		PhaseNotRestarted string `json:"phaseNotRestarted"`
	}
	_ = json.Unmarshal(raw, &said)
	return status, said.PhaseNotRestarted, string(raw)
}

var fjtWaitsFor = regexp.MustCompile(`waits for an admission slot of (\S+), which holds none(?: and waits on ([^;]+))?;`)

// judgeAnswer says what is wrong with the answer of a retry. The issue held its slot before the request, or it can get one
// in the request, or it can get none.
func (r *fjtRig) judgeAnswer(e string, heldBefore bool, status int, note, body string) string {
	w, m := r.workers[0], r.model
	if status != http.StatusOK && status != http.StatusAccepted {
		return fmt.Sprintf("the %s answered %d: %.400s", e, status, body)
	}
	if heldBefore {
		if note != "" {
			return fmt.Sprintf("the issue holds its slot, and the %s says %q", e, note)
		}
		return ""
	}
	if note == "" {
		if !m.free() {
			return fmt.Sprintf("the issue can get no slot, and the %s says nothing of it: %.400s", e, body)
		}
		return ""
	}
	said := fjtWaitsFor.FindStringSubmatch(note)
	if said == nil || said[1] != w.Issue {
		return fmt.Sprintf("the %s says %q, want the wait for the slot of %s", e, note, w.Issue)
	}
	var named, open []string
	if said[2] != "" {
		named = strings.Split(said[2], ", ")
	}
	for i, b := range r.blockers {
		if m.open[i] {
			open = append(open, b)
		}
	}
	slices.Sort(named)
	slices.Sort(open)
	if !slices.Equal(named, open) {
		return fmt.Sprintf("the %s names the blockers %v, want %v: %q", e, named, open, note)
	}
	stays := string(w.Token) + " stays "
	if !strings.HasPrefix(note, stays) {
		return fmt.Sprintf("the %s says %q, want that the worker stays down", e, note)
	}
	left := strings.Contains(note, "left behind")
	if want := e != fjtR && !m.forgot; left != want {
		return fmt.Sprintf("the %s says %q; it tells of a session left behind: %t, want %t", e, note, left, want)
	}
	return ""
}

func (r *fjtRig) do(e string) {
	r.t.Helper()
	w := r.workers[0]
	switch e {
	case fjtS:
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(w.Token)+"/stop", nil, true)
		if status != http.StatusOK && status != http.StatusAccepted {
			r.t.Fatalf("UNKNOWN: the stop answered %d: %s", status, body)
		}
		r.eventually("the stop of worker 1", func() bool {
			held := r.claim(w.Token)
			return held.State == supervise.StateQueued && held.StopHolds()
		})
	case fjtE:
		r.handle(w.Token, supervise.RequestEnd{Claim: w.Token, Reason: "the daemon ended the session"})
		r.eventually("the end of the session of worker 1", func() bool { return r.claim(w.Token).State == supervise.StateQueued })
	case fjtR, fjtRF, fjtCF:
		before := r.slot(w.Issue)
		status, note, body := r.retry(e)
		r.answer = r.judgeAnswer(e, before, status, note, body)
		r.t.Logf("FJT: %s answered %d, slot before %t: %q", e, status, before, note)
	case fjtFA:
		r.blocker(0, "done", "issue.closed")
	case fjtFB:
		r.blocker(1, "done", "issue.closed")
	case fjtOA:
		r.blocker(0, "in_progress", "issue.updated")
	case fjtOB:
		r.blocker(1, "in_progress", "issue.updated")
	case fjtFF:
		r.declares(*r.filler, "fjt-filler", "a day of rest", 20*time.Hour)
	case fjtT:
		r.clock.advance(time.Hour + time.Second)
	case fjtN:
		payload := record.SuperviseRequest{Op: "start", Tree: w.Issue, Role: claim.RoleImplementer, Generation: 1,
			Phase: phase.Implementing, Task: fjtNewWork}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return workflow.StartOrOwe(ctx, tx, r.records, w.Issue, payload, time.Now().UTC())
		}); err != nil {
			r.t.Fatalf("UNKNOWN: queue new work for worker 1: %v", err)
		}
		r.tick()
	case fjtX:
		r.tick()
	case fjtZ:
		r.shim = nil
		r.restart()
	default:
		r.t.Fatalf("UNKNOWN: no event %q", e)
	}
}

func (r *fjtRig) issues() []string {
	var keys []string
	for _, w := range r.workers {
		keys = append(keys, w.Issue)
	}
	return keys
}

// rows reads the attempts of each row that the outbox can try now; a leased row reads -1.
func (r *fjtRig) rows() map[int64]int {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, attempts, lease_token <> '' from outbox where issue = any($1) and kind = any($2)
		and (coalesce(payload->>'needsSlot', '') <> 'true' or exists (select 1 from slots where slots.issue = outbox.issue))`,
		r.issues(), []string{string(record.OutboxKindSupervise), string(record.OutboxKindWaitDue)})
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

// settle makes every row of the workers' issues due, and waits until the outbox has tried each once.
func (r *fjtRig) settle() {
	r.t.Helper()
	before := r.rows()
	r.makeDue(record.OutboxKindWaitDue, r.issues()...)
	r.makeDue(record.OutboxKindSupervise, r.issues()...)
	deadline := time.Now().Add(6 * time.Second)
	for {
		now := r.rows()
		tried := true
		for id, n := range before {
			if m, ok := now[id]; ok && (m < 0 || m <= n) {
				tried = false
			}
		}
		if tried || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, w := range r.workers {
		r.settled(w.Token)
	}
}

func (r *fjtRig) launches() int { return len(r.rt.launchesOf(r.workers[0].Token)) }

func (r *fjtRig) red(check, format string, args ...any) {
	r.t.Helper()
	r.t.Fatalf("RED %s: %s | order %s | after %s | %s", check, fmt.Sprintf(format, args...), r.name, strings.Join(r.trail, "-"), r.snap())
}

func (r *fjtRig) snap() string {
	r.t.Helper()
	held := r.claim(r.workers[0].Token)
	pending := "none"
	if held.Pending != nil {
		pending = fmt.Sprintf("wait %q task %.60q", held.Pending.WaitID, held.Pending.Task)
	}
	rows, err := r.pool.Query(r.ctx, `select id, coalesce(payload->>'op', ''), coalesce(payload->>'waitId', ''),
		coalesce(payload->>'needsSlot', ''), attempts, coalesce(payload->>'task', ''), coalesce(last_error, '') from outbox where issue = $1 and kind = 'supervise' order by id`, r.workers[0].Issue)
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	var starts []string
	for rows.Next() {
		var id int64
		var op, waitID, slot, task, last string
		var attempts int
		if err := rows.Scan(&id, &op, &waitID, &slot, &attempts, &task, &last); err != nil {
			r.t.Fatalf("read the outbox: %v", err)
		}
		starts = append(starts, fmt.Sprintf("%d:%s/w=%s/s=%s/a=%d/%.50q/%.80q", id, op, waitID, slot, attempts, task, last))
	}
	wait := "none"
	if w := r.waitOf(0); w != nil {
		wait = "stands"
		if w.EndedAt != nil {
			wait = "ended: " + w.EndCause
		}
	}
	return fmt.Sprintf("worker 1 %s stop=%t session=%q slot=%t launches=%d %v pending=%s wait %s; rows %v; model %+v", held.State, held.StopHolds(), held.Session,
		r.slot(r.workers[0].Issue), r.launches(), r.slotsAtLaunch(0), pending, wait, starts, *r.model)
}

func (r *fjtRig) waitOf(n int) *record.RunWait {
	r.t.Helper()
	worker := r.workers[n]
	var run record.Run
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, _, err = r.records.RunOfClaim(ctx, tx, worker.Issue, 1, worker.Token)
		return err
	}); err != nil {
		r.t.Fatalf("read the run of worker %d: %v", n+1, err)
	}
	return run.Wait
}

func (r *fjtRig) step(e string) {
	r.t.Helper()
	r.trail = append(r.trail, e)
	before := r.slot(r.workers[0].Issue)
	r.answer = ""
	r.do(e)
	r.model.apply(e)
	r.judge(before)
	if r.answer != "" {
		r.red("answer", "%s", r.answer)
	}
	r.rests(e)
	r.t.Logf("FJT: after %s: %s", strings.Join(r.trail, "-"), r.snap())
}

// judge gives the daemon time, and compares the launches of worker 1 with the slot that its issue holds.
func (r *fjtRig) judge(heldBefore bool) {
	r.t.Helper()
	m, issue := r.model, r.workers[0].Issue
	began := time.Now()
	deadline := began.Add(30 * time.Second)
	calm := 0
	for round := 0; ; round++ {
		r.settle()
		held, got := r.slot(issue), r.launches()
		if held && !heldBefore && !m.free() {
			r.red("slot-while-none-free", "the issue got a slot while a blocker is open or all slots are taken")
		}
		if got > m.launches {
			r.launched(got)
			return
		}
		needs := m.down != "" && m.queued && (held || m.free() && m.end != "")
		if needs {
			calm = 0
			if time.Now().After(deadline) {
				r.red("no-start", "worker 1 did not start within 30 s: the issue holds its slot: %t", held)
			}
			if round >= 4 && round%2 == 0 {
				r.clock.advance(time.Second)
			}
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if calm++; calm >= 2 && time.Since(began) > 1200*time.Millisecond {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func (r *fjtRig) launched(got int) {
	r.t.Helper()
	m, w := r.model, r.workers[0]
	if got > m.launches+1 {
		r.red("launch-twice", "worker 1 was launched %d times, want %d", got, m.launches+1)
	}
	at := r.slotsAtLaunch(0)
	if len(at) < got {
		r.red("unknown", "UNKNOWN: %d launches and %d readings of the slot", got, len(at))
	}
	if at[got-1] == "none" && m.soft() && !m.fresh && slices.Contains([]string{fjtT, fjtFA, fjtFB}, r.trail[len(r.trail)-1]) {
		if r.word == nil {
			r.word = map[int]bool{}
		}
		r.word[got-1] = true
		r.t.Logf("FJT: WORD-START: the word of the wait started the %s worker without a slot | order %s | after %s", map[string]string{"end": "ended", "fail": "failed"}[m.down], r.name,
			strings.Join(r.trail, "-"))
	} else if at[got-1] != "slot" {
		r.red("launch-without-slot", "worker 1 was launched while its issue held no slot (%s)", at[got-1])
	}
	if !m.queued && !m.soft() {
		r.red("launch", "worker 1 was launched and nothing asked for it")
	}
	spec := lastLaunch(r.t, r.rt.Runtime, w.Token)
	resumes := []string{spec.ResumeSession, spec.ResumeSessionID, spec.ResumeSessionFile}
	if m.forgot {
		if slices.ContainsFunc(resumes, func(s string) bool { return s != "" }) {
			r.red("session", "worker 1 was launched to resume %q, want a new session", resumes)
		}
		r.freshN++
		r.session, r.file = fmt.Sprintf("ses-fjt-fresh-%d", r.freshN), fmt.Sprintf("/sessions/fjt-fresh-%d.jsonl", r.freshN)
	} else if !slices.Contains(resumes, r.session) && !slices.Contains(resumes, r.file) {
		r.red("session", "worker 1 was launched to resume %q, want its own session %s", resumes, r.session)
	}
	if words := fmt.Sprintf("%+v %v", spec.Prompt, spec.Env); m.fresh && fjtOldWait(words) {
		r.red("fresh-heard", "the launch of a fresh session tells of the old wait: %.600s", words)
	}
	retried, news, self := m.retried, m.news, !m.queued
	m.ran()
	r.play(spec)
	r.quiet()
	task, fresh, all := r.prompts(got)
	switch {
	case all == 0 && !self:
		r.red("task", "worker 1 was launched and was prompted nothing")
	case task > 1 || fresh > 1:
		r.red("task-twice", "worker 1 was given its task %d times and the new work %d times in one launch: %q", task, fresh, r.texts(got))
	case m.fresh && retried && !news && task != 1:
		r.red("task", "worker 1 was given its task %d times in its fresh session, want once: %q", task, r.texts(got))
	case news && task+fresh == 0:
		r.red("task", "worker 1 was given neither its task nor the new work: %q", r.texts(got))
	}
	r.t.Logf("FJT: launch %d, slot %s, resumes %q, prompts %q", got, at[got-1], resumes, r.texts(got))
}

func fjtOldWait(text string) bool {
	return strings.Contains(text, fjtWaitID(0)) || strings.Contains(text, fjtWaitText) || strings.Contains(text, "The time of your wait") ||
		strings.Contains(text, "Every issue that blocked yours")
}

func (r *fjtRig) prompts(launch int) (task, news, all int) {
	r.heardMu.Lock()
	defer r.heardMu.Unlock()
	for _, p := range r.heard {
		if p.launch != launch {
			continue
		}
		all++
		task += strings.Count(p.text, "Implement "+r.workers[0].Issue+".")
		news += strings.Count(p.text, fjtNewWork)
	}
	return task, news, all
}

func (r *fjtRig) texts(launch int) []string {
	r.heardMu.Lock()
	defer r.heardMu.Unlock()
	var texts []string
	for _, p := range r.heard {
		if p.launch == launch {
			texts = append(texts, fmt.Sprintf("%.1800s", p.text))
		}
	}
	return texts
}

func (r *fjtRig) play(spec runtime.SpawnSpec) {
	r.t.Helper()
	w := r.workers[0]
	if r.shim != nil {
		_ = r.shim.conn.Close()
		r.shim = nil
	}
	agent := r.dialShim(spec.BootToken)
	r.awaitState(w.Token, supervise.StateShimConnected, "worker 1's shim said hello")
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: spec.BootToken,
		SessionID: r.session, OmpSessionFile: r.file, AgentID: r.session, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		r.red("register", "worker 1's register as %s = %d; body %s", r.session, status, body)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatalf("decode the registration %s: %v", body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: w.Token,
		SessionID: r.session, Secret: registration.Secret, Generation: spec.Generation}, false); status != http.StatusNoContent {
		r.red("ready", "worker 1's ready = %d; body %s", status, body)
	}
	_ = agent.conn.SetReadDeadline(time.Time{})
	r.shim = agent
	go r.serve(agent, r.session, r.launches())
}

// serve plays the agent's process: it answers each frame, and each prompt with a whole turn.
func (r *fjtRig) serve(agent *shim, session string, launch int) {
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
			r.heard = append(r.heard, fjtPrompt{session: session, text: f.Message, launch: launch})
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

func (r *fjtRig) promptCount() int {
	r.heardMu.Lock()
	defer r.heardMu.Unlock()
	return len(r.heard)
}

// quiet settles until worker 1 has been prompted nothing new for three passes.
func (r *fjtRig) quiet() {
	r.t.Helper()
	last := r.promptCount()
	for still := 0; still < 3; {
		r.settle()
		time.Sleep(200 * time.Millisecond)
		if now := r.promptCount(); now != last {
			last, still = now, 0
			continue
		}
		still++
	}
}

// rests checks what holds between two events.
func (r *fjtRig) rests(e string) {
	r.t.Helper()
	m, w := r.model, r.workers[0]
	held := r.claim(w.Token)
	switch m.down {
	case "stop":
		if held.State != supervise.StateQueued || !held.StopHolds() {
			r.red("stop", "worker 1 is %s and its stop holds: %t, want it queued under its stop", held.State, held.StopHolds())
		}
	case "end", "fail":
		if !supervise.RunsNothingState(held.State) {
			r.red("down", "worker 1 is %s, want it to run nothing", held.State)
		}
	case "":
		if held.StopHolds() {
			r.red("stop", "worker 1 runs and its stop holds")
		}
	}
	if m.down != "" {
		if m.forgot && (held.Session != "" || held.SessionFile != "") {
			r.red("forget", "after the fresh retry worker 1 records the session %q (%q), want it left behind", held.Session, held.SessionFile)
		}
		if !m.forgot && held.Session != r.session {
			r.red("forget", "worker 1 records the session %q, want %q: no fresh session was asked", held.Session, r.session)
		}
	}
	r.heardMu.Lock()
	heard := slices.Clone(r.heard)
	r.heardMu.Unlock()
	words := 0
	for _, p := range heard {
		if fjtOldWait(p.text) {
			words++
			if strings.HasPrefix(p.session, "ses-fjt-fresh") {
				r.red("fresh-heard", "the fresh session %s heard of the old wait: %q", p.session, p.text)
			}
		}
	}
	if words > 1 {
		r.red("heard-twice", "worker 1 heard of the end of its wait %d times", words)
	}
	for n := 1; n <= m.launches; n++ {
		if task, _, _ := r.prompts(n); task > 1 {
			r.red("task-twice", "worker 1 was given its task %d times in launch %d: %q", task, n, r.texts(n))
		}
	}
	for n := range r.workers {
		for i, at := range r.slotsAtLaunch(n) {
			if at != "slot" && !(n == 0 && r.word[i]) {
				r.red("launch-without-slot", "launch %d of worker %d: %s", i+1, n+1, at)
			}
		}
	}
	if len(r.workers) > 1 {
		if launched := r.rt.launchesOf(r.workers[1].Token); len(launched) != 0 {
			r.red("other", "worker 2, which nobody stopped, was launched %d times", len(launched))
		}
		if m.other {
			if !testwait.Holds(10*time.Second, 200*time.Millisecond, func() bool {
				wait := r.waitOf(1)
				return wait != nil && wait.EndedAt != nil
			}) {
				r.red("other", "the wait of worker 2 stands after its end came")
			}
		} else if wait := r.waitOf(1); wait == nil || wait.EndedAt != nil {
			r.red("other", "the wait of worker 2 is %+v, want it standing", wait)
		}
	}
}

// closing brings every end of the order: the retry if nobody asked for one, the blockers, the free slot and the time. Then it
// brings a blocker's end again and starts the daemon again, which must add nothing.
func (r *fjtRig) closing() {
	r.t.Helper()
	m := r.model
	r.trail = append(r.trail, "|")
	if m.kept() {
		r.step(fjtR)
	}
	for i := range m.kind.blockers {
		if m.open[i] {
			r.step([]string{fjtFA, fjtFB}[i])
		}
	}
	if m.full {
		r.step(fjtFF)
	}
	if !m.timeCame {
		r.step(fjtT)
	}
	if m.down != "" && !m.queued {
		r.step(fjtR)
	}
	if m.down != "" || m.launches == 0 {
		r.red("closing", "worker 1 is down after every end came, launched %d times", m.launches)
	}
	r.quiet()
	launches, prompts := r.launches(), r.promptCount()
	r.trail = append(r.trail, "|")
	if m.kind.blockers > 0 {
		r.trail = append(r.trail, "FA again")
		r.blocker(0, "done", "issue.closed")
	}
	r.step(fjtX)
	r.step(fjtZ)
	r.step(fjtX)
	if now := r.launches(); now != launches {
		r.red("again", "worker 1 was launched %d times after the closing, before %d", now, launches)
	}
	if now := r.promptCount(); now != prompts {
		r.red("again", "worker 1 was prompted %d times after the closing, before %d", now, prompts)
	}
}
