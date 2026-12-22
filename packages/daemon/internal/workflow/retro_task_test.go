package workflow

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
// requirements as defects and leaves requirements of other open children pending. It names neither
// architect's topic. The ordinary retro of an open pull request has none of those clauses or topics.
// Both tasks retain their opening, steps and pull request number.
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

// A pull request that merged into another issue's branch (record.PullRequest.MergedIntoIssueBase)
// is no merge of the issue, which never reaches a next change: it stays in merging until its owner
// writes done. So its retro sends an unmet requirement to the tree's root architect, as a retro
// after the close does (findingsClause with LEGION-208's topic), and never to report_defect
// (openMergedFindingsClause), on both paths: the retro phase of a run of today's line, which the
// sign-off starts (startReport), and the retro beside the merge, which the sign-off of a run on that
// line opens in merging (retroStackedMergeTask). The control is the same issue whose pull request
// merged into main, whose retro phase task carries openMergedFindingsClause and names no root
// architect's topic. Each merges in testing, after the implementer's move on, which no merge into
// another issue's branch lets the issue make (record.LetsImplementationMove), and walks on from
// there to its retro by the moves walkTo makes (retroRig.walkTo, which starts its walk at the
// issue's current place).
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

const (
	retroPhysicalRoot = "LEGION-208"
	retroManagingRoot = "LEGION-211"
	retroTakenMember  = "LEGION-210"
)

// A same-parent takeover changes who manages the issue without moving its environment
// or its lifecycle. Seed the receipt at that boundary, before a join could hide the split.
func takeRetroManagement(t *testing.T, r *retroRig) {
	t.Helper()
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutIssueManager(t.Context(), tx, retroTakenMember, record.Manager{
			Tree: retroManagingRoot, Operation: "5878f31e-1c86-4a86-ba55-63e510dd78e4",
		})
	})
	issue := issueRecord(t, r.pool, retroTakenMember)
	if issue.Tree != retroPhysicalRoot || issue.LifecycleTree() != retroPhysicalRoot || issue.ManagingTree() != retroManagingRoot {
		t.Fatalf("the issue after takeover = physical %s, lifecycle %s, manager %s; want %s, %s, %s",
			issue.Tree, issue.LifecycleTree(), issue.ManagingTree(), retroPhysicalRoot, retroPhysicalRoot, retroManagingRoot)
	}
}

func wantTakenRetroTopic(t *testing.T, start record.SuperviseRequest, recipient string) {
	t.Helper()
	agent, err := start.ClaimOf("legion", retroTakenMember)
	if start.Tree != retroPhysicalRoot || start.Role != claim.RoleImplementer || start.Generation != 3 ||
		err != nil || agent != claim.Token(treeRoleToken(t, retroTakenMember, claim.RoleImplementer)) {
		t.Fatalf("the retro start = %+v, want the member's implementer in its physical tree %s at generation 3", start, retroPhysicalRoot)
	}
	topic := architectTopic(t, recipient)
	other := retroPhysicalRoot
	if recipient == other {
		other = retroManagingRoot
	}
	if !strings.Contains(start.Task, "publish it to "+topic+",") || strings.Contains(start.Task, architectTopic(t, other)) {
		t.Fatalf("the retro task = %q, want only %s as its finding recipient", start.Task, topic)
	}
}

