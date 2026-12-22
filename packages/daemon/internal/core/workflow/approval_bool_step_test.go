package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Each case drives Step with one event and checks the approval, which steps
// must run again, and what the merger hears.

const abBase = "main"

const (
	abWhyNewWork = "the head changed without a forward merge of main"
	abMergeWords = "The approval of pull request o/r#7 reads yes at head "
)

type abView struct {
	Approval   Approval
	Head       string
	Base       string
	ResetWhy   string
	MergerTold string
	Reruns     []int64
	Effects    []Effect
}

func abViewOf(s State, effects []Effect) abView {
	pr := s.PullRequest
	v := abView{Approval: pr.Approval, Head: pr.Head, Base: pr.Base, ResetWhy: pr.ResetWhy, MergerTold: pr.MergerTold}
	if ti, ok := taskIndex(s.Tasks, "a"); ok && len(s.Tasks[ti].Reruns) > 0 {
		v.Reruns = s.Tasks[ti].Reruns
	}
	for _, e := range effects {
		if e.Kind == EffectRoleMessage && e.Message.Role == Merger {
			v.Effects = append(v.Effects, e)
		}
	}
	return v
}

func abShow(v abView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  approval yes=%v approvedHead=%q head=%q base=%q resetWhy=%q mergerTold=%q reruns=%v\n",
		v.Approval.Yes, v.Approval.Head, v.Head, v.Base, v.ResetWhy, v.MergerTold, v.Reruns)
	if len(v.Effects) == 0 {
		b.WriteString("  no message to the merger\n")
	}
	for _, e := range v.Effects {
		fmt.Fprintf(&b, "  %d role_message to %s: %s\n", e.ID, e.Message.To, e.Message.Body)
	}
	return b.String()
}

type abCase struct {
	name    string
	start   State
	event   Event
	want    abView
	control string
}

func TestStepApprovalBool(t *testing.T) {
	t.Parallel()
	for _, c := range abCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			given := clone(c.start)
			got, effects := Step(c.start, c.event)
			if !reflect.DeepEqual(c.start, given) {
				t.Fatalf("Step changed the state it was given; this case catches: %s", c.control)
			}
			if c.event.PullRequest.Cause == CauseReview && (!reflect.DeepEqual(got, given) || len(effects) != 0) {
				t.Errorf("a GitHub review changed the state or emitted effects: %v", effectKinds(effects))
			}
			abCheck(t, c, got, effects)
		})
	}
}

func TestForwardMergeWithoutReviewNeverRerunsAFinalPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		merge string
		retro Phase
	}{
		{name: "role at merge", merge: Reviewer, retro: Retro},
		{name: "role at retro", merge: Merger, retro: Retro},
		{name: "role after merge", merge: Merger, retro: Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := with(abAtMerge(abGitHub("h2")), func(s *State) {
				s.Tasks[0].At = 2
				s.Tasks[0].Line = []LineStep{
					{Phase: Implementing, Role: Implementer},
					{Phase: Merging, Role: tc.merge},
					{Phase: tc.retro, Role: Reviewer},
				}
				s.Rows, s.Runs = nil, nil
			})
			after, effects := Step(before, abChange(abGitHub("h3"), "synchronize", false))
			if after.PullRequest.Head != "h3" || after.Tasks[0].At != 2 {
				t.Fatalf("forward merge left head %q at place %d, want h3 at the merge", after.PullRequest.Head, after.Tasks[0].At)
			}
			if len(after.Tasks[0].Reruns) != 0 || after.PullRequest.ResetWhy != "" {
				t.Fatalf("forward merge requested invalid review rerun: %v, reset reason %q", after.Tasks[0].Reruns, after.PullRequest.ResetWhy)
			}
			for _, effect := range effects {
				if effect.Kind == EffectOweTask {
					t.Fatalf("forward merge started work at the final place: %+v", effect)
				}
			}
		})
	}
}

