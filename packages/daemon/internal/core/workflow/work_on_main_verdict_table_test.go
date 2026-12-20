package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"testing"
)

// The report of a step's agent alone decides a step of work already on main (onMain): INFRA-3570
// spec v135, "A review round" ("No review on GitHub decides a round or passes the step"; "Work on
// main") and its line 658 ("A step that attests and fails a task whose work is already on main ...
// makes no call: its fail stands, and Legion records the defect from it"), as LEGION ruled on
// 2026-12-20 at 11:43:33Z, 11:46:41Z and 12:06:10Z, and INFRA-6532 plan v93's t-g1-wom. For a task
// whose own work is on main, a pass records nothing and the task moves on; a fail records the
// defect of each failed task on main and the task moves on, its run ending failed, and the step's
// agent is told once, under the told record of the fail. No request for changes on GitHub, on the
// task's own pull request or a linked one, records a defect, decides the round, holds the
// completion, or refuses it (FAILED_TASKS_NEED_REJECTION). The same holds of a step that attests
// work on main alone (the integration case): a request for changes there makes no fail of it.
// Each case runs with the on-main fact set on the tasks of on (onMainFact) and again without it,
// the control: the two differ in that field alone, and the control is the rule for work not on
// main, unchanged.

// wovOutcome is what a case reads of a step's answer: the refusal's code, "" for none; each
// recorded defect as "task role head"; each told record's key; the body of each role message, by
// its claim; the end of the case task's run as "result returnedTo", "" where none ends; whether the
// answer waits on the round (a review-stuck notice or a round); and the case task as the step left
// it.
type wovOutcome struct {
	refused string
	defects []string
	told    []string
	tells   []string
	ended   string
	waits   bool
	at      int64
	state   TaskState
	pass    int64
}

func wovRead(s State, effects []Effect, task string) wovOutcome {
	var o wovOutcome
	for _, f := range effects {
		switch {
		case f.Kind == EffectRefuse:
			o.refused = f.Refuse.Code
		case f.Kind == EffectRecordDefect:
			o.defects = append(o.defects, fmt.Sprintf("%s %s %s", f.Defect.Task, f.Defect.Role, f.Defect.Head))
		case f.Kind == EffectRoleMessage:
			o.tells = append(o.tells, f.Message.To+": "+f.Message.Body)
		case f.Kind == EffectEndStep && f.Step.Task == task:
			o.ended = fmt.Sprintf("%s %d", f.Step.Result, f.Step.ReturnedTo)
		case f.Kind == EffectRound, f.Kind == EffectNotice && f.Notice.Kind == NoticeReviewStuck:
			o.waits = true
		}
	}
	for _, m := range s.Told {
		o.told = append(o.told, m.Key)
	}
	for _, t := range s.Tasks {
		if t.ID == task {
			o.at, o.state, o.pass = t.At, t.State, t.Pass
		}
	}
	return o
}

func wovEqual(a, b wovOutcome) bool {
	return a.refused == b.refused && slices.Equal(a.defects, b.defects) && slices.Equal(a.told, b.told) &&
		slices.Equal(a.tells, b.tells) && a.ended == b.ended && a.waits == b.waits && a.at == b.at && a.state == b.state &&
		a.pass == b.pass
}

// wovReview is task's reviewer's completion at commit with verdict, failing the tasks of failed.
func wovReview(task, commit, verdict string, failed ...string) Event {
	r := msReviewerReport(task, commit, "rev-1")
	r.Verdict, r.FailedTasks = verdict, failed
	return NewReport(200, r)
}

// wovIntegration is c, which implements nothing and whose one step reviews a: a passed at a1 with
// its own pull request open, c joined at c1 with a at a1, c's own pull request open at c1, and c's
// reviewer's row holding d.
func wovIntegration(d ReviewDecision) State {
	s := msIntegration(PullRequestOpen, d, nil)
	c := msCIntegration()
	c.Line = []LineStep{msReviewStep}
	s.Tasks = []Task{msATask(PullRequestOpen), c}
	return s
}

// The words the step's agent is told once where its own fail of m's work, at head m1, stands.
const wovOwnFailTell = "The fail of task m's step at head m1 stands, and task m's own work is already on main, so no return can take that work back. " +
	"Legion recorded a defect of the issue for it, which the issue's next change carries."

// The words c's reviewer is told once where its fail of a, whose work is on main, at head c1,
// stands.
const wovInputFailTell = "The fail of task c's step at head c1 stands, and the work of the tasks it fails, [a], is already on main, so no return can take that work back. " +
	"Legion recorded a defect of the issue for each, which the issue's next change carries."

// wovOwnRequestWords is what the reviewer of m is told once of a request for changes on GitHub of
// pull request pull at head while m's own work is on main.
func wovOwnRequestWords(pull, head string) string { return wovRequestWordsOf("m", pull, head) }

// wovRequestWordsOf is what the reviewer of task is told once of a request for changes on GitHub of
// pull request pull at head while task's own work is on main.
func wovRequestWordsOf(task, pull, head string) string {
	return "A review of " + pull + " at head " + head + " requested changes in task " + task + "'s step. Task " + task + "'s own work is already on main, " +
		"and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. " +
		"A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back."
}

// The words c's reviewer is told once of a request for changes on GitHub of c's own pull request at
// head c1 that fails only a, whose work is on main.
const wovInputRequestTell = "A review of task c's pull request at head c1 requested changes in task c's step, and every task the request fails, [a], " +
	"is already on main, so no return can take that work back. Nothing was sent back. Complete this step with your verdict: a pass records nothing, " +
	"and a fail records a defect of the issue for each task it fails, which the issue's next change carries; name the tasks it fails where the step attests more than one."

