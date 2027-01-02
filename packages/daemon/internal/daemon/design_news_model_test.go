package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// newsModelSeeds run the model where no seed and no count of runs is named.
var newsModelSeeds = []int64{2, 5, 35}

func TestTheNewsRecordHoldsToWhatTheHolderWasReallyTold(t *testing.T) {
	t.Parallel()
	steps := keptPropertyEnv(t, "LEGION_NEWS_MODEL_STEPS", 40)
	seeds := newsModelSeeds
	if named := os.Getenv("LEGION_NEWS_MODEL_SEED"); named != "" {
		seed, err := strconv.ParseInt(named, 10, 64)
		if err != nil {
			t.Fatalf("LEGION_NEWS_MODEL_SEED=%q is no seed: %v", named, err)
		}
		seeds = []int64{seed}
	} else if count := keptPropertyEnv(t, "LEGION_NEWS_MODEL_RUNS", 0); count > 0 {
		seeds = nil
		for seed := int64(1); seed <= int64(count); seed++ {
			seeds = append(seeds, seed)
		}
	}
	var mu sync.Mutex
	counts := map[string]int{}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			m := newNewsModel(t, seed)
			m.drive(steps)
			m.quiesce()
			t.Logf("seed %d ran %d kinds of step: %v; %d looks at the news", seed, len(m.ran), m.ran, m.looks)
			mu.Lock()
			defer mu.Unlock()
			for op, n := range m.ran {
				counts[op] += n
			}
		})
	}
	t.Logf("%d runs of %d steps; steps run: %v", len(seeds), steps, counts)
	if !t.Failed() && os.Getenv("LEGION_NEWS_MODEL_SEED") == "" && (counts[newsModelTold] == 0 || counts[newsModelRepeated] == 0) {
		t.Fatalf("UNKNOWN: the runs told an agent news %d times and repeated a text %d times, want both: the test's own premise",
			counts[newsModelTold], counts[newsModelRepeated])
	}
}

func TestTheModelsReadmissionRelaunchesAnIdleReviewerThroughItsTaskLaunch(t *testing.T) {
	t.Parallel()
	m := newNewsModel(t, 0)
	holdWorkerLaunches(t, m.r.ctx, m.r.pool, nil)
	if held := m.reviewer.machine.Claim(); held.State == supervise.StateWorking {
		m.fail("the reviewer is %s before the re-admission, want it at rest: the case's own premise", held.State)
	}
	if confirmed := m.readmit(); confirmed != 1 {
		m.fail("the re-admission of the tree confirmed %d launches of the idle reviewer's task, want one", confirmed)
	}
	m.quiesce()
}

// TestTheModelsFailedArchitectHearsTheNewsItMissedOnItsRetry: a version is approved while the root's architect is
// failed, so the look passes it by. A person's retry takes the claim out of failed and queues a look in the same write,
// and the architect then hears the version.
func TestTheModelsFailedArchitectHearsTheNewsItMissedOnItsRetry(t *testing.T) {
	t.Parallel()
	m := newNewsModel(t, 0)
	m.architectFaults = true
	m.direct("approve-changed", "reconcile", "root-task", "architect-hears", "architect-fails", "approve-changed")
	looks := func() int { return len(m.r.held(ofKind(record.OutboxKindDesignChanges))) }
	for range 4 {
		if looks() == 0 {
			break
		}
		m.direct("reconcile")
	}
	took := func() int {
		version, _ := m.r.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec)
		return version
	}
	if looks() != 0 || took() == m.latest {
		m.fail("UNKNOWN: before the retry %d looks wait and the failed architect took version %d of %d, want no look and the version untold",
			looks(), took(), m.latest)
	}
	m.direct("architect-retry")
	if looks() != 1 {
		m.fail("after a person's retry of the failed architect %d looks at the news wait, want the one that the retry queued", looks())
	}
	for range 12 {
		switch enabled := m.enabled(); {
		case slices.Contains(enabled, "architect-hears"):
			m.direct("architect-hears")
		case slices.Contains(enabled, "reconcile"):
			m.direct("reconcile")
		case slices.Contains(enabled, "architect-starts"):
			m.direct("architect-starts")
		}
	}
	if took() != m.latest {
		m.fail("the retried architect took version %d and never heard version %d; outbox %s", took(), m.latest, m.outboxRows())
	}
	m.quiesce()
}

