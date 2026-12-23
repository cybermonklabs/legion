package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	cImplA = "LEG-7/impl-a"
	cImplB = "LEG-7/impl-b"
	cImplD = "LEG-7/impl-d"
)

func TestStepAttest(t *testing.T) {
	t.Parallel()
	for _, c := range attestSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

func TestTheAttestationHeadReadersUseTheCurrentPlan(t *testing.T) {
	t.Parallel()
	implementation := []LineStep{{Phase: Implementing, Role: Implementer, Implements: true}}
	a := Task{ID: "a", State: TaskDone, PassedHead: "head-a", Line: implementation}
	b := Task{ID: "b", State: TaskDone, PassedHead: "head-b", Line: implementation}
	k := Task{ID: "k", State: TaskDone, Needs: []string{"a"}, AttestationTargets: []string{"a"}, Line: []LineStep{{Attests: true}}}
	m := Task{ID: "m", State: TaskRunning, At: 1, Line: implementation, Needs: []string{"a"},
		JoinedHead: "head-m", JoinedInputs: []Input{{Key: "attestation:a:k:1", Head: "head-k"}}}
	for _, tc := range []struct {
		name   string
		c      Task
		needed []Input
		hasAll bool
	}{
		{"kept the step", Task{ID: "c", Needs: []string{"a"}, AttestationTargets: []string{"a"}, Line: []LineStep{{Attests: true}}},
			[]Input{{Key: "attestation:a:c:1", Head: "head-c"}, {Key: "attestation:a:k:1", Head: "head-k"}}, false},
		{"dropped the step", Task{ID: "c", Needs: []string{"a"}, AttestationTargets: []string{"a"}, Line: []LineStep{{Role: "acceptance"}}},
			[]Input{{Key: "attestation:a:k:1", Head: "head-k"}}, true},
		{"kept the step for a different input", Task{ID: "c", Needs: []string{"a", "b"}, AttestationTargets: []string{"b"}, Line: []LineStep{{Attests: true}}},
			[]Input{{Key: "attestation:a:k:1", Head: "head-k"}}, true},
		{"moved the step", Task{ID: "c", Needs: []string{"a"}, AttestationTargets: []string{"a"}, Line: []LineStep{{Role: "acceptance"}, {Attests: true}}},
			[]Input{{Key: "attestation:a:k:1", Head: "head-k"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.c
			c.State = TaskDone
			s := State{Issue: "LEG-7", Generation: 1, Attests: true, Tasks: []Task{a, b, c, k, m}, Evidence: []Attestation{
				{Task: "a", Attester: "c", Position: 1, SourceHead: "head-a", ReadHead: "head-c", Verdict: VerdictPass},
				{Task: "a", Attester: "k", Position: 1, SourceHead: "head-a", ReadHead: "head-k", Verdict: VerdictPass},
			}, Runs: []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true}}}
			if got := neededAttestationHeads(s, m); !slices.Equal(got, tc.needed) {
				t.Errorf("heads the ancestry read compares = %v, want %v", got, tc.needed)
			}
			if got := containsAttestationHeads(s, m); got != tc.hasAll {
				t.Errorf("the gate says the read has every required head = %t, want %t", got, tc.hasAll)
			}

			// M has just become eligible for notices. No earlier mark can hide a stale one.
			next, effects := Step(s, NewSettle(100))
			var notices []string
			for _, e := range effects {
				if e.Kind == EffectTell && e.Tell.Task == "m" {
					notices = append(notices, e.Tell.Why)
				}
			}
			if len(notices) != len(tc.needed) {
				t.Fatalf("the settle sent M notices %q, want one for each head in %v", notices, tc.needed)
			}
			for _, in := range tc.needed {
				if !slices.ContainsFunc(notices, func(body string) bool {
					return strings.Contains(body, "attestation at head "+in.Head+" ")
				}) {
					t.Errorf("the settle did not tell M about %s: %q", in.Head, notices)
				}
			}
			if _, effects := Step(next, NewSettle(101)); slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectTell && e.Tell.Task == "m"
			}) {
				t.Errorf("a second settle sent M another notice: %+v", effects)
			}
		})
	}
}

func TestExplicitAttestationTargetsKeepKnownImplementingTasksInSelectionOrder(t *testing.T) {
	t.Parallel()
	s := attesting()
	s.Tasks = append(s.Tasks, Task{ID: "plain"})
	s.Tasks[2].Needs = []string{"a"}
	s.Tasks[2].AttestationTargets = []string{"b", "c", "plain", "missing", "a", "b"}
	if got := attestedInputs(s, s.Tasks[2], 1); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("attested inputs = %q, want [b a]", got)
	}
}

// A need alone attests nothing, nor does an entry that names a task with no implementation.
func TestAnAttesterAttestsOnlyItsOwnAndListedImplementation(t *testing.T) {
	t.Parallel()
	s := attesting()
	s.Tasks[2].AttestationTargets = nil
	if got := attestedInputs(s, s.Tasks[2], 1); len(got) != 0 {
		t.Errorf("with no attests, c's tester attests %q, want nothing", got)
	}
	s.Tasks = append(s.Tasks, Task{ID: "plain", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}})
	s.Tasks[2].Needs = []string{"a", "b", "plain"}
	s.Tasks[2].AttestationTargets = []string{"plain", "b"}
	if got := attestedInputs(s, s.Tasks[2], 1); !slices.Equal(got, []string{"b"}) {
		t.Errorf("attested inputs = %q, want [b]: plain has no implementation step", got)
	}
	m := mergingTask()
	if got := attestedInputs(m, m.Tasks[0], 2); !slices.Equal(got, []string{"m"}) {
		t.Errorf("m's tester after its implementer attests %q, want its own task m", got)
	}
}

func TestIntegrationWithoutAttestsDoesNotAttestItsNeeds(t *testing.T) {
	t.Parallel()
	s := attesting()
	s.Tasks[2].AttestationTargets = nil

	got, effects := Step(s, NewReport(200, cReport(nil)))
	if len(got.Evidence) != 0 || !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Task == "c" && e.Step.Result == ResultPassed
	}) {
		t.Errorf("c's pass recorded %v, want no evidence and a passed step; effects %+v", got.Evidence, effects)
	}

	r := cReport(cFail)
	r.FailedTasks = []string{"a"}
	got, effects = Step(s, NewReport(200, r))
	if len(got.Evidence) != 0 || len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "FAILED_TASKS_UNEXPECTED" {
		t.Errorf("failure naming a need recorded %v, want no evidence and FAILED_TASKS_UNEXPECTED; effects %+v", got.Evidence, effects)
	}
}

func TestAnEarlyCriticAttestsNoWork(t *testing.T) {
	t.Parallel()
	s := attesting()
	s.Tasks = s.Tasks[:3]
	s.PlanRoles = []string{trCritic}
	critic := LineStep{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview, Attests: true}
	tester := s.Tasks[2].Line[0]
	c := &s.Tasks[2]
	c.Line = []LineStep{critic, {Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true}, tester}
	c.Needs, c.AttestationTargets = []string{"b"}, []string{"b"}
	c.JoinedHead, c.JoinedInputs = "c1", []Input{{Key: "b", Head: "b1"}}
	s.Runs = append(s.Runs[:2], Run{Task: "c", Place: 1, Role: trCritic, Claim: trClaim, Entry: 1, Given: true, ReviewType: true})

	if got := attestedInputs(s, *c, 1); len(got) != 0 {
		t.Errorf("critic before implementation attests %q, want nothing", got)
	}
	if got := attestedInputs(s, *c, 3); !slices.Equal(got, []string{"c", "b"}) {
		t.Errorf("tester after implementation attests %q, want [c b]", got)
	}

	report := trCriticReport("c1")
	report.Task = "c"
	got, effects := Step(s, NewReport(200, report))
	if len(got.Evidence) != 0 || got.Tasks[2].At != 2 {
		t.Errorf("critic's pass recorded %+v and moved c to %d, want no evidence and place 2; effects %+v",
			got.Evidence, got.Tasks[2].At, effects)
	}
}

func TestListedInputMoveDoesNotScheduleRejoin(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"settle sees the moved head", "a stale report sees the moved head"} {
		t.Run(name, func(t *testing.T) {
			s := attesting()
			s.PlanRoles = []string{trCritic}
			c := &s.Tasks[2]
			c.Line = []LineStep{
				{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview, Attests: true},
				{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
				c.Line[0],
			}
			c.At, c.PassedHead, c.JoinedHead = 3, "c1", "c1"
			c.Needs, c.AttestationTargets = []string{"a"}, []string{"a"}
			c.JoinedInputs = []Input{{Key: "a", Head: "a1"}}
			s.Tasks[0].PassedHead, s.Tasks[0].JoinedHead = "a2", "a2"
			s.Runs[2].Place = 3
			event := NewSettle(200)
			reported := name == "a stale report sees the moved head"
			if reported {
				event = NewReport(200, cReport(func(r *Report) {
					r.Read.Position = 3
					r.Read.Inputs = []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}
				}))
			}
			got, effects := Step(s, event)
			queuedJoin := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "c" })
			if task := got.Tasks[2]; task.At != 3 || task.PassedHead != "c1" || task.Wait != "" ||
				task.JoinAttempt != s.Tasks[2].JoinAttempt || queuedJoin || len(owedTasks(effects)) != 0 {
				t.Fatalf("the changed input moved C or queued work: place %d, wait %q, effects %+v", task.At, task.Wait, effects)
			}
			if reported && (len(got.Applied) != 0 || !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectRefuse && e.Refuse.Code == "ATTESTATION_STALE_READ"
			})) {
				t.Fatalf("the stale report was not refused unspent: %+v", effects)
			}
		})
	}
}

func TestStoredEarlyTesterGatesListedWork(t *testing.T) {
	t.Parallel()
	start := func() State {
		s := attesting()
		c := &s.Tasks[2]
		c.Line = append(c.Line, LineStep{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true})
		c.Needs, c.AttestationTargets = []string{"a"}, []string{"a"}
		c.JoinedHead, c.JoinedInputs = "a1", []Input{{Key: "a", Head: "a1"}}
		return s
	}
	t.Run("A waits for the only tester", func(t *testing.T) {
		s, _ := Step(start(), NewSettle(150))
		if a := s.Tasks[0]; a.State != TaskPassed {
			t.Errorf("A was %s before C's first pass, want passed", a.State)
		}
		r := cReport(func(r *Report) { r.Commit, r.Read = "a1", AttestationRead{} })
		got, _ := Step(s, NewReport(200, r))
		if a, ok := evidenceOf(got.Evidence, "a", "c", 1); !ok || a.SourceHead != "a1" || a.Verdict != VerdictPass ||
			got.Tasks[0].State != TaskDone || got.Tasks[2].At != 2 {
			t.Fatalf("C's test did not pass A at a1 before continuing to implementation: A %s, C at %d, evidence %+v", got.Tasks[0].State, got.Tasks[2].At, a)
		}
	})
}

