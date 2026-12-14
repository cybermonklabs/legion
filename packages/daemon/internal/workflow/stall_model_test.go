package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testmodels"
)

// stallInstance is one instance of the stall-notice model the replay runs, with its seed and
// bounds, and what its traces must reach for the replay to have compared anything.
type stallInstance struct {
	opts       modelreplay.RunOptions
	extraSeeds []string
	// reached says what is missing from the coverage, "" when nothing is.
	reached func(stallCoverage) string
}

// stallInstances are the two families of stall_notice_conformance.qnt the replay runs: every phase and
// base rule (stall_notice_conformance), and sessions that end and come back while a conflict
// stands (stall_notice_conformance_sessions), which reach the notice's replay at a launch and the
// landed message. A landed merge after approval queues no new reviewer ask (mergeForwardLanded).
var stallInstances = []stallInstance{
	{
		opts: modelreplay.RunOptions{Main: "tests/models/stall-notice/stall_notice_conformance.qnt", Module: "stall_notice_conformance",
			Seed: "0x6565", Traces: 60, Samples: 60, Steps: 100},
		extraSeeds: []string{"0x6567"},
		reached: func(c stallCoverage) string {
			return missing(map[string]int{"confirmations": c.Confirmed, "notices": c.Notices, "asks": c.Asks, "deliveries": c.Delivered,
				"launches": c.Launches, "probes": c.Probes})
		},
	},
	{
		opts: modelreplay.RunOptions{Main: "tests/models/stall-notice/stall_notice_conformance.qnt", Module: "stall_notice_conformance_sessions",
			Seed: "0x6566", Traces: 30, Samples: 30, Steps: 80},
		extraSeeds: []string{"0x6568"},
		reached: func(c stallCoverage) string {
			return missing(map[string]int{"notices": c.Notices, "deliveries": c.Delivered, "launches": c.Launches, "probes": c.Probes})
		},
	},
}

// missing names each count that is zero, in name order.
func missing(counts map[string]int) string {
	var none []string
	for name, n := range counts {
		if n == 0 {
			none = append(none, name)
		}
	}
	sort.Strings(none)
	return strings.Join(none, ", ")
}

// TestStallNoticeAgreesWithTheModel replays the traces of the stall-notice model's conformance
// instances against the engine (dispatch://INFRA-6565/spec#b-r-conformance). Each step of a trace
// is stated as the facts the daemon would apply for it, and after each step the engine's record of
// the issue and its pull request, the rows it queued and the reads it asked for are compared with
// the model's state. At each state it also rolls back the refused inputs listed by probes and
// checks delivery fences. stallProbeCatalogue states which actions have probes and why other
// actions belong to the environment, wrappers or the scheduler replay; this is not every input.
func TestStallNoticeAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("TestStallNoticeAgreesWithTheModel needs PostgreSQL: set LEGION_TEST_PG_DSN; the model replay does not skip")
	}
	quint := modelreplay.Quint(t)
	t.Run("probe catalogue", TestStallNoticeProbeCatalogueNamesEveryAction)
	t.Run("conflict notice source", stallConflictNoticeSource)
	t.Run("handoff merge-forward guards", stallHandoffMergeForwardGuards)
	for _, instance := range stallInstances {
		t.Run(instance.opts.Module, func(t *testing.T) {
			var traces []modelreplay.Trace
			for _, seed := range append([]string{instance.opts.Seed}, instance.extraSeeds...) {
				opts := instance.opts
				opts.Seed = seed
				opts.Traces = testmodels.Samples(t, 2, opts.Traces)
				opts.Samples = opts.Traces
				t.Logf("Quint replay of %s: seed=%s, traces=%d, samples=%d, steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
				batch := quint.Run(t, opts)
				for i := range batch {
					batch[i].Name = seed + "/" + batch[i].Name
				}
				traces = append(traces, batch...)
			}
			replayStallTraces(t, instance.opts.Module, traces, instance.reached)
		})
	}
	// What the simulated traces do not reach for sure, hand-written runs of the model reach: a
	// notice given again at its owner's next launch, and a merge forward landing in merging with
	// no new reviewer ask. The complete outbox comparison checks that absence as well as the landed.
	t.Run("hand-written", func(t *testing.T) {
		replayStallTraces(t, "the hand-written runs", stallScriptTraces(t), func(c stallCoverage) string {
			counts := map[string]int{"replays at a launch": c.Replayed, "landed rows": c.Landed, "merger landings without a new review": c.MergerLandings, "probes": c.Probes}
			for _, guard := range []string{
				"deliver notice applies=true", "deliver notice applies=false", "deliver notice refuses wrong generation",
				"deliver notice refuses wrong repository", "deliver notice refuses wrong number", "deliver notice refuses wrong head",
				"deliver notice refuses wrong phase", "applyRead refuses an unrecorded pull request", "confirmRow give-up refuses an absent first read",
				"advance sign-off refuses outside accepting", "moveBack refuses an empty target",
				"advance implementing preserves phase until the pull request is recorded", "merge ignores an unrecorded pull request",
				"expireReviews refuses an absent deferred review",
			} {
				counts[guard] = c.Guards[guard]
			}
			return missing(counts)
		})
	})
}

// replayStallTraces replays traces, each on a database of its own and in parallel, so one run
// names each state where the code and the model part, and fails where they reached too little of
// what reached names.
func replayStallTraces(t *testing.T, what string, traces []modelreplay.Trace, reached func(stallCoverage) string) {
	covers := make([]stallCoverage, len(traces))
	t.Run("traces", func(t *testing.T) {
		for i, trace := range traces {
			t.Run(trace.Name, func(t *testing.T) {
				t.Parallel()
				r := &stallReplay{t: t, trace: what + "-" + trace.Name, vars: stallPrefix(trace.Vars), cover: &covers[i]}
				modelreplay.Replay(t, trace, r.step)
			})
		}
	})
	var seen stallCoverage
	for _, c := range covers {
		seen.add(c)
	}
	t.Logf("coverage of %s: %+v", what, seen)
	// A replay that never reached what its traces are for compared nothing that matters, and is
	// no pass.
	if none := reached(seen); none != "" {
		t.Errorf("%s reached no %s: %+v", what, none, seen)
	}
	if what == "the hand-written runs" && seen.Guards["advance refuses the head a merge-forward replaced"] == 0 {
		t.Error("the hand-written runs did not probe a completion of the head a merge forward replaced")
	}
}

// stallPrefix is the prefix of a trace's variable names: the module the trace was generated from,
// then the stall_notice it imports.
func stallPrefix(vars []string) string {
	for _, name := range vars {
		if prefix, ok := strings.CutSuffix(name, "rec"); ok && strings.HasSuffix(prefix, "::stall_notice::") {
			return prefix
		}
	}
	return ""
}

// stallCoverage counts what the replay compared.
type stallCoverage struct {
	States, Confirmed, Notices, Asks, Holds, Withdrawn, Landed, MergerLandings, ChecksRed, Delivered, Launches, Replayed, Probes int
	// Steps counts the steps replayed by action, a move by the phase it leaves.
	Steps  map[string]int
	Guards map[string]int
}

func (c *stallCoverage) add(o stallCoverage) {
	c.States += o.States
	c.Confirmed += o.Confirmed
	c.Notices += o.Notices
	c.Asks += o.Asks
	c.Holds += o.Holds
	c.Withdrawn += o.Withdrawn
	c.Landed += o.Landed
	c.MergerLandings += o.MergerLandings
	c.ChecksRed += o.ChecksRed
	c.Delivered += o.Delivered
	c.Launches += o.Launches
	c.Replayed += o.Replayed
	c.Probes += o.Probes
	for guard, n := range o.Guards {
		if c.Guards == nil {
			c.Guards = map[string]int{}
		}
		c.Guards[guard] += n
	}
	for step, n := range o.Steps {
		if c.Steps == nil {
			c.Steps = map[string]int{}
		}
		c.Steps[step] += n
	}
}

const (
	stallKey  = "LEGION-208"
	stallRepo = "sjawhar/legion"
	stallPR   = 42
)

// stallHeads maps the model's head n to a commit.
var stallHeads = []string{headOne, headTwo, headThree}

func stallSHA(h int) string {
	if h < 0 || h >= len(stallHeads) {
		return ""
	}
	return stallHeads[h]
}

func stallHeadOf(sha string) int {
	if sha == "" {
		return -1
	}
	if i := slices.Index(stallHeads, sha); i >= 0 {
		return i
	}
	return -2
}

// The model's state, decoded from one ITF state.

type mRules struct{ unread, strict, required bool }

type mAsk struct {
	head             int
	role, phase, why string
	landed, withdraw bool
	sentLaunch       int
}

type mAssign struct {
	head        int
	role, phase string
}

type mRecord struct {
	phase, prState string
	head           int
	ci             string
	firstHead      int
	firstAge       int
	firstRow       bool
	conflicting    int
	ask            mAsk
	reviewed       int
	deferred       int
	notice         mNotice
	pending        []mAssign
	held           bool
	baseMoved      int
	launches       map[string]int
	mergeableAt    int
}

type mAnswer struct {
	head        int
	mergeable   string
	rulesUnread bool
	ci          string
}

type mRow struct {
	kind, role string
	head       int
	phase      string
}

func (m mRow) String() string {
	return fmt.Sprintf("%s to %s of head %d in %s", m.kind, m.role, m.head, m.phase)
}

type mGitHub struct {
	state     string
	head      int
	conflicts bool
	computed  bool
	ci        string
}

type mState struct {
	gh       mGitHub
	rec      mRecord
	owed     []string
	inflight []mAnswer
	outbox   []mRow
	live     []string
	netHeads []int
	rules    mRules
	netBases []int
	line     []string
}

// itf decodes ITF values, keeping the first error.
type itf struct{ err error }

func (d *itf) fail(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf(format, args...)
	}
}

func (d *itf) field(v modelreplay.Value, name string) modelreplay.Value {
	rec, ok := v.(modelreplay.Record)
	if !ok {
		d.fail("expected a record with field %q, got %T", name, v)
		return nil
	}
	f, ok := rec[name]
	if !ok {
		d.fail("record has no field %q", name)
	}
	return f
}

