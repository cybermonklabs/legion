package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The S7 entry carriers (INFRA-3570), pure: at each actual entry into a merge the core alone
// selects the owner's sign-off the entry consumes and the credit the merger's start carries
// (sign_off_credit, right before that start's owe_task or await_agent), and opens the entering
// task's retro beside its merge (retro_beside_merge); and on the move writer's observation of an
// entry (entry_applied) it selects the ordered merge-forward work of the place entered
// (merge_forward). Each case drives Step on a state built by hand.

// besideMergeLine is signOffLine with no retro place: the implementer, the reviewer, the owner's
// acceptance and the merge at place 4, a line of the retro beside the merge.
func besideMergeLine() []LineStep {
	return slices.Delete(signOffLine(), 3, 4)
}

// entryAccepting is task a of LEG-7 at its owner's acceptance (place 3) of besideMergeLine, its
// reviewer's row at place 2 completed, unsigned: a sign-off moves it into its merge.
func entryAccepting() State {
	return with(accepting(), func(s *State) { s.Tasks[0].Line = besideMergeLine() })
}

// entrySignedAccepting is entryAccepting signed off at 200 in an earlier fact: the record's mark of
// the acceptance (State.SignOffs) at generation gen with the reason unproved ("" for a proved
// mark), and the acceptance's row completed from it, as the loader presents a current mark.
func entrySignedAccepting(gen int64, unproved string) State {
	return with(entryAccepting(), func(s *State) {
		s.Rows = append(s.Rows, signOffRow(3))
		s.SignOffs = []SignOffMark{{Task: "a", Place: 3, Generation: gen, SignedAt: 200, Unproved: unproved}}
	})
}

// entryTwoAcceptances is entryAccepting on a line that names the owner's acceptance twice (P08):
// the implementer, an acceptance at place 2, the reviewer at 3, and the acceptance at 4 before the
// merge at 5, task a standing at the second, its reviewer's row at 3 completed. The owner signed the
// first acceptance off earlier in this generation, and that mark, whose reason is unproved, stands.
func entryTwoAcceptances(unproved string) State {
	return with(entryAccepting(), func(s *State) {
		line := besideMergeLine()
		s.Tasks[0].Line, s.Tasks[0].At = []LineStep{line[0], line[2], line[1], line[2], line[3]}, 4
		s.Runs = []Run{run(3, Reviewer, cReviewer, 1), {Task: "a", Place: 4, Role: Architect, Claim: owner}}
		s.Rows[0].Place = 3
		s.SignOffs = []SignOffMark{{Task: "a", Place: 2, Generation: 3, SignedAt: 150, Unproved: unproved}}
	})
}

// entrySerialAtRetro is task a of LEG-7 at its retro, place 4 of signOffLine (the implementer, the
// reviewer, the owner's acceptance, the retro, the merge at 5), the implementer's second entry given
// there, past its owner's acceptance; its own pull request #12 open at h2. The retro's report moves
// it into its merge.
func entrySerialAtRetro() State {
	reviewed := reviewedRow(DecisionApproved, "h2")
	reviewed.Place = 2
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 250, LastEffect: 7,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2", Repo: "acme/widgets", Number: 12, Task: "a"},
		Tasks:       []Task{{ID: "a", Line: signOffLine(), At: 4, State: TaskRunning, PullState: PullRequestOpen, PullHead: "h2"}},
		Runs: []Run{run(1, Implementer, cImplementer, 1), run(2, Reviewer, cReviewer, 1), {Task: "a", Place: 3, Role: Architect, Claim: owner},
			run(4, Implementer, cImplementer, 2)},
		Rows: []Row{reviewed},
	}
}

// entryRetroDone is the implementer's report of task a's retro at entrySerialAtRetro.
func entryRetroDone() Event {
	return NewReport(300, retroReport(4, "fit"))
}

// ownMergeMade is s with task a's own pull request #12 merged to main, as the loader gives it both
// to the state and to the task: its move into the merge takes that merge (takesMergeAtMove).
func ownMergeMade(s State) State {
	return with(s, func(s *State) {
		s.PullRequest.State, s.PullRequest.Repo, s.PullRequest.Number = PullRequestMerged, "acme/widgets", 12
		s.Tasks[0].PullState, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = PullRequestMerged, "acme/widgets", 12
	})
}

// stackedMergeMade is s with task a's own pull request merged into another issue's branch: its move
// into the merge stands with no worker and takes nothing.
func stackedMergeMade(s State) State {
	return with(s, func(s *State) {
		s.PullRequest.State = PullRequestMerged
		s.Tasks[0].PullState, s.Tasks[0].PullMergedIntoIssueBase = PullRequestMerged, true
	})
}

// entryBusyMerge is two tasks of LEG-7 on besideMergeLine: a stands at its merge, place 4, its merger
// at work there and its retro opened (D4: the merge holds the merger's one agent), and b stands at
// its owner's acceptance, place 3, its reviewer's row at place 2 completed, unsigned.
func entryBusyMerge() State {
	line := besideMergeLine()
	reviewedB := reviewedRow(DecisionApproved, "h2")
	reviewedB.Task, reviewedB.Place = "b", 2
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 200, LastEffect: 10,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "hb", Repo: "acme/widgets", Number: 13, Task: "b"},
		Tasks: []Task{
			{ID: "a", Line: line, At: 4, State: TaskRunning, PassedHead: "ha", PullState: PullRequestOpen, PullHead: "ha", RetroOpened: true},
			{ID: "b", Line: line, At: 3, State: TaskRunning, PullState: PullRequestOpen, PullHead: "hb"},
		},
		Runs: []Run{
			{Task: "a", Place: 4, Role: Merger, Claim: cMerger, Entry: 1, Given: true},
			{Task: "b", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true},
			{Task: "b", Place: 3, Role: Architect, Claim: owner},
		},
		Rows: []Row{reviewedB},
	}
}

