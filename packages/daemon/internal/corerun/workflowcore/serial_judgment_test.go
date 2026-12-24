package workflowcore_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The check states serial of a tester's test record changes only what a taken completion does,
// never whether the workflow core takes the completion or refuses it (spec R17). The completion
// route judges a completion before it writes the record (workflowcore.Judge) and applies it after
// the write under the same key, and only the write's answer carries the serial: a serial that
// turned a take into a refusal, or a refusal into a take, would lose a report.
//
// Each case drives one tester's completion on a test record that carries serial 3 and on its twin,
// the same completion that carries none. Each judgment's fact names no handoff record, as the
// route's judgment does, and carries the serial where its record does, so the judgment itself is
// held to the serial. A completion the core takes is judged and then applied in sequence under one
// key on one store: the judgment answers ErrTakes and leaves the key unspent and the tester's row as
// it was, and the apply takes it, by the check states on the record with a serial (the row holds
// the serial and no verdict, and the issue waits in testing for states the daemon does not hold)
// and by the verdict on its twin (the row holds the pass, and the issue moves to its review). At
// each refusal of testerRefusals the judgment and the apply each run on a copy of their own of the
// same seeded store, under the same key, since the judgment commits a refusal and spends the key of
// a spent one: each answers the case's code, the judgment and the apply answer the same, and so do
// the record with a serial and its twin. Each fail of work on main of onMainFails, which the core
// takes on either record, is judged a take on both.
//
// The faults it catches: a serial that lets the core take a completion its twin is refused (a
// return the step cannot make, taken on the record with a serial, fails the RETURN_REFUSED case);
// and a judgment of a record with a serial that applies the completion it takes (the case of the
// completion the core takes fails).
func TestTheSerialChangesNoJudgmentOfATestersCompletion(t *testing.T) {
	t.Parallel()
	t.Run("a completion the core takes", func(t *testing.T) {
		t.Parallel()
		for _, serial := range []bool{true, false} {
			r, base := testerAtTesting(t, record.PullRequest{})
			judged, applied := completionFacts(base, nil, serial)
			before := r.rows(testerRowQuery, issueKey)
			if _, err := r.judge(r.runner(), judged); !errors.Is(err, workflowcore.ErrTakes) {
				t.Fatalf("the judgment of %s answered %v, want ErrTakes: the core takes this completion", recordOf(serial), err)
			}
			if spent, row := r.spentIn(serialJudgmentKey), r.rows(testerRowQuery, issueKey); len(spent) > 0 || !reflect.DeepEqual(row, before) {
				t.Fatalf("the judgment of %s spent the key in %v and left the tester's row %v, want the key unspent and the row %v: a judgment that takes applies nothing",
					recordOf(serial), spent, row, before)
			}
			result := applyCompletion(r, r.runner(), applied)
			if result.Refusal != nil || result.Duplicate {
				t.Fatalf("the apply of %s after its judgment took it answered %+v (refusal %+v), want it taken", recordOf(serial), result, result.Refusal)
			}
			wantRow, wantPhase := []string{`(c4,,pass)`}, phase.Reviewing
			if serial {
				wantRow, wantPhase = []string{`(c4,3,"")`}, phase.Testing
			}
			if row := r.rows(testerRowQuery, issueKey); !reflect.DeepEqual(row, wantRow) {
				t.Errorf("the tester's row after the apply of %s = %v, want %v", recordOf(serial), row, wantRow)
			}
			if stands := r.rows(`select phase from issues where key = $1`, issueKey); !reflect.DeepEqual(stands, []string{string(wantPhase)}) {
				t.Errorf("the issue after the apply of %s stands in %v, want %s", recordOf(serial), stands, wantPhase)
			}
		}
	})
	for _, taken := range onMainFails {
		t.Run("taken: "+taken.name, func(t *testing.T) {
			t.Parallel()
			for _, serial := range []bool{true, false} {
				r, runner, judged, _ := taken.copyOf(t, serial)
				if _, err := r.judge(runner, judged); !errors.Is(err, workflowcore.ErrTakes) {
					t.Errorf("the judgment of %s answered %v, want ErrTakes: the core takes a fail of work on main and records its defect",
						recordOf(serial), err)
				}
			}
		})
	}
	for _, refusal := range testerRefusals {
		t.Run(refusal.code+": "+refusal.name, func(t *testing.T) {
			t.Parallel()
			judgedBy := map[bool]intake.Result{}
			appliedBy := map[bool]intake.Result{}
			for _, serial := range []bool{true, false} {
				r, runner, judged, _ := refusal.copyOf(t, serial)
				judgment, err := r.judge(runner, judged)
				if errors.Is(err, workflowcore.ErrTakes) {
					t.Fatalf("the judgment of %s took the completion, want it refused %s", recordOf(serial), refusal.code)
				}
				if err != nil {
					t.Fatalf("the judgment of %s: %v", recordOf(serial), err)
				}
				r, runner, _, applied := refusal.copyOf(t, serial)
				result := applyCompletion(r, runner, applied)
				if judgment.Refusal == nil || judgment.Refusal.Code != refusal.code {
					t.Errorf("the judgment of %s answered %+v (refusal %+v), want the refusal %s", recordOf(serial), judgment, judgment.Refusal, refusal.code)
				}
				if !reflect.DeepEqual(judgment, result) {
					t.Errorf("the judgment of %s answered %+v (refusal %+v), and its apply on a copy of the same store %+v (refusal %+v): want the same answer",
						recordOf(serial), judgment, judgment.Refusal, result, result.Refusal)
				}
				judgedBy[serial], appliedBy[serial] = judgment, result
			}
			if !reflect.DeepEqual(judgedBy[true], judgedBy[false]) {
				t.Errorf("the judgment of %s answered %+v (refusal %+v), and of %s %+v (refusal %+v): want the same answer",
					recordOf(true), judgedBy[true], judgedBy[true].Refusal, recordOf(false), judgedBy[false], judgedBy[false].Refusal)
			}
			if !reflect.DeepEqual(appliedBy[true], appliedBy[false]) {
				t.Errorf("the apply of %s answered %+v (refusal %+v), and of %s %+v (refusal %+v): want the same answer",
					recordOf(true), appliedBy[true], appliedBy[true].Refusal, recordOf(false), appliedBy[false], appliedBy[false].Refusal)
			}
		})
	}
}

