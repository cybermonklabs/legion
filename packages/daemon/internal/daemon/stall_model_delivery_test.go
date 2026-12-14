package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testmodels"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// smInstances are the instances of stall_notice_conformance.qnt both stall-notice tests of this package
// replay: the two families the engine's replay runs (workflow's stallInstances), every phase and
// base rule, and sessions that end and come back while a conflict stands, each under the engine
// replay's seed, whose traces reach landed messages, and under a seed of its own, so these tests
// also see behaviours the engine's replay does not. A landing queues no new reviewer ask.
var smInstances = []modelreplay.RunOptions{
	{Main: "tests/models/stall-notice/stall_notice_conformance.qnt", Module: "stall_notice_conformance", Seed: "0x6565", Traces: 60, Samples: 60, Steps: 100},
	{Main: "tests/models/stall-notice/stall_notice_conformance.qnt", Module: "stall_notice_conformance", Seed: "0x6567", Traces: 60, Samples: 60, Steps: 100},
	{Main: "tests/models/stall-notice/stall_notice_conformance.qnt", Module: "stall_notice_conformance_sessions", Seed: "0x6566", Traces: 30, Samples: 30, Steps: 80},
	{Main: "tests/models/stall-notice/stall_notice_conformance.qnt", Module: "stall_notice_conformance_sessions", Seed: "0x6568", Traces: 30, Samples: 30, Steps: 80},
}

// smHeads maps the model's head n to a commit: the pull request starts at head 0 and each push adds
// one, up to the instances' MAX_HEAD of 2. smLandedHead is the head a landed merge forward names
// where the model's record holds no later head, which no step of the instances reaches.
var smHeads = []string{
	"5a11000000000000000000000000000000000000",
	"5a11000000000000000000000000000000000001",
	"5a11000000000000000000000000000000000002",
}

const smLandedHead = "5a11000000000000000000000000000000000003"

func smSHA(h int) string {
	if h < 0 || h >= len(smHeads) {
		return ""
	}
	return smHeads[h]
}

func smHeadOf(sha string) int {
	if sha == "" {
		return -1
	}
	if i := slices.Index(smHeads, sha); i >= 0 {
		return i
	}
	return -2
}

// The model's state as both tests read it, decoded from one ITF state.

type smRules struct{ unread, strict, required bool }

type smAsk struct {
	head              int
	role, phase, why  string
	landed, withdrawn bool
	sentLaunch        int
}

type smAssign struct {
	head        int
	role, phase string
}

type smRecord struct {
	phase, prState, ci          string
	head, conflicting, reviewed int
	firstHead, firstAge         int
	firstRow                    bool
	ask                         smAsk
	notice                      smNotice
	pending                     []smAssign
	mergeableAt                 int
	held                        bool
	baseMoved                   int
	launches                    map[string]int
	// line is the model's env.line, which a withdrawal's mergeForwardStands reads.
	line []string
}

type smNotice struct {
	head        int
	role, phase string
	delivered   bool
	sentLaunch  int
}

type smRow struct {
	kind, role string
	head       int
	phase      string
}

func (m smRow) String() string {
	return fmt.Sprintf("%s to the %s of head %d in %s", m.kind, m.role, m.head, m.phase)
}

type smGitHub struct {
	state               string
	head                int
	conflicts, computed bool
	ci                  string
}

type smAnswer struct {
	head        int
	mergeable   string
	rulesUnread bool
	ci          string
	readAt      int
}

type smState struct {
	index    int
	action   string
	picks    modelreplay.Record
	gh       smGitHub
	rec      smRecord
	owed     []string
	inflight []smAnswer
	outbox   []smRow
	live     []string
	netHeads []int
	netBases []int
	line     []string
	rules    smRules
	paused   bool
	// told is the watch's heads told to a live session by a notice, ask or hold (watch.told).
	told []int
}

type smTrace struct {
	name   string
	states []smState
}

// smDecoder decodes ITF values, keeping the first error.
type smDecoder struct{ err error }

func (d *smDecoder) fail(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf(format, args...)
	}
}

func (d *smDecoder) field(v modelreplay.Value, name string) modelreplay.Value {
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

func (d *smDecoder) at(v modelreplay.Value, key string) modelreplay.Value {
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

func (d *smDecoder) int(v modelreplay.Value) int {
	n, ok := v.(*big.Int)
	if !ok || !n.IsInt64() {
		d.fail("expected an integer, got %v", v)
		return 0
	}
	return int(n.Int64())
}

func (d *smDecoder) str(v modelreplay.Value) string {
	s, ok := v.(string)
	if !ok {
		d.fail("expected a string, got %v", v)
	}
	return s
}

func (d *smDecoder) bool(v modelreplay.Value) bool {
	b, ok := v.(bool)
	if !ok {
		d.fail("expected a bool, got %v", v)
	}
	return b
}

func (d *smDecoder) elems(v modelreplay.Value) []modelreplay.Value {
	switch v := v.(type) {
	case modelreplay.List:
		return v
	case modelreplay.Set:
		return v
	}
	d.fail("expected a list or a set, got %T", v)
	return nil
}

func (d *smDecoder) ints(v modelreplay.Value) []int {
	out := []int{}
	for _, e := range d.elems(v) {
		out = append(out, d.int(e))
	}
	sort.Ints(out)
	return out
}

func (d *smDecoder) strs(v modelreplay.Value) []string {
	out := []string{}
	for _, e := range d.elems(v) {
		out = append(out, d.str(e))
	}
	sort.Strings(out)
	return out
}

func (d *smDecoder) assignment(v modelreplay.Value) smAssign {
	return smAssign{head: d.int(d.field(v, "head")), role: d.str(d.field(v, "role")), phase: d.str(d.field(v, "phase"))}
}

func (d *smDecoder) assignments(v modelreplay.Value) []smAssign {
	out := []smAssign{}
	for _, e := range d.elems(v) {
		out = append(out, d.assignment(e))
	}
	sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]) < fmt.Sprint(out[j]) })
	return out
}

func (d *smDecoder) row(v modelreplay.Value) smRow {
	return smRow{kind: d.str(d.field(v, "kind")), role: d.str(d.field(v, "role")), head: d.int(d.field(v, "head")), phase: d.str(d.field(v, "phase"))}
}

// pick is the value of a nondeterministic pick the state's action made.
func (d *smDecoder) pick(s smState, name string) modelreplay.Value {
	v, ok := s.picks[name].(modelreplay.Variant)
	if !ok || v.Tag != "Some" {
		d.fail("expected the action %s to pick %s, got %v", s.action, name, s.picks[name])
		return nil
	}
	return v.Value
}

// smDecode decodes the model's state of its one issue, A, whose variables are named with prefix
// (the instance's module, then the imported stall_notice).
func smDecode(s modelreplay.State, prefix string) (smState, error) {
	return smDecodeIssue(s, prefix, "A")
}