// entryReleased is waiting, b held at its merge for the merger's agent, once a's take released that
// agent: a stands done at its merge.
func entryReleased(waiting State) State {
	return with(waiting, func(s *State) {
		ai, _ := taskIndex(s.Tasks, "a")
		s.Tasks[ai].State = TaskDone
	})
}

// mergerStartAt is the index among effects of the first start the merge of task owes its merger
// (an owe_task, or the await_agent that holds it for a busy agent), -1 for none.
func mergerStartAt(effects []Effect, task string) int {
	return slices.IndexFunc(effects, func(e Effect) bool {
		return (e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent) && e.Owe.Task == task && e.Owe.Role == Merger
	})
}

// kindAt is the index of each effect of kind among effects whose step, owe or retro names task.
func kindAt(effects []Effect, kind EffectKind, task string) []int {
	var at []int
	for i, e := range effects {
		if e.Kind != kind {
			continue
		}
		if e.Step.Task == task || e.Owe.Task == task || e.Retro.Task == task {
			at = append(at, i)
		}
	}
	return at
}

// marksOf is the marks of s (State.SignOffs), none as an empty list.
func marksOf(s State) []SignOffMark {
	if len(s.SignOffs) == 0 {
		return []SignOffMark{}
	}
	return s.SignOffs
}

