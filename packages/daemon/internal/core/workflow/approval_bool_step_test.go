package workflow

import (
	"cmp"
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

// The reasons resetBy and readHead give, as the merger and each stale step are told them.
const (
	abWhyDismissed = "a review was dismissed"
	abWhyChanges   = "a request for changes"
	abWhyNewWork   = "the head changed without a forward merge of main"
	abWhyUnread    = "the head changed, and no read of Dispatch carried an approval to it"
	abMergeWords   = "The approval of pull request o/r#7 reads yes at head "
)

// abView is what the rule reads after one event: the approval, the head and base, why the approval last
// reset, the merger's mark, task a's reruns (nil for none), and each role message to the merger, in
// the order the step emitted them.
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

// abShow writes v one field and one effect a line.
func abShow(v abView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  approval yes=%v head=%q base=%q resetWhy=%q mergerTold=%q reruns=%v\n", v.Approval.Yes, v.Head, v.Base,
		v.ResetWhy, v.MergerTold, v.Reruns)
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
			abCheck(t, c, got, effects)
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

// A task that stood at its merge before the upgrade holds no saved approval. A move of its own pull
// request from the head its reviewer's decision approved gives it that approval at the prior head,
// which Dispatch's answer then carries to the new head or resets (readHead); with no answer yet the
// approval waits and the merger holds. A move no approved head reads (no decision, a decision of
// another head, a line with no review step) is new work as an unread move: the stale steps, testing
// ones among them, run again.
func TestAMergeWithoutAStoredApprovalCanStillProceed(t *testing.T) {
	t.Parallel()
	carries, newWork := true, false
	for _, tc := range []struct {
		name         string
		decisionHead string
		noReviewer   bool
		answer       *bool
		wantYes      bool
		wantStatus   string
		wantReruns   []int64
	}{
		{name: "Dispatch carries the move from the recorded approved head", decisionHead: "h2", answer: &carries, wantYes: true, wantStatus: "merge@h3"},
		{name: "no answer yet of the move from the recorded approved head", decisionHead: "h2", wantYes: true, wantStatus: "hold@h3"},
		{name: "Dispatch answers new work from the recorded approved head", decisionHead: "h2", answer: &newWork, wantStatus: "hold@h3", wantReruns: []int64{3, 4}},
		{name: "a move without a recorded approval", answer: &carries, wantStatus: "hold@h3", wantReruns: []int64{3, 4}},
		{name: "a move from a head the review did not approve", decisionHead: "h1", answer: &carries, wantStatus: "hold@h3", wantReruns: []int64{3, 4}},
		{name: "a move without a review step", noReviewer: true, answer: &carries, wantStatus: "hold@h3", wantReruns: []int64{3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := abAtMerge(abGitHub("h2"))
			before.Rows[3].Decision = ReviewDecision{}
			if tc.decisionHead != "" {
				before.Rows[3].Decision = ReviewDecision{State: DecisionApproved, Head: tc.decisionHead}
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
			if tc.answer != nil {
				before = abAnswered(before, cmp.Or(tc.decisionHead, "h2"), "h3", *tc.answer)
			}

			got, effects := Step(before, abChange(abGitHub("h3"), "synchronize"))
			v := abViewOf(got, effects)
			if v.Head != "h3" || v.Approval.Yes != tc.wantYes || v.MergerTold != tc.wantStatus || !slices.Equal(v.Reruns, tc.wantReruns) {
				t.Fatalf("head %q, approval yes=%v, merger told %q, reruns %v; want h3, yes=%v, %q and %v",
					v.Head, v.Approval.Yes, v.MergerTold, v.Reruns, tc.wantYes, tc.wantStatus, tc.wantReruns)
			}
			if len(tc.wantReruns) != 0 && !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == tc.wantReruns[0]
			}) {
				t.Fatalf("the first stale step %d has no start: %+v", tc.wantReruns[0], effects)
			}
			asked := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectReadForward && e.Forward.From == "h2" })
			if wantAsked := tc.wantYes && tc.wantStatus == "hold@h3"; asked != wantAsked {
				t.Fatalf("the read of whether only merges of main lead from h2 asked=%v, want %v: %+v", asked, wantAsked, effects)
			}
		})
	}
}

