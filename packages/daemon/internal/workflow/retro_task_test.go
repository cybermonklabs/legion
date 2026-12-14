package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// stepsLines finds the lines of a task that name its plan task and that task's steps (texts.Standing
// Task and Steps), which every task of a run with plan rows carries: the task tests read them off
// the task of an earlier phase of the same run, so a retro's task is held to the lines the code
// writes for that run, not to a copy of their words.
func stepsLines(t *testing.T, task string) []string {
	t.Helper()
	var lines []string
	for _, line := range readTaskOf(t, task).lines {
		if strings.HasPrefix(line, "task: ") || strings.HasPrefix(line, "steps[") {
			lines = append(lines, line)
		}
	}
	return lines
}

// architectTopic is the role topic of issue's architect, which an agent publishes a finding to:
// the Envoy role topic prefix and the architect's claim token, as the daemon spells a role's
// topic everywhere it publishes one.
func architectTopic(t *testing.T, issue string) string {
	t.Helper()
	return notify.RoleTopicPrefix + treeRoleToken(t, issue, claim.RoleArchitect)
}

// taskTree runs the tree these tests read a retro task in: the root LEGION-208, its child
// LEGION-209 in implementing, and the grandchild LEGION-210 under LEGION-209, with its pull request
// numbered pr (none for 0), started and in implementing. LEGION-209's architect owns the grandchild,
// and LEGION-208's is the tree's root architect, so the two topics a task could name differ. It
// answers the lines of the grandchild's implementer task that name its task and steps.
func taskTree(t *testing.T, r *retroRig, pr int) []string {
	t.Helper()
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	r.member(t, "LEGION-210", "LEGION-209", phase.Admitted, pr)
	r.runTo(t, "LEGION-210", phase.Implementing)
	implementing := phaseStartsOf(superviseRowsOf(t, r.pool, "LEGION-210", "start"), phase.Implementing)
	if len(implementing) != 1 {
		t.Fatalf("starts of the grandchild's implementer = %+v, want the one of its implementing", implementing)
	}
	steps := stepsLines(t, implementing[0].Task)
	if len(steps) == 0 {
		t.Fatalf("the grandchild's implementer task names no steps: %q", implementing[0].Task)
	}
	return steps
}

// The task of a retro after a close (P11) opens as every retro task does, carries the task's steps
// as every task of its run does, names the pull request only where the issue has one, names
// `retro: after_close`, and sends a finding to the tree's root architect: it names the role topic
// of LEGION-208's architect, the root's, and never that of LEGION-209's, which owns the
// grandchild that closed.
func TestTheRetroTaskAfterACloseNamesTheRootArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pr   int
	}{
		{name: "with its pull request", pr: 44},
		{name: "with no pull request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			steps := taskTree(t, r, tc.pr)
			mark := lastOutboxID(t, r.pool)
			r.person(t, "LEGION-210", "done")

			start := assertOneRetroStart(t, r.pool, "LEGION-210", 3, mark)
			read := readTaskOf(t, start.Task)
			if root := architectTopic(t, "LEGION-208"); read.fields["findings_to"] != root {
				t.Fatalf("the retro task after the close names findings_to %q, want %s, the root architect's topic:\n%s", read.fields["findings_to"], root, start.Task)
			}
			if owner := architectTopic(t, "LEGION-209"); strings.Contains(start.Task, owner) {
				t.Fatalf("the retro task after the close names %s, the owning architect's topic, want the root's alone:\n%s", owner, start.Task)
			}
			if read.fields["retro"] != texts.RetroAfterClose {
				t.Fatalf("the retro task after the close names retro %q, want after_close:\n%s", read.fields["retro"], start.Task)
			}
			for _, line := range steps {
				if !slices.Contains(read.lines, line) {
					t.Fatalf("the retro task after the close lacks the run's line %q:\n%s", line, start.Task)
				}
			}
			if tc.pr != 0 && read.fields["pull_request"] != fmt.Sprintf("sjawhar/legion#%d", tc.pr) {
				t.Fatalf("the retro task after the close names pull_request %q, want sjawhar/legion#%d:\n%s", read.fields["pull_request"], tc.pr, start.Task)
			}
			if _, named := read.fields["pull_request"]; tc.pr == 0 && named {
				t.Fatalf("the retro task of an issue with no pull request names one:\n%s", start.Task)
			}
		})
	}
}

