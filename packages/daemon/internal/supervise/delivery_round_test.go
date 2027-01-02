package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

func TestEachTaskOfTheReviewerIsSentEndingWithTheDaemonsSentence(t *testing.T) {
	t.Parallel()
	const (
		reviewed = "5ab0c1d2e3f405162738495a6b7c8d9e0f1a2b3c"
		launched = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
		body     = "Continue. Phase: reviewing. Reason: as requested."
	)
	task := body + reviewround.RoundSentence(reviewed)
	reviewer := Claim{Role: claim.RoleReviewer, Session: "ses-review", ReviewLaunchHead: launched}
	recorded := "\n\n" + reviewround.LaunchHeadLabel + ": " + launched + "."
	for _, tc := range []struct {
		name     string
		delivery Delivery
		begins   string
		sentence string
	}{
		{name: "a reviewer's task with no fact", delivery: Delivery{ID: "outbox:1", Task: task},
			begins: task, sentence: reviewround.RoundSentence("")},
		{name: "a reviewer's task that names its round", delivery: Delivery{ID: "outbox:2", Task: task, RoundNamed: true},
			begins: body, sentence: reviewround.RoundSentence(reviewed)},
		{name: "an operator's task to the reviewer", delivery: Delivery{ID: "OPERATORID", Task: "look again"},
			begins: "look again", sentence: reviewround.RoundSentence("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := tc.delivery.message(reviewer, false)
			if want := tc.begins + reviewround.Contract(launched, false) + recorded + tc.sentence; got != want {
				t.Fatalf("the reviewer is sent %q, want %q: its task, the contract for its head, its head, then the round's sentence", got, want)
			}
		})
	}
	relaunch := Delivery{ID: relaunchTaskID(), Task: "the record"}
	if got, _ := relaunch.message(reviewer, false); got != "the record"+reviewround.Contract(launched, false)+recorded {
		t.Fatalf("the reviewer's relaunch record is sent %q, want the record, then the contract for the head it was started again at, then that head", got)
	}
	architect := Claim{Role: claim.RoleArchitect, Issue: "LEGION-208", ReviewLaunchHead: launched}
	for _, notice := range []Delivery{
		{ID: "outbox:owner", Task: "Inspect the plan's next task."},
		{ID: relaunchTaskID(), Task: "Resume the issue owner."},
	} {
		if got, _ := notice.message(architect, false); got != notice.Task {
			t.Fatalf("the issue owner received %q after a review, want %q", got, notice.Task)
		}
	}
	for _, tc := range []struct {
		name     string
		role     claim.Role
		delivery Delivery
	}{
		{name: "another role's task", role: claim.RoleImplementer, delivery: Delivery{ID: "outbox:3", Task: task, Phase: phase.Implementing}},
		{name: "a merger's task of another phase", role: claim.RoleMerger, delivery: Delivery{ID: "outbox:4", Task: task, Phase: phase.Verifying}},
		{name: "the relaunch's record to the merger", role: claim.RoleMerger, delivery: Delivery{ID: relaunchTaskID(), Task: "the record"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := tc.delivery.message(Claim{Role: tc.role, Issue: "LEGION-208"}, false); got != tc.delivery.Task {
				t.Fatalf("the %s is sent %q, want its task as it stands", tc.role, got)
			}
		})
	}
	for _, d := range []Delivery{
		{ID: "outbox:5", Task: "Continue. Phase: merging.", Phase: phase.Merging},
		{ID: "outbox:6", Task: "A wake of no phase."},
		{ID: "outbox:7", Task: "Merge the assigned pull request.", Phase: phase.Merging,
			TaskLaunch: &claim.TaskLaunch{Issue: "LEGION-208", Task: "merge", Attempt: "attempt-1"}},
	} {
		if got, _ := d.message(Claim{Role: claim.RoleMerger, Issue: "LEGION-208"}, false); !strings.HasPrefix(got, d.Task+"\n\n") ||
			!strings.Contains(got, "`Legion merge order`") {
			t.Fatalf("the merger is sent %q for the task %q of phase %q, want the task and then its rules before a merge", got, d.Task, d.Phase)
		}
	}
}

// The daemon refuses a completion that names a merged pull request (MERGE_REPORT_RETIRED), so no
// merge notice names that form. A retained merger reports nothing of a confirmed merge, because
// Dispatch records the delivery. A bound merger reports it in the form the bound handler reads: the
// pull request of its report with the merge commit. Control: the notices as they were before this
// test, which named `merged_pull_request` for both mergers and no `merge_commit`, fail it.
func TestAMergerIsToldOnlyAMergeReportThatLegionTakes(t *testing.T) {
	t.Parallel()
	merger := Claim{Role: claim.RoleMerger, Issue: "LEGION-208"}
	for _, tc := range []struct {
		name  string
		d     Delivery
		bound bool
	}{
		{"a retained merge phase", Delivery{ID: "outbox:5", Task: "Continue. Phase: merging.", Phase: phase.Merging}, false},
		{"a wake of no phase", Delivery{ID: "outbox:6", Task: "A wake of no phase."}, false},
		{"a bound merge task", Delivery{ID: "outbox:7", Task: "Merge the assigned pull request.", Phase: phase.Merging,
			TaskLaunch: &claim.TaskLaunch{Issue: "LEGION-208", Task: "merge", Attempt: "attempt-1"}}, true},
	} {
		for _, comment := range []bool{false, true} {
			got, _ := tc.d.message(merger, comment)
			if strings.Contains(got, "merged_pull_request") {
				t.Errorf("%s (comment %t): the merger is told of `merged_pull_request`, a form the daemon refuses: %q", tc.name, comment, got)
			}
			if strings.Contains(got, "`merge_commit`") != tc.bound {
				t.Errorf("%s (comment %t): the merger is told of `merge_commit` %t, want %t: only a bound merger reports the merge: %q",
					tc.name, comment, !tc.bound, tc.bound, got)
			}
		}
	}
}

