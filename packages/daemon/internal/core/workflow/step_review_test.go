package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	reviewerTopic   = "notifications.role." + cReviewer
	headChecksLine  = "GitHub reported on head h2: unit success"
	mergeWaitsWords = ". The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open"
	behindWords     = "the reviewer approved head h2 on pull request o/r#7, and GitHub reports that head behind rather than one it would merge. " + headChecksLine + mergeWaitsWords
)

const alreadyApprovedWords = "This review run already recorded approve at commit h2. A new verdict requires a new review run. Nothing was recorded."

func TestStepReviewRounds(t *testing.T) {
	t.Parallel()
	for _, c := range reviewSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runSequence(t, c)
		})
	}
}

func TestReviewCompletionDecidesOwnRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verdict, decision, result string
		place                           int64
	}{
		{"approve", VerdictPass, DecisionApproved, ResultPassed, 5},
		{"changes", VerdictFail, DecisionChangesRequested, ResultFailed, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report := reviewerReport()
			report.Verdict = tc.verdict
			next, effects := Step(reviewing(ReviewDecision{}, pull(nil)), NewReport(200, report))
			row := rowAt(next.Rows, "a", 4, Reviewer)
			if row.Decision.State != tc.decision || row.Decision.Head != report.Commit || row.Decision.Body != report.Body || row.Completed != 200 {
				t.Errorf("reviewer decision = %+v, completed at %d; want %s at %s with the completion report", row.Decision, row.Completed, tc.decision, report.Commit)
			}
			wantApproval := Approval{}
			if tc.verdict == VerdictPass {
				wantApproval = Approval{Yes: true, Head: "h2"}
			}
			if next.Tasks[0].At != tc.place || next.PullRequest.Approval != wantApproval {
				t.Errorf("next place = %d, approval = %+v; want place %d and approval %+v", next.Tasks[0].At, next.PullRequest.Approval, tc.place, wantApproval)
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectEndStep && e.Step.Role == Reviewer && e.Step.Result == tc.result && e.Step.Commit == report.Commit
			}) {
				t.Errorf("no %s reviewer result at %s in %v", tc.result, report.Commit, effects)
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Place == tc.place && e.Owe.Report.Body == report.Body && e.Owe.Report.Verdict == report.Verdict
			}) {
				t.Errorf("step at place %d did not receive the review report in %v", tc.place, effects)
			}
		})
	}
}

func TestASecondVerdictCannotReplaceTheApprovalOfItsEntry(t *testing.T) {
	t.Parallel()
	start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
		pr.MergeState, pr.Mergeability, pr.HeadChecks = MergeStateBlocked, MergeabilityMergeable, HeadChecksRunning
		pr.ReviewRequestsRead, pr.StateReadAt, pr.EvidenceReadAt = true, 100, 100
	}))
	accepted, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
	row := rowAt(accepted.Rows, "a", 4, Reviewer)
	if code := refusalOf(effects); code != "" || accepted.Tasks[0].At != 4 ||
		row.Decision.State != DecisionApproved || row.Decision.Entry != 1 || row.Decision.Head != "h2" ||
		accepted.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) {
		t.Fatalf("first approval did not decide entry 1 and wait for checks: task at %d, decision %+v, approval %+v, effects %v",
			accepted.Tasks[0].At, row.Decision, accepted.PullRequest.Approval, effectKinds(effects))
	}

	changes := keyed(reviewerCompletion(VerdictFail), "another-verdict")
	want := refuse(accepted.LastEffect+1, 409, "REVIEW_ALREADY_DECIDED", alreadyApprovedWords)
	wantState := refused(accepted, want.ID)
	next, effects := Step(accepted, NewReport(300, changes))
	if !slices.Equal(effectKinds(effects), []EffectKind{EffectRefuse}) || effects[0].Refuse != want.Refuse {
		t.Fatalf("second verdict: refusal %q, effects %v, task at %d; want 409 REVIEW_ALREADY_DECIDED only",
			refusalOf(effects), effectKinds(effects), next.Tasks[0].At)
	}
	if !reflect.DeepEqual(next, wantState) {
		t.Fatal("the refused verdict changed the state or spent its key")
	}

	newRun := with(accepted, func(s *State) {
		s.Runs = putRun(s.Runs, run(4, Reviewer, cReviewer, 2))
	})
	changes.Entry = 2
	next, effects = Step(newRun, NewReport(400, changes))
	row = rowAt(next.Rows, "a", 4, Reviewer)
	if code := refusalOf(effects); code != "" || row.Decision.State != DecisionChangesRequested ||
		row.Decision.Entry != 2 || next.Tasks[0].At != 2 || !endsFailed(effects) || next.PullRequest.Approval.Yes {
		t.Fatalf("new entry did not decide and return to implementation: refusal %q, decision %+v, task at %d, approval %+v, effects %v",
			code, row.Decision, next.Tasks[0].At, next.PullRequest.Approval, effectKinds(effects))
	}
}

func TestApprovalCannotReplaceARejectionWhileTheTaskWaitsForItsInput(t *testing.T) {
	t.Parallel()
	start := rRejecting("c2")
	accepted, effects := Step(start, rChangesOnC())
	row := rowAt(accepted.Rows, "c", 1, Reviewer)
	if refusalOf(effects) != "" || row.Decision.State != DecisionChangesRequested ||
		row.Decision.Entry != 1 || row.Decision.Head != "c2" || accepted.Tasks[1].Wait != WaitAttestation {
		t.Fatalf("changes did not decide entry 1 and wait for its input: decision %+v, wait %q, refusal %q",
			row.Decision, accepted.Tasks[1].Wait, refusalOf(effects))
	}

	approve := keyed(reviewerCompletion(VerdictPass), "approve-after-changes")
	approve.Task, approve.Commit = "c", "c2"
	want := refuse(accepted.LastEffect+1, 409, "REVIEW_ALREADY_DECIDED",
		"This review run already recorded changes at commit c2. A new verdict requires a new review run. Nothing was recorded.")
	wantState := refused(accepted, want.ID)
	next, effects := Step(accepted, NewReport(300, approve))
	if !slices.Equal(effectKinds(effects), []EffectKind{EffectRefuse}) || effects[0].Refuse != want.Refuse {
		t.Fatalf("approve after changes: refusal %q, effects %v; want 409 REVIEW_ALREADY_DECIDED only",
			refusalOf(effects), effectKinds(effects))
	}
	if !reflect.DeepEqual(next, wantState) {
		t.Fatal("the refused approval changed the state or spent its key")
	}
}