// The table of refusals TestTheSerialChangesNoJudgmentOfATestersCompletion walks (testerRefusals)
// names every refusal code the workflow core's step can give a tester's completion. The test reads
// the core's non-test sources (coreRefusals) for the code each call of refuse or refuseSpent passes
// and the code each return of attestationOf or attestationReport answers. It fails for a code that
// neither testerRefusals nor refusalsNoTesterReaches names, so a refusal the core gains joins the
// table; for a listed code the sources give nowhere, so a list that outlived its code, or a scan
// blind to where a code is written, fails too; and for a code passed in a form the scan cannot read.
//
// The fault it catches: a refusal code added to the core that neither list names.
func TestTheSerialTableNamesEveryTesterRefusal(t *testing.T) {
	t.Parallel()
	codes, forwarded := coreRefusals(t)
	rows := map[string]bool{}
	for _, refusal := range testerRefusals {
		rows[refusal.code] = true
		if _, ok := refusalsNoTesterReaches[refusal.code]; ok {
			t.Errorf("%s has a row of testerRefusals and is a code no tester's completion reaches: want one of the two", refusal.code)
		}
	}
	for _, code := range slices.Sorted(maps.Keys(codes)) {
		if _, ok := refusalsNoTesterReaches[code]; !ok && !rows[code] {
			t.Errorf("the workflow core refuses with %s (%s), which neither testerRefusals nor refusalsNoTesterReaches names: "+
				"give it a row of testerRefusals, or name it a code no tester's completion reaches, with the reason",
				code, strings.Join(codes[code], ", "))
		}
	}
	for _, code := range slices.Concat(slices.Sorted(maps.Keys(rows)), slices.Sorted(maps.Keys(refusalsNoTesterReaches))) {
		if _, ok := codes[code]; !ok {
			t.Errorf("%s is listed, and the scan of %s finds no refuse, refuseSpent, attestationOf or attestationReport that gives it", code, coreWorkflowDir)
		}
	}
	for _, at := range slices.Sorted(maps.Keys(forwarded)) {
		if _, ok := refusalForwarders[at]; !ok {
			t.Errorf("the workflow core passes the refusal code %q (%s), which the scan cannot read: name where that code is written in refusalForwarders",
				at, strings.Join(forwarded[at], ", "))
		}
	}
	for _, at := range slices.Sorted(maps.Keys(refusalForwarders)) {
		if _, ok := forwarded[at]; !ok {
			t.Errorf("refusalForwarders names %q, which the scan of %s no longer finds", at, coreWorkflowDir)
		}
	}
}