// An actual entry into a merge consumes the owner's sign-off the record holds of the entering
// task's acceptance place, whatever its generation, and the merger's start it owes carries the
// credit of that mark, right before that start: a current proved mark gives the start its
// supervise priority, a current unproved mark gives it the reason the start logs once and no
// priority, and a stale mark gives nothing. A line that names the acceptance twice (P08) consumes
// the mark of the last acceptance before the merge, the one whose sign-off releases it, and keeps
// the earlier one. A take of a merge already made and a stacked merge with no worker consume the
// mark and credit nothing. S4's direct sign-off puts its own mark in the step, which the entry it
// makes consumes in the same step, leaving no mark to save; a sign-off whose move stops before the
// merge keeps its mark for the entry. A busy entry (D4) consumes the entering task's mark at its
// entry and credits its held start; the agent's release credits nothing again. Planted faults it
// catches: a consume on the start only, unproved priority, a credit after the start, a mark left
// for a later entry, the first acceptance's mark consumed in place of the last, and a credit given
// again at the release.
func TestMergeEntryConsumesTheExactSignOff(t *testing.T) {
	t.Parallel()
	const reason = "the records prove neither that an earlier release's sign-off is owed nor that a move into merging used it"
	for _, c := range []struct {
		name  string
		start State
		event Event
		task  string
		// credit is the credit the merger's start of the entry carries, zero for none.
		credit SignOffCredit
		// starts is the kind of that start, "" where the merge owes no merger (a take, a stacked
		// merge).
		starts EffectKind
		// marks is State.SignOffs after the step.
		marks []SignOffMark
	}{
		{name: "the owner's sign-off into the merge consumes the mark it made and credits the merger's start",
			start: entryAccepting(), event: NewSignOff(300, "a"), task: "a",
			credit: SignOffCredit{Proved: true}, starts: EffectOweTask, marks: []SignOffMark{}},
		{name: "a settle that moves a task signed off earlier consumes the current proved mark",
			start: entrySignedAccepting(3, ""), event: NewSettle(300), task: "a",
			credit: SignOffCredit{Proved: true}, starts: EffectOweTask, marks: []SignOffMark{}},
		{name: "a current unproved mark gives the start its reason and no priority",
			start: entrySignedAccepting(3, reason), event: NewSettle(300), task: "a",
			credit: SignOffCredit{Unproved: reason}, starts: EffectOweTask, marks: []SignOffMark{}},
		{name: "the retro's end consumes the current mark of the acceptance before it",
			start: with(entrySerialAtRetro(), func(s *State) {
				s.SignOffs = []SignOffMark{{Task: "a", Place: 3, Generation: 3, SignedAt: 200}}
			}), event: entryRetroDone(), task: "a",
			credit: SignOffCredit{Proved: true}, starts: EffectOweTask, marks: []SignOffMark{}},
		{name: "a stale mark is consumed and credits nothing",
			start: with(entrySerialAtRetro(), func(s *State) {
				s.SignOffs = []SignOffMark{{Task: "a", Place: 3, Generation: 2, SignedAt: 100}}
			}), event: entryRetroDone(), task: "a",
			starts: EffectOweTask, marks: []SignOffMark{}},
		{name: "control: an entry with no mark credits nothing",
			start: entrySerialAtRetro(), event: entryRetroDone(), task: "a",
			starts: EffectOweTask, marks: []SignOffMark{}},
		{name: "the take of a merge already made consumes the mark and credits nothing",
			start: ownMergeMade(with(entrySerialAtRetro(), func(s *State) {
				s.SignOffs = []SignOffMark{{Task: "a", Place: 3, Generation: 3, SignedAt: 200}}
			})), event: entryRetroDone(), task: "a", marks: []SignOffMark{}},
		{name: "a stacked merge with no worker consumes the mark and credits nothing",
			start: stackedMergeMade(with(entrySerialAtRetro(), func(s *State) {
				s.SignOffs = []SignOffMark{{Task: "a", Place: 3, Generation: 3, SignedAt: 200}}
			})), event: entryRetroDone(), task: "a", marks: []SignOffMark{}},
		{name: "a busy merge consumes the entering task's mark at its entry and credits its held start",
			start: entryBusyMerge(), event: NewSignOff(300, "b"), task: "b",
			credit: SignOffCredit{Proved: true}, starts: EffectAwaitAgent, marks: []SignOffMark{}},
		{name: "a line of two acceptances consumes the last one's mark and keeps the earlier one",
			start: entryTwoAcceptances(reason), event: NewSignOff(300, "a"), task: "a",
			credit: SignOffCredit{Proved: true}, starts: EffectOweTask,
			marks: []SignOffMark{{Task: "a", Place: 2, Generation: 3, SignedAt: 150, Unproved: reason}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			next, effects := Step(c.start, c.event)
			start := mergerStartAt(effects, c.task)
			if c.starts == "" {
				if start >= 0 {
					t.Fatalf("the entry owed %s's merger %s; want no merger start\n%s", c.task, effects[start].Kind, encoded(effects))
				}
			} else if start < 0 || effects[start].Kind != c.starts {
				t.Fatalf("the entry owed %s's merger no %s; want one\n%s", c.task, c.starts, encoded(effects))
			}
			credits := kindAt(effects, EffectSignOffCredit, c.task)
			if c.credit == (SignOffCredit{}) {
				for _, i := range credits {
					if effects[i].Credit != (SignOffCredit{}) {
						t.Errorf("the entry carried the credit %+v on %s's merger start; want none\n%s", effects[i].Credit, c.task, encoded(effects))
					}
				}
			} else {
				if len(credits) != 1 || effects[credits[0]].Credit != c.credit {
					t.Errorf("the entry's sign_off_credit effects of %s = %v; want one carrying %+v\n%s", c.task, credits, c.credit, encoded(effects))
				} else if credit := effects[credits[0]]; credits[0] != start-1 || credit.Step.Place != effects[start].Owe.Place {
					t.Errorf("the sign_off_credit at %d names place %d; want it right before the merger's start at %d, its place %d\n%s",
						credits[0], credit.Step.Place, start, effects[start].Owe.Place, encoded(effects))
				}
			}
			if got := marksOf(next); !reflect.DeepEqual(got, c.marks) {
				t.Errorf("the marks after the entry = %+v; want %+v: the entry consumes the mark of its task's acceptance", got, c.marks)
			}
		})
	}

	t.Run("a sign-off whose move stops before the merge keeps its mark for the entry", func(t *testing.T) {
		t.Parallel()
		acceptTester := acceptTesterLine()
		beforeReviewer := with(accepting(), func(s *State) {
			s.Tasks[0].Line, s.Tasks[0].At = []LineStep{acceptTester[0], acceptTester[1], {Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}, 2
			s.Runs, s.Rows = nil, nil
		})
		next, effects := Step(beforeReviewer, NewSignOff(300, ""))
		if next.Tasks[0].At != 3 || len(effects) == 0 || effects[0].Owe.Role != Reviewer {
			t.Fatalf("control: the sign-off of an acceptance before a reviewer left the task at %d and answered %s; want it owed to its reviewer at 3",
				next.Tasks[0].At, encoded(effects))
		}
		if credits := kindAt(effects, EffectSignOffCredit, "a"); len(credits) != 0 {
			t.Errorf("the move to the reviewer carried sign_off_credit effects %v; want none: no merge was entered", credits)
		}
		if want := []SignOffMark{{Task: "a", Place: 2, Generation: 3, SignedAt: 300}}; !reflect.DeepEqual(marksOf(next), want) {
			t.Errorf("the marks after the sign-off = %+v; want %+v: S4's sign-off puts its mark in the step, kept until an entry into the merge",
				marksOf(next), want)
		}
	})

	t.Run("the agent's release of a busy entry credits nothing again", func(t *testing.T) {
		t.Parallel()
		waiting, _ := Step(entryBusyMerge(), NewSignOff(300, "b"))
		if b, _ := taskOf(waiting.Tasks, "b"); b.At != 4 || b.Wait != WaitAgent {
			t.Fatalf("control: b stands at %d waiting %q after its sign-off; want it at its merge, 4, waiting for the merger's agent", b.At, b.Wait)
		}
		started, effects := Step(entryReleased(waiting), NewAgentAvailable(400, 3))
		if mergerStartAt(effects, "b") < 0 {
			t.Fatalf("control: the agent's release owed b's merger nothing\n%s", encoded(effects))
		}
		if credits := kindAt(effects, EffectSignOffCredit, "b"); len(credits) != 0 {
			t.Errorf("the release carried sign_off_credit effects %v; want none: the held start keeps the credit its entry consumed\n%s",
				credits, encoded(effects))
		}
		if !reflect.DeepEqual(marksOf(started), []SignOffMark{}) {
			t.Errorf("the marks after the release = %+v; want none", marksOf(started))
		}
	})
}

// The entry of a task into the merge of a line of the retro beside the merge opens that task's
// retro of no phase (retro_beside_merge, keyed by the issue, its generation and the task) once,
// right after the merger's start it owes, and before the take of a merge already made; a stacked
// merge with no worker opens it too. A task whose retro ever opened, an ended one among them, gets
// none, a serial line's entry opens none, and a busy entry opens the entering task's own retro at
// its entry, never the occupying sibling's, and the agent's release opens none. Planted faults: the
// retro keyed by the issue alone, the retro deferred to the release, an ended retro reopened, the
// entry work after the take.
func TestMergeEntryOpensOneRetroBeforeTakingMerge(t *testing.T) {
	t.Parallel()
	retros := func(effects []Effect) []RetroBesideMerge {
		var got []RetroBesideMerge
		for _, e := range effects {
			if e.Kind == EffectRetroBesideMerge {
				got = append(got, e.Retro)
			}
		}
		return got
	}
	opened := func(s State, id string) bool {
		task, _ := taskOf(s.Tasks, id)
		return task.RetroOpened
	}

	t.Run("the sign-off's entry into the merge opens the task's retro once, after the merger's start", func(t *testing.T) {
		t.Parallel()
		next, effects := Step(entryAccepting(), NewSignOff(300, "a"))
		start := mergerStartAt(effects, "a")
		if start < 0 {
			t.Fatalf("control: the sign-off owed no merger\n%s", encoded(effects))
		}
		if got, want := retros(effects), []RetroBesideMerge{{Task: "a", Place: 4, Generation: 3}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the entry opened the retros %+v; want %+v\n%s", got, want, encoded(effects))
		}
		if at := kindAt(effects, EffectRetroBesideMerge, "a"); at[0] < start {
			t.Errorf("the retro_beside_merge at %d comes before the merger's start at %d; want it after", at[0], start)
		}
		if !opened(next, "a") {
			t.Errorf("task a's retro is not marked opened after the entry (Task.RetroOpened); a later entry would open it again")
		}
		if again, effects := Step(next, NewSettle(400)); len(retros(effects)) != 0 || !opened(again, "a") {
			t.Errorf("the settle after the entry opened the retros %+v; want none", retros(effects))
		}
	})

	t.Run("control: a task whose retro ever opened gets none", func(t *testing.T) {
		t.Parallel()
		start := with(entryAccepting(), func(s *State) { s.Tasks[0].RetroOpened = true })
		_, effects := Step(start, NewSignOff(300, "a"))
		if mergerStartAt(effects, "a") < 0 {
			t.Fatalf("the sign-off owed no merger\n%s", encoded(effects))
		}
		if got := retros(effects); len(got) != 0 {
			t.Errorf("the entry opened the retros %+v; want none: an ended retro counts", got)
		}
	})

	t.Run("control: a serial line's entry into the merge opens none", func(t *testing.T) {
		t.Parallel()
		_, effects := Step(entrySerialAtRetro(), entryRetroDone())
		if mergerStartAt(effects, "a") < 0 {
			t.Fatalf("the retro's end owed no merger\n%s", encoded(effects))
		}
		if got := retros(effects); len(got) != 0 {
			t.Errorf("the entry opened the retros %+v; want none on a line with a retro place", got)
		}
	})

	t.Run("the take of a merge already made opens the retro before it takes the merge", func(t *testing.T) {
		t.Parallel()
		next, effects := Step(ownMergeMade(entryAccepting()), NewSignOff(300, "a"))
		takes := kindAt(effects, EffectTakeMerge, "a")
		if len(takes) != 1 || mergerStartAt(effects, "a") >= 0 {
			t.Fatalf("control: the sign-off into a merge already made answered %s; want its one take and no merger", encoded(effects))
		}
		at := kindAt(effects, EffectRetroBesideMerge, "a")
		if len(at) != 1 || effects[at[0]].Retro != (RetroBesideMerge{Task: "a", Place: 4, Generation: 3}) {
			t.Fatalf("the entry opened the retros %+v; want a's one retro at its merge\n%s", retros(effects), encoded(effects))
		}
		if at[0] > takes[0] {
			t.Errorf("the retro_beside_merge at %d comes after the take at %d; want the entry's work before the take", at[0], takes[0])
		}
		if !opened(next, "a") {
			t.Errorf("task a's retro is not marked opened after the take")
		}
	})

	t.Run("a stacked merge with no worker opens the retro", func(t *testing.T) {
		t.Parallel()
		_, effects := Step(stackedMergeMade(entryAccepting()), NewSignOff(300, "a"))
		if mergerStartAt(effects, "a") >= 0 || len(kindAt(effects, EffectTakeMerge, "a")) != 0 {
			t.Fatalf("control: the stacked merge answered %s; want no merger and no take", encoded(effects))
		}
		if got, want := retros(effects), []RetroBesideMerge{{Task: "a", Place: 4, Generation: 3}}; !reflect.DeepEqual(got, want) {
			t.Errorf("the stacked entry opened the retros %+v; want %+v", got, want)
		}
	})

	t.Run("a busy entry opens the entering task's own retro at its entry, and the release opens none", func(t *testing.T) {
		t.Parallel()
		waiting, effects := Step(entryBusyMerge(), NewSignOff(300, "b"))
		if b, _ := taskOf(waiting.Tasks, "b"); b.At != 4 || b.Wait != WaitAgent || mergerStartAt(effects, "b") < 0 {
			t.Fatalf("control: b stands at %d waiting %q, its merger start at %d; want it held at its merge for the merger's agent",
				b.At, b.Wait, mergerStartAt(effects, "b"))
		}
		if got, want := retros(effects), []RetroBesideMerge{{Task: "b", Place: 4, Generation: 3}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("b's busy entry opened the retros %+v; want b's own, at its entry\n%s", got, encoded(effects))
		}
		if !opened(waiting, "b") || !opened(waiting, "a") {
			t.Errorf("after b's entry the retros are marked opened a=%t b=%t; want both", opened(waiting, "a"), opened(waiting, "b"))
		}
		_, released := Step(entryReleased(waiting), NewAgentAvailable(400, 3))
		if mergerStartAt(released, "b") < 0 {
			t.Fatalf("control: the release owed b's merger nothing\n%s", encoded(released))
		}
		if got := retros(released); len(got) != 0 {
			t.Errorf("the release opened the retros %+v; want none: the retro opened at the entry", got)
		}
	})
}

// entryRow is the key of task a's pull request #12 in these cases.
var entryRow = PullRequestKey{Repo: "acme/widgets", Number: 12}

// entryPull is task a's pull request #12, open at head, conflicting at conflicting ("" for none),
// holding the stored ask asked (the zero MergeForward for none).
func entryPull(head, conflicting string, asked MergeForward) PullRequest {
	return PullRequest{State: PullRequestOpen, Head: head, Repo: entryRow.Repo, Number: entryRow.Number, Task: "a", Branch: "legion/LEG-7",
		ConflictingHead: conflicting, MergeForward: asked}
}

// entryState is task a of LEG-7 standing at place at of line in state, with the entry inputs of an
// observation of its entry there (EventEntryApplied): pr the entry's pull request, the actual phase
// current, the effective phase effective, and the task's workers.
func entryState(line []LineStep, at int64, state TaskState, pr PullRequest, current, effective Phase, workers EntryWorkers) State {
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 300, LastEffect: 20,
		PullRequest:      pr,
		Tasks:            []Task{{ID: "a", Line: line, At: at, State: state, PullState: pr.State, PullHead: pr.Head, PullRepo: pr.Repo, PullNumber: pr.Number}},
		EntryPullRequest: pr, EntryCurrentPhase: current, EntryEffectivePhase: effective, EntryWorkers: workers}
}