func TestASameHeadObservationDoesNotHoldALegacyMerger(t *testing.T) {
	t.Parallel()
	before := abAtMerge(abGitHub("h2"))
	after, effects := Step(before, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: abGitHub("h2")}))
	if after.PullRequest.Approval != (Approval{}) || after.PullRequest.MergerTold != "" ||
		len(after.Tasks[0].Reruns) != 0 || len(effects) != 0 {
		t.Fatalf("same head with no saved approval changed the merge: %+v, reruns %v, effects %+v",
			after.PullRequest, after.Tasks[0].Reruns, effects)
	}
}

func TestAMergeWithoutAStoredApprovalCanStillProceed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		decisionHead string
		noReviewer   bool
		newWork      bool
		wantYes      bool
		wantStatus   string
		wantReruns   []int64
	}{
		{name: "forward from the recorded approved head", decisionHead: "h2", wantYes: true, wantStatus: "merge@h3"},
		{name: "forward without a recorded approval", wantStatus: "hold@h3", wantReruns: []int64{4}},
		{name: "forward from a head the review did not approve", decisionHead: "h1", wantStatus: "hold@h3", wantReruns: []int64{4}},
		{name: "new work without a recorded approval", decisionHead: "h2", newWork: true, wantStatus: "hold@h3", wantReruns: []int64{3, 4}},
		{name: "forward without a review step", noReviewer: true, wantStatus: "merge@h3"},
		{name: "new work without a review step", noReviewer: true, newWork: true, wantStatus: "hold@h3", wantReruns: []int64{3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := abAtMerge(abGitHub("h2"))
			before.Rows[3].Decision = ReviewDecision{}
			if tc.decisionHead != "" {
				before.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
				before.Rows[3].Commit, before.Rows[3].Decision.Head = tc.decisionHead, tc.decisionHead
			}
			if tc.noReviewer {
				task := &before.Tasks[0]
				task.Line = slices.Delete(slices.Clone(task.Line), 3, 4)
				task.At--
				before.Runs = append([]Run(nil), before.Runs...)
				for i := range before.Runs {
					if before.Runs[i].Role == Merger {
						before.Runs[i].Place = task.At
					}
				}
			}

			got, effects := Step(before, abChange(abGitHub("h3"), "synchronize", tc.newWork))
			v := abViewOf(got, effects)
			wantApproval := Approval{}
			if tc.wantYes {
				wantApproval = Approval{Yes: true, Head: tc.decisionHead}
			}
			if v.Head != "h3" || v.Approval != wantApproval || v.MergerTold != tc.wantStatus || !slices.Equal(v.Reruns, tc.wantReruns) {
				t.Fatalf("head %q, approval %+v, merger told %q, reruns %v; want h3, approval %+v, %q and %v",
					v.Head, v.Approval, v.MergerTold, v.Reruns, wantApproval, tc.wantStatus, tc.wantReruns)
			}
			if len(tc.wantReruns) != 0 && !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == tc.wantReruns[0]
			}) {
				t.Fatalf("the first stale step %d has no start: %+v", tc.wantReruns[0], effects)
			}
		})
	}
}

func TestAGitHubRejectionCannotReturnWorkFromAStandingReview(t *testing.T) {
	t.Parallel()
	for _, canWrite := range []bool{true, false} {
		before := reviewing(ReviewDecision{}, abGitHub("h2"))
		review := abPerson(22, DecisionChangesRequested, "h2")
		review.CanWrite = canWrite
		assertReviewChangesNothing(t, before, review)
	}
}

func TestALinkedDismissalDuringReviewChangesNothing(t *testing.T) {
	t.Parallel()
	own := ReviewDecision{State: DecisionApproved, Head: "h2", Person: true, Review: 20}
	start := reviewing(own, abYes("h2"))
	start.Linked = []PullRequest{
		{Repo: "o/lib", Number: 8, Head: "h2", State: PullRequestOpen,
			Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Person: true, Review: 21}},
		{Repo: "o/lib", Number: 9, Head: "h2", State: PullRequestOpen,
			Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Person: true, Review: 22}},
	}
	review := abPerson(21, ReviewDismissed, "h2")
	review.Repo, review.Number = "o/lib", 8
	assertReviewChangesNothing(t, start, review)
}