func (d *itf) at(v modelreplay.Value, key string) modelreplay.Value {
	m, ok := v.(modelreplay.Map)
	if !ok {
		d.fail("expected a map with key %q, got %T", key, v)
		return nil
	}
	for _, e := range m {
		if e.Key == key {
			return e.Value
		}
	}
	d.fail("map has no key %q", key)
	return nil
}

func (d *itf) int(v modelreplay.Value) int {
	n, ok := v.(*big.Int)
	if !ok || !n.IsInt64() {
		d.fail("expected an integer, got %v", v)
		return 0
	}
	return int(n.Int64())
}

func (d *itf) str(v modelreplay.Value) string {
	s, ok := v.(string)
	if !ok {
		d.fail("expected a string, got %v", v)
	}
	return s
}

func (d *itf) bool(v modelreplay.Value) bool {
	b, ok := v.(bool)
	if !ok {
		d.fail("expected a bool, got %v", v)
	}
	return b
}

func (d *itf) elems(v modelreplay.Value) []modelreplay.Value {
	switch v := v.(type) {
	case modelreplay.List:
		return v
	case modelreplay.Set:
		return v
	}
	d.fail("expected a list or a set, got %T", v)
	return nil
}

func (d *itf) strs(v modelreplay.Value) []string {
	var out []string
	for _, e := range d.elems(v) {
		out = append(out, d.str(e))
	}
	sort.Strings(out)
	return out
}

// pick is the value of a nondeterministic pick the action made.
func (d *itf) pick(s modelreplay.State, name string) modelreplay.Value {
	v, ok := s.NondetPicks[name].(modelreplay.Variant)
	if !ok || v.Tag != "Some" {
		d.fail("expected the action %s to pick %s, got %v", s.Action, name, s.NondetPicks[name])
		return nil
	}
	return v.Value
}

func (d *itf) row(v modelreplay.Value) mRow {
	return mRow{kind: d.str(d.field(v, "kind")), role: d.str(d.field(v, "role")), head: d.int(d.field(v, "head")),
		phase: d.str(d.field(v, "phase"))}
}

func (d *itf) rules(v modelreplay.Value) mRules {
	return mRules{unread: d.bool(d.field(v, "unread")), strict: d.bool(d.field(v, "strict")), required: d.bool(d.field(v, "required"))}
}

func (d *itf) assignment(v modelreplay.Value) mAssign {
	return mAssign{head: d.int(d.field(v, "head")), role: d.str(d.field(v, "role")), phase: d.str(d.field(v, "phase"))}
}

func (d *itf) assignments(v modelreplay.Value) []mAssign {
	var out []mAssign
	for _, e := range d.elems(v) {
		out = append(out, d.assignment(e))
	}
	sortAssignments(out)
	return out
}

// decodeStallState decodes the model's state, whose variables are named with prefix (the
// instance's module, then the imported stall_notice).
func decodeStallState(s modelreplay.State, prefix string) (mState, error) {
	d := &itf{}
	v := func(name string) modelreplay.Value {
		x, ok := s.Vars[prefix+name]
		if !ok {
			d.fail("the trace has no variable %s%s", prefix, name)
		}
		return x
	}
	var m mState
	g := d.at(v("gh"), "A")
	m.gh = mGitHub{state: d.str(d.field(g, "state")), head: d.int(d.field(g, "head")), conflicts: d.bool(d.field(g, "conflicts")),
		computed: d.bool(d.field(g, "computed")), ci: d.str(d.field(g, "ci"))}
	x := d.at(v("rec"), "A")
	first, ask, notice := d.field(x, "first"), d.field(x, "ask"), d.field(x, "notice")
	m.rec = mRecord{
		phase: d.str(d.field(x, "phase")), prState: d.str(d.field(x, "prState")), head: d.int(d.field(x, "head")),
		ci: d.str(d.field(x, "ci")), firstHead: d.int(d.field(first, "head")), firstAge: d.int(d.field(first, "age")),
		held: d.bool(d.field(x, "held")), baseMoved: d.int(d.field(x, "baseMoved")), launches: map[string]int{},
		firstRow: d.bool(d.field(first, "row")), conflicting: d.int(d.field(x, "conflicting")),
		ask: mAsk{head: d.int(d.field(ask, "head")), role: d.str(d.field(ask, "role")), phase: d.str(d.field(ask, "phase")),
			why: d.str(d.field(ask, "why")), landed: d.bool(d.field(ask, "landed")), withdraw: d.bool(d.field(ask, "withdrawn")), sentLaunch: d.int(d.field(ask, "sentLaunch"))},
		reviewed:    d.int(d.field(x, "reviewed")),
		deferred:    d.int(d.field(x, "deferred")),
		mergeableAt: d.int(d.field(x, "mergeableAt")),
		notice: mNotice{head: d.int(d.field(notice, "head")), role: d.str(d.field(notice, "role")),
			phase: d.str(d.field(notice, "phase")), delivered: d.bool(d.field(notice, "delivered")), sentLaunch: d.int(d.field(notice, "sentLaunch"))},
		pending: d.assignments(d.field(x, "pending")),
	}
	for _, role := range []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"} {
		m.rec.launches[role] = d.int(d.at(d.field(x, "launches"), role))
	}
	mem := d.at(v("mem"), "A")
	m.owed = d.strs(d.field(mem, "owed"))
	for _, a := range d.elems(d.field(mem, "inflight")) {
		m.inflight = append(m.inflight, mAnswer{head: d.int(d.field(a, "head")), mergeable: d.str(d.field(a, "mergeable")),
			rulesUnread: d.bool(d.field(a, "rulesUnread")), ci: d.str(d.field(a, "ci"))})
	}
	for _, r := range d.elems(v("outbox")) {
		m.outbox = append(m.outbox, d.row(r))
	}
	sortRows(m.outbox)
	m.live = d.strs(d.at(v("live"), "A"))
	m.netHeads = nil
	for _, h := range d.elems(d.at(d.field(v("net"), "heads"), "A")) {
		m.netHeads = append(m.netHeads, d.int(h))
	}
	for _, b := range d.elems(d.field(v("net"), "bases")) {
		m.netBases = append(m.netBases, d.int(b))
	}
	for _, p := range d.elems(d.field(v("env"), "line")) {
		m.line = append(m.line, d.str(p))
	}
	m.rules = d.rules(d.field(v("env"), "rules"))
	return m, d.err
}

func sortRows(rows []mRow) {
	sort.Slice(rows, func(i, j int) bool { return rows[i].String() < rows[j].String() })
}

func sortAssignments(as []mAssign) {
	sort.Slice(as, func(i, j int) bool { return fmt.Sprint(as[i]) < fmt.Sprint(as[j]) })
}

func (m mState) owes(read string) bool { return slices.Contains(m.owed, read) }

// The model's own rules a probe or a delivery is chosen by, as stall_notice.qnt states them.

func (x mRecord) openAsk() bool {
	return x.prState == "open" && x.ask.head >= 0 && x.ask.head == x.head && !x.ask.landed
}

func (a mAsk) owedAt(at string) bool {
	switch {
	case a.withdraw:
		return false
	case a.role == "merger":
		return at == "merging"
	case a.phase == "implementing":
		return at == "implementing"
	}
	return true
}

func (x mRecord) noticeOwed() bool {
	return x.prState == "open" && x.phase != "done" && x.conflicting >= 0 && x.conflicting == x.head && !(x.openAsk() && x.ask.owedAt(x.phase))
}

// askStale is the model's rowStale of an ask row.
func (x mRecord) askStale(m mRow) bool {
	return x.phase == "done" || x.head < 0 || x.prState != "open" ||
		(m.role == "merger" && x.phase != "merging") || x.ask.head < 0 || x.ask.head != m.head ||
		x.ask.landed || m.role != x.ask.role || !x.ask.owedAt(x.phase)
}

// A row the engine queued, as the model names one.
type eRow struct {
	mRow
	ids     []int64
	notice  *record.ConflictDelivery
	token   string
	message *record.MergeForwardMessage
}

// stallReplay drives one trace.
type stallReplay struct {
	t     *testing.T
	trace string
	// vars is the prefix of the trace's variable names.
	vars   string
	cover  *stallCoverage
	pool   *pgxpool.Pool
	engine *Engine
	clock  time.Time
	gh     time.Time
	// pushedAt is GitHub's updated_at of each head's push, which its synchronize carries.
	pushedAt map[int]time.Time
	reads    []string
	events   int
	// readAt is the read time of each answer the model holds, in the model's order.
	readAt []time.Time
	// stateReadAt is the read time of the last answer applied for the record's head.
	stateReadAt time.Time
	// firstAt is the read time of the answer that made the model's first read.
	firstAt time.Time
	launch  map[string]uint64
	prev    mState
	rules   mRules
}

func (r *stallReplay) step(s modelreplay.State) error {
	cur, err := decodeStallState(s, r.vars)
	if err != nil {
		return fmt.Errorf("decode the model's state: %w", err)
	}
	r.cover.States++
	if s.Action == "init" {
		if err := r.seed(cur); err != nil {
			return err
		}
		r.prev = cur
		if err := r.compare(s, mState{}, cur, nil); err != nil {
			return err
		}
		return r.probes(cur)
	}
	pre := r.prev
	step := s.Action
	if step == "advance" || step == "moveBack" {
		step += " from " + pre.rec.phase
	}
	if r.cover.Steps == nil {
		r.cover.Steps = map[string]int{}
	}
	r.cover.Steps[step]++
	r.reads = nil
	r.clock = r.clock.Add(time.Millisecond)
	var did []string
	if err := r.act(s, pre, cur, &did); err != nil {
		return fmt.Errorf("%w (facts: %s)", err, strings.Join(did, "; "))
	}
	if cur.rec.head != pre.rec.head || s.Action == "reopen" {
		// A head move clears the record's read time (classify.advance), and a reopen builds the
		// record afresh (pullRequestOpened).
		r.stateReadAt = time.Time{}
	}
	if err := r.compare(s, pre, cur, did); err != nil {
		return fmt.Errorf("%w (facts: %s)", err, strings.Join(did, "; "))
	}
	if err := r.probes(cur); err != nil {
		return err
	}
	r.prev = cur
	return nil
}

