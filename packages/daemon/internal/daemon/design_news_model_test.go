package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheNewsRecordHoldsToWhatTheHolderWasReallyTold(t *testing.T) {
	t.Parallel()
	steps := keptPropertyEnv(t, "LEGION_NEWS_MODEL_STEPS", 40)
	seeds := []int64{newsModelCISeed, newsModelReplacementSeed, newsModelReadmissionSeed}
	if named := os.Getenv("LEGION_NEWS_MODEL_SEED"); named != "" {
		seed, err := strconv.ParseInt(named, 10, 64)
		if err != nil {
			t.Fatalf("LEGION_NEWS_MODEL_SEED=%q is no seed: %v", named, err)
		}
		seeds = []int64{seed}
	} else if count := keptPropertyEnv(t, "LEGION_NEWS_MODEL_RUNS", 0); count > 0 {
		seeds = seeds[:0]
		for seed := int64(1); seed <= int64(count); seed++ {
			seeds = append(seeds, seed)
		}
	}
	var mu sync.Mutex
	counts := map[string]int{}
	var ambiguous newsModelAmbiguity
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			m := newNewsModel(t, seed)
			m.drive(steps)
			m.quiesce()
			t.Logf("seed %d ran %d kinds of step: %v; %s; %d looks at the news", seed, len(m.kinds), m.ran, m.ambiguity, m.looks)
			mu.Lock()
			defer mu.Unlock()
			for op, n := range m.ran {
				counts[op] += n
			}
			ambiguous.add(m.ambiguity)
		})
	}
	t.Logf("%d runs of %d steps; steps run: %v; %s", len(seeds), steps, counts, ambiguous)
}

func TestTheBoundOfAConfirmationARestartLeftInDoubtSendsTheReviewerItsTaskAgain(t *testing.T) {
	t.Parallel()
	m := newNewsModel(t, 0)
	m.direct("approve-changed", "reconcile", "starts", "turn-start", "fail-writes", "provider-error", "restart")
	rev := m.reviewer
	pending := rev.machine.Claim().Pending
	if pending == nil {
		m.fail("after the restart the reviewer's claim holds no task, want the one its turn confirmed")
	}
	if pending.ConfirmedAt.IsZero() || pending.Ran {
		m.fail("after the restart the reviewer's claim holds task %s confirmed at %v, ran %t; want it confirmed with no result of it",
			pending.ID, pending.ConfirmedAt, pending.Ran)
	}
	if ladder := m.clock.armedLadder(); rev.turn != "" || rev.next != "" || ladder {
		m.fail("after the restart the reviewer's agent holds %q in a turn and %q not started, and a ladder wait is armed: %t; want nothing but the bound to send the task",
			rev.turn, rev.next, ladder)
	}
	if live := m.clock.liveOfKind(supervise.TimerRestoredResult); live != 1 {
		m.fail("after the restart %d timers of kind %s are live, want the one the hello armed", live, supervise.TimerRestoredResult)
	}
	m.quiesce()
}

func TestTheModelsReadmissionRelaunchesAnIdleReviewerThroughItsTaskLaunch(t *testing.T) {
	t.Parallel()
	m := newNewsModel(t, 0)
	holdWorkerLaunches(t, m.r.ctx, m.r.pool, nil)
	if held := m.reviewer.machine.Claim(); held.State == supervise.StateWorking || held.Pending != nil {
		m.fail("the reviewer is %s holding %+v before the re-admission, want it holding nothing: the case's own premise", held.State, held.Pending)
	}
	m.readmit()
}

// TestTheModelsFailedArchitectHearsTheNewsItMissedOnItsRetry: a version is approved while the root's architect is
// failed, so the look passes it by. A person's retry takes the claim out of failed and queues a look in the same write,
// and the architect then hears the version.
func TestTheModelsFailedArchitectHearsTheNewsItMissedOnItsRetry(t *testing.T) {
	t.Parallel()
	m := newNewsModel(t, 0)
	m.architectFaults = true
	m.direct("approve-changed", "reconcile", "root-task", "root-task-result", "architect-fails", "approve-changed")
	looks := func() int { return len(m.r.held(ofKind(record.OutboxKindDesignChanges))) }
	for range 4 {
		if looks() == 0 {
			break
		}
		m.direct("reconcile")
	}
	a := m.architect
	if took, _ := m.r.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec); looks() != 0 || took == m.latest {
		m.fail("UNKNOWN: before the retry %d looks wait and the failed architect took version %d of %d, want no look and the version untold",
			looks(), took, m.latest)
	}
	m.direct("architect-retry")
	if looks() != 1 {
		m.fail("after a person's retry of the failed architect %d looks at the news wait, want the one that the retry queued", looks())
	}
	for range 12 {
		held := m.r.observe()
		switch {
		case a.turn != "":
			m.direct("root-task-result")
		case a.next != "":
			m.direct("architect-turn-start")
		case slices.ContainsFunc(held, ofKind(record.OutboxKindDesignChanges)):
			m.direct("reconcile")
		case slices.ContainsFunc(held, architectNewsStarts):
			m.direct("architect-starts")
		}
	}
	if took, _ := m.r.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec); took != m.latest {
		m.fail("the retried architect took version %d and never heard version %d; its agent holds %q in a turn and %q not started, outbox %s",
			took, m.latest, a.turn, a.next, m.outboxRows())
	}
	m.quiesce()
}