// newsModelRetrySeeds run the model with the root's architect failing, a person retrying it, and its starts.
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

const newsModelUnknown = -1

const newsModelAny = -2

const newsModelNoOpening = -1

const (
	newsModelTold     = "messages that told news"
	newsModelRepeated = "texts sent again after a send that failed"
)

type newsModelLink struct{ from, to int }

func (l newsModelLink) String() string {
	if l.from == newsModelAny {
		return fmt.Sprintf("any→%d", l.to)
	}
	return fmt.Sprintf("%d→%d", l.from, l.to)
}

type newsModelRow struct {
	name     string
	issue    string
	audience record.DesignAudience
	agents   []*newsModelAgent
	records  []*newsModelRecord
}

// newsModelRecord is what the record has to say of one reader of the news: the version that it took, and the openings
// of the gate that it was told of, or that never reached it.
type newsModelRecord struct {
	agent   claim.Agent
	written bool
	took    int
	told    map[int]bool
	openSeq int
}

type newsModelAgent struct {
	name     string
	row      *newsModelRow
	role     claim.Role
	token    claim.Token
	machine  *supervise.Machine
	messages int
	// written holds each message whose send failed after its text was written.
	written map[int64]newsModelText
}

type newsModelText struct {
	text string
	news bool
}

func newNewsModelRow(name, issue string, audience record.DesignAudience, agents ...claim.Agent) *newsModelRow {
	row := &newsModelRow{name: name, issue: issue, audience: audience}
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
	rec := &newsModelRecord{agent: agent, took: newsModelUnknown, told: map[int]bool{}}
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
	a := &newsModelAgent{name: name, row: r, role: role, token: mustClaimToken(t, r.issue, role), written: map[int64]newsModelText{}}
	r.agents = append(r.agents, a)
	return a
}

func (a *newsModelAgent) reads() *newsModelRecord { return a.row.reads(claim.Agent(a.role)) }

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