func TestOnlyAWriterCanReturnWorkFromAStandingReview(t *testing.T) {
	t.Parallel()
	for _, canWrite := range []bool{true, false} {
		before := reviewing(ReviewDecision{}, abGitHub("h2"))
		review := abPerson(22, DecisionChangesRequested, "h2")
		review.CanWrite = canWrite
		after, _ := Step(before, abReview(before, review))
		want := Reviewing
		if canWrite {
			want = Implementing
		}
		if got := standing(after.Tasks[0]); got != want || after.PullRequest.Approval.Yes {
			t.Errorf("canWrite=%v: task at %s, approval yes=%v; want %s and no approval", canWrite, got, after.PullRequest.Approval.Yes, want)
		}
	}
}

func TestALinkedDismissalDuringReviewTakesBackOnlyTheMatchingDecision(t *testing.T) {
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
	got, _ := Step(start, abReview(start, review))
	if d := got.Linked[0].Decision; d.State != "" || d.Review != 0 {
		t.Errorf("the dismissed linked review still decides: %+v", d)
	}
	if d := got.Linked[1].Decision; !reflect.DeepEqual(d, start.Linked[1].Decision) {
		t.Errorf("the dismissal changed the other linked decision to %+v", d)
	}
	if d := got.Rows[3].Decision; !reflect.DeepEqual(d, own) || got.PullRequest.Approval != start.PullRequest.Approval {
		t.Errorf("the linked dismissal changed the own decision or approval: %+v, %+v", d, got.PullRequest.Approval)
	}
}

// A push during the review round, Dispatch's answer of it already held: a push back to an earlier head
// Dispatch answers is no merge of main resets the approval, and the round cannot end on it; a merge of
// main Dispatch carries keeps it, and GitHub's clean merge state ends the round.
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
			before := reviewing(ReviewDecision{State: DecisionApproved, Head: "h2", Review: 21}, pull(func(pr *PullRequest) {
				pr.Base, pr.MergeState, pr.Approval = abBase, "", Approval{Yes: true, Head: "h2"}
			}))
			before.Rows[3] = reviewedRow(DecisionApproved, "h2")
			before = abAnswered(before, "h2", tc.head, !tc.newWork)
			pr := abGitHub(tc.head)
			pr.MergeState = ""
			waiting, _ := Step(before, abChange(pr, "synchronize"))
			pr.MergeState = MergeStateClean
			got, _ := Step(waiting, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CauseMergeState}))
			if got.Tasks[0].At != tc.wantAt || got.PullRequest.Approval.Yes == tc.newWork {
				t.Fatalf("at %s: task at %d, approval yes=%v; want place %d and approval yes=%v",
					tc.head, got.Tasks[0].At, got.PullRequest.Approval.Yes, tc.wantAt, !tc.newWork)
			}
		})
	}
}