// newsModelRetrySeeds run the model with the root's architect failing, a person retrying it, and its news starts and
// turns.
var newsModelRetrySeeds = []int64{1, 2, 3, 4, 5, 6}

func TestTheModelsFailedArchitectsAndTheirRetriesComeToRest(t *testing.T) {
	t.Parallel()
	steps := keptPropertyEnv(t, "LEGION_NEWS_MODEL_STEPS", 40)
	var mu sync.Mutex
	counts, looks := map[string]int{}, 0
	for _, seed := range newsModelRetrySeeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			m := newNewsModel(t, seed)
			m.architectFaults = true
			m.drive(steps)
			if a := m.architect.machine; a != nil && a.Claim().State == supervise.StateFailed {
				m.direct("architect-retry")
			}
			m.quiesce()
			t.Logf("seed %d ran %v; %d looks at the news", seed, m.ran, m.looks)
			mu.Lock()
			defer mu.Unlock()
			for op, n := range m.ran {
				counts[op] += n
			}
			looks += m.looks
		})
	}
	t.Logf("%d runs of %d steps; steps run: %v; %d looks at the news", len(newsModelRetrySeeds), steps, counts, looks)
	if counts["architect-fails"] == 0 || counts["architect-retry"] == 0 {
		t.Fatalf("UNKNOWN: the runs failed the root's architect %d times and retried it %d times, want both: the test's own premise",
			counts["architect-fails"], counts["architect-retry"])
	}
}

const newsModelCISeed = 35

const newsModelReplacementSeed = 5

// newsModelReadmissionSeed re-admits the tree while the reviewer holds the task of its entry untaken, then
// approves newer versions: the reviewer's step runs on through a task launch, which binds its claim, so from
// then the news of a newer version waits for the task path (QueueTaskClaimApprovalNews), and the checks hold
// that nothing credits the reviewer with news it was not told.
const newsModelReadmissionSeed = 2

var errModelWrite = errors.New("the claim store refused this write")

type newsModelStore struct {
	*store.Store
	refusing claim.Token
	mu       sync.Mutex
	fails    int
	spent    int
	landed   []newsModelWrite
}

type newsModelWrite struct {
	token    claim.Token
	delivery *supervise.Delivery
}

func (s *newsModelStore) refuse(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fails = n
}

func (s *newsModelStore) armed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fails
}

func (s *newsModelStore) spentCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spent
}

func (s *newsModelStore) take(token claim.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails > 0 && token == s.refusing {
		s.fails--
		s.spent++
		return errModelWrite
	}
	return nil
}

func (s *newsModelStore) land(token claim.Token, d *supervise.Delivery) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.landed = append(s.landed, newsModelWrite{token: token, delivery: d})
}

func (s *newsModelStore) drain() []newsModelWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	landed := s.landed
	s.landed = nil
	return landed
}

func (s *newsModelStore) PutDelivery(ctx context.Context, token claim.Token, d supervise.Delivery) error {
	if err := s.take(token); err != nil {
		return err
	}
	if err := s.Store.PutDelivery(ctx, token, d); err != nil {
		return err
	}
	s.land(token, &d)
	return nil
}

func (s *newsModelStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if err := s.take(c.Token); err != nil {
		return false, err
	}
	over, err := s.Store.PutClaimAndDelivery(ctx, c, d)
	if err != nil {
		return false, err
	}
	s.land(c.Token, &d)
	return over, nil
}

func (s *newsModelStore) RetireDelivery(ctx context.Context, c supervise.Claim, id string) (bool, error) {
	if err := s.take(c.Token); err != nil {
		return false, err
	}
	over, err := s.Store.RetireDelivery(ctx, c, id)
	if err != nil {
		return false, err
	}
	s.land(c.Token, nil)
	return over, nil
}

