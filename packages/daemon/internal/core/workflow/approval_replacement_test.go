package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The reviews of PR #11469 (INFRA-3570 S3): a replacement pull request at a task's merge is a reset
// of its own, and each stale step is told why its own task's reruns are owed.

// rpWhy is why task a owes the review round of o/r#8, which replaced o/r#7 at its merge (replacedWhy).
const rpWhy = "pull request o/r#8 replaced pull request o/r#7 and holds no approval of its own"

// rpHold is the merger's hold on o/r#8 where its approval reads no for why.
func rpHold(why string) string {
	return "Do not merge pull request o/r#8 now: its approval reads no (" + why + "); a review that approves the head sets it to yes."
}

// rpAtMerge is task a at its merge (place 6) as abAtMerge leaves it, its own pull request now o/r#8
// at head, opened on its branch after o/r#7, the pull request its merge stood on (Task.MergePull),
// closed unmerged at that head: the record ranks #8 the task's own once #7 no longer stands open or
// merged (record's mergeStandsOn). o/r#8 holds no approval and no reason, as the loader reads a
// fresh row.
func rpAtMerge(head string, change func(*State)) State {
	replacement := abGitHub(head)
	replacement.Number = 8
	return with(abAtMerge(replacement), func(s *State) {
		s.Tasks[0].PullState, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber, s.Tasks[0].MergePull = PullRequestOpen, "o/r", 8, 7
		s.Tasks[0].MergePullHead = head
		if change != nil {
			change(s)
		}
	})
}

// rpStart is the start among effects of task a's step at place for role, owed or held for its agent;
// false where none.
func rpStart(effects []Effect, role string, place int64) (Owe, bool) {
	for _, f := range effects {
		if (f.Kind == EffectOweTask || f.Kind == EffectAwaitAgent) && f.Owe.Task == "a" && f.Owe.Role == role && f.Owe.Place == place {
			return f.Owe, true
		}
	}
	return Owe{}, false
}

// rpMerger is each role message to the merger among effects.
func rpMerger(effects []Effect) []string {
	var told []string
	for _, f := range effects {
		if f.Kind == EffectRoleMessage && f.Message.Role == Merger {
			told = append(told, f.Message.Body)
		}
	}
	return told
}