func TestAForcePushToAnEarlierHeadCannotEndReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		head    string
		newWork bool
		wantAt  int64
	}{
		{head: "h1", newWork: true, wantAt: 4},
		{head: "h3", wantAt: 5},
	} {
		t.Run(tc.head, func(t *testing.T) {
			before := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
				pr.Base, pr.MergeState, pr.Approval = abBase, "", Approval{Yes: true, Head: "h2"}
			}))
			before.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
			pr := abGitHub(tc.head)
			pr.MergeState = ""
			waiting, _ := Step(before, abChange(pr, "synchronize", tc.newWork))
			pr.MergeState = MergeStateClean
			got, _ := Step(waiting, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CauseMergeState}))
			if got.Tasks[0].At != tc.wantAt || got.PullRequest.Approval.Yes == tc.newWork {
				t.Fatalf("at %s: task at %d, approval yes=%v; want place %d and approval yes=%v",
					tc.head, got.Tasks[0].At, got.PullRequest.Approval.Yes, tc.wantAt, !tc.newWork)
			}
		})
	}
}

func TestOnlyTheApprovedOriginOrCurrentHeadCanEndReviewAfterAForwardMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		reviewed     string
		wantApproved string
		wantAt       int64
	}{
		{name: "unrelated old head", reviewed: "h1", wantApproved: "h2", wantAt: 4},
		{name: "approved origin", reviewed: "h2", wantApproved: "h2", wantAt: 5},
		{name: "current head", reviewed: "h3", wantApproved: "h3", wantAt: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reviewing(ReviewDecision{}, abGitHub("h2"))
			before.PullRequest.MergeState = ""
			first, _ := Step(before, NewReport(200, reviewerCompletion(VerdictPass)))
			if first.Tasks[0].At != 4 || first.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) {
				t.Fatalf("the first approval moved the round or did not approve h2: place %d, approval %+v", first.Tasks[0].At, first.PullRequest.Approval)
			}
			pr := abGitHub("h3")
			pr.MergeState = ""
			forward, _ := Step(first, abChange(pr, "synchronize", false))
			reviewed := forward
			switch tc.reviewed {
			case "h1":
				// A different stored review is not evidence for the saved approval.
				reviewed = with(forward, func(s *State) {
					s.Rows[3].Commit, s.Rows[3].Decision.Head = "h1", "h1"
				})
			case "h3":
				reviewed = with(forward, func(s *State) {
					s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 2))
				})
				report := reviewedAt("h3")
				report.Entry = 2
				reviewed, _ = rrStep(t, reviewed, NewReport(350, report))
			}
			pr.MergeState = MergeStateClean
			got, _ := Step(reviewed, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CauseMergeState}))
			if got.Tasks[0].At != tc.wantAt || got.PullRequest.Approval != (Approval{Yes: true, Head: tc.wantApproved}) {
				t.Fatalf("review of %s at current head h3: place %d, approval %+v; want place %d and approval of %s",
					tc.reviewed, got.Tasks[0].At, got.PullRequest.Approval, tc.wantAt, tc.wantApproved)
			}
		})
	}
}

func TestReturningToTheApprovedHeadKeepsApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		head string
		keep bool
	}{
		{head: "h2", keep: true},
		{head: "h1"},
	} {
		t.Run(tc.head, func(t *testing.T) {
			before := abAtMerge(abYes("h2"))
			forward, _ := Step(before, abChange(abGitHub("h3"), "synchronize", false))
			if !forward.PullRequest.Approval.Yes || forward.PullRequest.MergerTold != "merge@h3" {
				t.Fatalf("forward-merge control lost approval: %+v", forward.PullRequest)
			}
			got, effects := Step(forward, abChange(abGitHub(tc.head), "synchronize", true))
			wantApproval, wantReruns := Approval{}, []int64{3, 4}
			status := "hold@" + tc.head
			if tc.keep {
				wantApproval, wantReruns, status = Approval{Yes: true, Head: "h2"}, nil, "merge@"+tc.head
			}
			testerOwed := rrOwed(effects, Tester, 3) != 0
			if pr := got.PullRequest; pr.Head != tc.head || pr.Approval != wantApproval || pr.MergerTold != status ||
				!slices.Equal(got.Tasks[0].Reruns, wantReruns) || testerOwed != !tc.keep {
				t.Fatalf("back to %s: approval %+v, told %q, reruns %v, effects %v; want approval %+v, told %q and reruns %v",
					tc.head, pr.Approval, pr.MergerTold, got.Tasks[0].Reruns, effectKinds(effects), wantApproval, status, wantReruns)
			}
		})
	}
}

func TestAReviewCompletionOfAHeldOrLaterOwedRerunNamesTheRerunsOwnEntry(t *testing.T) {
	t.Parallel()
	withoutRunTwo := func(s *State) {
		s.Runs = slices.DeleteFunc(slices.Clone(s.Runs), func(r Run) bool { return r.Place == 4 && r.Role == Reviewer && r.Entry == 2 })
	}
	held := func(s *State) {
		s.AgentWaiters = []AgentWaiter{{Generation: s.Generation, Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Since: 280, Episode: 9,
			Start: Owe{Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Phase: Reviewing}}}
	}
	owesEntryTwo := func(s *State) {
		s.Owed = append(slices.Clone(s.Owed), Owed{Effect: 9, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 2})
	}
	for _, c := range []struct {
		name    string
		changes []func(*State)
		entry   int64
		decides bool
	}{
		{name: "the rerun's start held for its agent, the review names entry 1", changes: []func(*State){withoutRunTwo, held}, entry: 1},
		{name: "entry 2 owed and not raised, the review names entry 1", changes: []func(*State){withoutRunTwo, owesEntryTwo}, entry: 1},
		{name: "control: entry 2 raised and delivered, the review names it", entry: 2, decides: true},
		{name: "control: entry 2 raised and its start not yet told delivered, the review names it", changes: []func(*State){owesEntryTwo},
			entry: 2, decides: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := abRerunOwed()
			for _, change := range c.changes {
				start = with(start, change)
			}
			vote := abAppApproves(23, "h2", c.entry)
			vote.Submitted = 400
			assertReviewChangesNothing(t, start, vote)
			report := reviewerCompletion(VerdictPass)
			report.Entry = c.entry
			got, effects := Step(start, NewReport(400, report))
			if approved := got.PullRequest.Approval.Yes; approved != c.decides || !c.decides && !slices.Equal(got.Tasks[0].Reruns, []int64{4}) {
				t.Errorf("completion of entry %d left approval %+v, reruns %v, effects %v; want approval yes=%v and rerun [4] when held",
					c.entry, got.PullRequest.Approval, got.Tasks[0].Reruns, effectKinds(effects), c.decides)
			}
		})
	}
}

func TestAReviewRerunCannotApproveAnUnboundReplacement(t *testing.T) {
	t.Parallel()
	for _, number := range []int64{8, 7} {
		start := with(abRerunOwed(), func(s *State) {
			a := &s.Tasks[0]
			a.PullRepo, a.PullNumber, a.MergePull = "o/r", number, 7
			s.PullRequest.Number, s.Runs[len(s.Runs)-1].PullRequest = number, number
		})
		report := reviewerCompletion(VerdictPass)
		report.Entry = 2
		got, effects := Step(start, NewReport(400, report))
		if number == 7 {
			if refusalOf(effects) != "" || got.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) || len(got.Tasks[0].Reruns) != 0 {
				t.Errorf("completion on bound pull request #7: approval %+v, reruns %v, effects %v", got.PullRequest.Approval, got.Tasks[0].Reruns, effectKinds(effects))
			}
		} else if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "REVIEW_PULL_REQUEST_MOVED" ||
			got.PullRequest.Approval.Yes || !slices.Equal(got.Tasks[0].Reruns, []int64{4}) || rrSpent(got, report.Key) {
			t.Errorf("completion on unbound pull request #8: approval %+v, reruns %v, effects %+v; want unspent refusal and rerun kept",
				got.PullRequest.Approval, got.Tasks[0].Reruns, effects)
		}
	}
}