// entryOf is the observation of task a's entry at place, a move, at the issue's generation 3.
func entryOf(place int64) Event {
	return NewEntryApplied(400, EntryApplied{Generation: 3, Task: "a", Place: place, Kind: EntryMove})
}

// atMerge is task a at its merge, place 4 of besideMergeLine, on pr, the merger its running and
// latest worker, no hold.
func atMerge(pr PullRequest) State {
	return entryState(besideMergeLine(), 4, TaskRunning, pr, Merging, Merging,
		EntryWorkers{RunningRole: Merger, LatestRunRole: Merger, ImplementationRole: Implementer})
}

// forwardOps is the operations of every merge_forward effect among effects, in order, and the count
// of those effects.
func forwardOps(effects []Effect) ([]MergeForwardOp, int) {
	ops, n := []MergeForwardOp{}, 0
	for _, e := range effects {
		if e.Kind == EffectMergeForward {
			ops, n = append(ops, e.ForwardOps...), n+1
		}
	}
	return ops, n
}

// forwardView is what a case reads of an operation: every field of an ask; the role of a withdraw, a
// hold and a re-ask; and the row alone of a drop and a tell.
func forwardView(op MergeForwardOp) MergeForwardOp {
	switch op.Kind {
	case ForwardAsk:
		return op
	case ForwardWithdraw, ForwardHold, ForwardReask:
		return MergeForwardOp{Kind: op.Kind, Row: op.Row, Role: op.Role}
	}
	return MergeForwardOp{Kind: op.Kind, Row: op.Row}
}

