package workflow

import "testing"

// The reviewer app approved h1 on the task's pull request o/r#7, which is now at h2 on main. Where
// Dispatch answered on that pull request and base that h2 adds only merges of the base to h1, the
// approval counts at h2. With no read of that pair yet, the round asks for one, marked as the approval's,
// and tells no one; while that read is unanswered, it waits and asks nothing again. A no, an answer that
// decides nothing, another kind of read of the pair, a person's approval, a pull request with no base, a
// pull request other than the task's own, an approval submitted on a linked pull request at h1, or one
// that names no pull request it was submitted on is stuck as before.
func TestTheReviewersApprovalCarriesAcrossMergesOfTheBase(t *testing.T) {
	t.Parallel()
	asked := ReadForward{Task: "a", From: "h1", To: "h2", Approval: true}
	yes := Forward{From: "h1", To: "h2", Carries: true}
	for _, tc := range []struct {
		name     string
		pullHead string
		base     string
		number   int64
		forward  Forward
		ask      ForwardAsk
		held     Forward
		person   bool
		on       PullRequestKey
		unnamed  bool
		reads    bool
		moves    bool
		stuck    bool
	}{
		{name: "no read of the pair yet: the round asks Dispatch and tells no one", pullHead: "h2", reads: true},
		{name: "Dispatch answers on this pull request that h2 only merges the base into h1: the approval counts at h2", pullHead: "h2",
			forward: yes, ask: ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true, Answered: true}, moves: true},
		{name: "Dispatch answers that h2 adds other commits: the owner is told the round is stuck", pullHead: "h2",
			forward: Forward{From: "h1", To: "h2"}, ask: ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true, Answered: true}, stuck: true},
		{name: "an answer of another pair: the round asks for its own pair", pullHead: "h2",
			forward: Forward{From: "h0", To: "h2", Carries: true}, ask: ForwardAsk{From: "h0", To: "h2", Carry: true, Answered: true}, reads: true},
		{name: "the approval's read of the pair is asked and not answered: the round waits and asks nothing again", pullHead: "h2",
			ask: ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true}},
		{name: "Dispatch answered the pair without deciding: the owner is told the round is stuck, and nothing is asked again", pullHead: "h2",
			ask: ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true, Answered: true}, stuck: true},
		{name: "an attestation's read of the pair is unanswered: stuck as before, as that read does not wake the round", pullHead: "h2",
			ask: ForwardAsk{From: "h1", To: "h2", Carry: true}, stuck: true},
		{name: "a yes the task holds but this pull request does not: the round asks for its own", pullHead: "h2", held: yes, reads: true},
		{name: "the pull request names no base: stuck as before, as no read can be asked", pullHead: "h2", base: "-", stuck: true},
		{name: "the run's pull request is not the task's: stuck as before", pullHead: "h2", number: 8, stuck: true},
		{name: "a person's approval: the round asks nothing and is stuck as before", pullHead: "h2", person: true, stuck: true},
		{name: "a person's approval with a yes: stuck as before", pullHead: "h2", person: true, forward: yes,
			ask: ForwardAsk{From: "h1", To: "h2", Carry: true, Answered: true}, stuck: true},
		{name: "control: a task that names no head of its pull request is stuck as before", stuck: true},
		{name: "an approval submitted on a linked pull request at h1, with Dispatch's yes on the task's: stuck as before", pullHead: "h2",
			on: PullRequestKey{Repo: "o/l", Number: 9}, forward: yes, ask: ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true, Answered: true},
			stuck: true},
		{name: "an approval submitted on a linked pull request at h1 and no read yet: the round asks nothing and is stuck as before",
			pullHead: "h2", on: PullRequestKey{Repo: "o/l", Number: 9}, stuck: true},
		{name: "an approval that names no pull request it was submitted on, with Dispatch's yes: stuck as before", pullHead: "h2",
			unnamed: true, forward: yes, ask: ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true, Answered: true}, stuck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := with(atReviewing(DecisionApproved, "h1"), func(s *State) {
				task := &s.Tasks[0]
				task.PullHead, task.PullRepo, task.PullNumber, task.Forward = tc.pullHead, "o/r", 7, tc.held
				if tc.pullHead != "" {
					task.PullState = PullRequestOpen
				}
				s.PullRequest.Base, s.PullRequest.Forward, s.PullRequest.ForwardAsk = "main", tc.forward, tc.ask
				if tc.base == "-" {
					s.PullRequest.Base = ""
				}
				if tc.number != 0 {
					s.PullRequest.Number = tc.number
				}
				s.Rows[3].Decision.Person = tc.person
				s.Rows[3].Decision.SubmittedOn = PullRequestKey{Repo: "o/r", Number: 7}
				if tc.on != (PullRequestKey{}) {
					s.Rows[3].Decision.SubmittedOn = tc.on
				}
				if tc.unnamed {
					s.Rows[3].Decision.SubmittedOn = PullRequestKey{}
				}
			})
			got, effects := Step(start, NewReport(200, reviewerReport()))
			var reads []ReadForward
			stuck := 0
			for _, e := range effects {
				switch {
				case e.Kind == EffectReadForward:
					reads = append(reads, e.Forward)
				case e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck:
					stuck++
				}
			}
			if tc.reads != (len(reads) == 1 && reads[0] == asked) || !tc.reads && len(reads) != 0 {
				t.Errorf("reads asked = %+v, want %+v asked: %t", reads, asked, tc.reads)
			}
			if want := map[bool]int{true: 1}[tc.stuck]; stuck != want {
				t.Errorf("stuck notices = %d, want %d; effects %+v", stuck, want, effects)
			}
			if moved := got.Tasks[0].At != 4; moved != tc.moves {
				t.Errorf("task a is at place %d after the completion, want it moved past the review: %t; effects %+v",
					got.Tasks[0].At, tc.moves, effects)
			}
		})
	}
}