// seed records the issue as the model's initial state has it, using that scenario's task line
// and initial phase, with no pull request recorded yet.
func (r *stallReplay) seed(cur mState) error {
	// The initial state names the phase and the base's rules, whichever scenario picked them.
	at := phase.Phase(cur.rec.phase)
	r.rules = cur.rules
	t := r.t
	r.clock = time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)
	r.gh = time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	r.pushedAt = map[int]time.Time{0: r.gh}
	r.launch = map[string]uint64{}
	for role, launch := range cur.rec.launches {
		r.launch[role] = uint64(launch)
	}
	r.engine = New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ReviewAppLogin: testReviewApp,
		Repositories: testRepositories, ProductionCheckRole: claim.RoleTester,
		Clock: func() time.Time { return r.clock },
		ReadMergeState: func(pr PullRequestKey) {
			r.reads = append(r.reads, fmt.Sprintf("ladder %s#%d", pr.Repo, pr.Number))
		},
		ReadBaseMergeStates: func(_, _ string, reads []BaseRead) {
			for _, read := range reads {
				r.reads = append(r.reads, fmt.Sprintf("base %s#%d once=%t", read.Repo, read.Number, read.Once))
			}
		},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.pool = migratedPool(t)
	status := PhaseStatus(at)
	if at == phase.Admitted {
		status = "in_progress"
	}
	initial := at
	if initial == phase.AwaitingChildren {
		initial = phase.Implementing
	}
	standsIn(t, r.pool, initial, status)
	if at == phase.AwaitingChildren {
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(t.Context(), tx, stallKey)
			if err != nil {
				return err
			}
			waited := r.clock
			issue.Phase = at
			issue.ChildrenWait, issue.ChildrenWaitedAt = &record.ChildrenWait{Start: phase.Implementing, Task: "model held start", Reason: "model child wait", Since: waited}, &waited
			return records.PutIssue(t.Context(), tx, *issue)
		})
	}
	steps := make([]string, 0, len(cur.line))
	for _, next := range cur.line {
		at := phase.Phase(next)
		if at == phase.Retro || at == phase.Merging {
			continue
		}
		role := string(RoleFor(at))
		if at == phase.Accepting {
			role = "acceptance"
		}
		if role == "" {
			return fmt.Errorf("model task line contains unsupported phase %q", next)
		}
		steps = append(steps, role)
	}
	seedStepsPlan(t, r.pool, stallKey, 1, steps...)
	// The run began before GitHub's first event of its pull request, as a run that opens one does:
	// a close or a merge GitHub made before the run began records nothing of the pull request
	// (earlierRunChange). Its line is the model's: a line with the retro before the merge is the one
	// a run recorded before the retro moved beside the merge walks (RunRetro.RetroBesideMerge).
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, stallKey)
		if err != nil || issue == nil {
			return fmt.Errorf("read the seeded issue: %v", err)
		}
		return records.MarkRunStarted(t.Context(), tx, stallKey, 1, issue.Tree, r.gh.Add(-time.Hour), !slices.Contains(cur.line, "retro"))
	})
	if at != phase.Admitted {
		place := record.TaskPlace{Kind: record.PlaceRetro}
		switch at {
		case phase.Merging:
			place = record.TaskPlace{Kind: record.PlaceMerge}
		case phase.Retro:
		case phase.AwaitingChildren:
			// The model's parent waits before its line's first phase (advance), so its task has
			// not started.
			place = record.TaskPlace{}
		default:
			atRole := string(RoleFor(at))
			for i, role := range steps {
				if role == atRole || (role == "acceptance" && at == phase.Accepting) {
					place = record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}
				}
			}
		}
		if place.Kind != "" {
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				return record.NewStore().MoveTask(t.Context(), tx, stallKey, 1, "a", place, record.TaskRunning)
			})
		}
		seedPhase(t, r.pool, record.PhaseRow{Issue: stallKey, Role: claim.RoleImplementer, Claim: "implement-claim", Entry: 1})
		if worker := RoleFor(at); worker != "" && worker != claim.RoleImplementer && worker != claim.RoleArchitect {
			seedPhase(t, r.pool, record.PhaseRow{Issue: stallKey, Role: worker, Claim: claim.Token(string(worker) + "-claim"), Entry: 1})
		}
	}
	seedClaimSession(t, r.pool, reviewClaim, "ses-reviewer")
	if got := issuePhase(t, r.pool); string(got) != cur.rec.phase {
		return fmt.Errorf("seeded the issue in %s, the model starts it in %s", got, cur.rec.phase)
	}
	return nil
}

func ownerOfModel(p string) string {
	if role := RoleFor(phase.Phase(p)); role != "" {
		return string(role)
	}
	return "architect"
}

// act applies the facts that state the model's step.
func (r *stallReplay) act(s modelreplay.State, pre, cur mState, did *[]string) error {
	d := &itf{}
	switch s.Action {
	case "pushHead":
		if cur.gh.head != pre.gh.head {
			r.gh = r.gh.Add(time.Second)
			r.pushedAt[cur.gh.head] = r.gh
		}
	case "pushBase", "compute", "runCI", "crash", "stutter", "pauseProject", "resumeProject", "stopAccepting", "acceptForwards":
		// Environment state: GitHub/CI reaches the engine on its read; project pauses gate the
		// outbox outside this engine. The daemon delivery replay reads env.paused and tests that gate.
	case "tick":
		r.clock = r.clock.Add(30 * time.Second)
	case "restart":
		// The daemon's memory of reads is lost; the record and the outbox stay.
		r.readAt = nil
	case "applyHeadEvent", "applyAnyHeadEvent":
		k := 0
		if s.Action == "applyAnyHeadEvent" {
			k = d.int(d.pick(s, "k"))
		}
		if d.err != nil {
			return d.err
		}
		h := pre.netHeads[k]
		return r.headEvent(pre.rec.head, h, did)
	case "applyBaseEvent", "applyAnyBaseEvent":
		k := 0
		if s.Action == "applyAnyBaseEvent" {
			k = d.int(d.pick(s, "k"))
		}
		if d.err != nil {
			return d.err
		}
		return r.apply(did, intake.BasePush{Repo: stallRepo, Branch: "main", After: fmt.Sprintf("base-%d", pre.netBases[k])})
	case "read":
		r.readAt = append(r.readAt, r.clock)
		if cur.rec.head != pre.rec.head {
			// A read follows the head GitHub shows first (the daemon's followHead, or the opened
			// issuePullRequest applies for an issue with no pull request recorded).
			return r.follow(pre.rec.head, cur.rec.head, did)
		}
	case "confirmRow":
		if cur.rec.head != pre.rec.head {
			if err := r.follow(pre.rec.head, cur.rec.head, did); err != nil {
				return err
			}
		}
		switch {
		case len(cur.inflight) > len(pre.inflight):
			r.readAt = append(r.readAt, r.clock)
			return r.endConfirmRow(did)
		case pre.rec.firstHead >= 0 && cur.rec.firstHead < 0:
			*did = append(*did, "ConflictConfirmDone")
			if err := r.endConfirmRow(did); err != nil {
				return err
			}
			return r.apply(did, intake.ConflictConfirmDone{Issue: stallKey, Number: stallPR, Head: stallSHA(pre.rec.firstHead), FirstReadAt: r.firstAt})
		case pre.rec.firstRow && !cur.rec.firstRow:
			// The row ends with no read: the pull request closed or its head moved (conflictReadLeft).
			return r.endConfirmRow(did)
		}
	case "applyAny", "applyRead":
		k := d.int(d.pick(s, "k"))
		if d.err != nil {
			return d.err
		}
		return r.applyAnswer(pre, cur, k, did)
	case "advance":
		return r.advance(pre, did)
	case "moveBack":
		return r.moveBack(pre, did)
	case "review":
		fact := r.handoff(claim.RoleReviewer, "reviewer-claim", pre.rec.head, "", true)
		fact.Summary = "technical review finished with no decision"
		return r.apply(did, fact)
	case "merge":
		return r.apply(did, intake.PullRequestMerged{Repo: stallRepo, Number: stallPR, MergeSHA: "4444444444444444444444444444444444444444",
			HeadSHA: stallSHA(pre.gh.head)})
	case "close":
		r.gh = r.gh.Add(time.Second)
		return r.apply(did, intake.PullRequestClosed{Repo: stallRepo, Number: stallPR, HeadSHA: stallSHA(pre.gh.head), UpdatedAt: r.gh})
	case "reopen":
		r.gh = r.gh.Add(time.Second)
		return r.apply(did, intake.PullRequestOpened{Repo: stallRepo, Number: stallPR, Branch: "legion/" + stallKey, Base: "main",
			HeadSHA: stallSHA(pre.gh.head), UpdatedAt: r.gh, Reopened: true})
	case "holdWith":
		return r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.engine.store.Issue(ctx, tx, stallKey)
			if err != nil {
				return err
			}
			issue.Phase, issue.Hold = phase.Phase(cur.rec.phase), nil
			if cur.rec.held {
				issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Phase(cur.rec.phase)}
				issue.ChildrenWait = nil
			}
			if !cur.rec.held && cur.rec.phase == "awaiting_children" {
				waited := r.clock
				issue.ChildrenWait, issue.ChildrenWaitedAt = &record.ChildrenWait{Start: phase.Implementing, Task: "model held start", Reason: "model child wait", Since: waited}, &waited
			}
			return r.engine.store.PutIssue(ctx, tx, *issue)
		})
	case "expireReviews":
		r.clock = r.clock.Add(classify.NullMergeableTellAfter)
		return r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			*did = append(*did, "entry sweep after the deferred-review deadline")
			return r.engine.expireDeferredReviews(ctx, tx)
		})
	case "readyAgain":
		role := d.str(d.pick(s, "r"))
		if d.err != nil {
			return d.err
		}
		return r.apply(did, intake.ClaimReady{Issue: stallKey, Role: claim.Role(role), Launch: r.launch[role]})
	case "launch":
		role := d.str(d.pick(s, "r"))
		if d.err != nil {
			return d.err
		}
		r.launch[role]++
		r.cover.Launches++
		return r.apply(did, intake.ClaimReady{Issue: stallKey, Role: claim.Role(role), Launch: r.launch[role]})
	case "deliverFor", "deliver", "attempt", "refuse", "refuseWith":
		m := d.row(d.pick(s, "m"))
		if d.err != nil {
			return d.err
		}
		if answer, refused := s.NondetPicks["answer"].(modelreplay.Variant); refused && answer.Tag == "Some" {
			return r.refused(cur, m, d.str(answer.Value), did)
		}
		return r.deliver(pre, m, did)
	default:
		return fmt.Errorf("no fact states the model's action %q", s.Action)
	}
	return nil
}