func TestLateReviewCannotAttachTheReportToAnUnbackedRejection(t *testing.T) {
	t.Parallel()
	start := lateReportState(false, true)
	start.Rows[0].Decision.Entry = 1
	start.PullRequest.Head, start.Tasks[1].PullHead = "c2", "c2"
	report := reviewerCompletion(VerdictFail)
	report.Claim, report.Task, report.Commit, report.Record = "v", "c", "c1", "rec-rev"
	next, effects := Step(start, NewReport(200, report))
	if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "REVIEW_HEAD_MOVED" {
		t.Fatalf("old-head review returned %q with effects %v; want only REVIEW_HEAD_MOVED",
			refusalOf(effects), effectKinds(effects))
	}
	if !reflect.DeepEqual(next, refused(start, effects[0].ID)) {
		t.Error("the refused completion changed state or spent its key")
	}
}

func TestALegacyVoteDoesNotDecideTheCurrentReviewEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		review int64
		person bool
	}{
		{name: "review app vote", review: 11},
		{name: "person vote", person: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy := ReviewDecision{State: DecisionApproved, Head: "h2", Entry: 1, Review: tc.review, Person: tc.person}
			start := reviewing(legacy, pull(nil))
			next, effects := Step(start, NewReport(200, reviewerCompletion(VerdictFail)))
			decision := rowAt(next.Rows, "a", 4, Reviewer).Decision
			if refusalOf(effects) != "" || decision.State != DecisionChangesRequested || decision.Head != "h2" ||
				decision.Entry != 1 || decision.Review != 0 || decision.Person || next.Tasks[0].At != 2 || !endsFailed(effects) {
				t.Fatalf("first completion did not decide entry 1 and return to implementation: refusal %q, decision %+v, task at %d, effects %v",
					refusalOf(effects), decision, next.Tasks[0].At, effectKinds(effects))
			}
		})
	}
}

func TestGitHubReviewsDoNotDecideOrResetTheRound(t *testing.T) {
	t.Parallel()
	start := reviewing(ReviewDecision{}, pull(nil))
	completion := reviewerReport()
	completion.Verdict = VerdictPass
	passed, _ := Step(start, NewReport(200, completion))
	if !passed.PullRequest.Approval.Yes || passed.Tasks[0].At == start.Tasks[0].At {
		t.Fatal("control: the completion did not approve and leave the review step")
	}
	for _, tc := range []struct {
		name  string
		start State
	}{
		{"before completion", start},
		{"after completion", passed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, state := range []string{DecisionApproved, DecisionChangesRequested, "commented", ReviewDismissed} {
				for _, byApp := range []bool{false, true} {
					rv := abPerson(21, state, "h2")
					if byApp {
						rv = abAppApproves(21, "h2", 1)
						rv.State = state
					}
					next, effects := Step(tc.start, abReview(tc.start, rv))
					if !reflect.DeepEqual(next, tc.start) || len(effects) != 0 {
						t.Errorf("%s from app=%t changed the review at place %d: row = %+v, approval = %+v, effects = %v",
							state, byApp, next.Tasks[0].At, next.Rows[3], next.PullRequest.Approval, effects)
					}
				}
			}
		})
	}
}

func TestReviewCompletionCarriesOnlyAcrossMergeOfMain(t *testing.T) {
	t.Parallel()
	report := reviewerReport()
	report.Verdict = VerdictPass
	start := reviewing(ReviewDecision{}, pull(nil))
	passed, _ := Step(start, NewReport(200, report))
	if passed.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) {
		t.Fatal("control: the completion did not approve the reviewed head")
	}
	for _, tc := range []struct {
		name    string
		newWork bool
	}{
		{"ordinary push", true},
		{"merge of main", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, _ := Step(passed, abChange(abGitHub("h3"), "synchronize", tc.newWork))
			wantApproval := passed.PullRequest.Approval
			if tc.newWork {
				wantApproval = Approval{}
			}
			if next.PullRequest.Head != "h3" || next.PullRequest.Approval != wantApproval {
				t.Errorf("head after %s = %q, approval = %+v; want h3 and approval %+v",
					tc.name, next.PullRequest.Head, next.PullRequest.Approval, wantApproval)
			}
		})
	}
}

func TestReviewCompletionRefusesTheWrongRunOrClaimOrNoCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*Report)
	}{
		{"wrong run", func(r *Report) { r.Entry++ }},
		{"wrong worker", func(r *Report) { r.Claim = cImplementer }},
		{"missing commit", func(r *Report) { r.Commit = "" }},
		{"missing verdict", func(r *Report) { r.Verdict = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := reviewing(ReviewDecision{}, pull(nil))
			report := reviewerReport()
			report.Verdict = VerdictPass
			tc.change(&report)
			next, effects := Step(start, NewReport(200, report))
			if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse }) ||
				!reflect.DeepEqual(next.Tasks, start.Tasks) || !reflect.DeepEqual(next.Rows, start.Rows) || next.PullRequest.Approval != start.PullRequest.Approval {
				t.Errorf("%s changed the task or did not refuse: tasks=%v, row=%+v, approval=%v, effects=%v",
					tc.name, next.Tasks, next.Rows[3], next.PullRequest.Approval, effects)
			}
		})
	}
}