func TestReviewRerunHeldAtItsMergeNeedsACurrentCompletion(t *testing.T) {
	t.Parallel()
	heldTask := func(s *State) { s.Tasks[0].State = TaskHeld }
	withoutRunTwo := func(s *State) {
		s.Runs = slices.DeleteFunc(slices.Clone(s.Runs), func(r Run) bool { return r.Place == 4 && r.Role == Reviewer && r.Entry == 2 })
	}
	heldStart := func(s *State) {
		s.AgentWaiters = []AgentWaiter{{Generation: s.Generation, Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Since: 280, Episode: 9,
			Start: Owe{Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Phase: Reviewing}}}
	}
	owesEntryTwo := func(s *State) {
		s.Owed = append(slices.Clone(s.Owed), Owed{Effect: 9, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: 2})
	}
	for _, c := range []struct {
		name      string
		changes   []func(*State)
		entry     int64
		completes bool
	}{
		{name: "held at its merge, the review names no entry", changes: []func(*State){heldTask}},
		{name: "held at its merge, the rerun's start held for its agent, the review names entry 1",
			changes: []func(*State){heldTask, withoutRunTwo, heldStart}, entry: 1},
		{name: "held at its merge, entry 2 owed and not raised, the review names entry 1",
			changes: []func(*State){heldTask, withoutRunTwo, owesEntryTwo}, entry: 1},
		{name: "control: held at its merge, entry 2 raised and delivered", changes: []func(*State){heldTask},
			entry: 2, completes: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := abRerunOwed()
			for _, change := range c.changes {
				start = with(start, change)
			}
			vote := abAppApproves(23, "h2", c.entry)
			vote.Submitted = 400
			assertReviewChangesNothing(t, start, vote)
			report := reviewerCompletion(VerdictPass)
			report.Entry = c.entry
			held, effects := Step(start, NewReport(400, report))
			if held.PullRequest.Approval.Yes || !slices.Equal(held.Tasks[0].Reruns, []int64{4}) {
				t.Fatalf("completion while held changed approval or reruns: %+v, %v; effects %v",
					held.PullRequest.Approval, held.Tasks[0].Reruns, effectKinds(effects))
			}
			released := with(start, func(s *State) { s.Tasks[0].State = TaskRunning })
			got, effects := Step(released, NewReport(410, report))
			if got.PullRequest.Approval.Yes != c.completes || c.completes && (len(got.Tasks[0].Reruns) != 0 || !rrEndsAt(effects, 4)) ||
				!c.completes && (!slices.Equal(got.Tasks[0].Reruns, []int64{4}) || rrEndsAt(effects, 4)) {
				t.Errorf("completion of entry %d after release: approval %+v, reruns %v, effects %v; want pass=%v",
					c.entry, got.PullRequest.Approval, got.Tasks[0].Reruns, effectKinds(effects), c.completes)
			}
		})
	}
}