func (r *stallReplay) headEvent(recorded, h int, did *[]string) error {
	if recorded < 0 {
		return r.apply(did, intake.PullRequestOpened{Repo: stallRepo, Number: stallPR, Branch: "legion/" + stallKey, Base: "main",
			HeadSHA: stallSHA(h), UpdatedAt: r.pushedAt[h]})
	}
	return r.apply(did, intake.PullRequestSynchronized{Repo: stallRepo, Number: stallPR, Branch: "legion/" + stallKey, Base: "main",
		Before: stallSHA(h - 1), HeadSHA: stallSHA(h), UpdatedAt: r.pushedAt[h]})
}

func (r *stallReplay) follow(recorded, h int, did *[]string) error {
	if recorded < 0 {
		return r.apply(did, intake.PullRequestOpened{Repo: stallRepo, Number: stallPR, Branch: "legion/" + stallKey, Base: "main",
			HeadSHA: stallSHA(h), UpdatedAt: r.gh})
	}
	return r.apply(did, intake.PullRequestSynchronized{Repo: stallRepo, Number: stallPR, Branch: "legion/" + stallKey,
		HeadSHA: stallSHA(h), UpdatedAt: r.gh})
}

// endConfirmRow ends the queued second read of the model's first read, as the daemon's executor
// deletes the row it ran.
func (r *stallReplay) endConfirmRow(did *[]string) error {
	*did = append(*did, "end the conflict_confirm row")
	_, err := r.pool.Exec(context.Background(), `delete from outbox where issue = $1 and kind = $2 and payload->>'head' = $3`,
		stallKey, string(record.OutboxKindConflictConfirm), stallSHA(r.prev.rec.firstHead))
	return err
}

// applyAnswer applies the model's answer k as the read's PullRequestMergeability, with the read
// time it was read at, and CI settled into the record where the answer carries a settlement.
func (r *stallReplay) applyAnswer(pre, cur mState, k int, did *[]string) error {
	if k >= len(pre.inflight) || len(r.readAt) != len(pre.inflight) {
		return fmt.Errorf("the model applies answer %d of %d, and the replay holds %d read times", k, len(pre.inflight), len(r.readAt))
	}
	a, readAt := pre.inflight[k], r.readAt[k]
	if a.head == pre.rec.head {
		r.readAt = r.readAt[k+1:]
	} else {
		r.readAt = append(slices.Clone(r.readAt[:k]), r.readAt[k+1:]...)
	}
	fact := intake.PullRequestMergeability{Repo: stallRepo, Number: stallPR, Base: "main", HeadSHA: stallSHA(a.head), ReadAt: readAt}
	switch a.mergeable {
	case "CONFLICTING":
		fact.Mergeable, fact.MergeState = record.MergeabilityConflicting, record.MergeStateDirty
		rules := &record.BaseRules{Strict: r.rules.strict}
		if r.rules.required {
			rules.Required = []string{"ci"}
		}
		if r.rules.unread || a.rulesUnread {
			rules.Unread = "GET /repos/sjawhar/legion/rules/branches/main: 502"
		}
		fact.Rules = rules
	case "MERGEABLE":
		fact.Mergeable, fact.MergeState = record.MergeabilityMergeable, record.MergeStateClean
	default:
		fact.Mergeable, fact.MergeState = record.MergeabilityUnknown, record.MergeStateUnknown
	}
	switch a.ci {
	case "running":
		fact.HeadChecks = record.HeadChecksRunning
	case "green", "red", "missing":
		fact.HeadChecks = record.HeadChecksConcluded
	}
	if a.head == pre.rec.head && (a.ci == "green" || a.ci == "red") {
		if err := r.settle(a.head, a.ci, did); err != nil {
			return err
		}
	}
	if err := r.apply(did, fact); err != nil {
		return err
	}
	if a.head == pre.rec.head {
		r.stateReadAt = readAt
	}
	if cur.rec.firstHead >= 0 && cur.rec.firstRow && cur.rec.firstAge == 0 &&
		(pre.rec.firstHead != cur.rec.firstHead || !pre.rec.firstRow || pre.rec.firstAge != 0) {
		r.firstAt = readAt
	}
	if cur.rec.conflicting >= 0 && pre.rec.conflicting != cur.rec.conflicting {
		r.cover.Confirmed++
	}
	return nil
}

// settle writes the concluded head result carried by an answer. A red result is present, not
// missing, at the technical-review boundary (classify.technicalReviewNeedsMerge).
func (r *stallReplay) settle(h int, ci string, did *[]string) error {
	sha := stallSHA(h)
	conclusion, failing := record.RunSucceeded, []string{}
	if ci == "red" {
		conclusion, failing = record.RunFailed, []string{"ci"}
	}
	var err error
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		pr, e := record.NewStore().PullRequest(context.Background(), tx, stallKey)
		if e != nil || pr == nil {
			err = fmt.Errorf("settle CI on a pull request the record does not hold (%v)", e)
			return nil
		}
		if pr.CheckedHead == sha && len(pr.CheckRuns) == 1 && pr.CheckRuns[0].Conclusion == conclusion {
			return nil
		}
		*did = append(*did, fmt.Sprintf("CI settled %s on head %d", conclusion, h))
		pr.CheckedHead, pr.Failing, pr.Cancelled = sha, failing, []string{}
		pr.CheckRuns = []record.AttemptRun{{Name: "ci", ID: int64(r.events + 1), Head: sha, Conclusion: conclusion}}
		return record.NewStore().PutPullRequest(context.Background(), tx, *pr)
	})
	return err
}

// handoff is role's completion at head, reported by the claim that works role's step
// (workerClaim, record.WorkerClaimOfRow): only that claim's completion reports the step
// (HANDOFF_NOT_THE_STEPS_WORKER), and a seeded row that names no claim of the project is worked by
// the role's own token. seeded reports a step the record names no worker of.
func (r *stallReplay) handoff(role claim.Role, seeded claim.Token, head int, verdict string, withRecord bool) intake.HandoffComplete {
	r.events++
	token := seeded
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.engine.store.Issue(ctx, tx, stallKey)
		if err != nil || issue == nil {
			return err
		}
		worker, err := r.engine.workerClaim(ctx, tx, *issue, role)
		if err == nil && worker != "" {
			token = worker
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the claim that works the %s's step: %v", role, err)
	}
	fact := intake.HandoffComplete{Generation: 1, Issue: stallKey, Role: role, Claim: token, Summary: string(role) + " done",
		Verdict: verdict, Commit: stallSHA(head)}
	if withRecord {
		fact.HandoffRecord, fact.HandoffVersion = fmt.Sprintf("%s-%d", role, r.events), 1
	}
	return fact
}

// advance states the move to the next phase: the completion, review or sign-off the phase's worker
// ends it with.
func (r *stallReplay) advance(pre mState, did *[]string) error {
	h := pre.rec.head
	switch pre.rec.phase {
	case "admitted":
		*did = append(*did, "StartFirstPhase")
		return r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.engine.store.Issue(ctx, tx, stallKey)
			if err != nil || issue == nil {
				return fmt.Errorf("read the issue to start its first phase: %v", err)
			}
			return r.engine.StartFirstPhase(ctx, tx, *issue, nil)
		})
	case "awaiting_children":
		*did = append(*did, "ReturnFromChildren (admission finds no open child)")
		return r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.engine.store.Issue(ctx, tx, stallKey)
			if err != nil {
				return err
			}
			return r.engine.ReturnFromChildren(ctx, tx, *issue)
		})
	case "implementing":
		return r.apply(did, r.handoff(claim.RoleImplementer, "implement-claim", h, "", true))
	case "testing":
		return r.apply(did, r.handoff(claim.RoleTester, "tester-claim", h, "pass", true))
	case "reviewing":
		r.events++
		return r.apply(did, intake.PullRequestReview{Repo: stallRepo, Number: stallPR, ID: int64(r.events), State: "approved",
			CommitID: stallSHA(h), HeadSHA: stallSHA(h), Author: testReviewApp, Body: reviewBody("ship it", stallSHA(h)), SubmittedAt: r.clock})
	case "accepting":
		return r.apply(did, rootsSignOff(r.t, r.pool, r.engine, stallKey))
	case "retro":
		return r.apply(did, r.handoff(claim.RoleImplementer, "implement-claim", h, "", false))
	}
	return fmt.Errorf("the model advances from %s, which no fact states", pre.rec.phase)
}

// moveBack states the move back to implementing: a tester's fail, a reviewer's request for
// changes, the architect's return, or the implementer's own move back from its retro.
func (r *stallReplay) moveBack(pre mState, did *[]string) error {
	h := pre.rec.head
	reason := "the head conflicts with work the plan did not cover"
	switch pre.rec.phase {
	case "testing":
		return r.apply(did, r.handoff(claim.RoleTester, "tester-claim", h, "fail", true))
	case "reviewing":
		r.events++
		return r.apply(did, intake.PullRequestReview{Repo: stallRepo, Number: stallPR, ID: int64(r.events), State: "changes_requested",
			CommitID: stallSHA(h), HeadSHA: stallSHA(h), Author: testReviewApp, Body: reviewBody("change it", stallSHA(h)), SubmittedAt: r.clock})
	case "accepting":
		return r.apply(did, rootsMoveBack(r.t, r.pool, r.engine, stallKey, phase.Implementing, reason))
	case "retro":
		return r.apply(did, intake.BackwardMove{Issue: stallKey, Requester: claim.RoleImplementer, To: phase.Implementing, Reason: reason})
	}
	return fmt.Errorf("the model moves back from %s, which no fact states", pre.rec.phase)
}