// A push during the review round before Dispatch answers it: the kept approval of h2 reaches h3 only
// on Dispatch's answer (readHead), so GitHub's clean merge state ends no round and tells nobody it
// is stuck while the read is asked; the answer, an event of its own (CauseForwardRead), then ends the
// round where only merges of main lead from h2 to h3, and resets the approval where a commit that is
// no merge of main does. The fault it catches: a kept approval that stands at a new head before any
// answer, the second decider of the move that the core's own compare of commits was.
func TestARoundWaitsForDispatchsAnswerOfAMovedHead(t *testing.T) {
	t.Parallel()
	for _, carries := range []bool{true, false} {
		t.Run(fmt.Sprintf("carries=%t", carries), func(t *testing.T) {
			t.Parallel()
			before := reviewing(ReviewDecision{State: DecisionApproved, Head: "h2", Review: 21}, pull(func(pr *PullRequest) {
				pr.Base, pr.MergeState, pr.Approval = abBase, "", Approval{Yes: true, Head: "h2"}
			}))
			before.Rows[3] = reviewedRow(DecisionApproved, "h2")
			before = with(before, func(s *State) {
				a := &s.Tasks[0]
				a.PullState, a.PullHead, a.PullRepo, a.PullNumber = PullRequestOpen, "h3", "o/r", 7
			})
			pr := abGitHub("h3")
			pr.MergeState = ""
			waiting, effects := Step(before, abChange(pr, "synchronize"))
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectReadForward && e.Forward == (ReadForward{Task: "a", From: "h2", To: "h3"})
			}) {
				t.Fatalf("the push asked no read of whether only merges of main lead from h2 to h3: %v", effectKinds(effects))
			}
			pr.MergeState = MergeStateClean
			clean, effects := Step(waiting, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CauseMergeState}))
			if clean.Tasks[0].At != 4 || !clean.PullRequest.Approval.Yes || clean.PullRequest.ResetWhy != "" {
				t.Fatalf("before Dispatch answers: task at %d, approval %+v, resetWhy %q; want it at its review, the approval kept and not reset",
					clean.Tasks[0].At, clean.PullRequest.Approval, clean.PullRequest.ResetWhy)
			}
			if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRoleMessage || e.Kind == EffectPost }) {
				t.Fatalf("the round told someone something before Dispatch answered: %v", effectKinds(effects))
			}
			answered := abAnswered(clean, "h2", "h3", carries)
			got, _ := Step(answered, NewPullRequest(500, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CauseForwardRead}))
			wantAt, wantApproval := int64(5), Approval{Yes: true, Head: "h2"}
			if !carries {
				wantAt, wantApproval = 4, Approval{}
			}
			if got.Tasks[0].At != wantAt || got.PullRequest.Approval != wantApproval {
				t.Fatalf("after Dispatch answered carries=%t: task at %d, approval %+v; want place %d and approval %+v",
					carries, got.Tasks[0].At, got.PullRequest.Approval, wantAt, wantApproval)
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
			before.Rows[3] = reviewedRow("", "")
			before.Rows[3].Commit = tc.reviewed
			before.Rows[3].Report = fmt.Sprintf(`{"head":%q}`, tc.reviewed)
			first, _ := Step(before, abReview(before, abPerson(21, DecisionApproved, "h2")))
			if first.Tasks[0].At != 4 || first.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) {
				t.Fatalf("the first approval moved the round or did not approve h2: place %d, approval %+v", first.Tasks[0].At, first.PullRequest.Approval)
			}
			pr := abGitHub("h3")
			pr.MergeState = ""
			forward, _ := Step(abAnswered(first, "h2", "h3", true), abChange(pr, "synchronize"))
			reviewed, _ := Step(forward, abReview(forward, abPerson(22, DecisionApproved, tc.reviewed)))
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
			before := abAnswered(abAtMerge(abYes("h2")), "h2", "h3", true)
			forward, _ := Step(before, abChange(abGitHub("h3"), "synchronize"))
			if !forward.PullRequest.Approval.Yes || forward.PullRequest.MergerTold != "merge@h3" {
				t.Fatalf("forward-merge control lost approval: %+v", forward.PullRequest)
			}
			if !tc.keep {
				forward = abAnswered(forward, "h2", tc.head, false)
			}
			got, effects := Step(forward, abChange(abGitHub(tc.head), "synchronize"))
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

// A review App review of the reviewer's rerun at the merge decides the rerun only when it names the
// entry of the rerun's own run. While the rerun's start waits for its busy agent, or a later entry is
// owed whose run is not raised yet, the highest run at the reviewer's place is the run before the
// rerun, so a fresh review of the same head that names that run's entry 1 decides nothing. The
// loader clears the task's own wait for a held rerun and keeps it as an agent waiter, so reviewOn's
// WaitAgent guard does not see it. The controls name the rerun's own entry 2, raised: once with its
// start delivered, and once with its start owed and not yet told delivered, the state oweRerun
// leaves (an owe and its run of the same entry).
func TestAnAppReviewOfAHeldOrLaterOwedRerunNamesTheRerunsOwnEntry(t *testing.T) {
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
			review := abAppApproves(23, "h2", c.entry)
			review.Submitted = 400
			got, _ := Step(start, abReview(start, review))
			if approved := got.PullRequest.Approval.Yes; approved != c.decides || !c.decides && !slices.Equal(got.Tasks[0].Reruns, []int64{4}) {
				t.Errorf("after the App review naming entry %d the approval reads %+v and the reruns are %v; want the approval set %v and, where it is not, the rerun [4] still owed",
					c.entry, got.PullRequest.Approval, got.Tasks[0].Reruns, c.decides)
			}
		})
	}
}

