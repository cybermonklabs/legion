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
// and LEGION-208 is the gate root on the Dispatch chain of both, so the two topics a task could
// name differ. The stored trees of LEGION-209 and LEGION-210 then name each issue itself, which no
// decision reads (R15 of dispatch://INFRA-3320): the gate root a task names is the chain's. It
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
	if _, err := r.pool.Exec(t.Context(), `update issues set tree = key where key in ('LEGION-209', 'LEGION-210')`); err != nil {
		t.Fatalf("store each issue's own key as its tree: %v", err)
	}
	return steps
}

// The task of a retro after a close (P11) opens as every retro task does, carries the task's steps
// as every task of its run does, names the pull request only where the issue has one, and sends a
// finding to the architect of the issue's gate root on the Dispatch chain: it names the role topic
// of LEGION-208's architect, and never that of LEGION-209's, which owns the grandchild that closed,
// nor that of the grandchild's own, which its stored tree names. The start that carries it names
// no phase.
func TestTheRetroTaskAfterACloseNamesTheGateRootsArchitect(t *testing.T) {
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
				t.Fatalf("the retro task after the close names no %s, the gate root architect's topic:\n%s", root, start.Task)
			}
			for _, other := range []string{"LEGION-209", "LEGION-210"} {
				if topic := architectTopic(t, other); strings.Contains(start.Task, topic) {
					t.Fatalf("the retro task after the close names %s, want the gate root's alone:\n%s", topic, start.Task)
				}
			}
			if !strings.Contains(start.Task, steps) {
				t.Fatalf("the retro task after the close lacks the run's steps %q:\n%s", steps, start.Task)
			}
			named := fmt.Sprintf(" %s: #%d.", pullRequestLabel, tc.pr)
			if tc.pr != 0 && !strings.Contains(start.Task, named) {
				t.Fatalf("the retro task after the close lacks %q:\n%s", named, start.Task)
			}
			if tc.pr == 0 && strings.Contains(start.Task, " "+pullRequestLabel+":") {
				t.Fatalf("the retro task of an issue with no pull request names one:\n%s", start.Task)
			}
		})
	}
}

// The retro task of an issue still in the workflow whose pull request merged before its retro
// sends a finding to the architect of its gate root on the Dispatch chain too (R2): it names the
// gate root architect's role topic and never the owning architect's, beside the retro's first
// line, the run's steps and the pull request. The control is the same issue whose pull request is
// open: its retro is the ordinary one, and its task names no architect's topic.
func TestTheRetroTaskOfAnOpenIssueWhosePullRequestMergedNamesTheGateRootsArchitect(t *testing.T) {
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
			if named := fmt.Sprintf(" %s: #44.", pullRequestLabel); !strings.Contains(task, named) {
				t.Fatalf("the retro task lacks %q:\n%s", named, task)
			}
			if owner := architectTopic(t, "LEGION-209"); strings.Contains(task, owner) {
				t.Fatalf("the retro task names %s, the owning architect's topic:\n%s", owner, task)
			}
			root := architectTopic(t, "LEGION-208")
			if tc.merged && !strings.Contains(task, root) {
				t.Fatalf("the retro task of an open issue whose pull request merged names no %s, the gate root architect's topic:\n%s", root, task)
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