// deliver states the outbox running the row m names: the engine's rows of that kind, role, head
// and phase end as the daemon's executor ends them, and a conflict notice or an ask that reached
// a live session settles its end as the executor does under the fact lock (ConflictNoticeEnded,
// MergeForwardAskEnded).
func (r *stallReplay) deliver(pre mState, m mRow, did *[]string) error {
	rows, _, err := r.queued(context.Background(), r.pool)
	if err != nil {
		return err
	}
	var match []eRow
	for _, row := range rows {
		if row.mRow == m {
			match = append(match, row)
		}
	}
	if len(match) == 0 {
		return fmt.Errorf("the model delivers %s, which the engine has not queued", m)
	}
	r.cover.Delivered++
	live := slices.Contains(pre.live, m.role)
	switch m.kind {
	case "notice":
		modelApplies := pre.rec.noticeOwed() && pre.rec.phase == m.phase && pre.rec.head == m.head &&
			pre.rec.matches(mAssign{head: m.head, role: m.role, phase: m.phase})
		var codeApplies bool
		if err := r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			var err error
			codeApplies, err = stallNoticeApplies(ctx, r.engine.store, tx, stallKey, *match[0].notice, claim.Token(match[0].token))
			return err
		}); err != nil {
			return err
		}
		if modelApplies != codeApplies {
			return fmt.Errorf("the model judges the queued %s applies: %t; the code's ConflictNoticeAt: %t", m, modelApplies, codeApplies)
		}
		reached := live && modelApplies
		*did = append(*did, fmt.Sprintf("deliver %s (reached %t)", m, reached))
		return r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			if err := deleteRows(ctx, tx, match); err != nil {
				return err
			}
			if !reached {
				return nil // The outbox's initial stale fence ends without an end callback.
			}
			launch := r.launch[m.role]
			return stallNoticeEnded(ctx, r.engine.store, tx, stallKey, *match[0].notice, claim.Token(match[0].token), launch, r.clock)
		})
	case "ask":
		reached := live && !pre.rec.askStale(m)
		*did = append(*did, fmt.Sprintf("deliver %s (reached %t)", m, reached))
		return r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			if err := deleteRows(ctx, tx, match); err != nil {
				return err
			}
			var told uint64
			if reached {
				told = r.launch[m.role]
			}
			_, err := MergeForwardAskEnded(ctx, r.engine.store, tx, stallKey, *match[0].message,
				claim.Token(treeRoleToken(r.t, stallKey, claim.Role(m.role))), reached, told, r.launch[m.role], r.clock)
			return err
		})
	}
	*did = append(*did, "deliver "+m.String())
	return r.inFact(func(ctx context.Context, tx pgx.Tx) error { return deleteRows(ctx, tx, match) })
}

func deleteRows(ctx context.Context, tx pgx.Tx, rows []eRow) error {
	for _, row := range rows {
		if _, err := tx.Exec(ctx, "delete from outbox where id = any($1)", row.ids); err != nil {
			return err
		}
	}
	return nil
}

// apply applies one fact as the daemon applies it (intake.ApplyFact), after the boot pass the
// workflow tests run before each fact. A refusal is a disagreement: the model took the step.
func (r *stallReplay) apply(did *[]string, fact intake.Fact) error {
	r.events++
	*did = append(*did, fmt.Sprintf("%T%+v", fact, fact))
	bootBefore(r.t, r.pool, r.engine)
	result, err := intake.ApplyFact(context.Background(), r.pool, "model", fmt.Sprintf("%s-%d", r.trace, r.events), fact, r.engine, admissionStub{})
	if err != nil {
		return fmt.Errorf("apply %T: %w", fact, err)
	}
	factLeft(r.t, r.pool)
	if result.Refusal != nil {
		return fmt.Errorf("the model takes this step, but the code refused %T: %+v", fact, result.Refusal)
	}
	return nil
}

// refused states a forward the listener refused (notify.ErrNotDelivered, ErrRefusedByHolder or
// ErrPublishDenied): a role message or a merge-forward row keeps its retry and the engine changes
// nothing, while the executor finishes an architect notice the holder or the grant refuses
// (noticeAnswered), which the model's refuseWith removes from its outbox.
func (r *stallReplay) refused(cur mState, m mRow, answer string, did *[]string) error {
	*did = append(*did, fmt.Sprintf("listener refuses %s (%s)", m, answer))
	if slices.Contains(cur.outbox, m) {
		return nil
	}
	rows, _, err := r.queued(context.Background(), r.pool)
	if err != nil {
		return err
	}
	var match []eRow
	for _, row := range rows {
		if row.mRow == m {
			match = append(match, row)
		}
	}
	if len(match) == 0 {
		return fmt.Errorf("the model's listener refuses %s, which the engine has not queued", m)
	}
	return r.inFact(func(ctx context.Context, tx pgx.Tx) error { return deleteRows(ctx, tx, match) })
}

// inFact runs write as a fact's transaction runs: under the fact lock, with the commit scope the
// engine's deferred logging needs.
func (r *stallReplay) inFact(write func(ctx context.Context, tx pgx.Tx) error) error {
	bootBefore(r.t, r.pool, r.engine)
	err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		ctx = r.engine.OpenFact(ctx)
		if err := write(ctx, tx); err != nil {
			return err
		}
		return r.engine.SettleFact(ctx, tx)
	})
	if err == nil {
		factLeft(r.t, r.pool)
	}
	return err
}

// stallConflictNoticeSource keeps a merge-forward's captured conflict separate from ordinary
// checks-red notices. The outbox's reason is the only persisted source of this row's head.
func stallConflictNoticeSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason, kind string
		phase              phase.Phase
		head               int
	}{
		{"accepting before a later planner", "the head " + stallSHA(0) + " conflicts with main (base-requires-current): the implementer is asked to merge main forward, and the issue stays in accepting", "merge-conflict-notice", phase.Accepting, 0},
		{"held review keeps its captured head", "the head " + stallSHA(1) + " conflicts with main (required-check-not-green): the implementer is asked to merge main forward, and the issue stays held from reviewing", "merge-conflict-notice", phase.Reviewing, 1},
		{"merger conflict reason", "the head " + stallSHA(2) + " conflicts with main (merge-next): the merger is asked to merge main forward, and the issue stays in merging", "merge-conflict-notice", phase.Merging, 2},
		{"ordinary failing check names a head", "the required check failed at " + stallSHA(0), "checks-red", phase.Accepting, 0},
		{"ordinary check mentions conflicts", "a check named conflicts with main failed at " + stallSHA(1), "checks-red", phase.Reviewing, 1},
		{"a conflict phrase alone is not the merge-forward source", "the head " + stallSHA(0) + " conflicts with main", "checks-red", phase.Accepting, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			standsIn(t, pool, tc.phase, PhaseStatus(tc.phase))
			payload := record.Notice{Kind: "checks-red", Role: claim.RoleArchitect, Phase: tc.phase, Reason: tc.reason}
			row, err := record.NewOutboxRow(stallKey, payload, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().Enqueue(t.Context(), tx, row) })
			replay := stallReplay{t: t, pool: pool}
			rows, _, err := replay.queued(t.Context(), pool)
			if err != nil {
				t.Fatal(err)
			}
			want := mRow{kind: tc.kind, role: "architect", head: tc.head, phase: string(tc.phase)}
			if len(rows) != 1 || rows[0].mRow != want {
				t.Fatalf("persisted checks-red reason %q mapped to %+v, want %s", tc.reason, rows, want)
			}
		})
	}
}

