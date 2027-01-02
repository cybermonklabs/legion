package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

// cifdMalformed are ids no repository names: a digit short or over either width, upper case, a
// non-hex letter, and a whole id with a trailing newline.
func cifdMalformed() []string {
	return []string{
		strings.Repeat("e", 39), strings.Repeat("e", 41), strings.Repeat("e", 63), strings.Repeat("e", 65),
		strings.Repeat("E", 40), strings.Repeat("E", 64), strings.Repeat("g", 64), strings.Repeat("e", 64) + "\n",
	}
}

const cifdNoIncremental = "Do not pass a preceding revision to `\"$(which legion)\" review-read diff`; this launch has no proved incremental comparison."

func cifdRepeatReviewBrief(base, head, mergeBase, previous string) string {
	var text strings.Builder
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-209"}
	attempt := dispatch.WorkflowAttempt{Previous: "earlier-run", TaskKey: "default/review", Definition: dispatch.WorkflowTask{Role: "reviewer"}}
	writePrecedingTaskReview(&text, snapshot, attempt, report.Confirmation{
		ReviewComparison: &report.ReviewComparison{
			Repository: "acme/widgets", RepositoryID: 47, PullRequest: 17, State: "proved",
			Base: base, Head: head, MergeBase: mergeBase,
			PreviousReceipt: "confirmed-receipt", Previous: previous, PreviousAncestor: new(true),
		},
		PrecedingReview: &report.Receipt{Issue: snapshot.Issue, ID: "confirmed-receipt", Run: "earlier-run", Launch: 1,
			Facts: report.Facts{Commit: previous, Summary: "Rework the cancellation path."}},
	})
	return text.String()
}

func TestCommitIDFormsRepeatReviewBriefNamesTheWholePreviousHead(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			base, head, mergeBase, previous := strings.Repeat("b", width), strings.Repeat("c", width), strings.Repeat("d", width), strings.Repeat("a", width)
			got := cifdRepeatReviewBrief(base, head, mergeBase, previous)
			for _, want := range []string{
				"Preceding review report confirmed-receipt (attempt earlier-run, launch 1) at revision " + previous + ".\n\n",
				"\n\nFor this repeat review, run `\"$(which legion)\" review-read diff " + previous + "`.",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("the repeat review brief omits %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, cifdNoIncremental) {
				t.Errorf("the brief refuses a proved %d-digit comparison:\n%s", width, got)
			}
		})
	}
}

func TestCommitIDFormsRepeatReviewBriefRefusesAnUnprovedPreviousHead(t *testing.T) {
	t.Parallel()
	b40, c40, d40 := strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	b64, c64, d64 := strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	type range4 struct{ name, base, head, mergeBase, previous string }
	cases := []range4{
		{"base 40, head and merge base 64", b40, c64, d64, strings.Repeat("a", 64)},
		{"base and head 64, merge base 40", b64, c64, d40, strings.Repeat("a", 64)},
		{"base 64, head and merge base 40", b64, c40, d40, strings.Repeat("a", 40)},
		{"all-zero previous of 40", b40, c40, d40, strings.Repeat("0", 40)},
		{"all-zero previous of 64", b64, c64, d64, strings.Repeat("0", 64)},
	}
	for _, bad := range cifdMalformed() {
		cases = append(cases, range4{fmt.Sprintf("previous %q", bad), b64, c64, d64, bad}, range4{fmt.Sprintf("previous %q at 40", bad), b40, c40, d40, bad})
	}
	for _, tc := range cases {
		got := cifdRepeatReviewBrief(tc.base, tc.head, tc.mergeBase, tc.previous)
		if !strings.Contains(got, "\n\n"+cifdNoIncremental) || strings.Contains(got, "run `\"$(which legion)\" review-read diff") {
			t.Errorf("%s: the brief = %q; want the refusal and no diff command", tc.name, got)
		}
	}
}