func TestConfiguredReviewCompletionRecordsItsDecision(t *testing.T) {
	t.Parallel()
	start := reviewStepTask(2)
	report := auditorOn("d", VerdictPass)
	next, effects := Step(start, NewReport(200, report))
	row := rowAt(next.Rows, "d", 2, report.Role)
	if row.Decision.State != DecisionApproved || row.Decision.Head != report.Commit || next.Tasks[0].At != 3 {
		t.Errorf("configured review decision = %+v, step = %d, effects = %v; want approval at %s followed by step 3",
			row.Decision, next.Tasks[0].At, effects, report.Commit)
	}
}

// A public review report replaces an equal-entry read with the current run's read before it
// settles the round. Test the approval directly to cover a saved read that reaches it after
// a replacement run starts at the same entry.
func TestAnApprovalOfASavedReadKeepsItsStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, readHead, approvedHead, wantStep string
	}{
		{"saved read", "reviewed", "reviewed", "first-run"},
		{"saved read at the input head", "input", "input", "first-run"},
		{"stale read", "other", "input", "replacement-run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := Task{ID: "a", State: TaskPassed, PassedHead: "input", Line: []LineStep{{Implements: true}}}
			review := Task{ID: "c", Needs: []string{"a"}, At: 1, JoinAttempt: 1, State: TaskRunning,
				Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Attests: true}}}
			st := stepping{s: State{
				Attests: true,
				Tasks:   []Task{input, review},
				Runs:    []Run{{Task: "c", Place: 1, Role: Reviewer, Entry: 1, StepID: "replacement-run", Given: true}},
				Evidence: []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, StepID: "first-run",
					Attempt: 1, SourceHead: "input", ReadHead: tc.readHead, Verdict: VerdictRead}},
			}}
			row := Row{Decision: ReviewDecision{State: DecisionApproved, Head: tc.approvedHead}}
			if !st.approveAttestation(review, row) {
				t.Fatal("the approval did not pass the input")
			}
			got := st.s.Evidence
			if len(got) != 1 || got[0].Verdict != VerdictPass || got[0].StepID != tc.wantStep {
				t.Fatalf("approval evidence = %+v, want one pass from %q", got, tc.wantStep)
			}
		})
	}
}

// runSequence applies c's events in order and compares the whole state and effect list after each,
// and that Step left the state it was given as it was.
func runSequence(t *testing.T, c sequence) {
	t.Helper()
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
}

// pull is the task's own pull request o/r#7, open at h2 and clean, as change leaves it.
func pull(change func(*PullRequest)) PullRequest {
	pr := PullRequest{Task: "a", State: PullRequestOpen, Head: "h2", Repo: "o/r", Number: 7, MergeState: MergeStateClean}
	if change != nil {
		change(&pr)
	}
	return pr
}

// reviewing is task a at its reviewing step, the reviewer's row holding d and the task's own pull
// request pr.
func reviewing(d ReviewDecision, pr PullRequest) State {
	return with(atReviewing("", ""), func(s *State) {
		s.Rows[3].Decision = d
		s.PullRequest = pr
	})
}

func approved(head string) ReviewDecision {
	return ReviewDecision{State: DecisionApproved, Head: head}
}

// completed is s once the reviewer's report under key at time at is taken and moves nothing.
func completed(s State, key string, at core.Time) State {
	return with(s, func(s *State) {
		s.Applied = putApplied(s.Applied, Applied{Key: key, Report: reviewBody})
		d := s.Rows[3].Decision
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.Rows[3].Decision.ToldHead, s.Rows[3].Decision.ToldState, s.Rows[3].Decision.Told, s.Rows[3].Decision.Stuck = d.ToldHead, d.ToldState, d.Told, d.Stuck
		s.Rows[3].Completed, s.MovedAt = at, at
		if s.PullRequest.State != "" && s.PullRequest.Head == "h2" {
			s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
		}
	})
}

// movedToRetro is s once the reviewer's report under key at 200 is taken and the task moves on to
// its retro.
func movedToRetro(s State, key string) State {
	return with(completed(s, key, 200), func(s *State) {
		s.Tasks[0].At = 5
		s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
		s.Owed = []Owed{{Effect: 2, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
		s.LastEffect = 5
	})
}

// retroOwed is the retro's task owed to the implementer after the reviewer's approval, then the owner
// told the review finished and the reviewer's run ended at the approved head.
func retroOwed() []Effect {
	return []Effect{bindApproval(1, "a", "h2", 1, 7),
		{ID: 2, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 5, Phase: Retro,
			Entry: 2, Report: reviewCompletionHandoff(VerdictPass)}}, openStep(3, "LEG-7/a/5/implementer/2", 2),
		finished(4, "a", 4, Reviewer, Reviewing, "reviewed", VerdictPass), reviewerEnd(5, ResultPassed, 0)}
}

func bindApproval(id core.EffectID, task, head string, entry, number int64) Effect {
	return Effect{ID: id, Kind: EffectBindApproval, Bind: ApprovalBinding{Task: task, Head: head, Entry: entry, PullRequest: number}}
}

func stuckNotice(id core.EffectID, why, topic string) Effect {
	return Effect{ID: id, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck, Task: "a", Place: 4,
		Summary: byCompletion, Why: why, Topic: topic}}
}

// mergeStuck is the reviewer's message and the owner's notice of an approval GitHub will not merge
// from, with ids id and id+1.
func mergeStuck(id core.EffectID, why string) []Effect {
	return []Effect{
		{ID: id, Kind: EffectRoleMessage, Message: Message{To: cReviewer, Role: Reviewer, Body: "The round you approved is stuck: " + why + "."}},
		stuckNotice(id+1, why, ""),
	}
}