// abCheck also checks the merger is never newly told to merge while its work is stale.
func abCheck(t *testing.T, c abCase, got State, effects []Effect) {
	t.Helper()
	v := abViewOf(got, effects)
	if !reflect.DeepEqual(v, c.want) {
		t.Errorf("after the event:\n%swant:\n%sthis case catches: %s", abShow(v), abShow(c.want), c.control)
	}
	merges := v.Approval.Yes && len(v.Reruns) == 0
	for _, e := range v.Effects {
		if strings.HasPrefix(e.Message.Body, abMergeWords) && (!merges || e.Message.Body != abMerge(v.Head)) {
			t.Errorf("the merger was told to merge where the approval reads yes=%v at head %q with reruns %v: %s",
				v.Approval.Yes, v.Head, v.Reruns, e.Message.Body)
		}
	}
	if v.MergerTold != c.start.PullRequest.MergerTold && strings.HasPrefix(v.MergerTold, "merge@") &&
		(!merges || v.MergerTold != "merge@"+v.Head) {
		t.Errorf("the merger's mark is %q where the approval reads yes=%v at head %q with reruns %v",
			v.MergerTold, v.Approval.Yes, v.Head, v.Reruns)
	}
}

func abYes(head string) PullRequest {
	return pull(func(pr *PullRequest) {
		pr.Head, pr.Base, pr.MergerTold = head, abBase, "merge@"+head
		pr.Approval = Approval{Yes: true, Head: head}
	})
}

// GitHub's snapshot omits fields only the core writes.
func abGitHub(head string) PullRequest {
	return pull(func(pr *PullRequest) { pr.Head, pr.Base = head, abBase })
}

// The merger's in-flight run makes it possible to observe the instruction to hold or merge.
func abAtMerge(pr PullRequest) State {
	return with(atRetro(), func(s *State) {
		s.Tasks[0].At = 6
		s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
		s.PullRequest = pr
		if pr.Approval.Yes {
			row := completedReviewRow(VerdictPass, DecisionApproved)
			row.Commit, row.Decision.Head = pr.Approval.Head, pr.Approval.Head
			s.Rows[3] = row
		}
	})
}

// abRerunOwed starts at the reviewer after a head move and the tester's rerun pass.
func abRerunOwed() State {
	return with(abAtMerge(abYes("h2")), func(s *State) {
		s.PullRequest.Approval = Approval{}
		s.PullRequest.ResetWhy, s.PullRequest.MergerTold = abWhyNewWork, "hold@h2"
		s.Tasks[0].Reruns = []int64{4}
		s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 2))
		s.Rows[3] = Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer}
		s.LastEffect = 3
	})
}

func abReview(s State, rv Review) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: s.PullRequest, Cause: CauseReview, Review: rv})
}

func abChange(pr PullRequest, cause string, newWork bool) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: pr, Tells: true, Cause: cause, NewWork: newWork})
}

func abAppApproves(id int64, head string, entry int64) Review {
	return Review{Repo: "o/r", Number: 7, ID: id, State: DecisionApproved, Head: head, Base: abBase,
		Author: "legion-review[bot]", ByApp: true, Claim: cReviewer, Entry: entry, Submitted: 250}
}

func abPerson(id int64, state, head string) Review {
	return Review{Repo: "o/r", Number: 7, ID: id, State: state, Head: head, Base: abBase, Author: "alice",
		CanWrite: true, Submitted: 250, Body: "fix the error path"}
}

func abMerger(id core.EffectID, body string) Effect {
	return Effect{ID: id, Kind: EffectRoleMessage, Message: Message{To: cMerger, Role: Merger, Body: body}}
}

func abReadsNo(why string) string {
	return "Do not merge pull request o/r#7 now: its approval reads no (" + why +
		"); a review that approves the head sets it to yes."
}

func abMerge(head string) string { return abMergeWords + head + ": merge that head only." }