func smDecodeIssue(s modelreplay.State, prefix, issue string) (smState, error) {
	d := &smDecoder{}
	v := func(name string) modelreplay.Value {
		x, ok := s.Vars[prefix+name]
		if !ok {
			d.fail("the trace has no variable %s%s", prefix, name)
		}
		return x
	}
	m := smState{index: s.Index, action: s.Action, picks: s.NondetPicks}
	switch m.action {
	case "applyAnyHeadEvent":
		m.action = "applyHeadEvent"
	case "applyAnyBaseEvent":
		m.action = "applyBaseEvent"
	}
	g := d.at(v("gh"), issue)
	m.gh = smGitHub{state: d.str(d.field(g, "state")), head: d.int(d.field(g, "head")), conflicts: d.bool(d.field(g, "conflicts")),
		computed: d.bool(d.field(g, "computed")), ci: d.str(d.field(g, "ci"))}
	x := d.at(v("rec"), issue)
	first, ask, notice := d.field(x, "first"), d.field(x, "ask"), d.field(x, "notice")
	m.rec = smRecord{
		phase: d.str(d.field(x, "phase")), prState: d.str(d.field(x, "prState")), ci: d.str(d.field(x, "ci")),
		held: d.bool(d.field(x, "held")), baseMoved: d.int(d.field(x, "baseMoved")),
		head: d.int(d.field(x, "head")), conflicting: d.int(d.field(x, "conflicting")), reviewed: d.int(d.field(x, "reviewed")),
		firstHead: d.int(d.field(first, "head")), firstAge: d.int(d.field(first, "age")), firstRow: d.bool(d.field(first, "row")),
		launches: map[string]int{},
		ask: smAsk{head: d.int(d.field(ask, "head")), role: d.str(d.field(ask, "role")), phase: d.str(d.field(ask, "phase")),
			why: d.str(d.field(ask, "why")), landed: d.bool(d.field(ask, "landed")), withdrawn: d.bool(d.field(ask, "withdrawn")), sentLaunch: d.int(d.field(ask, "sentLaunch"))},
		notice: smNotice{head: d.int(d.field(notice, "head")), role: d.str(d.field(notice, "role")),
			phase: d.str(d.field(notice, "phase")), delivered: d.bool(d.field(notice, "delivered")), sentLaunch: d.int(d.field(notice, "sentLaunch"))},
		pending: d.assignments(d.field(x, "pending")), mergeableAt: d.int(d.field(x, "mergeableAt")),
	}
	for _, role := range []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"} {
		m.rec.launches[role] = d.int(d.at(d.field(x, "launches"), role))
	}
	mem := d.at(v("mem"), issue)
	m.owed = d.strs(d.field(mem, "owed"))
	for _, a := range d.elems(d.field(mem, "inflight")) {
		m.inflight = append(m.inflight, smAnswer{head: d.int(d.field(a, "head")), mergeable: d.str(d.field(a, "mergeable")),
			rulesUnread: d.bool(d.field(a, "rulesUnread")), ci: d.str(d.field(a, "ci")), readAt: d.int(d.field(a, "readAt"))})
	}
	for _, r := range d.elems(v("outbox")) {
		if d.str(d.field(r, "issue")) == issue {
			m.outbox = append(m.outbox, d.row(r))
		}
	}
	m.live = d.strs(d.at(v("live"), issue))
	net := v("net")
	for _, h := range d.elems(d.at(d.field(net, "heads"), issue)) {
		m.netHeads = append(m.netHeads, d.int(h))
	}
	for _, b := range d.elems(d.field(net, "bases")) {
		m.netBases = append(m.netBases, d.int(b))
	}
	for _, p := range d.elems(d.field(v("env"), "line")) {
		m.line = append(m.line, d.str(p))
	}
	m.rec.line = m.line
	r := d.field(v("env"), "rules")
	m.paused = d.bool(d.field(v("env"), "paused"))
	m.rules = smRules{unread: d.bool(d.field(r, "unread")), strict: d.bool(d.field(r, "strict")), required: d.bool(d.field(r, "required"))}
	m.told = d.ints(d.at(d.field(v("watch"), "told"), issue))
	return m, d.err
}

// smTraces generates and decodes the traces of smInstances with the pinned Quint. Missing Quint
// fails the test (modelreplay.Quint), and so does a trace that does not decode.
func smTraces(t *testing.T) []smTrace {
	t.Helper()
	quint := modelreplay.Quint(t)
	var out []smTrace
	for _, opts := range smInstances {
		// At ci, eight traces of the conformance instance: the first trace with a head event the
		// model owes no read for is the eighth under 0x6565, which the reads test requires.
		ci := 8
		if opts.Module == "stall_notice_conformance_sessions" {
			ci = 2
		}
		opts.Traces = testmodels.Samples(t, ci, opts.Traces)
		opts.Samples = opts.Traces
		start := time.Now()
		traces := quint.Run(t, opts)
		t.Logf("Quint generated %d traces of %s (seed %s, %d steps at most) in %s", len(traces), opts.Module, opts.Seed, opts.Steps,
			time.Since(start).Round(time.Millisecond))
		prefix := opts.Module + "::stall_notice::"
		for _, trace := range traces {
			decoded := smTrace{name: opts.Module + "@" + opts.Seed + "/" + trace.Name}
			for _, s := range trace.States {
				state, err := smDecode(s, prefix)
				if err != nil {
					t.Fatalf("%s state %d (%s): decode the model's state: %v", decoded.name, s.Index, s.Action, err)
				}
				decoded.states = append(decoded.states, state)
			}
			out = append(out, decoded)
		}
	}
	out = append(out, smScriptTraces(t)...)
	return out
}