func TestTheReportAloneDecidesAStepOfWorkOnMain(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	implReview := []LineStep{msImplStep("i"), msReviewStep}
	implReviewMerge := []LineStep{msImplStep("i"), msReviewStep, msMergeStep}
	const ownTold = "L-7:3:m:1:0:task m's pull request:m1"
	for _, c := range []struct {
		name  string
		start State
		event Event
		// task is the task the case reads, m where empty; on the tasks the fact is set on, m where empty.
		task    string
		on      []string
		want    wovOutcome
		control wovOutcome
	}{
		// G6 and G1: a pass while GitHub requests changes on m's own pull request. The request records
		// nothing and decides nothing: m's reviewer is told once that it does not decide the step, and m
		// moves past its review, its run ending passed. Its pass attests m, so m is done, as an approved
		// round leaves it (approveAttestation, then finishAttested). The control returns m to its
		// implementer, as a request for changes always did.
		{name: "a_pass_while_github_requests_changes_records_nothing_and_moves_on",
			start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true),
			event: wovReview("m", "m1", VerdictPass),
			want: wovOutcome{told: []string{ownTold}, tells: []string{"v: " + wovOwnRequestWords("task m's pull request", "m1")},
				ended: "passed 0", at: 2, state: TaskDone},
			control: wovOutcome{ended: "failed 1", at: 1, state: TaskRunning, pass: 1}},
		// G6 on a plan that does not attest: a fail with no request for changes on GitHub, an approval
		// standing there, records m's defect, tells m's reviewer once, and m goes on, its run ending
		// failed. The control moves on as the approval always did, recording nothing.
		{name: "a_fail_with_no_github_request_records_one_defect_on_a_plan_that_does_not_attest",
			start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionApproved, "m1"), nil, false),
			event: wovReview("m", "m1", VerdictFail),
			want: wovOutcome{defects: []string{"m reviewer m1"}, told: []string{ownTold}, tells: []string{"v: " + wovOwnFailTell},
				ended: "failed 0", at: 2, state: TaskDone},
			control: wovOutcome{ended: "passed 0", at: 2, state: TaskDone}},
		// G5: on a plan that attests, a fail naming m while GitHub holds an approval is taken, not
		// refused FAILED_TASKS_NEED_REJECTION, and records m's defect. The control, where GitHub still
		// decides, is refused, as before.
		{name: "a_fail_while_github_approves_is_taken_and_records_one_defect",
			start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionApproved, "m1"), nil, true),
			event: wovReview("m", "m1", VerdictFail, "m"),
			want: wovOutcome{defects: []string{"m reviewer m1"}, told: []string{ownTold}, tells: []string{"v: " + wovOwnFailTell},
				ended: "failed 0", at: 2, state: TaskPassed},
			control: wovOutcome{refused: "FAILED_TASKS_NEED_REJECTION", at: 2, state: TaskRunning}},
		// G4: a pass with no decision on GitHub moves m on, done; nothing waits on the round. The
		// control's round is stuck undecided, and waits.
		{name: "a_pass_with_no_github_decision_moves_on",
			start:   msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", ReviewDecision{}, nil, true),
			event:   wovReview("m", "m1", VerdictPass),
			want:    wovOutcome{ended: "passed 0", at: 2, state: TaskDone},
			control: wovOutcome{waits: true, at: 2, state: TaskRunning}},
		// G4: a pass while GitHub's approval is of another head moves m on, done at the head its report
		// names (passAttested). The control's round is stuck on the approval set aside.
		{name: "a_pass_while_github_approves_another_head_moves_on",
			start:   msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionApproved, "m0"), nil, true),
			event:   wovReview("m", "m1", VerdictPass),
			want:    wovOutcome{ended: "passed 0", at: 2, state: TaskDone},
			control: wovOutcome{waits: true, at: 2, state: TaskRunning}},
		// G1 and G4: a request for changes on a linked pull request records no defect and decides
		// nothing. m's reviewer is told once that it does not decide the step, and the pass moves m on
		// into its merge. The control returns m to its implementer.
		{name: "a_pass_while_a_linked_pull_request_requests_changes_records_nothing_and_moves_on",
			start: msImplementing(PullRequestOpen, implReviewMerge, 2, Reviewer, "v", msDecision(DecisionApproved, "m1"), []PullRequest{msLinkedRejected}, true),
			event: wovReview("m", "m1", VerdictPass),
			want: wovOutcome{told: []string{"L-7:3:m:1:0:o/r#13:l1"}, tells: []string{"v: " + wovOwnRequestWords("o/r#13", "l1")},
				ended: "passed 0", at: 3, state: TaskRunning},
			control: wovOutcome{ended: "failed 1", at: 1, state: TaskRunning, pass: 1}},
		// G7: m's own tester fails m, whose work is on main. Its defect is recorded, as F3 records it,
		// and the tester is told once that the work is on main, under a told record that names the
		// tester, so the reviewer's tell at the same head and entry stays its own. The control returns
		// m, telling nothing.
		{name: "a_testers_fail_of_work_on_main_tells_its_agent_once",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, true),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: wovOutcome{defects: []string{"m tester m1"}, told: []string{"L-7:3:m:tester:1:0:task m's pull request:m1"}, tells: []string{"t: " + wovOwnFailTell},
				ended: "failed 0", at: 2, state: TaskPassed},
			control: wovOutcome{ended: "failed 1", at: 1, state: TaskRunning, pass: 1}},
		// G7 with a request for changes on GitHub at the head of the fail: one defect, one tell.
		{name: "a_fail_beside_a_github_request_at_its_head_records_one_defect_and_tells_once",
			start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true),
			event: wovReview("m", "m1", VerdictFail),
			want: wovOutcome{defects: []string{"m reviewer m1"}, told: []string{ownTold}, tells: []string{"v: " + wovOwnFailTell},
				ended: "failed 0", at: 2, state: TaskPassed},
			control: wovOutcome{ended: "failed 1", at: 1, state: TaskRunning, pass: 1}},
		// G6, the integration case: c reviews a alone, and a's work is on main, so GitHub does not
		// decide c's step and c's report does (LEGION 2026-12-20 18:41Z: for an attester the work is its
		// inputs). A request for changes on c's own pull request decides nothing: c's reviewer is told
		// once, in words that name the request and leave the verdict to the agent, and c's pass moves it
		// past its one step. The control, a not on main, is GitHub's round: the request fails a and
		// returns it, as before.
		{name: "an_integration_pass_while_github_requests_changes_of_work_on_main_records_nothing",
			start: wovIntegration(msDecision(DecisionChangesRequested, "c1")), task: "c", on: []string{"a"},
			event: wovReview("c", "c1", VerdictPass),
			want: wovOutcome{told: []string{"L-7:3:c:1:1:task c's pull request:c1"}, tells: []string{"v: " + wovInputRequestTell},
				ended: "passed 0", at: 1, state: TaskPassed},
			control: wovOutcome{ended: "failed 0", at: 1, state: TaskRunning}},
		// G5 and G6, the integration case: c's reviewer fails a, whose work is on main, while GitHub
		// holds an approval of c. The fail is taken and records a's defect, c's reviewer is told once,
		// and c goes on past its one step, its run ending failed. The control is refused, as before.
		{name: "an_integration_fail_of_work_on_main_while_github_approves_records_one_defect",
			start: wovIntegration(msDecision(DecisionApproved, "c1")), task: "c", on: []string{"a"},
			event: wovReview("c", "c1", VerdictFail, "a"),
			want: wovOutcome{defects: []string{"a reviewer c1"}, told: []string{"L-7:3:c:1:1:task c's pull request:c1"},
				tells: []string{"v: " + wovInputFailTell}, ended: "failed 0", at: 1, state: TaskPassed},
			control: wovOutcome{refused: "FAILED_TASKS_NEED_REJECTION", at: 1, state: TaskRunning}},
		// G6 on a plan that does not attest: a pass while GitHub requests changes on m's own pull
		// request records nothing and moves m on, done; the reviewer is told once. The control returns m.
		{name: "a_pass_while_github_requests_changes_records_nothing_on_a_plan_that_does_not_attest",
			start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, false),
			event: wovReview("m", "m1", VerdictPass),
			want: wovOutcome{told: []string{ownTold}, tells: []string{"v: " + wovOwnRequestWords("task m's pull request", "m1")},
				ended: "passed 0", at: 2, state: TaskDone},
			control: wovOutcome{ended: "failed 1", at: 1, state: TaskRunning, pass: 1}},
		// G7 told once: a fail at a head whose told record already stands records its defect and tells
		// nothing more. The control returns m, its told record kept.
		{name: "a_fail_at_a_head_already_told_records_one_defect_and_tells_nothing",
			start: with(msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true),
				func(s *State) { s.Told = []Told{{Kind: ToldFailureOnMain, Key: ownTold}} }),
			event:   wovReview("m", "m1", VerdictFail),
			want:    wovOutcome{defects: []string{"m reviewer m1"}, told: []string{ownTold}, ended: "failed 0", at: 2, state: TaskPassed},
			control: wovOutcome{told: []string{ownTold}, ended: "failed 1", at: 1, state: TaskRunning, pass: 1}},
		// githubDecides for an attester whose own work is on main and whose input a is not: a request for
		// changes on c's own pull request decides nothing, and c's pass moves it past its one step, the
		// reviewer told once. The control returns a, as a request for changes always did.
		{name: "an_attester_on_main_passes_beside_a_request_for_changes",
			start: wovIntegration(msDecision(DecisionChangesRequested, "c1")), task: "c", on: []string{"c"},
			event: wovReview("c", "c1", VerdictPass),
			want: wovOutcome{told: []string{"L-7:3:c:1:1:task c's pull request:c1"},
				tells: []string{"v: " + wovRequestWordsOf("c", "task c's pull request", "c1")}, ended: "passed 0", at: 1, state: TaskPassed},
			control: wovOutcome{ended: "failed 0", at: 1, state: TaskRunning}},
		// The same attester on main fails a, not on main, beside an approval: the fail is taken, not
		// refused, and returns a, which is not on main. The control, where GitHub still decides, is
		// refused, as before.
		{name: "an_attester_on_main_fails_an_input_not_on_main_beside_an_approval",
			start: wovIntegration(msDecision(DecisionApproved, "c1")), task: "c", on: []string{"c"},
			event:   wovReview("c", "c1", VerdictFail, "a"),
			want:    wovOutcome{ended: "failed 0", at: 1, state: TaskRunning},
			control: wovOutcome{refused: "FAILED_TASKS_NEED_REJECTION", at: 1, state: TaskRunning}},
		// M1 (LEGION 2026-12-20 18:36Z): where GitHub does not decide (githubDecides false), the report
		// decides, so the reviewer's verdict is read there. c, whose own work is not on main, reviews a
		// alone, whose work is on main: c's reviewer completes with verdict fail and names no task. The
		// fail of c's one input stands: a's defect is recorded, c's reviewer is told once, and c goes on
		// past its one step, its run ending failed. The control, a not on main, is a round GitHub
		// decides: the verdict is read as none, and with no decision the round waits.
		{name: "an_integration_fail_verdict_of_work_on_main_naming_nothing_records_one_defect",
			start: wovIntegration(ReviewDecision{}), task: "c", on: []string{"a"},
			event: wovReview("c", "c1", VerdictFail),
			want: wovOutcome{defects: []string{"a reviewer c1"}, told: []string{"L-7:3:c:1:1:task c's pull request:c1"},
				tells: []string{"v: " + wovInputFailTell}, ended: "failed 0", at: 1, state: TaskPassed},
			control: wovOutcome{waits: true, at: 1, state: TaskRunning}},
		// M1 as the reviewer's prompt leads to it: it requests changes on GitHub, then completes with
		// verdict fail naming nothing. The verdict decides; the request does not. The control, a not on
		// main, is GitHub's round: the request fails a and returns it.
		{name: "an_integration_fail_verdict_beside_a_github_request_of_work_on_main_records_one_defect",
			start: wovIntegration(msDecision(DecisionChangesRequested, "c1")), task: "c", on: []string{"a"},
			event: wovReview("c", "c1", VerdictFail),
			want: wovOutcome{defects: []string{"a reviewer c1"}, told: []string{"L-7:3:c:1:1:task c's pull request:c1"},
				tells: []string{"v: " + wovInputFailTell}, ended: "failed 0", at: 1, state: TaskPassed},
			control: wovOutcome{ended: "failed 0", at: 1, state: TaskRunning}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			task, on := c.task, c.on
			if task == "" {
				task = "m"
			}
			if on == nil {
				on = []string{"m"}
			}
			got, effects := Step(onMainFact(c.start, true, on...), c.event)
			if o := wovRead(got, effects, task); !wovEqual(o, c.want) {
				t.Errorf("with %v's work on main the step answered %+v\nwant %+v\neffects %+v", on, o, c.want, effects)
			}
			got, effects = Step(onMainFact(c.start, false, on...), c.event)
			if o := wovRead(got, effects, task); !wovEqual(o, c.control) {
				t.Errorf("the control answered %+v\nwant %+v\neffects %+v", o, c.control, effects)
			}
		})
	}
}