// A task approved at its merge on o/r#7 whose own pull request is now o/r#8, opened on its branch
// after #7 closed unmerged (deep review of #11469, finding 3): #8 holds no approval and no reason, so
// the merger's legacy exemption (tellMerger) told it nothing and nothing owed a review. The
// replacement is a reset of its own (resetForReplacement): its approval reads no, told why, the
// merger is told to hold, and the task's merge is bound to #8. At #7's last head it owes its review
// round alone; at another head, or where the record holds no row of #7, it owes what a new commit
// owes, the tester's step first (quality review at 33b5d587). A replacement GitHub merged before any
// event loaded it open is reset the same way, with no word to a merger of a pull request no longer
// open (finding 1 at be92baa2: no unbound merged row is the task's merge). The controls: the same
// pull request with no recorded reason, bound to it or bound to none as before the upgrade, keeps
// the legacy exemption (no word to the merger, no review owed); a recorded reason on the same pull
// request tells the merger to hold; #7 still open is the task's own, as the record gives the bound
// pull request whatever ranks first, so there is no replacement; and a state that holds #7, not the
// replacement, changes nothing, binding included, so the rule applies again once #8's row is loaded.
func TestAReplacementPullRequestAtTheMergeIsAResetOfItsOwn(t *testing.T) {
	t.Parallel()
	another := []int64{3, 4}
	stateOn7 := func(state string) func(*State) {
		return func(s *State) {
			s.PullRequest = abGitHub("h3")
			s.PullRequest.State = state
		}
	}
	for _, c := range []struct {
		name      string
		change    func(*State)
		told      []string
		why       string
		reruns    []int64
		mergePull int64
	}{
		{name: "a replacement at the replaced one's head", told: []string{rpHold(rpWhy)}, why: rpWhy, reruns: []int64{4}, mergePull: 8},
		{name: "a replacement at another head", told: []string{rpHold(rpWhy)}, why: rpWhy, reruns: another, mergePull: 8,
			change: func(s *State) { s.Tasks[0].MergePullHead = "h2" }},
		{name: "a replacement of a pull request the record holds no row of", told: []string{rpHold(rpWhy)}, why: rpWhy, reruns: another, mergePull: 8,
			change: func(s *State) { s.Tasks[0].MergePullHead = "" }},
		{name: "a replacement GitHub merged before any event loaded it open", why: rpWhy, reruns: []int64{4}, mergePull: 8,
			change: func(s *State) { s.Tasks[0].PullState, s.PullRequest.State = PullRequestMerged, PullRequestMerged }},
		{name: "control: the same pull request, bound to it, with no reset reason", mergePull: 8,
			change: func(s *State) { s.Tasks[0].MergePull = 8 }},
		{name: "control: the same pull request, bound to none as before the upgrade",
			change: func(s *State) { s.Tasks[0].MergePull = 0 }},
		{name: "control: a recorded reset reason on the same pull request", told: []string{rpHold("x")}, why: "x", mergePull: 8,
			change: func(s *State) { s.Tasks[0].MergePull, s.PullRequest.ResetWhy = 8, "x" }},
		{name: "control: the merge's pull request still open is the task's own, whatever ranks first", mergePull: 7,
			change: func(s *State) {
				stateOn7(PullRequestOpen)(s)
				s.Tasks[0].PullNumber = 7
			}},
		{name: "control: the state holds the replaced pull request, not the replacement", mergePull: 7, change: stateOn7(PullRequestClosed)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := rpAtMerge("h3", c.change)
			got, effects := rrStep(t, start, abChange(start.PullRequest, "a push", false))
			a := got.Tasks[0]
			if told := rpMerger(effects); !slices.Equal(told, c.told) || got.PullRequest.Approval.Yes || got.PullRequest.ResetWhy != c.why ||
				!slices.Equal(a.Reruns, c.reruns) || a.MergePull != c.mergePull {
				t.Fatalf("the merger was told %q; approval yes %v, reason %q, reruns %v, merge on #%d; want told %q, approval no, reason %q, reruns %v, merge on #%d: %v",
					told, got.PullRequest.Approval.Yes, got.PullRequest.ResetWhy, a.Reruns, a.MergePull, c.told, c.why, c.reruns, c.mergePull, effectKinds(effects))
			}
			if len(c.reruns) == 0 {
				return
			}
			first := c.reruns[0]
			step := Reviewer
			if first == 3 {
				step = Tester
			}
			if owe, owed := rpStart(effects, step, first); !owed || !strings.Contains(owe.Reason, rpWhy) || a.RerunWhy != rpWhy {
				t.Fatalf("the %s's start at place %d owed %v told %q, the reruns owed for %q; want it owed told %q", step, first, owed, owe.Reason,
					a.RerunWhy, rpWhy)
			}
		})
	}
}

// The end of a sinks hold (CauseSinksHoldEnded) asks only the read the hold kept back: over the
// replacement of TestAReplacementPullRequestAtTheMergeIsAResetOfItsOwn, at a head the record holds
// no answer for, it emits one read of o/r#8 and makes no reset (the merge stays bound to #7, no
// rerun is owed, no reason is written, the merger is told nothing); the settle of the fact that ends
// the hold applies the reset. The control is the same start's push, which resets.
func TestTheEndOfASinksHoldOverAReplacementAsksOnlyItsRead(t *testing.T) {
	t.Parallel()
	start := rpAtMerge("h3", func(s *State) { s.PullRequest.MergeState = "" })
	got, effects := rrStep(t, start, abChange(start.PullRequest, CauseSinksHoldEnded, false))
	a := got.Tasks[0]
	want := []Effect{{ID: start.LastEffect + 1, Kind: EffectReadMergeState, Read: PullRequestKey{Repo: "o/r", Number: 8}}}
	if !reflect.DeepEqual(effects, want) || a.MergePull != 7 || len(a.Reruns) != 0 || a.RerunWhy != "" || got.PullRequest.ResetWhy != "" {
		t.Fatalf("the end of the hold emitted %s; merge on #%d, reruns %v (%q), reason %q; want only the read of o/r#8, the merge on #7, no reruns, no reason",
			encoded(effects), a.MergePull, a.Reruns, a.RerunWhy, got.PullRequest.ResetWhy)
	}
	if pushed, _ := rrStep(t, start, abChange(start.PullRequest, "a push", false)); pushed.Tasks[0].MergePull != 8 {
		t.Fatalf("UNKNOWN: the control's push left the merge on #%d, want it reset onto #8: the case's premise", pushed.Tasks[0].MergePull)
	}
}

