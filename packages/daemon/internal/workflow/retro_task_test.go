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

// stepsSentence finds a task's sentence that lists its steps (stepsLine), which every task of a
// run with plan rows carries: the task text tests read it off the task of an earlier phase of the
// same run, so a retro's task is held to the line the code writes for that run, not to a copy of
// its words.
var stepsSentence = regexp.MustCompile(" " + regexp.QuoteMeta(stepsLabel) + `: [^.]*\.`)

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
// answers the steps sentence of the grandchild's implementer task.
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

// The task of a retro after a close (P11) opens as every retro task does, carries the task's steps
// as every task of its run does, names the pull request only where the issue has one, and sends a
// finding to the tree's root architect: it names the role topic of LEGION-208's architect, the
// root's, and never that of LEGION-209's, which owns the grandchild that closed. The start that
// carries it names no phase.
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

// The retro task of an open issue whose pull request merged directs it to report unmet
// requirements as defects, which the issue's next change carries, names the tree's root
// architect's topic only for a report_defect that answers DEFECT_ISSUE_CLOSED (openFindingsClause
// with LEGION-208's topic), and leaves requirements of other open children pending. It never names
// the owning architect's topic. The ordinary retro of an open pull request has none of those
// clauses or topics. Both tasks retain their opening, steps and pull request number.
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
			// The retro of this test is the retro phase of a run of today's line, whose tasks
			// from the mark on name its steps on that line, the tester's first among them.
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
			root := architectTopic(t, "LEGION-208")
			open := openFindingsClause(root)
			for _, clause := range []string{open, pendingSiblingClause} {
				if got := strings.Contains(task, clause); got != tc.merged {
					t.Fatalf("the retro task contains the selected findings clause: %t, want %t:\n%s", got, tc.merged, task)
				}
			}
			if strings.Contains(strings.Replace(task, open, "", 1), root) {
				t.Fatalf("the open issue's retro task names %s, the root architect's topic, outside the clause that names it for a report_defect answered DEFECT_ISSUE_CLOSED:\n%s",
					root, task)
			}
		})
	}
}

// A pull request that merged into another issue's branch (record.PullRequest.MergedIntoIssueBase)
// is no merge of the issue, which never reaches a next change: it stays in merging until its owner
// writes done. So its retro sends an unmet requirement to the tree's root architect, as a retro
// after the close does (findingsClause with LEGION-208's topic), and never to report_defect
// (openFindingsClause), on both paths: the retro phase of a run of today's line, which the
// sign-off starts (startReport), and the retro beside the merge, which the sign-off of a run on that
// line opens in merging (retroStackedMergeTask). The control is the same issue whose pull request
// merged into main, whose retro phase task carries openFindingsClause with LEGION-208's topic: it
// names report_defect first, names that topic only for a report_defect that answers
// DEFECT_ISSUE_CLOSED, and carries no findingsClause. Each merges in testing, after the
// implementer's move on, which no merge into another issue's branch lets the issue make
// (record.LetsImplementationMove), and walks on from there to its retro by the moves walkTo makes
// (retroRig.walkTo, which starts its walk at implementing).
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
			task, root := retro[0].Task, architectTopic(t, "LEGION-208")
			open := openFindingsClause(root)
			if tc.stacked && (!strings.Contains(task, findingsClause(root)) || strings.Contains(task, open)) {
				t.Fatalf("the retro task of an issue whose pull request merged into %s, want it to send its findings to %s, the root architect's topic, and not to report_defect:\n%s",
					tc.base, root, task)
			}
			if !tc.stacked && (!strings.Contains(task, open) || strings.Contains(task, findingsClause(root)) || strings.Contains(strings.Replace(task, open, "", 1), root)) {
				t.Fatalf("the retro task of an issue whose pull request merged into %s, want it to report an unmet requirement with report_defect and name %s, the root architect's topic, only for a report_defect answered DEFECT_ISSUE_CLOSED:\n%s",
					tc.base, root, task)
			}
		})
	}
}