func TestAnImplementingTestAttestsItsOwnAndListedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		needs      []string
		failed     []string
		verdict    string
		err        string
		wantInput  TaskState
		wantPlace  int64
		wantStarts []string
	}{
		{name: "pass", needs: []string{"a"}, verdict: VerdictPass, wantInput: TaskDone, wantPlace: 2},
		{name: "pass with a listed task outside needs", verdict: VerdictPass, wantInput: TaskDone, wantPlace: 2},
		{name: "input fails", needs: []string{"a"}, failed: []string{"a"}, verdict: VerdictFail, wantInput: TaskPassed, wantPlace: 1, wantStarts: []string{"m"}},
		{name: "own work fails", needs: []string{"a"}, failed: []string{"m"}, verdict: VerdictFail, wantInput: TaskPassed, wantPlace: 1, wantStarts: []string{"m"}},
		{name: "both fail", needs: []string{"a"}, failed: []string{"m", "a"}, verdict: VerdictFail, wantInput: TaskPassed, wantPlace: 1, wantStarts: []string{"m"}},
		{name: "unnamed failure", verdict: VerdictFail, err: "FAILED_TASKS_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := mergingTask()
			s.Tasks[0].Line = s.Tasks[0].Line[:2]
			s.Tasks[0].JoinAttempt = 1
			s.Tasks[0].Needs = tc.needs
			s.Tasks[0].AttestationTargets = []string{"a"}
			s.Tasks = append(s.Tasks, attesting().Tasks[0])
			r := mReport(true)
			r.Verdict, r.FailedTasks = tc.verdict, tc.failed
			if tc.verdict == VerdictFail {
				r.Body = failBody
			}
			r.Read.Attempt = 1
			r.Read.Inputs = []Input{{Key: "a", Head: "a1"}, {Key: "m", Head: "m1"}}
			got, effects := Step(s, NewReport(200, r))
			if tc.err != "" {
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != tc.err || len(got.Evidence) != 0 {
					t.Fatalf("unnamed failure did not leave the step unrecorded with %s: %+v", tc.err, effects)
				}
				return
			}
			m, a := got.Tasks[0], got.Tasks[1]
			if m.At != tc.wantPlace || m.Wait != "" || a.State != tc.wantInput {
				t.Errorf("m at %d waiting for %q, a is %s; want m at %d with no wait, a %s", m.At, m.Wait, a.State, tc.wantPlace, tc.wantInput)
			}
			if starts := owedTasks(effects); !slices.Equal(starts, tc.wantStarts) {
				t.Errorf("starts = %q, want %q", starts, tc.wantStarts)
			}
			for _, in := range r.Read.Inputs {
				a, ok := evidenceOf(got.Evidence, in.Key, "m", 2)
				want := VerdictPass
				if slices.Contains(tc.failed, in.Key) {
					want = VerdictFail
				}
				if !ok || a.SourceHead != in.Head || a.ReadHead != "m1" || a.Verdict != want {
					t.Errorf("evidence of %s = %+v, want %s of %s at m1", in.Key, a, want, in.Head)
				}
			}
		})
	}
}

func TestAnImplementingReviewRecordsListedFailureWithoutReturningIt(t *testing.T) {
	t.Parallel()
	s := mergingTask()
	s.Tasks[0].Line[1] = LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}
	s.Tasks[0].Needs, s.Tasks[0].AttestationTargets = []string{"a"}, []string{"a"}
	s.Tasks = append(s.Tasks, attesting().Tasks[0])
	s.Runs[1].Role, s.Runs[1].Claim = Reviewer, cReviewer
	s.Rows = []Row{{Task: "m", Place: 2, Role: Reviewer, Decision: ReviewDecision{State: DecisionChangesRequested, Head: "m1"}}}
	r := mReport(true)
	r.Claim, r.Role, r.Verdict = cReviewer, Reviewer, ""
	r.FailedTasks = []string{"a"}
	r.Read.Inputs = []Input{{Key: "a", Head: "a1"}, {Key: "m", Head: "m1"}}
	got, effects := Step(s, NewReport(200, r))
	if m, a := got.Tasks[0], got.Tasks[1]; m.At != 1 || m.Wait != "" ||
		a.At != 1 || a.State != TaskPassed || !slices.Equal(owedTasks(effects), []string{"m"}) {
		t.Fatalf("review did not take its ordinary return: m = %+v, a = %+v, effects %+v", m, a, effects)
	}
	if a, ok := evidenceOf(got.Evidence, "a", "m", 2); !ok || a.Verdict != VerdictFail || a.SourceHead != "a1" {
		t.Fatalf("the listed failure was not recorded: %+v", got.Evidence)
	}
}

func TestDirectAttestationTargetsDoNotAliasInput(t *testing.T) {
	t.Parallel()
	s := attesting()
	explicit := s.Tasks[2].AttestationTargets
	targets := attestationTargets(s.Tasks, s.Tasks[2], false)
	if !slices.Equal(targets, explicit) {
		t.Fatalf("targets = %q, want %q", targets, explicit)
	}
	targets[0] = "changed"
	if explicit[0] != "a" {
		t.Fatalf("editing the returned targets changed attests to %q", explicit)
	}
}

// A failure's names are refused with these codes and words, which the worker reads.
func TestTheAttestationRefusalsWords(t *testing.T) {
	t.Parallel()
	inputs := []string{"a", "b"}
	for _, c := range []struct {
		name, task  string
		inputs      []string
		failed      []string
		fails       bool
		code, words string
	}{
		{"failed tasks of a step that attests no inputs", "e", nil, []string{"a"}, true,
			"FAILED_TASKS_UNEXPECTED", "this step attests no implementation inputs. Nothing was recorded."},
		{"failed tasks on a pass", "c", inputs, []string{"a"}, false,
			"FAILED_TASKS_NEED_FAILURE", "a passing report cannot name failedTasks. Nothing was recorded."},
		{"a failed task that is no input", "c", inputs, []string{"z"}, true,
			"FAILED_TASK_INVALID", `failedTasks names "z", which is not a distinct implementation input of task c. Nothing was recorded.`},
		{"a failed task named twice", "c", inputs, []string{"a", "a"}, true,
			"FAILED_TASK_INVALID", `failedTasks names "a", which is not a distinct implementation input of task c. Nothing was recorded.`},
		{"an unnamed failure of several inputs", "c", inputs, nil, true,
			"FAILED_TASKS_REQUIRED", "task c reads implementation tasks [a b]; its failure must identify every failed input with failedTasks. Nothing was recorded."},
	} {
		if _, code, words := attestationReport(c.task, c.inputs, c.failed, c.fails); code != c.code || words != c.words {
			t.Errorf("%s: refused %s %q, want %s %q", c.name, code, words, c.code, c.words)
		}
	}
}

// A stale read is refused naming the first field that differs, so the worker reads what the read
// was of, or what entry it served, and what it should have been; then how to retry the completion
// (staleReadRemedy), or, for a report of the run of another step, that the turn ends
// (NotCurrentStepInstruction), since the route reads a retry against that step again. The step's
// run is c's tester run of entry 2, whose entry the route reads (#11012), the claim's run of task
// e's step 1 raised entry 1, and its run of task f's step 1 raised none (a restore left it
// uncounted): a claim that serves no entry is told to retry, not tied to that run.
func TestTheStaleReadWordsNameTheFieldThatDiffers(t *testing.T) {
	t.Parallel()
	s := attesting()
	c := s.Tasks[2]
	run := Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, Given: true}
	s.Runs = []Run{{Task: "e", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		{Task: "f", Place: 1, Role: Tester, Claim: cTester, Given: true}, run}
	at2 := func(r *Report) { r.Entry, r.Read.Entry = 2, 2 }
	retry, ends := ". "+staleReadRemedy, ": "+NotCurrentStepInstruction
	for _, tc := range []struct {
		name   string
		change func(*Report)
		want   string
	}{
		{"another task", func(r *Report) { at2(r); r.Read.Task, r.Read.Position = "x", 2 },
			"the ancestry read is of task x, and this completion is of task c; nothing was recorded" + retry},
		{"another step", func(r *Report) { at2(r); r.Read.Position, r.Read.Entry = 2, 3 },
			"the ancestry read is of step 2 of task c, and the task stands at step 1; nothing was recorded" + retry},
		{"a read of another entry than the run's", func(r *Report) { at2(r); r.Read.Entry, r.Read.Attempt = 3, 0 },
			"the ancestry read is of entry 3, and step 1 of task c runs at entry 2; nothing was recorded" + retry},
		{"the entry of the claim's run of another task", func(r *Report) { r.Read.Entry = 2 },
			"this completion is of entry 1, the entry of the run of step 1 of task e, and step 1 of task c runs at entry 2; nothing was recorded" + ends},
		{"the entry of another step the route resolved", func(r *Report) { r.Read.Entry, r.Place = 2, 3 },
			"this completion is of entry 1, the entry of the run of step 3 of task c, and step 1 of task c runs at entry 2; nothing was recorded" + ends},
		{"an entry above the run's", func(r *Report) { r.Entry, r.Read.Entry = 3, 2 },
			"this completion is of entry 3, and step 1 of task c runs at entry 2; nothing was recorded" + retry},
		{"a claim that serves no entry, beside its run of entry 0 at task f, passes the entry", func(r *Report) { r.Entry, r.Read.Entry, r.Read.Attempt = 0, 2, 0 },
			"the ancestry read is of join attempt 0 of task c, and its join is at attempt 1 now; nothing was recorded" + retry},
		{"another join attempt", func(r *Report) { at2(r); r.Read.Attempt, r.Read.Head = 0, "c0" },
			"the ancestry read is of join attempt 0 of task c, and its join is at attempt 1 now; nothing was recorded" + retry},
		{"another head", func(r *Report) { at2(r); r.Read.Head, r.Read.Inputs = "c0", nil },
			"the ancestry read is of head c0, and this completion is at commit c1; nothing was recorded" + retry},
		{"no inputs", func(r *Report) { at2(r); r.Read.Inputs = nil },
			"the ancestry read compared the input heads [], and step 1 of task c attests [a at a1, b at b1] now; nothing was recorded" + retry},
		{"another input head", func(r *Report) { at2(r); r.Read.Inputs = []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b0"}} },
			"the ancestry read compared the input heads [a at a1, b at b0], and step 1 of task c attests [a at a1, b at b1] now; nothing was recorded" + retry},
	} {
		kept, code, words := attestationOf(s, c, Row{}, run, cReport(tc.change), true, false)
		if len(kept) != 0 || code != "ATTESTATION_STALE_READ" || words != tc.want {
			t.Errorf("%s: kept %v, refused %s %q; want no attestations and ATTESTATION_STALE_READ %q", tc.name, kept, code, words, tc.want)
		}
	}
}

// Rule 14c compares entries only where both are above 0, as rule 8 does (step.go): a claim that
// serves no entry, and a run whose start raised none — the boot's open of a run a restore left
// uncounted — stand for each other's entry, so no completion of theirs is refused at every try.
// The control is a claim serving the entry of its run of another task, against a run of entry 2.
func TestEntriesAreComparedOnlyWhereBothAreAboveZero(t *testing.T) {
	t.Parallel()
	run := func(entry int64) Run {
		return Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: entry, Given: true}
	}
	other := func(entry int64) []Run {
		return []Run{{Task: "e", Place: 1, Role: Tester, Claim: cTester, Entry: entry, Given: true}, run(entry)}
	}
	serving := func(entry int64) Report { return cReport(func(r *Report) { r.Entry = entry }) }
	for _, tc := range []struct {
		name  string
		runs  []Run
		run   Run
		r     Report
		stale bool
	}{
		{name: "a claim that serves no entry", runs: other(2), run: run(2), r: serving(0)},
		{name: "a claim that serves no entry, beside another task's run of entry 0", runs: other(0), run: run(2), r: serving(0)},
		{name: "a run whose start raised no entry", runs: other(1), run: run(0), r: serving(1)},
		{name: "both of them", runs: other(0), run: run(0), r: serving(0)},
		{name: "the control: the entry of the claim's run of another task", runs: other(1), run: run(2), r: serving(1), stale: true},
	} {
		if got := entryStale(tc.runs, tc.run, tc.r); got != tc.stale {
			t.Errorf("%s: entryStale is %t, want %t", tc.name, got, tc.stale)
		}
	}
}