func forwardViews(ops []MergeForwardOp) []MergeForwardOp {
	views := []MergeForwardOp{}
	for _, op := range ops {
		views = append(views, forwardView(op))
	}
	return views
}

// requireForward fails t unless effects hold at most one merge_forward effect whose operations read
// as want (forwardView), in order.
func requireForward(t *testing.T, effects []Effect, want []MergeForwardOp) {
	t.Helper()
	ops, n := forwardOps(effects)
	if n > 1 {
		t.Errorf("the entry emitted %d merge_forward effects; want at most one\n%s", n, encoded(effects))
	}
	if got := forwardViews(ops); !reflect.DeepEqual(got, forwardViews(want)) {
		t.Errorf("the entry's merge-forward operations = %+v; want %+v\n%s", got, forwardViews(want), encoded(effects))
	}
}

// joinedStepLine is a joined custom step at phase step: the builder's implementation step and the
// coder's, run together.
func joinedStepLine() []LineStep {
	return []LineStep{
		{Phase: StepPhase, Role: "builder", Claim: "LEG-7/builder", Implements: true, Type: "implementation"},
		{Phase: StepPhase, Role: "coder", Claim: "LEG-7/coder", Implements: true, Type: "implementation"},
	}
}

// The merge-forward work the core selects on the observation of an entry (§4 of the S7 plan), on
// the entry's own pull request: the implementation step drops the forward (a stale role's ask
// withdrawn first, outside a lingering tree only, while the drop stands inside it); a confirmed
// conflict in merging asks the merger, merge-next, and a withdrawn ask still open gives way to it
// with no second withdrawal; a test or review round withdraws the implementer's ask before the
// conflict's notice, a legacy ask that names no role read as the implementer's; a held joined step
// reads the owed check of the fresh ask over the latest runs and the withdrawal over the running
// steps alone, and asks the implementation agent at the effective phase, Own; an owed ask holds the
// started worker; and no selected pull request selects nothing. Planted faults: open read as owed,
// the no-runs view in the fresh guard, the actual phase for the fresh ask, the round notice
// suppressed.
func TestEntryMergeForwardActions(t *testing.T) {
	t.Parallel()
	implementerAsk := MergeForward{Head: "h2", Base: "main", Role: Implementer, Phase: Implementing, Own: true}
	implementing := EntryWorkers{RunningRole: Implementer, LatestRunRole: Implementer, ImplementationRole: Implementer}
	reviewing := EntryWorkers{RunningRole: Reviewer, LatestRunRole: Reviewer, ImplementationRole: Implementer}
	coderAsk := MergeForward{Head: "h2", Base: "main", Role: "coder", Phase: StepPhase, Own: true}
	heldJoined := func(latest string) State {
		return entryState(joinedStepLine(), 1, TaskHeld, entryPull("h2", "h2", coderAsk), Held, StepPhase,
			EntryWorkers{RunningRole: "builder", LatestRunRole: latest, ImplementationRole: "builder"})
	}
	for _, c := range []struct {
		name  string
		start State
		place int64
		want  []MergeForwardOp
		// tells says a tell of the confirmed conflict may follow want.
		tells bool
	}{
		{name: "the implementation step drops the forward",
			start: entryState(signOffLine(), 1, TaskRunning, entryPull("h2", "", MergeForward{Head: "h1", Base: "main", Role: Implementer,
				Phase: Implementing, Own: true}), Implementing, Implementing, implementing), place: 1,
			want: []MergeForwardOp{{Kind: ForwardDrop, Row: entryRow}}},
		{name: "a stale role's ask is withdrawn before the drop",
			start: entryState(signOffLine(), 1, TaskRunning, entryPull("h2", "", MergeForward{Head: "h2", Base: "main", Role: "builder",
				Phase: Implementing, Own: true}), Implementing, Implementing, implementing), place: 1,
			want: []MergeForwardOp{{Kind: ForwardWithdraw, Row: entryRow, Role: "builder"}, {Kind: ForwardDrop, Row: entryRow}}},
		{name: "a lingering tree keeps the drop and withdraws nothing",
			start: with(entryState(signOffLine(), 1, TaskRunning, entryPull("h2", "", MergeForward{Head: "h2", Base: "main", Role: "builder",
				Phase: Implementing, Own: true}), Implementing, Implementing, implementing), func(s *State) { s.Lingers = true }), place: 1,
			want: []MergeForwardOp{{Kind: ForwardDrop, Row: entryRow}}},
		{name: "a confirmed conflict in merging asks the merger",
			start: atMerge(entryPull("h2", "h2", MergeForward{})), place: 4,
			want: []MergeForwardOp{{Kind: ForwardAsk, Row: entryRow, Head: "h2", Role: Merger, Phase: Merging, Why: "merge-next"}}},
		{name: "a withdrawn ask still open gives way to the merger's with no second withdrawal",
			start: atMerge(entryPull("h2", "h2", MergeForward{Head: "h2", Base: "main", Role: Implementer, Phase: Retro, Withdrawn: true})), place: 4,
			want: []MergeForwardOp{{Kind: ForwardAsk, Row: entryRow, Head: "h2", Role: Merger, Phase: Merging, Why: "merge-next"}}},
		{name: "a review round withdraws the implementer's ask before the conflict's notice",
			start: entryState(signOffLine(), 2, TaskRunning, entryPull("h2", "h2", implementerAsk), Reviewing, Reviewing, reviewing), place: 2,
			want: []MergeForwardOp{{Kind: ForwardWithdraw, Row: entryRow, Role: Implementer}, {Kind: ForwardTell, Row: entryRow}}},
		{name: "a legacy ask that names no role is the implementer's",
			start: entryState(signOffLine(), 2, TaskRunning, entryPull("h2", "h2", MergeForward{Head: "h2", Base: "main", Phase: Implementing, Own: true}),
				Reviewing, Reviewing, reviewing), place: 2,
			want: []MergeForwardOp{{Kind: ForwardWithdraw, Row: entryRow, Role: Implementer}, {Kind: ForwardTell, Row: entryRow}}},
		{name: "a held joined step with the coder's ended run withdraws the coder's ask and asks nobody",
			start: heldJoined("coder"), place: 1, tells: true,
			want: []MergeForwardOp{{Kind: ForwardWithdraw, Row: entryRow, Role: "coder"}}},
		{name: "a held joined step with no stored run asks the builder at step, Own",
			start: heldJoined("builder"), place: 1,
			want: []MergeForwardOp{{Kind: ForwardAsk, Row: entryRow, Head: "h2", Role: "builder", Phase: StepPhase, Own: true, Why: "base-rules-unread"}}},
		{name: "an owed ask holds the started worker",
			start: with(atMerge(entryPull("h2", "h2", MergeForward{Head: "h2", Base: "main", Role: Implementer, Phase: Retro})), func(s *State) {
				s.EntryWorkers.HoldRole = Merger
			}), place: 4,
			want: []MergeForwardOp{{Kind: ForwardHold, Row: entryRow, Role: Merger}}},
		{name: "control: no selected pull request selects nothing",
			start: atMerge(PullRequest{}), place: 4, want: []MergeForwardOp{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			given := clone(c.start)
			_, effects := Step(c.start, entryOf(c.place))
			if !reflect.DeepEqual(c.start, given) {
				t.Fatalf("the step changed the state it was given")
			}
			if c.tells {
				// The held joined step's notice of the confirmed conflict is the writer's to fence
				// (W/conflict_notice.go); the case reads the asks and the withdrawals alone.
				effects = slices.Clone(effects)
				for i := range effects {
					if effects[i].Kind == EffectMergeForward {
						effects[i].ForwardOps = slices.DeleteFunc(slices.Clone(effects[i].ForwardOps), func(op MergeForwardOp) bool { return op.Kind == ForwardTell })
					}
				}
			}
			requireForward(t, effects, c.want)
		})
	}
}