func TestTheDaemonsRulesFollowTheProjectsReviewOnGitHub(t *testing.T) {
	t.Parallel()
	const launched = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
	reviewer := Claim{Role: claim.RoleReviewer, Session: "ses-review", ReviewLaunchHead: launched}
	task := Delivery{ID: "outbox:1", Task: "Continue. Phase: reviewing."}
	merging := Delivery{ID: "outbox:2", Task: "Continue. Phase: merging.", Phase: phase.Merging}
	merger := Claim{Role: claim.RoleMerger, Issue: "LEGION-208"}
	approve := reviewround.Contract(launched, false)
	if approve == "" || reviewround.Contract(launched, true) != "" {
		t.Fatal("the reviewer contract must be present only in approve mode")
	}
	for _, comment := range []bool{false, true} {
		review, _ := task.message(reviewer, comment)
		if strings.Contains(review, approve) == comment {
			t.Errorf("under comment=%t the reviewer is sent %q, want approve rules present only in approve mode", comment, review)
		}
		if !strings.Contains(review, reviewround.LaunchHeadLabel+": "+launched+".") {
			t.Errorf("under comment=%t the reviewer is sent %q without its recorded head", comment, review)
		}
		merge, _ := merging.message(merger, comment)
		if freshReview := strings.Contains(merge, "ask the reviewer for a fresh review"); freshReview == comment {
			t.Errorf("under comment=%t the merger is sent %q, want fresh-review instructions only in approve mode", comment, merge)
		}
	}
}

func TestPreviouslyStoredTasksReceiveOnlyTheirCurrentStepInstructions(t *testing.T) {
	t.Parallel()
	const stored = "Stored task. Preserve this reason and handoff."
	const head = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		role  claim.Role
		retro RetroRun
		want  []string
		not   []string
	}{
		{"implementation", phase.Implementing, claim.RoleImplementer, 0, []string{"plan task thread", "declare_wait", "Fetch the task branch", "job link and failure line"}, []string{"neutral cleanup", "sign_off"}},
		{"custom step", phase.Step, "package-worker", 0, []string{"plan task thread", "declare_wait", "Fetch the task branch"}, []string{"neutral cleanup", "sign_off"}},
		{"test", phase.Testing, claim.RoleTester, 0, []string{"plan task thread", "neutral cleanup", "negative control"}, []string{"submit_review", "sign_off"}},
		// F6 contract: review ops removed (INFRA-3570 review-ops-Removed changelog)
		{"review", phase.Reviewing, claim.RoleReviewer, 0, []string{"plan task thread", "neutral cleanup", "gh api repos/<o>/<r>/pulls/<n>/reviews"}, []string{"sign_off"}},
		{"retro beside the merge", "", claim.RoleImplementer, 3, []string{"plan task thread", "1,000"}, []string{"declare_wait", "Fetch the task branch", "sign_off"}},
		{"operator task", "", claim.RoleImplementer, 0, nil, []string{"plan task thread", "declare_wait", "Fetch the task branch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Delivery{Task: stored, Phase: tc.at, RetroRun: tc.retro, PhaseAssignment: tc.at != ""}
			if tc.role == claim.RoleReviewer {
				d.Task += reviewround.RoundSentence(head)
				d.RoundNamed = true
			}
			got, _ := d.message(Claim{Role: tc.role, Issue: "LEGION-208"}, false)
			if !strings.HasPrefix(got, stored) {
				t.Fatalf("lost the stored task: %q", got)
			}
			for _, want := range tc.want {
				if strings.Count(got, want) != 1 {
					t.Errorf("expected one occurrence of %q: %s", want, got)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Errorf("instruction for another step, %q: %s", not, got)
				}
			}
			if tc.role == claim.RoleReviewer && !strings.HasSuffix(got, reviewround.RoundSentence(head)) {
				t.Errorf("review task lost its final recorded range: %s", got)
			}
		})
	}
	news := Delivery{Task: stored, Phase: phase.Implementing, Entry: 1, NewsOnly: true}
	if got, _ := news.message(Claim{Role: claim.RoleImplementer}, false); got != stored {
		t.Fatalf("news without a step assignment got step instructions: %q", got)
	}
}