// wovAttested is each attestation the attester task keeps of its place place, as "task verdict".
func wovAttested(s State, attester string, place int64) []string {
	var got []string
	for _, a := range s.Evidence {
		if a.Attester == attester && a.Position == place {
			got = append(got, a.Task+" "+a.Verdict)
		}
	}
	return got
}

// A reviewer's pass of a task whose own work is on main attests that work as a pass: its report
// alone decides the round, so no approval on GitHub turns its read into a pass (approveAttestation),
// and the task's cover at its own finish (attesterCovered) holds on the report. The control, m's
// work not on main, keeps the read the round's approval waits for.
//
// The fault it catches is a pass of work on main kept as a read, under which the task never finishes
// though its reviewer passed it.
func TestAReviewersPassOfWorkOnMainAttestsIt(t *testing.T) {
	t.Parallel()
	start := msImplementing(PullRequestOpen, []LineStep{msImplStep("i"), msReviewStep}, 2, Reviewer, "v", ReviewDecision{}, nil, true)
	got, _ := Step(onMainFact(start, true, "m"), wovReview("m", "m1", VerdictPass))
	if a := wovAttested(got, "m", 2); !slices.Equal(a, []string{"m pass"}) {
		t.Errorf("with m's work on main its reviewer's pass kept %v, want [m pass]", a)
	}
	got, _ = Step(onMainFact(start, false, "m"), wovReview("m", "m1", VerdictPass))
	if a := wovAttested(got, "m", 2); !slices.Equal(a, []string{"m read"}) {
		t.Errorf("the control kept %v, want [m read]", a)
	}
}