// The same entry fence holds for a task held at its merge (final review of #11469 at 08819779, M3):
// roundEvent still hands the review of its held round to reviewOn (roundHeld), so an App review of
// the reviewer's rerun that names no entry, or the run before the rerun's while the rerun's start
// waits for its agent or a later entry is owed and not raised, decides nothing there either: the
// approval stays no and the rerun [4] stays owed, so the release cannot pass it. The control is the
// held task's review naming the rerun's own entry 2, raised and delivered, which decides; the running
// task's cases above (and TestStepApprovalBool's i3 and i4) are the controls of the fence itself.
func TestAnAppReviewOfARerunHeldAtItsMergeNamesTheRerunsOwnEntry(t *testing.T) {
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
		name    string
		changes []func(*State)
		entry   int64
		decides bool
	}{
		{name: "held at its merge, the review names no entry", changes: []func(*State){heldTask}},
		{name: "held at its merge, the rerun's start held for its agent, the review names entry 1",
			changes: []func(*State){heldTask, withoutRunTwo, heldStart}, entry: 1},
		{name: "held at its merge, entry 2 owed and not raised, the review names entry 1",
			changes: []func(*State){heldTask, withoutRunTwo, owesEntryTwo}, entry: 1},
		{name: "control: held at its merge, entry 2 raised and delivered, the review names it", changes: []func(*State){heldTask},
			entry: 2, decides: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := abRerunOwed()
			for _, change := range c.changes {
				start = with(start, change)
			}
			review := abAppApproves(23, "h2", c.entry)
			review.Submitted = 400
			got, _ := Step(start, abReview(start, review))
			if approved := got.PullRequest.Approval.Yes; approved != c.decides || !slices.Equal(got.Tasks[0].Reruns, []int64{4}) {
				t.Errorf("after the App review naming entry %d of the held task the approval reads %+v and the reruns are %v; want the approval set %v and the rerun [4] still owed",
					c.entry, got.PullRequest.Approval, got.Tasks[0].Reruns, c.decides)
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

// abYes is the task's own pull request o/r#7 on main, open and clean at head, its approval reading yes,
// the merger told to merge that head.
func abYes(head string) PullRequest {
	return pull(func(pr *PullRequest) {
		pr.Head, pr.Base, pr.MergerTold = head, abBase, "merge@"+head
		pr.Approval = Approval{Yes: true, Head: head}
	})
}

// abGitHub is the task's own pull request o/r#7 on main at head as the engine reads it from GitHub: no
// field the core alone writes (approval, resetWhy, mergerTold, seenAt, seenId).
func abGitHub(head string) PullRequest {
	return pull(func(pr *PullRequest) { pr.Head, pr.Base = head, abBase })
}

// abAtMerge is task a at its merge (place 6), the merger's run of entry 1 given, the reviewer's row
// approving h2 by GitHub's review 21, and the task's own pull request pr.
func abAtMerge(pr PullRequest) State {
	return with(atRetro(), func(s *State) {
		s.Tasks[0].At = 6
		s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
		s.Rows[3].Decision.Review = 21
		s.PullRequest = pr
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

// abReview is the widened pull_request event of review rv on task a's own pull request, which the
// event carries as s holds it.
func abReview(s State, rv Review) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: s.PullRequest, Cause: CauseReview, Review: rv})
}

// abChange is the pull_request event of a change of task a's own pull request to pr, by cause ("" for
// the implementing gate's own event). Whether a moved head merges main is Dispatch's answer, which
// the state holds (abAnswered), never the event.
func abChange(pr PullRequest, cause string) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: pr, Tells: true, Cause: cause})
}

// abAnswered is s with task a holding Dispatch's answer to the read of whether only merges of main
// lead from from to to on its own pull request (Task.Forward).
func abAnswered(s State, from, to string, carries bool) State {
	return with(s, func(s *State) { s.Tasks[0].Forward = Forward{From: from, To: to, Carries: carries} })
}