// stallMergeConflictHead recognizes only Engine.mergeForward's architect notice. A generic
// checks-red reason that merely names a head or says "conflicts" supplies no conflict evidence.
func stallMergeConflictHead(p record.Notice) (int, bool) {
	if p.Kind != "checks-red" || p.Role != claim.RoleArchitect {
		return -2, false
	}
	rest, ok := strings.CutPrefix(p.Reason, "the head ")
	if !ok {
		return -2, false
	}
	sha, rest, ok := strings.Cut(rest, " conflicts with main (")
	if !ok {
		return -2, false
	}
	head := stallHeadOf(sha)
	if head < 0 {
		return -2, false
	}
	why, rest, ok := strings.Cut(rest, "): the ")
	if !ok {
		return -2, false
	}
	switch record.ConflictWhy(why) {
	case record.ConflictMergeNext, record.ConflictRulesUnread, record.ConflictRequiresCurrent, record.ConflictCheckNotGreen:
	default:
		return -2, false
	}
	asker := claim.RoleImplementer
	if p.Phase == phase.Merging {
		asker = claim.RoleMerger
	}
	rest, ok = strings.CutPrefix(rest, string(asker)+" is asked to merge main forward, and the issue stays ")
	if !ok || (rest != "in "+string(p.Phase) && rest != "held from "+string(p.Phase)) {
		return -2, false
	}
	return head, true
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// queued is every row of the issue the model names, merged by kind, role, head and phase, and the
// head and first read time of each queued second read of a conflict.
func (r *stallReplay) queued(ctx context.Context, q querier) ([]eRow, []string, error) {
	rows, err := q.Query(ctx, `select id, kind, payload from outbox where issue = $1 and kind = any($2) order by id`, stallKey,
		[]string{string(record.OutboxKindRoleMessage), string(record.OutboxKindMergeForward), string(record.OutboxKindNotice), string(record.OutboxKindConflictConfirm)})
	if err != nil {
		return nil, nil, err
	}
	type raw struct {
		id      int64
		kind    string
		payload []byte
	}
	var all []raw
	for rows.Next() {
		var x raw
		if err := rows.Scan(&x.id, &x.kind, &x.payload); err != nil {
			rows.Close()
			return nil, nil, err
		}
		all = append(all, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	merged := map[mRow]*eRow{}
	var confirms []string
	for _, x := range all {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: x.id, Kind: record.OutboxKind(x.kind), Issue: stallKey, Payload: x.payload})
		if err != nil {
			return nil, nil, fmt.Errorf("decode outbox row %d: %w", x.id, err)
		}
		var row eRow
		switch p := payload.(type) {
		case record.RoleMessage:
			if p.Conflict == nil {
				if strings.Contains(p.Body, "conflicts with") {
					return nil, nil, fmt.Errorf("outbox row %d is a conflict notice that names no conflict delivery: %+v", x.id, p)
				}
				continue
			}
			_, agent, ok := claim.Token(p.Role).Cut()
			role := claim.Role(agent)
			if !ok || p.Role != treeRoleToken(r.t, stallKey, role) {
				return nil, nil, fmt.Errorf("conflict notice %d is addressed to %q, no role of %s", x.id, p.Role, stallKey)
			}
			notice := *p.Conflict
			want := record.ConflictNotice(&record.PullRequest{Repo: notice.Repo, Number: notice.Number, HeadSHA: notice.Head, Base: "main"})
			if p.Body != want {
				return nil, nil, fmt.Errorf("conflict notice %d says %q, want %q", x.id, p.Body, want)
			}
			row = eRow{mRow: mRow{kind: "notice", role: string(role), head: stallHeadOf(notice.Head), phase: string(notice.Phase)}, notice: &notice, token: p.Role}
		case record.MergeForwardMessage:
			message := p
			row = eRow{mRow: mRow{kind: string(p.Step), role: string(p.Role), head: stallHeadOf(p.Head), phase: string(p.Phase)}, message: &message}
		case record.Notice:
			if p.Kind != "checks-red" && p.Kind != "review-stuck" {
				continue
			}
			head := -2
			for h, sha := range stallHeads {
				if strings.Contains(p.Reason, sha) {
					head = h
				}
			}
			kind := string(p.Kind)
			if captured, ok := stallMergeConflictHead(p); ok {
				kind, head = "merge-conflict-notice", captured
			}
			row = eRow{mRow: mRow{kind: kind, role: string(claim.RoleArchitect), head: head, phase: string(p.Phase)}}
		case record.ConflictConfirm:
			confirms = append(confirms, fmt.Sprintf("%d@%s", stallHeadOf(p.Head), p.FirstReadAt.UTC().Format(time.RFC3339Nano)))
			continue
		default:
			continue
		}
		if have := merged[row.mRow]; have != nil {
			if row.kind == "notice" {
				return nil, nil, fmt.Errorf("the model has one pending %s, but the engine queued duplicate rows %v and %d", row.mRow, have.ids, x.id)
			}
			have.ids = append(have.ids, x.id)
			continue
		}
		row.ids = []int64{x.id}
		merged[row.mRow] = &row
	}
	out := make([]eRow, 0, len(merged))
	for _, row := range merged {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, confirms, nil
}

// stallSnapshot is the engine's phase, pull request conflict and persisted notice state, and rows.
type stallSnapshot struct {
	Phase       string
	Held        bool
	Reviewed    int
	Deferred    int
	Recorded    bool
	State       string
	Head        int
	FirstHead   int
	FirstAt     time.Time
	Conflicting int
	Ask         string
	Notice      mNotice
	Rows        []mRow
	Confirms    []string
}

func (r *stallReplay) snapshot(ctx context.Context, tx pgx.Tx) (stallSnapshot, error) {
	var s stallSnapshot
	issue, err := r.engine.store.Issue(ctx, tx, stallKey)
	if err != nil || issue == nil {
		return s, fmt.Errorf("read the issue: %v", err)
	}
	s.Phase = string(record.StandsAt(*issue))
	if s.Phase == string(phase.Verifying) {
		// The model leaves verifying out (README, the phase census): the merge enters it, and
		// the merged pull request ends the model's protocol as done does.
		s.Phase = string(phase.Done)
	}
	s.Held = issue.Hold != nil
	reviewer, err := r.engine.phaseRow(ctx, tx, *issue, claim.RoleReviewer)
	if err != nil {
		return s, err
	}
	s.Reviewed = stallHeadOf(reviewer.HandoffCommit)
	s.Deferred = -1
	if reviewer.Decision != nil && reviewer.Decision.DeferredStuck != nil {
		s.Deferred = stallHeadOf(reviewer.Decision.DeferredStuck.Head)
	}
	pr, err := r.engine.store.PullRequestRow(ctx, tx, stallKey)
	if err != nil {
		return s, err
	}
	s.Head, s.FirstHead, s.Conflicting = -1, -1, -1
	s.Notice = mNotice{head: -1}
	if pr != nil {
		s.Recorded, s.State, s.Head, s.Conflicting = true, string(pr.State), stallHeadOf(pr.HeadSHA), stallHeadOf(pr.ConflictingHead)
		if pr.ConflictRead != nil {
			s.FirstHead, s.FirstAt = stallHeadOf(pr.ConflictRead.Head), pr.ConflictRead.At.UTC()
		}
		if a := pr.MergeForward; a != nil {
			s.Ask = fmt.Sprintf("head %d asked of the %s in %s for %s, landed %t, withdrawn %t, sent launch %d", stallHeadOf(a.Head), a.Asked(), a.Phase, a.Why, a.Landed != "", a.Withdrawn, a.SentLaunch)
		}
		if n := pr.ConflictNotice; n != nil {
			_, agent, ok := n.Owner.Cut()
			role := claim.Role(agent)
			if !ok || n.Generation != 1 || string(n.Owner) != treeRoleToken(r.t, stallKey, role) {
				return s, fmt.Errorf("notice state names no generation-1 role of %s: %+v", stallKey, n)
			}
			s.Notice = mNotice{head: stallHeadOf(n.Head), role: string(role), phase: string(n.Phase), delivered: n.Delivered, sentLaunch: int(n.SentLaunch)}
		}
	}
	rows, confirms, err := r.queued(ctx, tx)
	if err != nil {
		return s, err
	}
	for _, row := range rows {
		s.Rows = append(s.Rows, row.mRow)
	}
	s.Confirms = confirms
	return s, nil
}

func (r *stallReplay) read() (stallSnapshot, error) {
	var s stallSnapshot
	err := store.TransactWith(context.Background(), r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		s, err = r.snapshot(ctx, tx)
		return err
	})
	return s, err
}

// compare holds the engine to the model's state after the step.
func (r *stallReplay) compare(s modelreplay.State, pre, cur mState, did []string) error {
	got, err := r.read()
	if err != nil {
		return err
	}
	x := cur.rec
	var bad []string
	check := func(what string, model, code any) {
		if !reflect.DeepEqual(model, code) {
			bad = append(bad, fmt.Sprintf("%s: model %v, code %v", what, model, code))
		}
	}
	check("phase", x.phase, got.Phase)
	check("held", x.held, got.Held)
	check("technical review result (reviewer HandoffCommit)", x.reviewed, got.Reviewed)
	check("deferred undecided-review head (DeferredStuck)", x.deferred, got.Deferred)
	check("pull request recorded", x.head >= 0, got.Recorded)
	if x.head >= 0 && got.Recorded {
		check("pull request state", x.prState, got.State)
		check("head", x.head, got.Head)
	}
	check("first conflicting read (ConflictRead) of head", x.firstHead, got.FirstHead)
	if x.firstHead >= 0 && got.FirstHead == x.firstHead {
		check("first conflicting read's time", r.firstAt.UTC(), got.FirstAt)
	}
	check("confirmed conflict (ConflictingHead)", x.conflicting, got.Conflicting)
	ask := ""
	if x.ask.head >= 0 {
		ask = fmt.Sprintf("head %d asked of the %s in %s for %s, landed %t, withdrawn %t, sent launch %d", x.ask.head, x.ask.role, x.ask.phase, x.ask.why, x.ask.landed, x.ask.withdraw, x.ask.sentLaunch)
	}
	check("merge forward (MergeForward)", ask, got.Ask)
	check("persisted conflict notice (ConflictNotice)", x.notice, got.Notice)
	var pending []mAssign
	for _, row := range got.Rows {
		if row.kind == "notice" {
			pending = append(pending, mAssign{head: row.head, role: row.role, phase: row.phase})
		}
	}
	sortAssignments(pending)
	check("notices waiting (QueuedConflictNotice)", orEmpty(x.pending), orEmpty(pending))
	check("queued rows", orEmpty(cur.outbox), orEmpty(got.Rows))
	var confirms []string
	if x.firstHead >= 0 && x.firstRow {
		confirms = []string{fmt.Sprintf("%d@%s", x.firstHead, r.firstAt.UTC().Format(time.RFC3339Nano))}
	}
	// A second read queued for an earlier first read, which the model no longer holds, ends with no
	// read when it runs (conflictReadLeft); only the current first read's row is compared.
	var current []string
	for _, c := range got.Confirms {
		if x.firstHead >= 0 && strings.HasPrefix(c, fmt.Sprintf("%d@", x.firstHead)) && c == fmt.Sprintf("%d@%s", x.firstHead, r.firstAt.UTC().Format(time.RFC3339Nano)) {
			current = append(current, c)
		}
	}
	check("second read of the first read queued (ConflictConfirm)", orEmpty(confirms), orEmpty(current))
	if s.Action != "init" {
		bad = append(bad, r.compareReads(s, pre, cur)...)
	}
	if len(bad) > 0 {
		if err := r.inFact(func(ctx context.Context, tx pgx.Tx) error {
			pr, err := r.engine.store.PullRequestRow(ctx, tx, stallKey)
			if err != nil {
				return err
			}
			issue, err := r.engine.store.Issue(ctx, tx, stallKey)
			if err != nil {
				return err
			}
			row, err := r.engine.phaseRow(ctx, tx, *issue, claim.RoleReviewer)
			if err != nil {
				return err
			}
			bad = append(bad, fmt.Sprintf("code pull request %+v; reviewer %+v", pr, row))
			return nil
		}); err != nil {
			bad = append(bad, "read disagreement evidence: "+err.Error())
		}
		return fmt.Errorf("the code disagrees with the model:\n  %s\n  model record before %+v\n  model record after  %+v",
			strings.Join(bad, "\n  "), pre.rec, x)
	}
	for _, row := range cur.outbox {
		if !slices.Contains(pre.outbox, row) {
			switch row.kind {
			case "notice":
				r.cover.Notices++
				if s.Action == "launch" {
					r.cover.Replayed++
				}
			case "ask":
				r.cover.Asks++
			case "hold":
				r.cover.Holds++
			case "withdrawn":
				r.cover.Withdrawn++
			case "landed":
				r.cover.Landed++
				if row.role == "merger" {
					r.cover.MergerLandings++
				}
			case "merge-conflict-notice":
				r.cover.ChecksRed++
			}
		}
	}
	return nil
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// compareReads holds the reads the engine asked for in the step to the ladder reads the model
// came to owe. A ladder already owed before the step hides a second ask of one, so a step that
// adds a ladder must ask for one, a step that leaves a ladder owed may ask again, and a step whose
// model owes no new ladder asks for none. The read after a handoff is the daemon's own
// (readHandedOff, owed as HANDOFF), and the code can ask a ladder beside it: the reviewer's
// completion at a conflicting head that no ask covers (mergeStateOwed).
func (r *stallReplay) compareReads(s modelreplay.State, pre, cur mState) []string {
	kind := ""
	switch s.Action {
	case "applyHeadEvent", "applyAnyHeadEvent", "reopen":
		kind = "ladder"
	case "applyBaseEvent", "applyAnyBaseEvent":
		kind = "base"
	case "read", "confirmRow":
		if cur.rec.head != pre.rec.head {
			kind = "ladder"
		}
	case "advance", "moveBack", "review":
		if cur.owes("handoff") && (len(r.reads) == 0 || reflect.DeepEqual(r.reads, []string{fmt.Sprintf("ladder %s#%d", stallRepo, stallPR)})) {
			return nil
		}
	}
	allowed := [][]string{nil}
	owed := cur.owes("ladder") || cur.owes("once")
	wasOwed := pre.owes("ladder") || pre.owes("once")
	read := fmt.Sprintf("%s %s#%d", kind, stallRepo, stallPR)
	if kind == "base" {
		read += fmt.Sprintf(" once=%t", cur.rec.phase == "merging")
	}
	switch {
	case kind != "" && owed && !wasOwed:
		allowed = [][]string{{read}}
	case kind != "" && owed:
		allowed = append(allowed, []string{read})
	}
	for _, want := range allowed {
		if slices.Equal(want, r.reads) {
			return nil
		}
	}
	return []string{fmt.Sprintf("reads asked: model owed %v before and %v after, code asked for %v", pre.owed, cur.owed, orEmpty(r.reads))}
}

// errProbe rolls a probe's transaction back.
var errProbe = errors.New("the probe's transaction rolls back")

// probes rolls back the selected disabled inputs named below, not every possible daemon input.
// The model-derived stallProbeCatalogue checks the action scope. The modeled record, notice,
// phase and outbox snapshot must remain unchanged (with the stated late-review projection).
// A valid implementer completion before its PR is recorded can store handoff metadata but
// cannot advance the phase. The model's snapshot does not include that implementer metadata.
func (r *stallReplay) probes(cur mState) error {
	x := cur.rec
	before, err := r.read()
	if err != nil {
		return err
	}
	if err := r.deliveryGuards(cur); err != nil {
		return err
	}
	type probe struct {
		name       string
		fact       intake.Fact
		notices    bool
		lateReview bool
		run        func(context.Context, pgx.Tx) error
	}
	var list []probe
	conflicting := func(head int, readAt time.Time) intake.PullRequestMergeability {
		return intake.PullRequestMergeability{Repo: stallRepo, Number: stallPR, Base: "main", HeadSHA: stallSHA(head),
			Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: readAt,
			Rules: &record.BaseRules{Required: []string{"ci"}}}
	}
	// Worker completion is gated by the run generation before any phase/PR decision.
	// Check every modeled worker, including the assigned owner, rather than only unrelated roles.
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleArchitect} {
		list = append(list, probe{name: "handoff refuses stale generation for " + string(role), fact: intake.HandoffComplete{
			Generation: 2, Issue: stallKey, Role: role, Claim: claim.Token(string(role) + "-claim"), Commit: stallSHA(x.head),
			Verdict: "pass", HandoffRecord: "probe-handoff", HandoffVersion: 1}})
	}
	if x.deferred < 0 {
		list = append(list, probe{name: "expireReviews refuses an absent deferred review", run: func(ctx context.Context, tx pgx.Tx) error {
			return r.engine.expireDeferredReviews(r.engine.OpenFact(ctx), tx)
		}})
	}
	list = append(list, probe{name: "acceptance requires sign-off rather than architect handoff", fact: intake.HandoffComplete{
		Generation: 1, Issue: stallKey, Role: claim.RoleArchitect, Claim: claim.Token(treeRoleToken(r.t, stallKey, claim.RoleArchitect))}})
	if x.head < 0 {
		list = append(list, probe{name: "applyRead refuses an unrecorded pull request", fact: conflicting(0, r.clock.Add(time.Millisecond))})
		list = append(list, probe{name: "merge ignores an unrecorded pull request", fact: intake.PullRequestMerged{Repo: stallRepo,
			Number: stallPR, HeadSHA: stallSHA(cur.gh.head), MergeSHA: "4444444444444444444444444444444444444444"}})
		if x.phase == "implementing" && !x.held {
			list = append(list, probe{name: "advance implementing preserves phase until the pull request is recorded",
				fact: r.handoff(claim.RoleImplementer, "implement-claim", cur.gh.head, "", true)})
		}
	}
	if x.head >= 0 && x.ask.head >= 0 && x.ask.head != x.head && x.ask.landed && !x.held &&
		slices.Contains([]string{"planning", "testing", "reviewing", "retro"}, x.phase) {
		role := ownerOfModel(x.phase)
		list = append(list, probe{name: "advance refuses the head a merge-forward replaced", fact: intake.HandoffComplete{
			Generation: 1, Issue: stallKey, Role: claim.Role(role), Claim: claim.Token(role + "-claim"), Verdict: "pass", Commit: stallSHA(x.ask.head),
			HandoffRecord: "probe-replaced-head", HandoffVersion: 1}})
	}
	if x.phase != "reviewing" {
		list = append(list, probe{name: "technical review preserves phase and notices outside reviewing", lateReview: true, fact: intake.HandoffComplete{
			Generation: 1, Issue: stallKey, Role: claim.RoleReviewer, Claim: "reviewer-claim", Commit: stallSHA(x.head),
			HandoffRecord: "probe-technical-review", HandoffVersion: 1}})
	}
	if x.firstHead < 0 {
		list = append(list, probe{name: "confirmRow give-up refuses an absent first read", fact: intake.ConflictConfirmDone{Issue: stallKey,
			Number: stallPR, Head: stallSHA(x.head), FirstReadAt: r.clock}})
	}
	if x.baseMoved >= 0 {
		list = append(list, probe{name: "applyBaseEvent refuses the already recorded base push", fact: intake.BasePush{Repo: stallRepo,
			Branch: "main", After: fmt.Sprintf("base-%d", x.baseMoved)}})
	}
	if x.phase != "accepting" {
		list = append(list, probe{name: "advance sign-off refuses outside accepting", run: func(ctx context.Context, tx pgx.Tx) error {
			_, err := r.engine.signOff(ctx, tx, intake.SignOff{Issue: stallKey})
			return err
		}})
	}
	list = append(list, probe{name: "moveBack refuses an empty target", run: func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.engine.backward(ctx, tx, intake.BackwardMove{Issue: stallKey, Requester: claim.Role(ownerOfModel(x.phase)), Reason: "probe"})
		return err
	}})
	if x.held {
		list = append(list, probe{name: "advance worker completion refuses a held issue", fact: intake.HandoffComplete{Generation: 1,
			Issue: stallKey, Role: claim.Role(ownerOfModel(x.phase)), Claim: claim.Token(ownerOfModel(x.phase) + "-claim"),
			Commit: stallSHA(x.head), Verdict: "pass", HandoffRecord: "held-probe", HandoffVersion: 1}})
	}
	if x.phase == "reviewing" && x.head >= 0 && x.conflicting != x.head && x.mergeableAt != x.head {
		list = append(list, probe{name: "advance approval waits for a decided merge state", fact: intake.PullRequestReview{Repo: stallRepo,
			Number: stallPR, ID: int64(r.events + 1000000), State: "approved", CommitID: stallSHA(x.head), HeadSHA: stallSHA(x.head),
			Author: testReviewApp, Body: reviewBody("ship it", stallSHA(x.head)), SubmittedAt: r.clock}})
	}
	if x.head >= 0 {
		stale := conflicting(x.head, r.clock.Add(time.Millisecond))
		stale.HeadSHA = headEarlier
		list = append(list, probe{name: "a CONFLICTING read of a head the record does not stand at", fact: stale})
		if x.prState != "merged" {
			list = append(list, probe{name: "the head's synchronize delivered again", fact: intake.PullRequestSynchronized{Repo: stallRepo,
				Number: stallPR, Branch: "legion/" + stallKey, HeadSHA: stallSHA(x.head), UpdatedAt: r.pushedAt[x.head]}})
		}
		if recordedAt := r.pushedAt[x.head]; !recordedAt.IsZero() {
			list = append(list, probe{name: "applyHeadEvent refuses an older lifecycle observation", fact: intake.PullRequestSynchronized{
				Repo: stallRepo, Number: stallPR, Branch: "legion/" + stallKey, Before: stallSHA(x.head), HeadSHA: headEarlier, UpdatedAt: recordedAt.Add(-time.Second)}})
		}
		if !r.stateReadAt.IsZero() && before.Head == x.head {
			list = append(list, probe{name: "a CONFLICTING read made before the read the record holds", fact: conflicting(x.head, r.stateReadAt.Add(-time.Millisecond))})
		}
		if x.prState != "open" {
			list = append(list, probe{name: "a CONFLICTING read of a pull request that is not open", fact: conflicting(x.head, r.clock.Add(time.Millisecond))})
		}
		if x.prState == "open" && x.firstHead == x.head && x.firstAge < stallConfirmTicks && x.conflicting != x.head {
			list = append(list, probe{name: "a second CONFLICTING read sooner than a minute after the first", fact: conflicting(x.head, r.clock.Add(time.Millisecond))})
		}
	}
	if x.firstHead >= 0 {
		list = append(list, probe{name: "a give-up of a first read the record does not hold", fact: intake.ConflictConfirmDone{Issue: stallKey,
			Number: stallPR, Head: stallSHA(x.firstHead), FirstReadAt: r.firstAt.Add(-time.Second)}})
	}
	if x.phase != "done" {
		owner := ownerOfModel(x.phase)
		roles := []string{owner}
		notice := x.noticeOf()
		if notice.head >= 0 && notice.role != owner {
			roles = append(roles, notice.role)
		}
		for _, role := range roles {
			assigned := x.matches(mAssign{head: x.head, role: role, phase: x.phase})
			pending := slices.Contains(x.pending, mAssign{head: x.head, role: role, phase: x.phase})
			if assigned {
				if pending || notice.sentLaunch >= int(r.launch[role]) {
					list = append(list, probe{name: "readyAgain refuses a launch covered by pending row or SentLaunch for " + role,
						fact: intake.ClaimReady{Issue: stallKey, Role: claim.Role(role), Launch: r.launch[role]}, notices: true})
				}
				list = append(list, probe{name: "readyAgain refuses launch zero for " + role,
					fact: intake.ClaimReady{Issue: stallKey, Role: claim.Role(role)}, notices: true})
				continue
			}
			list = append(list, probe{name: "a launch of the " + role + ", which no notice assigned to it applies to",
				fact: intake.ClaimReady{Issue: stallKey, Role: claim.Role(role), Launch: r.launch[role] + 1}, notices: true})
		}
	}
	for _, p := range list {
		r.events++
		var after stallSnapshot
		err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if p.run != nil {
				if err := p.run(ctx, tx); err != nil {
					return err
				}
			} else if _, err := intake.ApplyFact(ctx, r.pool, "probe", fmt.Sprintf("%s-probe-%d", r.trace, r.events), p.fact, r.engine, admissionStub{}); err != nil {
				return err
			}
			var err error
			after, err = r.snapshot(ctx, tx)
			if err != nil {
				return err
			}
			return errProbe
		})
		if !errors.Is(err, errProbe) {
			return fmt.Errorf("probe %q: %v", p.name, err)
		}
		r.cover.Probes++
		if r.cover.Guards == nil {
			r.cover.Guards = map[string]int{}
		}
		r.cover.Guards[p.name]++
		want, got := before, after
		if p.notices {
			want, got = stallSnapshot{Rows: stallNoticeRows(before.Rows), Notice: before.Notice},
				stallSnapshot{Rows: stallNoticeRows(after.Rows), Notice: after.Notice}
		}
		if p.lateReview {
			// lateCompletion may record HandoffCommit after the phase moved. It is not another
			// review decision: only its phase and modeled notice effects must be absent.
			want, got = stallSnapshot{Phase: before.Phase, Held: before.Held, Notice: before.Notice, Rows: before.Rows},
				stallSnapshot{Phase: after.Phase, Held: after.Held, Notice: after.Notice, Rows: after.Rows}
		}
		if !reflect.DeepEqual(want, got) {
			return fmt.Errorf("the model refuses %s, but the code acted on it: before %+v, after %+v", p.name, want, got)
		}
	}
	return nil
}