// statesSerial is the check states serial of the test record each case's record with a serial
// carries: the daemon holds no state event, so the fence through it is not reached.
const statesSerial int64 = 3

// serialJudgmentKey is the event key of each case's completion, its judgment's and its apply's.
const serialJudgmentKey = "handoff:" + issueKey + ":serial-judgment"

// testerRowQuery reads the tester's phases row: the head it completed at, the serial it holds and
// its verdict.
const testerRowQuery = `select row(handoff_commit, states_serial, verdict)::text from phases where issue = $1 and role = 'tester'`

func recordOf(serial bool) string {
	if serial {
		return "the record with serial 3"
	}
	return "its twin with no serial"
}

// testerRefusal is one refusal the workflow core gives a tester's completion: its code, and the
// store and the completion of a case of it. The store is the one testerAtTesting seeds, its pull
// request pr where pr is not zero, as the store loads it, and then as shape changes the loaded
// state where the record reaches that state only through a history of writes no seed of this
// package makes (loadShaped); change makes the tester's pass at c4 the completion that is refused.
type testerRefusal struct {
	code, name string
	pr         record.PullRequest
	shape      func(*workflow.State)
	change     func(*intake.HandoffComplete)
}

// testerRefusals is a case of each refusal the workflow core gives a tester's completion
// (TestTheSerialTableNamesEveryTesterRefusal).
var testerRefusals = []testerRefusal{
	{code: "INVALID_RETURN_TO", name: "a fail naming a step below the first",
		change: func(f *intake.HandoffComplete) { testerFails(f); f.ReturnTo = -1 }},
	{code: "HANDOFF_NO_RUN", name: "a claim that serves no run",
		change: func(f *intake.HandoffComplete) { f.Serving = 0 }},
	{code: "HANDOFF_STALE_GENERATION", name: "a claim that serves an earlier generation",
		change: func(f *intake.HandoffComplete) { f.Serving = 6 }},
	{code: "HANDOFF_NOT_CURRENT_PHASE", name: "a task the plan does not hold",
		change: func(f *intake.HandoffComplete) { f.Task = "z" }},
	{code: "HANDOFF_NOT_THE_STEPS_WORKER", name: "another claim of the tester's role",
		change: func(f *intake.HandoffComplete) { f.Claim, f.OwnClaim = "legion-legion-legion-208-tester-2", false }},
	{code: "HANDOFF_RUN_SUPERSEDED", name: "a run a refused start superseded", shape: oweTheTesterAgain},
	{code: "HANDOFF_STALE_ENTRY", name: "an entry above the tester's run's",
		change: func(f *intake.HandoffComplete) { f.Entry = 2 }},
	{code: "HANDOFF_NOT_CURRENT_STEP", name: "a task that waits for its tester's agent", shape: waitForTheTestersAgent},
	{code: "TREE_LINGERING", name: "a tree that lingers", shape: func(s *workflow.State) { s.Lingers = true }},
	{code: "RETURN_REFUSED", name: "a fail naming the tester's own step",
		change: func(f *intake.HandoffComplete) { testerFails(f); f.ReturnTo = 3 }},
	{code: "FAILED_TASKS_UNEXPECTED", name: "failed tasks on a plan that attests none",
		change: func(f *intake.HandoffComplete) { f.FailedTasks = []string{"b"} }},
	{code: "FAILED_TASKS_NEED_FAILURE", name: "a pass naming a failed input", shape: attesting(nil),
		change: attestingRead(func(f *intake.HandoffComplete) { f.FailedTasks = []string{"a"} })},
	{code: "FAILED_TASK_INVALID", name: "a failed task that is no input", shape: attesting(nil),
		change: attestingRead(func(f *intake.HandoffComplete) { testerFails(f); f.FailedTasks = []string{"z"} })},
	{code: "FAILED_TASKS_REQUIRED", name: "a fail of two inputs naming none", shape: attesting(nil), change: attestingRead(testerFails)},
	{code: "ATTESTATION_WAITING", name: "a step that waits for its join",
		shape: attesting(func(s *workflow.State) { s.Tasks[2].Wait = workflow.WaitJoin }), change: attestingRead(nil)},
	{code: "ATTESTATION_INPUT_RUNNING", name: "an input that runs again",
		shape: attesting(func(s *workflow.State) { s.Tasks[1].State = workflow.TaskRunning }), change: attestingRead(nil)},
	{code: "ATTESTATION_STALE_READ", name: "a read of another join attempt", shape: attesting(nil),
		change: attestingRead(func(f *intake.HandoffComplete) { f.AttestationRead.Attempt = 0 })},
	{code: "ATTESTATION_OLD_HEAD", name: "a head no read proves the inputs of", shape: attesting(nil)},
	{code: "HANDOFF_REPORT_REQUIRED", name: "no report",
		change: func(f *intake.HandoffComplete) { f.Report = "" }},
	{code: "HANDOFF_REPORT_UNEXPECTED", name: "a report from a step whose phase ends with no handoff record", shape: testerAtAStepOfNoHandoff},
}