// An entry's merge-forward work reads the pull request of the moved task's applicable run
// (State.EntryPullRequest), never the triggering subject's (State.PullRequest), and a run that
// names no pull request selects nothing, where the branch's row would; a retained merger ask is
// asked again on the merger claim's own run row (State.EntryReask), distinct from the entry's row,
// only while that row is open at its ask's head, its ask not withdrawn and its task in its plan, and
// no hold reaches the same claim. Planted faults: the triggering subject's row, a fallback despite a
// named absence, a re-ask of the entry row, a re-ask despite a stale ask.
func TestMergeForwardEntryUsesTheRunPullAndNewWorker(t *testing.T) {
	t.Parallel()
	sibling := PullRequest{State: PullRequestOpen, Head: "hs", Repo: "acme/widgets", Number: 45, Task: "b", ConflictingHead: "hs"}
	retained := MergeForward{Head: "h2", Base: "main", Role: Merger, Phase: Merging}
	claimRow := PullRequestKey{Repo: "acme/widgets", Number: 43}
	claimPull := func(change func(*PullRequest)) PullRequest {
		pr := PullRequest{State: PullRequestOpen, Head: "h3", Repo: claimRow.Repo, Number: claimRow.Number, Task: "a",
			MergeForward: MergeForward{Head: "h3", Base: "topic", Role: Merger, Phase: Merging}}
		if change != nil {
			change(&pr)
		}
		return pr
	}
	reasking := func(reask EntryReask) State {
		return with(atMerge(entryPull("h2", "h2", retained)), func(s *State) { s.EntryReask = reask })
	}
	known := func(change func(*PullRequest)) EntryReask {
		return EntryReask{Known: true, Task: "a", Effective: Merging, Row: claimPull(change), RunningRole: Merger}
	}

	t.Run("the entry's row, not the triggering subject's", func(t *testing.T) {
		t.Parallel()
		start := with(atMerge(entryPull("h2", "h2", MergeForward{})), func(s *State) { s.PullRequest = sibling })
		_, effects := Step(start, entryOf(4))
		requireForward(t, effects, []MergeForwardOp{{Kind: ForwardAsk, Row: entryRow, Head: "h2", Role: Merger, Phase: Merging, Why: "merge-next"}})
	})
	t.Run("control: a run that names no pull request selects nothing, though the branch's row holds an ask", func(t *testing.T) {
		t.Parallel()
		branch := entryPull("h2", "", MergeForward{Head: "h2", Base: "main", Role: Implementer, Phase: Implementing, Own: true})
		start := entryState(signOffLine(), 1, TaskRunning, PullRequest{}, Implementing, Implementing,
			EntryWorkers{RunningRole: Implementer, LatestRunRole: Implementer, ImplementationRole: Implementer})
		start.PullRequest = branch
		_, effects := Step(start, entryOf(1))
		requireForward(t, effects, []MergeForwardOp{})
	})
	t.Run("a retained merger ask is asked again on the claim run's row", func(t *testing.T) {
		t.Parallel()
		_, effects := Step(reasking(known(nil)), entryOf(4))
		requireForward(t, effects, []MergeForwardOp{{Kind: ForwardReask, Row: claimRow, Role: Merger}})
	})
	for _, c := range []struct {
		name  string
		reask EntryReask
	}{
		{"the claim row's ask was withdrawn", known(func(pr *PullRequest) { pr.MergeForward.Withdrawn = true })},
		{"the claim row closed", known(func(pr *PullRequest) { pr.State = PullRequestClosed })},
		{"the claim row has a new head", known(func(pr *PullRequest) { pr.Head = "h4" })},
		{"the claim run's task left its plan", func() EntryReask { r := known(nil); r.Left = true; return r }()},
		{"no claim run applies", EntryReask{}},
	} {
		t.Run("control: "+c.name+": no re-ask", func(t *testing.T) {
			t.Parallel()
			_, effects := Step(reasking(c.reask), entryOf(4))
			requireForward(t, effects, []MergeForwardOp{})
		})
	}
}