func TestCommitIDFormsTaskLaunchBriefNamesTheWholeRevisionAndBase(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			head, base := strings.Repeat("a", width), strings.Repeat("b", width)
			got, err := renderTaskLaunchBrief(dispatch.WorkflowSnapshot{Issue: "LEGION-209"},
				dispatch.WorkflowAttempt{ID: "a1", TaskKey: "default/review", Definition: dispatch.WorkflowTask{Role: "reviewer"}},
				store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: "LEGION-209", Task: "review", Attempt: "a1", Launch: 1}},
				report.Confirmation{Placement: &report.Placement{Repository: "acme/widgets", Revision: head, PullRequest: 17}, ReviewBase: base}, taskTextOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"\n\nUse acme/widgets at revision " + head + ".\n\n",
				"\n\nUse " + base + " as the base commit for this review.\n\n",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("the launch brief omits %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestAttestingImplementerUsesTheSharedCheckerReport(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	snapshot := dispatch.WorkflowSnapshot{Issue: "WORK-1", Attempts: []dispatch.WorkflowAttempt{
		{ID: "build-a", Task: "a"}, {ID: "build-b", Task: "b"},
	}}
	attempt := dispatch.WorkflowAttempt{ID: "a1", TaskKey: "default/check",
		Definition: dispatch.WorkflowTask{Role: "implementer", Type: "implementation", Attests: []string{"a", "b"}},
		Inputs:     []dispatch.WorkflowInput{{Attempt: "build-a", Attests: true}, {Attempt: "build-b", Attests: true}},
	}
	launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: snapshot.Issue, Task: "check", Attempt: attempt.ID, Launch: 1}}
	confirmed := report.Confirmation{Placement: &report.Placement{Repository: "acme/widgets", Revision: head, PullRequest: 17}}
	brief, err := renderTaskLaunchBrief(snapshot, attempt, launch, confirmed, taskTextOptions{TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	_, example, found := strings.Cut(brief, "\n{\n")
	body, _, ended := strings.Cut(example, "\n}\nREPORT")
	if !found || !ended || strings.Count(brief, "dispatch report --body") != 1 {
		t.Fatalf("the brief does not show exactly one report command with a JSON example:\n%s", brief)
	}
	var facts report.Facts
	if err := json.Unmarshal([]byte("{"+body+"}"), &facts); err != nil {
		t.Fatal(err)
	}
	if facts.Commit != head || facts.Verdict != "pass" || facts.Body == "" || facts.PullRequest != nil ||
		strings.Contains(brief, "Push first") || !strings.Contains(brief, "`failed_tasks`") ||
		!strings.Contains(brief, "`a`, `b`") {
		t.Fatalf("the report does not ask for a check at the assigned revision:\n%s", brief)
	}
	ordinary, err := renderTaskLaunchBrief(snapshot, attempt, launch, confirmed, taskTextOptions{})
	if err != nil || !strings.Contains(ordinary, `"phase":"reviewing"`) {
		t.Fatalf("ordinary task loses its reviewing handoff: %s (%v)", ordinary, err)
	}
}

func TestTaskLaunchBriefBindsTheGitHubReviewActionToItsPullAndHead(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name, role, roleType, block, revision string
		pull                                  int
		repositoryID, pullID                  int64
		comment                               bool
		want, forbidden                       string
	}{
		{name: "default approval", role: "reviewer", pull: 17, revision: head, repositoryID: 100, pullID: 200, want: "`APPROVE`"},
		{name: "custom review comment", role: "critic", roleType: "review", pull: 17, revision: head, repositoryID: 100, pullID: 200, comment: true, want: "`COMMENT`", forbidden: "`APPROVE`"},
		{name: "standalone review", role: "reviewer", revision: head},
		{name: "test with a pull request", role: "tester", pull: 17, revision: head, repositoryID: 100, pullID: 200},
		{name: "generated production check", role: "reviewer", block: "generated/production/17", pull: 17, revision: head, repositoryID: 100, pullID: 200},
		{name: "missing head", role: "reviewer", pull: 17, repositoryID: 100, pullID: 200},
		{name: "missing repository ID", role: "reviewer", pull: 17, revision: head, pullID: 200},
		{name: "missing pull ID", role: "reviewer", pull: 17, revision: head, repositoryID: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			brief, err := renderTaskLaunchBrief(dispatch.WorkflowSnapshot{Issue: "LEGION-209"},
				dispatch.WorkflowAttempt{ID: "a1", TaskKey: "default/review", Definition: dispatch.WorkflowTask{Role: tc.role, Type: tc.roleType, BlockID: tc.block}},
				store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: "LEGION-209", Task: "review", Attempt: "a1", Launch: 1}},
				report.Confirmation{Placement: &report.Placement{Repository: "acme/widgets", Revision: tc.revision, PullRequest: tc.pull, RepositoryID: tc.repositoryID, PullID: tc.pullID}}, taskTextOptions{CommentReviews: tc.comment})
			if err != nil {
				t.Fatal(err)
			}
			const route = "`gh api repos/acme/widgets/pulls/17/reviews`"
			if tc.want == "" {
				if strings.Contains(brief, route) || strings.Contains(brief, "`APPROVE`") || strings.Contains(brief, "`COMMENT`") {
					t.Fatalf("a task without an assigned GitHub review got a review action: %s", brief)
				}
				return
			}
			for _, want := range []string{route, tc.want, "`commit_id` to `" + head + "`", "`base.repo.id` is `100`", "pull request `id` is `200`"} {
				if !strings.Contains(brief, want) {
					t.Errorf("the review brief omits %q:\n%s", want, brief)
				}
			}
			if (tc.forbidden != "" && strings.Contains(brief, tc.forbidden)) || strings.Contains(brief, "`REQUEST_CHANGES`") == tc.comment {
				t.Fatalf("the review brief admits the wrong GitHub event: %s", brief)
			}
		})
	}
}