// smScriptTraces makes rare row kinds deterministic, the merge forward's hold to the reviewer after
// a technical review among them. These are runs of the unchanged model, not manufactured Go states:
// Quint must accept every action before the adapter reads its trace.
func smScriptTraces(t *testing.T) []smTrace {
	t.Helper()
	type step struct{ call, action string }
	confirm := []step{
		{`applyHeadEvent("A")`, "applyHeadEvent"}, {`compute("A")`, "compute"},
		{`readWith("A", false)`, "read"}, {`applyRead("A", 0)`, "applyAny"},
		{`tick`, "tick"}, {`tick`, "tick"},
		{`confirmRowWith("A", false, false)`, "confirmRow"}, {`applyRead("A", 0)`, "applyAny"},
	}
	scripts := []struct {
		name, phase string
		strict      bool
		steps       []step
	}{
		{"mergeForwardLands", "merging", false, append(slices.Clone(confirm),
			step{`pushHeadWith("A", false, false)`, "pushHead"}, step{`applyHeadEvent("A")`, "applyHeadEvent"})},
		{"mergeForwardWithdraws", "implementing", true, append(slices.Clone(confirm), step{`advance("A")`, "advance"})},
		{"mergeForwardHoldsTheReviewer", "reviewing", true, append(slices.Clone(confirm),
			step{`runCIWith("A", CI_MISSING)`, "runCI"}, step{`review("A")`, "review"},
			step{`readWith("A", false)`, "read"}, step{`applyRead("A", 0)`, "applyAny"})},
		{"undeliveredNoticeChangesOwner", "testing", false, append(slices.Clone(confirm),
			step{`pauseProject`, "pauseProject"}, step{`resumeProject`, "resumeProject"}, step{`advance("A")`, "advance"})},
		{"mergeableReadDropsUndeliveredNotice", "testing", false, append(slices.Clone(confirm),
			step{`pushBaseWith(Map("A" -> false), false)`, "pushBase"}, step{`applyBaseEvent`, "applyBaseEvent"}, step{`compute("A")`, "compute"},
			step{`readWith("A", false)`, "read"}, step{`applyRead("A", 0)`, "applyAny"}, step{`restart`, "restart"})},
		{"secondReadStaysUnknown", "testing", false, append(slices.Clone(confirm[:4]),
			step{`pushBaseWith(Map("A" -> true), false)`, "pushBase"}, step{`applyBaseEvent`, "applyBaseEvent"},
			step{`tick`, "tick"}, step{`tick`, "tick"}, step{`confirmRowWith("A", false, false)`, "confirmRow"})},
	}
	model, err := filepath.Abs("../../../../tests/models/stall-notice/stall_notice")
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	from, err := filepath.Rel(scratch, model)
	if err != nil {
		t.Fatal(err)
	}
	var module strings.Builder
	fmt.Fprintf(&module, `module stall_notice_daemon_runs {
  import stall_notice(
    ISSUES = Set("A"),
    LINE = List("implementing", "testing", "reviewing", "accepting", "retro", "merging"),
    SCENARIOS = Set({ issues: Set("A"), line: List("implementing", "testing", "reviewing", "accepting", "retro", "merging"), held: Set(false), redeliver: false, maxInflight: 2,
      phases: Set("testing"), rules: Set({ unread: false, strict: false, required: true }), conflicts: Set(true),
      limits: { head: 2, base: 1, lost: 0, restarts: 0, ruleFails: 0, holds: 0, back: 1, close: 0, crash: 3, adv: 99 } }),
    MAX_HEAD = 2, MAX_INFLIGHT = 1, MAIN_RULES = false, ALL_ROWS = true,
  ).* from %q
`, from)
	for _, script := range scripts {
		fmt.Fprintf(&module, "  run %sTest = initWith(Map(\"A\" -> %q), Map(\"A\" -> true), { unread: false, strict: %t, required: true })", script.name, script.phase, script.strict)
		for _, s := range script.steps {
			fmt.Fprintf(&module, "\n    .then(%s)", s.call)
		}
		module.WriteByte('\n')
	}
	module.WriteString("}\n")
	file := filepath.Join(scratch, "stall_notice_daemon_runs.qnt")
	if err := os.WriteFile(file, []byte(module.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	binary, err := exec.LookPath("quint")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "test", file, "--main=stall_notice_daemon_runs", "--match=Test$", "--backend=rust",
		"--out-itf="+filepath.Join(scratch, "out_{test}_{seq}.itf.json"))
	cmd.Dir = scratch
	cmd.Env = append(cmd.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), "Fetching Rust evaluator") || strings.Contains(string(out), "Downloading Apalache") {
		t.Fatalf("Quint could not produce the hand-written witnesses: %v\n%s\n%s", err, out, module.String())
	}
	var traces []smTrace
	for _, script := range scripts {
		files, err := filepath.Glob(filepath.Join(scratch, "out_"+script.name+"Test_*.itf.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("Quint wrote %v for %s (%v), want one trace", files, script.name, err)
		}
		raw, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&wire); err != nil {
			t.Fatal(err)
		}
		states, _ := wire["states"].([]any)
		if len(states) != len(script.steps)+1 {
			t.Fatalf("%s: %d states, want %d", script.name, len(states), len(script.steps)+1)
		}
		for i, raw := range states {
			s := raw.(map[string]any)
			action := "init"
			if i > 0 {
				action = script.steps[i-1].action
			}
			// quint test exports the states but not MBT metadata. Supply only the known
			// calls' action names and picks; never change any state variable.
			s["mbt::actionTaken"] = action
			s["mbt::nondetPicks"] = map[string]any{
				"ruleFail": map[string]any{"tag": "Some", "value": false},
				"giveUp":   map[string]any{"tag": "Some", "value": false},
			}
		}
		patched, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		trace, err := modelreplay.ReadITF(bytes.NewReader(patched))
		if err != nil {
			t.Fatal(err)
		}
		decoded := smTrace{name: "hand-written/" + script.name}
		for _, s := range trace.States {
			prefix, found := "", 0
			for name := range s.Vars {
				if name == "rec" || strings.HasSuffix(name, "::rec") {
					prefix, found = strings.TrimSuffix(name, "rec"), found+1
				}
			}
			if found != 1 {
				t.Fatalf("%s state %d: found %d record variables, want one", script.name, s.Index, found)
			}
			state, err := smDecode(s, prefix)
			if err != nil {
				t.Fatalf("%s state %d: %v", script.name, s.Index, err)
			}
			decoded.states = append(decoded.states, state)
		}
		t.Logf("Quint accepted %s: %d states", decoded.name, len(decoded.states))
		traces = append(traces, decoded)
	}
	return traces
}

// The model's rules the delivery is judged by, each as stall_notice.qnt states it, line for line.

// inWorkflow is the model's inWorkflow.
func (x smRecord) inWorkflow() bool { return x.phase != "done" }

// roleFor is the model's roleFor.
func smRoleFor(p string) string {
	switch p {
	case "planning":
		return "planner"
	case "implementing", "retro":
		return "implementer"
	case "testing":
		return "tester"
	case "reviewing":
		return "reviewer"
	case "admitted", "accepting":
		return "architect"
	case "merging":
		return "merger"
	}
	return ""
}

// smOwnerOf is the model's ownerOf.
func smOwnerOf(p string) string {
	if r := smRoleFor(p); r != "" {
		return r
	}
	return "architect"
}

// openAsk is the model's openAsk.
func (x smRecord) openAsk() bool {
	return x.prState == "open" && x.ask.head >= 0 && x.ask.head == x.head && !x.ask.landed
}

// owedAt is the model's owedAt.
func (a smAsk) owedAt(at string) bool {
	switch {
	case a.withdrawn:
		return false
	case a.role == "merger":
		return at == "merging"
	case a.phase == "implementing":
		return at == "implementing"
	}
	return true
}

// owedAsk is the model's owedAsk.
func (x smRecord) owedAsk() bool { return x.openAsk() && x.ask.owedAt(x.phase) }

// conflictRound is the model's conflictRound.
func (x smRecord) conflictRound() bool { return x.conflicting >= 0 && x.conflicting == x.head }

// conflictNoticeOwed is the model's conflictNoticeOwed.
func (x smRecord) conflictNoticeOwed() bool {
	return x.prState == "open" && x.inWorkflow() && x.conflictRound() && !x.owedAsk()
}

// noticeOf and matches are the model's current-head assignment and row fence.
func (x smRecord) noticeOf() smNotice {
	if x.head >= 0 && x.notice.head == x.head {
		return x.notice
	}
	return smNotice{head: -1}
}