// When a sibling occupies the shared merger and B enters its merge, waiting for the merger's agent,
// B's entry reads B's own pull request and B's own claim run alone: a confirmed conflict on B's row
// asks the merger once on that row, a retained same-task ask is asked again on B's row, and no
// operation names A's row or holds A's merger. Planted faults: the occupying sibling's row or ask,
// a hold of the occupant.
func TestBusyMergeEntryDoesNotUseTheOccupyingSiblingsAsk(t *testing.T) {
	t.Parallel()
	rowA, rowB := PullRequestKey{Repo: "acme/widgets", Number: 12}, PullRequestKey{Repo: "acme/widgets", Number: 13}
	pullA := PullRequest{State: PullRequestOpen, Head: "ha", Repo: rowA.Repo, Number: rowA.Number, Task: "a",
		MergeForward: MergeForward{Head: "ha", Base: "main", Role: Merger, Phase: Merging}}
	pullB := func(asked MergeForward) PullRequest {
		return PullRequest{State: PullRequestOpen, Head: "hb", Repo: rowB.Repo, Number: rowB.Number, Task: "b", ConflictingHead: "hb", MergeForward: asked}
	}
	busy := func(pr PullRequest, reask EntryReask) State {
		line := besideMergeLine()
		return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 300, LastEffect: 20,
			PullRequest: pullA,
			Tasks: []Task{
				{ID: "a", Line: line, At: 4, State: TaskRunning, PullState: PullRequestOpen, PullHead: "ha", PullRepo: rowA.Repo, PullNumber: rowA.Number, RetroOpened: true},
				{ID: "b", Line: line, At: 4, State: TaskRunning, Wait: WaitAgent, PullState: PullRequestOpen, PullHead: "hb", PullRepo: rowB.Repo,
					PullNumber: rowB.Number, RetroOpened: true},
			},
			Runs:             []Run{{Task: "a", Place: 4, Role: Merger, Claim: cMerger, Entry: 1, Given: true}},
			EntryPullRequest: pr, EntryCurrentPhase: Merging, EntryEffectivePhase: Merging,
			EntryWorkers: EntryWorkers{RunningRole: Merger, LatestRunRole: Merger, ImplementationRole: Implementer},
			EntryReask:   reask,
		}
	}
	entryB := NewEntryApplied(400, EntryApplied{Generation: 3, Task: "b", Place: 4, Kind: EntryMove})
	namesA := func(t *testing.T, effects []Effect) {
		t.Helper()
		ops, _ := forwardOps(effects)
		for _, op := range ops {
			if op.Row == rowA || op.Kind == ForwardHold {
				t.Errorf("b's entry selected %+v; want nothing of a's row and no hold of a's merger", op)
			}
		}
	}
	t.Run("a fresh ask on b's own row", func(t *testing.T) {
		t.Parallel()
		_, effects := Step(busy(pullB(MergeForward{}), EntryReask{}), entryB)
		requireForward(t, effects, []MergeForwardOp{{Kind: ForwardAsk, Row: rowB, Head: "hb", Role: Merger, Phase: Merging, Why: "merge-next"}})
		namesA(t, effects)
	})
	t.Run("a retained same-task ask is asked again on b's row", func(t *testing.T) {
		t.Parallel()
		asked := MergeForward{Head: "hb", Base: "main", Role: Merger, Phase: Merging}
		reask := EntryReask{Known: true, Task: "b", Effective: Merging, Row: pullB(asked), RunningRole: Merger}
		_, effects := Step(busy(pullB(asked), reask), entryB)
		requireForward(t, effects, []MergeForwardOp{{Kind: ForwardReask, Row: rowB, Role: Merger}})
		namesA(t, effects)
	})
}