func (s *newsModelStore) MarkDeliveryRan(ctx context.Context, token claim.Token, id string) error {
	if err := s.take(token); err != nil {
		return err
	}
	if err := s.Store.MarkDeliveryRan(ctx, token, id); err != nil {
		return err
	}
	marked, found, err := s.Store.ReadClaim(ctx, token)
	if err != nil || !found || marked.Pending == nil {
		return fmt.Errorf("read back the delivery %s marked on %s: found %t, %v", id, token, found, err)
	}
	s.land(token, marked.Pending)
	return nil
}

const newsModelUnknown = -1

const newsModelAny = -2

const newsModelNoOpening = -1

type newsModelLink struct{ from, to int }

func (l newsModelLink) String() string {
	if l.from == newsModelAny {
		return fmt.Sprintf("any→%d", l.to)
	}
	return fmt.Sprintf("%d→%d", l.from, l.to)
}

func newsModelClosure(base int, links []newsModelLink) (int, bool) {
	took, known := base, base != newsModelUnknown
	for moved := true; moved; {
		moved = false
		for _, link := range links {
			if (link.from == newsModelAny || (known && link.from <= took)) && (!known || link.to > took) {
				took, known, moved = link.to, true, true
			}
		}
	}
	return took, known
}

type newsModelPrompt struct {
	text         string
	run          int
	gen, treeGen uint64
	record       claim.Agent
	pairs        []newsModelLink
	opening      int
	entry        int64
	process      uint64
	news         []byte
}