func implementing(claim string) []LineStep {
	return []LineStep{{Phase: Implementing, Role: Implementer, Claim: claim, Implements: true}}
}

// attesting is LEG-7 on a plan that attests its tasks' inputs: tasks a and b implement and passed at
// heads a1 and b1, each head proved by a read that compared the inputs each needs now (none); task c
// needs both, lists both in attests, implements nothing, and runs its testing step, which attests
// them, on the tester's first entry, its join of attempt 1 holding older heads.
func attesting() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "c1", Number: 12, Task: "c"},
		MovedAt:     100,
		Tasks: []Task{
			{ID: "a", Line: implementing(cImplA), At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1", JoinedInputs: []Input{{Key: "head:a", Head: "a1"}},
				ReadComparedKnown: true},
			{ID: "b", Line: implementing(cImplB), At: 1, State: TaskPassed, PassedHead: "b1", JoinedHead: "b1", JoinedInputs: []Input{{Key: "head:b", Head: "b1"}},
				ReadComparedKnown: true},
			{ID: "c", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}, At: 1, State: TaskRunning,
				Needs: []string{"a", "b"}, AttestationTargets: []string{"a", "b"}, JoinedHead: "c0", JoinedInputs: []Input{{Key: "a", Head: "a0"}, {Key: "b", Head: "b0"}}, JoinAttempt: 1,
				PullState: PullRequestOpen, PullHead: "c1"},
		},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "b", Place: 1, Role: Implementer, Claim: cImplB, Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
	}
}

var bothInputs = []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b1"}}

func cReport(change func(*Report)) Report {
	r := Report{Key: "c-pass", Claim: cTester, Role: Tester, Task: "c", Generation: 3, Serving: 3, Entry: 1, Commit: "c1",
		Verdict: VerdictPass, Summary: "tests pass", Body: testBody, Record: "rec-c", Version: 1, Session: "s-tester",
		Read: AttestationRead{Task: "c", Position: 1, Entry: 1, Attempt: 1, Head: "c1", Inputs: bothInputs}}
	if change != nil {
		change(&r)
	}
	return r
}

func cFail(r *Report) {
	r.Key, r.Verdict, r.Summary, r.Body = "c-fail", VerdictFail, "tests fail", failBody
}

func cRow(r Report, at core.Time) Row {
	return Row{Task: "c", Place: 1, Role: Tester, Claim: cTester, Commit: r.Commit, Verdict: r.Verdict, Summary: r.Summary,
		Record: r.Record, Version: r.Version, Report: r.Body, Session: r.Session, Completed: at, FailedTasks: r.FailedTasks}
}

func evidenceOfC(task, source, verdict string) Attestation {
	return Attestation{Task: task, Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: source, ReadHead: "c1", Verdict: verdict, Report: "rec-c"}
}

// mergingTask is LEG-7 on an attesting plan of one task, m, whose line merges: it implemented at
// m1, a read of m1 that compared the inputs m needs now (none) stands, and m stands at its testing
// step, which attests its own work.
func mergingTask() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "m1", Number: 12, Task: "m"},
		MovedAt:     100,
		Tasks: []Task{{ID: "m", Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
			{Phase: Retro, Role: Implementer, Claim: cImplementer},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}, At: 2, State: TaskRunning, PassedHead: "m1", JoinedHead: "m1", JoinedInputs: []Input{{Key: "head:m", Head: "m1"}},
			ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "m1"}},
		Runs: []Run{
			{Task: "m", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
	}
}

func mReport(read bool) Report {
	r := Report{Key: "m-pass", Claim: cTester, Role: Tester, Task: "m", Generation: 3, Serving: 3, Entry: 1, Commit: "m1",
		Verdict: VerdictPass, Summary: "tests pass", Body: testBody, Record: "rec-m", Version: 1, Session: "s-tester"}
	if read {
		r.Read = AttestationRead{Task: "m", Position: 2, Head: "m1", Entry: 1, Inputs: []Input{{Key: "m", Head: "m1"}}}
	}
	return r
}

func mTaken(start State, r Report) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: r.Key, Report: r.Body}}
		s.Rows = []Row{{Task: "m", Place: 2, Role: Tester, Claim: cTester, Commit: "m1", Verdict: VerdictPass, Summary: "tests pass",
			Record: "rec-m", Version: 1, Report: testBody, Session: "s-tester", Completed: 200}}
		s.MovedAt = 200
		s.Evidence = []Attestation{{Task: "m", Attester: "m", Position: 2, Entry: 1, SourceHead: "m1", ReadHead: "m1", Verdict: VerdictPass, Report: "rec-m"}}
	})
}

// fenced is task a of LEG-7 at testing whose pull request, at head h2, records the merge forward mf.
func fenced(mf MergeForward) State {
	return with(atTesting(), func(s *State) {
		s.PullRequest.Number, s.PullRequest.Task, s.PullRequest.MergeForward = 12, "a", mf
	})
}

// landed is the record's ask of h1, whose merge of main forward landed at h2.
var landed = MergeForward{Head: "h1", Base: "main", Landed: "h2"}

// asked is the record's ask of h2, not landed, after the merge of h1 forward landed at h2.
var asked = MergeForward{Head: "h2", Base: "main", Earlier: []LandedMergeForward{{Head: "h1", Landed: "h2"}}}

