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
			!strings.Contains(got, "`merged_pull_request`") {
			t.Fatalf("the merger is sent %q for the task %q of phase %q, want the task and then its rules before a merge", got, d.Task, d.Phase)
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
	const stored = "retained-task-marker"
	const head = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
	standard := workerTaskGuidance + phaseWaitGuidance + firstCommitGuidance + outsideJobGuidance
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		role   claim.Role
		retro  RetroRun
		launch *claim.TaskLaunch
		want   string
	}{
		{name: "implementation", at: phase.Implementing, role: claim.RoleImplementer, want: standard},
		{name: "custom step", at: phase.Step, role: "package-worker", want: standard},
		{name: "retained test", at: phase.Testing, role: claim.RoleTester, want: standard + neutralCleanupGuidance + testCleanupGuidance},
		{name: "retained review", at: phase.Reviewing, role: claim.RoleReviewer, want: standard + neutralCleanupGuidance},
		{name: "launch-bound test", at: phase.Testing, role: claim.RoleTester,
			launch: &claim.TaskLaunch{Issue: "LEGION-208", Task: "test", Attempt: "attempt-1"}},
		{name: "launch-bound review", at: phase.Reviewing, role: claim.RoleReviewer,
			launch: &claim.TaskLaunch{Issue: "LEGION-208", Task: "review", Attempt: "attempt-1"}},
		{name: "retro beside the merge", role: claim.RoleImplementer, retro: 3, want: workerTaskGuidance},
		{name: "operator task", role: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Delivery{Task: stored, Phase: tc.at, RetroRun: tc.retro, PhaseAssignment: tc.at != "", TaskLaunch: tc.launch}
			want := stored + tc.want
			if tc.role == claim.RoleReviewer && tc.launch == nil {
				round := reviewround.RoundSentence(head)
				d.Task += round
				d.RoundNamed = true
				want += reviewround.Contract("", false) + round
			}
			got, _ := d.message(Claim{Role: tc.role, Issue: "LEGION-208"}, false)
			if got != want {
				t.Fatalf("sent %q, want %q", got, want)
			}
		})
	}
	news := Delivery{Task: stored, Phase: phase.Implementing, Entry: 1, NewsOnly: true}
	if got, _ := news.message(Claim{Role: claim.RoleImplementer}, false); got != stored {
		t.Fatalf("news without a step assignment got step instructions: %q", got)
	}
}