// A replacement at another head than the one its replaced pull request last stood at supersedes a
// delivered start of the first stale step, which read the old head (quality review at 33b5d587):
// task a at its merge owes the tester's step again (Reruns [3]) and the tester's rerun of entry 2 was
// delivered. At another head the tester's start is owed again; the control, a replacement at the same
// head, keeps the delivered run and owes no second start.
func TestAReplacementAtAnotherHeadSupersedesADeliveredRerun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, replacedHead string
		owes               bool
	}{
		{name: "at another head", replacedHead: "h2", owes: true},
		{name: "control: at the same head", replacedHead: "h3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := rpAtMerge("h3", func(s *State) {
				s.Tasks[0].Reruns, s.Tasks[0].RerunWhy, s.Tasks[0].MergePullHead = []int64{3}, abWhyNewWork, c.replacedHead
				s.Runs = append(s.Runs, run(3, Tester, cTester, 2))
				s.LastEffect = 3
			})
			got, effects := rrStep(t, start, abChange(start.PullRequest, "a push", false))
			_, owed := rpStart(effects, Tester, 3)
			if a := got.Tasks[0]; owed != c.owes || !slices.Equal(a.Reruns, []int64{3, 4}) {
				t.Fatalf("the replacement owed the tester's start again %v with reruns %v; want owed %v with reruns [3 4]: %v", owed, a.Reruns, c.owes,
					effectKinds(effects))
			}
		})
	}
}

// After a re-admission the settle finds task a at its merge with the tester's step stale (Reruns
// [3], owed because the head changed), its merge bound to o/r#7 and its own pull request now o/r#8
// (quality review of #11469, finding 1), and no run of the new generation: #8 inherits neither #7's
// reruns nor its reason. The settle resets the task for #8 (resetForReplacement): #8's review round
// (the reviewer at place 4) is joined with the tester's stale step, the tester's start is told why #8
// owes them, #8's approval reads no for that reason, its merger is told to hold, and the merge is
// bound to #8. The control is the same task bound to #8 already: the settle starts the carried rerun
// told the task's own reason, joins nothing and tells the merger nothing.
func TestASettleResetsATaskWhoseMergeAReplacementTook(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		mergePull int64
		reason    string
		reruns    []int64
		why       string
		told      []string
	}{
		{name: "a replacement of the merge's pull request", mergePull: 7, reason: rpWhy, reruns: []int64{3, 4}, why: rpWhy, told: []string{rpHold(rpWhy)}},
		{name: "control: the merge bound to its own pull request", mergePull: 8, reason: abWhyNewWork, reruns: []int64{3}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := rpAtMerge("h3", func(s *State) {
				s.Tasks[0].Reruns, s.Tasks[0].RerunWhy, s.Tasks[0].MergePull = []int64{3}, abWhyNewWork, c.mergePull
				s.Runs = nil
			})
			got, effects := rrStep(t, start, NewSettle(300))
			a := got.Tasks[0]
			owe, owed := rpStart(effects, Tester, 3)
			if !owed || !strings.Contains(owe.Reason, "Task a waits at its merge: "+c.reason+".") {
				t.Fatalf("the tester's start at place 3 owed %v told %q; want it told %q: %v", owed, owe.Reason, c.reason, effectKinds(effects))
			}
			if told := rpMerger(effects); !slices.Equal(a.Reruns, c.reruns) || a.RerunWhy != c.reason || a.MergePull != 8 ||
				got.PullRequest.ResetWhy != c.why || got.PullRequest.Approval.Yes || !slices.Equal(told, c.told) {
				t.Fatalf("the settle left reruns %v owed for %q on #%d, the approval yes %v for %q, the merger told %q; want reruns %v owed for %q on #8, approval no for %q, told %q",
					a.Reruns, a.RerunWhy, a.MergePull, got.PullRequest.Approval.Yes, got.PullRequest.ResetWhy, told, c.reruns, c.reason, c.why, c.told)
			}
		})
	}
}