func roundAsked(id core.EffectID, task string) Effect {
	return Effect{ID: id, Kind: EffectOpen, Open: core.Open{Kind: "round", Subject: issueKey + "/" + task + "/reviewer/round",
		Episode: int64(id), Owner: owner, WorkLimit: core.StartBound}}
}

func roundAnswered(id core.EffectID, task string, episode int64) Effect {
	return Effect{ID: id, Kind: EffectClose, Close: core.Close{Kind: "round", Subject: issueKey + "/" + task + "/reviewer/round",
		Episode: episode, Outcome: core.Answered}}
}

// rounded is s with task's open round obligation at episode, the id of the round effect that opened
// it (Task.Round; INFRA-6532 spec R7, revised 2026-12-19). The tasks are copied, so the fixture s
// came from is left as it was.
func rounded(s State, task string, episode int64) State {
	s.Tasks = slices.Clone(s.Tasks)
	ti := slices.IndexFunc(s.Tasks, func(t Task) bool { return t.ID == task })
	s.Tasks[ti].Round = episode
	return s
}

func lastEffect(s State, id core.EffectID) State {
	return with(s, func(s *State) { s.LastEffect = id })
}

func told(s State, head, state string, finding StuckTold) State {
	return with(s, func(s *State) {
		s.Rows[3].Decision.ToldHead, s.Rows[3].Decision.ToldState = head, state
		s.Rows[3].Decision.Told = []StuckTold{finding}
	})
}

func again(key string, at core.Time) Event {
	return NewReport(at, keyed(reviewerCompletion(VerdictPass), key))
}

// reviewStepTask is task d of LEG-7: its implementation, then a review step of the plan's auditor,
// then a check of the type testing, standing at place.
func reviewStepTask(place int64) State {
	return with(atTesting(), func(s *State) {
		s.PullRequest.Task = "d"
		s.PullRequest.MergeState = MergeStateClean
		s.Tasks = []Task{{ID: "d", At: place, State: TaskRunning, Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation},
			{Phase: StepPhase, Role: "auditor", Claim: cAuditor, Type: TypeReview},
			{Phase: StepPhase, Role: "checker", Claim: "LEG-7/checker", Type: TypeTesting},
		}}}
		s.Runs = []Run{{Task: "d", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Entry: 1, Given: true, ReviewType: true}}
		s.Rows = nil
	})
}

func auditorOn(task, verdict string) Report {
	r := auditorReport(verdict)
	r.Task = task
	return r
}

func TestReviewStuckNoticeIsToldAgainAfterReviewerRestart(t *testing.T) {
	t.Parallel()
	legacyMark := ReviewDecision{Stuck: []string{"undecided@l1"}}
	start := with(reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
		pr.MergeState, pr.Checks = "behind", headChecksLine
	})), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9, Decision: legacyMark}}
	})
	ownerNotices := func(effects []Effect) []Notice {
		var found []Notice
		for _, effect := range effects {
			if effect.Kind == EffectNotice && effect.Notice.Kind == NoticeReviewStuck && effect.Notice.To == owner {
				found = append(found, effect.Notice)
			}
		}
		return found
	}
	want := []Notice{stuckNotice(1, behindWords, "").Notice}
	reported, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
	if got := ownerNotices(effects); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(reported.Linked[0].Decision, legacyMark) {
		t.Fatalf("the first completion should tell the owner once about the task's own pull request and leave the old link mark alone; got notices %+v, link %+v",
			got, reported.Linked[0].Decision)
	}
	if _, effects := Step(reported, again("same-run", 300)); len(ownerNotices(effects)) != 0 {
		t.Fatal("another report from the same run told the owner again")
	}

	for _, unrelated := range []bool{false, true} {
		name := "mark only"
		if unrelated {
			name = "control: another link also held a decision"
		}
		t.Run(name, func(t *testing.T) {
			// Work returned to testing retains the linked review state until the next entry.
			retesting := atTesting()
			retesting.PullRequest = start.PullRequest
			retesting.Linked = slices.Clone(reported.Linked)
			retesting.Runs = putRun(retesting.Runs, run(4, Reviewer, cReviewer, 1))
			retesting.Rows = append(retesting.Rows, reported.Rows[3])
			if unrelated {
				retesting.Linked = append(retesting.Linked, PullRequest{State: PullRequestOpen, Head: "l2", Repo: "o/r", Number: 10,
					Draft: true, Decision: approved("l2")})
			}
			restarted, _ := Step(retesting, NewReport(400, testerPass()))
			if next, _ := entryRun(restarted.Runs, "a", 4, Reviewer); restarted.Tasks[0].At != 4 || next.Entry != 2 {
				t.Fatalf("the tester must start reviewer entry 2, got task %+v and run %+v", restarted.Tasks[0], next)
			}
			for _, pr := range restarted.Linked {
				if !reflect.DeepEqual(pr.Decision, ReviewDecision{}) {
					t.Errorf("reviewer entry 2 kept the old decision for pull request #%d: %+v", pr.Number, pr.Decision)
				}
			}
			report := keyed(reviewerCompletion(VerdictPass), "new-run")
			report.Entry = 2
			if _, effects := Step(restarted, NewReport(500, report)); !reflect.DeepEqual(ownerNotices(effects), want) {
				t.Errorf("the new reviewer's completion should tell the owner once about the task's own pull request: %v", ownerNotices(effects))
			}
		})
	}
}