// onMainFails are the two forms of a tester's fail of work on main, which the workflow core takes
// on the record with a serial and on its twin alike, recording the defect as its verdict path does.
var onMainFails = []testerRefusal{
	{name: "a fail of the task whose own pull request merged",
		pr: record.PullRequest{State: record.PullRequestMerged, HeadSHA: "c4"}, change: testerFails},
	{name: "a fail naming only an input whose own pull request merged",
		shape:  attesting(func(s *workflow.State) { s.Tasks[0].PullState = workflow.PullRequestMerged }),
		change: attestingRead(func(f *intake.HandoffComplete) { testerFails(f); f.FailedTasks = []string{"a"} })},
}

// refusalsNoTesterReaches is each refusal code the workflow core's step gives that no tester's
// completion reaches, with the completion it answers.
var refusalsNoTesterReaches = map[string]string{
	"ACCEPTANCE_IS_SIGN_OFF":      "the architect's completion (report)",
	"HANDOFF_ALREADY_RECORDED":    "a merger's completion sent again that its receipt holds (servesNoRun, recoversByReceipt)",
	"HANDOFF_NO_PULL_REQUEST":     "the completion of a task that stands in implementing (attestationOf, implementsOnSettledPullRequest)",
	"FAILED_TASKS_NEED_REJECTION": "a reviewer's approval that names failed tasks (attestationOf)",
}