// Within one generation the tester's rerun passes while the state holds o/r#8, a replacement whose
// row records no reason, and the reviewer's rerun is owed next (deep review of #11469): its start is
// told why task a's own reruns are owed (Task.RerunWhy), never the reason of whichever pull request
// the state loaded. The control loads a pull request whose recorded reason differs from the task's:
// the start still names the task's.
func TestAStaleStepIsToldWhyItsOwnTasksRerunsAreOwed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, loaded string }{
		{name: "the loaded pull request records no reason", loaded: ""},
		{name: "control: the loaded pull request records another reason", loaded: abWhyDismissed},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := rpAtMerge("h2", func(s *State) {
				s.PullRequest.ResetWhy, s.PullRequest.MergerTold = c.loaded, "hold@h2"
				s.Tasks[0].Reruns, s.Tasks[0].RerunWhy, s.Tasks[0].MergePull = []int64{3, 4}, abWhyNewWork, 8
				s.Runs = append(s.Runs, run(3, Tester, cTester, 2))
				s.LastEffect = 3
			})
			pass := testerPass()
			pass.Key, pass.Entry = "tester-rerun", 2
			_, effects := rrStep(t, start, NewReport(400, pass))
			owe, owed := rpStart(effects, Reviewer, 4)
			if !owed || !strings.Contains(owe.Reason, "Task a waits at its merge: "+abWhyNewWork+".") {
				t.Fatalf("after the tester's rerun passed the reviewer's start at place 4 owed %v told %q; want it told %q: %v",
					owed, owe.Reason, abWhyNewWork, effectKinds(effects))
			}
		})
	}
}

// A request's reason is its own reset's (deep review of #11469, finding 4): a dismissal during the
// reviewer's rerun resets the approval for a dismissal, and a later push of new work while the
// approval already reads no makes the tester's pass stale too. The tester's start, and the approval's
// reason, name the head move, not the dismissal before it.
func TestEachResetTellsItsOwnCause(t *testing.T) {
	t.Parallel()
	s, _ := rrReviewerAfterHeadMove(t, abAtMerge(abYes("h2")))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, DecisionApproved, "h3")))
	s, _ = rrStep(t, s, abReview(s, abPerson(23, ReviewDismissed, "h3")))
	if s.PullRequest.Approval.Yes || s.PullRequest.ResetWhy != abWhyDismissed {
		t.Fatalf("after the dismissal the approval reads yes %v for %q; want no for %q", s.PullRequest.Approval.Yes, s.PullRequest.ResetWhy, abWhyDismissed)
	}
	move := abChange(abGitHub("h4"), "synchronize", true)
	move.At = 400
	s, effects := rrStep(t, s, move)
	owe, owed := rpStart(effects, Tester, 3)
	if !owed || !strings.Contains(owe.Reason, "Task a waits at its merge: "+abWhyNewWork+".") || s.PullRequest.ResetWhy != abWhyNewWork {
		t.Fatalf("after the push of new work the tester's start at place 3 owed %v told %q, the approval's reason %q; want both to name %q: %v",
			owed, owe.Reason, s.PullRequest.ResetWhy, abWhyNewWork, effectKinds(effects))
	}
}

