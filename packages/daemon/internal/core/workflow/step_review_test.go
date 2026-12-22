package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	undecidedPrefix = "the reviewer completed its round on pull request o/r#7 with no review that decides it: only an APPROVE of head "
	undecidedSuffix = " or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing"
	reviewerTopic   = "notifications.role." + cReviewer
	headChecksLine  = "GitHub reported on head h2: unit success"
	mergeWaitsWords = ". The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open"
)

func TestStepReviewRounds(t *testing.T) {
	t.Parallel()
	for _, c := range reviewSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runSequence(t, c)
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
	pr := PullRequest{State: PullRequestOpen, Head: "h2", Repo: "o/r", Number: 7, MergeState: MergeStateClean}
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
		s.Rows[3] = reviewedRow("", "")
		s.Rows[3].Decision, s.Rows[3].Completed = d, at
		s.MovedAt = at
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
			Entry: 2, Report: reviewHandoff()}}, openStep(3, "LEG-7/a/5/implementer/2", 2),
		finished(4, "a", 4, Reviewer, Reviewing, "reviewed", ""), reviewerEnd(5, ResultPassed, 0)}
}

func bindApproval(id core.EffectID, task, head string, entry, number int64) Effect {
	return Effect{ID: id, Kind: EffectBindApproval, Bind: ApprovalBinding{Task: task, Head: head, Entry: entry, PullRequest: number}}
}

// returned is s once the reviewer's report under key at 200 is taken and the work returns to the
// implementer, one more pass.
func returned(s State, key string) State {
	return with(completed(s, key, 200), func(s *State) {
		s.Tasks[0].At = 2
		s.Tasks[0].Pass++
		back := run(2, Implementer, cImplementer, 2)
		back.MovedBack = true
		s.Runs = putRun(s.Runs, back)
		s.Rows[1] = Row{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer}
		s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "a", Place: 2, Role: Implementer, Entry: 2}}
		s.LastEffect = 4
	})
}

// implementerOwed is the implementer's task owed with reason after a request for changes, then the
// owner told the review finished; the reviewer's run ends after whatever the round counts tells.
func implementerOwed(reason string) []Effect {
	return []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing,
		Entry: 2, MovedBack: true, Report: reviewHandoff(), Reason: reason}}, openStep(2, "LEG-7/a/2/implementer/2", 1),
		finished(3, "a", 4, Reviewer, Reviewing, "reviewed", "")}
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
	return NewReport(at, keyed(reviewerReport(), key))
}

// reviewStepTask is task d of LEG-7: its implementation, then a review step of the plan's auditor,
// then a check of the type testing, standing at place.
func reviewStepTask(place int64) State {
	return with(atTesting(), func(s *State) {
		s.Tasks = []Task{{ID: "d", At: place, State: TaskRunning, Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation},
			{Phase: StepPhase, Role: "auditor", Claim: cAuditor, Type: TypeReview},
			{Phase: StepPhase, Role: "checker", Claim: "LEG-7/checker", Type: TypeTesting},
		}}}
		s.Runs = []Run{{Task: "d", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Entry: 1, Given: true}}
		s.Rows = nil
	})
}

func auditorOn(task, verdict string) Report {
	r := auditorReport(verdict)
	r.Task = task
	return r
}

func TestLinkedRoundNoticeIsToldAgainAfterReviewerRestart(t *testing.T) {
	t.Parallel()
	start := with(reviewing(approved("h2"), pull(nil)), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9}}
	})
	toldOwner := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck && e.Notice.To == owner
		})
	}
	reported, effects := Step(start, NewReport(200, reviewerReport()))
	if !toldOwner(effects) || !reflect.DeepEqual(reported.Linked[0].Decision, ReviewDecision{Stuck: []string{"undecided@l1"}}) {
		t.Fatalf("the first report should tell the owner once about the undecided link and leave only its told mark; got %+v, %v",
			reported.Linked[0].Decision, effectKindsOf(effects))
	}
	if _, effects := Step(reported, again("same-run", 300)); toldOwner(effects) {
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
			if unrelated {
				retesting.Linked = append(retesting.Linked, PullRequest{State: PullRequestOpen, Head: "l2", Repo: "o/r", Number: 10,
					Draft: true, Decision: approved("l2")})
			}
			restarted, _ := Step(retesting, NewReport(400, testerPass()))
			if next, _ := entryRun(restarted.Runs, "a", 4, Reviewer); restarted.Tasks[0].At != 4 || next.Entry != 2 {
				t.Fatalf("the tester must start reviewer entry 2, got task %+v and run %+v", restarted.Tasks[0], next)
			}
			if d := restarted.Linked[0].Decision; !reflect.DeepEqual(d, ReviewDecision{}) {
				t.Errorf("reviewer entry 2 kept the old linked decision: %+v", d)
			}
			row := rowAt(restarted.Rows, "a", 4, Reviewer)
			row.Decision = approved("h2") // The new run approved the same own head; the linked head is still undecided.
			restarted.Rows = putRow(restarted.Rows, row)
			report := keyed(reviewerReport(), "new-run")
			report.Entry = 2
			if _, effects := Step(restarted, NewReport(500, report)); !toldOwner(effects) {
				t.Errorf("the new reviewer's report at the same head did not tell the owner about the undecided link: %v", effectKindsOf(effects))
			}
		})
	}
}