// sameNewsModelNews compares the news of two sends as the daemon does: as JSON values, not as bytes.
func sameNewsModelNews(a, b []byte) bool {
	var x, y any
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

func (p *newsModelPrompt) tells() bool { return len(p.pairs) > 0 || p.opening != newsModelNoOpening }

type newsModelRow struct {
	name     string
	issue    string
	audience record.DesignAudience
	agents   []*newsModelAgent
	run      int
	records  []*newsModelRecord
	prompts  map[string]*newsModelPrompt
	// sends are the prompts of each delivery, oldest first; prompts keeps the newest of them.
	sends map[string][]*newsModelPrompt
}

type newsModelRecord struct {
	agent     claim.Agent
	written   bool
	base      int
	final     []newsModelLink
	cleared   map[int]bool
	told      map[int]bool
	openSeq   int
	inherited *newsModelInherited
}

type newsModelInherited struct {
	base    int
	told    bool
	seq     int
	credits []newsModelInheritedCredit
}

type newsModelInheritedCredit struct {
	token       claim.Token
	confirmedAt time.Time
	links       []newsModelLink
	opens       map[int]bool
}

func (rec *newsModelRecord) start() {
	in := rec.inherited
	var links []newsModelLink
	told := in.told
	for _, credit := range in.credits {
		links = append(links, credit.links...)
		told = told || credit.opens[in.seq]
	}
	rec.base, _ = newsModelClosure(in.base, links)
	rec.told[in.seq] = told
}

type newsModelAgent struct {
	name       string
	row        *newsModelRow
	role       claim.Role
	token      claim.Token
	machine    *supervise.Machine
	conn       *fake.Conn
	seen       int
	next       string
	turn       string
	messages   int
	took       []string
	errored    map[string]bool
	superseded map[string]bool
	ranAt      map[string]int
	finalized  map[string]bool
	lost       map[string]bool
	carried    []byte
	behind     *newsModelStored
	lagged     bool
}

func newNewsModelRow(name, issue string, audience record.DesignAudience, agents ...claim.Agent) *newsModelRow {
	row := &newsModelRow{name: name, issue: issue, audience: audience, prompts: map[string]*newsModelPrompt{},
		sends: map[string][]*newsModelPrompt{}}
	for _, agent := range agents {
		row.record(agent)
	}
	return row
}

func (r *newsModelRow) record(agent claim.Agent) *newsModelRecord {
	for _, rec := range r.records {
		if rec.agent == agent {
			return rec
		}
	}
	rec := &newsModelRecord{agent: agent, base: newsModelUnknown, cleared: map[int]bool{}, told: map[int]bool{}}
	r.records = append(r.records, rec)
	return rec
}

func (r *newsModelRow) reads(agent claim.Agent) *newsModelRecord {
	if r.audience == record.AudienceHolder {
		if own := r.record(agent); own.written {
			return own
		}
	}
	return r.record("")
}

func (r *newsModelRow) recordName(rec *newsModelRecord) string {
	switch {
	case r.audience != record.AudienceHolder:
		return r.name
	case rec.agent == "":
		return r.name + " (the issue's own record)"
	}
	return fmt.Sprintf("%s (the %s's record)", r.name, rec.agent)
}

func (r *newsModelRow) agent(t *testing.T, name string, role claim.Role) *newsModelAgent {
	a := &newsModelAgent{name: name, row: r, role: role, token: mustClaimToken(t, r.issue, role), errored: map[string]bool{},
		superseded: map[string]bool{}, ranAt: map[string]int{}, finalized: map[string]bool{}, lost: map[string]bool{}}
	r.agents = append(r.agents, a)
	return a
}

func (a *newsModelAgent) reads() *newsModelRecord { return a.row.reads(claim.Agent(a.role)) }

func (r *newsModelRow) readPrompts(rec *newsModelRecord, keep func(a *newsModelAgent, id string) bool) []*newsModelPrompt {
	var read []*newsModelPrompt
	for _, a := range r.agents {
		ids := slices.Clone(a.took)
		if a.turn != "" {
			ids = append(ids, a.turn)
		}
		for _, id := range ids {
			if p := r.prompts[id]; p != nil && p.run == r.run && p.record == rec.agent && keep(a, id) {
				read = append(read, p)
			}
		}
	}
	return read
}

func (r *newsModelRow) toldPrompts(rec *newsModelRecord, lagging bool) []*newsModelPrompt {
	told := r.readPrompts(rec, func(*newsModelAgent, string) bool { return true })
	if lagging {
		for _, a := range r.agents {
			for id := range a.errored {
				if p := r.prompts[id]; p != nil && p.run == r.run && p.record == rec.agent {
					told = append(told, p)
				}
			}
		}
	}
	return told
}

func (r *newsModelRow) creditedPrompts(rec *newsModelRecord) []*newsModelPrompt {
	return r.readPrompts(rec, func(a *newsModelAgent, id string) bool { return !a.superseded[id] && !a.lost[id] })
}

var (
	newsModelHolderPair      = regexp.MustCompile(`version (\d+), since version (\d+), which your phase last took`)
	newsModelHolderUnchanged = regexp.MustCompile(`Nothing your issue holds changed since version (\d+), which your phase took\. Version (\d+) of its`)
	newsModelArchitectPair   = regexp.MustCompile(`version (\d+), since version (\d+), which you last took`)
)

func (r *newsModelRow) named(text string) ([]newsModelLink, bool) {
	var pairs []newsModelLink
	add := func(from, to string) {
		f, _ := strconv.Atoi(from)
		t, _ := strconv.Atoi(to)
		pairs = append(pairs, newsModelLink{from: f, to: t})
	}
	if r.audience == record.AudienceArchitect {
		for _, found := range newsModelArchitectPair.FindAllStringSubmatch(text, -1) {
			add(found[2], found[1])
		}
	} else {
		for _, found := range newsModelHolderPair.FindAllStringSubmatch(text, -1) {
			add(found[2], found[1])
		}
		for _, found := range newsModelHolderUnchanged.FindAllStringSubmatch(text, -1) {
			add(found[1], found[2])
		}
	}
	return pairs, strings.Contains(text, "The design gate of "+pathRoot+" opened:")
}

type newsModelAmbiguity struct {
	steps, stretches, longest, open int
}

func (a *newsModelAmbiguity) step(ambiguous bool) {
	if !ambiguous {
		a.open = 0
		return
	}
	a.steps++
	a.open++
	if a.open == 1 {
		a.stretches++
	}
	a.longest = max(a.longest, a.open)
}

func (a *newsModelAmbiguity) add(b newsModelAmbiguity) {
	a.steps += b.steps
	a.stretches += b.stretches
	a.longest = max(a.longest, b.longest)
}

func (a newsModelAmbiguity) String() string {
	mean := 0.0
	if a.stretches > 0 {
		mean = float64(a.steps) / float64(a.stretches)
	}
	return fmt.Sprintf("ambiguous steps %d in %d stretches (mean %.1f, longest %d steps until settled)", a.steps, a.stretches, mean, a.longest)
}

type newsModel struct {
	t      *testing.T
	seed   int64
	rng    *rand.Rand
	r      *newsPathRig
	claims *newsModelStore
	clock  *heldClock
	step   int
	trace  []string
	ran    map[string]int
	kinds  map[string]bool

	latest                      int
	decisionOnly                map[int]bool
	childGen, rootGen           uint64
	clears, handovers           int
	handoverClear               int
	child, root                 *newsModelRow
	reviewer, tester, architect *newsModelAgent
	reviewed                    bool
	ticks                       int
	entry                       int64
	spent                       int
	ambiguity                   newsModelAmbiguity
	superseding                 string
	entryStarts                 bool
	readsMu                     sync.Mutex
	reads                       map[string]int
	relaunches                  int64
	// launchOwed says that the last read of the child's tasks left the reviewer's claim without the launch's
	// delivery: it held the task of its entry, or the claim store refused the delivery's write after Dispatch
	// confirmed the launch. The daemon's read of the tasks once the reviewer holds nothing starts it again.
	launchOwed bool
	// looks counts the looks at the news that ran.
	looks int
	// architectFaults enables the steps that fail the root's architect, retry it, start its news and start its turns.
	architectFaults bool
}

type newsModelStored struct {
	held      bool
	id        string
	confirmed bool
	carried   string
	ran       bool
}

func storedFrom(d *supervise.Delivery) newsModelStored {
	if d == nil {
		return newsModelStored{}
	}
	carried := string(d.Carried)
	var copied any
	if json.Unmarshal(d.Carried, &copied) == nil {
		if ordered, err := json.Marshal(copied); err == nil {
			carried = string(ordered)
		}
	}
	return newsModelStored{held: true, id: d.ID, confirmed: !d.ConfirmedAt.IsZero(), carried: carried, ran: d.Ran}
}

func (m *newsModel) storedClaims() ([]supervise.Claim, map[claim.Token]*supervise.Delivery) {
	m.t.Helper()
	claims, err := snapshotClaims(m.r.ctx, m.claims.Store, "legion")
	if err != nil {
		m.fail("read the stored claims: %v", err)
	}
	stored := make(map[claim.Token]*supervise.Delivery, len(claims))
	for _, c := range claims {
		stored[c.Token] = c.Pending
	}
	return claims, stored
}

func (m *newsModel) toldRows() map[record.ToldKey]record.DesignTold {
	m.t.Helper()
	rows := map[record.ToldKey]record.DesignTold{}
	m.r.inTx(func(tx pgx.Tx) error {
		told, err := m.r.records.TreeTold(m.r.ctx, tx, m.r.root)
		for _, row := range told {
			rows[record.ToldKey{Issue: row.Issue, Audience: row.Audience, Agent: row.Agent}] = row
		}
		return err
	})
	return rows
}

func newNewsModel(t *testing.T, seed int64) *newsModel {
	t.Helper()
	defaults := newsModelStepsBefore
	r := newNewsPathRigOn(t, defaults, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.told(pathChild, record.AudienceHolder, 4)
	st, ok := r.sup.deps.Store.(*store.Store)
	if !ok {
		t.Fatalf("the rig's claim store is %T, want the daemon's", r.sup.deps.Store)
	}
	child := newNewsModelRow("child's holder", pathChild, record.AudienceHolder, "", claim.Agent(claim.RoleReviewer),
		claim.Agent(claim.RoleTester))
	root := newNewsModelRow("root's architect", pathRoot, record.AudienceArchitect, "")
	m := &newsModel{t: t, seed: seed, rng: rand.New(rand.NewPCG(uint64(seed), uint64(seed))), r: r, clock: &heldClock{},
		latest: 4, decisionOnly: map[int]bool{}, childGen: 1, rootGen: 1, child: child, root: root, ran: map[string]int{}, kinds: map[string]bool{},
		reads: map[string]int{}}
	r.admission.UseTaskReader(m.taskRead)
	m.reviewer = child.agent(t, "reviewer", claim.RoleReviewer)
	m.tester = child.agent(t, "tester", claim.RoleTester)
	m.architect = root.agent(t, "root's architect", claim.RoleArchitect)
	m.claims = &newsModelStore{Store: st, refusing: m.reviewer.token}
	r.sup.deps.Store, r.sup.deps.Clock = m.claims, m.clock
	r.client.answer = m.answer
	r.client.before = func(_ string, version int) (int, error) { return version - 1, nil }
	r.runner.githubAPI = newBranchGitHub(t, r.rt, branchExists).url
	for _, a := range []*newsModelAgent{m.reviewer, m.tester} {
		r.rt.ScriptPodRepository(a.token, "example/widgets")
	}
	m.reviewer.machine, m.reviewer.conn, _ = r.reviewerBetweenTurns(pathChild)
	m.reviewer.seen = len(m.reviewer.conn.Prompts())
	m.claims.drain()
	child.record("").base, root.record("").base = 4, 4
	reviewer := child.record(claim.Agent(claim.RoleReviewer))
	reviewer.written, reviewer.base = true, 4
	m.markOpenings(m.rows()...)
	for _, row := range m.rows() {
		for _, a := range row.agents {
			a.messages = len(r.publishedTo(a.token))
		}
	}
	return m
}

var newsModelStepsBefore = []stepplan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"},
	{Role: "acceptance", Key: "owner"}}

func (m *newsModel) markOpenings(rows ...*newsModelRow) {
	m.t.Helper()
	told := m.toldRows()
	for _, row := range rows {
		for _, rec := range row.records {
			rec.openSeq = told[record.ToldKey{Issue: row.issue, Audience: row.audience, Agent: rec.agent}].Opening
			rec.told[rec.openSeq] = true
		}
	}
}

func (m *newsModel) stepRecord() *newsModelRecord {
	m.t.Helper()
	child := readIssue(m.t, m.r.pool, pathChild)
	if child == nil || len(child.Running) == 0 {
		m.fail("%s runs no step, want the step of its tester or its reviewer: %+v", pathChild, child)
	}
	return m.child.reads(child.Running[0].RunsAsAgent)
}

func (m *newsModel) rows() []*newsModelRow { return []*newsModelRow{m.child, m.root} }

func (m *newsModel) agents() []*newsModelAgent {
	return []*newsModelAgent{m.reviewer, m.tester, m.architect}
}

func (m *newsModel) agentOf(token claim.Token) *newsModelAgent {
	for _, a := range m.agents() {
		if a.token == token {
			return a
		}
	}
	return nil
}

func (m *newsModel) gens(row *newsModelRow) (uint64, uint64) {
	if row.issue == pathChild {
		return m.childGen, m.rootGen
	}
	return m.rootGen, m.rootGen
}

func (m *newsModel) answer(pair record.VersionPair) (documents.ArtifactChanges, error) {
	changes := documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}
	if !m.workUnchanged(pair.From, pair.To) {
		changes.DecisionOnly = false
		changes.Sections = []documents.ArtifactSectionChange{{Heading: "Design", Change: documents.ChangeChanged}}
	}
	return changes, nil
}