func stallNoticeRows(rows []mRow) []mRow {
	var out []mRow
	for _, row := range rows {
		if row.kind == "notice" {
			out = append(out, row)
		}
	}
	return out
}

// deliveryGuards checks the engine's full row eligibility predicates in every state, including
// states in which no delivery was sampled. Wrong identity fields are distinct boundary cases.
// Live-session and project-pause gates belong to the outbox and are tested in the daemon replay.
func (r *stallReplay) deliveryGuards(cur mState) error {
	x := cur.rec
	return store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, role := range []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"} {
			m := mAssign{head: x.head, role: role, phase: x.phase}
			want := x.noticeOwed() && x.matches(m)
			n := record.ConflictDelivery{Generation: 1, Phase: phase.Phase(m.phase), Repo: stallRepo, Number: stallPR, Head: stallSHA(m.head)}
			token := claim.Token(treeRoleToken(r.t, stallKey, claim.Role(role)))
			issue, _, err := ConflictNoticeAt(ctx, r.engine.store, tx, stallKey, n, token)
			if err != nil {
				return err
			}
			if got := issue != nil; got != want {
				return fmt.Errorf("deliver guard for %+v: model applies %t, ConflictNoticeAt %t", m, want, got)
			}
			if r.cover.Guards == nil {
				r.cover.Guards = map[string]int{}
			}
			r.cover.Guards[fmt.Sprintf("deliver notice applies=%t", want)]++
			// Vary one conjunct only while every other conjunct admits the row: an already
			// stale row cannot prove that any identity-field fence works.
			if !want {
				continue
			}
			for _, field := range []string{"generation", "repository", "number", "head", "phase"} {
				wrong := n
				switch field {
				case "generation":
					wrong.Generation++
				case "repository":
					wrong.Repo = "other/repository"
				case "number":
					wrong.Number++
				case "head":
					wrong.Head = headEarlier
				case "phase":
					wrong.Phase = phase.Done
				}
				issue, _, err := ConflictNoticeAt(ctx, r.engine.store, tx, stallKey, wrong, token)
				if err != nil {
					return err
				}
				if issue != nil {
					return fmt.Errorf("deliver guard accepted wrong %s: %+v", field, wrong)
				}
				r.cover.Guards["deliver notice refuses wrong "+field]++
			}
		}
		for _, kind := range []string{"ask", "hold", "landed", "withdrawn", "review"} {
			for _, role := range []string{"implementer", "tester", "reviewer", "merger"} {
				row := mRow{kind: kind, role: role, head: x.ask.head, phase: x.phase}
				want := x.phase == "done" || x.head < 0 || x.prState != "open" || (role == "merger" && x.phase != "merging")
				if kind == "withdrawn" {
					want = want || x.withdrawalStale(row, cur.line)
				} else {
					want = want || x.ask.head < 0 ||
						((kind == "ask" || kind == "hold") && (x.ask.landed || !x.ask.owedAt(x.phase))) ||
						(kind == "ask" && role != x.ask.role)
				}
				_, _, why, err := MergeForwardAt(ctx, r.engine.store, tx, r.engine.cfg.Deployment, stallKey,
					record.MergeForwardMessage{Role: claim.Role(role), Step: record.MergeForwardStep(kind),
						Head: stallSHA(row.head), Repo: stallRepo, PullRequest: stallPR})
				if err != nil {
					return err
				}
				if got := why != ""; got != want {
					return fmt.Errorf("deliver guard %s: model stale %t, MergeForwardAt stale %t (%s)", row, want, got, why)
				}
				r.cover.Guards[fmt.Sprintf("deliver %s stale=%t", kind, want)]++
			}
		}
		return nil
	})
}