// A reviewer's verdict on a task whose own work is not on main gives that step nothing yet: the
// round stays GitHub's (verdictOf; INFRA-3570 plan task p-mc-review-pass widens the read), so a
// completion with the verdict fail or pass answers as one with none, in what it moves, refuses,
// records, tells and attests. The cases are a review beside an approval, beside a request for
// changes and with no decision, on a plan that attests and one that does not, and an integration
// task's review of an input.
//
// The fault it catches is a reviewer's verdict read where the round is still GitHub's, under which a
// fail beside an approval is refused or returns the work, and a pass beside a request for changes
// moves on.
func TestAReviewersVerdictOnWorkNotOnMainIsReadAsNone(t *testing.T) {
	t.Parallel()
	implReview := []LineStep{msImplStep("i"), msReviewStep}
	for _, c := range []struct {
		name  string
		start State
		task  string
	}{
		{name: "beside_an_approval", start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionApproved, "m1"), nil, true)},
		{name: "beside_a_request_for_changes", start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true)},
		{name: "with_no_decision", start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", ReviewDecision{}, nil, true)},
		{name: "beside_an_approval_on_a_plan_that_does_not_attest", start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionApproved, "m1"), nil, false)},
		{name: "an_integration_review_beside_an_approval", start: wovIntegration(msDecision(DecisionApproved, "c1")), task: "c"},
		// c's review is followed by its merge, so a pass waits at its merge's gate, where the settle
		// reads the row's verdict (settleAttestations' rejected): a verdict read there would join c again.
		{name: "an_integration_review_at_its_merge_gate_beside_an_approval", start: msIntegration(PullRequestOpen, msDecision(DecisionApproved, "c1"), nil), task: "c"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			task, commit := cmp.Or(c.task, "m"), "m1"
			if task == "c" {
				commit = "c1"
			}
			none, noneEffects := Step(c.start, wovReview(task, commit, ""))
			want := wovRead(none, noneEffects, task)
			for _, verdict := range []string{VerdictFail, VerdictPass} {
				got, effects := Step(c.start, wovReview(task, commit, verdict))
				if o := wovRead(got, effects, task); !wovEqual(o, want) {
					t.Errorf("a reviewer's verdict %s answered %+v, want %+v as with none\neffects %+v", verdict, o, want, effects)
				}
				if a, w := wovAttested(got, task, placeOf(c.start, task)), wovAttested(none, task, placeOf(c.start, task)); !slices.Equal(a, w) {
					t.Errorf("a reviewer's verdict %s kept the attestations %v, want %v as with none", verdict, a, w)
				}
			}
		})
	}
}

// placeOf is the place task stands at in s.
func placeOf(s State, task string) int64 {
	for _, t := range s.Tasks {
		if t.ID == task {
			return t.At
		}
	}
	return 0
}