func TestCommitIDFormsPreparedCommitTakesEitherWholeWidth(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]bool{
		strings.Repeat("a", 40): true, strings.Repeat("b", 64): true,
		strings.Repeat("0", 40): false, strings.Repeat("0", 64): false, "": false,
	} {
		if got := preparedCommit(id); got != want {
			t.Errorf("preparedCommit(%q) = %t, want %t", id, got, want)
		}
	}
	for _, bad := range cifdMalformed() {
		if preparedCommit(bad) {
			t.Errorf("preparedCommit(%q) = true, want false", bad)
		}
	}
	const issue, repo, branch = "LEGION-208", "acme/widgets", "legion/LEGION-208-d"
	check := func(head string) dispatch.PreparedPullCheck {
		return dispatch.PreparedPullCheck{Repository: repo, Branch: branch, Number: 47, Head: head, Task: "d"}
	}
	answer := func(head string) dispatch.PreparedPullAnswer {
		return dispatch.PreparedPullAnswer{Reason: "prepared", PreparedPlacementSupported: true,
			Pull: &dispatch.PreparedPull{Repository: "Acme/Widgets", Number: 47, Branch: branch, Head: head}}
	}
	for _, width := range []int{40, 64} {
		head := strings.Repeat("c", width)
		for _, saved := range []string{"", head} {
			pull, err := verifiedPreparedPull(issue, check(saved), answer(head))
			if err != nil || pull.Head != head || pull.Repository != repo || pull.Number != 47 {
				t.Errorf("a prepared pull at %d digits (saved head %q) = %+v, %v; want it whole", width, saved, pull, err)
			}
		}
	}
	const wrongHead = "prepare retained task d of LEGION-208: wrong_head"
	refused := [][2]string{
		{strings.Repeat("c", 40), strings.Repeat("c", 64)},
		{strings.Repeat("c", 64), strings.Repeat("c", 40)},
		{"", strings.Repeat("0", 40)},
		{"", strings.Repeat("0", 64)},
	}
	for _, bad := range cifdMalformed() {
		refused = append(refused, [2]string{"", bad})
	}
	for _, pair := range refused {
		if pull, err := verifiedPreparedPull(issue, check(pair[0]), answer(pair[1])); err == nil || err.Error() != wrongHead {
			t.Errorf("saved head %q, answered head %q = %+v, %v; want %q", pair[0], pair[1], pull, err, wrongHead)
		}
	}
}