func abCases() []abCase {
	atMerge := abAtMerge(abYes("h2"))
	atMergeH3 := abAtMerge(abYes("h2"))
	atMergeH3.PullRequest.Head, atMergeH3.PullRequest.MergerTold = "h3", "merge@h3"
	atReview := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.Base = abBase }))
	atReviewApproved := with(reviewing(ReviewDecision{}, abGitHub("h2")), func(s *State) {
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
	})
	// The merger returned task a to its implementer (a conflict it could not resolve): the approval
	// still reads yes, the merger was told merge@h2 before the return.
	returned := atImplementing(abYes("h2"))
	rerun := abRerunOwed()
	newReview := with(atReviewApproved, func(s *State) {
		s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 2))
	})
	changes := reviewerCompletion(VerdictFail)
	changes.Entry = 2
	approvalWithRerun := with(rerun, func(s *State) {
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
	})
	rebased := abGitHub("h2")
	rebased.Base = "release"
	pushed, back := abGitHub("h3"), abGitHub("h2")
	review := reviewerCompletion(VerdictPass)
	review.Key, review.Entry = "reviewer-rerun-h2", 2
	appReview := abAppApproves(22, "h2", 2)
	appReview.Submitted = 400
	rerunHeld := abView{Head: "h2", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "hold@h2", Reruns: []int64{4}}
	appNoEntry, appEarlier := appReview, appReview
	appNoEntry.Entry, appEarlier.Entry = 0, 1
	replacement := with(atMerge, func(s *State) {
		s.Tasks[0].PullRepo, s.Tasks[0].PullNumber, s.Tasks[0].MergePull = "o/r", 7, 6
		s.Tasks[0].MergePullHead = "h2"
	})
	yes := Approval{Yes: true, Head: "h2"}
	return []abCase{{
		name:    "a_completion_approving_the_head_sets_yes",
		start:   atReview,
		event:   NewReport(200, reviewerCompletion(VerdictPass)),
		want:    abView{Approval: yes, Head: "h2", Base: abBase},
		control: "a completion approving the task's head sets its approval to yes",
	}, {
		name:    "github_dismissal_does_not_reset_a_standing_round",
		start:   atReviewApproved,
		event:   abReview(atReviewApproved, abPerson(21, ReviewDismissed, "h2")),
		want:    abView{Approval: yes, Head: "h2", Base: abBase},
		control: "a dismissed GitHub review cannot reset the approval during the round",
	}, {
		name:    "github_dismissal_does_not_reset_at_merge",
		start:   atMerge,
		event:   abReview(atMerge, abPerson(21, ReviewDismissed, "h2")),
		want:    abView{Approval: yes, Head: "h2", Base: abBase, MergerTold: "merge@h2"},
		control: "a dismissed GitHub review cannot reset the approval or schedule a rerun",
	}, {
		name:    "github_changes_requested_do_not_reset_a_standing_round",
		start:   atReviewApproved,
		event:   abReview(atReviewApproved, abPerson(22, DecisionChangesRequested, "h2")),
		want:    abView{Approval: yes, Head: "h2", Base: abBase},
		control: "a GitHub rejection cannot reset the approval during the round",
	}, {
		name:    "github_changes_requested_do_not_reset_at_merge",
		start:   atMerge,
		event:   abReview(atMerge, abPerson(22, DecisionChangesRequested, "h2")),
		want:    abView{Approval: yes, Head: "h2", Base: abBase, MergerTold: "merge@h2"},
		control: "a GitHub rejection cannot reset the approval or return the task from its merge",
	}, {
		name:    "a_changes_completion_resets_a_standing_approval",
		start:   newReview,
		event:   NewReport(250, changes),
		want:    abView{Head: "h2", Base: abBase, ResetWhy: "the reviewer requested changes"},
		control: "a changes completion from the claimed review run clears the approval",
	}, {
		name:    "d_a_change_of_base_keeps_yes",
		start:   atMerge,
		event:   abChange(rebased, "edited", false),
		want:    abView{Approval: yes, Head: "h2", Base: "release", MergerTold: "merge@h2"},
		control: "a change of the base branch resets nothing (resetBy names no change of base)",
	}, {
		name:  "e_a_new_commit_that_is_no_merge_of_main_resets",
		start: atMerge,
		event: abChange(pushed, "synchronize", true),
		want: abView{Head: "h3", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "hold@h3", Reruns: []int64{3, 4},
			Effects: []Effect{abMerger(3, abReadsNo(abWhyNewWork))}},
		control: "a push whose new commit is no merge of main (newWork) sets the approval to no; the tester and the reviewer run again in place, and the merger holds (resetOn)",
	}, {
		name:  "f_a_merge_of_main_keeps_yes",
		start: atMerge,
		event: abChange(pushed, "synchronize", false),
		want: abView{Approval: yes, Head: "h3", Base: abBase, MergerTold: "merge@h3",
			Effects: []Effect{abMerger(1, abMerge("h3"))}},
		control: "a push whose new commits are merges of main keeps the approval, and the merger is told to merge the new head (changeOn, tellMerger)",
	}, {
		name:    "f2_a_force_push_to_the_approved_head_keeps_yes",
		start:   atMergeH3,
		event:   abChange(back, "synchronize", true),
		want:    abView{Approval: yes, Head: "h2", Base: abBase, MergerTold: "merge@h2", Effects: []Effect{abMerger(1, abMerge("h2"))}},
		control: "the approval stands at the exact head the step read without a forward chain back from h3",
	}, {
		name:    "h_the_implementing_gate_keeps_the_approval_across_a_merge_of_main",
		start:   returned,
		event:   abChange(pushed, "", false),
		want:    abView{Approval: yes, Head: "h3", Base: abBase, MergerTold: "merge@h2"},
		control: "the implementing gate's own event keeps the fields the core alone writes, as the engine's pull request carries none (pullRequestEvent)",
	}, {
		name:    "h2_the_implementing_gate_resets_on_new_work",
		start:   returned,
		event:   abChange(pushed, "", true),
		want:    abView{Head: "h3", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "merge@h2"},
		control: "the implementing gate's own event resets on a new commit that is no merge of main, and owes no rerun: the task comes back through its review (pullRequestEvent)",
	}, {
		name:  "i1_merge_told_with_yes_and_no_rerun",
		start: rerun,
		event: NewReport(400, review),
		want: abView{Approval: yes, Head: "h2", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "merge@h2",
			Effects: []Effect{abMerger(5, abMerge("h2"))}},
		control: "the reviewer's approving completion ends the last rerun before the merger is told to merge",
	}, {
		name:    "i2_a_github_approval_cannot_finish_a_rerun",
		start:   rerun,
		event:   abReview(rerun, abPerson(23, DecisionApproved, "h2")),
		want:    rerunHeld,
		control: "the same head on a GitHub approval cannot complete the rerun or release the merger",
	}, {
		name:  "i3_an_approval_does_not_allow_merge_with_a_rerun_owed",
		start: approvalWithRerun,
		event: abChange(abGitHub("h4"), "synchronize", false),
		want: abView{Approval: yes, Head: "h4", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "hold@h4", Reruns: []int64{4},
			Effects: []Effect{abMerger(4, "Do not merge pull request o/r#7 now: a step whose pass went stale runs again.")}},
		control: "the base merge carries approval but the merger must still hold until the rerun passes",
	}, {
		name:    "i4_an_app_review_without_an_entry_cannot_finish_a_rerun",
		start:   rerun,
		event:   abReview(rerun, appNoEntry),
		want:    rerunHeld,
		control: "an App review without an entry cannot complete the rerun or release the merger",
	}, {
		name:    "i5_an_app_review_of_an_earlier_entry_cannot_finish_a_rerun",
		start:   rerun,
		event:   abReview(rerun, appEarlier),
		want:    rerunHeld,
		control: "an App review of the earlier entry cannot complete the rerun or release the merger",
	}, {
		name:    "i6_an_app_review_of_the_current_entry_cannot_finish_a_rerun",
		start:   rerun,
		event:   abReview(rerun, appReview),
		want:    rerunHeld,
		control: "only an approving completion of the current run releases the merger",
	}, {
		name:    "a_github_review_does_not_reset_a_replacement",
		start:   replacement,
		event:   abReview(replacement, appReview),
		want:    abView{Approval: yes, Head: "h2", Base: abBase, MergerTold: "merge@h2"},
		control: "observing a GitHub review must not bind, reset or start stale steps on a replacement",
	}}
}
