package record

import (
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// fortyHex is a full commit id of cybermonklabs/legion.
var fortyHex = regexp.MustCompile(`^[0-9a-f]{40}$`)

// keptRuleNames is the rules the replay's comparison runs, by name, in the order the repository
// keeps them: the daemon's own first, then the rules three recorded windows ran under, then the
// candidates of the comparison.
var keptRuleNames = []string{"main", "legion-v20.42.5", "legion-v19.57.3", "legion-v22.14.1", "keep-past-review", "blockers-first",
	"returned-by-rank", "cover", "wait-grace", "wait-grace-1h", "returned-by-first-slot", "rework-first", "rework-first-keep", "arrival-order",
	"before-p0", "idle-return-1h", "signals", "signals-backoff"}

// Every rule the repository keeps names the commit of cybermonklabs/legion its choices come from,
// so a reader of a replay's result can read the code that made them (record.SlotRule.Commit): the
// list holds the comparison's rules by name, the daemon's own first and equal to the rule the daemon
// is built with, each named once and found by its name; and each commit is a full 40-hex id of a
// commit the history of main holds. The history half reads the repository's own clone with git
// (`git cat-file -e <sha>^{commit}` and `git merge-base --is-ancestor <sha> <main>`), and is skipped
// where the clone holds no history to read: a shallow clone, or no clone of main.
func TestEveryRuleNamesItsCommit(t *testing.T) {
	rules := SlotRules()
	var names []string
	for _, rule := range rules {
		names = append(names, rule.Name)
		if !fortyHex.MatchString(rule.Commit) {
			t.Errorf("the rule %q names the commit %q, which is no 40-hex commit id", rule.Name, rule.Commit)
		}
		if named, kept := SlotRuleNamed(rule.Name); !kept || !reflect.DeepEqual(named, rule) {
			t.Errorf("SlotRuleNamed(%q) answers %+v, %t, and SlotRules keeps %+v", rule.Name, named, kept, rule)
		}
	}
	if !slices.Equal(names, keptRuleNames) {
		t.Fatalf("the repository keeps the rules %v, and the comparison runs %v", names, keptRuleNames)
	}
	if !reflect.DeepEqual(rules[0], MainRule) {
		t.Errorf("the first rule kept is %+v, and the daemon is built with %+v", rules[0], MainRule)
	}
	rules[0].KeepsSlotIn[0] = "changed"
	if again := SlotRules(); !reflect.DeepEqual(again[0], MainRule) {
		t.Errorf("a change to a rule SlotRules answered reached the next answer: %+v", again[0])
	}

	t.Run("in the history of main", func(t *testing.T) {
		main := mainOfTheClone(t)
		var commits []string
		named := map[string][]string{}
		for _, rule := range SlotRules() {
			if _, seen := named[rule.Commit]; !seen {
				commits = append(commits, rule.Commit)
			}
			named[rule.Commit] = append(named[rule.Commit], rule.Name)
		}
		for _, commit := range commits {
			rules := strings.Join(named[commit], ", ")
			if out, err := exec.Command("git", "cat-file", "-e", commit+"^{commit}").CombinedOutput(); err != nil {
				t.Errorf("the rules %s name %s, which the clone holds no commit of: %v %s", rules, commit, err, out)
				continue
			}
			if out, err := exec.Command("git", "merge-base", "--is-ancestor", commit, main).CombinedOutput(); err != nil {
				t.Errorf("the rules %s name %s, which %s does not reach: %v %s", rules, commit, main, err, out)
			}
		}
	})
}

// The daemon starts a P0 issue outside the cap since R10 reached it in cybermonklabs/legion#5488:
// the rule it is built with (MainRule), and the zero rule that names none, start one there, and so
// does every rule the repository keeps that is the daemon's own with another choice changed. The
// rules the recorded windows' daemons ran and before-p0 start none (StartsNow off), so a P0 issue
// under them waits for a slot of the cap as any issue does.
func TestTheDaemonStartsAP0OutsideTheCapAndTheRecordedRulesDoNot(t *testing.T) {
	urgent := Issue{Key: "ACME-1", Priority: P0}
	if !MainRule.StartsNow || !MainRule.StartsOutsideCap(urgent) || !(SlotRule{}).StartsOutsideCap(urgent) {
		t.Errorf("the daemon's own rule starts no P0 issue outside the cap (StartsNow %t), and it starts one since cybermonklabs/legion#5488",
			MainRule.StartsNow)
	}
	off := map[string]bool{"legion-v19.57.3": true, "legion-v20.42.5": true, "legion-v22.14.1": true, "before-p0": true}
	for name := range off {
		if _, kept := SlotRuleNamed(name); !kept {
			t.Errorf("the repository keeps no rule named %q", name)
		}
	}
	for _, rule := range SlotRules() {
		if got := rule.StartsOutsideCap(urgent); got == off[rule.Name] || rule.StartsNow == off[rule.Name] {
			t.Errorf("the rule %q starts a P0 issue outside the cap: %t (StartsNow %t), want %t", rule.Name, got, rule.StartsNow, !off[rule.Name])
		}
	}
}

// The recorded rules and the candidates that choose a slot past the review decide by phase
// alone. The daemon's own rule instead keeps the slot there only with a live approval binding,
// and even a bound parent gives its slot back while held before its retro.
func TestTheRecordedRulesReadNoSlotBinding(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "ACME-1", Tree: "ACME-1", Generation: 1, Phase: phase.Accepting}
	held := issue
	held.Phase = phase.Held
	held.Hold = &Hold{From: phase.Retro, Reason: HoldForChildren}
	for _, choice := range []struct {
		rule SlotRule
		keep bool
	}{
		{windowOneRule(), false}, {windowTwoRule(), true}, {windowThreeRule(), false},
		{keepPastReviewRule(), true}, {coverRule(), true}, {reworkFirstKeepRule(), true},
	} {
		for _, at := range []phase.Phase{phase.Accepting, phase.Retro, phase.Merging} {
			if got := choice.rule.PhaseKeepsSlot(at); got != choice.keep {
				t.Errorf("%s lists %s for a slot: %t, want %t", choice.rule.Name, at, got, choice.keep)
			}
		}
		for _, standing := range []Issue{issue, held} {
			at := StandsAt(standing)
			if got, want := choice.rule.KeepsSlotAt(standing, at), choice.rule.PhaseKeepsSlot(at); got != want {
				t.Errorf("%s keeps an unbound issue's slot at %s (standing in %s): %t, want %t", choice.rule.Name, at, standing.Phase, got, want)
			}
		}
	}
	binding := &SlotBinding{Tree: issue.Tree, Generation: issue.Generation}
	for _, at := range []phase.Phase{phase.Accepting, phase.Retro, phase.Merging} {
		issue.Phase, issue.SlotBinding = at, nil
		if MainRule.KeepsSlotAt(issue, at) {
			t.Errorf("main keeps an unbound issue's slot in %s", at)
		}
		issue.SlotBinding = binding
		if !MainRule.KeepsSlotAt(issue, at) {
			t.Errorf("main gives a bound issue's slot back in %s", at)
		}
	}
	held.SlotBinding = binding
	if MainRule.KeepsSlotAt(held, StandsAt(held)) {
		t.Error("main keeps the slot of a bound parent held before its retro")
	}
}