// testerAtTesting seeds the issue in testing, its tester's run of entry 1 given to the tester's
// claim, which serves it, and the issue's pull request pr, open at c4 where pr is zero, and answers
// the tester's pass at c4 that the completion route applies for that claim (testerPass).
func testerAtTesting(t *testing.T, pr record.PullRequest) (*rig, intake.HandoffComplete) {
	t.Helper()
	if pr.State == "" {
		pr = record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c4"}
	}
	r := newRig(t, phase.Testing)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test the work", Given: "test the work"})
	r.seedPullRequest(pr)
	token := claim.Token(runOf(t, r.load(workflow.Event{}), string(claim.RoleTester)).Claim)
	r.seedTesterClaim(token, 1)
	serving, entry := r.servingAt(token, 7)
	return r, testerPass(token, serving, entry, "rec-test", 1)
}

// copyOf seeds a store of c's own and answers it, the runner that loads it as c says, and c's
// completion on the record with a serial where serial, else on its twin: the judgment's fact and the
// apply's (completionFacts).
func (c testerRefusal) copyOf(t *testing.T, serial bool) (*rig, *workflowRunner, intake.HandoffComplete, intake.HandoffComplete) {
	t.Helper()
	r, base := testerAtTesting(t, c.pr)
	judged, applied := completionFacts(base, c.change, serial)
	return r, r.loadShaped(c.shape), judged, applied
}

// completionFacts is the completion change makes of base, as the route applies it for its
// judgment, naming no handoff record (workflowcore.Judge), and after it writes the record; each
// carries statesSerial where serial.
func completionFacts(base intake.HandoffComplete, change func(*intake.HandoffComplete), serial bool) (judged, applied intake.HandoffComplete) {
	applied = base
	if change != nil {
		change(&applied)
	}
	if serial {
		applied.StatesSerial = new(statesSerial)
	}
	judged = applied
	judged.HandoffRecord, judged.HandoffVersion, judged.Session = "", 0, ""
	return judged, applied
}

func testerFails(f *intake.HandoffComplete) {
	f.Verdict, f.Summary = workflow.VerdictFail, "two tests fail"
}

// attestingRead is change on the completion of the attesting shape's tester, beside the read the
// route proves its inputs with: the read of the tester's step of task default at c4, its run's
// entry and its join's attempt, whose inputs are a and b at the heads they passed at.
func attestingRead(change func(*intake.HandoffComplete)) func(*intake.HandoffComplete) {
	return func(f *intake.HandoffComplete) {
		f.AttestationRead = &intake.AttestationRead{Task: "default", Position: 1, Entry: f.Entry, Attempt: 1, Head: "c4",
			Inputs: map[string]string{"a": "a1", "b": "b1"}}
		if change != nil {
			change(f)
		}
	}
}

// judge applies fact under serialJudgmentKey as the completion route judges a completion before it
// writes its record: intake.ApplyFact under the source api, through the workflow core's judgment on
// runner (workflowcore.Judge).
func (r *rig) judge(runner *workflowRunner, fact intake.HandoffComplete) (intake.Result, error) {
	return intake.ApplyFact(r.t.Context(), r.facts, "api", serialJudgmentKey, fact, workflowcore.Judge(runner, serialJudgmentKey))
}

// applyCompletion applies fact under serialJudgmentKey as the completion route applies a completion
// after it writes its record: through the workflow core's completion handler on runner
// (workflowcore.Completion).
func applyCompletion(r *rig, runner *workflowRunner, fact intake.HandoffComplete) intake.Result {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.facts, "api", serialJudgmentKey, fact, workflowcore.Completion(runner, serialJudgmentKey))
	if err != nil {
		r.t.Fatalf("apply the completion: %v", err)
	}
	return result
}

// loadShaped is a new runner of the rig whose load is the production one followed by shape (the
// rig's runner where shape is nil): its step, save, carriers and spent keys are production's.
func (r *rig) loadShaped(shape func(*workflow.State)) *workflowRunner {
	if shape == nil {
		return r.runner()
	}
	return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](r.facts,
		shapedCore{ComposedCore: workflowcore.Composed(r.adapter()), shape: shape}).WithClock(r.clock)
}

type shapedCore struct {
	workflowcore.ComposedCore
	shape func(*workflow.State)
}