func (m *newsModel) workUnchanged(from, to int) bool {
	for v := from + 1; v <= to; v++ {
		if !m.decisionOnly[v] {
			return false
		}
	}
	return true
}

func (m *newsModel) fail(format string, args ...any) {
	m.t.Helper()
	m.t.Fatalf("seed %d, step %d: %s\nsteps:\n  %s", m.seed, m.step, fmt.Sprintf(format, args...), strings.Join(m.trace, "\n  "))
}

func (m *newsModel) drive(steps int) {
	for m.step = 1; m.step <= steps; m.step++ {
		ops := m.enabled()
		m.take(ops[m.rng.IntN(len(ops))])
	}
	if os.Getenv("LEGION_NEWS_MODEL_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "seed %d steps:\n  %s\n", m.seed, strings.Join(m.trace, "\n  "))
	}
}

func (m *newsModel) direct(names ...string) {
	m.t.Helper()
	for _, name := range names {
		m.step++
		if ops := m.enabled(); !slices.Contains(ops, name) {
			m.fail("the model does not enable %q here, only %v", name, slices.Compact(slices.Sorted(slices.Values(ops))))
		}
		m.take(name)
	}
}

func (m *newsModel) take(name string) {
	m.t.Helper()
	m.trace = append(m.trace, name)
	m.ran[name]++
	m.kinds[name] = true
	m.do(name)
	m.observe()
	m.check()
	m.trace[len(m.trace)-1] += " → " + m.state()
}