// The retro task of an open issue, whose pull request merged or is still open, is the ordinary
// retro's: it names its pull request and that pull request's state (pull_request_state), and no
// retro field and no findings_to, so it names neither architect's topic. Where such a retro's
// findings go is the implementer's prompt's step (roles/implementer.md), which the task does not
// repeat. Both tasks keep their phase, branch, the run's steps and the pull request's number.
func TestTheRetroTaskOfAnOpenIssueNamesItsPullRequestStateAndNoFindingsRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "its pull request merged", merged: true},
		{name: "its pull request open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			taskTree(t, r, 44)
			if tc.merged {
				r.apply("merged-44", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-44"})
				issueStandsIn(t, r.pool, "LEGION-210", phase.Implementing)
			}
			// The retro of this test is the retro phase of a run of today's line, whose tasks
			// from the mark on name its steps on that line, the tester's first among them.
			walksTodaysLine(t, r.pool, "LEGION-210", issueRecord(t, r.pool, "LEGION-210").Generation)
			r.walkTo(t, "LEGION-210", phase.Testing)
			steps := stepsLines(t, lastStart(t, r.pool, "LEGION-210", claim.RoleTester))
			if len(steps) == 0 {
				t.Fatal("the grandchild's tester task names no steps")
			}
			r.walkTo(t, "LEGION-210", phase.Retro)

			retro := phaseStartsOf(superviseRowsOf(t, r.pool, "LEGION-210", "start"), phase.Retro)
			if len(retro) != 1 {
				t.Fatalf("starts of the grandchild's retro = %+v, want one", retro)
			}
			task := retro[0].Task
			at := *issueRecord(t, r.pool, "LEGION-210")
			read := readTaskOf(t, task)
			if want := WorkingCopy(at, r.engine.cfg.WorkspaceDir).Facts().Branch; read.fields["kind"] != string(texts.PhaseAssignment) || read.fields["issue"] != at.Key ||
				read.fields["phase"] != string(phase.Retro) || read.fields["branch"] != want {
				t.Fatalf("the retro task names %v, want a phase assignment of %s in retro on branch %s", read.fields, at.Key, want)
			}
			for _, line := range steps {
				if !slices.Contains(read.lines, line) {
					t.Fatalf("the retro task lacks the run's line %q:\n%s", line, task)
				}
			}
			if got := read.fields["pull_request"]; got != "sjawhar/legion#44" {
				t.Fatalf("the retro task names pull_request %q, want sjawhar/legion#44:\n%s", got, task)
			}
			if owner := architectTopic(t, "LEGION-209"); strings.Contains(task, owner) {
				t.Fatalf("the retro task names %s, the owning architect's topic:\n%s", owner, task)
			}
			if root := architectTopic(t, "LEGION-208"); strings.Contains(task, root) {
				t.Fatalf("the open issue's retro task names %s, the root architect's topic:\n%s", root, task)
			}
			wantState := string(record.PullRequestOpen)
			if tc.merged {
				wantState = string(record.PullRequestMerged)
			}
			if read.fields["pull_request_state"] != wantState || read.fields["retro"] != "" || read.fields["findings_to"] != "" {
				t.Fatalf("the open issue's retro fields = %v, want pull_request_state %q, standard phase completion and no findings_to", read.fields, wantState)
			}
		})
	}
}