func (c shapedCore) Load(ctx context.Context, tx pgx.Tx, subject string, e composed.WorkflowEvent,
	kept corerun.Kept[composed.WorkflowEffect],
) (composed.WorkflowState, error) {
	s, err := c.ComposedCore.Load(ctx, tx, subject, e, kept)
	for i := range s.Issues {
		if err == nil && s.Issues[i].Issue == subject {
			c.shape(&s.Issues[i])
		}
	}
	return s, err
}

// testerRunIn is the tester's run of the highest entry in s.
func testerRunIn(s workflow.State) workflow.Run {
	var found workflow.Run
	for _, run := range testerRuns(s) {
		if run.Entry >= found.Entry {
			found = run
		}
	}
	return found
}

// oweTheTesterAgain owes the tester's step the start of the entry above its run's, which no run
// holds: a start the deployment refused, which the core keeps owed and the engine opened no run of.
func oweTheTesterAgain(s *workflow.State) {
	run := testerRunIn(*s)
	s.LastEffect++
	s.Owed = append(s.Owed, workflow.Owed{Effect: s.LastEffect, Claim: run.Claim, Task: run.Task, Place: run.Place, Role: run.Role,
		Entry: run.Entry + 1})
}

// waitForTheTestersAgent stands the tester's task waiting for its agent at its step, so the task
// runs no run there.
func waitForTheTestersAgent(s *workflow.State) {
	run := testerRunIn(*s)
	for i := range s.Tasks {
		if s.Tasks[i].ID == run.Task {
			s.Tasks[i].Wait = workflow.WaitAgent
		}
	}
}

// testerAtAStepOfNoHandoff stands the tester's step, and the run its start recorded, at the phase
// of a step that ends with no handoff record (workflow.StepPhase).
func testerAtAStepOfNoHandoff(s *workflow.State) {
	run := testerRunIn(*s)
	for i := range s.Tasks {
		if s.Tasks[i].ID == run.Task {
			s.Tasks[i].Line[run.Place-1].Phase = workflow.StepPhase
		}
	}
	for i := range s.Runs {
		if s.Runs[i].Claim == run.Claim && s.Runs[i].Entry == run.Entry {
			s.Runs[i].Phase = workflow.StepPhase
		}
	}
}

// attesting changes the loaded issue into one whose plan attests its tasks' inputs, as the core's
// own attesting fixture stands (core/workflow's attesting), and then as then changes it: tasks a and
// b implement and passed at a1 and b1, each head proved by its read; the tester's task default needs
// both, implements nothing, and runs its tester's step, its only one, which attests them, on the
// tester's run, its join of attempt 1 holding older heads.
func attesting(then func(*workflow.State)) func(*workflow.State) {
	const implementerA, implementerB = "legion-legion-legion-208-implementer", "legion-legion-legion-208-implementer-2"
	return func(s *workflow.State) {
		tester := testerRunIn(*s)
		implementing := func(id, implementer, head string) workflow.Task {
			return workflow.Task{ID: id, Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: implementer,
				Implements: true}}, At: 1, State: workflow.TaskPassed, PassedHead: head, JoinedHead: head,
				JoinedInputs: []workflow.Input{{Key: "head:" + id, Head: head}}, ReadComparedKnown: true}
		}
		s.Attests = true
		s.Tasks = []workflow.Task{
			implementing("a", implementerA, "a1"),
			implementing("b", implementerB, "b1"),
			{ID: tester.Task, Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: tester.Claim, Attests: true}},
				At: 1, State: workflow.TaskRunning, Needs: []string{"a", "b"}, JoinedHead: "c0",
				JoinedInputs: []workflow.Input{{Key: "a", Head: "a0"}, {Key: "b", Head: "b0"}}, JoinAttempt: 1,
				PullState: workflow.PullRequestOpen, PullHead: "c4"},
		}
		s.Runs = []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: implementerA, Entry: 1, Given: true},
			{Task: "b", Place: 1, Role: workflow.Implementer, Claim: implementerB, Entry: 2, Given: true},
			{Task: tester.Task, Place: 1, Role: workflow.Tester, Claim: tester.Claim, Entry: tester.Entry, Given: true},
		}
		s.Rows = nil
		if then != nil {
			then(s)
		}
	}
}