func (x smRecord) matches(a smAssign) bool {
	n := x.noticeOf()
	return n.head >= 0 && n.head == a.head && n.role == a.role && n.phase == a.phase
}

// noticeApplies is the model's noticeApplies.
func (x smRecord) noticeApplies(m smRow) bool {
	return x.conflictNoticeOwed() && x.phase == m.phase && x.head == m.head && x.matches(smAssign{head: m.head, role: m.role, phase: m.phase})
}

// rowStale is the model's rowStale.
func (x smRecord) rowStale(m smRow) bool {
	if !x.inWorkflow() || x.head < 0 || x.prState != "open" || (m.role == "merger" && x.phase != "merging") {
		return true
	}
	if m.kind == "withdrawn" {
		return x.withdrawalStale(m)
	}
	return x.ask.head < 0 || x.ask.head != m.head ||
		((m.kind == "ask" || m.kind == "hold") && x.ask.landed) ||
		(m.kind == "ask" && m.role != x.ask.role) ||
		((m.kind == "ask" || m.kind == "hold") && !x.ask.owedAt(x.phase))
}

// withdrawalStale is the model's withdrawalStale (workflow's withdrawalLeft).
func (x smRecord) withdrawalStale(m smRow) bool {
	if x.ask.head < 0 {
		impl := slices.Index(x.line, "implementing")
		stands := impl >= 0 && (x.phase == "implementing" || slices.Index(x.line, x.phase) > impl)
		return !stands || (x.phase == "implementing" && m.role == "implementer")
	}
	return x.ask.head != m.head || (x.ask.role == m.role && x.ask.owedAt(x.phase))
}

// conflictNoticeStillOwed is the model's conflictNoticeStillOwed (workflow.MergeConflictNoticeAt).
func (x smRecord) conflictNoticeStillOwed(m smRow) bool {
	return x.inWorkflow() && x.phase == m.phase && x.head == m.head && x.conflictRound() && x.owedAsk()
}

// stale is deliver's stale: a notice that no longer applies, a merge-forward checks-red notice whose
// conflict is no longer owed, or a merge-forward row no longer owed.
func (x smRecord) stale(m smRow, here bool) bool {
	if m.kind == "notice" {
		return !x.noticeApplies(m)
	}
	if m.kind == "merge-conflict-notice" {
		return !x.conflictNoticeStillOwed(m)
	}
	if m.kind == "checks-red" || m.kind == "review-stuck" {
		return !x.inWorkflow() && !here
	}
	return x.rowStale(m)
}

// The publisher's answers the outbox's delivery of each row runs against. The last four are the
// listener's answers to a forward to a live holder that the model's refuseWith states: a holder
// that sent no receipt in time (notify.ErrNotDelivered, receipt_timeout), a forward that never
// reached the server (ErrNotDelivered, delivery_failed), a holder that does not take the delivery
// mode (notify.ErrRefusedByHolder), and a forward the listener's own grant denies
// (notify.ErrPublishDenied).
const (
	smLive            = "live session"
	smNoHolder        = "no session"
	smReleased        = "released claim"
	smPaused          = "pause's hold"
	smActivePause     = "active pause with live holder"
	smNotDelivered    = "receipt timeout"
	smDeliveryFailed  = "delivery failure"
	smRefusedByHolder = "holder refusal"
	smPublishDenied   = "denied forward"
)

var smAnswers = []string{smLive, smNoHolder, smReleased, smPaused, smActivePause, smNotDelivered, smDeliveryFailed, smRefusedByHolder, smPublishDenied}

// smRefusal is whether answer is one of the listener's refusals of a forward to a live holder.
func smRefusal(answer string) bool {
	return answer == smNotDelivered || answer == smDeliveryFailed || answer == smRefusedByHolder || answer == smPublishDenied
}

// smHere is whether a session of the row's role is live under answer.
func smHere(answer string) bool {
	return answer == smLive || answer == smActivePause || smRefusal(answer)
}

// What one delivery attempt came to: published to the role's session, finished undelivered, left
// waiting, left to retry after a failed publish, or finished with a copy queued in its place.
const (
	smReached = "reached"
	smEnded   = "ended undelivered"
	smWaits   = "left waiting"
	smRetried = "retried after a failure"
	smReheld  = "re-held as a copy"
)

// smArchitectNotice is whether m is a row of record.Notice, which the notice executor publishes
// and answers by noticeAnswered, rather than a held role message or merge-forward message.
func smArchitectNotice(m smRow) bool {
	return m.kind == "merge-conflict-notice" || m.kind == "checks-red" || m.kind == "review-stuck"
}

// smExpected is the model's attempt(m) for the record x under answer: deliver, enabled when the
// row is stale or its role is live and the listener accepts, reaches a live role with a row that
// is not stale and removes the row whenever it is enabled; refuseWith, enabled for a row that is not
// stale to a live role while the listener refuses, keeps the row, but for an architect notice other
// than a merge forward's the holder refuses or the grant denies, which it removes; and a row
// neither enables stays. A kept architect notice other than a merge forward's that the holder did
// not confirm in time is the executor's copy of it (reholdNotice); a merge forward's is retried.
func smExpected(x smRecord, m smRow, answer string) string {
	here := smHere(answer)
	switch {
	case x.stale(m, here):
		return smEnded
	case !here:
		return smWaits
	case !smRefusal(answer):
		return smReached
	case !smArchitectNotice(m) || m.kind == "merge-conflict-notice":
		return smRetried
	case answer == smNotDelivered:
		return smReheld
	case answer == smDeliveryFailed:
		return smRetried
	}
	return smEnded
}

// smRefusingPublisher is the listener refusing every forward with refusal, and otherwise
// holderPublisher.
type smRefusingPublisher struct {
	*holderPublisher
	refusal error
}

func (p *smRefusingPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	if p.refusal != nil {
		return "", fmt.Errorf("publish notice to %s: listener refused the forward: %w", topic, p.refusal)
	}
	return p.holderPublisher.Publish(ctx, topic, message, payload, key)
}

