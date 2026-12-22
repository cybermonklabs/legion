package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const rSubject = "LEG-7/a/" + Reviewer + "/round"

type rView struct {
	Task    string
	Round   int64
	Effects []Effect
}

func rViewOf(s State, effects []Effect, task string) rView {
	if task == "" {
		task = "a"
	}
	v := rView{Task: task}
	if ti, ok := taskIndex(s.Tasks, task); ok {
		v.Round = s.Tasks[ti].Round
	}
	for _, e := range effects {
		if e.Kind == EffectOpen && e.Open.Kind == "round" || e.Kind == EffectClose && e.Close.Kind == "round" ||
			e.Kind == EffectMoot && e.Moot.Kind == "round" || e.Kind == EffectBindApproval ||
			e.Kind == EffectReadMergeState || e.Kind == EffectJoin && e.Join.Task == task {
			v.Effects = append(v.Effects, e)
		}
	}
	return v
}

func rShow(v rView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  task %s's Round=%d\n", v.Task, v.Round)
	if len(v.Effects) == 0 {
		b.WriteString("  no effect of the round obligation\n")
	}
	for _, e := range v.Effects {
		switch e.Kind {
		case EffectOpen:
			fmt.Fprintf(&b, "  %d open %+v\n", e.ID, e.Open)
		case EffectClose:
			fmt.Fprintf(&b, "  %d close %+v\n", e.ID, e.Close)
		case EffectMoot:
			fmt.Fprintf(&b, "  %d moot %+v\n", e.ID, e.Moot)
		case EffectJoin:
			fmt.Fprintf(&b, "  %d join %+v\n", e.ID, e.Join)
		case EffectBindApproval:
			fmt.Fprintf(&b, "  %d bind_approval %+v\n", e.ID, e.Bind)
		default:
			fmt.Fprintf(&b, "  %d read_merge_state %+v\n", e.ID, e.Read)
		}
	}
	return b.String()
}

type rCase struct {
	name    string
	task    string
	start   State
	event   Event
	want    rView
	holds   func(State) string // where set, what of the next state shows the case is the one its name says; "" where it holds
	control string
}

func TestStepRoundObligation(t *testing.T) {
	t.Parallel()
	for _, c := range rCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			given := clone(c.start)
			got, effects := Step(c.start, c.event)
			if !reflect.DeepEqual(c.start, given) {
				t.Fatalf("Step changed the state it was given; this case catches: %s", c.control)
			}
			rCheck(t, c, got, effects)
		})
	}
}

func TestStepRoundObligationReopensBeforeClosing(t *testing.T) {
	t.Parallel()
	start := lastEffect(rOpen(reviewing(ReviewDecision{}, PullRequest{}), 1), 1)
	next, effects := Step(start, again("reviewer-2", 300))
	wantOpen := core.Open{Kind: "round", Subject: rSubject, Episode: next.Tasks[0].Round, Owner: owner, WorkLimit: core.StartBound}
	wantClose := core.Close{Kind: "round", Subject: rSubject, Episode: 1, Outcome: core.Answered}
	openAt, closeAt := -1, -1
	for i, e := range effects {
		if e.Kind == EffectOpen && e.Open == wantOpen && e.Open.Episode == int64(e.ID) && e.Open.Episode > wantClose.Episode {
			openAt = i
		}
		if e.Kind == EffectClose && e.Close == wantClose {
			closeAt = i
		}
	}
	if openAt < 0 || closeAt <= openAt || closeAt != len(effects)-1 {
		t.Fatalf("the next round must open before the answered close of episode 1, with close last; got open index %d, close index %d, effects %+v",
			openAt, closeAt, effects)
	}
}

func rCheck(t *testing.T, c rCase, got State, effects []Effect) {
	t.Helper()
	want := c.want
	if want.Task == "" {
		want.Task = "a"
	}
	if v := rViewOf(got, effects, c.task); !reflect.DeepEqual(v, want) {
		t.Errorf("after the event:\n%swant:\n%sthis case catches: %s", rShow(v), rShow(want), c.control)
	}
	if c.holds != nil {
		if why := c.holds(got); why != "" {
			t.Errorf("the case does not stand where its name says: %s", why)
		}
	}
}

