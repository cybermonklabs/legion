package workflow

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var stepsSentence = regexp.MustCompile(" " + regexp.QuoteMeta(stepsLabel) + `: [^.]*\.`)

func architectTopic(t *testing.T, issue string) string {
	t.Helper()
	return notify.RoleTopicPrefix + treeRoleToken(t, issue, claim.RoleArchitect)
}

func taskTree(t *testing.T, r *retroRig, pr int) string {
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
	steps := stepsSentence.FindString(implementing[0].Task)
	if steps == "" {
		t.Fatalf("the grandchild's implementer task names no steps: %q", implementing[0].Task)
	}
	return steps
}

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
			if root := architectTopic(t, "LEGION-208"); !strings.Contains(start.Task, root) {
				t.Fatalf("the retro task after the close names no %s, the root architect's topic:\n%s", root, start.Task)
			}
			if owner := architectTopic(t, "LEGION-209"); strings.Contains(start.Task, owner) {
				t.Fatalf("the retro task after the close names %s, the owning architect's topic, want the root's alone:\n%s", owner, start.Task)
			}
			if !strings.Contains(start.Task, steps) {
				t.Fatalf("the retro task after the close lacks the run's steps %q:\n%s", steps, start.Task)
			}
			named := fmt.Sprintf(" %s: sjawhar/legion#%d.", pullRequestLabel, tc.pr)
			if tc.pr != 0 && !strings.Contains(start.Task, named) {
				t.Fatalf("the retro task after the close lacks %q:\n%s", named, start.Task)
			}
			if tc.pr == 0 && strings.Contains(start.Task, " "+pullRequestLabel+":") {
				t.Fatalf("the retro task of an issue with no pull request names one:\n%s", start.Task)
			}
		})
	}
}

func TestTheRetroTaskOfAnOpenIssueWhosePullRequestMergedNamesReportDefect(t *testing.T) {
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
			walksTodaysLine(t, r.pool, "LEGION-210", issueRecord(t, r.pool, "LEGION-210").Generation)
			r.walkTo(t, "LEGION-210", phase.Testing)
			steps := stepsSentence.FindString(lastStart(t, r.pool, "LEGION-210", claim.RoleTester))
			if steps == "" {
				t.Fatal("the grandchild's tester task names no steps")
			}
			r.walkTo(t, "LEGION-210", phase.Retro)

			retro := phaseStartsOf(superviseRowsOf(t, r.pool, "LEGION-210", "start"), phase.Retro)
			if len(retro) != 1 {
				t.Fatalf("starts of the grandchild's retro = %+v, want one", retro)
			}
			task := retro[0].Task
			at := *issueRecord(t, r.pool, "LEGION-210")
			if lead := taskOpening(at, WorkingCopy(at, r.engine.cfg.WorkspaceDir)); !strings.HasPrefix(task, lead) {
				t.Fatalf("the retro task opens %q, want %q", task, lead)
			}
			if !strings.Contains(task, steps) {
				t.Fatalf("the retro task lacks the run's steps %q:\n%s", steps, task)
			}
			if named := fmt.Sprintf(" %s: sjawhar/legion#44.", pullRequestLabel); !strings.Contains(task, named) {
				t.Fatalf("the retro task lacks %q:\n%s", named, task)
			}
			if owner := architectTopic(t, "LEGION-209"); strings.Contains(task, owner) {
				t.Fatalf("the retro task names %s, the owning architect's topic:\n%s", owner, task)
			}
			if root := architectTopic(t, "LEGION-208"); strings.Contains(task, root) {
				t.Fatalf("the open issue's retro task names %s, the root architect's topic:\n%s", root, task)
			}
			for _, clause := range []string{openMergedFindingsClause, pendingSiblingClause} {
				if got := strings.Contains(task, clause); got != tc.merged {
					t.Fatalf("the retro task contains the selected findings clause: %t, want %t:\n%s", got, tc.merged, task)
				}
			}
		})
	}
}

func TestAStackedRetroSendsItsFindingsToTheRootArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		base    string
		stacked bool
		beside  bool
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
			for _, to := range []phase.Phase{phase.Reviewing, phase.Accepting, signedOff} {
				r.walkTo(t, "LEGION-210", to)
				issueStandsIn(t, r.pool, "LEGION-210", to)
			}

			starts := supervisesSince(t, r.pool, "LEGION-210", mark)
			retro := phaseStartsOf(starts, phase.Retro)
			if tc.beside {
				retro = retroStartsOf(starts)
			}
			if len(retro) != 1 {
				t.Fatalf("starts of the grandchild's retro = %+v, want one", retro)
			}
			task, root := retro[0].Task, architectTopic(t, "LEGION-208")
			if tc.stacked && (!strings.Contains(task, findingsClause(root)) || strings.Contains(task, openMergedFindingsClause)) {
				t.Fatalf("the retro task of an issue whose pull request merged into %s, want it to send its findings to %s, the root architect's topic, and not to report_defect:\n%s",
					tc.base, root, task)
			}
			if !tc.stacked && (!strings.Contains(task, openMergedFindingsClause) || strings.Contains(task, root)) {
				t.Fatalf("the retro task of an issue whose pull request merged into %s, want it to report an unmet requirement with report_defect and name no %s, the root architect's topic:\n%s",
					tc.base, root, task)
			}
		})
	}
}