// abAppApproves is the review App's approval of head for the reviewer's claim and entry, GitHub's
// review id, submitted at 250.
func abAppApproves(id int64, head string, entry int64) Review {
	return Review{Repo: "o/r", Number: 7, ID: id, State: DecisionApproved, Head: head, Base: abBase,
		Author: "legion-review[bot]", ByApp: true, Claim: cReviewer, Entry: entry, Submitted: 250}
}

// abPerson is alice's review of head in state, GitHub's review id, with write access, submitted at
// 250.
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

// abWaits is the merger's hold while the approval of from waits for Dispatch's answer of the move to to.
func abWaits(from, to string) string {
	return "Do not merge pull request o/r#7 now: its approval of head " + from + " reaches head " + to +
		" only once Dispatch answers that only merges of main lead from " + from + " to " + to + "."
}

func abCases() []abCase {
	atMerge := abAtMerge(abYes("h2"))
	atMergeH3 := abAtMerge(abYes("h2"))
	atMergeH3.PullRequest.Head, atMergeH3.PullRequest.MergerTold = "h3", "merge@h3"
	atReview := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.Base = abBase }))
	atReviewApproved := reviewing(ReviewDecision{State: DecisionApproved, Head: "h2", Review: 21, Person: true}, abGitHub("h2"))
	atReviewApproved.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
	// The merger returned task a to its implementer (a conflict it could not resolve): the approval
	// still reads yes, the merger was told merge@h2 before the return.
	returned := atImplementing(abYes("h2"))
	rerun := abRerunOwed()
	// A change event carries the pull request as the engine reads it from GitHub, with no field the
	// core alone writes: the core keeps those from its state.
	rebased := abGitHub("h2")
	rebased.Base = "release"
	pushed, back := abGitHub("h3"), abGitHub("h2")
	appAtRerun := abAppApproves(22, "h2", 2)
	appAtRerun.Submitted = 400
	// The same App review as appAtRerun naming no entry, as a claim that served no task of the rerun
	// submits it or a replay of such a submission carries it, and naming entry 1, the run before the
	// rerun's.
	appNoEntry, appEarlier := appAtRerun, appAtRerun
	appNoEntry.Entry, appEarlier.Entry = 0, 1
	rerunHeld := abView{Head: "h2", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "hold@h2", Reruns: []int64{4}}
	yes := Approval{Yes: true, Head: "h2"}
	return []abCase{{
		name:    "a_an_approving_review_of_the_head_sets_yes",
		start:   atReview,
		event:   abReview(atReview, abAppApproves(21, "h2", 1)),
		want:    abView{Approval: yes, Head: "h2", Base: abBase},
		control: "the review that approves the head of the task's pull request sets the approval to yes (startApproval)",
	}, {
		name:    "b_a_dismissal_in_a_standing_round_resets",
		start:   atReviewApproved,
		event:   abReview(atReviewApproved, abPerson(21, ReviewDismissed, "h2")),
		want:    abView{Head: "h2", Base: abBase, ResetWhy: abWhyDismissed},
		control: "a dismissal resets an approval during the round but owes no out-of-line start",
	}, {
		name:    "c_a_request_for_changes_in_a_standing_round_resets",
		start:   atReviewApproved,
		event:   abReview(atReviewApproved, abPerson(22, DecisionChangesRequested, "h2")),
		want:    abView{Head: "h2", Base: abBase, ResetWhy: abWhyChanges},
		control: "a request for changes in a standing round resets the approval",
	}, {
		name:    "d_a_change_of_base_keeps_yes",
		start:   atMerge,
		event:   abChange(rebased, "edited"),
		want:    abView{Approval: yes, Head: "h2", Base: "release", MergerTold: "merge@h2"},
		control: "a change of the base branch resets nothing (resetBy names no change of base)",
	}, {
		name:  "e_a_new_commit_that_is_no_merge_of_main_resets",
		start: abAnswered(atMerge, "h2", "h3", false),
		event: abChange(pushed, "synchronize"),
		want: abView{Head: "h3", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "hold@h3", Reruns: []int64{3, 4},
			Effects: []Effect{abMerger(3, abReadsNo(abWhyNewWork))}},
		control: "a push Dispatch answers holds a commit that is no merge of main sets the approval to no; the tester and the reviewer run again in place, and the merger holds (readHead, resetOn)",
	}, {
		name:  "f_a_merge_of_main_keeps_yes",
		start: abAnswered(atMerge, "h2", "h3", true),
		event: abChange(pushed, "synchronize"),
		want: abView{Approval: yes, Head: "h3", Base: abBase, MergerTold: "merge@h3",
			Effects: []Effect{abMerger(1, abMerge("h3"))}},
		control: "a push Dispatch answers holds only merges of main keeps the approval, and the merger is told to merge the new head (readHead, tellMerger)",
	}, {
		name:  "f1_a_move_with_no_answer_holds_the_merger",
		start: atMerge,
		event: abChange(pushed, "synchronize"),
		want: abView{Approval: yes, Head: "h3", Base: abBase, MergerTold: "hold@h3",
			Effects: []Effect{abMerger(2, abWaits("h2", "h3"))}},
		control: "a push no answer of Dispatch reads yet keeps the approval of h2 but does not carry it: the merger holds while the read is asked (readHead, approvalAt); the core's own compare of commits once told it to merge here",
	}, {
		name:    "f2_a_force_push_to_the_approved_head_keeps_yes",
		start:   atMergeH3,
		event:   abChange(back, "synchronize"),
		want:    abView{Approval: yes, Head: "h2", Base: abBase, MergerTold: "merge@h2", Effects: []Effect{abMerger(1, abMerge("h2"))}},
		control: "the approval stands at the exact head the step read without a forward chain back from h3",
	}, {
		name:    "h_the_implementing_gate_keeps_the_approval_across_a_merge_of_main",
		start:   abAnswered(returned, "h2", "h3", true),
		event:   abChange(pushed, ""),
		want:    abView{Approval: yes, Head: "h3", Base: abBase, MergerTold: "merge@h2"},
		control: "the implementing gate's own event keeps the fields the core alone writes, as the engine's pull request carries none (pullRequestEvent)",
	}, {
		name:    "h2_the_implementing_gate_resets_on_new_work",
		start:   abAnswered(returned, "h2", "h3", false),
		event:   abChange(pushed, ""),
		want:    abView{Head: "h3", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "merge@h2"},
		control: "the implementing gate's own event resets where Dispatch answers a commit that is no merge of main, and owes no rerun: the task comes back through its review (pullRequestEvent)",
	}, {
		name:  "i1_merge_told_with_yes_and_no_rerun",
		start: rerun,
		event: abReview(rerun, appAtRerun),
		want: abView{Approval: yes, Head: "h2", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "merge@h2",
			Effects: []Effect{abMerger(5, abMerge("h2"))}},
		control: "the reviewer's approval at its step's rerun sets yes, the rerun passes, and only then is the merger told merge (tellMerger)",
	}, {
		name:  "i2_no_merge_while_a_rerun_is_owed",
		start: rerun,
		event: abReview(rerun, abPerson(23, DecisionApproved, "h2")),
		want: abView{Approval: yes, Head: "h2", Base: abBase, ResetWhy: abWhyNewWork, MergerTold: "hold@h2",
			Reruns: []int64{4}},
		control: "a person's approval during the reviewer's rerun sets yes, but no merge is told while that rerun is owed (tellMerger)",
	}, {
		name:    "i3_an_app_review_of_no_entry_decides_no_rerun",
		start:   rerun,
		event:   abReview(rerun, appNoEntry),
		want:    rerunHeld,
		control: "an App review of the reviewer's rerun that names no entry decides nothing: it must name the rerun's own entry (reviewOn); i1 is the same review naming it",
	}, {
		name:    "i4_an_app_review_of_an_earlier_entry_decides_no_rerun",
		start:   rerun,
		event:   abReview(rerun, appEarlier),
		want:    rerunHeld,
		control: "an App review of the reviewer's rerun that names the entry of the run before it decides nothing (reviewOn's entry fence)",
	}}
}