func TestTakeoverRetroAfterCloseKeepsTheRecipientItOpenedWith(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		takeOverFirst bool
		recipient     string
	}{
		{name: "opened before takeover", recipient: retroPhysicalRoot},
		{name: "opened after takeover", takeOverFirst: true, recipient: retroManagingRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Pods = wakePods(t, r.pool)
			taskTree(t, r, 44)
			liveRootOf(t, r.pool, retroManagingRoot, 1)
			if tc.takeOverFirst {
				takeRetroManagement(t, r)
			}
			mark := r.mark(t)
			r.person(t, retroTakenMember, "done")
			start := assertOneRetroStart(t, r.pool, retroTakenMember, 3, mark)
			wantTakenRetroTopic(t, start, tc.recipient)
			if !tc.takeOverFirst {
				takeRetroManagement(t, r)
			}

			records := record.NewStore()
			r.engine = New(records, r.engine.cfg, nil, testCore)
			r.apply = applyFacts(t, r.pool, r.engine)
			for _, root := range []string{retroPhysicalRoot, retroManagingRoot} {
				r.person(t, root, "backlog")
				lingering(t, r.pool, root)
			}
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				run, err := records.OpenRetroOfIssue(ctx, tx, retroTakenMember)
				if err != nil {
					return err
				}
				worker := claim.Token(treeRoleToken(t, retroTakenMember, claim.RoleImplementer))
				if run == nil || run.Tree != retroPhysicalRoot || run.Agent != worker || run.Generation != 3 {
					t.Fatalf("the stored open retro = %+v, want %s in physical tree %s at generation 3", run, worker, retroPhysicalRoot)
				}
				for _, key := range []string{retroPhysicalRoot, retroManagingRoot} {
					root, err := records.Issue(ctx, tx, key)
					if err != nil {
						return err
					}
					if root == nil || root.TreeRun() != 1 {
						t.Fatalf("root %s = %+v, want both roots at tree generation 1", key, root)
					}
					token := claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
					workerRun, architect, err := RetroWakeOf(ctx, records, tx, *root, token, r.clock.now)
					if err != nil || workerRun != 0 || architect != (key == tc.recipient) {
						t.Errorf("open-retro wake of %s = worker run %d, architect %t, err %v; want architect only for %s",
							key, workerRun, architect, err, tc.recipient)
					}
				}
				return nil
			})

			if result := r.report(t, retroTakenMember, 3); result.Refusal != nil {
				t.Fatalf("report of the retro was refused: %+v", result.Refusal)
			}
			r.at(time.Minute)
			for _, key := range []string{retroPhysicalRoot, retroManagingRoot} {
				token := treeRoleToken(t, key, claim.RoleArchitect)
				if _, err := r.pool.Exec(t.Context(), `insert into claims
					(token, project, tree, issue, role, generation, session, session_file, state, suspended_by,
					 serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $2, 'architect', 1, $3, '', 'suspended', 'daemon', 1, 0, 0, 0, 0)`,
					token, key, "retro-architect-"+key); err != nil {
					t.Fatalf("seed the stopped architect of %s: %v", key, err)
				}
				mark := r.mark(t)
				r.apply("late-finding-"+key, intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: r.clock.now, Report: "finding-" + key})
				var wakes []record.SuperviseRequest
				for _, request := range supervisesSince(t, r.pool, key, mark) {
					if request.Op == "start" && request.RetroWake {
						wakes = append(wakes, request)
					}
				}
				if key == tc.recipient {
					if len(wakes) != 1 || wakes[0].Tree != key || wakes[0].Generation != 1 || wakes[0].WakeDetail != token {
						t.Errorf("late wake of %s = %+v, want one for its own architect in generation 1", key, wakes)
					}
				} else if len(wakes) != 0 {
					t.Errorf("late wake of %s = %+v, want none: the retro named %s", key, wakes, tc.recipient)
				}
			}
		})
	}
}

func TestTakeoverStackedRetroKeepsTheRecipientItOpenedWith(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		takeOverFirst bool
		beside        bool
		recipient     string
	}{
		{name: "phase opened before takeover", recipient: retroPhysicalRoot},
		{name: "phase opened after takeover", takeOverFirst: true, recipient: retroManagingRoot},
		{name: "beside merge opened after takeover", takeOverFirst: true, beside: true, recipient: retroManagingRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			taskTree(t, r, 44)
			liveRootOf(t, r.pool, retroManagingRoot, 1)
			signedOff := phase.Merging
			if !tc.beside {
				walksTodaysLine(t, r.pool, retroTakenMember, 3)
				signedOff = phase.Retro
			}
			r.walkTo(t, retroTakenMember, phase.Testing)
			r.apply("merge-stacked", intake.PullRequestMerged{
				Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-44", Base: "legion/LEGION-209",
			})
			r.walkTo(t, retroTakenMember, phase.Accepting)
			if tc.takeOverFirst {
				takeRetroManagement(t, r)
				seedArchitectClaim(t, r.pool, retroManagingRoot)
			}
			mark := r.mark(t)
			signOff := rootsSignOff(t, r.pool, r.engine, retroTakenMember)
			if tc.takeOverFirst {
				signOff.By = claim.Token(treeRoleToken(t, retroManagingRoot, claim.RoleArchitect))
				signOff.Session = "session-architect" // The receiving claim seeded above.
			}
			mustTake(t, "the managing architect's sign-off", r.apply("sign-off-stacked", signOff))
			finishRetroWalkAncestry(t, r.pool, r.engine, retroTakenMember, signOff.Entry.Place.Task)
			issueStandsIn(t, r.pool, retroTakenMember, signedOff)
			starts := supervisesSince(t, r.pool, retroTakenMember, mark)
			retros := phaseStartsOf(starts, phase.Retro)
			if tc.beside {
				retros = retroStartsOf(starts)
			}
			if len(retros) != 1 {
				t.Fatalf("starts of the stacked retro = %+v, want one", retros)
			}
			wantTakenRetroTopic(t, retros[0], tc.recipient)
			if tc.takeOverFirst {
				return
			}

			takeRetroManagement(t, r)
			r.engine = New(record.NewStore(), r.engine.cfg, nil, testCore)
			r.apply = applyFacts(t, r.pool, r.engine)
			mark = r.mark(t)
			result := r.apply("restart-retro-phase", intake.RestartPhase{Issue: retroTakenMember, Role: claim.RoleImplementer})
			if result.Refusal != nil {
				t.Fatalf("restart of the retro phase was refused: %+v", result.Refusal)
			}
			retros = phaseStartsOf(supervisesSince(t, r.pool, retroTakenMember, mark), phase.Retro)
			if len(retros) != 1 {
				t.Fatalf("starts after restarting the retro phase = %+v, want one", retros)
			}
			wantTakenRetroTopic(t, retros[0], tc.recipient)
		})
	}
}