func (p *smRefusingPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (bool, error) {
	if p.refusal != nil {
		return false, fmt.Errorf("publish notice to %s: listener refused the forward: %w", topic, p.refusal)
	}
	return p.holderPublisher.PublishKept(ctx, topic, message, payload, key)
}

// smRefusalOf is the listener's error for answer, to the session of role.
func smRefusalOf(answer, role string) error {
	switch answer {
	case smNotDelivered:
		return notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-" + role}
	case smDeliveryFailed:
		return notify.ErrNotDelivered{Reason: notify.ReasonDeliveryFailed}
	case smRefusedByHolder:
		return notify.ErrRefusedByHolder{Holder: "ses-" + role}
	case smPublishDenied:
		return notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish under this listener's own permissions"}
	}
	return nil
}

// smDeliveryCase is one row the model's outbox held, with the part of the record the delivery of
// its kind reads: phase, pull request state, head, conflict, merge forward and persisted notice.
type smDeliveryCase struct {
	rec    smRecord
	row    smRow
	where  string
	paused bool
}

func (c smDeliveryCase) key() string {
	x := c.rec
	// The fixture creates only this row's recipient; other roles' launches cannot affect it.
	return fmt.Sprintf("%s|%s|%d|%d|%+v|%+v|%+v|held=%t|launch=%d|paused=%t", x.phase, x.prState, x.head, x.conflicting, x.ask, x.notice, c.row, x.held, max(1, x.launches[c.row.role]), c.paused)
}

// smDeliveryCount counts the deliveries compared, by row kind, publisher's answer and outcome.
type smDeliveryCount map[string]map[string]map[string]int

func (c smDeliveryCount) add(kind, answer, outcome string) {
	if c[kind] == nil {
		c[kind] = map[string]map[string]int{}
	}
	if c[kind][answer] == nil {
		c[kind][answer] = map[string]int{}
	}
	c[kind][answer][outcome]++
}

func TestStallNoticeConflictFixtureKeepsCapturedHead(t *testing.T) {
	t.Parallel()
	m := smRow{kind: "merge-conflict-notice", role: "architect", head: 0, phase: "accepting"}
	payload := smPayload(t, smRecord{head: 2}, m).(record.Notice)
	want := "the head " + smSHA(0) + " conflicts with main ("
	if payload.Kind != "checks-red" || payload.Role != claim.RoleArchitect || payload.Phase != phase.Accepting || !strings.HasPrefix(payload.Reason, want) {
		t.Fatalf("captured-head fixture = %+v, want an accepting architect checks-red notice of model head 0 (%q), not current head 2", payload, want)
	}
}

// TestStallNoticeDeliveryAgreesWithTheModel holds the outbox's delivery of every row kind the
// stall-notice model queues to the model's deliver action (dispatch://INFRA-6565/spec#b-r-conformance,
// the outbox's part): the conflict notice (a record.RoleMessage carrying record.ConflictDelivery,
// outbox.roleMessage then conflictRoleMessage, fenced by workflow.ConflictNoticeAt and ended by
// workflow.ConflictNoticeEnded), the merge forward's ask, hold, landed and withdrawal
// (record.MergeForwardMessage, mergeForwardMessage, fenced by workflow.MergeForwardAt's
// leftMergeForwardAt), each through deliverHeld, and the architect's head-bearing checks-red notice
// (model kind merge-conflict-notice), distinct from an ordinary checks-red notice.
//
// Each row the model's outbox holds in a state of its conformance traces is queued in a database
// that holds the model's record of that state - the issue's phase, the pull request's state, head,
// confirmed conflict and merge forward, and a notice's delivered marks - and run once by the
// outbox against a listener that answers each of four ways: the role's live session holds it; no
// session holds it (notify.ErrNoHolder); the role's claim is released; and the role's claim is
// stopped and the row was held by a project's pause (record.OutboxRow.HeldByPause). A fifth attempt
// keeps the holder live during an active pause, checks that delivery waits, then resumes the
// project before running the row. What the attempt comes to - published to the role's session,
// finished undelivered, or left waiting - is compared with the model's deliver(m), with the role
// live for the first and resumed fifth answers. A notice that reaches its session must leave the
// delivered marks the model's deliver leaves, and no delivery queues a row of its
// own. The model's guard is stated here in Go (smRecord.stale), and each deliver step the traces
// take checks that statement against the model's own transition.
func TestStallNoticeDeliveryAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("TestStallNoticeDeliveryAgreesWithTheModel needs PostgreSQL: set LEGION_TEST_PG_DSN; the model replay does not skip")
	}
	t.Run("captured conflict notice head", TestStallNoticeConflictFixtureKeepsCapturedHead)
	traces := smTraces(t)
	cases := map[string]smDeliveryCase{}
	var order []string
	pausedCases := 0
	steps := 0
	for _, trace := range traces {
		for i, s := range trace.states {
			for _, m := range s.outbox {
				c := smDeliveryCase{rec: s.rec, row: m, paused: s.paused, where: fmt.Sprintf("%s state %d (%s)", trace.name, s.index, s.action)}
				if _, seen := cases[c.key()]; !seen {
					cases[c.key()] = c
					order = append(order, c.key())
					if c.paused {
						pausedCases++
					}
				}
			}
			if (s.action == "deliverFor" || s.action == "deliver" || s.action == "attempt" || s.action == "refuse" || s.action == "refuseWith") && i > 0 {
				if err := smCheckDeliverStep(trace.states[i-1], s); err != nil {
					t.Fatalf("%s state %d (%s): %v", trace.name, s.index, s.action, err)
				}
				steps++
			}
		}
	}
	if steps == 0 {
		t.Fatal("the traces take no deliver step, so the Go statement of the model's guard was checked against nothing")
	}
	if pausedCases == 0 {
		t.Fatal("the model supplied no queued row with env.paused=true; its pause gate was checked against nothing")
	}
	t.Logf("the Go statement of deliver's guard agrees with the model's %d deliver steps; %d distinct queued rows to deliver, %d with env.paused=true", steps, len(cases), pausedCases)

	var mu sync.Mutex
	count := smDeliveryCount{}
	start := time.Now()
	t.Run("rows", func(t *testing.T) {
		for n, key := range order {
			c := cases[key]
			for _, answer := range smAnswers {
				t.Run(fmt.Sprintf("%03d %s %s", n, c.row.kind, answer), func(t *testing.T) {
					t.Parallel()
					outcome := smDeliverOnce(t, c, answer)
					mu.Lock()
					count.add(c.row.kind, answer, outcome)
					mu.Unlock()
				})
			}
		}
	})
	t.Logf("delivered %d rows %d ways in %s", len(order), len(smAnswers), time.Since(start).Round(time.Millisecond))
	var lines []string
	kinds := make([]string, 0, len(count))
	for kind := range count {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		for _, answer := range smAnswers {
			lines = append(lines, fmt.Sprintf("%s, %s: %v", kind, answer, count[kind][answer]))
		}
	}
	t.Logf("deliveries compared, by row kind, answer and outcome:\n  %s", strings.Join(lines, "\n  "))
	// A replay that never delivered a kind of row, or never met an outcome the claims rest on, compared
	// nothing that matters for it, and is no pass.
	var none []string
	for _, kind := range []string{"notice", "ask", "hold", "landed", "withdrawn", "merge-conflict-notice", "review-stuck"} {
		for _, answer := range smAnswers {
			if len(count[kind][answer]) == 0 {
				none = append(none, kind+" with a "+answer)
			}
		}
	}
	for _, kind := range []string{"notice", "ask"} {
		for _, want := range []struct{ answer, outcome string }{{smLive, smReached}, {smLive, smEnded}, {smNoHolder, smWaits},
			{smNoHolder, smEnded}, {smReleased, smWaits}, {smPaused, smWaits}, {smNotDelivered, smRetried},
			{smDeliveryFailed, smRetried}, {smRefusedByHolder, smRetried}, {smPublishDenied, smRetried}} {
			if count[kind][want.answer][want.outcome] == 0 {
				none = append(none, fmt.Sprintf("%s with a %s %s", kind, want.answer, want.outcome))
			}
		}
	}
	for _, want := range []struct{ answer, outcome string }{{smNotDelivered, smRetried}, {smDeliveryFailed, smRetried},
		{smRefusedByHolder, smRetried}, {smPublishDenied, smRetried}} {
		if count["merge-conflict-notice"][want.answer][want.outcome] == 0 {
			none = append(none, fmt.Sprintf("merge-conflict-notice with a %s %s", want.answer, want.outcome))
		}
	}
	if len(none) > 0 && !t.Failed() {
		t.Errorf("the traces reached no %s", strings.Join(none, "; "))
	}
}