func attestSequences() []sequence {
	// retryWords is #11618's retry instructions spelled out, so these sequences pin the text that
	// the package's staleReadRemedy holds.
	const retryWords = "The ancestry read does not match the current step or its inputs. Legion did not complete the step. " +
		"Call `legion` with `op: read_record`. Find your current step and task branch in `record.tasks`. " +
		"If you still owe the step, use the current head of its task branch. " +
		"If the branch was deleted after its pull request merged, use the recorded `pullRequest.head`. " +
		"To retry the same completion, resend its original `report` unchanged if it had one. " +
		"For a new completion that takes `report`, set `head` in that JSON to the full commit hash you checked. " +
		"If the step takes no `report`, omit it. The tool uses the task workspace's `@-` for the commit. " +
		"Then call `legion` with `op: handoff_complete`. " +
		"This lets the daemon check ancestry for the current entry, attempt and submitted head."

	refusedC := func(code, words string, change func(*State), r Report) sequence {
		start := with(attesting(), change)
		return sequence{start: start, steps: []step{{NewReport(200, r), refused(start, 1), []Effect{refuse(1, 409, code, words)}}}}
	}
	named := func(seq sequence, name, control string) sequence {
		seq.name, seq.control = name, control
		return seq
	}
	none := func(*State) {}
	selectA := func(s *State) { s.Tasks[2].AttestationTargets = []string{"a"} }
	selectedC := with(attesting(), selectA)

	// reviewing is task c of attesting reviewing a's work alone, the reviewer's row holding its
	// approval of head c2, where the pull request stands.
	reviewing := with(attesting(), func(s *State) {
		s.PullRequest.State, s.PullRequest.Head, s.PullRequest.MergeState = PullRequestOpen, "c2", MergeStateClean
		s.Tasks = []Task{s.Tasks[0], {ID: "c", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}, At: 1,
			State: TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"}, JoinedHead: "c0", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1,
			PullState: PullRequestOpen, PullHead: "c2"}}
		s.Runs = []Run{s.Runs[0], {Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}}
		s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Decision: ReviewDecision{State: DecisionApproved, Head: "c2"}}}
	})
	review := Report{Key: "c-review", Claim: cReviewer, Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1, Commit: "c1",
		Summary: "reviewed", Body: reviewBody, Record: "rec-c-review", Version: 1, Session: "s-reviewer",
		Read: AttestationRead{Task: "c", Position: 1, Entry: 1, Attempt: 1, Head: "c1", Inputs: []Input{{Key: "a", Head: "a1"}}}}

	// behind is attesting with the tester's step of c entered again: its run of entry 3 stands, and
	// the tester's claim, whose task of entry 3 has not reached it, still serves entry 2, the entry of
	// its run of the same step, which the route names (Place). The route's read names the run's entry,
	// 3 (#11012). A pass of entry 2 at head c1, where the pull request stands, is one the entry fence
	// takes (behindClause).
	behind := with(attesting(), func(s *State) {
		s.Runs[2].Entry = 2
		s.Runs = append(s.Runs, Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 3, Given: true})
	})
	behindReport := func(change func(*Report)) Report {
		return cReport(func(r *Report) {
			r.Entry, r.Read.Entry, r.Place = 2, 3, 1
			if change != nil {
				change(r)
			}
		})
	}
	behindEvidence := func(task, source string) Attestation {
		a := evidenceOfC(task, source, VerdictPass)
		a.Entry = 3
		return a
	}
	refusedIn := func(start State, code, words string, r Report) sequence {
		return sequence{start: start, steps: []step{{NewReport(200, r), refused(start, 1), []Effect{refuse(1, 409, code, words)}}}}
	}
	refusedBehind := func(code, words string, r Report) sequence { return refusedIn(behind, code, words, r) }
	// otherTask is attesting with task e, whose testing step the tester's claim ran at entry 1, and
	// c's tester step entered on the same claim at entry 2: entry numbers count per issue and role,
	// so the entry the claim still serves is e's. A pass of entry 1 read against c's run is behind
	// it, at the head the pull request stands at, and its entry is no entry of c's step.
	otherTask := with(attesting(), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "e", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}, At: 1, State: TaskDone, PassedHead: "e1"})
		s.Runs[2].Entry = 2
		s.Runs = append(s.Runs, Run{Task: "e", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Given: true})
	})

	// routedBack is attesting with c's line the tester's attesting step twice and c at step 2: the
	// tester's claim ran step 1 at entry 1, step 1 was entered again at entry 2, the run the loader
	// holds at that place in place of entry 1's, and the claim's run of step 2 stands on entry 3.
	// The claim, whose task of entry 3 has not reached it, still serves entry 1, so the route
	// resolves its report to the run that raised entry 1, step 1's (Place), and reads it there. The
	// core holds no run of entry 1, so rule 9a reads the claim's run of step 2 as the report's and
	// lets it through, and rule 14c refuses the read of step 1. The route reads a retry the same way
	// while the claim serves entry 1, so the refusal ends the turn, as rule 9a's does.
	routedBack := with(attesting(), func(s *State) {
		s.Tasks[2].Line = []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
			{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}
		s.Tasks[2].At = 2
		s.Runs[2].Entry = 2
		s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: Tester, Claim: cTester, Entry: 3, Given: true})
	})

	// returning is attesting with task d, which implements and needs a, at its implementation step.
	returning := with(attesting(), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "d", Line: implementing(cImplD), At: 1, State: TaskRunning, Needs: []string{"a"}})
		s.Runs = append(s.Runs, Run{Task: "d", Place: 1, Role: Implementer, Claim: cImplD, Entry: 3, Given: true})
		s.Rows = []Row{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Commit: "a1", Record: "rec-a", Version: 1, Report: implBody,
			Session: "s-impl-a", Completed: 50}}
	})
	failA := cReport(func(r *Report) { cFail(r); r.FailedTasks = []string{"a"} })
	failCarried := Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "c1", Verdict: VerdictFail, Summary: "tests fail", Body: failBody,
		Record: "rec-c"}

	late := State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "c1", Number: 12, Task: "c"},
		MovedAt:     150,
		Evidence:    []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail}},
		Tasks: []Task{
			{ID: "a", Line: append([]LineStep{{Phase: Planning, Role: Planner, Claim: cPlanner}}, implementing(cImplA)...),
				At: 1, State: TaskRunning, Pass: 2, PassedHead: "a1", JoinedHead: "a1", JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}},
			{ID: "c", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}, At: 1, State: TaskRunning, Wait: WaitAttestation,
				Needs: []string{"a"}, AttestationTargets: []string{"a"}, JoinedHead: "c1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "c1"},
		},
		Runs: []Run{
			{Task: "a", Place: 2, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: Implementer, Claim: cImplA, Entry: 2, MovedBack: true, Given: true},
			{Task: "a", Place: 1, Role: Planner, Claim: cPlanner, Entry: 3, MovedBack: true, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true},
		},
		Rows: []Row{{Task: "c", Place: 1, Role: Reviewer, Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: "fix a"}}},
	}
	lateReport := Report{Key: "c-review-late", Claim: cReviewer, Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1, Commit: "c1",
		Summary: "reviewed", Body: reviewBody, Record: "rec-c-review", Version: 1, Session: "s-reviewer"}
	lateTaken := with(late, func(s *State) {
		s.Applied = []Applied{{Key: lateReport.Key, Report: reviewBody}}
		s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "c1", Summary: "reviewed", Record: "rec-c-review", Version: 1,
			Report: reviewBody, Session: "s-reviewer", Completed: 200, Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: "fix a"}}}
		s.MovedAt = 200
	})

	// repaired is attesting after the tester's failure of a returned a's work: a runs its
	// implementation on entry 3, owed by effect 2, and c waits for attestation.
	repaired := with(attesting(), func(s *State) {
		s.PullRequest = PullRequest{State: PullRequestOpen, Head: "a2", Number: 11, Task: "a"}
		s.Tasks[0].State, s.Tasks[0].Pass, s.Tasks[0].PullState, s.Tasks[0].PullHead = TaskRunning, 1, PullRequestOpen, "a2"
		s.Tasks[2].Wait, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = WaitAttestation, "c1", bothInputs
		s.Runs = []Run{s.Runs[0], {Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 3, MovedBack: true, Given: true}, s.Runs[1], s.Runs[2]}
		s.Rows = []Row{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA}, cRow(failA, 200)}
		s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictFail), evidenceOfC("b", "b1", VerdictPass)}
		s.Owed = []Owed{{Effect: 2, Claim: cImplA, Task: "a", Place: 1, Role: Implementer, Entry: 3}}
		s.LastEffect = 3
	})
	implA := Report{Key: "a-impl", Claim: cImplA, Role: Implementer, Task: "a", Generation: 3, Serving: 3, Entry: 3, Commit: "a2",
		Summary: "implemented", Body: implBody, Record: "rec-a", Version: 2, Session: "s-impl-a"}

	// criticizing is attesting with c's step run by the deployment's critic, a role of the type
	// review, and criticFails its fail of a.
	criticizing := with(attesting(), func(s *State) {
		s.Tasks[2].Line = []LineStep{{Phase: StepPhase, Role: trCritic, Claim: trClaim, Attests: true, Type: TypeReview}}
		s.Runs[2] = Run{Task: "c", Place: 1, Role: trCritic, Claim: trClaim, Entry: 1, Given: true}
	})
	criticFails := cReport(func(r *Report) {
		cFail(r)
		r.Key, r.Claim, r.Role, r.FailedTasks = "critic-fail", trClaim, trCritic, []string{"a"}
		r.Body, r.Record, r.Version = "", "", 0
	})
	criticReturned := func(start State) State {
		return with(start, func(s *State) {
			s.Applied = []Applied{{Key: "critic-fail"}}
			s.Rows = []Row{{Task: "c", Place: 1, Role: trCritic, Claim: trClaim, Commit: "c1", Verdict: VerdictFail, Summary: "tests fail",
				Session: "s-tester", Completed: 200, FailedTasks: []string{"a"}}}
			s.MovedAt = 200
			s.Evidence = []Attestation{
				{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail},
				{Task: "b", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "b1", ReadHead: "c1", Verdict: VerdictPass},
			}
			s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
			s.Tasks[2].Wait, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = WaitAttestation, "c1", bothInputs
			s.Runs = []Run{s.Runs[0], {Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 3, MovedBack: true, Given: true}, s.Runs[1], s.Runs[2]}
			s.Owed = []Owed{{Effect: 1, Claim: cImplA, Task: "a", Place: 1, Role: Implementer, Entry: 3}}
			s.LastEffect = 3
		})
	}
	criticOwesA := []Effect{
		{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplA, Role: Implementer, Task: "a", Place: 1, Phase: Implementing, Entry: 3, MovedBack: true,
			Report: Handoff{Role: trCritic, Session: "s-tester", Head: "c1", Verdict: VerdictFail, Summary: "tests fail"},
			Failed: FailedInput{Task: "c", Place: 1, Input: "a", Head: "a1"}}},
		openStep(2, "LEG-7/a/1/implementer/3", 1),
		stepEnd(3, StepRecord{Task: "c", Place: 1, Role: trCritic, Claim: trClaim, Entry: 1, Result: ResultFailed, Commit: "c1"}),
	}

	defaultWords := "the tester's completion of phase testing of LEG-7 is at head h1, and a merge of main forward replaced that head with head h2. " +
		"Pull request #12 stands at head h2 now. Read what the merge changed with `git show --remerge-diff h2`, do the phase's work at head h2, " +
		"then complete again with this phase's test report, its `head` set to that head; this completion changed nothing"
	atH1 := testerReport(func(r *Report) { r.Key, r.Commit = "tester-h1", "h1" })
	noHead := testerReport(func(r *Report) { r.Key, r.Commit = "tester-no-head", "" })
	ownAgent := with(fenced(asked), func(s *State) {
		s.Tasks[0].Line[2].Claim = cImplementer
		s.Runs[2].Claim = cImplementer
	})
	ownReport := testerReport(func(r *Report) { r.Key, r.Commit, r.Claim = "tester-own", "h1", cImplementer })
	reviewerFenced := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		s.PullRequest.Number, s.PullRequest.Task, s.PullRequest.MergeForward = 12, "a", landed
	})
	reviewerH1 := reviewerReport()
	reviewerH1.Key, reviewerH1.Commit = "reviewer-h1", "h1"
	leftFenced := with(fenced(landed), func(s *State) {
		s.Tasks[0].At = 2
		back := run(2, Implementer, cImplementer, 2)
		back.MovedBack = true
		s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), back, run(3, Tester, cTester, 1), run(4, Reviewer, cReviewer, 1)}
		s.Rows = s.Rows[:2]
		s.Rows = append(s.Rows, testedRow(150))
	})
	leftH1 := reviewerReport()
	leftH1.Commit = "h1"

	// mergedLanded is fenced(landed) once the pull request merged with its task still at testing, a
	// merge outside merging: the record keeps the landed merge forward, so rule 14a still fences.
	mergedLanded := with(fenced(landed), func(s *State) { s.PullRequest.State = PullRequestMerged })

	// needsUnimplemented is attesting with task c also needing d, a running step of no implementation:
	// d is a direct need c's join reads, and no input c attests.
	needsUnimplemented := func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "d", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}, At: 1, State: TaskRunning})
		s.Tasks[2].Needs = []string{"a", "b", "d"}
	}

	// reentered is attesting with c's testing step entered again on the tester's entry 2 at head c1,
	// the head the pull request stands at (INFRA-9239). The tester's claim can still serve entry 1,
	// or no entry, while the run its completion is of stands on entry 2; rule 8 takes such a
	// completion, and the route's read of it names the run's entry.
	reentered := with(attesting(), func(s *State) {
		s.Runs = append(s.Runs, Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, Given: true})
	})
	servingEntry := func(served, read int64) Report {
		return cReport(func(r *Report) { r.Entry, r.Read.Entry = served, read })
	}
	onEntry2 := func(a Attestation) Attestation {
		a.Entry = 2
		return a
	}
	takenOnEntry2 := func(r Report) []step {
		return []step{{NewReport(200, r), with(reentered, func(s *State) {
			s.Applied = []Applied{{Key: "c-pass", Report: testBody}}
			s.Rows = []Row{cRow(r, 200)}
			s.MovedAt = 200
			s.Evidence = []Attestation{onEntry2(evidenceOfC("a", "a1", VerdictPass)), onEntry2(evidenceOfC("b", "b1", VerdictPass))}
			s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
			s.Tasks[2].State, s.Tasks[2].PassedHead, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = TaskPassed, "c1", "c1", bothInputs
			s.LastEffect = 3
		}), []Effect{finished(1, "c", 1, Tester, Testing, "tests pass", VerdictPass),
			stepEnd(2, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, Result: ResultPassed, Record: "rec-c", Commit: "c1"}),
			{ID: 3, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "c", Attempt: 1, Position: 1, Entry: 2}}}}}
	}
	// runZero is attesting with c's tester run of entry 0: the boot's open of the run a restore left
	// uncounted (record.Store.OpenUncountedStep), while the claim serves entry 1, which a run of an
	// earlier generation raised. The core holds no entry of such a run, as rule 8 holds none.
	runZero := with(attesting(), func(s *State) { s.Runs[2].Entry = 0 })
	// takenAtEntry is the pass r taken on start, whose step's run stands on entry.
	takenAtEntry := func(start State, entry int64, r Report) []step {
		at := func(a Attestation) Attestation {
			a.Entry = entry
			return a
		}
		return []step{{NewReport(200, r), with(start, func(s *State) {
			s.Applied = []Applied{{Key: "c-pass", Report: testBody}}
			s.Rows = []Row{cRow(r, 200)}
			s.MovedAt = 200
			s.Evidence = []Attestation{at(evidenceOfC("a", "a1", VerdictPass)), at(evidenceOfC("b", "b1", VerdictPass))}
			s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
			s.Tasks[2].State, s.Tasks[2].PassedHead, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = TaskPassed, "c1", "c1", bothInputs
			s.LastEffect = 3
		}), []Effect{finished(1, "c", 1, Tester, Testing, "tests pass", VerdictPass),
			stepEnd(2, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: entry, Result: ResultPassed, Record: "rec-c", Commit: "c1"}),
			{ID: 3, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "c", Attempt: 1, Position: 1, Entry: entry}}}}}
	}

	return []sequence{
		named(sequence{start: fenced(landed), steps: []step{{NewReport(200, atH1), spent(fenced(landed), 1, atH1),
			[]Effect{refuse(1, 409, "HANDOFF_HEAD_MERGED_FORWARD", defaultWords)}}}},
			"a completion at the head a landed merge forward replaced is refused and spent",
			"rule 14a removed: the fence passes every completion"),
		named(sequence{start: mergedLanded, steps: []step{{NewReport(200, atH1), spent(mergedLanded, 1, atH1),
			[]Effect{refuse(1, 409, "HANDOFF_HEAD_MERGED_FORWARD", defaultWords)}}}},
			"a completion at the head a landed merge forward replaced is refused once the pull request merged",
			"rule 14a reads the merge forward of an open pull request alone"),
		named(sequence{start: fenced(landed), steps: []step{{NewReport(200, noHead), spent(fenced(landed), 1, noHead),
			[]Effect{refuse(1, 409, "HANDOFF_HEAD_MERGED_FORWARD", "the tester's completion of phase testing of LEG-7 names no head, so it says nothing about which head its work judged, and a merge of main forward landed at head h2. "+
				"Pull request #12 stands at head h2 now. Read what the merge changed with `git show --remerge-diff h2`, do the phase's work at head h2, "+
				"then complete again with this phase's test report, its `head` set to that head; this completion changed nothing")}}}},
			"a completion that names no head once a merge forward landed is refused",
			"the fence passes a completion that names no head"),
		named(sequence{start: fenced(asked), steps: []step{{NewReport(200, atH1), spent(fenced(asked), 1, atH1),
			[]Effect{refuse(1, 409, "HANDOFF_HEAD_MERGED_FORWARD", "the tester's completion of phase testing of LEG-7 is at head h1, and a merge of main forward replaced that head with head h2. "+
				"Pull request #12 stands at head h2 now, and the merge of main forward onto head h2 is asked and has not landed. "+
				"Wait for the daemon's message that this merge landed, do the phase's work at the new head that message names, "+
				"then complete again with this phase's test report, its `head` set to that head; this completion changed nothing")}}}},
			"a held worker's completion at a replaced head is told to wait for the open merge forward to land",
			"the record's open ask holds no worker (heldWorker answers none)"),
		named(sequence{start: ownAgent, steps: []step{{NewReport(200, ownReport), spent(ownAgent, 1, ownReport),
			[]Effect{refuse(1, 409, "HANDOFF_HEAD_MERGED_FORWARD", "the tester's completion of phase testing of LEG-7 is at head h1, and a merge of main forward replaced that head with head h2. "+
				"Pull request #12 stands at head h2 now, and the merge of main forward onto head h2 is asked of you, as the implementer, and has not landed: the merge is yours to make. "+
				"Merge main forward and push it, do the phase's work at the head that merge leaves, "+
				"then complete again with this phase's test report, its `head` set to that head; this completion changed nothing")}}}},
			"a completion of an agent that also works the asked role's step is told the merge is its own",
			"oneAgent never finds the two roles' workers one claim, so the agent is told to wait"),
		named(sequence{start: reviewerFenced, steps: []step{{NewReport(200, reviewerH1), spent(reviewerFenced, 1, reviewerH1),
			[]Effect{refuse(1, 409, "HANDOFF_HEAD_MERGED_FORWARD", "the reviewer's completion of phase reviewing of LEG-7 is at head h1, and a merge of main forward replaced that head with head h2. "+
				"Pull request #12 stands at head h2. Your verdict must name the recorded launch head in `LEGION_REVIEW_HEAD`. "+
				"If that is not head h2, save staged and unstaged tracked edits (`git diff --binary HEAD`), untracked files and evidence under `$TMPDIR` before a merge or relaunch. "+
				"Before the shared write, tell the implementer which paths you changed and where you saved them through its role topic. "+
				"If pod or disk replacement would delete `$TMPDIR`, attach the saved diff, files and evidence to Dispatch. "+
				"Then end this turn with no review: the daemon starts your process again at head h2. "+
				"A kept session does not preserve uncommitted files. "+
				"At recorded head h2, use ordinary tools to check the full pull request with `git diff \"$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD\"` "+
				"and the merge with `git show --remerge-diff h2` and `git diff h1 h2`. "+
				"Name the recorded base, head and range, and distinguish recorded reads from edited builds, tests and debugging. "+
				"Record the source commit and local edits for each run, then complete again with this phase's review report, its `head` set to that head. This completion changed nothing")}}}},
			"a reviewer's completion at a replaced head is told to save its work and review the recorded head",
			"the reviewer is answered the words of any other role"),
		named(sequence{start: leftFenced, steps: []step{{NewReport(200, leftH1), with(leftFenced, func(s *State) {
			s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
			row := reviewedRow("", "")
			row.Commit = "h1"
			s.Rows = append(s.Rows, row)
			s.MovedAt = 200
			s.LastEffect = 1
		}), []Effect{{ID: 1, Kind: EffectReportStep, Step: StepRecord{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Entry: 1, Record: "rec-review"}}}}}},
			"a completion of a phase the task left, at a replaced head, is recorded",
			"the fence judges a completion that is not current"),

		named(refusedC("FAILED_TASKS_REQUIRED", "task c reads implementation tasks [a b]; its failure must identify every failed input with failedTasks. Nothing was recorded.",
			none, cReport(cFail)),
			"an attester's failure that names no input of several is refused unspent",
			"an unnamed failure of several inputs is taken as the failure of all"),
		named(refusedC("FAILED_TASKS_NEED_FAILURE", "a passing report cannot name failedTasks. Nothing was recorded.",
			none, cReport(func(r *Report) { r.FailedTasks = []string{"a"} })),
			"an attester's pass that names failed inputs is refused unspent",
			"a pass may name failed inputs"),
		named(refusedC("FAILED_TASK_INVALID", `failedTasks names "z", which is not a distinct implementation input of task c. Nothing was recorded.`,
			none, cReport(func(r *Report) { cFail(r); r.FailedTasks = []string{"z"} })),
			"an attester's failure that names no input of its step is refused unspent",
			"a failed task need not be an input"),
		named(refusedC("FAILED_TASK_INVALID", `failedTasks names "b", which is not a distinct implementation input of task c. Nothing was recorded.`,
			selectA, cReport(func(r *Report) { cFail(r); r.FailedTasks = []string{"b"} })),
			"an explicit attester cannot fail an unselected need",
			"a failed task may be any join input, even when the attesting step does not attest it"),
		named(refusedC("FAILED_TASKS_NEED_REJECTION", "an approval cannot report failed implementation inputs; nothing was recorded",
			func(s *State) { *s = reviewing },
			func() Report { r := review; r.FailedTasks = []string{"a"}; return r }()),
			"a reviewer's approval that names failed inputs is refused unspent",
			"an approval may name failed inputs"),
		named(refusedC("ATTESTATION_WAITING", "This step waits for its inputs or its gate. Nothing was recorded.",
			func(s *State) { s.Tasks[2].Wait = WaitJoin }, cReport(nil)),
			"a completion of a step that waits for its join is refused unspent",
			"a waiting step's completion is taken"),
		named(refusedC("ATTESTATION_INPUT_RUNNING", "An implementation input has not passed at a recorded head. Nothing was recorded.",
			func(s *State) { s.Tasks[1].State = TaskRunning }, cReport(nil)),
			"a completion while an input runs again is refused unspent",
			"the inputs a completion must have read are taken while one has not passed"),
		named(refusedC("ATTESTATION_INPUT_RUNNING", "An implementation input has not passed at a recorded head. Nothing was recorded.",
			needsUnimplemented, cReport(nil)),
			"a completion while a direct need that implements nothing runs is refused unspent",
			"the join's inputs are taken while a need has not passed"),
		named(refusedC("ATTESTATION_STALE_READ", "the ancestry read is of join attempt 0 of task c, and its join is at attempt 1 now; nothing was recorded. "+retryWords,
			none, cReport(func(r *Report) { r.Read.Attempt = 0 })),
			"a completion whose ancestry read is of another join attempt is refused unspent",
			"an ancestry read of another attempt proves the head"),
		named(sequence{start: behind, steps: []step{{NewReport(200, behindReport(nil)), with(behind, func(s *State) {
			s.Applied = []Applied{{Key: "c-pass", Report: testBody}}
			s.Rows = []Row{cRow(behindReport(nil), 200)}
			s.MovedAt = 200
			s.Evidence = []Attestation{behindEvidence("a", "a1"), behindEvidence("b", "b1")}
			s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
			s.Tasks[2].State, s.Tasks[2].PassedHead, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = TaskPassed, "c1", "c1", bothInputs
			s.LastEffect = 3
		}), []Effect{finished(1, "c", 1, Tester, Testing, "tests pass", VerdictPass),
			stepEnd(2, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 3, Result: ResultPassed, Record: "rec-c", Commit: "c1"}),
			{ID: 3, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "c", Attempt: 1, Position: 1, Entry: 3}}}}}},
			"a pass of the entry behind its step's run, at the head the pull request stands at, is taken as that run's, its read proving the inputs",
			"rule 14c holds the entry the claim serves to the run's, and so refuses every behind completion the entry fence takes"),
		named(refusedBehind("ATTESTATION_STALE_READ", "the ancestry read is of head c0, and this completion is at commit c1; nothing was recorded. "+retryWords,
			behindReport(func(r *Report) { r.Read.Head = "c0" })),
			"a behind pass whose ancestry read is of another head is refused unspent",
			"the read's head is not held to the completion's commit"),
		named(refusedBehind("ATTESTATION_STALE_READ",
			"the ancestry read compared the input heads [a at a0, b at b1], and step 1 of task c attests [a at a1, b at b1] now; nothing was recorded. "+retryWords,
			behindReport(func(r *Report) { r.Read.Inputs = []Input{{Key: "a", Head: "a0"}, {Key: "b", Head: "b1"}} })),
			"a behind pass whose ancestry read compared other input heads is refused unspent",
			"the read's inputs are not held to the ones the step attests now"),
		named(refusedBehind("ATTESTATION_STALE_READ", "the ancestry read is of join attempt 0 of task c, and its join is at attempt 1 now; nothing was recorded. "+retryWords,
			behindReport(func(r *Report) { r.Read.Attempt = 0 })),
			"a behind pass whose ancestry read is of an older join attempt is refused unspent",
			"the read's join attempt is not held to the task's"),
		named(refusedBehind("ATTESTATION_STALE_READ", "the ancestry read is of entry 2, and step 1 of task c runs at entry 3; nothing was recorded. "+retryWords,
			behindReport(func(r *Report) { r.Read.Entry = 2 })),
			"a behind pass whose ancestry read is of another entry than its run's is refused unspent",
			"the read's entry is not held to the run's"),
		named(refusedIn(otherTask, "HANDOFF_NOT_CURRENT_STEP",
			"the tester's completion is not of the run of step 1 of task c of LEG-7, where the task stands; "+
				"this completion changed nothing: end this turn without completing; the daemon sends you any next task itself",
			cReport(func(r *Report) { r.Read.Entry = 2 })),
			"a pass of the entry of the claim's run of another task, behind its step's run at the pull request's head, is refused unspent",
			"the entry fence takes a report of another task's run as a current completion"),
		named(sequence{start: runZero, steps: takenAtEntry(runZero, 0, cReport(func(r *Report) { r.Read.Entry = 0 }))},
			"a pass against a run whose start raised no entry, from a claim serving an entry an earlier generation raised, is taken",
			"a completion is held to a run of entry 0, so the boot's open of an uncounted run refuses it at every try"),
		named(refusedC("ATTESTATION_STALE_READ",
			"the ancestry read compared the input heads [a at a1, b at b0], and step 1 of task c attests [a at a1, b at b1] now; nothing was recorded. "+retryWords,
			selectA, cReport(func(r *Report) { r.Read.Inputs = []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b0"}} })),
			"an explicit attester cannot pass on a stale head of an unselected need",
			"the ancestry read does not check the current head of an unselected join input"),
		named(refusedC("ATTESTATION_OLD_HEAD", "read head c1 has no proof that it contains task a at a1; nothing was recorded",
			none, cReport(func(r *Report) { r.Read = AttestationRead{} })),
			"a completion at a head with no proof that it holds its inputs is refused unspent",
			"a head is taken with no proof that it holds an input"),
		named(sequence{start: reentered, steps: takenOnEntry2(servingEntry(1, 2))},
			"a completion from a claim still serving the entry before, at the recorded head, is taken on a read of the run's entry",
			"the read is held to the entry the claim serves as well as the run's, so no read can pass"),
		named(sequence{start: reentered, steps: takenOnEntry2(servingEntry(0, 2))},
			"a completion from a claim that serves no entry is taken on a read of the run's entry",
			"the read is held to the entry the claim serves as well as the run's, so no read can pass"),
		named(sequence{start: reentered, steps: []step{{NewReport(200, servingEntry(1, 1)), refused(reentered, 1),
			[]Effect{refuse(1, 409, "ATTESTATION_STALE_READ", "the ancestry read is of entry 1, and step 1 of task c runs at entry 2; nothing was recorded. "+retryWords)}}}},
			"a read of the entry before the one the run stands on, raised after the route's read, is refused unspent",
			"the read is not held to the run's entry"),
		named(refusedIn(routedBack, "ATTESTATION_STALE_READ",
			"the ancestry read is of step 1 of task c, and the task stands at step 2; nothing was recorded: "+
				"end this turn without completing; the daemon sends you any next task itself",
			cReport(func(r *Report) { r.Place = 1 })),
			"a pass the route resolved to the run of an earlier step, which the core no longer holds, is refused unspent and ends the turn",
			"the refusal tells the worker to retry a completion the route reads against that step again"),

		{
			name: "an attester's pass keeps its evidence and the heads its read proved joined, and each input it completes is done",
			control: "the evidence is not kept; or the read's heads are not joined; or the pass records no head; or a task past its last step " +
				"on an attesting plan is done rather than passed; or finishAttested makes no input done",
			start: attesting(),
			steps: []step{{NewReport(200, cReport(nil)), with(attesting(), func(s *State) {
				s.Applied = []Applied{{Key: "c-pass", Report: testBody}}
				s.Rows = []Row{cRow(cReport(nil), 200)}
				s.MovedAt = 200
				s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictPass), evidenceOfC("b", "b1", VerdictPass)}
				s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
				s.Tasks[2].State, s.Tasks[2].PassedHead, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = TaskPassed, "c1", "c1", bothInputs
				s.LastEffect = 3
			}), []Effect{finished(1, "c", 1, Tester, Testing, "tests pass", VerdictPass),
				stepEnd(2, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed, Record: "rec-c", Commit: "c1"}),
				{ID: 3, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "c", Attempt: 1, Position: 1, Entry: 1}}}}},
		},
		{
			name:    "an explicit attester joins both needs and records pass evidence only for its selected need",
			control: "the selector is ignored when recording evidence, or it narrows the joined inputs",
			start:   selectedC,
			steps: []step{{NewReport(200, cReport(nil)), with(selectedC, func(s *State) {
				s.Applied = []Applied{{Key: "c-pass", Report: testBody}}
				s.Rows = []Row{cRow(cReport(nil), 200)}
				s.MovedAt = 200
				s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictPass)}
				s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
				s.Tasks[2].State, s.Tasks[2].PassedHead, s.Tasks[2].JoinedHead = TaskPassed, "c1", "c1"
				s.Tasks[2].JoinedInputs = []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b1"}}
				s.LastEffect = 3
			}), []Effect{finished(1, "c", 1, Tester, Testing, "tests pass", VerdictPass),
				stepEnd(2, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed, Record: "rec-c", Commit: "c1"}),
				{ID: 3, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "c", Attempt: 1, Position: 1, Entry: 1}}}}},
		},
		{
			name:    "a reviewer's completion with no request for changes keeps a read, and an approval of another head than the read's moves nothing",
			control: "a reviewer's read is kept as a pass",
			start:   reviewing,
			steps: []step{{NewReport(200, review), with(reviewing, func(s *State) {
				s.Applied = []Applied{{Key: "c-review", Report: reviewBody}}
				s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "c1", Summary: "reviewed", Record: "rec-c-review", Version: 1,
					Report: reviewBody, Session: "s-reviewer", Completed: 200, Decision: ReviewDecision{State: DecisionApproved, Head: "c2"}}}
				s.MovedAt = 200
				s.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: VerdictRead, Report: "rec-c-review"}}
				s.Tasks[1].JoinedHead = "c1"
				s.LastEffect = 1
			}), []Effect{roundAsked(1, "c", 1)}}},
		},
		{
			name: "the pass of a merging task's last step waits for attestation, asking the read of its head once, and ends the step's run",
			control: "the merge's attestation gate never shuts; or a held task is not marked waiting; or a read asked in this step is asked " +
				"again when the waiting step is passed again; or the held pass ends no run",
			start: mergingTask(),
			steps: []step{{NewReport(200, mReport(true)), with(mTaken(mergingTask(), mReport(true)), func(s *State) {
				s.Tasks[0].Wait, s.Tasks[0].JoinedInputs = WaitAttestation, nil
				s.LastEffect = 2
			}), []Effect{{ID: 1, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "m", Position: 2, Entry: 1}},
				stepEnd(2, StepRecord{Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed, Record: "rec-m", Commit: "m1"})}}},
		},
		{
			name:    "the pass of a merging task's last step moves into the retro once its own work is attested",
			control: "the merge's attestation gate never opens",
			start:   mergingTask(),
			steps: []step{{NewReport(200, mReport(false)), with(mTaken(mergingTask(), mReport(false)), func(s *State) {
				s.Tasks[0].At = 3
				s.Runs = append(s.Runs, Run{Task: "m", Place: 3, Role: Implementer, Claim: cImplementer, Entry: 2, Given: true})
				s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "m", Place: 3, Role: Implementer, Entry: 2}}
				s.LastEffect = 4
			}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "m", Place: 3, Phase: Retro, Entry: 2,
				Report: Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "m1", Verdict: VerdictPass, Summary: "tests pass", Body: testBody,
					Record: "rec-m"}}},
				openStep(2, "LEG-7/m/3/implementer/2", 1), finished(3, "m", 2, Tester, Testing, "tests pass", VerdictPass),
				stepEnd(4, StepRecord{Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Result: ResultPassed, Record: "rec-m", Commit: "m1"})}}},
		},
		{
			name: "an attester's failure returns the input it failed to its implementation, tells the tasks that need that input and ends the attester's run",
			control: "an attesting task's failure returns as any step does; or no failed input is returned; or the returned input's task carries " +
				"no failure; or a told head is not marked; or the return of the inputs ends no run",
			start: returning,
			steps: []step{{NewReport(200, failA), with(returning, func(s *State) {
				s.Applied = []Applied{{Key: "c-fail", Report: failBody}}
				s.Rows = []Row{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA}, cRow(failA, 200)}
				s.MovedAt = 200
				s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictFail), evidenceOfC("b", "b1", VerdictPass)}
				s.Told = []Told{{Kind: ToldInputHead, Key: "LEG-7:3:d:a:a1:failed:c1"}}
				s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
				s.Tasks[2].Wait, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = WaitAttestation, "c1", bothInputs
				s.Runs = []Run{s.Runs[0], {Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 4, MovedBack: true, Given: true}, s.Runs[1], s.Runs[2], s.Runs[3]}
				s.Owed = []Owed{{Effect: 2, Claim: cImplA, Task: "a", Place: 1, Role: Implementer, Entry: 4}}
				s.LastEffect = 4
			}), []Effect{
				{ID: 1, Kind: EffectTell, Tell: Tell{Claim: cImplD, Role: Implementer, Task: "d",
					Why: "Task a of LEG-7 failed attestation at head c1 (implementation head a1). Task d needs its work. Your step and session are unchanged. Decide when to take this head. Preserve your own commits."}},
				{ID: 2, Kind: EffectOweTask, Owe: Owe{Claim: cImplA, Role: Implementer, Task: "a", Place: 1, Phase: Implementing, Entry: 4, MovedBack: true,
					Report: failCarried, Failed: FailedInput{Task: "c", Place: 1, Input: "a", Head: "a1"}}},
				openStep(3, "LEG-7/a/1/implementer/4", 2),
				stepEnd(4, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, Record: "rec-c", Commit: "c1"}),
			}}},
		},
		{
			name:    "an attester of the type review that fails an input returns that input to its implementation step",
			control: "a review step's return of the inputs returns nothing, or returns the input that passed",
			start:   criticizing,
			steps:   []step{{NewReport(200, criticFails), criticReturned(criticizing), criticOwesA}},
		},
		{
			name:    "an attested input returned to a busy agent keeps the failure and report on its waiting start",
			control: "the attested failure is lost when the input waits for its agent",
			start: with(criticizing, func(s *State) {
				s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning,
					Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplA, Implements: true}}})
			}),
			steps: []step{{NewReport(200, criticFails), with(criticReturned(with(criticizing, func(s *State) {
				s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning,
					Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplA, Implements: true}}})
			})), func(s *State) {
				s.Tasks[0].Wait = WaitAgent
				s.Runs = slices.Delete(s.Runs, 1, 2)
				s.Owed = nil
				s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 1, Role: Implementer, Claim: cImplA,
					ClaimAgent: cImplA, Since: 200, Episode: 1, Start: Owe{Claim: cImplA, Role: Implementer,
						Task: "a", Place: 1, Phase: Implementing, MovedBack: true,
						Report: Handoff{Role: trCritic, Session: "s-tester", Head: "c1", Verdict: VerdictFail, Summary: "tests fail"},
						Failed: FailedInput{Task: "c", Place: 1, Input: "a", Head: "a1"}}}}
			}), []Effect{
				{ID: 1, Kind: EffectAwaitAgent, Owe: Owe{Claim: cImplA, Role: Implementer, Task: "a", Place: 1,
					Phase: Implementing, MovedBack: true,
					Report: Handoff{Role: trCritic, Session: "s-tester", Head: "c1", Verdict: VerdictFail, Summary: "tests fail"},
					Failed: FailedInput{Task: "c", Place: 1, Input: "a", Head: "a1"}}, AgentWait: AgentWaitIdentity{Generation: 3, Since: 200, ClaimAgent: cImplA}},
				{ID: 2, Kind: EffectOpen, Open: core.Open{Kind: "start", Subject: "LEG-7/a/1/implementer/agent-wait",
					Episode: 1, Owner: owner, WorkLimit: core.StartBound}},
				stepEnd(3, StepRecord{Task: "c", Place: 1, Role: trCritic, Claim: trClaim, Entry: 1, Result: ResultFailed, Commit: "c1"}),
			}}},
		},
		{
			name:    "a reviewer's first report after its request for changes returned the inputs reaches the inputs' workers, writes its record on the reviewer's run and moves nothing",
			control: "the late review is not late, so the waiting step refuses it; or the late review moves as any review; or its report reaches no worker; or it writes no record on the reviewer's run",
			start:   late,
			steps: []step{{NewReport(200, lateReport), with(lateTaken, func(s *State) { s.LastEffect = 2 }), []Effect{{ID: 1, Kind: EffectLateReview, Late: LateReview{
				Claim: cImplA, Role: Implementer, Task: "a", Reviewed: "c",
				Report: Handoff{Word: "review", Version: 1, Role: Reviewer, Session: "s-reviewer", Head: "c1", Summary: "reviewed", Body: reviewBody,
					Record: "rec-c-review"},
				ReviewHead: "c1", ReviewBody: "fix a", ReworkHead: "a1", ReworkPlace: 2}},
				{ID: 2, Kind: EffectReportStep, Step: StepRecord{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Record: "rec-c-review"}}}}},
		},
		{
			name: "an input's repaired pass records its head, and the attester its failure waits on reads the inputs again after a new join",
			control: "the implementation pass records no passed head; or no settle runs after a taken report; or rejoinAttester rejoins nothing; " +
				"or a rejoin keeps its join attempt; or the rejoin keeps more of c's report than its completion's time and verdict",
			start: repaired,
			steps: []step{{NewReport(300, implA), with(repaired, func(s *State) {
				s.Applied = []Applied{{Key: "a-impl", Report: implBody}}
				s.Rows[0] = Row{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Commit: "a2", Summary: "implemented", Record: "rec-a", Version: 2,
					Report: implBody, Session: "s-impl-a", Completed: 300}
				s.MovedAt = 300
				s.Tasks[0].State, s.Tasks[0].PassedHead, s.Tasks[0].JoinedHead = TaskPassed, "a2", "a2"
				s.Tasks[2].Wait, s.Tasks[2].Pass, s.Tasks[2].JoinAttempt = WaitJoin, 1, 2
				// The rejoin enters c's step: its row keeps of its report the completion's time and verdict
				// alone (rejoinedRow).
				s.Rows[1] = Row{Task: "c", Place: 1, Role: Tester, Claim: cTester, Verdict: VerdictFail, Completed: 200}
				s.Owed = nil
				s.LastEffect = 8
			}), []Effect{
				closeStep(4, "LEG-7/a/1/implementer/3", 2, core.Advanced),
				finished(5, "a", 1, Implementer, Implementing, "implemented", ""),
				stepEnd(6, StepRecord{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 3, Result: ResultPassed, Record: "rec-a", Commit: "a2"}),
				{ID: 7, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "a", Position: 1, Entry: 3}},
				{ID: 8, Kind: EffectJoin, Join: Join{Task: "c", Attempt: 2, Role: Tester, Place: 1, Phase: Testing, From: Testing,
					Reason: "Fetch the task branch and read the corrected joined inputs. Keep your own commits; do not reset the branch."}},
			}}},
		},
	}
}

