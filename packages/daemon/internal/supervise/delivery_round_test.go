package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// The one place each prompt of a delivery is composed (Delivery.message) ends each task of the
// reviewer with the daemon's sentence of its review round, and puts the round's contract before
// it, naming the claim's launch head. A task that says it holds the sentence (RoundNamed), as each
// the workflow queues for the reviewer does, keeps its own; a task of the reviewer that does not
// say so is given it naming no commit, though its own text ends with words of the same shape: a
// task the release before queued, or an operator's. The relaunch's record, which is no task, gets
// the contract for the head the process was started again at, and no sentence. A task of another
// role is sent as it is, and a merger's task of merging, or of no phase, ends with its rules
// before a merge.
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
	} {
		if got, _ := d.message(Claim{Role: claim.RoleMerger, Issue: "LEGION-208"}, false); got != MergingTask(d.Task, "LEGION-208", false) || got == d.Task {
			t.Fatalf("the merger is sent %q for the task %q of phase %q, want the task and then its rules before a merge", got, d.Task, d.Phase)
		}
	}
}

// Each prompt follows the project's `review_on_github` it is composed under (Deps.CommentReviews):
// the reviewer's carries the round rules for that setting (reviewround.Contract) and not the
// other's, and the merger's ends with the rules before a merge for it (MergingTask), which differ
// between the two settings.
func TestTheDaemonsRulesFollowTheProjectsReviewOnGitHub(t *testing.T) {
	t.Parallel()
	const launched = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
	reviewer := Claim{Role: claim.RoleReviewer, Session: "ses-review", ReviewLaunchHead: launched}
	task := Delivery{ID: "outbox:1", Task: "Continue. Phase: reviewing."}
	merging := Delivery{ID: "outbox:2", Task: "Continue. Phase: merging.", Phase: phase.Merging}
	merger := Claim{Role: claim.RoleMerger, Issue: "LEGION-208"}
	if reviewround.Contract(launched, true) == reviewround.Contract(launched, false) ||
		MergingTask(merging.Task, "LEGION-208", true) == MergingTask(merging.Task, "LEGION-208", false) {
		t.Fatal("the rules are the same under comment and approve, so no prompt below can tell the settings apart")
	}
	for _, comment := range []bool{false, true} {
		review, _ := task.message(reviewer, comment)
		if !strings.Contains(review, reviewround.Contract(launched, comment)) || strings.Contains(review, reviewround.Contract(launched, !comment)) {
			t.Errorf("under comment=%t the reviewer is sent %q, want the round rules of that setting alone", comment, review)
		}
		if merge, _ := merging.message(merger, comment); merge != MergingTask(merging.Task, "LEGION-208", comment) {
			t.Errorf("under comment=%t the merger is sent %q, want the rules before a merge of that setting", comment, merge)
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
		{"review", phase.Reviewing, claim.RoleReviewer, 0, []string{"plan task thread", "neutral cleanup", "submit_review"}, []string{"sign_off"}},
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
