package workflow

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The yes/no approval of a task's own pull request (INFRA-3570 spec v117, R13 and design row 13, with
// the owner's answer to D7, dispatch://INFRA-3570/ask/cb294037-57aa-43bd-97f9-3c472cba0679; the Lean
// copy's Approval, resetBy, resetOn, resetApproval, startApproval, changeOn, pullRequestEvent and
// tellMerger): a review that approves the head of the task's pull request sets it to yes; a new commit
// that is no merge of main, a dismissal and a request for changes set it to no when they happen; a
// change of base and a merge of main reset nothing; the merger is told to merge a head only while the
// approval reads yes and no stale step runs again.
//
// Each case is one event through Step on a concrete state. It compares abView, the part of the next
// state and of the effects the rule reads, so a case fails on the rule and not on the rest of the
// round, which S3's own tests cover.

const abBase = "main"

// The reasons resetBy gives, as the merger and each stale step are told them.
const (
	abWhyDismissed = "a review was dismissed"
	abWhyChanges   = "a request for changes"
	abWhyNewWork   = "a new commit that is no merge of main: a change of the task's work, a rebase or a force-push"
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

func TestApprovalKeepsOnlyItsHeadsMergeWaitMarks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head, mergeState, wantToldHead string
		dismiss                              bool
	}{
		{name: "newer_head_without_a_read", head: "h3"},
		{name: "same_head", head: "h2", mergeState: "behind", wantToldHead: "h2"},
		{name: "same_head_after_dismissal", head: "h2", mergeState: "behind", wantToldHead: "h2", dismiss: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			findings := []StuckTold{{State: "draft"}, {State: "behind"}}
			history := []string{"undecided@h2"}
			s := reviewing(ReviewDecision{
				State: DecisionApproved, Head: "h2", Review: 21, Entry: 1,
				ToldHead: "h2", ToldState: "behind", Told: findings, Stuck: history,
			}, pull(func(pr *PullRequest) {
				pr.Head, pr.MergeState, pr.Checks = tc.head, tc.mergeState, "unit success"
				pr.Approval = Approval{Yes: tc.head == "h2"}
			}))
			if tc.dismiss {
				s, _ = Step(s, abReview(s, Review{Repo: "o/r", Number: 7, ID: 21, State: ReviewDismissed}))
				if d := s.Rows[3].Decision; d.Head != "" || d.ToldHead != "h2" {
					t.Fatalf("dismissal left decision %+v, want no approval and the h2 told mark", d)
				}
			}
			got, effects := Step(s, abReview(s, abAppApproves(22, tc.head, 1)))
			d := got.Rows[3].Decision
			if d.Review != 22 || d.Head != tc.head || !roundWaitsOnMergeState(d, got.PullRequest, true) {
				t.Fatalf("review 22 must leave the round waiting at %s; got %+v", tc.head, d)
			}
			wantState, wantFindings := "", []StuckTold(nil)
			if tc.wantToldHead != "" {
				wantState, wantFindings = "behind", findings
			}
			if d.ToldHead != tc.wantToldHead || d.ToldState != wantState || !reflect.DeepEqual(d.Told, wantFindings) {
				t.Errorf("approval of %s kept merge-state marks %q/%q %v; want %q/%q %v",
					tc.head, d.ToldHead, d.ToldState, d.Told, tc.wantToldHead, wantState, wantFindings)
			}
			if !reflect.DeepEqual(d.Stuck, history) {
				t.Errorf("approval of %s left round notice history %v; want %v", tc.head, d.Stuck, history)
			}
			for _, e := range effects {
				if e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck {
					t.Errorf("approval of %s repeated or invented a stuck notice: %+v", tc.head, e.Notice)
				}
			}
		})
	}
}

// abCheck compares the view of got and effects with c's, and holds every case to the merge rule: a
// merger newly told to merge, by a message or by a new mark, only where the approval reads yes and no
// stale step runs again, at the head it is told (A8; the design's theorem 1). A mark the step left as
// it was is no new tell: a return out of the merge leaves the old mark behind (case c).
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
		pr.Approval = Approval{Yes: true}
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

// abRerunOwed is case b's next state: at the merge, a dismissal reset the approval, the reviewer's
// step runs again in place on entry 2 with a fresh row, the merger told to hold at h2.
func abRerunOwed() State {
	return with(abAtMerge(abYes("h2")), func(s *State) {
		s.PullRequest.Approval.Yes = false
		s.PullRequest.ResetWhy, s.PullRequest.MergerTold = abWhyDismissed, "hold@h2"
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
// the implementing gate's own event), newWork saying whether the head pr carries brought a commit that
// is no merge of main.
func abChange(pr PullRequest, cause string, newWork bool) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: pr, Tells: true, Cause: cause, NewWork: newWork})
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

func abCases() []abCase {
	atMerge := abAtMerge(abYes("h2"))
	atMergeH3 := abAtMerge(abYes("h3"))
	atReview := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.Base = abBase }))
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
	yes := Approval{Yes: true}
	return []abCase{{
		name:    "a_an_approving_review_of_the_head_sets_yes",
		start:   atReview,
		event:   abReview(atReview, abAppApproves(21, "h2", 1)),
		want:    abView{Approval: yes, Head: "h2", Base: abBase},
		control: "the review that approves the head of the task's pull request sets the approval to yes (startApproval)",
	}, {
		name:  "b_a_dismissal_resets",
		start: atMerge,
		event: abReview(atMerge, abPerson(21, "dismissed", "h2")),
		want: abView{Head: "h2", Base: abBase, ResetWhy: abWhyDismissed, MergerTold: "hold@h2", Reruns: []int64{4},
			Effects: []Effect{abMerger(3, abReadsNo(abWhyDismissed))}},
		control: "a dismissal sets the approval to no; the reviewer's step runs again in place, and the merger holds (resetOn)",
	}, {
		name:    "c_a_request_for_changes_resets",
		start:   atMerge,
		event:   abReview(atMerge, abPerson(22, DecisionChangesRequested, "h2")),
		want:    abView{Head: "h2", Base: abBase, ResetWhy: abWhyChanges, MergerTold: "merge@h2"},
		control: "a request for changes at the merge sets the approval to no as it returns the task (startApproval)",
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
		name:  "f2_a_force_push_with_no_new_commit_keeps_yes",
		start: atMergeH3,
		event: abChange(back, "synchronize", false),
		want: abView{Approval: yes, Head: "h2", Base: abBase, MergerTold: "merge@h2",
			Effects: []Effect{abMerger(1, abMerge("h2"))}},
		control: "a force-push back to an earlier head brings no new commit, so it keeps the approval (only a force-push with new commits resets)",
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
		event: abReview(rerun, appAtRerun),
		want: abView{Approval: yes, Head: "h2", Base: abBase, ResetWhy: abWhyDismissed, MergerTold: "merge@h2",
			Effects: []Effect{abMerger(5, abMerge("h2"))}},
		control: "the reviewer's approval at its step's rerun sets yes, the rerun passes, and only then is the merger told merge (tellMerger)",
	}, {
		name:  "i2_no_merge_while_a_rerun_is_owed",
		start: rerun,
		event: abReview(rerun, abPerson(23, DecisionApproved, "h2")),
		want: abView{Approval: yes, Head: "h2", Base: abBase, ResetWhy: abWhyDismissed, MergerTold: "hold@h2",
			Reruns: []int64{4}},
		control: "a person's approval during the reviewer's rerun sets yes, but no merge is told while that rerun is owed (tellMerger)",
	}}
}