// smCheckDeliverStep holds the Go statement of deliver's guard to the model's own step from pre to
// post: the step must be one the statement enables, and a notice or an ask it says reached must
// leave the marks and the watch's told heads the model's step leaves, and one it says did not reach
// must leave them as they were. A hold, a landed, a withdrawal and a checks-red notice
// leave no trace of whether they reached, so only their guard is checked.
func smCheckDeliverStep(pre, post smState) error {
	if pre.paused {
		return fmt.Errorf("model ran deliver while the project pause held the outbox")
	}
	d := &smDecoder{}
	m := d.row(d.pick(post, "m"))
	if d.err != nil {
		return d.err
	}
	if answer, refused := post.picks["answer"].(modelreplay.Variant); refused && answer.Tag == "Some" {
		return smCheckRefuseStep(pre, post, m, d.str(answer.Value))
	}
	here := slices.Contains(pre.live, m.role)
	stale := pre.rec.stale(m, here)
	if !stale && !here {
		return fmt.Errorf("the model delivered %s, which the Go statement of its guard holds back: not stale, and no session of the %s is live (%v)", m, m.role, pre.live)
	}
	reached := here && !stale
	switch m.kind {
	case "notice":
		notice := pre.rec.notice
		if reached {
			notice.delivered = true
			notice.sentLaunch = pre.rec.launches[m.role]
		}
		if notice != post.rec.notice {
			return fmt.Errorf("the Go statement of deliver says %s reached: %t, so the notice state %+v; the model left %+v",
				m, reached, notice, post.rec.notice)
		}
	case "ask":
		credit := pre.rec.ask.sentLaunch
		if reached {
			credit = max(credit, pre.rec.launches[m.role])
		}
		if credit != post.rec.ask.sentLaunch {
			return fmt.Errorf("deliver %s: model ask credit %d, expected %d", m, post.rec.ask.sentLaunch, credit)
		}
		told := slices.Clone(pre.told)
		if reached && !slices.Contains(told, m.head) {
			told = append(told, m.head)
			sort.Ints(told)
		}
		if !slices.Equal(told, post.told) {
			return fmt.Errorf("the Go statement of deliver says %s reached: %t, so the heads told %v; the model's step left %v", m, reached, told, post.told)
		}
	}
	if slices.Contains(post.outbox, m) {
		return fmt.Errorf("the model's deliver of %s left it in the outbox", m)
	}
	return nil
}

// smCheckRefuseStep holds the Go statement of refuseWith to the model's own step from pre to post:
// a listener that refuses, a live role and a row that is not stale; the row kept, but an architect
// notice other than a merge forward's that the holder refuses or the grant denies, which ends; and
// no notice, ask or told head changed.
func smCheckRefuseStep(pre, post smState, m smRow, answer string) error {
	if !slices.Contains(pre.live, m.role) || pre.rec.stale(m, true) {
		return fmt.Errorf("the model's listener refused %s (%s), which the Go statement holds no refusal of: live %v, stale %t", m, answer, pre.live, pre.rec.stale(m, true))
	}
	ends := (m.kind == "checks-red" || m.kind == "review-stuck") && (answer == "capability" || answer == "publish-denied")
	if kept := slices.Contains(post.outbox, m); kept == ends {
		return fmt.Errorf("the model's listener refused %s (%s): the Go statement ends the row %t, the model kept it %t", m, answer, ends, kept)
	}
	if pre.rec.notice != post.rec.notice || pre.rec.ask != post.rec.ask || !slices.Equal(pre.told, post.told) {
		return fmt.Errorf("the model's refusal of %s changed the notice %+v to %+v, the ask %+v to %+v or the told heads %v to %v",
			m, pre.rec.notice, post.rec.notice, pre.rec.ask, post.rec.ask, pre.told, post.told)
	}
	return nil
}

// smKey is the issue every delivery is of: runnerIn's LEGION-208, on acme/widgets, its pull request
// #86 on main.
const (
	smKey    = "LEGION-208"
	smRepo   = "acme/widgets"
	smNumber = 86
)

// smStatus is the Dispatch status of an issue standing in p, as the engine writes it
// (workflow.PhaseStatus); an admitted issue is in progress, as the engine's replay seeds one.
func smStatus(p string) string {
	if p == "admitted" {
		return "in_progress"
	}
	return workflow.PhaseStatus(phase.Phase(p))
}

// smPullRequest is the model's record of the pull request: its state, head, confirmed conflict and
// merge forward, nil while the record holds no pull request (head -1).
func smPullRequest(x smRecord, issue string) *record.PullRequest {
	if x.head < 0 {
		return nil
	}
	state := record.PullRequestOpen
	switch x.prState {
	case "closed":
		state = record.PullRequestClosed
	case "merged":
		state = record.PullRequestMerged
	}
	pr := &record.PullRequest{State: state, Issue: issue, Repo: smRepo, Number: smNumber, Branch: "legion/" + issue, Base: "main",
		HeadSHA: smSHA(x.head), HeadUpdatedAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC), Failing: []string{}, CheckRuns: []record.AttemptRun{},
		ConflictingHead: smSHA(x.conflicting)}
	if state == record.PullRequestMerged {
		pr.MergeSHA = "4444444444444444444444444444444444444444"
	}
	if a := x.ask; a.head >= 0 {
		asked := &record.MergeForward{Head: smSHA(a.head), Base: "main", Role: claim.Role(a.role), Phase: phase.Phase(a.phase),
			Why: record.ConflictWhy(a.why), AskedAt: time.Date(2026, 11, 29, 0, 30, 0, 0, time.UTC), Withdrawn: a.withdrawn, SentLaunch: uint64(a.sentLaunch)}
		if a.landed {
			asked.Landed = smLandedSHA(x, a.head)
		}
		pr.MergeForward = asked
	}
	if n := x.notice; n.head >= 0 {
		owner, err := claim.NewToken("legion", issue, claim.Role(n.role))
		if err != nil {
			panic(err)
		}
		pr.ConflictNotice = &record.ConflictNoticeState{Head: smSHA(n.head), Generation: 1, Phase: phase.Phase(n.phase), Owner: owner,
			Delivered: n.delivered, SentLaunch: uint64(n.sentLaunch)}
	}
	return pr
}

// smLandedSHA is the head a merge forward of head asked landed at: the record's head once it moved
// off it (classify.advance, workflow's mergeForwardLanded), and smLandedHead where it did not.
func smLandedSHA(x smRecord, asked int) string {
	if x.head >= 0 && x.head != asked {
		return smSHA(x.head)
	}
	return smLandedHead
}

