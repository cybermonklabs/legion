package workflow

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Each case checks the raw step's round episode and the order of its obligation effects,
// merge-state reads, and rejoins.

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
			e.Kind == EffectMoot && e.Moot.Kind == "round" || e.Kind == EffectReadMergeState || e.Kind == EffectJoin && e.Join.Task == task {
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
	start := lastEffect(rCompleted(pull(nil)), 1)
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

// rOpen is s with task a's round obligation open at episode.
func rOpen(s State, episode int64) State {
	return with(s, func(s *State) { s.Tasks[0].Round = episode })
}

// rCompleted is task a at its review, the reviewer's completion at h2 taken with no decision, its
// round obligation open at episode 1, its own pull request pr.
func rCompleted(pr PullRequest) State {
	return rOpen(with(reviewing(ReviewDecision{}, pr), func(s *State) { s.Rows[3] = reviewedRow("", "") }), 1)
}

// rPerson is the pull_request event of alice's review of h2 in state, with write access.
func rPerson(s State, state string) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: s.PullRequest, Cause: CauseReview,
		Review: Review{Repo: "o/r", Number: 7, ID: 31, State: state, Head: "h2", Author: "alice", CanWrite: true,
			Submitted: 250, Body: "see the error path"}})
}

func rMoot(id core.EffectID, episode int64) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: "round", Subject: rSubject, Episode: episode, By: core.NoLongerWanted}}
}

func rRead(id core.EffectID, repo string, number int64) Effect {
	return Effect{ID: id, Kind: EffectReadMergeState, Read: PullRequestKey{Repo: repo, Number: number}}
}

// rGap is task d, which attests at its review step (claim cReviewer) and needs task a, which passed at
// h1. d runs at its review, waits for nothing, never joined a's head (JoinedInputs empty), and holds
// the round obligation at episode round; its reviewer's row holds decision d. The settle rejoins d:
// its inputs moved.
func rGap(round int64, d ReviewDecision) State {
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "h2", MergeState: MergeStateClean},
		Tasks: []Task{
			{ID: "a", At: 1, State: TaskPassed, PassedHead: "h1",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true}}},
			{ID: "d", At: 1, State: TaskRunning, Needs: []string{"a"}, Round: round,
				Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "d", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}},
		Rows: []Row{{Task: "d", Place: 1, Role: Reviewer, Decision: d}}}
}

// rGapReport is d's reviewer's completion at h1, a head its decision at h2 does not stand at.
func rGapReport() Report {
	return Report{Key: "reviewer-1", Claim: cReviewer, Role: Reviewer, Task: "d", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h1", Body: "{}", Record: "rec", Version: 1, Session: "s"}
}

func rMootOf(id core.EffectID, task string, episode int64) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: "round", Subject: issueKey + "/" + task + "/" + Reviewer + "/round",
		Episode: episode, By: core.NoLongerWanted}}
}

// rJoin is the rejoin of d at attempt 1 from its review step, its first attesting place.
func rJoin(id core.EffectID) Effect {
	return Effect{ID: id, Kind: EffectJoin, Join: Join{Task: "d", Attempt: 1, Role: Reviewer, Place: 1, Phase: Reviewing,
		From: Reviewing, Reason: rejoinReason}}
}

// rRejecting is task c, which attests input a at its review step: a passed at a1, and c joined a1
// when c's own head was joined. c's own pull request o/r#12 is open and clean at c2. The reviewer's
// completion was taken with no decision, and c holds the round obligation at episode 1.
func rRejecting(joined string) State {
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: PullRequestOpen, Repo: "o/r", Number: 12, Head: "c2", Base: "main",
			MergeState: MergeStateClean, Task: "c"},
		Tasks: []Task{
			{ID: "a", Line: implementing(cImplA), At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}},
			{ID: "c", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}, At: 1,
				State: TaskRunning, Needs: []string{"a"}, JoinedHead: joined, JoinedInputs: []Input{{Key: "a", Head: "a1"}},
				JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "c2", Round: 1},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}},
		Rows: []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "c2", Summary: "reviewed", Record: "rec-c-review",
			Version: 1, Report: reviewBody, Session: "s-reviewer", Completed: 200}}}
}

// rChangesOnC is alice's request for changes at c2 on c's own pull request, with write access.
func rChangesOnC(s State) Event {
	return NewPullRequest(300, PullRequestEvent{Task: "c", PullRequest: s.PullRequest, Cause: CauseReview,
		Review: Review{Repo: "o/r", Number: 12, ID: 41, State: DecisionChangesRequested, Head: "c2", Base: "main",
			Author: "alice", CanWrite: true, Submitted: 250, Body: "fix a"}})
}