type newsModel struct {
	t     *testing.T
	seed  int64
	rng   *rand.Rand
	r     *newsPathRig
	step  int
	trace []string
	ran   map[string]int

	latest                      int
	decisionOnly                map[int]bool
	childGen, rootGen           uint64
	clears, handovers           int
	child, root                 *newsModelRow
	reviewer, tester, architect *newsModelAgent
	ticks                       int
	entry                       int64
	readsMu                     sync.Mutex
	reads                       map[string]int
	relaunches                  int64
	// looks counts the looks at the news that ran.
	looks int
	// architectFaults enables the steps that fail the root's architect and retry it.
	architectFaults bool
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
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.told(pathChild, record.AudienceHolder, 4)
	child := newNewsModelRow("child's holder", pathChild, record.AudienceHolder, "", claim.Agent(claim.RoleReviewer),
		claim.Agent(claim.RoleTester))
	root := newNewsModelRow("root's architect", pathRoot, record.AudienceArchitect, "")
	m := &newsModel{t: t, seed: seed, rng: rand.New(rand.NewPCG(uint64(seed), uint64(seed))), r: r, latest: 4,
		decisionOnly: map[int]bool{}, childGen: 1, rootGen: 1, child: child, root: root, ran: map[string]int{}, reads: map[string]int{}}
	r.admission.UseTaskReader(m.taskRead)
	m.reviewer = child.agent(t, "reviewer", claim.RoleReviewer)
	m.tester = child.agent(t, "tester", claim.RoleTester)
	m.architect = root.agent(t, "root's architect", claim.RoleArchitect)
	r.client.answer = m.answer
	r.client.before = func(_ string, version int) (int, error) { return version - 1, nil }
	r.runner.githubAPI = newBranchGitHub(t, r.rt, branchExists).url
	for _, a := range []*newsModelAgent{m.reviewer, m.tester} {
		r.rt.ScriptPodRepository(a.token, "example/widgets")
	}
	m.reviewer.machine, _ = r.reviewerBetweenTurns(pathChild)
	child.record("").took, root.record("").took = 4, 4
	m.entered(claim.Agent(claim.RoleReviewer), 4)
	m.markOpenings(m.rows()...)
	for _, a := range m.agents() {
		a.messages = len(r.publishedTo(a.token))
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
	m.do(name)
	m.check()
	m.trace[len(m.trace)-1] += " → " + m.state()
}

func (m *newsModel) state() string {
	parts := []string{fmt.Sprintf("approved %d", m.latest)}
	for _, row := range m.rows() {
		for _, rec := range row.records {
			parts = append(parts, fmt.Sprintf("%s took %s, told of opening %d %t", row.recordName(rec),
				versionWords(rec.took, rec.took != newsModelUnknown), rec.openSeq, rec.told[rec.openSeq]))
		}
	}
	for _, a := range m.agents() {
		if a.machine != nil {
			held := a.machine.Claim()
			parts = append(parts, fmt.Sprintf("the %s is %s at entry %d", a.name, held.State, held.GivenEntry))
		}
	}
	return strings.Join(parts, "; ") + "; outbox " + m.outboxRows()
}

func versionWords(took int, known bool) string {
	if !known {
		return "no version"
	}
	return fmt.Sprintf("version %d", took)
}

// tells takes the text that was written for an agent into the model: it names exactly the news that is recorded with
// it, and that news starts where the agent's record stood.
func (m *newsModel) tells(a *newsModelAgent, text string, news record.DeliveryNews) {
	m.t.Helper()
	row, rec := a.row, a.reads()
	pairs, opened := row.named(text)
	if why := m.namesExactly(row, rec, text, pairs, opened, news); why != "" {
		m.fail("the news recorded for the %s is not the news that its message tells: %s", a.name, why)
	}
	for _, pair := range pairs {
		if known := pair.from != newsModelAny; known != (rec.took != newsModelUnknown) || known && pair.from != rec.took || pair.to != m.latest {
			m.fail("the message to the %s tells it of %v, want it since %s up to the approved version %d: %q", a.name, pair,
				versionWords(rec.took, rec.took != newsModelUnknown), m.latest, text)
		}
		rec.took = pair.to
	}
	if opened {
		if rec.told[rec.openSeq] {
			m.fail("the message to the %s tells it of opening %d again: %q", a.name, rec.openSeq, text)
		}
		rec.told[rec.openSeq] = true
	}
	if len(pairs) > 0 || opened {
		m.ran[newsModelTold]++
	}
}

func (m *newsModel) namesExactly(row *newsModelRow, rec *newsModelRecord, text string, named []newsModelLink, opened bool, news record.DeliveryNews) string {
	own, round, _ := reviewround.Split(news.Task)
	if !strings.Contains(text, own) || !strings.HasSuffix(text, round) {
		return fmt.Sprintf("it says that the message opens with the start's own text %q, and the message %q does not", news.Task, text)
	}
	gen, treeGen := m.gens(row)
	var pairs []newsModelLink
	for _, item := range news.Items {
		if item.Issue != row.issue || item.Audience != row.audience || item.Agent != rec.agent || item.Step != record.DesignStepSpec {
			return fmt.Sprintf("it carries an item of the %s of the record of agent %q of %s's %s row, which is not the record of the %s",
				item.Step, item.Agent, item.Issue, item.Audience, row.recordName(rec))
		}
		if item.Generation != gen || item.TreeGeneration != treeGen {
			return fmt.Sprintf("it marks its item with generation %d of %s in generation %d of its tree, and the message was written in %d of %d",
				item.Generation, item.Issue, item.TreeGeneration, gen, treeGen)
		}
		pairs = append(pairs, newsModelLinkOf(item))
	}
	opening := newsModelNoOpening
	for _, carried := range news.Openings {
		if carried.Closed {
			continue
		}
		if carried.Issue != row.issue || carried.Audience != row.audience || carried.Agent != rec.agent {
			return fmt.Sprintf("it carries the opening %d on the record of agent %q of %s's %s row, which is not the record of the %s",
				carried.Seq, carried.Agent, carried.Issue, carried.Audience, row.recordName(rec))
		}
		if carried.Generation != gen || carried.TreeGeneration != treeGen {
			return fmt.Sprintf("it marks its opening with generation %d in generation %d of its tree, and the message was written in %d of %d",
				carried.Generation, carried.TreeGeneration, gen, treeGen)
		}
		opening = carried.Seq
	}
	if !newsModelSameLinks(pairs, named) {
		return fmt.Sprintf("it carries the version pairs %v, and the message names %v: %q", pairs, named, text)
	}
	if (opening != newsModelNoOpening) != opened || opened && opening != rec.openSeq {
		return fmt.Sprintf("it carries the opening %d (%d is none), and the message tells of opening %d: %t", opening, newsModelNoOpening, rec.openSeq, opened)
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

// check holds the record of each reader to what the messages told it.
func (m *newsModel) check() {
	m.t.Helper()
	told := m.toldRows()
	for _, row := range m.rows() {
		for _, rec := range row.records {
			says := told[record.ToldKey{Issue: row.issue, Audience: row.audience, Agent: rec.agent}]
			took, known := says.Took(record.DesignStepSpec)
			if known != (rec.took != newsModelUnknown) || known && took != rec.took {
				m.fail("the record says that the %s took %s, and what it was told gives %s", row.recordName(rec), versionWords(took, known),
					versionWords(rec.took, rec.took != newsModelUnknown))
			}
			if want := !rec.told[rec.openSeq]; says.OpeningOwed != want {
				m.fail("the record owes the %s the opening %d: %t, and by what it was told that is %t", row.recordName(rec), rec.openSeq,
					says.OpeningOwed, want)
			}
		}
	}
}

// newsModelRestRounds bounds the rounds in which the news comes to rest with no step from outside.
const newsModelRestRounds = 8

// quiesce runs what waits, with no step from outside, until nothing waits: each reader was told of everything that is
// approved, and the looks at the news come to rest. A look that the end of a start queued again would go round here for
// ever.
func (m *newsModel) quiesce() {
	m.t.Helper()
	m.trace = append(m.trace, "quiesce")
	rev := m.reviewer
	for range newsModelRestRounds {
		m.r.inTx(func(tx pgx.Tx) error {
			_, err := m.r.engine.PhaseWorkerOwedEntry(m.r.ctx, tx, pathChild, m.childGen, claim.RoleReviewer, rev.token)
			return err
		})
		m.do("tick")
		m.do("reconcile")
		m.do("starts")
		m.do("architect-starts")
		if child := readIssue(m.t, m.r.pool, pathChild); child != nil && len(child.Running) > 0 && child.Running[0].Role == claim.RoleReviewer &&
			rev.machine.Claim().GivenEntryOf(claim.RoleReviewer) < rolePhaseRow(m.t, m.r.pool, pathChild, claim.RoleReviewer).Entry {
			m.trace = append(m.trace, "the reviewer was not given its step's entry: the child's tasks are read again")
			m.relaunch(child.Running[0])
		}
		for _, a := range m.agents() {
			m.hears(a)
		}
		m.check()
		m.trace = append(m.trace, "quiesce round → "+m.state())
		if m.atRest() {
			return
		}
	}
	m.fail("the news did not come to rest in %d rounds with no step from outside: the %s is %+v; outbox %s", newsModelRestRounds, rev.name,
		rev.machine.Claim(), m.outboxRows())
}

func (m *newsModel) atRest() bool {
	m.t.Helper()
	waits := slices.ContainsFunc(m.r.observe(), func(row pathRow) bool {
		return row.kind == record.OutboxKindDesignChanges || row.kind == record.OutboxKindAgentMessage || reviewerStarts(row) || rootArchitectStarts(row)
	})
	readers := []*newsModelRecord{m.stepRecord()}
	if m.architect.machine != nil {
		readers = append(readers, m.root.record(""))
	}
	return !waits && !slices.ContainsFunc(readers, func(rec *newsModelRecord) bool {
		return rec.took != m.latest || !rec.told[rec.openSeq]
	})
}

func (m *newsModel) outboxRows() string {
	var rows []string
	for _, row := range m.r.observe() {
		_, attempts := m.r.still(row)
		rows = append(rows, fmt.Sprintf("%d:%s/%d", row.id, row.kind, attempts))
	}
	return strings.Join(rows, " ")
}

var errNewsModelSend = errors.New("the send had no answer")

// waiting gives the messages that wait for an agent, oldest first.
func (m *newsModel) waiting(a *newsModelAgent) []pathRow {
	m.t.Helper()
	return m.r.held(wordsFor(m.t, a.row.issue, a.role))
}

// hears lets an agent hear each message that waits for it. A text that was written before is heard as it was written,
// and tells the agent nothing that the record does not say already.
func (m *newsModel) hears(a *newsModelAgent) {
	m.t.Helper()
	if a.machine == nil || supervise.IsGone(a.machine.Claim().State) {
		return
	}
	holdWorkerLaunches(m.t, m.r.ctx, m.r.pool, nil)
	for _, row := range m.waiting(a) {
		text, news := wordsOfStart(m.t, m.r.runner, row.id)
		if written, again := a.written[row.id]; again {
			if text != written.text && (text != "" || written.news) {
				m.fail("the %s hears %q after a send that failed, want the text that was written: %+v", a.name, text, written)
			}
			delete(a.written, row.id)
			m.ran[newsModelRepeated]++
			continue
		}
		if text != "" {
			m.tells(a, text, news)
		}
	}
}

// losesAMessage fails the send of the oldest message that waits for an agent. Its text is written, so the agent counts
// as told of the news in it.
func (m *newsModel) losesAMessage(a *newsModelAgent) {
	m.t.Helper()
	holdWorkerLaunches(m.t, m.r.ctx, m.r.pool, nil)
	waiting := m.waiting(a)
	if len(waiting) == 0 {
		m.fail("no message waits for the %s, want one to lose", a.name)
	}
	id, send := waiting[0].id, m.r.runner.reportSender
	defer func() { m.r.runner.reportSender = send }()
	sent := ""
	m.r.runner.reportSender = refuseSends(&sent)
	runLeased(m.t, m.r.runner, id)
	if sent == "" {
		return
	}
	row, _, held := rowUnder(m.t, m.r.pool, id)
	if !held || row.FirstPublish == nil || row.FirstPublish.Message != sent {
		m.fail("after a send of %q that failed the message of the %s is %+v (waits %t), want the text kept for the next try", sent, a.name, row.FirstPublish, held)
	}
	if written, again := a.written[id]; again {
		if written.text != sent {
			m.fail("the second try sends the %s %q, want the text of the first: %q", a.name, sent, written.text)
		}
		return
	}
	var news record.DeliveryNews
	if err := json.Unmarshal([]byte(row.FirstPublish.Payload), &news); err != nil {
		m.fail("decode the news %s of the message to the %s: %v", row.FirstPublish.Payload, a.name, err)
	}
	a.written[id] = newsModelText{text: sent, news: !news.Empty()}
	m.tells(a, sent, news)
}