func reviewSequences() []sequence {
	report := reviewerCompletion(VerdictPass)
	atOldHead := keyed(report, "reviewer-at-h1")
	atOldHead.Commit = "h1"
	staleHead := refuse(1, 409, "REVIEW_HEAD_MOVED", "the review reported h1, but that is no longer the pull request's standing head; nothing was recorded")
	linkedRejects := with(reviewing(approved("h2"), pull(nil)), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "l1", Body: "fix the linked one"}}}
	})
	notMerging := with(linkedRejects, func(s *State) { s.Tasks[0].Line = line()[:5] })
	linkedUndecided := with(reviewing(approved("h2"), pull(nil)), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9}}
	})
	linkedHeld := func(start State) State {
		return with(completed(start, "reviewer", 200), func(s *State) {
			s.Linked[0].Decision.Stuck = []string{"undecided@l1"}
			s.Tasks[0].Round, s.LastEffect = 2, 2
		})
	}
	linkedHold := []Effect{
		{ID: 1, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck, Task: "a", Place: 4,
			Summary: byCompletion, Why: "the completed review did not decide head l1 of linked pull request o/r#9: start a new review run to read that head",
			Topic: roleTopicPrefix + cReviewer}},
		{ID: 2, Kind: EffectOpen, Open: core.Open{Kind: ObligationRound, Subject: RoundSubject(issueKey, "a"),
			Episode: 2, Owner: owner, WorkLimit: core.StartBound}},
	}
	behind := reviewing(approved("h2"), pull(func(pr *PullRequest) { pr.MergeState, pr.Checks = "behind", headChecksLine }))
	blocked := func(change func(*PullRequest)) State {
		return reviewing(approved("h2"), pull(func(pr *PullRequest) {
			pr.MergeState, pr.Mergeability, pr.HeadChecks, pr.Checks = MergeStateBlocked, MergeabilityMergeable, "concluded", headChecksLine
			pr.ReviewRequestsRead, pr.StateReadAt, pr.EvidenceReadAt = true, 100, 100
			change(pr)
		}))
	}
	running := blocked(func(pr *PullRequest) { pr.HeadChecks = HeadChecksRunning })
	nulls := blocked(func(pr *PullRequest) {
		pr.Mergeability, pr.NullMergeableReads, pr.NullMergeableSince, pr.StateReadAt, pr.EvidenceReadAt = MergeabilityUnknown, 1, 1000, 1000, 1000
	})
	const nullAt = 1000 + nullMergeableTellAfter
	nullWords := "the reviewer approved head h2 on pull request o/r#7, and GitHub reports that head blocked rather than one it would merge. GitHub has answered `mergeable` null for it on 1 read(s) in a row since 1970-01-01T00:00:01Z, and has not computed whether it merges cleanly into its base; the daemon reads it again. " +
		headChecksLine + mergeWaitsWords
	waitingOnNull := completed(nulls, "reviewer", 2000)
	nullNotice := mergeStuck(2, nullWords)
	nullNotice[1].Notice.Summary = byMergeState
	requested := blocked(func(pr *PullRequest) { pr.ReviewRequests = 2 })
	requestedWords := "the reviewer approved head h2 on pull request o/r#7, and GitHub reports that head blocked rather than one it would merge. GitHub holds 2 review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet. " +
		headChecksLine + mergeWaitsWords
	olderEvidence := blocked(func(pr *PullRequest) { pr.ReviewRequests, pr.EvidenceReadAt = 2, 50 })
	onItsWay := reviewing(approved("h2"), pull(func(pr *PullRequest) { pr.Pushes = []Push{{Before: "h2", SHA: "h3"}} }))
	person := reviewing(ReviewDecision{State: DecisionApproved, Head: "h2", Person: true}, pull(nil))
	merged := reviewing(approved("h2"), pull(func(pr *PullRequest) { pr.State, pr.MergeState = PullRequestMerged, "" }))
	deferred := reviewing(ReviewDecision{Deferred: DeferredStuck{Repo: "o/r", Number: 7, Head: "h2", Record: "rec-review", Version: 1}}, pull(nil))
	deferredElsewhere := reviewing(ReviewDecision{Deferred: DeferredStuck{Repo: "o/r", Number: 7, Head: "h1", Record: "rec-review", Version: 1}}, pull(nil))
	conflicting := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
		pr.ConflictingHead, pr.MergeState, pr.MergeForward = "h2", "", MergeForward{Head: "h2", Base: "main"}
	}))
	alreadyStuck := with(reviewing(ReviewDecision{}, pull(nil)), func(s *State) {
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
		s.PullRequest.MergeState = MergeStateBlocked
	})
	noPull := reviewing(ReviewDecision{}, PullRequest{})
	firstRound := rounded(lastEffect(completed(noPull, "reviewer", 200), 1), "a", 1)
	reviewFail := with(reviewStepTask(2), func(s *State) {
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
	})
	testingWithLinks := with(atTesting(), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9, Decision: approved("l1")}}
	})
	legacy := func(roles []string) State {
		return with(reviewStepTask(2), func(s *State) {
			s.PlanRoles = roles
			s.Runs[1].Reviewed = "h1"
			s.Rows = []Row{{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, ReviewedHead: "h1"}}
		})
	}
	auditorRow := func(head string, reviews []ReviewRead) Row {
		return Row{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Commit: "h2", Verdict: VerdictPass, Summary: "audited",
			Completed: 200, ReviewedHead: head, Reviews: reviews, Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Entry: 1}}
	}
	legacyAtCheck := with(reviewStepTask(3), func(s *State) {
		s.PlanRoles = []string{"auditor"}
		s.Runs[1].Reviewed = "h1"
		s.Runs = append(s.Runs, Run{Task: "d", Place: 3, Role: "checker", Claim: "LEG-7/checker", Entry: 1, Given: true})
		s.Rows = []Row{{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Commit: "h1", Verdict: VerdictPass, Completed: 50, ReviewedHead: "h1"}}
	})
	checkerFail := Report{Key: "checker-fail", Claim: "LEG-7/checker", Role: "checker", Task: "d", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictFail, Summary: "checked", ReturnTo: 2}
	histories := []ReviewRead{{Claim: cReviewer, Head: "h1", Entry: 1}, {Claim: "LEG-7/reviewer-2", Head: "h0", Entry: 1}}
	reviewedBefore := with(atTesting(), func(s *State) {
		s.Rows = append(s.Rows, Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Commit: "h1", Record: "rec-review", Version: 1,
			Completed: 90, Decision: approved("h1"), ReviewedHead: "h0", Reviews: histories})
	})
	// attestingOwn is task a at reviewing on a line with no merge, so no merge gate holds its move, its
	// review attesting its own work passed at passed.
	attestingOwn := func(passed string) State {
		return with(reviewing(approved("h2"), pull(nil)), func(s *State) {
			s.Attests = true
			s.Tasks[0].Line = s.Tasks[0].Line[:5]
			s.Tasks[0].Line[3].Attests = true
			s.Tasks[0].PassedHead, s.Tasks[0].JoinAttempt = passed, 1
		})
	}
	// The reviewer's own head holds the implementation's earlier commit.
	joinedAtApproval := with(attestingOwn("h1"), func(s *State) {
		s.Tasks[0].JoinedHead, s.Tasks[0].JoinedInputs = "h2", []Input{{Key: "a", Head: "h1"}}
	})
	ownAttested := Attestation{Task: "a", Attester: "a", Position: 4, Entry: 1, Attempt: 1,
		SourceHead: "h2", ReadHead: "h2", Verdict: VerdictPass, Report: "rec-review"}
	// attestingOne is task x of LEG-7 at its one step, a review that attests the work of the
	// implementation task i, its round asking for changes at h3.
	attestingOne := with(atTesting(), func(s *State) {
		s.Attests = true
		s.PullRequest = pull(func(pr *PullRequest) { pr.Task = "x" })
		s.Tasks = []Task{
			{ID: "i", At: 1, State: TaskDone, PassedHead: "p1", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation}}},
			{ID: "x", At: 1, State: TaskRunning, Needs: []string{"i"}, JoinAttempt: 1, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true, Type: TypeReview}}},
		}
		s.Runs = []Run{{Task: "x", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}}
		s.Rows = []Row{{Task: "x", Place: 1, Role: Reviewer, Decision: ReviewDecision{State: DecisionChangesRequested, Head: "h3", Body: "fix it"}}}
	})
	reviewedX := Report{Key: "reviewer-x", Claim: cReviewer, Role: Reviewer, Task: "x", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictFail, Summary: "reviewed", Body: reviewBody, Record: "rec-review", Version: 1, Session: "s-reviewer",
		Read: AttestationRead{Task: "x", Position: 1, Entry: 1, Attempt: 1, Head: "h3", Inputs: []Input{{Key: "i", Head: "p1"}}}}

	return []sequence{
		{
			name:    "the reviewer's start names the head of its own claim's newest review on the task, keeping every claim's history",
			control: "the start keeps the head its row named, another claim's",
			start:   reviewedBefore,
			steps: []step{
				{NewReport(200, testerPass()), with(afterTesterPass(), func(s *State) {
					s.Rows = append(s.Rows, Row{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, ReviewedHead: "h1", Reviews: histories})
				}), reviewerOwed(1)},
			},
		},
		{
			name:    "a review completion attests the input its reviewed head holds",
			control: "the attestation does not keep the input commit or the commit that was reviewed",
			start:   joinedAtApproval,
			steps: []step{
				{NewReport(200, report), with(movedToRetro(joinedAtApproval, "reviewer"), func(s *State) {
					s.Evidence = []Attestation{{Task: "a", Attester: "a", Position: 4, Entry: 1, Attempt: 1, SourceHead: "h1", ReadHead: "h2",
						Verdict: VerdictPass, Report: "rec-review"}}
				}), retroOwed()},
			},
		},
		{
			name:    "an approved round whose step attests its own passed head records that attestation and moves on",
			control: "the approval records no attestation",
			start:   attestingOwn("h2"),
			steps: []step{
				{NewReport(200, report), with(movedToRetro(attestingOwn("h2"), "reviewer"), func(s *State) {
					s.Evidence = []Attestation{ownAttested}
					s.Tasks[0].JoinedHead = "h2"
				}), retroOwed()},
			},
		},
		{
			name:    "a review that attests its own task's work with no passed head kept is refused unspent",
			control: "the inputs a completion attests are taken while one has no passed head",
			start:   attestingOwn(""),
			steps: []step{
				{NewReport(200, report), refused(attestingOwn(""), 1), []Effect{refuse(1, 409, "ATTESTATION_INPUT_RUNNING",
					"An implementation input has not passed at a recorded head. Nothing was recorded.")}},
			},
		},
		{
			name:    "the reviewer cannot attest an old pull request head",
			control: "the approval's head fence is not read",
			start:   attestingOwn("h1"),
			steps: []step{
				{NewReport(200, atOldHead), refused(attestingOwn("h1"), 1), []Effect{staleHead}},
			},
		},
		{
			name:    "a rejection cannot return an input using proof of a different reviewed head",
			control: "a failed input with an unrelated ancestry proof returns",
			start:   attestingOne,
			steps: []step{
				{NewReport(200, reviewedX), refused(attestingOne, 1), []Effect{refuse(1, 409, "ATTESTATION_STALE_READ", staleReadWords)}},
			},
		},
		{
			name:    "a linked pull request's old request for changes does not decide the own round",
			control: "the round returns a task based on a linked GitHub review",
			start:   linkedRejects,
			steps: []step{
				{NewReport(200, report), linkedHeld(linkedRejects), linkedHold},
			},
		},
		{
			name:    "the round of a task that does not merge reads its own pull request alone",
			control: "every task works the issue's links",
			start:   notMerging,
			steps: []step{
				{NewReport(200, report), movedToRetro(notMerging, "reviewer"), retroOwed()},
			},
		},
		{
			name:    "an unread open linked pull request holds an approved own round",
			control: "the own approval advances the task without a read of the linked pull request",
			start:   linkedUndecided,
			steps: []step{
				{NewReport(200, report), linkedHeld(linkedUndecided), linkedHold},
			},
		},
		{
			name:    "an approval of a head GitHub will not merge tells the reviewer and the owner once for that head and finding",
			control: "the told mark is not read, so the same finding is told again",
			start:   behind,
			steps: []step{
				{NewReport(200, report), with(told(completed(behind, "reviewer", 200), "h2", "behind", StuckTold{State: "behind"}), func(s *State) { s.LastEffect = 2 }),
					mergeStuck(1, behindWords)},
				{NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: behind.PullRequest, Cause: CauseMergeState}),
					lastEffect(told(completed(behind, "reviewer", 200), "h2", "behind", StuckTold{State: "behind"}), 2),
					nil},
			},
		},
		{
			name:    "an approval of a blocked head whose checks run waits quietly",
			control: "a blocked head whose checks run is told",
			start:   running,
			steps: []step{
				{NewReport(200, report), completed(running, "reviewer", 200), nil},
			},
		},
		{
			name:    "a null mergeable read waits until it is half an hour old and a second key cannot replace the approval",
			control: "the second key overwrites the first completion or the merge-state read ignores the clock bound",
			start:   nulls,
			steps: []step{
				{NewReport(2000, report), waitingOnNull, nil},
				{again("reviewer-again", nullAt), refused(waitingOnNull, 1),
					[]Effect{refuse(1, 409, "REVIEW_ALREADY_DECIDED", alreadyApprovedWords)}},
				{NewPullRequest(nullAt, PullRequestEvent{Task: "a", PullRequest: nulls.PullRequest, Cause: CauseMergeState}),
					lastEffect(told(waitingOnNull, "h2", MergeStateBlocked, StuckTold{Hold: "mergeable-null"}), 3), nullNotice},
			},
		},
		{
			name:    "an approval of a blocked head that a review request holds is told",
			control: "an open review request holds nothing, so the round ends",
			start:   requested,
			steps: []step{
				{NewReport(200, report), with(told(completed(requested, "reviewer", 200), "h2", MergeStateBlocked, StuckTold{Hold: "review-requested"}), func(s *State) { s.LastEffect = 2 }),
					mergeStuck(1, requestedWords)},
			},
		},
		{
			name:    "the evidence of an older read than the merge state's reads as unread",
			control: "evidence an older read wrote stands beside the merge state",
			start:   olderEvidence,
			steps: []step{
				{NewReport(200, report), completed(olderEvidence, "reviewer", 200), nil},
			},
		},
		{
			name:    "a push on its way from the approved head holds the round open",
			control: "a push from the head takes back no approval",
			start:   onItsWay,
			steps: []step{
				{NewReport(200, report), refused(onItsWay, 1), []Effect{refuse(1, 409, "REVIEW_HEAD_MOVED",
					"the review reported h2, but that is no longer the pull request's standing head; nothing was recorded")}},
			},
		},
		{
			name:    "a person's old GitHub approval cannot validate a completion at the wrong head",
			control: "an approval bypasses the review completion's head fence",
			start:   person,
			steps: []step{
				{NewReport(200, atOldHead), refused(person, 1), []Effect{staleHead}},
			},
		},
		{
			name:    "an approval of the head of a merged pull request ends the round",
			control: "a merged pull request's approved round stays open",
			start:   merged,
			steps: []step{
				{NewReport(200, report), movedToRetro(merged, "reviewer"), retroOwed()},
			},
		},
		{
			name:    "a valid completion releases an old deferred notice after the head becomes mergeable",
			control: "an old deferral prevents the approving completion from passing",
			start:   deferred,
			steps: []step{
				{NewReport(200, report), movedToRetro(deferred, "reviewer"), retroOwed()},
			},
		},
		{
			name:    "a valid completion does not inherit a different head's deferral",
			control: "a deferral of another head is kept",
			start:   deferredElsewhere,
			steps: []step{
				{NewReport(200, report), movedToRetro(deferredElsewhere, "reviewer"), retroOwed()},
			},
		},
		{
			name:    "a round completed at a conflicting head whose merge forward is owed tells nobody",
			control: "an owed merge forward of the conflicting head does not hold the notice",
			start:   conflicting,
			steps: []step{
				{NewReport(200, report), completed(conflicting, "reviewer", 200), nil},
			},
		},
		{
			name:    "a late GitHub review changes neither an approving completion nor its wait",
			control: "a raw GitHub review updates the completed decision",
			start:   alreadyStuck,
			steps: []step{
				{abReview(alreadyStuck, abPerson(9, DecisionChangesRequested, "h2")), alreadyStuck, nil},
			},
		},
		{
			name:    "a completion with no pull request opens one round for its entry",
			control: "a repeated completion opens another episode for an already decided entry",
			start:   noPull,
			steps: []step{
				{NewReport(200, report), firstRound, []Effect{roundAsked(1, "a")}},
				{again("reviewer-again", 300), refused(firstRound, 2),
					[]Effect{refuse(2, 409, "REVIEW_ALREADY_DECIDED", alreadyApprovedWords)}},
			},
		},
		{
			name:    "the fail of a review step of the plan returns the work to its implementation step",
			control: "a review step's fail stops its task, or runs the review again",
			start:   reviewFail,
			steps: []step{
				{NewReport(200, auditorOn("d", VerdictFail)), with(reviewFail, func(s *State) {
					s.Applied = []Applied{{Key: "auditor-fail"}}
					s.MovedAt = 200
					s.PullRequest.Approval = Approval{}
					s.PullRequest.ResetWhy = "the reviewer requested changes"
					s.Tasks[0].At, s.Tasks[0].Pass = 1, 1
					back := Run{Task: "d", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 2, MovedBack: true, Given: true}
					s.Runs = []Run{s.Runs[0], back, s.Runs[1]}
					s.Rows = []Row{{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Commit: "h2", Verdict: VerdictFail, Summary: "audited",
						Completed: 200, ReviewedHead: "h2", Decision: ReviewDecision{State: DecisionChangesRequested, Head: "h2", Entry: 1}}}
					s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "d", Place: 1, Role: Implementer, Entry: 2}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "d", Place: 1, Phase: Implementing,
					Entry: 2, MovedBack: true, Report: Handoff{Role: "auditor", Head: "h2", Verdict: VerdictFail, Summary: "audited"}}},
					openStep(2, "LEG-7/d/1/implementer/2", 1), finished(3, "d", 2, "auditor", StepPhase, "audited", VerdictFail),
					stepEnd(4, StepRecord{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Commit: "h2"})}},
			},
		},
		{
			name:    "the reviewer's start on a new round clears each linked pull request's decision",
			control: "the reviewer's start keeps the linked decisions",
			start:   testingWithLinks,
			steps: []step{
				{NewReport(200, testerPass()), with(afterTesterPass(), func(s *State) {
					s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9}}
				}), reviewerOwed(1)},
			},
		},
		{
			name:    "a completion of a plan role's review step credits the head its row holds from before the history to its proven run",
			control: "the completion credits no head its row holds from before the history",
			start:   legacy([]string{"auditor"}),
			steps: []step{
				{NewReport(200, auditorOn("d", VerdictPass)), with(legacy([]string{"auditor"}), func(s *State) {
					s.Applied = []Applied{{Key: "auditor-pass"}}
					s.MovedAt = 200
					s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
					s.Rows = []Row{auditorRow("h1", []ReviewRead{{Claim: cAuditor, Head: "h1", Entry: 1}})}
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, Run{Task: "d", Place: 3, Role: "checker", Claim: "LEG-7/checker", Entry: 1, Given: true})
					s.Owed = []Owed{{Effect: 1, Claim: "LEG-7/checker", Task: "d", Place: 3, Role: "checker", Entry: 1}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: "LEG-7/checker", Role: "checker", Task: "d", Place: 3, Phase: StepPhase,
					Entry: 1, Report: Handoff{Role: "auditor", Head: "h2", Verdict: VerdictPass, Summary: "audited"}}},
					openStep(2, "LEG-7/d/3/checker/1", 1), finished(3, "d", 2, "auditor", StepPhase, "audited", VerdictPass),
					stepEnd(4, StepRecord{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Entry: 1, Result: ResultPassed, Commit: "h2"})}},
			},
		},
		{
			name:    "a completion of a deployment role's review step keeps the one head its row holds",
			control: "a role the plan does not define is read as the plan's, so its head is credited",
			start:   legacy(nil),
			steps: []step{
				{NewReport(200, auditorOn("d", VerdictPass)), with(legacy(nil), func(s *State) {
					s.Applied = []Applied{{Key: "auditor-pass"}}
					s.MovedAt = 200
					s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
					s.Rows = []Row{auditorRow("h2", nil)}
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, Run{Task: "d", Place: 3, Role: "checker", Claim: "LEG-7/checker", Entry: 1, Given: true})
					s.Owed = []Owed{{Effect: 1, Claim: "LEG-7/checker", Task: "d", Place: 3, Role: "checker", Entry: 1}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: "LEG-7/checker", Role: "checker", Task: "d", Place: 3, Phase: StepPhase,
					Entry: 1, Report: Handoff{Role: "auditor", Head: "h2", Verdict: VerdictPass, Summary: "audited"}}},
					openStep(2, "LEG-7/d/3/checker/1", 1), finished(3, "d", 2, "auditor", StepPhase, "audited", VerdictPass),
					stepEnd(4, StepRecord{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Entry: 1, Result: ResultPassed, Commit: "h2"})}},
			},
		},
		{
			name:    "a start of a review step clears its completion, keeps its head and credits a head from before the history",
			control: "the start's clear credits no head from before the history",
			start:   legacyAtCheck,
			steps: []step{
				{NewReport(200, checkerFail), with(legacyAtCheck, func(s *State) {
					s.Applied = []Applied{{Key: "checker-fail"}}
					s.MovedAt = 200
					s.Tasks[0].At, s.Tasks[0].Pass = 2, 1
					back := Run{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Entry: 2, MovedBack: true, Given: true}
					s.Runs = []Run{s.Runs[0], s.Runs[1], back, s.Runs[2]}
					s.Rows = []Row{
						{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, ReviewedHead: "h1", Reviews: []ReviewRead{{Claim: cAuditor, Head: "h1", Entry: 1}}},
						{Task: "d", Place: 3, Role: "checker", Claim: "LEG-7/checker", Commit: "h2", Verdict: VerdictFail, Summary: "checked", Completed: 200},
					}
					s.Owed = []Owed{{Effect: 1, Claim: cAuditor, Task: "d", Place: 2, Role: "auditor", Entry: 2}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cAuditor, Role: "auditor", Task: "d", Place: 2, Phase: StepPhase,
					Entry: 2, MovedBack: true, Report: Handoff{Role: "checker", Head: "h2", Verdict: VerdictFail, Summary: "checked"}}},
					openStep(2, "LEG-7/d/2/auditor/2", 1), finished(3, "d", 3, "checker", StepPhase, "checked", VerdictFail),
					stepEnd(4, StepRecord{Task: "d", Place: 3, Role: "checker", Claim: "LEG-7/checker", Entry: 1, Result: ResultFailed, ReturnedTo: 2, Commit: "h2"})}},
			},
		},
	}
}