// Rule 14a's fence takes the review policy from the type of the step the task stands at, so a
// custom review role is told the review role's restart as the reviewer is (restated from main's
// engine test TestAMergedForwardRefusalUsesTheDeploymentsReviewPolicy, whose engine function the
// core replaces). A critic standing at a step of type review and a checker standing at a step of
// type testing each complete at the head the landed merge forward replaced: both are refused,
// naming the role, the phase, the replaced head, the landed head and the pull request's head, with
// no wait for an open merge and no merge of their own; only the critic is told that the daemon
// starts its process again at the new head, and the checker is told to work at that head now. A
// completion at the new head is not fenced. Its control: the words choosing the review text by the
// role Reviewer alone, under which the critic is told the checker's words.
func TestAMergedForwardRefusalUsesTheStepsReviewType(t *testing.T) {
	t.Parallel()
	const restart = "the daemon starts your process again at head h2"
	for _, tc := range []struct {
		role, typ string
		reviews   bool
	}{
		{role: "critic", typ: TypeReview, reviews: true},
		{role: "checker", typ: TypeTesting},
	} {
		task := Task{ID: "a", Line: []LineStep{{Phase: StepPhase, Role: tc.role, Type: tc.typ}}, At: 1, State: TaskRunning}
		s := State{Issue: issueKey, Tasks: []Task{task}, PullRequest: PullRequest{State: PullRequestOpen, Number: 42, Head: "h2", Task: "a",
			MergeForward: MergeForward{Head: "h1", Base: "main", Phase: StepPhase, Landed: "h2"}}}
		words, fenced := mergedForwardRefusal(s, task, Report{Role: tc.role, Commit: "h1"}, StepPhase, true)
		if !fenced || !strings.Contains(words, "is at head h1, and a merge of main forward replaced that head with head h2") ||
			strings.Contains(words, "Wait for the daemon's message") || strings.Contains(words, "the merge is yours to make") {
			t.Errorf("%s's completion at the replaced head = %q, fenced %t; want a refusal naming h1 replaced by h2, with no wait and no merge of its own",
				tc.role, words, fenced)
		}
		if got := strings.Contains(words, restart); got != tc.reviews {
			t.Errorf("%s at a step of type %s is told the review restart (%q) = %t, want %t: %q", tc.role, tc.typ, restart, got, tc.reviews, words)
		}
		if words, fenced := mergedForwardRefusal(s, task, Report{Role: tc.role, Commit: "h2"}, StepPhase, true); fenced || words != "" {
			t.Errorf("%s's completion at the new head = %q, fenced %t; want no fence", tc.role, words, fenced)
		}
	}
}