// A review of a task whose own work is on main passes at the head its report names, which alone
// decides it, not at the head of an approval GitHub holds (spec v135, "A review round": "The report of
// the step's agent moves the commit that the review step read to the head at which the agent
// reported"): m's reviewer passes at m1 beside an approval of m0, and its run ends at m1 and m's
// joined head is m1.
//
// The controls are the same approval at another head than the report's on work not on main, which
// GitHub still decides as before. Where the reviewer's completion meets it, the round is stuck on the
// approval set aside and ends nothing. Where the step's wait is settled on its approval (x waits at
// its gate, its reviewer's row reported at x0 and approved at x1, its pull request's head), the step
// ends at the approval's head x1, not the report's.
//
// The faults it catches are the approval's head written over the report's for work on main (the
// case), and the report's head written over the approval's where GitHub decides (the second control).
func TestAReviewOfWorkOnMainPassesAtItsReportsHead(t *testing.T) {
	t.Parallel()
	line := []LineStep{msImplStep("i"), msReviewStep}
	ended := func(s State, effects []Effect, task string) (string, string) {
		commit := ""
		for _, f := range effects {
			if f.Kind == EffectEndStep && f.Step.Task == task {
				commit = f.Step.Commit
			}
		}
		x, _ := taskOf(s.Tasks, task)
		return commit, x.JoinedHead
	}
	start := msImplementing(PullRequestOpen, line, 2, Reviewer, "v", msDecision(DecisionApproved, "m0"), nil, true)
	got, effects := Step(onMainFact(start, true, "m"), wovReview("m", "m1", VerdictPass))
	if commit, joined := ended(got, effects, "m"); commit != "m1" || joined != "m1" {
		t.Errorf("with m's work on main its reviewer's pass at m1 beside an approval of m0 ended at %q, joined %q; want both m1", commit, joined)
	}
	got, effects = Step(onMainFact(start, false, "m"), wovReview("m", "m1", ""))
	if commit, joined := ended(got, effects, "m"); commit != "" || joined != "m1" {
		t.Errorf("the first control's completion at m1 beside an approval of m0 ended at %q, joined %q; want no end, joined m1", commit, joined)
	}
	gate := msWaitingOpen("x", line, 2, "x1",
		Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v", Commit: "x0", Completed: 250, Decision: msDecision(DecisionApproved, "x1")})
	got, effects = Step(gate, NewSettle(300))
	if commit, _ := ended(got, effects, "x"); commit != "x1" {
		t.Errorf("the second control's step, reported at x0 and approved at x1, ended at %q; want x1, the approval's head", commit)
	}
	// On main a GitHub approval does not pass the step without the report: the report alone decides
	// (spec v135, "A review round"). A task at its gate with an approved but UNCOMPLETED reviewer row
	// waits for the report; it does not move on the approval (the headless-approval path is off-main
	// only, attest.go's settle).
	noReport := msWaitingAt("x", line, 2, "x2", Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v", Decision: msDecision(DecisionApproved, "x2")})
	got, effects = Step(noReport, NewSettle(300))
	if commit, _ := ended(got, effects, "x"); commit != "" {
		t.Errorf("on main an approved but uncompleted review ended the step at %q; want no move, the report alone decides on main", commit)
	}
}

// An attester whose own work is on main waits at its merge's gate with its reviewer's completed row
// holding a request for changes on GitHub: the request decides nothing of work on main (spec v135, "A
// review round"), so the settle does not join c again; c keeps waiting at its gate for a, which is
// not done. The control, c's work not on main, is joined again for the request, as before.
//
// The fault it catches is the settle's rejection read from a GitHub request where the report alone
// decides (settleAttestations' rejected without githubDecides).
func TestARequestForChangesDoesNotJoinAnAttesterOnMainAgain(t *testing.T) {
	t.Parallel()
	start := with(msIntegration(PullRequestOpen, msDecision(DecisionChangesRequested, "c1"), nil), func(s *State) {
		s.Tasks[1].Wait = WaitAttestation
		s.Rows[0].Commit, s.Rows[0].Record, s.Rows[0].Completed = "c1", "rec-rev", 250
	})
	joins := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectJoin })
	}
	got, effects := Step(onMainFact(start, true, "c"), NewSettle(300))
	if c, _ := taskOf(got.Tasks, "c"); joins(effects) || c.JoinAttempt != 1 || c.Wait != WaitAttestation {
		t.Errorf("with c's work on main the settle joined %t, c at attempt %d waiting for %q; want no join, attempt 1, waiting for attestation", joins(effects), c.JoinAttempt, c.Wait)
	}
	got, effects = Step(onMainFact(start, false, "c"), NewSettle(300))
	if c, _ := taskOf(got.Tasks, "c"); !joins(effects) || c.JoinAttempt != 2 {
		t.Errorf("the control's settle joined %t, c at attempt %d; want a join, attempt 2", joins(effects), c.JoinAttempt)
	}
}

// Each step's agent is told once of its own fail of work on main: m's tester fails m at m1, m goes
// on to its review, and m's reviewer fails m at m1. Each is the first run of its role, so both are
// entry 1 (each role numbers its entries apart), and both fails are of one failure of m's work at m1
// (failureKey), which the runner records once. The tester is told under a told record that names
// the tester, and the reviewer under its own, so each agent hears of its fail.
//
// The fault it catches is a told record keyed without the role, under which the tester's tell stands
// for the reviewer's: the reviewer, a different agent, hears nothing of its own fail.
func TestEachStepsAgentIsToldOnceOfItsFailOfWorkOnMain(t *testing.T) {
	t.Parallel()
	line := []LineStep{msImplStep("i"), msTestStep, msReviewStep}
	start := onMainFact(msImplementing(PullRequestOpen, line, 2, Tester, "t", ReviewDecision{}, nil, false), true, "m")
	tested, testEffects := Step(start, NewReport(200, msTesterReport("m", "m1", nil)))
	reviewed, reviewEffects := Step(tested, NewReport(300, msVerdict(msReviewerReport("m", "m1", "rev-1"), VerdictFail)))
	var tells, keys []string
	for _, f := range append(slices.Clone(testEffects), reviewEffects...) {
		switch f.Kind {
		case EffectRoleMessage:
			tells = append(tells, f.Message.To+": "+f.Message.Body)
		case EffectRecordDefect:
			keys = append(keys, f.Defect.FailureKey)
		}
	}
	if want := []string{"t: " + wovOwnFailTell, "v: " + wovOwnFailTell}; !slices.Equal(tells, want) {
		t.Errorf("the tester's and the reviewer's fails of m at m1 told %q, want each agent told once: %q", tells, want)
	}
	var told []string
	for _, m := range reviewed.Told {
		told = append(told, m.Key)
	}
	if want := []string{"L-7:3:m:1:0:task m's pull request:m1", "L-7:3:m:tester:1:0:task m's pull request:m1"}; !slices.Equal(told, want) {
		t.Errorf("the told records are %q, want the reviewer's and the tester's: %q", told, want)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Errorf("the two fails recorded defects under the failure keys %q, want one key for m's work at m1", keys)
	}
	if m, _ := taskOf(reviewed.Tasks, "m"); m.At != 3 || m.State != TaskDone {
		t.Errorf("m after both fails stands at %d, %s; want past its review at 3, done", m.At, m.State)
	}
}