// A replacement at the replaced pull request's last head keeps the reviewer's delivered rerun, which
// reads that head, but not the reviewer's decision, a review of the replaced pull request (final
// review of #11469 at 08819779, M2): task a at its merge owes the reviewer's rerun (Reruns [4]), its
// start of entry 2 delivered, and the review App's approval of o/r#7 at h3 that names entry 2 is on
// the reviewer's row while the round waits on GitHub's merge state. #7 closes and o/r#8 opens at h3,
// its merge state not read yet. #8's first event resets the task for #8 (resetForReplacement); #8's
// clean merge state then must not pass the rerun on #7's review, which would leave #8 with no rerun
// owed and its approval no, its merger held with nothing to lift it: the rerun [4] stays owed and the
// merger holds. A new App approval of #8 at h3 naming the rerun's entry then sets yes, passes the
// rerun and tells the merger it may merge h3. The control is the same rerun with no replacement:
// #7's clean merge state passes it on the approval of #7 and tells the merger it may merge.
func TestAReplacementAtTheSameHeadPassesNoRerunOnTheReplacedPullRequestsReview(t *testing.T) {
	t.Parallel()
	waitingRerun := func(s *State) {
		s.Tasks[0].Reruns, s.Tasks[0].RerunWhy = []int64{4}, abWhyNewWork
		s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 2))
		s.Rows[3] = Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, ReviewedHead: "h3",
			Reviews:  []ReviewRead{{Claim: cReviewer, Head: "h3", Entry: 2}},
			Decision: ReviewDecision{State: DecisionApproved, Head: "h3", Review: 24, Entry: 2, Base: abBase}}
		s.PullRequest.MergeState = ""
		s.LastEffect = 3
	}
	clean := func(number int64) PullRequest {
		pr := abGitHub("h3")
		pr.Number = number
		return pr
	}
	t.Run("a replacement at the replaced pull request's last head", func(t *testing.T) {
		t.Parallel()
		start := rpAtMerge("h3", waitingRerun)
		s, effects := rrStep(t, start, abChange(start.PullRequest, "a push", false))
		if a := s.Tasks[0]; a.MergePull != 8 || !slices.Equal(a.Reruns, []int64{4}) || s.PullRequest.MergerTold != "hold@h3" {
			t.Fatalf("#8's first event left the merge on #%d, reruns %v and the merger's mark %q; want the merge on #8, the rerun [4] owed and hold@h3: %v",
				a.MergePull, a.Reruns, s.PullRequest.MergerTold, effectKinds(effects))
		}
		answered := NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: clean(8), Tells: true, Cause: CauseMergeState})
		s, effects = rrStep(t, s, answered)
		if a := s.Tasks[0]; !slices.Equal(a.Reruns, []int64{4}) || s.PullRequest.Approval.Yes || s.PullRequest.MergerTold != "hold@h3" {
			t.Fatalf("#8's clean merge state left reruns %v, the approval yes %v and the merger's mark %q; want the rerun [4] still owed, the approval no and the merger held: the rerun passed on #7's review: %v",
				a.Reruns, s.PullRequest.Approval.Yes, s.PullRequest.MergerTold, effectKinds(effects))
		}
		review := Review{Repo: "o/r", Number: 8, ID: 25, State: DecisionApproved, Head: "h3", Base: abBase, Author: "legion-review[bot]",
			ByApp: true, Claim: cReviewer, Entry: 2, Submitted: 450}
		s, effects = rrStep(t, s, NewPullRequest(450, PullRequestEvent{Task: "a", PullRequest: s.PullRequest, Cause: CauseReview, Review: review}))
		if a := s.Tasks[0]; len(a.Reruns) != 0 || s.PullRequest.Approval != (Approval{Yes: true, Head: "h3"}) || s.PullRequest.MergerTold != "merge@h3" {
			t.Fatalf("the App approval of #8 naming the rerun's entry left reruns %v, the approval %+v and the merger's mark %q; want none owed, yes at h3 and merge@h3: %v",
				a.Reruns, s.PullRequest.Approval, s.PullRequest.MergerTold, effectKinds(effects))
		}
	})
	t.Run("control: the same rerun with no replacement", func(t *testing.T) {
		t.Parallel()
		start := with(abAtMerge(abYes("h3")), func(s *State) {
			waitingRerun(s)
			s.PullRequest.ResetWhy, s.PullRequest.MergerTold = abWhyNewWork, "hold@h3"
		})
		s, effects := rrStep(t, start, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: clean(7), Tells: true, Cause: CauseMergeState}))
		if a := s.Tasks[0]; len(a.Reruns) != 0 || !s.PullRequest.Approval.Yes || s.PullRequest.MergerTold != "merge@h3" {
			t.Fatalf("#7's clean merge state left reruns %v, the approval yes %v and the merger's mark %q; want the rerun passed on #7's approval and merge@h3: %v",
				a.Reruns, s.PullRequest.Approval.Yes, s.PullRequest.MergerTold, effectKinds(effects))
		}
	})
}

