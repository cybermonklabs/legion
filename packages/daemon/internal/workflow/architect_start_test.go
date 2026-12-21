package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const freshLead = "LEGION-208 is yours and its tree is open at generation 2, holding an admission slot while nothing in it runs. " +
	"Claim the root in Dispatch. Finish its spec and make sure you have every child of your decomposition filed."

const readmittedLead = "LEGION-208 is yours and its tree ran at an earlier generation and is open again at generation 2, " +
	"holding an admission slot. Claim the root in Dispatch. Do not split the work again."

const carriedLead = " Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
	"Decompose nothing and release no child."

const continuingWork = " Continue from the existing plan. Do not report the design again. " +
	"The daemon starts the root's first step when it has an admission slot, no blockers, and no open children. " +
	"Give each unreleased child its plan and release without waiting for that step."

const implementationApproval = " Implementation waits for approval of the requirements and the Verification document."

const planFirst = " If you wrote a plan, give it to Legion first."

const designCompleteCall = "`handoff_complete`"

// The sweep tests also put this ending on a resumed task to prove that text does not identify an entry.
const freshClosing = " When the design is complete, call `handoff_complete` once with `design_complete: true`, a summary, and a report as a JSON object."
const (
	carriedClosing       = " The daemon starts that phase's own worker itself."
	carriedOwnClosing    = " That phase is your own, so the daemon starts no worker for it."
	carriedHeldClosing   = " No worker works that phase, so the daemon starts none for it."
	carriedMergedClosing = " Its pull request has merged, so the daemon starts no worker for that phase. The root moves into " +
		"verifying, where it waits for its checks and the rest of its tree before the daemon closes it."
	carriedStackedClosing = " Pull request #42 merged into `legion/LEGION-300`, so the daemon starts no worker for that phase. " +
		"This merge closes nothing and moves no phase, so the root stays in merging. " +
		"A person closes the root issue. `close_root` refuses it once its phase has started."
)

var closings = []string{freshClosing, carriedClosing, carriedOwnClosing, carriedHeldClosing, carriedMergedClosing,
	carriedStackedClosing, continuingWork, implementationApproval}

// specGated is a deployment that gates the spec step alone.
var specGated = []record.DesignStep{record.DesignStepSpec}

// rootAt is the root every case of this file stands on, standing in p, as a read of a run with no
// plan rows gives it standing there: with the one running step of the task default at p
// (record.RunningOf), the step of p's own role, and none at admitted or held, where no step runs.
func rootAt(p phase.Phase) record.Issue {
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 2, Phase: p}
	root.Running = record.RunningOf(record.PhaseCopy{Phase: p}, false, nil)
	return root
}

// admittedRoot is that root at the phase every tree the workflow opens stands in.
func admittedRoot() record.Issue { return rootAt(phase.Admitted) }

// firstGenerationRoot is that root at admitted in its tree's first run, which no earlier
// generation stands behind.
func firstGenerationRoot() record.Issue {
	root := admittedRoot()
	root.Generation = 1
	return root
}

func reportedRootAt(generation uint64) record.Issue {
	root := admittedRoot()
	root.WorkStart = &record.WorkStartMark{Generation: generation, Claim: "architect"}
	return root
}

// decidedOnTheTree is what a person decided on the tree while nobody in it could hear them.
const decidedOnTheTree = "While nobody in LEGION-208's tree could hear it, a person decided on the tree: " +
	"dispatch://LEGION-208/spec (design-approved by user:alice). Read each before you continue."

// childDecision is a decision kept on LEGION-209, a child of the tree, which a narrowing keeps.
func childDecision() record.KeptDecisions {
	return record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: "dispatch://LEGION-209/ask/ask-1",
		At: time.Unix(0, 0).UTC(), Issue: "LEGION-209", Decision: record.DecisionAskAnswered, Actor: "user:alice"}}}
}

func TestTheArchitectTaskOfEachShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start ArchitectStart
		want  string
	}{
		{
			name:  "fresh root in an approval project",
			start: ArchitectStart{Root: admittedRoot(), RequiresApproval: true},
			want:  freshLead + planFirst + freshClosing + implementationApproval + " Do not wait for a message to start the design.",
		},
		{
			name:  "fresh root in a project without approval",
			start: ArchitectStart{Root: admittedRoot()},
			want:  freshLead + planFirst + freshClosing + " Do not wait for a message to start the design.",
		},
		{
			name:  "fresh root with a running member",
			start: ArchitectStart{Root: firstGenerationRoot(), RequiresApproval: true, MembersRun: true},
			want: "LEGION-208 is yours and its tree is open at generation 1, holding an admission slot. " +
				"Claim the root in Dispatch. Finish its spec and make sure you have every child of your decomposition filed." +
				planFirst + freshClosing + implementationApproval,
		},
		{
			name:  "report recorded while root is still admitted",
			start: ArchitectStart{Root: reportedRootAt(2), RequiresApproval: true},
			want:  "LEGION-208 is yours and its design completion is already recorded. Claim the root in Dispatch." + continuingWork + implementationApproval,
		},
		{
			name:  "readmitted root without a report",
			start: ArchitectStart{Root: admittedRoot(), RequiresApproval: true, MembersRun: true},
			want:  readmittedLead + " Continue the existing design." + planFirst + freshClosing + implementationApproval,
		},
		{
			name:  "readmitted root with a report from its earlier generation",
			start: ArchitectStart{Root: reportedRootAt(1), RequiresApproval: true, Served: 1},
			want:  readmittedLead + continuingWork + implementationApproval,
		},
		{
			name:  "readmitted root with a report in a project without approval",
			start: ArchitectStart{Root: reportedRootAt(1), Served: 1},
			want:  readmittedLead + continuingWork,
		},
		{
			name:  "hand-over carried a worker's phase",
			start: ArchitectStart{Root: rootAt(phase.Implementing), Carried: true, RequiresApproval: true},
			want:  "LEGION-208 is yours and stands in implementing, in the run a hand-over carried it into." + carriedLead + carriedClosing,
		},
		{
			name:  "carried root in the architect's phase",
			start: ArchitectStart{Root: rootAt(phase.Accepting), Carried: true},
			want:  "LEGION-208 is yours and stands in accepting, in the run a hand-over carried it into." + carriedLead + carriedOwnClosing,
		},
		{
			name:  "carried root in a held phase",
			start: ArchitectStart{Root: rootAt(phase.Held), Carried: true},
			want:  "LEGION-208 is yours and stands in held, in the run a hand-over carried it into." + carriedLead + carriedHeldClosing,
		},
		{
			name:  "carried root whose merge already finished",
			start: ArchitectStart{Root: rootAt(phase.Merging), Carried: true, PhaseFinished: true},
			want:  "LEGION-208 is yours and stands in merging, in the run a hand-over carried it into." + carriedLead + carriedMergedClosing,
		},
		{
			name:  "carried root whose merge has not finished",
			start: ArchitectStart{Root: rootAt(phase.Merging), Carried: true},
			want:  "LEGION-208 is yours and stands in merging, in the run a hand-over carried it into." + carriedLead + carriedClosing,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if task := ArchitectStartTask(tc.start); task != tc.want {
				t.Fatalf("the architect's start task =\n%q\nwant\n%q", task, tc.want)
			}
		})
	}
}

var shapeLabels = []string{ArchitectFreshTreeLabel, ArchitectCarriedPhaseLabel, ArchitectWorkStartedLabel, ArchitectReadmittedLabel}

// Rendered tasks distinguish a tree that ran before from an owner that reported the design.
// Neither the claim's launch count nor a wake in the current generation proves either.
func TestTheArchitectTaskLabelsOfEachShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label string
		start ArchitectStart
	}{
		{ArchitectFreshTreeLabel, ArchitectStart{Root: admittedRoot()}},
		{ArchitectCarriedPhaseLabel, ArchitectStart{Root: rootAt(phase.Accepting), Carried: true}},
		{ArchitectWorkStartedLabel, ArchitectStart{Root: reportedRootAt(2)}},
		{ArchitectReadmittedLabel, ArchitectStart{Root: reportedRootAt(1), Served: 1}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			task := ArchitectStartTask(tc.start)
			for _, label := range shapeLabels {
				if strings.Contains(task, label) != (label == tc.label) {
					t.Fatalf("task for %q has the wrong labels: %q", tc.label, task)
				}
			}
			if strings.Contains(task, ArchitectDecompositionLabel) != (tc.label == ArchitectFreshTreeLabel) {
				t.Fatalf("task for %q has the wrong decomposition instruction: %q", tc.label, task)
			}
		})
	}
}