// The ProgressCloseSettle guard (Lean copy): a review of a task whose own work is on main, waiting at
// its gate with a completed reviewer row that GitHub requested changes on, is MOVED ON by the settle,
// not held as a stall. The settle's `rejected` is false there (verdictOf gives no fail, and the
// request decides nothing of work on main), and the review-stall at settleAttestations is guarded by
// `!onMain(t)`, so an on-main task falls through to moveOn. So the copy's stall set does not widen for
// this state: it proves progress by a frame fact, and the documented stall stays as it is. Both an
// implementing task (m, review is its last step) and an attester (c reviews a, a done) move on.
//
// The fault it catches is the settle holding a review of work on main as a stall, which would be a new
// Go stall from this PR's settle change — a defect to fix in the Go, not an exclusion to widen in the
// copy.
func TestTheSettleMovesAReviewOfWorkOnMainWithARequestForChanges(t *testing.T) {
	t.Parallel()
	moved := func(s State, effects []Effect, task string) bool {
		x, _ := taskOf(s.Tasks, task)
		ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Task == task })
		return ended && x.Wait != WaitAttestation
	}
	line := []LineStep{msImplStep("i"), msReviewStep}
	m := msWaitingAt("m", line, 2, "m1",
		Row{Task: "m", Place: 2, Role: Reviewer, Claim: "v", Commit: "m1", Record: "rec-rev", Completed: 250,
			Decision: msDecision(DecisionChangesRequested, "m1")})
	if got, effects := Step(m, NewSettle(300)); !moved(got, effects, "m") {
		x, _ := taskOf(got.Tasks, "m")
		t.Fatalf("the settle left the implementing task m at %+v with effects %+v; want it moved on, not stalled on the request", x, effects)
	}
	c := with(msIntegration(PullRequestMerged, msDecision(DecisionChangesRequested, "c1"), nil), func(s *State) {
		s.Tasks[0].State = TaskDone
		s.Tasks[1].Wait = WaitAttestation
		s.Rows[0].Commit, s.Rows[0].Record, s.Rows[0].Completed = "c1", "rec-rev", 250
	})
	if got, effects := Step(onMainFact(c, true, "c"), NewSettle(300)); !moved(got, effects, "c") {
		x, _ := taskOf(got.Tasks, "c")
		t.Fatalf("the settle left the attester c at %+v with effects %+v; want it moved on, not stalled on the request", x, effects)
	}
}

// The off-main counterpart of the state above, which lane B's ProgressCloseSettle proof surfaced: a
// task whose own work is NOT on main, waiting at its gate with a completed reviewer row that carries
// verdict fail but holds no GitHub decision. Off main the reviewer's verdict is read as none
// (verdictOf; LEGION 2026-12-20: off main the round stays GitHub's, INFRA-3570 plan task
// p-mc-review-pass widens that later), so the settle's `rejected` is false and the review-stall holds
// the task: it WAITS for GitHub to decide, the same wait a reviewer with no verdict always had. This
// state was unreachable before this PR, because a reviewer could send no verdict. It is not a
// deadlock from this PR; the task waits for the GitHub decision the round still needs. The copy's
// ProgressCloseSettle must characterize this as the GitHub-wait stall, which is an owner decision, so
// this witness records the Go behavior (a stall) for that decision, it does not assert a fix.
func TestTheSettleWaitsForGitHubOnAReviewerFailOffMain(t *testing.T) {
	t.Parallel()
	stalled := func(s State, effects []Effect, task string) bool {
		x, _ := taskOf(s.Tasks, task)
		ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Task == task })
		joined := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectJoin })
		return !ended && !joined && x.Wait == WaitAttestation
	}
	c := with(msIntegration(PullRequestOpen, ReviewDecision{}, nil), func(s *State) {
		s.Tasks[0].State = TaskDone
		s.Tasks[1].Wait = WaitAttestation
		s.Rows[0].Commit, s.Rows[0].Record, s.Rows[0].Completed, s.Rows[0].Verdict = "c1", "rec-rev", 250, VerdictFail
	})
	if got, effects := Step(onMainFact(c, false, "c"), NewSettle(300)); !stalled(got, effects, "c") {
		x, _ := taskOf(got.Tasks, "c")
		t.Fatalf("off main, the settle left the attester c at %+v with effects %+v; the witness records whether Go stalls (waits for GitHub) or moves it", x, effects)
	}
}

// passAttested's off-main approval-head clause (attest.go): a review passes at the head its approval
// names, not the head its report read. c reviews a: a passed at a1, c's join c1 contains a1, c's own
// pull request approves c1, and c's reviewer reports at a1 (reviewing a's head). Off main the round
// passes on the approval, and c's step passes at c1 — c's own approved head — so c.PassedHead and
// c.JoinedHead are c1, not a1. On main the same review would pass at the report head
// (TestAReviewOfWorkOnMainPassesAtItsReportsHead).
//
// The fault it catches is passAttested reading the report head off main (head = row.Commit): then
// c.PassedHead and c.JoinedHead become a1, the reviewed input's head, not c's approved head.
func TestAnAttestersReviewPassesAtItsApprovalHeadOffMain(t *testing.T) {
	t.Parallel()
	got, effects := Step(wovIntegration(msDecision(DecisionApproved, "c1")), wovReview("c", "a1", ""))
	c, _ := taskOf(got.Tasks, "c")
	ended := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Task == "c" })
	if !ended || c.PassedHead != "c1" || c.JoinedHead != "c1" {
		t.Fatalf("off main, c's review (approved c1, reported a1) left c passed %q joined %q, ended %t; want both c1 and an end_step", c.PassedHead, c.JoinedHead, ended)
	}
}