// The daemon holds an issue's acceptance for an open Dispatch child of it and for a root resting
// on its approval since cybermonklabs/legion#4592 brought both holds: the rule it is built with
// (MainRule), the zero rule that names none, and every rule the repository keeps that is the
// daemon's own with another choice changed, cover and before-p0 among them, hold it. The rules the
// recorded windows' daemons ran, whose releases came before #4592, hold it for the issues beneath
// it in the workflow alone (OpenChildHoldsAcceptance off).
func TestTheRecordedRulesHoldNoAcceptanceForAnOpenChild(t *testing.T) {
	t.Parallel()
	if !MainRule.OpenChildHoldsAcceptance || !(SlotRule{}).OrMain().OpenChildHoldsAcceptance {
		t.Errorf("the daemon's own rule holds no acceptance for an open child, and it holds one since cybermonklabs/legion#4592")
	}
	off := map[string]bool{"legion-v19.57.3": true, "legion-v20.42.5": true, "legion-v22.14.1": true}
	for _, rule := range SlotRules() {
		if rule.OpenChildHoldsAcceptance == off[rule.Name] {
			t.Errorf("the rule %q holds an acceptance for an open child: %t, want %t", rule.Name, rule.OpenChildHoldsAcceptance, !off[rule.Name])
		}
	}
}