func TestTheArchitectTaskShapeRule(t *testing.T) {
	t.Parallel()
	takenBack := admittedRoot()
	takenBack.TakenBack = true
	carried := rootAt(phase.Reviewing)
	carried.TakenBack = true
	for _, tc := range []struct {
		name  string
		start ArchitectStart
		want  []string
		omit  []string
	}{
		{
			name:  "current generation wake says nothing about an earlier run",
			start: ArchitectStart{Root: admittedRoot(), Served: 2},
			want:  []string{ArchitectFreshTreeLabel, designCompleteCall},
		},
		{
			name:  "a served entry remains evidence after a current generation wake",
			start: ArchitectStart{Root: admittedRoot(), Served: 2, ServedEntry: 1},
			want:  []string{ArchitectReadmittedLabel, designCompleteCall},
			omit:  []string{ArchitectDecompositionLabel},
		},
		{
			name:  "a tree can have run even when the architect took no task",
			start: ArchitectStart{Root: admittedRoot(), MembersRun: true},
			want:  []string{ArchitectReadmittedLabel, designCompleteCall},
			omit:  []string{ArchitectDecompositionLabel, "while nothing in it runs"},
		},
		{
			name:  "a running member in the first generation says nothing about an earlier run",
			start: ArchitectStart{Root: firstGenerationRoot(), MembersRun: true},
			want:  []string{ArchitectFreshTreeLabel, designCompleteCall},
			omit:  []string{"while nothing in it runs"},
		},
		{
			name:  "root's earlier phase wins over absence of a served entry",
			start: ArchitectStart{Root: takenBack},
			want:  []string{ArchitectReadmittedLabel},
			omit:  []string{ArchitectDecompositionLabel},
		},
		{
			name:  "root's earlier phase wins over a current generation wake",
			start: ArchitectStart{Root: takenBack, Served: 2},
			want:  []string{ArchitectReadmittedLabel},
		},
		{
			name:  "a carried phase wins over readmission evidence",
			start: ArchitectStart{Root: carried, Carried: true, Served: 1},
			want:  []string{ArchitectCarriedPhaseLabel},
			omit:  []string{ArchitectReadmittedLabel, designCompleteCall},
		},
		{
			name:  "a hand-over at admitted cannot supply a phase",
			start: ArchitectStart{Root: admittedRoot(), Carried: true},
			want:  []string{ArchitectFreshTreeLabel, designCompleteCall},
			omit:  []string{ArchitectCarriedPhaseLabel},
		},
		{
			name:  "a hand-over at admitted does not invalidate a report",
			start: ArchitectStart{Root: reportedRootAt(1), Carried: true},
			want:  []string{ArchitectWorkStartedLabel},
			omit:  []string{ArchitectCarriedPhaseLabel, designCompleteCall},
		},
		{
			name:  "a requested change also names the carried phase",
			start: ArchitectStart{Root: carried, Carried: true, Requested: true},
			want:  []string{RequestInstructionLabel, ArchitectCarriedPhaseLabel},
			omit:  []string{ArchitectDecompositionLabel, designCompleteCall},
		},
		{
			name:  "a requested change with no hand-over",
			start: ArchitectStart{Root: rootAt(phase.Reviewing), Requested: true},
			want:  []string{RequestInstructionLabel},
			omit:  []string{ArchitectCarriedPhaseLabel, ArchitectDecompositionLabel, designCompleteCall},
		},
		{
			name:  "a requested change handed over before it has a phase",
			start: ArchitectStart{Root: admittedRoot(), Carried: true, Requested: true},
			want:  []string{RequestInstructionLabel},
			omit:  []string{ArchitectCarriedPhaseLabel, ArchitectFreshTreeLabel, ArchitectDecompositionLabel, designCompleteCall},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := ArchitectStartTask(tc.start)
			for _, want := range tc.want {
				if !strings.Contains(task, want) {
					t.Fatalf("architect's start task is missing %q: %q", want, task)
				}
			}
			for _, forbidden := range tc.omit {
				if strings.Contains(task, forbidden) {
					t.Fatalf("architect's start task includes %q: %q", forbidden, task)
				}
			}
		})
	}
}