// Rule 14a's fence tells a planner held at its start to wait for the open merge (restated from
// main's engine test TestARefusalTellsAPlannerHeldAtItsStartToWaitForTheOpenMerge, whose engine
// function the core replaces). A merge forward asked in reviewing landed, replacing h1 with h2, and
// a second merge forward of h2 is asked and has not landed. The planner stands at its step, held by
// that open ask (heldWorker), and completes planning at h1: it is refused, naming h1 replaced by
// h2, and told to wait for the daemon's message that the open merge of main onto h2 landed, in
// words of their own, not the words that tell a worker to work at h2 now. Its control: the fence
// without its hold (wait never set), under which the planner is told to work at h2 now.
func TestARefusalTellsAPlannerHeldAtItsStartToWaitForTheOpenMerge(t *testing.T) {
	t.Parallel()
	task := Task{ID: "a", Line: []LineStep{{Phase: Planning, Role: Planner, Type: TypePlanning}}, At: 1, State: TaskRunning}
	s := State{Issue: issueKey, Tasks: []Task{task}, PullRequest: PullRequest{State: PullRequestOpen, Number: 42, Head: "h2", Task: "a",
		MergeForward: MergeForward{Head: "h2", Base: "main", Phase: Reviewing, Earlier: []LandedMergeForward{{Head: "h1", Landed: "h2"}}}}}
	words, fenced := mergedForwardRefusal(s, task, Report{Role: Planner, Commit: "h1"}, Planning, true)
	held := mergedForward{issue: issueKey, role: Planner, reported: Planning, number: 42, head: "h2", base: "main",
		replaced: "h1", landed: "h2", wait: true}
	if !fenced || words != held.words() {
		t.Errorf("the planner's completion at h1 = %q, fenced %t; want it told to wait for the open merge of main onto h2:\n%q", words, fenced, held.words())
	}
	work := held
	work.wait = false
	if work.words() == held.words() {
		t.Errorf("the refusal tells waiting for the merge and working at once in the same words: %q", held.words())
	}
}