func rOpen(s State, episode int64) State {
	return with(s, func(s *State) { s.Tasks[0].Round = episode })
}

func rCompleted(pr PullRequest) State {
	return rOpen(with(reviewing(ReviewDecision{}, pr), func(s *State) {
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
	}), 1)
}

func rMergeState(s State, state string) Event {
	pr := s.PullRequest
	pr.Pushes, pr.MergeState = nil, state
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CauseMergeState})
}

func rMoot(id core.EffectID, episode int64) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: "round", Subject: rSubject, Episode: episode, By: core.NoLongerWanted}}
}

func rRead(id core.EffectID, repo string, number int64) Effect {
	return Effect{ID: id, Kind: EffectReadMergeState, Read: PullRequestKey{Repo: repo, Number: number}}
}

func rGap(round int64, d ReviewDecision) State {
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2", MergeState: MergeStateClean},
		Tasks: []Task{
			{ID: "a", At: 1, State: TaskPassed, PassedHead: "h1",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true}}},
			{ID: "d", At: 1, State: TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"}, Round: round,
				Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "d", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}},
		Rows: []Row{{Task: "d", Place: 1, Role: Reviewer, Decision: d}}}
}

func rGapReport() Report {
	r := reviewerCompletion(VerdictPass)
	r.Key, r.Task, r.Commit, r.Body, r.Record, r.Session = "reviewer-1", "d", "h1", "{}", "rec", "s"
	r.Summary = ""
	return r
}

func rMootOf(id core.EffectID, task string, episode int64) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: "round", Subject: issueKey + "/" + task + "/" + Reviewer + "/round",
		Episode: episode, By: core.NoLongerWanted}}
}

func rJoin(id core.EffectID) Effect {
	return Effect{ID: id, Kind: EffectJoin, Join: Join{Task: "d", Attempt: 1, Role: Reviewer, Place: 1, Phase: Reviewing,
		From: Reviewing, Reason: rejoinReason}}
}

func rRejecting(joined string) State {
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: PullRequestOpen, Repo: "o/r", Number: 12, Head: "c2", Base: "main",
			MergeState: MergeStateClean, Task: "c"},
		Tasks: []Task{
			{ID: "a", Line: implementing(cImplA), At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}},
			{ID: "c", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}, At: 1,
				State: TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"}, JoinedHead: joined, JoinedInputs: []Input{{Key: "a", Head: "a1"}},
				JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "c2", Round: 1},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}},
		Rows: []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer}}}
}

func rChangesOnC() Event {
	r := reviewerCompletion(VerdictFail)
	r.Task, r.Commit, r.Record = "c", "c2", "rec-c-review"
	return NewReport(200, r)
}

func rWaitsAtReview(wait bool) func(State) string {
	return func(s State) string {
		ci, _ := taskIndex(s.Tasks, "c")
		ai, _ := taskIndex(s.Tasks, "a")
		c, a := s.Tasks[ci], s.Tasks[ai]
		waits := c.At == 1 && c.State == TaskRunning && c.Wait == WaitAttestation && a.State == TaskRunning
		if waits != wait {
			return fmt.Sprintf("c at %d %s wait %q, a %s; want c waiting at its review with a returned = %v", c.At, c.State, c.Wait, a.State, wait)
		}
		return ""
	}
}