func reviewSequences() []sequence {
	linkedRejects := with(reviewing(approved("h2"), pull(nil)), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "l1", Body: "fix the linked one"}}}
	})
	notMerging := with(linkedRejects, func(s *State) { s.Tasks[0].Line = line()[:5] })
	linkedUndecided := with(reviewing(approved("h2"), pull(nil)), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9}}
	})
	behind := reviewing(approved("h2"), pull(func(pr *PullRequest) { pr.MergeState, pr.Checks = "behind", headChecksLine }))
	behindWords := "the reviewer approved head h2 on pull request o/r#7, and GitHub reports that head behind rather than one it would merge. " + headChecksLine + mergeWaitsWords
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
	requested := blocked(func(pr *PullRequest) { pr.ReviewRequests = 2 })
	requestedWords := "the reviewer approved head h2 on pull request o/r#7, and GitHub reports that head blocked rather than one it would merge. GitHub holds 2 review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet. " +
		headChecksLine + mergeWaitsWords
	olderEvidence := blocked(func(pr *PullRequest) { pr.ReviewRequests, pr.EvidenceReadAt = 2, 50 })
	onItsWay := reviewing(approved("h2"), pull(func(pr *PullRequest) { pr.Pushes = []Push{{Before: "h2", SHA: "h3"}} }))
	person := reviewing(ReviewDecision{State: DecisionApproved, Head: "h2", Person: true}, pull(nil))
	atH1 := keyed(reviewerReport(), "reviewer-at-h1")
	atH1.Commit = "h1"
	merged := reviewing(approved("h2"), pull(func(pr *PullRequest) { pr.State, pr.MergeState = PullRequestMerged, "" }))
	deferred := reviewing(ReviewDecision{Deferred: DeferredStuck{Repo: "o/r", Number: 7, Head: "h2", Record: "rec-review", Version: 1}}, pull(nil))
	deferredElsewhere := reviewing(ReviewDecision{Deferred: DeferredStuck{Repo: "o/r", Number: 7, Head: "h1", Record: "rec-review", Version: 1}}, pull(nil))
	conflicting := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
		pr.ConflictingHead, pr.MergeForward = "h2", MergeForward{Head: "h2", Base: "main"}
	}))
	alreadyStuck := with(reviewing(ReviewDecision{}, pull(nil)), func(s *State) {
		s.Rows[3] = reviewedRow("", "")
		s.Rows[3].Completed = 150
		s.Rows[3].Decision.Stuck = []string{"undecided@h2"} // the owner was told this round is stuck at h2 (S3, N2)
	})
	reviewFail := reviewStepTask(2)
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
	auditorRow := func(reviews []ReviewRead) Row {
		return Row{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Commit: "h2", Verdict: VerdictPass, Summary: "audited",
			Completed: 200, ReviewedHead: "h1", Reviews: reviews}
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
	// joinedAtApproval is attestingOwn at h1, whose join at h2, the head the approval names, holds
	// the task's own work at h1: the approval attests it though the review completed at h1.
	joinedAtApproval := with(attestingOwn("h1"), func(s *State) {
		s.Tasks[0].JoinedHead, s.Tasks[0].JoinedInputs = "h2", []Input{{Key: "a", Head: "h1"}}
	})
	ownAttested := Attestation{Task: "a", Attester: "a", Position: 4, Entry: 1, Attempt: 1,
		SourceHead: "h2", ReadHead: "h2", Verdict: VerdictPass, Report: "rec-review"}
	// attestingOne is task x of LEG-7 at its one step, a review that attests the work of the
	// implementation task i, its round asking for changes at h3.
	attestingOne := with(atTesting(), func(s *State) {
		s.Attests = true
		s.PullRequest = pull(nil)
		s.Tasks = []Task{
			{ID: "i", At: 1, State: TaskDone, PassedHead: "p1", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation}}},
			{ID: "x", At: 1, State: TaskRunning, Needs: []string{"i"}, JoinAttempt: 1, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true, Type: TypeReview}}},
		}
		s.Runs = []Run{{Task: "x", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}}
		s.Rows = []Row{{Task: "x", Place: 1, Role: Reviewer, Decision: ReviewDecision{State: DecisionChangesRequested, Head: "h3", Body: "fix it"}}}
	})
	// reviewedX fails, naming no input, at h2, which its ancestry read proves holds i: the evidence it
	// keeps is read at h2, not at h3, the head the request for changes names, which is not i's work.
	reviewedX := Report{Key: "reviewer-x", Claim: cReviewer, Role: Reviewer, Task: "x", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Summary: "reviewed", Body: reviewBody, Record: "rec-review", Version: 1, Session: "s-reviewer",
		Read: AttestationRead{Task: "x", Position: 1, Entry: 1, Attempt: 1, Head: "h2", Inputs: []Input{{Key: "i", Head: "p1"}}}}
	xEvidence := []Attestation{
		{Task: "i", Attester: "x", Position: 1, Entry: 1, Attempt: 1, SourceHead: "p1", ReadHead: "h2", Verdict: VerdictFail, Report: "rec-review"},
	}
	xJoined := func(s *State) {
		s.Tasks[1].JoinedHead, s.Tasks[1].JoinedInputs = "h2", []Input{{Key: "i", Head: "p1"}}
	}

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
			name:    "an approved round of another head than the review's commit, whose join holds the task's work, moves on and records the approved head",
			control: "the pass of an approved review records its commit rather than the approved head",
			start:   joinedAtApproval,
			steps: []step{
				{NewReport(200, reviewedAt("h1")), with(movedToRetro(joinedAtApproval, "reviewer-h1"), func(s *State) {
					s.Rows[3].Commit = "h1"
					s.Evidence = []Attestation{{Task: "a", Attester: "a", Position: 4, Entry: 1, Attempt: 1, SourceHead: "h1", ReadHead: "h2",
						Verdict: VerdictPass, Report: "rec-review"}}
				}), func() []Effect {
					owed := retroOwed()
					owed[1].Owe.Report.Head = "h1"
					return owed
				}()},
			},
		},
		{
			name:    "an approved round whose step attests its own passed head records that attestation and moves on",
			control: "the approval records no attestation",
			start:   attestingOwn("h2"),
			steps: []step{
				{NewReport(200, reviewerReport()), with(movedToRetro(attestingOwn("h2"), "reviewer"), func(s *State) {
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
				{NewReport(200, reviewerReport()), refused(attestingOwn(""), 1), []Effect{refuse(1, 409, "ATTESTATION_INPUT_RUNNING",
					"An implementation input has not passed at a recorded head. Nothing was recorded.")}},
			},
		},
		{
			name:    "an approved round of a head that attests no input's work moves nothing",
			control: "the attestation gate is bypassed, or the standing own approval does not ask for exactly one read",
			start:   attestingOwn("h1"),
			steps: []step{
				{NewReport(200, reviewedAt("h1")), rounded(with(completed(attestingOwn("h1"), "reviewer-h1", 200), func(s *State) {
					s.Rows[3].Commit = "h1"
					s.Evidence = []Attestation{{Task: "a", Attester: "a", Position: 4, Entry: 1, Attempt: 1, SourceHead: "h1", ReadHead: "h1",
						Verdict: VerdictRead, Report: "rec-review"}}
					s.LastEffect = 2
				}), "a", 1), []Effect{roundAsked(1, "a"), rRead(2, "o/r", 7)}},
			},
		},
		{
			name:    "a request for changes whose failed input was read at another head than the decision's returns nothing",
			control: "the request's attestation gate is not read, so the work returns with no input named",
			start:   attestingOne,
			steps: []step{
				{NewReport(200, reviewedX), rounded(with(attestingOne, func(s *State) {
					s.Applied = []Applied{{Key: "reviewer-x", Report: reviewBody}}
					s.MovedAt = 200
					s.Rows[0] = Row{Task: "x", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "h2", Summary: "reviewed",
						Record: "rec-review", Version: 1, Report: reviewBody, Session: "s-reviewer", Completed: 200,
						Decision: ReviewDecision{State: DecisionChangesRequested, Head: "h3", Body: "fix it"}}
					s.Evidence = xEvidence
					xJoined(s)
					s.LastEffect = 1
				}), "x", 1), []Effect{roundAsked(1, "x")}},
				{NewReport(300, keyed(reviewedX, "reviewer-x-again")), rounded(with(attestingOne, func(s *State) {
					s.Applied = []Applied{{Key: "reviewer-x", Report: reviewBody}, {Key: "reviewer-x-again", Report: reviewBody}}
					s.MovedAt = 300
					s.Rows[0] = Row{Task: "x", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "h2", Summary: "reviewed",
						Record: "rec-review", Version: 1, Report: reviewBody, Session: "s-reviewer", Completed: 300,
						Decision: ReviewDecision{State: DecisionChangesRequested, Head: "h3", Body: "fix it"}}
					s.Evidence = xEvidence
					xJoined(s)
					s.LastEffect = 3
				}), "x", 2), []Effect{roundAsked(2, "x"), roundAnswered(3, "x", 1)}},
			},
		},
		{
			name:    "a linked pull request's request for changes returns the work, carrying its words",
			control: "the round reads no linked pull request",
			start:   linkedRejects,
			steps: []step{
				{NewReport(200, reviewerReport()), returned(linkedRejects, "reviewer"), append(implementerOwed("fix the linked one"), reviewerEnd(4, ResultFailed, 2))},
			},
		},
		{
			name:    "the round of a task that does not merge reads its own pull request alone",
			control: "every task works the issue's links",
			start:   notMerging,
			steps: []step{
				{NewReport(200, reviewerReport()), movedToRetro(notMerging, "reviewer"), retroOwed()},
			},
		},
		{
			name:    "a linked pull request no review decided holds an approved own round stuck, and the owner is told",
			control: "a stuck linked round does not take the place of an approved own round, or the standing own approval does not ask for exactly one read",
			start:   linkedUndecided,
			steps: []step{
				{NewReport(200, reviewerReport()), rounded(with(completed(linkedUndecided, "reviewer", 200), func(s *State) {
					s.Linked[0].Decision.Stuck = []string{"undecided@l1"} // told once per head and cause (S3, N2)
					s.LastEffect = 3
				}), "a", 2),
					[]Effect{stuckNotice(1, "the reviewer completed its round on pull request o/r#9 with no review that decides it: only an APPROVE of head l1"+undecidedSuffix, reviewerTopic),
						roundAsked(2, "a"), rRead(3, "o/r", 7)}},
			},
		},
		{
			name:    "an approval of a head GitHub will not merge tells the reviewer and the owner once for that head and finding",
			control: "the told mark is not read, so the same finding is told again",
			start:   behind,
			steps: []step{
				{NewReport(200, reviewerReport()), lastEffect(told(completed(behind, "reviewer", 200), "h2", "behind", StuckTold{State: "behind"}), 3),
					append(mergeStuck(1, behindWords), rRead(3, "o/r", 7))},
				{again("reviewer-again", 300), lastEffect(told(completed(completed(behind, "reviewer", 200), "reviewer-again", 300), "h2", "behind", StuckTold{State: "behind"}), 4),
					[]Effect{rRead(4, "o/r", 7)}},
			},
		},
		{
			name:    "an approval of a blocked head whose checks run waits quietly",
			control: "a blocked head whose checks run is told",
			start:   running,
			steps: []step{
				{NewReport(200, reviewerReport()), lastEffect(completed(running, "reviewer", 200), 1), []Effect{rRead(1, "o/r", 7)}},
			},
		},
		{
			name:    "a null mergeable read waits quietly until its first read is half an hour old by the event's time",
			control: "the clock's bound on a run of null mergeable reads is not read",
			start:   nulls,
			steps: []step{
				{NewReport(2000, reviewerReport()), lastEffect(completed(nulls, "reviewer", 2000), 1), []Effect{rRead(1, "o/r", 7)}},
				{again("reviewer-again", nullAt), lastEffect(told(completed(completed(nulls, "reviewer", 2000), "reviewer-again", nullAt), "h2", MergeStateBlocked, StuckTold{Hold: "mergeable-null"}), 4),
					append(mergeStuck(2, nullWords), rRead(4, "o/r", 7))},
			},
		},
		{
			name:    "an approval of a blocked head that a review request holds is told",
			control: "an open review request holds nothing, so the round ends",
			start:   requested,
			steps: []step{
				{NewReport(200, reviewerReport()), lastEffect(told(completed(requested, "reviewer", 200), "h2", MergeStateBlocked, StuckTold{Hold: "review-requested"}), 3),
					append(mergeStuck(1, requestedWords), rRead(3, "o/r", 7))},
			},
		},
		{
			name:    "the evidence of an older read than the merge state's reads as unread",
			control: "evidence an older read wrote stands beside the merge state",
			start:   olderEvidence,
			steps: []step{
				{NewReport(200, reviewerReport()), lastEffect(completed(olderEvidence, "reviewer", 200), 1), []Effect{rRead(1, "o/r", 7)}},
			},
		},
		{
			name:    "a push on its way from the approved head holds the round open",
			control: "a push from the head takes back no approval",
			start:   onItsWay,
			steps: []step{
				{NewReport(200, reviewerReport()), rounded(lastEffect(completed(onItsWay, "reviewer", 200), 1), "a", 1), []Effect{roundAsked(1, "a")}},
			},
		},
		{
			name: "a person's approval of a head the reviewer did not complete at is stuck on other code, and its " +
				"standing approval asks for GitHub's merge state",
			control: "a person's approval ends a round its reviewer completed at another head, or the standing approval " +
				"asks for no read",
			start: person,
			steps: []step{
				{NewReport(200, atH1), rounded(with(completed(person, "reviewer-at-h1", 200), func(s *State) {
					s.Rows[3].Commit = "h1"
					s.Rows[3].Decision.Stuck = []string{"other-code@h2"} // told once per head and cause (S3, N2)
					s.LastEffect = 3
				}), "a", 2),
					[]Effect{stuckNotice(1, "a person approved head h2 on pull request o/r#7, and the reviewer completed its round at h1, so it has not read the approved code: only the reviewer's own APPROVE of h2 or a REQUEST_CHANGES ends the round", reviewerTopic),
						roundAsked(2, "a"), rRead(3, "o/r", 7)}},
			},
		},
		{
			name:    "an approval of the head of a merged pull request ends the round",
			control: "a merged pull request's approved round stays open",
			start:   merged,
			steps: []step{
				{NewReport(200, reviewerReport()), movedToRetro(merged, "reviewer"), retroOwed()},
			},
		},
		{
			name:    "a round whose stuck notice a technical handoff deferred tells nobody",
			control: "the deferred notice is not read",
			start:   deferred,
			steps: []step{
				{NewReport(200, reviewerReport()), completed(deferred, "reviewer", 200), nil},
			},
		},
		{
			name:    "a deferral of another head is dropped with the decision it alone made, and the owner is told",
			control: "a deferral of another head is kept",
			start:   deferredElsewhere,
			steps: []step{
				{NewReport(200, reviewerReport()), rounded(with(completed(deferredElsewhere, "reviewer", 200), func(s *State) {
					s.Rows[3].Decision = ReviewDecision{Stuck: []string{"undecided@h2"}} // the empty decision keeps its told mark (S3, N2)
					s.LastEffect = 2
				}), "a", 2),
					[]Effect{stuckNotice(1, undecidedPrefix+"h2"+undecidedSuffix, reviewerTopic), roundAsked(2, "a")}},
			},
		},
		{
			name:    "a round completed at a conflicting head whose merge forward is owed tells nobody",
			control: "an owed merge forward of the conflicting head does not hold the notice",
			start:   conflicting,
			steps: []step{
				{NewReport(200, reviewerReport()), rounded(lastEffect(completed(conflicting, "reviewer", 200), 1), "a", 1), []Effect{roundAsked(1, "a")}},
			},
		},
		{
			name:    "a completion that leaves the round stuck as it was told tells nobody",
			control: "the told mark of the stuck cause and head is not read",
			start:   alreadyStuck,
			steps: []step{
				{NewReport(200, reviewerReport()), rounded(lastEffect(completed(alreadyStuck, "reviewer", 200), 1), "a", 1), []Effect{roundAsked(1, "a")}},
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
					s.Tasks[0].At, s.Tasks[0].Pass = 1, 1
					back := Run{Task: "d", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 2, MovedBack: true, Given: true}
					s.Runs = []Run{s.Runs[0], back, s.Runs[1]}
					s.Rows = []Row{{Task: "d", Place: 2, Role: "auditor", Claim: cAuditor, Commit: "h2", Verdict: VerdictFail, Summary: "audited", Completed: 200}}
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
					s.Rows = []Row{auditorRow([]ReviewRead{{Claim: cAuditor, Head: "h1", Entry: 1}})}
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
					s.Rows = []Row{auditorRow(nil)}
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