func TestFailureSharesOnlyTheJoinedHeadUnderRework(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, joined, verdict, refusal string
		failed                         []string
	}{
		{name: "failure_of_rework_head", joined: "a1", verdict: VerdictFail, failed: []string{"a"}},
		{name: "failure_of_another_head", joined: "a0", verdict: VerdictFail, failed: []string{"a"}, refusal: "ATTESTATION_INPUT_RUNNING"},
		{name: "pass_of_rework_head", joined: "a1", verdict: VerdictPass, refusal: "ATTESTATION_INPUT_RUNNING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := attesting()
			s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
			s.Runs = putRun(s.Runs, Run{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 3, MovedBack: true, Given: true})
			s.Tasks[2].JoinedHead = "c1"
			s.Tasks[2].JoinedInputs = []Input{{Key: "a", Head: tc.joined}, {Key: "b", Head: "b1"}}
			r := cReport(func(r *Report) {
				r.Verdict, r.FailedTasks = tc.verdict, tc.failed
				r.Read.Inputs = s.Tasks[2].JoinedInputs
			})
			next, effects := Step(s, NewReport(200, r))
			if tc.refusal != "" {
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != tc.refusal {
					t.Fatalf("effects = %+v, want only a refusal %s", effects, tc.refusal)
				}
				return
			}
			if next.Tasks[0].Pass != 1 || next.Tasks[0].At != 1 || next.Tasks[2].Wait != WaitAttestation {
				t.Fatalf("the failure did not keep the existing return: %+v", next.Tasks)
			}
			var reports []LateReview
			for _, effect := range effects {
				if effect.Kind == EffectLateReview {
					reports = append(reports, effect.Late)
				}
				if effect.Kind == EffectOweTask && effect.Owe.Task == "a" {
					t.Fatalf("the failure starts rework again: %+v", effect)
				}
			}
			if len(reports) != 1 || reports[0].Claim != cImplA || reports[0].Report.Body != r.Body ||
				reports[0].ReworkHead != "a1" || reports[0].ReworkPlace != 1 {
				t.Fatalf("shared report = %+v, want the original report sent to A's rework claim", reports)
			}
		})
	}
}