// The core decides an entry's work afresh for each observation it is given, and keeps no fence of
// its own: the runner's key, spent per occurrence, fences a replay (Core.Spent). The occurrence at
// the place the task stands at selects its work, the same at each step; one of a place the task no
// longer stands at, or of another generation, selects nothing, and the release from the hold before
// a serial retro selects nothing where the same move selects work. Planted faults: no work for the
// occurrence, a stale occurrence acted on.
func TestEntryObservationSpendsOnlyItsOccurrence(t *testing.T) {
	t.Parallel()
	merging := atMerge(entryPull("h2", "h2", MergeForward{}))
	t.Run("the occurrence at the task's place selects its work, the same at each step", func(t *testing.T) {
		t.Parallel()
		_, first := Step(merging, entryOf(4))
		_, again := Step(merging, entryOf(4))
		ops, _ := forwardOps(first)
		opsAgain, _ := forwardOps(again)
		if len(ops) == 0 || !reflect.DeepEqual(ops, opsAgain) {
			t.Errorf("the occurrence selected %+v, then %+v; want the same work, not none, each time", ops, opsAgain)
		}
	})
	for _, c := range []struct {
		name  string
		entry EntryApplied
	}{
		{"a place the task no longer stands at", EntryApplied{Generation: 3, Task: "a", Place: 3, Kind: EntryMove}},
		{"another generation", EntryApplied{Generation: 2, Task: "a", Place: 4, Kind: EntryMove}},
		{"a task the plan does not hold", EntryApplied{Generation: 3, Task: "z", Place: 4, Kind: EntryMove}},
	} {
		t.Run("control: an occurrence of "+c.name+" selects nothing", func(t *testing.T) {
			t.Parallel()
			next, effects := Step(merging, NewEntryApplied(400, c.entry))
			if ops, _ := forwardOps(effects); len(ops) != 0 || next.LastEffect != merging.LastEffect {
				t.Errorf("the occurrence selected %+v and minted to %d; want nothing", ops, next.LastEffect)
			}
		})
	}
	serial := entryState(signOffLine(), 4, TaskRunning, entryPull("h2", "h2", MergeForward{Head: "h2", Base: "main", Role: "builder",
		Phase: Implementing, Own: true}), Retro, Retro, EntryWorkers{RunningRole: Implementer, LatestRunRole: Implementer, ImplementationRole: Implementer})
	t.Run("control: the release from the hold before a serial retro selects nothing", func(t *testing.T) {
		t.Parallel()
		_, effects := Step(serial, NewEntryApplied(400, EntryApplied{Generation: 3, Task: "a", Place: 4, Kind: EntryHeldRelease}))
		requireForward(t, effects, []MergeForwardOp{})
	})
	t.Run("the move into the same serial retro withdraws the stale role's ask", func(t *testing.T) {
		t.Parallel()
		_, effects := Step(serial, entryOf(4))
		ops, _ := forwardOps(effects)
		if !slices.ContainsFunc(ops, func(op MergeForwardOp) bool {
			return op.Kind == ForwardWithdraw && op.Role == "builder" && op.Row == entryRow
		}) {
			t.Errorf("the move into the serial retro selected %+v; want the stale builder's ask withdrawn", ops)
		}
	})
}