// rWaitsAtReview says whether c stands at its review step waiting for its inputs' attestation and
// a went back to its implementer, as wait says.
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
	unanswered := reviewing(ReviewDecision{}, pull(nil))
	approvedOpen := rOpen(reviewing(approved("h2"), pull(nil)), 2)
	clean := rCompleted(pull(nil))
	behind := rCompleted(pull(func(pr *PullRequest) { pr.MergeState, pr.Checks = "behind", headChecksLine }))
	return []rCase{{
		name:    "a_the_deferred_completion_at_a_conflicting_head_asks_no_round",
		start:   trConflicting(),
		event:   NewReport(200, reviewerReport()),
		want:    rView{Effects: []Effect{rRead(4, trRepo, 42)}},
		control: "a deferred round asks for no round effect and reads its pull request once, after opening the technical read",
	}, {
		name:    "b_a_completion_that_answers_nothing_keeps_the_round_episode",
		start:   unanswered,
		event:   NewReport(200, reviewerReport()),
		want:    rView{Round: 2, Effects: []Effect{roundAsked(2, "a")}},
		control: "the open effect's id is kept as the task's Round",
	}, {
		name:    "c_the_completion_answers_the_open_round",
		start:   approvedOpen,
		event:   NewReport(200, reviewerReport()),
		want:    rView{Effects: []Effect{roundAnswered(6, "a", 2)}},
		control: "a report that moves on closes the old episode as answered rather than mooting it",
	}, {
		name:    "d_the_round_comes_to_wait_on_github_moot",
		start:   behind,
		event:   rPerson(behind, DecisionApproved),
		want:    rView{Effects: []Effect{rMoot(3, 1), rRead(4, "o/r", 7)}},
		control: "an approval that leaves the round waiting on GitHub moots the open round and asks GitHub for its merge state",
	}, {
		name:    "e_a_decision_that_moves_the_task_moots_the_round",
		start:   clean,
		event:   rPerson(clean, DecisionApproved),
		want:    rView{Effects: []Effect{rMoot(6, 1)}},
		control: "a decision at the head that moves the task out of its round moots the open round (endRound: roundStands false)",
	}, {
		name:    "f_a_decision_that_returns_the_task_moots_the_round",
		start:   clean,
		event:   rPerson(clean, DecisionChangesRequested),
		want:    rView{Effects: []Effect{rMoot(5, 1)}},
		control: "a request for changes that returns the task moots the open round (endRound: roundStands false)",
	}, {
		name:    "g_control_a_round_still_unanswered_keeps_its_obligation",
		start:   clean,
		event:   rPerson(clean, "commented"),
		want:    rView{Round: 1},
		control: "a review that decides nothing leaves the round running unanswered: its episode stays, and nothing is mooted",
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
		name:    "i_a_round_the_completion_opens_and_the_settle_rejoins_is_mooted",
		task:    "d",
		start:   rGap(0, ReviewDecision{State: DecisionApproved, Head: "h2"}),
		event:   NewReport(200, rGapReport()),
		want:    rView{Task: "d", Effects: []Effect{roundAsked(1, "d"), rMootOf(3, "d", 1), rJoin(4)}},
		control: "a round the completion opens, in the same step as the settle rejoins the task, is mooted again before the join (TestRoundHeadGap's state)",
	}, {
		name:    "i2_the_answered_close_follows_the_rejoin",
		task:    "d",
		start:   lastEffect(rGap(1, ReviewDecision{State: DecisionApproved, Head: "h2"}), 1),
		event:   NewReport(200, rGapReport()),
		want:    rView{Task: "d", Effects: []Effect{roundAsked(2, "d"), rMootOf(4, "d", 2), rJoin(5), roundAnswered(6, "d", 1)}},
		control: "the close of the prior episode follows the settle, and the rejoin moots only the newly opened episode",
	}, {
		name:    "j_a_rejection_that_returns_the_input_moots_the_round",
		task:    "c",
		start:   rRejecting("c2"),
		event:   rChangesOnC(rRejecting("c2")),
		want:    rView{Task: "c", Effects: []Effect{rMootOf(4, "c", 1)}},
		holds:   rWaitsAtReview(true),
		control: "a decision at the head that returns the failed input leaves c at its review waiting for its attestation, no longer running free: the open round is mooted (endRound: the negation of openRound's guard)",
	}, {
		name:    "j2_control_a_rejection_that_returns_nothing_keeps_the_round",
		task:    "c",
		start:   rRejecting("c0"),
		event:   rChangesOnC(rRejecting("c0")),
		want:    rView{Task: "c", Round: 1},
		holds:   rWaitsAtReview(false),
		control: "the same request for changes where the rejection returns nothing (c joined at another head) leaves the round running unanswered: its episode stays, nothing is mooted",
	}}
}