func rCases() []rCase {
	pr := pull(func(pr *PullRequest) { pr.Pushes = []Push{{Before: "h2", SHA: "h3"}} })
	unanswered := reviewing(ReviewDecision{}, PullRequest{})
	approvedOpen := rOpen(reviewing(ReviewDecision{}, pull(nil)), 2)
	approvedWithPush := rCompleted(pr)
	behind := rMergeState(approvedWithPush, "behind")
	behind.PullRequest.PullRequest.Checks = headChecksLine
	return []rCase{{
		name:    "a_approval_at_a_conflicting_head_asks_for_a_read_instead_of_a_round",
		start:   trConflicting(),
		event:   NewReport(200, reviewerCompletion(VerdictPass)),
		want:    rView{Effects: []Effect{rRead(4, trRepo, 42)}},
		control: "a round waiting on the conflict read owes the read, not a round obligation, and asks it once, after opening the technical read",
	}, {
		name:    "b_completion_without_a_pull_request_opens_a_round_episode",
		start:   unanswered,
		event:   NewReport(200, reviewerCompletion(VerdictPass)),
		want:    rView{Round: 1, Effects: []Effect{roundAsked(1, "a")}},
		control: "the open effect's id is kept as the task's Round",
	}, {
		name:    "c_the_completion_answers_the_open_round",
		start:   approvedOpen,
		event:   NewReport(200, reviewerCompletion(VerdictPass)),
		want:    rView{Effects: []Effect{bindApproval(1, "a", "h2", 1, 7), roundAnswered(6, "a", 2)}},
		control: "the approving completion binds its review before progress and closes the old episode as answered after the move",
	}, {
		name:    "d_the_round_comes_to_wait_on_github_moot",
		start:   approvedWithPush,
		event:   behind,
		want:    rView{Effects: []Effect{rMoot(3, 1)}},
		control: "a fresh behind read with check evidence tells the reviewer and owner before mooting the episode without moving the approved round",
	}, {
		name:    "d2_an_approving_completion_that_waits_on_github_asks_the_read",
		start:   rOpen(reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.MergeState = "" })), 1),
		event:   NewReport(200, reviewerCompletion(VerdictPass)),
		want:    rView{Effects: []Effect{rRead(1, "o/r", 7), roundAnswered(2, "a", 1)}},
		control: "an approval that leaves the round waiting on GitHub opens no episode, asks GitHub for its merge state, and closes the episode it answered last",
	}, {
		name:    "e_a_merge_state_read_that_moves_the_task_moots_the_round",
		start:   approvedWithPush,
		event:   rMergeState(approvedWithPush, MergeStateClean),
		want:    rView{Effects: []Effect{bindApproval(1, "a", "h2", 1, 7), rMoot(6, 1)}},
		control: "the clean head resolves the recorded approval and the move moots the open episode",
	}, {
		name:    "f_changes_completion_clears_the_open_round",
		start:   approvedOpen,
		event:   NewReport(200, reviewerCompletion(VerdictFail)),
		want:    rView{Effects: []Effect{roundAnswered(5, "a", 2)}},
		control: "the changes completion closes the old episode as answered after returning the task",
	}, {
		name:    "g_control_a_github_comment_leaves_the_obligation_alone",
		start:   approvedWithPush,
		event:   abReview(approvedWithPush, abPerson(31, "commented", "h2")),
		want:    rView{Round: 1},
		control: "a GitHub comment leaves the existing round running and emits no obligation effect",
	}, {
		name:    "h_the_attestations_rejoin_moots_the_open_round",
		task:    "d",
		start:   rGap(1, ReviewDecision{}),
		event:   NewSettle(300),
		want:    rView{Task: "d", Effects: []Effect{rMootOf(2, "d", 1), rJoin(3)}},
		control: "the settle's rejoin of a task that holds an open round moots that episode before the join and clears Round (rejoinAttester)",
	}, {
		name:    "h2_control_a_rejoin_with_no_round_open_moots_nothing",
		task:    "d",
		start:   rGap(0, ReviewDecision{}),
		event:   NewSettle(300),
		want:    rView{Task: "d", Effects: []Effect{rJoin(2)}},
		control: "the same rejoin with no round open emits the join alone: the moot is the round's, not the join's",
	}, {
		name: "i_a_round_the_completion_opens_and_the_settle_rejoins_is_mooted",
		task: "d",
		start: with(rGap(0, ReviewDecision{}), func(s *State) {
			s.PullRequest = PullRequest{}
		}),
		event:   NewReport(200, rGapReport()),
		want:    rView{Task: "d", Effects: []Effect{roundAsked(1, "d"), rMootOf(3, "d", 1), rJoin(4)}},
		control: "a round the completion opens, in the same step as the settle rejoins the task, is mooted again before the join (TestRoundHeadGap's state)",
	}, {
		name: "i2_the_answered_close_follows_the_rejoin",
		task: "d",
		start: with(lastEffect(rGap(1, ReviewDecision{}), 1), func(s *State) {
			s.PullRequest = PullRequest{}
		}),
		event:   NewReport(200, rGapReport()),
		want:    rView{Task: "d", Effects: []Effect{roundAsked(2, "d"), rMootOf(4, "d", 2), rJoin(5), roundAnswered(6, "d", 1)}},
		control: "the close of the prior episode follows the settle, and the rejoin moots only the newly opened episode",
	}, {
		name:    "j_changes_completion_that_returns_the_input_answers_the_round",
		task:    "c",
		start:   rRejecting("c2"),
		event:   rChangesOnC(),
		want:    rView{Task: "c", Effects: []Effect{roundAnswered(4, "c", 1)}},
		holds:   rWaitsAtReview(true),
		control: "the report returns the failed input, holds the reviewer for the new attestation, and clears the round",
	}, {
		name:    "j2_changes_at_an_unjoined_head_keeps_the_round",
		task:    "c",
		start:   rRejecting("c0"),
		event:   rChangesOnC(),
		want:    rView{Task: "c", Round: 1},
		holds:   rWaitsAtReview(false),
		control: "the same report cannot return an input it did not join, so the round is not closed",
	}}
}