// smPayload is the row the engine queues for m (workflow's tellConfirmedConflict, mergeForward,
// mergeForwardLanded, withdrawUnowed, holdStartedWorker, and mergeForward's checks-red notice) as
// the model's record x names it.
func smPayload(t *testing.T, x smRecord, m smRow) record.OutboxPayload {
	t.Helper()
	switch m.kind {
	case "notice":
		notice := record.ConflictDelivery{Generation: 1, Phase: phase.Phase(m.phase), Repo: smRepo, Number: smNumber, Head: smSHA(m.head)}
		body := record.ConflictNotice(&record.PullRequest{Repo: smRepo, Number: smNumber, HeadSHA: smSHA(m.head), Base: "main"})
		return record.RoleMessage{Role: string(mustClaimToken(t, smKey, claim.Role(m.role))), Body: body, Conflict: &notice}
	case "merge-conflict-notice":
		why := record.ConflictCheckNotGreen
		if m.phase == "merging" {
			why = record.ConflictMergeNext
		}
		if x.ask.head == m.head && x.ask.why != "" {
			why = record.ConflictWhy(x.ask.why)
		}
		stays := "stays in " + m.phase
		if x.held {
			stays = "stays held from " + m.phase
		}
		return record.Notice{Kind: "checks-red", Role: claim.RoleArchitect, Phase: phase.Phase(m.phase),
			Reason: fmt.Sprintf("the head %s conflicts with main (%s): the %s is asked to merge main forward, and the issue %s",
				smSHA(m.head), why, smAsker(m.phase), stays),
			Conflict: &record.ConflictDelivery{Generation: 1, Phase: phase.Phase(m.phase), Repo: smRepo, Number: smNumber, Head: smSHA(m.head)}}
	case "checks-red":
		return record.Notice{Kind: "checks-red", Role: claim.RoleArchitect, Phase: phase.Phase(m.phase),
			Reason: fmt.Sprintf("a required check failed at head %s", smSHA(m.head))}
	case "review-stuck":
		return record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Phase(m.phase),
			Topic:  notify.RoleTopicPrefix + string(mustClaimToken(t, smKey, claim.RoleReviewer)),
			Reason: fmt.Sprintf("the reviewer completed its round on pull request #%d with no review that decides head %s", smNumber, smSHA(m.head))}
	}
	why := record.ConflictCheckNotGreen
	if m.role == "merger" {
		why = record.ConflictMergeNext
	}
	if x.ask.head == m.head && x.ask.why != "" {
		why = record.ConflictWhy(x.ask.why)
	}
	message := record.MergeForwardMessage{Role: claim.Role(m.role), Step: record.MergeForwardStep(m.kind), Head: smSHA(m.head), Base: "main",
		Phase: phase.Phase(m.phase), PullRequest: smNumber, Why: why}
	if m.kind == "landed" {
		message.Landed = smLandedSHA(x, m.head)
	}
	return message
}

func smAsker(at string) claim.Role {
	if at == "merging" {
		return claim.RoleMerger
	}
	return claim.RoleImplementer
}