// A settle that loaded another pull request than a replaced task's replacement (another task's,
// the settle's subject) cannot reset that task for its replacement (resetForReplacement changes
// nothing then), and it no longer skips the task's carried first rerun either (final review of
// #11469 at 08819779, S3): task a at its merge, bound to o/r#7, its own pull request now o/r#8, owes
// the tester's step again (Reruns [3]) carried into a generation where nothing starts it, and the
// settle loads o/r#9. The tester's start is owed, told the task's own reason, and the merge stays on
// #7 for the reset a fact that loads #8 makes. The control is the settle that loads #8, which resets
// the task for it (TestASettleResetsATaskWhoseMergeAReplacementTook).
func TestASettleThatLoadedAnotherPullRequestStartsAReplacedTasksCarriedRerun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		loaded    int64
		reason    string
		reruns    []int64
		mergePull int64
	}{
		{name: "the settle loaded another task's pull request", loaded: 9, reason: abWhyNewWork, reruns: []int64{3}, mergePull: 7},
		{name: "control: the settle loaded the replacement", loaded: 8, reason: rpWhy, reruns: []int64{3, 4}, mergePull: 8},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := rpAtMerge("h3", func(s *State) {
				s.Tasks[0].Reruns, s.Tasks[0].RerunWhy = []int64{3}, abWhyNewWork
				s.Runs = nil
				s.PullRequest.Number = c.loaded
			})
			got, effects := rrStep(t, start, NewSettle(300))
			a := got.Tasks[0]
			owe, owed := rpStart(effects, Tester, 3)
			if !owed || !strings.Contains(owe.Reason, "Task a waits at its merge: "+c.reason+".") || !slices.Equal(a.Reruns, c.reruns) || a.MergePull != c.mergePull {
				t.Fatalf("the settle owed the tester's start at place 3 %v told %q, left reruns %v and the merge on #%d; want it owed told %q, reruns %v, the merge on #%d: %v",
					owed, owe.Reason, a.Reruns, a.MergePull, c.reason, c.reruns, c.mergePull, effectKinds(effects))
			}
		})
	}
}

// A lingering tree starts no rerun at a replacement's reset either (quality review of #11469, Q4):
// the settle finds task a at its merge bound to o/r#7, its own pull request now o/r#8, the tester's
// step stale (Reruns [3]) and no run of the generation, and loads #8. The reset
// (resetForReplacement) binds the merge to #8, reads its approval no told why, joins #8's review
// round with the tester's stale step and tells the merger to hold, as in a running tree, but owes no
// start of the tester's step, owed or held for its agent, whether or not the merge can land: the one
// start of a rerun (oweRerun) starts none while the tree lingers, as the settle's start of a carried
// rerun starts none (TestALingeringTreeStartsNoRerunItsRunEndEnded). The control is the same settle
// in a running tree, which owes the tester's start told why #8 owes it
// (TestASettleResetsATaskWhoseMergeAReplacementTook).
func TestALingeringTreesReplacementResetStartsNoRerun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                string
		lingers, cannotLand bool
	}{
		{name: "a lingering tree whose merge cannot land", lingers: true, cannotLand: true},
		{name: "a lingering tree whose merge can land", lingers: true},
		{name: "control: a running tree"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := rpAtMerge("h3", func(s *State) {
				s.Tasks[0].Reruns, s.Tasks[0].RerunWhy = []int64{3}, abWhyNewWork
				s.Runs = nil
				s.Lingers, s.MergeCannotLand = c.lingers, c.cannotLand
			})
			got, effects := rrStep(t, start, NewSettle(300))
			a := got.Tasks[0]
			owe, owed := rpStart(effects, Tester, 3)
			stands := len(rrOwedAt(got, Tester, 3)) > 0 || slices.ContainsFunc(got.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 3 })
			if owed == c.lingers || stands == c.lingers || owed && !strings.Contains(owe.Reason, "Task a waits at its merge: "+rpWhy+".") {
				t.Fatalf("the settle owed or held the tester's start at place 3 %v told %q, the state holding it %v; want it started %v told %q: %v",
					owed, owe.Reason, stands, !c.lingers, rpWhy, effectKinds(effects))
			}
			if told := rpMerger(effects); !slices.Equal(a.Reruns, []int64{3, 4}) || a.RerunWhy != rpWhy || a.MergePull != 8 ||
				got.PullRequest.ResetWhy != rpWhy || got.PullRequest.Approval.Yes || !slices.Equal(told, []string{rpHold(rpWhy)}) {
				t.Fatalf("the settle left reruns %v owed for %q on #%d, the approval yes %v for %q, the merger told %q; want reruns [3 4] owed for %q on #8, approval no for %q, told %q",
					a.Reruns, a.RerunWhy, a.MergePull, got.PullRequest.Approval.Yes, got.PullRequest.ResetWhy, told, rpWhy, rpWhy, []string{rpHold(rpWhy)})
			}
		})
	}
}
