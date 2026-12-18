package sim

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// watcher keeps the line of each pass a run made under the rule it registers, so a test can read
// what a rule read of an issue.
type watcher struct {
	mu    sync.Mutex
	lines [][]IssueState
}

// watchers is the watcher of each rule this file registers, by the rule's name. The rules are
// registered before any test runs, since a test that registered its own would write the
// registry its parallel siblings read.
var watchers = map[string]*watcher{
	"test-keeps-the-line-of-a-cycle":     {},
	"test-keeps-the-line-of-two-parents": {},
}

func init() {
	for name, kept := range watchers {
		registerOrPanic(Admission, Rule[AdmissionRule]{
			Name: name,
			Doc:  "a rule of one test that starts nothing and keeps the line of each pass",
			New:  func(Params) (AdmissionRule, error) { return watchingRule{kept: kept}, nil },
		})
	}
}

// watched is the rule of the name given, which starts nothing and keeps the line of every
// pass, and what it kept: each test names a rule of its own, so no two tests share a watcher.
func watched(t *testing.T, name string) (string, *watcher) {
	t.Helper()
	kept := watchers[name]
	if kept == nil {
		t.Fatalf("this file registers no rule %s", name)
	}
	return name, kept
}

// watchingRule starts nothing: it keeps the line of each pass it is given.
type watchingRule struct{ kept *watcher }

func (w watchingRule) Pass(p Pass) Decision {
	w.kept.mu.Lock()
	defer w.kept.mu.Unlock()
	w.kept.lines = append(w.kept.lines, slices.Clone(p.Line))
	return Decision{}
}

func (watchingRule) WaitStopsPhase(string) bool { return false }

func (watchingRule) NextDeadline(Pass) time.Time { return time.Time{} }

// stateOfKey is what the rule read of the issue key at the first pass whose line holds it.
func (w *watcher) stateOfKey(t *testing.T, key string) IssueState {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range w.lines {
		for _, state := range line {
			if state.Key == key {
				return state
			}
		}
	}
	t.Fatalf("no pass of the run held %s in its line", key)
	return IssueState{}
}

// chain is the issues of a tree of blocking states, from the top down, each written as the
// path that reaches it: a tree that reads one issue twice on a path shows that path twice.
func chain(state IssueState, path string) []string {
	path = strings.TrimPrefix(path+"/"+state.Key, "/")
	out := []string{path}
	for _, below := range state.Blocking {
		out = append(out, chain(below, path)...)
	}
	return out
}

// The chain of blocked_by links a rule reads of an issue holds each issue once on a path: a
// cycle among the issues that wait on it, which no issue of the chain's own top stands in, is
// read once and not to the depth of Dispatch's own walk.
func TestTheChainOfBlockedLinksReadsEachIssueOnceOnAPath(t *testing.T) {
	t.Parallel()
	blocked := func(iss *window.Issue, on ...string) *window.Issue {
		for _, key := range on {
			iss.BlockedBy = append(iss.BlockedBy, window.BlockLink{Blocker: key, From: at(t, "09:00")})
		}
		return iss
	}
	first := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
	second := blocked(fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Implementing, "11:00", "12:00")), "ACME-1", "ACME-3")
	third := blocked(fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Implementing, "11:00", "12:00")), "ACME-2")
	w := fixtureWindow(t, 2, first, second, third)

	rule, kept := watched(t, "test-keeps-the-line-of-a-cycle")
	runFixture(t, w, Options{Admission: rule, Merge: "recorded", Priority: "priority-first", Seed: 1})
	want := []string{"ACME-1", "ACME-1/ACME-2", "ACME-1/ACME-2/ACME-3"}
	if got := chain(kept.stateOfKey(t, "ACME-1"), ""); !slices.Equal(got, want) {
		t.Errorf("the rule read the chain of ACME-1 as\n  %v\nwant\n  %v", got, want)
	}
}

// One parent link stands above an issue at a moment, as Dispatch holds one parent: where a
// window's links overlap, the run and the window's own record take the same one, the link that
// came last. The issue holds no entry of its own, so the tree the daemon names it in is the tree
// of the parent standing above it, which the line reads its root's rank from; each parent roots
// a tree of its own, its gate open from 09:00, and the rule starts nothing, so both trees stand
// and the issue's line with them.
func TestTheRunAndTheRecordNameOneParent(t *testing.T) {
	t.Parallel()
	child := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Implementing, "11:00", "12:00"))
	child.Parents = []window.ParentLink{
		{Parent: "ACME-1", From: at(t, "09:00")},
		{Parent: "ACME-2", From: at(t, "09:30")},
	}
	parent := func(key string) *window.Issue {
		in := fixtureIssue(t, key, "09:00", work(t, phase.Implementing, "09:00", "09:30"))
		in.Gates = openedGate(t, "09:00")
		return in
	}
	w := fixtureWindow(t, 2, parent("ACME-1"), parent("ACME-2"), child)

	rule, kept := watched(t, "test-keeps-the-line-of-two-parents")
	runFixture(t, w, Options{Admission: rule, Merge: "recorded", Priority: "priority-first", Seed: 1})
	state := kept.stateOfKey(t, "ACME-3")
	record := treeAt(w, "ACME-3", at(t, "11:00"))
	if state.Root != "ACME-2" || record != "ACME-2" {
		t.Errorf("the run reads the tree of ACME-3 as %q and the record as %q; want ACME-2 of both, the parent link that came last",
			state.Root, record)
	}
}