func TestAMergeOfMainKeepsTheReviewReportAtItsOriginalHead(t *testing.T) {
	t.Parallel()
	start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) { pr.MergeState = "behind" }))
	reviewed, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
	if reviewed.Tasks[0].At != 4 || reviewed.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) || refusalOf(effects) != "" {
		t.Fatalf("setup: the approval must be recorded without leaving review: task=%+v, effects=%v", reviewed.Tasks[0], effectKinds(effects))
	}
	for _, newWork := range []bool{false, true} {
		got, effects := Step(reviewed, abChange(abGitHub("h3"), "synchronize", newWork))
		bound := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectBindApproval })
		boundAtReviewedHead := bound && effects[0].Kind == EffectBindApproval &&
			effects[0].Bind == (ApprovalBinding{Task: "a", Head: "h2", Entry: 1, PullRequest: 7})
		endedAtReviewedHead := slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectEndStep && e.Step.Role == Reviewer && e.Step.Result == ResultPassed && e.Step.Commit == "h2"
		})
		retroCarriesReport := slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectOweTask && e.Owe.Role == Implementer && e.Owe.Phase == Retro &&
				e.Owe.Report.Head == "h2" && e.Owe.Report.Verdict == VerdictPass && e.Owe.Report.Body == reviewBody
		})
		if newWork {
			if got.Tasks[0].At != 4 || got.PullRequest.Approval != (Approval{}) || rrEndsAt(effects, 4) || retroCarriesReport || bound {
				t.Errorf("ordinary push: approval=%+v, task=%+v, effects=%v; want the approval reset and no passed review",
					got.PullRequest.Approval, got.Tasks[0], effects)
			}
		} else if got.Tasks[0].At != 5 || got.PullRequest.Approval != (Approval{Yes: true, Head: "h2"}) ||
			!boundAtReviewedHead || !endedAtReviewedHead || !retroCarriesReport {
			t.Errorf("merge of main: approval=%+v, task=%+v, effects=%v; want retro to carry the approval report from h2",
				got.PullRequest.Approval, got.Tasks[0], effects)
		}
	}
}