func (m *newsModel) state() string {
	_, stored := m.storedClaims()
	rows := m.toldRows()
	parts := []string{fmt.Sprintf("approved %d", m.latest)}
	for _, row := range m.rows() {
		for _, rec := range row.records {
			told := rows[record.ToldKey{Issue: row.issue, Audience: row.audience, Agent: rec.agent}]
			took, known := told.Took(record.DesignStepSpec)
			links, _ := m.standing(row, rec, stored)
			parts = append(parts, fmt.Sprintf("%s took %s owed %t (opening %d); run %d written %t base %d final %v standing %v",
				row.recordName(rec), versionWords(took, known), told.OpeningOwed, told.Opening, row.run, rec.written, rec.base, rec.final, links))
		}
	}
	for _, a := range m.agents() {
		if a.machine == nil {
			continue
		}
		pending := "none"
		if p := a.machine.Claim().Pending; p != nil {
			pending = fmt.Sprintf("%s confirmed=%t carried=%t ran=%t", p.ID, !p.ConfirmedAt.IsZero(), len(p.Carried) > 0, p.Ran)
		}
		parts = append(parts, fmt.Sprintf("%s holds %s (the claim store %+v), its agent next %q turn %q",
			a.name, pending, storedFrom(stored[a.token]), a.next, a.turn))
	}
	return strings.Join(parts, "; ")
}

func versionWords(took int, known bool) string {
	if !known {
		return "no version"
	}
	return fmt.Sprintf("version %d", took)
}