// smDeliverOnce queues c's row in a database holding c's record, runs it once against a listener
// that answers as answer says, compares what the attempt came to with the model's deliver, and
// answers that outcome.
func smDeliverOnce(t *testing.T, c smDeliveryCase, answer string) string {
	t.Helper()
	ctx := context.Background()
	x, m := c.rec, c.row
	logs := &syncBuffer{}
	publisher := &holderPublisher{}
	listener := &smRefusingPublisher{holderPublisher: publisher}
	initial := phase.Phase(x.phase)
	if initial == phase.AwaitingChildren {
		initial = phase.Implementing
	}
	runner, sup, pool := runnerIn(t, initial, smStatus(x.phase), listener, slog.New(slog.NewJSONHandler(logs, nil)))
	if x.held || x.phase == "awaiting_children" {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := runner.records.Issue(ctx, tx, smKey)
			if err != nil {
				return err
			}
			issue.Phase = phase.Phase(x.phase)
			if x.phase == "awaiting_children" && !x.held {
				waited := smClock
				issue.ChildrenWait, issue.ChildrenWaitedAt = &record.ChildrenWait{Start: phase.Testing, Task: "model held start", Reason: "model child wait", Since: waited}, &waited
			}
			if x.held {
				issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Phase(x.phase)}
			}
			return runner.records.PutIssue(ctx, tx, *issue)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !x.inWorkflow() {
		// The merge closed the root, whose close lingers its tree (workflow's closeMerged, leave).
		until := time.Now().Add(time.Hour)
		putOutboxIssue(t, pool, runner.records, record.Issue{Key: smKey, Repo: smRepo, DefaultBranch: "main", GitHubRepo: smRepo,
			Project: "LEGION", Tree: smKey, Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LastDispatchSeq: 5,
			LingerUntil: &until})
	}
	var rowID int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if pr := smPullRequest(x, smKey); pr != nil {
			if err := runner.records.PutPullRequest(ctx, tx, *pr); err != nil {
				return err
			}
		}
		row, err := record.NewOutboxRow(smKey, smPayload(t, x, m), time.Now().Add(-time.Minute))
		if err != nil {
			return err
		}
		rowID, err = runner.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("seed the model's record of %s: %v", c.where, err)
	}

	role := claim.Role(m.role)
	launch := max(1, x.launches[m.role])
	liveClaim := func() claim.Token {
		token := mustClaimToken(t, smKey, role)
		_, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: smKey, Issue: smKey, Role: role,
			State: supervise.StateReady, Generation: uint64(launch), ServingGeneration: uint64(launch), Session: "ses-" + m.role}, "")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, smKey, role))
	switch answer {
	case smLive, smActivePause, smNotDelivered, smDeliveryFailed, smRefusedByHolder, smPublishDenied:
		token := liveClaim()
		machine, _ := sup.Machine(token)
		publisher.holdBy(func() string { return machine.View().Claim.Session })
		listener.refusal = smRefusalOf(answer, m.role)
	case smNoHolder:
		liveClaim()
		publisher.setAbsent(topic)
	case smReleased:
		recordedReleasedClaim(t, runner, role)
		publisher.setAbsent(topic)
	case smPaused:
		// The pause stopped the role, as an idle release leaves it (supervise's pause stop is a
		// suspension of source `released`), and its resume marked the row it held with it.
		recordedReleasedClaim(t, runner, role)
		publisher.setAbsent(topic)
		var pause int64
		if err := pool.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
			values ('LEGION', now() - interval '1 hour', 'operator', 'the model test pauses the project', now() - interval '1 minute', 'operator', '')
			returning id`).Scan(&pause); err != nil {
			t.Fatalf("record the project's pause: %v", err)
		}
		if _, err := pool.Exec(ctx, "update outbox set held_by_pause = $2 where id = $1", rowID, pause); err != nil {
			t.Fatalf("mark the row the pause held: %v", err)
		}
	}
	if c.paused {
		openLegionPause(t, pool, time.Now().Add(-time.Minute))
		drainAt(t, runner, 0, "the model's active pause")
		var left int
		if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", rowID).Scan(&left); err != nil {
			t.Fatal(err)
		}
		attempts, published := publisher.snapshot()
		if left != 1 || attempts != 0 || len(published) != 0 {
			t.Fatalf("%s: model paused=true disables deliver; code left %d rows and attempted %d publishes (%+v)", c.where, left, attempts, published)
		}
		return smWaits
	}
	if answer == smActivePause {
		// The outbox must not even attempt delivery while the project pause stands, despite
		// the intended session still holding its role. Resume and run this same row afterwards.
		paused := openLegionPause(t, pool, time.Now().Add(-time.Minute))
		drainAt(t, runner, 0, "the active pause")
		var left int
		if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", rowID).Scan(&left); err != nil {
			t.Fatal(err)
		}
		attempts, published := publisher.snapshot()
		if left != 1 || attempts != 0 || len(published) != 0 {
			t.Fatalf("%s: active pause with live holder: model takes no deliver step; code left %d rows and made %d publishes (%+v)", c.where, left, attempts, published)
		}
		endLegionPause(t, pool, paused, time.Now())
	}

	drainAt(t, runner, 0, "the row's attempt")
	if !smRefusal(answer) && strings.Contains(logs.String(), `"msg":"outbox row failed"`) {
		t.Fatalf("%s: delivery failed instead of reaching a model outcome\n%s", c.where, smLogTail(logs))
	}

	var left int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", rowID).Scan(&left); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	_, delivered := publisher.snapshot()
	var outcome string
	switch {
	case left == 0 && len(delivered) == 1 && delivered[0].topic == topic:
		outcome = smReached
	case left == 0 && len(delivered) == 0:
		outcome = smEnded
		if beside := smQueuedBeside(t, pool, rowID); len(beside) == 1 && strings.HasPrefix(beside[0], string(record.OutboxKindNotice)+" ") {
			outcome = smReheld
		}
	case left == 1 && len(delivered) == 0:
		switch {
		case strings.Contains(logs.String(), `"msg":"outbox row waits"`):
			outcome = smWaits
		case strings.Contains(logs.String(), `"msg":"outbox row failed"`):
			outcome = smRetried
		default:
			t.Fatalf("%s: the row remains with neither a recorded wait nor a recorded failure\n%s", c.where, smLogTail(logs))
		}
	default:
		t.Fatalf("%s: the attempt of %s against a %s left %d rows and published %+v, which is none of reached, ended undelivered, re-held, retried and left waiting\n%s",
			c.where, m, answer, left, delivered, smLogTail(logs))
	}
	here := smHere(answer)
	if want := smExpected(x, m, answer); outcome != want {
		t.Fatalf("%s: the outbox's attempt of %s against a %s: model %s (stale %t, role live %t), code %s\n  record %+v\n%s",
			c.where, m, answer, want, x.stale(m, here), here, outcome, x, smLogTail(logs))
	}
	if outcome == smReached && m.kind == "notice" {
		if want := smPayload(t, x, m).(record.RoleMessage).Body; delivered[0].message != want {
			t.Fatalf("%s: the notice told %q, want %q", c.where, delivered[0].message, want)
		}
	}
	if outcome == smReached && m.kind == "merge-conflict-notice" {
		got, ok := delivered[0].payload.(record.Notice)
		want := "the head " + smSHA(m.head) + " conflicts with main ("
		if !ok || got.Kind != "checks-red" || got.Role != claim.RoleArchitect || string(got.Phase) != m.phase || !strings.HasPrefix(got.Reason, want) {
			t.Fatalf("%s: architect received %q with payload %+v, want the conflict reason of model-captured head %d (%q) in %s", c.where, delivered[0].message, delivered[0].payload, m.head, want, m.phase)
		}
	}
	if m.kind == "notice" {
		got, want := smStoredNotice(t, pool), x.notice
		if outcome == smReached {
			want.delivered = true
			want.sentLaunch = launch
		}
		if got != want {
			t.Fatalf("%s: after the attempt of %s against a %s the persisted notice is %+v; model %+v\n  record %+v", c.where, m, answer, got, want, x)
		}
	}
	if m.kind == "ask" {
		credit := x.ask.sentLaunch
		if outcome == smReached {
			credit = max(credit, launch)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := runner.records.PullRequestRow(ctx, tx, smKey)
			if err != nil {
				return err
			}
			if pr == nil || pr.MergeForward == nil {
				if x.ask.head >= 0 {
					return fmt.Errorf("%s: persisted merge-forward ask disappeared", c.where)
				}
				return nil
			}
			if x.ask.head < 0 {
				return fmt.Errorf("%s: code persisted an ask where the model has none", c.where)
			}
			if got := int(pr.MergeForward.SentLaunch); got != credit {
				return fmt.Errorf("%s: after %s against %s: model ask SentLaunch %d, code %d", c.where, m, answer, credit, got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if extra := smQueuedBeside(t, pool, rowID); len(extra) > 0 && outcome != smReheld {
		t.Fatalf("%s: the attempt of %s against a %s queued %v; the model's deliver queues nothing\n%s", c.where, m, answer, extra, smLogTail(logs))
	}
	return outcome
}

// smStoredNotice reads the persisted assignment, including one left behind by a newer head.
func smStoredNotice(t *testing.T, pool *store.Pool) smNotice {
	t.Helper()
	out := smNotice{head: -1}
	err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := record.NewStore().PullRequestRow(ctx, tx, smKey)
		if err != nil || pr == nil || pr.ConflictNotice == nil {
			return err
		}
		n := pr.ConflictNotice
		_, agent, ok := n.Owner.Cut()
		role := claim.Role(agent)
		if !ok || n.Generation != 1 || n.Owner != mustClaimToken(t, smKey, role) {
			return fmt.Errorf("notice state names no generation-1 role of %s: %+v", smKey, n)
		}
		out = smNotice{head: smHeadOf(n.Head), role: string(role), phase: string(n.Phase), delivered: n.Delivered, sentLaunch: int(n.SentLaunch)}
		return nil
	})
	if err != nil {
		t.Fatalf("read persisted conflict notice: %v", err)
	}
	return out
}

// smQueuedBeside is every row of the model's kinds - a role message, a merge-forward message, a
// notice - the outbox holds beside row id, by kind and payload.
func smQueuedBeside(t *testing.T, pool *store.Pool, id int64) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select kind, payload::text from outbox where id <> $1 and kind = any($2) order by id`, id,
		[]string{string(record.OutboxKindRoleMessage), string(record.OutboxKindMergeForward), string(record.OutboxKindNotice)})
	if err != nil {
		t.Fatalf("read the rows beside the delivered one: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, kind+" "+payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// smLogTail is the last lines of a test's daemon log, for a failure's message.
func smLogTail(logs *syncBuffer) string {
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) > 12 {
		lines = lines[len(lines)-12:]
	}
	return "  log:\n    " + strings.Join(lines, "\n    ")
}