// A fresh wake can advance the claim's serving generation but does not retire a phase entry.
// Launch count is independent of both facts.
func TestTheArchitectTaskReadsTheRunItsArchitectServedAndNotItsLaunches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		launches, served uint64
		servedEntry      int64
		label            string
	}{
		{"a claim that launched five times and served generation 2", 5, 2, 0, ArchitectReadmittedLabel},
		{"a claim that launched twice and served nothing", 2, 0, 0, ArchitectFreshTreeLabel},
		{"a claim that launched twice and served generation 3, the run the root stands at, and no entry", 2, 3, 0, ArchitectFreshTreeLabel},
		{"a claim the upgrade settled, served entry 1 and no run", 2, 0, 1, ArchitectReadmittedLabel},
		{"a claim that served entry 1 and then generation 3, the run the root stands at", 2, 3, 1, ArchitectReadmittedLabel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Generation = 3
			seedIssue(t, pool, root)
			project, err := claim.ProjectToken(root.Project)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, given_entry, served_entry)
				values ($1, $2, $3, $4, 'architect', $5, 'session-architect', '', 'ready', 0, 0, 0, 0, $6, $7, $7)`,
				string(wakeToken(t, claim.RoleArchitect)), project, root.Tree, root.Key, int64(tc.launches), int64(tc.served),
				tc.servedEntry); err != nil {
				t.Fatalf("seed the architect's claim: %v", err)
			}
			var task string
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				start, err := ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, root)
				task = ArchitectStartTask(start)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if !strings.Contains(task, tc.label) {
				t.Fatalf("the architect's start task is %q, want the shape labelled %q", task, tc.label)
			}
			if tc.label != ArchitectReadmittedLabel && strings.Contains(task, ArchitectReadmittedLabel) {
				t.Fatalf("the architect's start task is %q, want no task of the fourth rule's shape: its claim took no task of an earlier run", task)
			}
		})
	}
}

// Whether a member of the tree runs is read from the record (ArchitectStartOf, through
// record.Store.TreeMembersRun): an issue of the root's tree other than the root, standing past
// phase.Admitted in the workflow. Each case is the root of architectEntryRoot at admitted, at
// generation 2, whose architect claim served nothing, beside one other issue:
//   - a child in planning, in the workflow, runs, so the tree ran at an earlier generation;
//   - a child at admitted waits for its first phase and runs nothing;
//   - a child in planning that Dispatch has taken out of the workflow runs nothing;
//   - a child whose phase is done runs nothing, whatever its status says;
//   - an issue in planning of another tree is no member of this one.
func TestTheArchitectStartReadsWhetherAMemberOfTheTreeRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		tree   string
		stands phase.Phase
		status string
		runs   bool
	}{
		{name: "a child in planning", stands: phase.Planning, status: "in_progress", runs: true},
		{name: "a child at admitted", stands: phase.Admitted, status: "todo"},
		{name: "a child in planning taken out of the workflow", stands: phase.Planning, status: "backlog"},
		{name: "a child whose phase is done", stands: phase.Done, status: "in_progress"},
		{name: "an issue in planning of another tree", tree: "LEGION-300", stands: phase.Planning, status: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Generation = 2
			seedIssue(t, pool, root)
			member := architectEntryRoot()
			member.Key, member.Phase, member.Status, member.Generation = "LEGION-209", tc.stands, tc.status, 1
			if tc.tree != "" {
				member.Tree = tc.tree
			}
			parent := member.Tree
			member.Parent = &parent
			// The member stands where the case names, as the workflow's moves leave it (seedAt):
			// the reader reads where it stands, so each control stands where its own case says.
			seedAt(t, pool, member, member.Phase)
			var start ArchitectStart
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				start, err = ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, root)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if start.MembersRun != tc.runs {
				t.Fatalf("the reader says a member of %s runs = %t beside %s at %s (%s), want %t",
					root.Key, start.MembersRun, member.Key, member.Phase, member.Status, tc.runs)
			}
			want := ArchitectFreshTreeLabel
			if tc.runs {
				want = ArchitectReadmittedLabel
			}
			if task := ArchitectStartTask(start); !strings.Contains(task, want) {
				t.Fatalf("the architect's start task is %q, want the shape labelled %q", task, want)
			}
		})
	}
}

// A root a hand-over carried into merging whose pull request has already merged stands in a phase
// the merge itself ended (PhaseFinished), so the promotion that opens its tree starts no merger
// (admit's startMidPhaseMembers), and its architect's task says so rather than that the daemon
// starts that phase's worker. The reader reads it from the record (ArchitectStartOf), over the
// same pull request the promotion reads. A pull request that merged into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) ended the merger's work too, but it is no merge of the
// root: it closes nothing and moves no phase (merged, transition), so the task names the base it
// merged into, says the root stays in merging and that a person closes it, as the merge's own
// notice says (otherIssueBaseReason), and never that the root moves into verifying. The control
// is the same root whose pull request is still open, whose merger the promotion does start.
func TestTheArchitectTaskOfACarriedRootInMergingReadsWhetherItsPullRequestMerged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    record.PullRequestState
		stacked  bool
		finished bool
		closing  string
	}{
		{"a pull request that has merged", record.PullRequestMerged, false, true, carriedMergedClosing},
		{"a pull request that merged into another issue's branch", record.PullRequestMerged, true, true, carriedStackedClosing},
		{"a pull request still open", record.PullRequestOpen, false, false, carriedClosing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Phase, root.Generation, root.Status = phase.Merging, 2, "retro"
			seedAt(t, pool, root, root.Phase)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: root.Key, Generation: root.Generation})
			})
			pr := record.PullRequest{State: tc.state, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/" + root.Key, HeadSHA: "head", Failing: []string{}}
			if tc.stacked {
				pr.Base, pr.MergedIntoIssueBase = "legion/LEGION-300", true
			}
			seedPR(t, pool, pr)
			// The root as every caller reads it from the store, with its running step: the merger's,
			// at the merge of its run's one task.
			stored := storedIssue(t, pool, root.Key)
			var start ArchitectStart
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				start, err = ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, stored)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if !start.Carried || start.PhaseFinished != tc.finished {
				t.Fatalf("the carried root's start = carried %t, phase finished %t; want carried, phase finished %t",
					start.Carried, start.PhaseFinished, tc.finished)
			}
			task := ArchitectStartTask(start)
			if !strings.HasSuffix(task, tc.closing) {
				t.Fatalf("the architect's start task = %q, want it to end %q", task, tc.closing)
			}
			if tc.stacked && strings.Contains(task, "verifying") {
				t.Fatalf("the architect's start task = %q; it says the root moves into verifying, which a merge into another issue's "+
					"branch never moves it to", task)
			}
		})
	}
}

func TestTheArchitectTaskOfACarriedRootNamesItsCurrentPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stands phase.Phase
		says   string
	}{
		{
			name: "the phase that came with it", stands: phase.Implementing,
			says: "LEGION-208 is yours and stands in implementing, in the run a hand-over carried it into.",
		},
		{
			name: "a phase of that run it has moved on to", stands: phase.Testing,
			says: "LEGION-208 is yours and stands in testing, in the run a hand-over carried it into.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Phase, root.Generation = tc.stands, 2
			seedIssue(t, pool, root)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: root.Key, Generation: root.Generation})
			})
			var start ArchitectStart
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				start, err = ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, root)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if !start.Carried {
				t.Fatal("the record did not identify the hand-over")
			}
			task := ArchitectStartTask(start)
			if !strings.HasPrefix(task, tc.says) {
				t.Fatalf("the architect's start task = %q, want it to begin %q", task, tc.says)
			}
			if strings.Contains(task, "the phase a hand-over carried it in at") || strings.Contains(task, designCompleteCall) {
				t.Fatalf("the architect's start task must name only the current phase and must not request a report: %q", task)
			}
		})
	}
}

// The derivation gives no task for a root past admitted under its own power: one in a working
// phase, one waiting on a person and one in accepting. Each of those is told its work by its
// phase's own role, by the resume a person's answer composes, or by the notice that moved it, so
// a first act stated here would be false. The answer is what a person decided on the tree and
// the roots that rest on its approval (TestTheArchitectTaskNamesTheRootsRestingOnItInEveryShape)
// and nothing else, the empty string where there is neither, and it carries no first-task tail.
func TestTheArchitectTaskIsNoneForARootPastAdmitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stand phase.Phase
	}{
		{"a root past admitted under its own power", phase.Planning},
		{"a root waiting on a person", phase.AwaitingPerson},
		{"a root in accepting", phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := rootAt(tc.stand)
			root.WorkStart = &record.WorkStartMark{Generation: 1, Claim: "architect"}
			start := ArchitectStart{Root: root, Served: 1}
			if got := ArchitectStartTask(start); got != "" {
				t.Fatalf("the architect's start task = %q, want none: this root is no root the derivation serves", got)
			}
			start.Decided = decidedOnTheTree
			got := ArchitectStartTask(start)
			if got != decidedOnTheTree {
				t.Fatalf("the architect's start task = %q, want the decided text alone %q", got, decidedOnTheTree)
			}
			for _, closing := range closings {
				if strings.HasSuffix(got, closing) {
					t.Fatalf("the task %q carries the closing sentence %q of a shape, want none", got, closing)
				}
			}
		})
	}
}

// A person's decision on the tree is read before the work, so it leads whichever shape the root
// gets: the decided text, a blank line, then the shape's own text.
func TestTheArchitectTaskNamesAKeptDecisionFirstInEveryShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start ArchitectStart
	}{
		{"a fresh root", ArchitectStart{Root: admittedRoot()}},
		{"a carried root", ArchitectStart{Root: rootAt(phase.Planning), Carried: true}},
		{"a root whose report is recorded", ArchitectStart{Root: reportedRootAt(2)}},
		{"a readmitted root", ArchitectStart{Root: reportedRootAt(1), Served: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bare := ArchitectStartTask(tc.start)
			tc.start.Decided = decidedOnTheTree
			if got, want := ArchitectStartTask(tc.start), decidedOnTheTree+"\n\n"+bare; got != want {
				t.Fatalf("the architect's start task =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// restingOnTheRoot is the text that names a root resting on LEGION-208's approval, as
// restingRootsTask writes it.
const restingOnTheRoot = "These roots rest on the approval of LEGION-208 and are still in the workflow: LEGION-300 (its spec step, in implementing). " +
	"The daemon refuses the sign-off and the close of LEGION-208, and holds its retro where its task has no acceptance step, while any of them is in the workflow (SIGNOFF_RESTING_ROOT_IN_WORKFLOW). " +
	"Each root's own architect, or a person, moves it."

// The roots that rest on the root's approval are named in every shape, apart from what a person
// decided (dispatch://INFRA-3320, R8): after the decided text and before the shape's own words, so
// each shape still carries its own label alone and still ends on its own closing sentence. A root
// past admitted under its own power, which the derivation gives no first act, is given them too,
// and the narrowing of a held task writes them again, whether the task is of an entry or of none
// and whether or not a decision is left, so a task with no decision left still names them.
func TestTheArchitectTaskNamesTheRootsRestingOnItInEveryShape(t *testing.T) {
	t.Parallel()
	for _, label := range append(slices.Clone(shapeLabels), ArchitectDecompositionLabel) {
		if strings.Contains(restingOnTheRoot, label) {
			t.Fatalf("the resting roots' text carries the label %q, so a task would carry a shape's label it is not of", label)
		}
	}
	for _, tc := range []struct {
		name  string
		start ArchitectStart
	}{
		{"a fresh root", ArchitectStart{Root: admittedRoot()}},
		{"a carried root", ArchitectStart{Root: rootAt(phase.Planning), Carried: true}},
		{"a root whose report is recorded", ArchitectStart{Root: reportedRootAt(2)}},
		{"a readmitted root", ArchitectStart{Root: reportedRootAt(1), Served: 1}},
		{"a root past admitted under its own power", ArchitectStart{Root: rootAt(phase.Planning), Served: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bare := ArchitectStartTask(tc.start)
			then := func(lead string) string {
				if bare == "" {
					return lead
				}
				return lead + "\n\n" + bare
			}
			tc.start.Resting = restingOnTheRoot
			task := ArchitectStartTask(tc.start)
			if want := then(restingOnTheRoot); task != want {
				t.Fatalf("the architect's start task =\n%q\nwant\n%q", task, want)
			}
			decided := tc.start
			decided.Decided = decidedOnTheTree
			if got, want := ArchitectStartTask(decided), then(decidedOnTheTree+"\n\n"+restingOnTheRoot); got != want {
				t.Fatalf("the architect's start task with a decision =\n%q\nwant\n%q", got, want)
			}
			// The held task of an entry narrowed of every decision still names the resting root, in
			// the shape the record gives the root now.
			if got, want := NarrowRootTask(tc.start, heldEntry, ""), then(restingOnTheRoot); got != want {
				t.Fatalf("the held task of an entry narrowed of every decision =\n%q\nwant\n%q", got, want)
			}
		})
	}
	// A held task of no entry is narrowed into the decisions and the resting roots alone, whatever
	// shape the record gives the root, so it is the resting roots alone where no decision is left.
	held := ArchitectStart{Root: admittedRoot(), Resting: restingOnTheRoot}
	if got := NarrowRootTask(held, 0, ""); got != restingOnTheRoot {
		t.Fatalf("the held task of no entry narrowed of every decision = %q, want the resting roots alone %q", got, restingOnTheRoot)
	}
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", childDecision())
	if got, want := NarrowRootTask(held, 0, decided), decided+"\n\n"+restingOnTheRoot; got != want {
		t.Fatalf("the held task of no entry narrowed to one decision = %q, want %q", got, want)
	}
}

// Narrowing a root architect's held task writes it again from the decisions it still names. A
// task of an entry carried the first-task instruction and keeps it, in the shape the record gives
// the root now: a decision leaving the tree says nothing about whether the tree has been taken
// up, and a rewrite that dropped the instruction would hand a fresh architect the empty task the
// instruction exists to replace. A task of no entry carried no instruction, and is the decisions'
// own text alone.
//
// What decides it is the entry and not the held task's text, which the narrowing is not given:
// whatever wording a release wrote a derived task in, the instruction is written again, so a
// closing sentence reworded by a later release costs no first act.
func TestNarrowingARootsArchitectTaskKeepsItsShape(t *testing.T) {
	t.Parallel()
	stays := childDecision()
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", stays)
	if decided == "" {
		t.Fatal("the kept decisions name nothing, so the narrowing has nothing to pin")
	}
	for _, tc := range []struct {
		name  string
		start ArchitectStart
		label string
	}{
		{
			name:  "a tree nobody has architected",
			start: ArchitectStart{Root: admittedRoot(), RequiresApproval: true},
			label: ArchitectFreshTreeLabel,
		},
		{
			name:  "a root a hand-over carried in",
			start: ArchitectStart{Root: rootAt(phase.Testing), Carried: true},
			label: ArchitectCarriedPhaseLabel,
		},
		{
			name:  "a root whose report is recorded",
			start: ArchitectStart{Root: reportedRootAt(2), RequiresApproval: true},
			label: ArchitectWorkStartedLabel,
		},
		{
			name:  "a tree that ran at an earlier generation",
			start: ArchitectStart{Root: reportedRootAt(1), RequiresApproval: true, Served: 1},
			label: ArchitectReadmittedLabel,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			whole := tc.start
			whole.Decided = decided
			narrowed := NarrowRootTask(tc.start, heldEntry, decided)
			if want := ArchitectStartTask(whole); narrowed != want {
				t.Fatalf("the narrowed task =\n%q\nwant\n%q", narrowed, want)
			}
			if !strings.Contains(narrowed, tc.label) {
				t.Fatalf("the narrowed task lost the shape labelled %q", tc.label)
			}
			if got := NarrowRootTask(tc.start, 0, decided); got != decided {
				t.Fatalf("the narrowed task of a held task of no entry = %q, want the decisions' own text %q", got, decided)
			}
		})
	}
}

// heldEntry is the phase entry a held task of these cases is of: the entry the start that queued
// it carried, which a start the derivation wrote carries wherever it hands the architect work.
const heldEntry int64 = 3

// A root that moved on while its task waited is served no first task, so the narrowing of a held
// task of an entry writes the kept decisions' own text alone: the tree has been taken up, and its
// phase's own role says what the work is.
func TestNarrowingARootsArchitectTaskThatMovedOnDropsTheInstruction(t *testing.T) {
	t.Parallel()
	stays := childDecision()
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", stays)
	moved := ArchitectStart{Root: rootAt(phase.Planning)}
	if got := NarrowRootTask(moved, heldEntry, decided); got != decided {
		t.Fatalf("the narrowed task of a root now in planning = %q, want the kept decisions' own text %q", got, decided)
	}
}

// A narrowing that leaves no decision at all writes the empty task its caller retires rather than
// sends, where the held task is of no entry and so carried no first-task instruction.
func TestNarrowingARootsKeptDecisionsToNothingWritesNoTask(t *testing.T) {
	t.Parallel()
	start := ArchitectStart{Root: admittedRoot()}
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", record.KeptDecisions{})
	if got := NarrowRootTask(start, 0, decided); got != "" {
		t.Fatalf("the narrowed task = %q, want the empty task its caller retires", got)
	}
}

func TestArchitectStartUsesRecordedDesignCompletion(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := architectEntryRoot()
	seedIssue(t, pool, root)
	// A legacy approval is not the owner's report, even if it opened the old gate.
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 1, ApprovedVersion: new(1)})

	ctx := t.Context()
	store := record.NewStore()
	readTask := func(wantRecorded bool, steps []record.DesignStep) string {
		t.Helper()
		stored := storedIssue(t, pool, root.Key)
		if (stored.WorkStart != nil) != wantRecorded {
			t.Fatalf("stored work start = %+v; want a receipt: %t", stored.WorkStart, wantRecorded)
		}
		var task string
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			start, err := ArchitectStartOf(ctx, tx, store, ghrepo.Renames{}, steps, stored)
			if err != nil {
				return err
			}
			task = ArchitectStartTask(start)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		t.Logf("work_start present: %t; rendered task: %q", stored.WorkStart != nil, task)
		return task
	}
	const operation = "`handoff_complete`"
	const approval = "Implementation waits for approval of the requirements and the Verification document."
	t.Run("needs report despite legacy approval", func(t *testing.T) {
		task := readTask(false, specGated)
		if strings.Count(task, operation) != 1 || !strings.Contains(task, "`design_complete: true`") ||
			!strings.Contains(task, "a summary, and a report as a JSON object") {
			t.Fatalf("task without a recorded design completion must request one design report: %q", task)
		}
		if !strings.Contains(task, approval) || strings.Contains(task, "design gate") {
			t.Fatalf("task must describe the implementation approval without a design gate: %q", task)
		}
	})
	t.Run("no approval project still needs report", func(t *testing.T) {
		task := readTask(false, nil)
		if strings.Count(task, operation) != 1 || strings.Contains(task, "approval") || strings.Contains(task, "design gate") {
			t.Fatalf("task without project approval must request one design report and no approval: %q", task)
		}
	})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return store.RecordWorkStart(ctx, tx, root.Key, root.Generation, record.WorkStart{
			At: time.Unix(1, 0).UTC(), Generation: root.Generation, Summary: "Design complete", Report: `{"design":"ready"}`,
		})
	})
	t.Run("recorded report is not requested again", func(t *testing.T) {
		task := readTask(true, specGated)
		if strings.Contains(task, operation) || strings.Contains(task, "design gate") ||
			!strings.Contains(task, "its design completion is already recorded") ||
			!strings.Contains(task, "Give each unreleased child its plan and release") {
			t.Fatalf("task with a recorded design completion must continue the work without requesting a report: %q", task)
		}
	})
}