// The daemon opens the retro after the close of an issue whose newest run started and had no retro,
// and keeps a retro under way at a close for its agent, since cybermonklabs/legion#5630 brought it:
// the rule it is built with (MainRule), the zero rule that names none, and every rule the
// repository keeps that is the daemon's own with another choice changed, before-p0 among them, do.
// The rules the recorded windows' daemons ran, whose releases came before #5630 and closed every
// claim of an issue at its close, do not (RetroAfterClose off), and workflow's
// TestARecordedRuleOpensNoRetroAfterAClose holds a close under them to that.
func TestTheRecordedRulesRunNoRetroAfterAClose(t *testing.T) {
	t.Parallel()
	if !MainRule.RetroAfterClose || !(SlotRule{}).OrMain().RetroAfterClose {
		t.Errorf("the daemon's own rule opens no retro after a close, and it opens one since cybermonklabs/legion#5630")
	}
	off := map[string]bool{"legion-v19.57.3": true, "legion-v20.42.5": true, "legion-v22.14.1": true}
	for _, rule := range SlotRules() {
		if rule.RetroAfterClose == off[rule.Name] {
			t.Errorf("the rule %q opens a retro after a close: %t, want %t", rule.Name, rule.RetroAfterClose, !off[rule.Name])
		}
	}
}

// The daemon leaves the tester's and the reviewer's round to go on at a head a confirmed conflict
// holds, withdraws the implementer's ask on a move into either phase, and excuses a move from the
// pair's count, its hooks and review_round_cap only for an open ask of a merge forward, since
// cybermonklabs/legion#6233 brought it: the rule it is built with (MainRule), the zero rule that
// names none, and every rule the repository keeps that is the daemon's own with another choice
// changed, before-p0 among them, do. The rules the recorded windows' daemons ran, whose releases
// came before #6233 and acted on a conflict in testing and reviewing by their conflict path, do
// not (ConflictDefersForRound off), and workflow's TestARecordedRuleActsOnAConflictInTheRound
// holds a conflict under them to that.
func TestTheRecordedRulesDeferNoConflictForTheRound(t *testing.T) {
	t.Parallel()
	if !MainRule.ConflictDefersForRound || !(SlotRule{}).OrMain().ConflictDefersForRound {
		t.Errorf("the daemon's own rule defers no conflict for the round, and it defers one since cybermonklabs/legion#6233")
	}
	off := map[string]bool{"legion-v19.57.3": true, "legion-v20.42.5": true, "legion-v22.14.1": true}
	for _, rule := range SlotRules() {
		if rule.ConflictDefersForRound == off[rule.Name] {
			t.Errorf("the rule %q defers a conflict for the round: %t, want %t", rule.Name, rule.ConflictDefersForRound, !off[rule.Name])
		}
	}
}

// mainOfTheClone is the name the repository's clone gives the main branch, origin/main where it
// holds it and main otherwise, and skips t where the clone holds no history to read: git is not
// there, the directory is in no git clone, the clone is shallow, or it holds no main.
func mainOfTheClone(t *testing.T) string {
	t.Helper()
	shallow, err := exec.Command("git", "rev-parse", "--is-shallow-repository").Output()
	if err != nil {
		t.Skipf("no git clone to read the commits in: %v", err)
	}
	if strings.TrimSpace(string(shallow)) == "true" {
		t.Skip("the clone is shallow and holds no history to read the commits in")
	}
	for _, name := range []string{"origin/main", "main"} {
		if err := exec.Command("git", "rev-parse", "--verify", "--quiet", name+"^{commit}").Run(); err == nil {
			return name
		}
	}
	t.Skip("the clone holds no main branch to read the commits' history from")
	return ""
}