func (m *newsModel) observe() {
	m.t.Helper()
	for _, a := range m.agents() {
		m.observeAgent(a)
	}
}

func (m *newsModel) observeAgent(a *newsModelAgent) {
	m.t.Helper()
	if a.conn == nil {
		return
	}
	row, rec := a.row, a.reads()
	prompts := a.conn.Prompts()
	gen, treeGen := m.gens(row)
	for _, prompt := range prompts[a.seen:] {
		told := &newsModelPrompt{text: prompt.Message, run: row.run, gen: gen, treeGen: treeGen, record: rec.agent, opening: newsModelNoOpening}
		var opened bool
		told.pairs, opened = row.named(prompt.Message)
		if opened {
			told.opening = rec.openSeq
		}
		told.process = a.machine.Claim().Generation
		earlier := row.prompts[prompt.DeliveryID]
		row.prompts[prompt.DeliveryID] = told
		row.sends[prompt.DeliveryID] = append(row.sends[prompt.DeliveryID], told)
		a.next = prompt.DeliveryID
		if told.tells() {
			m.ran["prompts that told news"]++
		}
		if p := a.machine.Claim().Pending; p != nil && p.ID == prompt.DeliveryID {
			told.entry = p.Entry
			told.news = p.News
			// One process got the task twice, with other news in it. The daemon cannot tell which of the two a turn took, so
			// it credits neither (supervise's shimCopy), and tells the news again. A new process starts afresh.
			a.lost[p.ID] = earlier != nil && earlier.process == told.process && (a.lost[p.ID] || !sameNewsModelNews(earlier.news, told.news))
			if why := m.namesExactly(row, told, p.News); why != "" {
				m.fail("invariant 1: the news the %s's delivery %s records is not the news the prompt it was sent carried: %s", a.name, p.ID, why)
			}
		}
	}
	a.seen = len(prompts)
}

func (m *newsModel) namesExactly(row *newsModelRow, p *newsModelPrompt, encoded []byte) string {
	var news record.DeliveryNews
	if len(encoded) > 0 {
		if err := json.Unmarshal(encoded, &news); err != nil {
			return fmt.Sprintf("its news %s does not decode: %v", encoded, err)
		}
	}
	own, round, _ := reviewround.Split(news.Task)
	if !strings.Contains(p.text, own) || !strings.HasSuffix(p.text, round) {
		return fmt.Sprintf("it says the prompt opened with the start's own text %q, which the prompt %q does not carry, its round's sentences last",
			news.Task, p.text)
	}
	var pairs []newsModelLink
	for _, item := range news.Items {
		if item.Issue != row.issue || item.Audience != row.audience || item.Agent != p.record || item.Step != record.DesignStepSpec {
			return fmt.Sprintf("it carries an item of the %s of the record of agent %q of %s's %s row, which is not the record the prompt told, of the %s",
				item.Step, item.Agent, item.Issue, item.Audience, row.recordName(row.record(p.record)))
		}
		if item.Generation != p.gen || item.TreeGeneration != p.treeGen {
			return fmt.Sprintf("it marks its item with generation %d of %s in generation %d of its tree, but the prompt was sent in %d of %d",
				item.Generation, item.Issue, item.TreeGeneration, p.gen, p.treeGen)
		}
		pairs = append(pairs, newsModelLinkOf(item))
	}
	opening := newsModelNoOpening
	for _, carried := range news.Openings {
		if carried.Issue != row.issue || carried.Audience != row.audience || carried.Closed {
			continue
		}
		if carried.Agent != p.record {
			return fmt.Sprintf("it carries the opening %d on the record of agent %q, which is not the record the prompt told, of the %s",
				carried.Seq, carried.Agent, row.recordName(row.record(p.record)))
		}
		if carried.Generation != p.gen || carried.TreeGeneration != p.treeGen {
			return fmt.Sprintf("it marks its opening with generation %d in generation %d of its tree, but the prompt was sent in %d of %d",
				carried.Generation, carried.TreeGeneration, p.gen, p.treeGen)
		}
		opening = carried.Seq
	}
	if !newsModelSameLinks(pairs, p.pairs) {
		return fmt.Sprintf("it carries the version pairs %v, but the prompt's text names %v", pairs, p.pairs)
	}
	if opening != p.opening {
		return fmt.Sprintf("it carries the opening %d, but the prompt told the opening %d (%d is none)", opening, p.opening, newsModelNoOpening)
	}
	return ""
}

func newsModelLinkOf(item record.DeliveryNewsItem) newsModelLink {
	if item.From == nil {
		return newsModelLink{from: newsModelAny, to: item.To}
	}
	return newsModelLink{from: *item.From, to: item.To}
}