// The off-main reviewer-fail wait is not silent (the owner's condition on the ProgressCloseSettle
// exclusion): a reviewer that completes off main with a fail verdict and no GitHub decision leaves the
// round undecided — the verdict is read as none off main — and Legion tells the owner a review-stuck
// notice, exactly as for a reviewer who completed with no verdict. If neither told, the wait would be
// a quiet stall, a Go defect; this test fails in that case.
func TestAReviewerFailOffMainWithNoDecisionTellsTheStuckRound(t *testing.T) {
	t.Parallel()
	toldStuck := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(f Effect) bool {
			return f.Kind == EffectNotice && f.Notice.Kind == NoticeReviewStuck && f.Notice.To != ""
		})
	}
	start := msImplementing(PullRequestOpen, []LineStep{msImplStep("i"), msReviewStep}, 2, Reviewer, "v", ReviewDecision{}, nil, true)
	_, noneEffects := Step(onMainFact(start, false, "m"), wovReview("m", "m1", ""))
	if !toldStuck(noneEffects) {
		t.Fatalf("a reviewer completing off main with no verdict and no decision told no review-stuck notice to the owner: %+v", noneEffects)
	}
	_, failEffects := Step(onMainFact(start, false, "m"), wovReview("m", "m1", VerdictFail))
	if !toldStuck(failEffects) {
		t.Fatalf("a reviewer completing off main with a fail verdict and no decision told no review-stuck notice to the owner (a silent stall): %+v", failEffects)
	}
}

// The linked tell's told key names the head the linked review DECIDED at, not the linked pull
// request's current head, so the engine's told key (which keys on the decision head too,
// attestation.go) and the core's are one even after a push moves the linked head past the decision.
// m's own work is on main; its round holds a linked request for changes whose decision is at l1 while
// the linked pull request's head has moved to l2.
//
// The fault it catches is rejectedPull keying on the linked pull request's head (l2): the key then
// differs from the engine's, and one linked request tells twice.
func TestTheLinkedTellKeysOnTheDecisionHeadNotTheMovedPullHead(t *testing.T) {
	t.Parallel()
	moved := msLinkedRejected
	moved.Head = "l2"
	moved.Decision.Head = "l1"
	start := msImplementing(PullRequestOpen, []LineStep{msImplStep("i"), msReviewStep, msMergeStep}, 2, Reviewer, "v",
		msDecision(DecisionApproved, "m1"), []PullRequest{moved}, true)
	got, _ := Step(onMainFact(start, true, "m"), wovReview("m", "m1", VerdictPass))
	var told []string
	for _, mk := range got.Told {
		told = append(told, mk.Key)
	}
	if want := "L-7:3:m:1:0:o/r#13:l1"; !slices.Contains(told, want) {
		t.Fatalf("the linked request's told key is %q, want one keyed on the decision head %q", told, want)
	}
}

// L3 (LEGION 2026-12-20 18:36Z): a reviewer's completion whose verdict is pass and that names failed
// tasks contradicts itself, and is refused FAILED_TASKS_NEED_FAILURE, the tester's rule reused. c
// reviews a (a not on main, no decision); c's reviewer passes naming a. The controls: the tester's
// same report (t tests a and c, passes naming a) is refused the same code, and a reviewer's
// completion with no verdict naming a is taken as a fail of a, kept in c's evidence.
//
// The fault it catches is a reviewer's explicit pass taken as a fail because it named a task, which
// on main would record a defect against the reviewer's pass.
func TestAReviewersPassNamingAFailedTaskIsRefusedAsATestersIs(t *testing.T) {
	t.Parallel()
	refused := func(effects []Effect) string {
		for _, f := range effects {
			if f.Kind == EffectRefuse {
				return f.Refuse.Code
			}
		}
		return ""
	}
	_, effects := Step(wovIntegration(ReviewDecision{}), wovReview("c", "c1", VerdictPass, "a"))
	if code := refused(effects); code != "FAILED_TASKS_NEED_FAILURE" {
		t.Errorf("a reviewer's pass naming a was answered %q (effects %+v), want FAILED_TASKS_NEED_FAILURE", code, effects)
	}
	// The same report beside a request for changes on GitHub, where GitHub decides the step (a off
	// main) and where it does not (a on main): the request does not make the report's own pass a fail.
	requested := wovIntegration(msDecision(DecisionChangesRequested, "c1"))
	for _, on := range []bool{false, true} {
		if _, effects := Step(onMainFact(requested, on, "a"), wovReview("c", "c1", VerdictPass, "a")); refused(effects) != "FAILED_TASKS_NEED_FAILURE" {
			t.Errorf("a reviewer's pass naming a beside a request for changes (a on main %t) was answered %q, want FAILED_TASKS_NEED_FAILURE", on, refused(effects))
		}
	}
	tester := msTReport()
	tester.Verdict, tester.FailedTasks = VerdictPass, []string{"a"}
	if _, effects := Step(mfAttester(), NewReport(200, tester)); refused(effects) != "FAILED_TASKS_NEED_FAILURE" {
		t.Errorf("the control, a tester's pass naming a, was answered %q, want FAILED_TASKS_NEED_FAILURE", refused(effects))
	}
	got, effects := Step(wovIntegration(ReviewDecision{}), wovReview("c", "c1", "", "a"))
	if code := refused(effects); code != "" {
		t.Fatalf("the control, a reviewer naming a with no verdict, was refused %q, want it taken", code)
	}
	if got := wovAttested(got, "c", 1); !slices.Equal(got, []string{"a fail"}) {
		t.Errorf("the control, a reviewer naming a with no verdict, kept %v, want a's fail", got)
	}
}