// coreWorkflowDir is the workflow core's package from this package's directory, where go test runs;
// under Bazel the test's data (core_workflow_srcs) holds its sources there.
const coreWorkflowDir = "../../core/workflow"

// refusalForwarders is each place in the workflow core's sources that passes on a refusal code it
// does not write, keyed by its function and the expression it passes (coreRefusals), with where
// that code is written.
var refusalForwarders = map[string]string{
	"refuseSpent code":          "each call of refuseSpent",
	"report code":               "each return of attestationOf",
	"attestationOf code":        "each return of attestationReport",
	"restartOut r.refusal.Code": "each call of restartRefusal, a retry's or a lost worker's refusal, which no completion is",
}

// coreRefusals reads the workflow core's non-test sources, as go test sees its package's directory,
// for the refusal code each call of refuse or refuseSpent passes and the code each return of
// attestationOf or attestationReport answers, a string or a constant of the package, with where
// each is written. A code passed in any other form is answered apart, keyed by its function and its
// expression (refusalForwarders).
func coreRefusals(t *testing.T) (codes, forwarded map[string][]string) {
	t.Helper()
	entries, err := os.ReadDir(coreWorkflowDir)
	if err != nil {
		t.Fatalf("read the workflow core's sources: %v", err)
	}
	files := token.NewFileSet()
	var parsed []*ast.File
	constants := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(coreWorkflowDir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsed = append(parsed, file)
		for _, decl := range file.Decls {
			if declared, ok := decl.(*ast.GenDecl); ok && declared.Tok == token.CONST {
				for _, spec := range declared.Specs {
					value := spec.(*ast.ValueSpec)
					for i, id := range value.Names {
						if i < len(value.Values) {
							if text, ok := stringOf(value.Values[i]); ok {
								constants[id.Name] = text
							}
						}
					}
				}
			}
		}
	}
	if len(parsed) == 0 {
		t.Fatalf("%s holds no Go source to read", coreWorkflowDir)
	}
	codes, forwarded = map[string][]string{}, map[string][]string{}
	note := func(fn string, code ast.Expr) {
		at := files.Position(code.Pos())
		where := filepath.Base(at.Filename) + ":" + strconv.Itoa(at.Line)
		text, ok := stringOf(code)
		if id, isIdent := code.(*ast.Ident); !ok && isIdent {
			text, ok = constants[id.Name]
		}
		switch {
		case !ok:
			key := fn + " " + types.ExprString(code)
			forwarded[key] = append(forwarded[key], where)
		case text != "":
			codes[text] = append(codes[text], where)
		}
	}
	for _, file := range parsed {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && slices.Contains([]string{"refuse", "refuseSpent"}, calledName(call.Fun)) {
					if len(call.Args) != 3 {
						t.Fatalf("%s calls %s with %d arguments, where the scan reads the code as the second of three",
							files.Position(call.Pos()), calledName(call.Fun), len(call.Args))
					}
					note(fn.Name.Name, call.Args[1])
				}
				return true
			})
			if fn.Name.Name != "attestationOf" && fn.Name.Name != "attestationReport" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ReturnStmt:
					if len(n.Results) != 3 {
						t.Fatalf("%s returns %d results from %s, where the scan reads the code as the second of three",
							files.Position(n.Pos()), len(n.Results), fn.Name.Name)
					}
					note(fn.Name.Name, n.Results[1])
				}
				return true
			})
		}
	}
	return codes, forwarded
}

// calledName is the name of the function or method fun calls, "" for any other callee.
func calledName(fun ast.Expr) string {
	switch fun := fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

func stringOf(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(lit.Value)
	return text, err == nil
}