func TestSharedReportReachesTheReworksImplementer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   int64
	}{
		{"rework_at_the_implementer", 2},
		{"rework_moved_back_to_the_planner", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := attesting()
			s.Tasks[0].Line = []LineStep{
				{Phase: Planning, Role: Planner, Claim: cPlanner},
				{Phase: Implementing, Role: Implementer, Claim: cImplA, Implements: true},
			}
			s.Tasks[0].State, s.Tasks[0].Pass, s.Tasks[0].At = TaskRunning, 2, tc.at
			s.Runs[0].Place = 2
			s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
			r := cReport(func(r *Report) {
				cFail(r)
				r.FailedTasks = []string{"a"}
			})
			_, effects := Step(s, NewReport(200, r))
			if got, want := kindsOf(effects), []EffectKind{EffectLateReview, EffectEndStep}; !slices.Equal(got, want) {
				t.Fatalf("effects = %v, want %v: %+v", got, want, effects)
			}
			if got := effects[0].Late; got.Role != Implementer || got.Claim != cImplA || got.ReworkHead != "a1" || got.ReworkPlace != 2 {
				t.Fatalf("shared report = %+v, want it addressed to a's implementer (%s) at its last implementation step 2 for head a1", got, cImplA)
			}
		})
	}
}

func TestFailureSharesReworkWhileATaskVerifies(t *testing.T) {
	t.Parallel()
	s := whileVerifying(attesting(), true, "b")
	s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
	s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
	r := cReport(func(r *Report) {
		cFail(r)
		r.FailedTasks = []string{"a"}
	})
	next, effects := Step(s, NewReport(200, r))
	if got, want := kindsOf(effects), []EffectKind{EffectLateReview, EffectEndStep}; !slices.Equal(got, want) {
		t.Fatalf("effects = %v, want %v: %+v", got, want, effects)
	}
	if got := effects[0].Late; got.Claim != cImplA || got.ReworkHead != "a1" || got.Report.Body != r.Body {
		t.Errorf("shared report = %+v, want A's implementer to get C's failure for head a1", got)
	}
	if !reflect.DeepEqual(next.Tasks[0], s.Tasks[0]) || !reflect.DeepEqual(next.Tasks[3], s.Tasks[3]) || next.Tasks[2].Wait != WaitAttestation {
		t.Errorf("tasks = %+v, want A unchanged, M still verifying, and C waiting for attestation", next.Tasks)
	}
}

func TestOneFailureSharesOneInputAndReturnsAnother(t *testing.T) {
	t.Parallel()
	s := attesting()
	s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
	s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
	r := cReport(func(r *Report) {
		cFail(r)
		r.FailedTasks = []string{"a", "b"}
	})
	next, effects := Step(s, NewReport(200, r))
	want := []EffectKind{EffectLateReview, EffectOweTask, EffectOpen, EffectEndStep}
	if got := kindsOf(effects); !slices.Equal(got, want) {
		t.Fatalf("effects = %v, want %v: %+v", got, want, effects)
	}
	if got := effects[0].Late; got.Task != "a" || got.Claim != cImplA || got.ReworkHead != "a1" || got.Report.Body != r.Body {
		t.Errorf("shared report = %+v, want A's implementer to get C's failure for head a1", got)
	}
	failure := FailedInput{Task: "c", Place: 1, Input: "b", Head: "b1"}
	if got := effects[1].Owe; got.Task != "b" || got.Place != 1 || got.Claim != cImplB || !got.MovedBack ||
		!reflect.DeepEqual(got.Failed, failure) || got.Report.Body != r.Body {
		t.Errorf("return = %+v, want a new start for B's implementer with C's failure for head b1", got)
	}
	if !reflect.DeepEqual(next.Tasks[0], s.Tasks[0]) || next.Tasks[1].State != TaskRunning || next.Tasks[1].Pass != 1 || next.Tasks[2].Wait != WaitAttestation {
		t.Errorf("tasks = %+v, want A unchanged, B on its first return, and C waiting for attestation", next.Tasks)
	}
}

func TestFailureSharesHeldRework(t *testing.T) {
	t.Parallel()
	s := attesting()
	s.Tasks[0].State, s.Tasks[0].Pass = TaskHeld, 1
	s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
	r := cReport(func(r *Report) {
		cFail(r)
		r.FailedTasks = []string{"a"}
	})
	next, effects := Step(s, NewReport(200, r))
	if got, want := kindsOf(effects), []EffectKind{EffectLateReview, EffectEndStep}; !slices.Equal(got, want) {
		t.Fatalf("effects = %v, want %v: %+v", got, want, effects)
	}
	if got := effects[0].Late; got.Claim != cImplA || got.ReworkHead != "a1" || got.Report.Body != r.Body {
		t.Errorf("shared report = %+v, want A's implementer to get C's failure for head a1", got)
	}
	if !reflect.DeepEqual(next.Tasks[0], s.Tasks[0]) || next.Tasks[2].Wait != WaitAttestation {
		t.Errorf("tasks = %+v, want A still held and C waiting for attestation", next.Tasks)
	}
}

func TestFailureDoesNotPassAnUnnamedInputInRework(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, joinedB, refusal string
	}{
		{name: "both_inputs_read_at_their_rework_heads", joinedB: "b1"},
		{name: "unnamed_input_read_at_another_head", joinedB: "b0", refusal: "ATTESTATION_INPUT_RUNNING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := attesting()
			s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
			s.Tasks[1].State, s.Tasks[1].Pass = TaskRunning, 1
			s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: tc.joinedB}}
			r := cReport(func(r *Report) {
				cFail(r)
				r.FailedTasks, r.Read.Inputs = []string{"a"}, s.Tasks[2].JoinedInputs
			})
			next, effects := Step(s, NewReport(200, r))
			if tc.refusal != "" {
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != tc.refusal {
					t.Fatalf("effects = %+v, want only %s", effects, tc.refusal)
				}
				return
			}
			if got, want := kindsOf(effects), []EffectKind{EffectLateReview, EffectEndStep}; !slices.Equal(got, want) {
				t.Fatalf("effects = %v, want %v: %+v", got, want, effects)
			}
			if got := effects[0].Late; got.Task != "a" || got.Claim != cImplA || got.ReworkHead != "a1" {
				t.Errorf("shared report = %+v, want only A's implementer to get the report for head a1", got)
			}
			if want := []Attestation{evidenceOfC("a", "a1", VerdictFail)}; !slices.Equal(next.Evidence, want) {
				t.Errorf("evidence = %+v, want %+v and no pass of B", next.Evidence, want)
			}
			if !reflect.DeepEqual(next.Tasks[:2], s.Tasks[:2]) || next.Tasks[2].Wait != WaitAttestation {
				t.Errorf("tasks = %+v, want A and B unchanged and C waiting for attestation", next.Tasks)
			}
		})
	}
}