// A stacked merge cannot start a next change, so both retro paths address the root architect.
func TestAStackedRetroSendsItsFindingsToTheRootArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		base    string
		stacked bool
		// beside is a run on the line of the retro beside the merge, whose sign-off moves the issue
		// into merging and opens the retro there; a run of today's line moves into retro instead.
		beside bool
	}{
		{name: "retro phase after a stacked merge", base: "legion/LEGION-209", stacked: true},
		{name: "beside a stacked merge", base: "legion/LEGION-209", stacked: true, beside: true},
		{name: "merged into main", base: "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			taskTree(t, r, 44)
			signedOff := phase.Merging
			if !tc.beside {
				walksTodaysLine(t, r.pool, "LEGION-210", issueRecord(t, r.pool, "LEGION-210").Generation)
				signedOff = phase.Retro
			}
			r.walkTo(t, "LEGION-210", phase.Testing)
			r.apply("merged-44", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-44", Base: tc.base})
			if got := recordedPR(t, r.pool, "LEGION-210"); got.State != record.PullRequestMerged || got.MergedIntoIssueBase != tc.stacked {
				t.Fatalf("the grandchild's pull request after its merge into %s = %s, merged into another issue's branch %t; want merged, %t",
					tc.base, got.State, got.MergedIntoIssueBase, tc.stacked)
			}
			mark := lastOutboxID(t, r.pool)
			for _, step := range []struct {
				to      phase.Phase
				trigger TriggerKind
			}{{phase.Reviewing, TriggerTesterPassed}, {phase.Accepting, TriggerReviewApproved}, {signedOff, TriggerSignOff}} {
				move(t, r.pool, r.engine, "LEGION-210", step.trigger, record.TaskPlace{}, record.PhaseRow{})
				issueStandsIn(t, r.pool, "LEGION-210", step.to)
			}

			starts := supervisesSince(t, r.pool, "LEGION-210", mark)
			retro := phaseStartsOf(starts, phase.Retro)
			if tc.beside {
				retro = retroStartsOf(starts)
			}
			if len(retro) != 1 {
				t.Fatalf("starts of the grandchild's retro = %+v, want one", retro)
			}
			fields := readTaskOf(t, retro[0].Task).fields
			wantRetro, wantFindings := "", ""
			if tc.stacked {
				wantFindings = architectTopic(t, "LEGION-208")
				if tc.beside {
					wantRetro = texts.RetroMergedIntoBranch
				}
			}
			if fields["retro"] != wantRetro || fields["findings_to"] != wantFindings || fields["pull_request_state"] != string(record.PullRequestMerged) {
				t.Fatalf("the retro after the merge into %s names %v, want merged, retro %q and findings_to %q", tc.base, fields, wantRetro, wantFindings)
			}
		})
	}
}

func TestTheFourRetroTaskCasesNameTheirFacts(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Title: "root", Phase: phase.Retro}
	child := record.Issue{Key: "LEGION-209", Tree: root.Key, Title: "child", Phase: phase.Retro}
	const topic = "notifications.role.root-architect"
	afterClose := func(issue record.Issue, at Standing, pr *record.PullRequest) string {
		return RetroAfterCloseTask(issue, at, pr, topic)
	}
	stackedMerge := func(issue record.Issue, at Standing, pr *record.PullRequest) string {
		return RetroStackedMergeTask(issue, at, pr, topic)
	}
	for _, tc := range []struct {
		name   string
		issue  record.Issue
		build  func(record.Issue, Standing, *record.PullRequest) string
		retro  string
		closer string
	}{
		{"after close", root, afterClose, texts.RetroAfterClose, ""},
		{"beside merge", root, RetroBesideMergeTask, texts.RetroBesideMerge, ""},
		{"merged before merge", root, RetroMergedTask, texts.RetroMergedBeforeMerge, ""},
		{"merged into branch, root", root, stackedMerge, texts.RetroMergedIntoBranch, texts.RetroCloserPerson},
		{"merged into branch, child", child, stackedMerge, texts.RetroMergedIntoBranch, texts.RetroCloserPersonOrArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := tc.build(tc.issue, WorkingCopy(tc.issue, nil), nil)
			fields := readTaskOf(t, task).fields
			findings := ""
			if tc.retro == texts.RetroAfterClose || tc.retro == texts.RetroMergedIntoBranch {
				findings = topic
			}
			if fields["kind"] != string(texts.PhaseAssignment) || fields["issue"] != tc.issue.Key ||
				fields["phase"] != string(phase.Retro) || fields["retro"] != tc.retro || fields["closer"] != tc.closer ||
				fields["findings_to"] != findings || fields["closed"] != "" {
				t.Fatalf("retro task = %q, want case %s, closer %q, findings_to %q and no closed field", task, tc.retro, tc.closer, findings)
			}
		})
	}
}
