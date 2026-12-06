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
			if tc.pr != 0 && !strings.HasSuffix(read.fields["pull_request"], fmt.Sprintf("#%d", tc.pr)) {
				t.Fatalf("the retro task after the close names pull_request %q, want it to name pull request #%d:\n%s", read.fields["pull_request"], tc.pr, start.Task)
			}
			if _, named := read.fields["pull_request"]; tc.pr == 0 && named {
				t.Fatalf("the retro task of an issue with no pull request names one:\n%s", start.Task)
			}
		})
	}
}

// The retro task of an issue still in the workflow whose pull request merged before its retro
// sends a finding to the tree's root architect too (R2): it names the root architect's role topic
// and never the owning architect's, beside the retro's kind, issue, phase and branch, the run's
// steps and the pull request. The control is the same issue whose pull request is open: its retro
// is the ordinary one, and its task names no architect's topic.
func TestTheRetroTaskOfAnOpenIssueWhosePullRequestMergedNamesTheRootArchitect(t *testing.T) {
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
			if got := read.fields["pull_request"]; !strings.HasSuffix(got, "#44") {
				t.Fatalf("the retro task names pull_request %q, want it to name pull request #44:\n%s", got, task)
			}
			if owner := architectTopic(t, "LEGION-209"); strings.Contains(task, owner) {
				t.Fatalf("the retro task names %s, the owning architect's topic:\n%s", owner, task)
			}
			root := architectTopic(t, "LEGION-208")
			if tc.merged && read.fields["findings_to"] != root {
				t.Fatalf("the retro task of an open issue whose pull request merged names findings_to %q, want %s, the root architect's topic:\n%s", read.fields["findings_to"], root, task)
			}
			if !tc.merged && strings.Contains(task, root) {
				t.Fatalf("the retro task of an open issue whose pull request is open names %s, want the ordinary retro task:\n%s", root, task)
			}
		})
	}
}

// The findings clause holds of the issue's own merge alone, which put its work on the base
// already (findingsClause). A pull request that merged into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) is no merge of the issue, so its retro is the ordinary
// one, and its task names no architect's topic. The control is the same issue whose pull request
// merged into main, whose retro task names the root architect's. Both merge in testing, after the
// implementer's move on, which no merge into another issue's branch lets the issue make
// (record.LetsImplementationMove), and walk on from there to the retro by the moves walkTo makes
// (retroRig.walkTo, which starts its walk at implementing).
func TestTheRetroTaskOfAnIssueWhosePullRequestMergedIntoAnotherIssuesBranchNamesNoRootArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		base    string
		stacked bool
	}{
		{name: "merged into another issue's branch", base: "legion/LEGION-209", stacked: true},
		{name: "merged into main", base: "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			taskTree(t, r, 44)
			// The retro of this test is the retro phase of a run of today's line, whose sign-off moves
			// the issue into retro, before its merge.
			walksTodaysLine(t, r.pool, "LEGION-210", issueRecord(t, r.pool, "LEGION-210").Generation)
			r.walkTo(t, "LEGION-210", phase.Testing)
			r.apply("merged-44", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-44", Base: tc.base})
			if got := recordedPR(t, r.pool, "LEGION-210"); got.State != record.PullRequestMerged || got.MergedIntoIssueBase != tc.stacked {
				t.Fatalf("the grandchild's pull request after its merge into %s = %s, merged into another issue's branch %t; want merged, %t",
					tc.base, got.State, got.MergedIntoIssueBase, tc.stacked)
			}
			for _, step := range []struct {
				to      phase.Phase
				trigger TriggerKind
			}{{phase.Reviewing, TriggerTesterPassed}, {phase.Accepting, TriggerReviewApproved}, {phase.Retro, TriggerSignOff}} {
				move(t, r.pool, r.engine, "LEGION-210", step.trigger, record.TaskPlace{}, record.PhaseRow{})
				issueStandsIn(t, r.pool, "LEGION-210", step.to)
			}

			retro := phaseStartsOf(superviseRowsOf(t, r.pool, "LEGION-210", "start"), phase.Retro)
			if len(retro) != 1 {
				t.Fatalf("starts of the grandchild's retro = %+v, want one", retro)
			}
			root := architectTopic(t, "LEGION-208")
			if names := strings.Contains(retro[0].Task, root); names == tc.stacked {
				t.Fatalf("the retro task of an issue whose pull request merged into %s names %s, the root architect's topic: %t, want %t:\n%s",
					tc.base, root, names, !tc.stacked, retro[0].Task)
			}
		})
	}
}

func TestTheFourRetroTaskCasesNameTheirFacts(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Title: "root", Phase: phase.Retro}
	child := record.Issue{Key: "LEGION-209", Tree: root.Key, Title: "child", Phase: phase.Retro}
	for _, tc := range []struct {
		name   string
		issue  record.Issue
		build  func(record.Issue, Standing, *record.PullRequest, string) string
		retro  string
		closer string
	}{
		{"after close", root, retroAfterCloseTask, texts.RetroAfterClose, ""},
		{"beside merge", root, retroBesideMergeTask, texts.RetroBesideMerge, ""},
		{"merged before merge", root, retroMergedTask, texts.RetroMergedBeforeMerge, ""},
		{"merged into branch, root", root, retroStackedMergeTask, texts.RetroMergedIntoBranch, texts.RetroCloserPerson},
		{"merged into branch, child", child, retroStackedMergeTask, texts.RetroMergedIntoBranch, texts.RetroCloserPersonOrArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := tc.build(tc.issue, WorkingCopy(tc.issue, nil), nil, "notifications.role.root-architect")
			fields := readTaskOf(t, task).fields
			if fields["kind"] != string(texts.PhaseAssignment) || fields["issue"] != tc.issue.Key ||
				fields["phase"] != string(phase.Retro) || fields["retro"] != tc.retro || fields["closer"] != tc.closer ||
				fields["findings_to"] != "notifications.role.root-architect" || fields["closed"] != "" {
				t.Fatalf("retro task = %q, want case %s, closer %q, root architect topic and no closed field", task, tc.retro, tc.closer)
			}
		})
	}
}