func newsModelSameLinks(a, b []newsModelLink) bool {
	order := func(x, y newsModelLink) int {
		if x.from != y.from {
			return x.from - y.from
		}
		return x.to - y.to
	}
	return slices.Equal(slices.SortedFunc(slices.Values(a), order), slices.SortedFunc(slices.Values(b), order))
}

func (m *newsModel) quiesce() {
	m.t.Helper()
	rev := m.reviewer
	m.claims.refuse(0)
	m.trace = append(m.trace, "quiesce")
	for _, a := range []*newsModelAgent{m.tester, m.architect} {
		if a.turn != "" {
			m.result(a)
		}
	}
	for range 40 {
		if rev.turn != "" {
			m.do("result")
		} else if rev.next != "" {
			m.do("turn-start")
		} else {
			if m.clock.armedLadder() {
				m.do("ladder")
			}
			if m.clock.fireKind(supervise.TimerRestoredResult) > 0 {
				m.wait()
			}
			m.do("hello")
			m.r.inTx(func(tx pgx.Tx) error {
				_, err := m.r.engine.PhaseWorkerOwedEntry(m.r.ctx, tx, pathChild, m.childGen, claim.RoleReviewer, rev.token)
				return err
			})
			m.do("tick")
			m.do("reconcile")
			m.do("starts")
			// The daemon reads an issue's tasks again whenever a worker of it reports idle (taskClaimObservation).
			if child := readIssue(m.t, m.r.pool, pathChild); rev.machine.Claim().Pending == nil && child != nil && len(child.Running) > 0 &&
				(m.launchOwed || rev.machine.Claim().GivenEntryOf(claim.RoleReviewer) < rolePhaseRow(m.t, m.r.pool, pathChild, claim.RoleReviewer).Entry) {
				m.trace = append(m.trace, "the reviewer holds nothing: the child's tasks are read again")
				m.relaunch(child.Running[0])
			}
		}
		m.observe()
		m.check()
		m.trace = append(m.trace, "quiesce round → "+m.state()+"; outbox "+m.outboxRows())
		told := m.r.toldOf(pathChild, record.AudienceHolder)
		took, _ := told.Took(record.DesignStepSpec)
		// A reviewer whose claim holds an active task binding gets no legacy start: its news waits for the task path
		// (QueueTaskClaimApprovalNews), so it comes to rest owed, and check holds the record to what it was told. It
		// rests only once its step took the launch's entry and no start of it waits in the outbox, so a relaunch that
		// delivered nothing, or a legacy start queued before the binding, does not pass for rest.
		toldLatest := took == m.latest && !told.OpeningOwed
		bound := !toldLatest && m.taskBound(rev.token) && !m.launchOwed &&
			rev.machine.Claim().GivenEntryOf(claim.RoleReviewer) >= rolePhaseRow(m.t, m.r.pool, pathChild, claim.RoleReviewer).Entry &&
			!slices.ContainsFunc(m.r.observe(), reviewerStarts)
		if rev.turn == "" && rev.next == "" && rev.machine.Claim().Pending == nil && (toldLatest || bound) {
			if upper := m.truth(rev.reads(), m.child.toldPrompts(rev.reads(), false), true); toldLatest && upper != m.latest {
				m.fail("at quiescence the record says version %d and the model %d", took, upper)
			}
			m.rest()
			return
		}
	}
	told := m.r.toldOf(pathChild, record.AudienceHolder)
	var owed record.TreeNews
	m.r.inTx(func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(m.r.ctx, m.r.records, tx, config.DesignGateRootIssues.Steps(), pathRoot)
		owed = record.OwedNews(facts)
		return err
	})
	held := rev.machine.Claim()
	m.fail("the run did not quiesce: the record the child's reviewer reads is %+v, the approved version %d, the reviewer's claim holds %+v (state %s, given entry %d), its agent holds %q in a turn and %q not started; owed %+v",
		told, m.latest, held.Pending, held.State, held.GivenEntry, rev.turn, rev.next, owed)
}

func (m *newsModel) outboxRows() string {
	var rows []string
	for _, row := range m.r.observe() {
		_, attempts := m.r.still(row)
		rows = append(rows, fmt.Sprintf("%d:%s/%d", row.id, row.kind, attempts))
	}
	return strings.Join(rows, " ")
}

func (c *heldClock) armedLadder() bool {
	for _, wait := range newsModelLadder {
		if live, _ := c.armed(wait); live > 0 {
			return true
		}
	}
	return false
}

func (c *heldClock) fireLadder() {
	for _, wait := range newsModelLadder {
		c.fire(wait)
	}
}

var newsModelLadder = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute}