// The prepared take basis keeps a saved joined head, its joined inputs and the open pull's head whole
// at either width; a saved head of the other width is another head.
func TestCommitIDFormsPreparedCheckKeepsTheWholeSavedAndOpenHead(t *testing.T) {
	t.Parallel()
	const issue, repo, branch = "LEGION-208", "acme/widgets", "port-review"
	renames, err := ghrepo.NewRenames(nil)
	if err != nil {
		t.Fatal(err)
	}
	repos := newRepositories("LEGION", renames)
	check := func(t *testing.T, joined, input, open string) (dispatch.PreparedPullCheck, error) {
		t.Helper()
		var basis preparedImportBasis
		head, err := json.Marshal(open)
		if err != nil {
			t.Fatal(err)
		}
		raw := `{"issue":{"repo":"acme/widgets"},"pull_requests":[{"repo":"acme/widgets","number":48,"branch":"port-review","generation":1,"state":"open","head_sha":` +
			string(head) + `}]}`
		if err := json.Unmarshal([]byte(raw), &basis); err != nil {
			t.Fatal(err)
		}
		task := retainedAncestryTask{ID: "d", Generation: 1, JoinAttempt: 1, Branch: branch, JoinedHead: joined}
		if input != "" {
			task.JoinedInputs = map[string]string{"a": input}
		}
		return basis.preparedCheck(issue, task, repos)
	}
	for _, width := range []int{40, 64} {
		head, input := strings.Repeat("c", width), strings.Repeat("f", width)
		for _, joined := range []string{"", head} {
			got, err := check(t, joined, input, head)
			if err != nil || got.Head != head || got.Number != 48 || got.Repository != repo || got.Inputs["a"] != input {
				t.Errorf("a %d-digit take basis (saved head %q) = %+v, %v; want the open #48 at %s whole", width, joined, got, err, head)
			}
		}
	}
	refuse := func(reason string) string { return "prepare retained task d of LEGION-208: " + reason }
	type basisCase struct{ name, joined, input, open, want string }
	cases := []basisCase{
		{"saved 40, open 64", strings.Repeat("c", 40), "", strings.Repeat("c", 64), refuse("wrong_head")},
		{"saved 64, open 40", strings.Repeat("c", 64), "", strings.Repeat("c", 40), refuse("wrong_head")},
	}
	for _, bad := range append(cifdMalformed(), strings.Repeat("0", 40), strings.Repeat("0", 64)) {
		cases = append(cases,
			basisCase{fmt.Sprintf("saved head %q", bad), bad, "", strings.Repeat("c", 64), refuse("invalid_saved_pull")},
			basisCase{fmt.Sprintf("joined input %q", bad), "", bad, strings.Repeat("c", 64), refuse("legacy_inputs_contradictory")},
			basisCase{fmt.Sprintf("open head %q", bad), "", "", bad, refuse("invalid_saved_pull")})
	}
	for _, tc := range cases {
		if got, err := check(t, tc.joined, tc.input, tc.open); err == nil || err.Error() != tc.want {
			t.Errorf("%s: take basis = %+v, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestCommitIDFormsPreparedPlacementBindsTheWholeRevision(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	bind := func(revision string, pulls ...dispatch.WorkflowPull) report.Binding {
		t.Helper()
		attempt := dispatch.WorkflowAttempt{
			Definition:        dispatch.WorkflowTask{ID: "d", Repository: repo, PullRequest: 47},
			PreparedPlacement: &report.Placement{Repository: repo, PullRequest: 47, Revision: revision},
		}
		binding, err := taskLaunchBinding(dispatch.WorkflowSnapshot{Issue: "LEGION-208", PullRequests: pulls}, attempt,
			dispatch.WorkflowTaskSlot{}, store.SavedTaskLaunch{}, "reviewer")
		if err != nil {
			t.Fatal(err)
		}
		return binding
	}
	for _, width := range []int{40, 64} {
		head, other := strings.Repeat("b", width), strings.Repeat("b", 104-width)
		if got := bind(head); got.Revision != head || got.PullRequest != 47 {
			t.Errorf("a prepared placement at %d digits binds %+v, want its revision whole", width, got)
		}
		if got := bind(head, dispatch.WorkflowPull{Repository: repo, Number: 47, Head: head, State: "open"}); got.Revision != head {
			t.Errorf("a prepared placement at %d digits observed open at its head binds %q, want %s", width, got.Revision, head)
		}
		if got := bind(head, dispatch.WorkflowPull{Repository: repo, Number: 47, Head: other, State: "open"}); got.Revision != "" {
			t.Errorf("a prepared placement at %d digits observed at the %d-digit head %s binds %q, want no revision", width, len(other), other, got.Revision)
		}
	}
	for _, bad := range append(cifdMalformed(), strings.Repeat("0", 40), strings.Repeat("0", 64)) {
		if got := bind(bad); got.Revision != "" {
			t.Errorf("a prepared placement at %q binds revision %q, want none", bad, got.Revision)
		}
	}
}

func TestCommitIDFormsExactReviewLaunchKeepsOnlyABaseOfTheHeadsWidth(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const issue, repo = "S1-2", "acme/widgets"
	s := specs{
		stateDir: t.TempDir(), project: "s1", prompts: composer, hostWorkspaces: true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
	}
	token, err := claim.NewToken("s1", issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	worker := supervise.Claim{Token: token, Project: "s1", Issue: issue, Tree: issue, Role: claim.RoleReviewer}
	launch := func(t *testing.T, head, base string, confirmed bool) (reviewHead, reviewBase, envHead, envBase string) {
		t.Helper()
		task := taskLaunchSpec{
			Definition: dispatch.WorkflowTask{Role: string(claim.RoleReviewer)},
			Placement:  report.Placement{Repository: repo, Revision: head, PullRequest: 17},
			Snapshot: dispatch.WorkflowSnapshot{Issue: issue,
				PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 17, Head: head, Base: "main"}}},
		}
		if confirmed {
			task.ConfirmedReviewBase = &base
		} else {
			task.Snapshot.PullRequests[0].BaseCommit = base
		}
		spec, err := s.SpawnSpec(withTaskLaunch(t.Context(), task), worker)
		if err != nil {
			t.Fatal(err)
		}
		return spec.ReviewHead, spec.ReviewBase, spec.Env[workspace.ReviewHeadEnv], spec.Env[workspace.ReviewBaseEnv]
	}
	for _, confirmed := range []bool{true, false} {
		t.Run(fmt.Sprintf("confirmed base %t", confirmed), func(t *testing.T) {
			for _, width := range []int{40, 64} {
				head, base := strings.Repeat("a", width), strings.Repeat("b", width)
				if rh, rb, eh, eb := launch(t, head, base, confirmed); rh != head || rb != base || eh != head || eb != base {
					t.Errorf("a %d-digit exact launch = head %q base %q (environment %q, %q); want %s and %s whole", width, rh, rb, eh, eb, head, base)
				}
			}
			type pair struct{ head, base string }
			refused := []pair{
				{strings.Repeat("a", 64), strings.Repeat("b", 40)},
				{strings.Repeat("a", 40), strings.Repeat("b", 64)},
			}
			for _, bad := range cifdMalformed() {
				refused = append(refused, pair{strings.Repeat("a", 64), bad}, pair{strings.Repeat("a", 40), bad})
			}
			for _, p := range refused {
				if rh, rb, eh, eb := launch(t, p.head, p.base, confirmed); rh != p.head || rb != "" || eh != p.head || eb != "" {
					t.Errorf("head %q with base %q = head %q base %q (environment %q, %q); want the head and no base", p.head, p.base, rh, rb, eh, eb)
				}
			}
			// An all-zero base is a whole id of its width: the 64-digit one is kept as the 40-digit one is.
			_, zero40, _, _ := launch(t, strings.Repeat("a", 40), strings.Repeat("0", 40), confirmed)
			_, zero64, _, _ := launch(t, strings.Repeat("a", 64), strings.Repeat("0", 64), confirmed)
			if zero40 != strings.Repeat("0", 40) || zero64 != strings.Repeat("0", 64) {
				t.Errorf("all-zero bases kept as %q and %q; want each width kept as the other is", zero40, zero64)
			}
		})
	}
}