// A review step GitHub does not decide, of an attester whose own work is not on main, passes at the
// head its review read, the attester's joined head: c reviews a, whose work is on main; c joined at
// c1, its pull request stands at c1, c's reviewer had approved c0, and the reviewer completes at c1
// naming nothing. c's report decides, so c passes at c1 (its passed and joined heads, and its step's
// end), and its gate can open on a current head. The control, a not on main, is GitHub's round: the
// approval of c0 is set aside at the pull request's head c1, so the round waits and nothing ends.
//
// The fault it catches is the set-aside approval's head written as c's joined head, which leaves c
// waiting at its merge's gate for a head its pull request no longer has.
func TestAReportDecidedAttesterPassesAtTheHeadItsReviewRead(t *testing.T) {
	t.Parallel()
	start := wovIntegration(msDecision(DecisionApproved, "c0"))
	got, effects := Step(onMainFact(start, true, "a"), wovReview("c", "c1", ""))
	c, _ := taskOf(got.Tasks, "c")
	end := ""
	for _, f := range effects {
		if f.Kind == EffectEndStep && f.Step.Task == "c" {
			end = f.Step.Commit
		}
	}
	if c.JoinedHead != "c1" || end != "c1" {
		t.Errorf("with a on main, c approved at c0 and reported at c1 joined %q and ended at %q; want both c1, its pull request's head", c.JoinedHead, end)
	}
	got, effects = Step(onMainFact(start, false, "a"), wovReview("c", "c1", ""))
	if o := wovRead(got, effects, "c"); o.ended != "" || !o.waits {
		t.Errorf("the control, a not on main, answered %+v; want its round waiting, nothing ended", o)
	}
}

// A GitHub approval does not stand a step GitHub does not decide (the settle, attest.go): c, whose
// one step reviews a, waits for attestation at that step, a's work is on main, and c's reviewer row
// holds only the reviewer's own approval at c1, no completion. The settle leaves c waiting for its
// report; it neither moves c on nor reads the approval as its step's work. The control, a not on
// main, is the headless-approval path: the approval stands the step, and c's step ends.
//
// The fault it catches is the settle's approval read keyed on the attester's own work alone, under
// which GitHub's approval still stands a step whose report decides.
func TestAnApprovalDoesNotStandAReportDecidedAttestersStep(t *testing.T) {
	t.Parallel()
	start := with(wovIntegration(msDecision(DecisionApproved, "c1")), func(s *State) {
		s.Tasks[1].Wait = WaitAttestation
	})
	moved := func(s State, effects []Effect) bool {
		c, _ := taskOf(s.Tasks, "c")
		return c.Wait != WaitAttestation || slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Task == "c" })
	}
	if got, effects := Step(onMainFact(start, true, "a"), NewSettle(300)); moved(got, effects) {
		t.Errorf("with a on main, the settle moved c on its reviewer's approval alone: %+v", effects)
	}
	if got, effects := Step(onMainFact(start, false, "a"), NewSettle(300)); !moved(got, effects) {
		t.Errorf("the control, a not on main, left c waiting on its reviewer's approval: %+v", effects)
	}
}

// wovPushed is c moved on to its gate by a completed review at c1, its own pull request then pushed
// to c2 outside Legion where pushed holds (the loader's record of c's pull request), on line, with
// its reviewer's row holding d.
func wovPushed(line []LineStep, d ReviewDecision, pushed bool) State {
	s := msIntegration(PullRequestOpen, d, nil)
	s.Tasks[1].Line = line
	s.Tasks[1].Wait = WaitAttestation
	s.Rows[0].Commit, s.Rows[0].Record, s.Rows[0].Completed = "c1", "rec-rev", 250
	if pushed {
		s.Tasks[1].PullHead, s.PullRequest.Head = "c2", "c2"
	}
	return s
}

// The path GitHub decides, pinned: c reviews a, a not on main, and c's reviewer approved c's pull
// request at c1, the head c's review passed at. A push outside Legion then moves the pull request to
// c2. The approval names a head the pull request left (approvalStands), so the settle holds c at its
// review and does not move it on, and c is not joined again: its merge waits for an approval at c2
// (the merge's gate also reads c's passed head against its pull request's, passedHeadCurrent). The
// control, no push, moves c on.
func TestAPushAfterTheApprovalHoldsTheGitHubDecidedAttester(t *testing.T) {
	t.Parallel()
	review := []LineStep{msReviewStep}
	ended := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep && f.Step.Task == "c" })
	}
	joined := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectJoin })
	}
	if _, effects := Step(wovPushed(review, msDecision(DecisionApproved, "c1"), true), NewSettle(300)); ended(effects) || joined(effects) {
		t.Errorf("after a push to c2, the settle moved or joined c on its approval of c1: %+v", effects)
	}
	if _, effects := Step(wovPushed(review, msDecision(DecisionApproved, "c1"), false), NewSettle(300)); !ended(effects) {
		t.Errorf("the control, no push, did not move c on its approval of c1: %+v", effects)
	}
}

// The same push where c's report decides its step (a on main): the report decided only for the head
// c's review read, c1, so once c's pull request leaves it the pass no longer stands for the new head.
// The settle sends c back to its review (joined again, its attempt raised), so its reviewer's next
// start reads c2, and the merge never takes a head no report read. The control, no push, keeps c at
// its gate at c1, not joined again.
//
// The fault it catches is the report-decided gate taking, or waiting forever on, a head its review
// never read.
func TestAPushAfterTheReportSendsAReportDecidedAttesterBackToReview(t *testing.T) {
	t.Parallel()
	line := []LineStep{msReviewStep, msMergeStep}
	merged := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectTakeMerge })
	}
	got, effects := Step(onMainFact(wovPushed(line, ReviewDecision{}, true), true, "a"), NewSettle(300))
	c, _ := taskOf(got.Tasks, "c")
	if merged(effects) || c.JoinAttempt != 2 || c.Wait == WaitAttestation || !slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectJoin }) {
		t.Errorf("after a push to c2, c is %+v with effects %+v; want it joined again (attempt 2) for a review of c2, no merge", c, effects)
	}
	got, effects = Step(onMainFact(wovPushed(line, ReviewDecision{}, false), true, "a"), NewSettle(300))
	c, _ = taskOf(got.Tasks, "c")
	if c.JoinAttempt != 1 || c.JoinedHead != "c1" || slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectJoin }) {
		t.Errorf("the control, no push, left c at %+v with effects %+v; want it at its gate at c1, not joined again", c, effects)
	}
}