// mStands is the model's mergeForwardStands of phase p on line.
func mStands(p string, line []string) bool {
	impl := slices.Index(line, "implementing")
	return impl >= 0 && (p == "implementing" || slices.Index(line, p) > impl)
}

// withdrawalStale is the model's withdrawalStale (withdrawalLeft) of the withdrawal m on line.
func (x mRecord) withdrawalStale(m mRow, line []string) bool {
	if x.ask.head < 0 {
		return !mStands(x.phase, line) || (x.phase == "implementing" && m.role == "implementer")
	}
	return x.ask.head != m.head || (x.ask.role == m.role && x.ask.owedAt(x.phase))
}

const stallConfirmTicks = 2

// This is a Go-layer guard calibration, not a Quint transition: model moves name the current
// head. It proves the complete handoff path rejects the head a merge-forward replaced, while
// the same body at the current head passes that fence. Ordinary pushes do not own this fence.
func stallHandoffMergeForwardGuards(t *testing.T) {
	for _, at := range []string{"planning", "testing", "reviewing", "retro"} {
		t.Run(at, func(t *testing.T) {
			r := &stallReplay{t: t, trace: "handoff-fence-" + at, cover: &stallCoverage{}}
			line := []string{"implementing", "testing", "reviewing", "accepting", "retro", "merging"}
			if at == "planning" {
				// A planner step after the implementer, where the task's pull request is open.
				line = []string{"implementing", "testing", "reviewing", "accepting", "planning", "retro", "merging"}
			}
			if err := r.seed(mState{rec: mRecord{phase: at}, line: line}); err != nil {
				t.Fatal(err)
			}
			commits := []string{headOne, ""}
			if at == "testing" {
				commits = append(commits, headTwo)
			}
			for _, commit := range commits {
				t.Run(fmt.Sprintf("commit_%q", commit), func(t *testing.T) {
					rollback := errors.New("guard probe rolls back")
					err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
						ctx = r.engine.OpenFact(ctx)
						pr := record.PullRequest{Issue: stallKey, Repo: stallRepo, Number: stallPR, Branch: "legion/" + stallKey,
							Base: "main", HeadSHA: headTwo, State: record.PullRequestOpen,
							MergeForward: &record.MergeForward{Base: "main", Head: headOne, Phase: phase.Phase(at), Role: claim.RoleImplementer,
								Why: record.ConflictWhy("conflict"), AskedAt: r.clock, Landed: headTwo}}
						if err := r.engine.store.PutPullRequest(ctx, tx, pr); err != nil {
							t.Fatal(err)
						}
						before, err := r.snapshot(ctx, tx)
						if err != nil {
							t.Fatal(err)
						}
						role := claim.Role(ownerOfModel(at))
						result, err := r.engine.handoff(ctx, tx, intake.HandoffComplete{Issue: stallKey, Generation: 1, Role: role,
							Claim: claim.Token(string(role) + "-claim"), Commit: commit, Verdict: "pass", HandoffRecord: "fence-control", HandoffVersion: 1})
						if err != nil {
							t.Fatal(err)
						}
						refused := result.Refusal != nil && result.Refusal.Code == "HANDOFF_HEAD_MERGED_FORWARD"
						if want := commit != headTwo; refused != want {
							t.Fatalf("%s commit %q: head-fence refusal %t, want %t; refusal %+v, result %+v", at, commit, refused, want, result.Refusal, result)
						}
						after, err := r.snapshot(ctx, tx)
						if err != nil {
							t.Fatal(err)
						}
						if refused && !reflect.DeepEqual(before, after) {
							t.Fatalf("%s: refused handoff changed record: before %+v, after %+v", at, before, after)
						}
						if at == "testing" && commit == headTwo && after.Phase != "reviewing" {
							t.Fatalf("current-head control did not advance testing: %+v, result %+v", after, result)
						}
						return rollback
					})
					if !errors.Is(err, rollback) {
						t.Fatal(err)
					}
				})
			}
		})
	}
}
