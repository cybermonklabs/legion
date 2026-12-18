package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

const cChecker = "LEG-7/checker"

func TestStepHeld(t *testing.T) {
	t.Parallel()
	for _, c := range heldSequences() {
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

// The topic the notice of a held completion names is the one the listener serves a claim on.
func TestTheHeldNoticeNamesTheTopicNotifyServes(t *testing.T) {
	t.Parallel()
	if roleTopicPrefix != notify.RoleTopicPrefix {
		t.Errorf("the notice names topics under %q, and the listener serves a claim under %q", roleTopicPrefix, notify.RoleTopicPrefix)
	}
}

// heldPullRequest is task a's pull request #42, open at head on the issue's own branch, whose
// working copy is the issue's.
func heldPullRequest(head string) PullRequest {
	return PullRequest{State: PullRequestOpen, Head: head, Repo: "acme/widgets", Number: 42, Branch: "legion/LEG-7",
		WorkingCopy: `"$LEGION_WORKSPACE"`}
}

// heldAt is task a at its implementing step, its pull request open at head, its implementer's step
// worked under the implementer's own claim.
func heldAt(head string) State {
	return with(atImplementing(heldPullRequest(head)), func(s *State) { s.Implementer = cImplementer })
}

// held is heldAt h1 once the implementer's completion at h2, which the route applied with GitHub
// unread, was taken at 200 and held.
func held() State {
	return with(heldAt("h1"), func(s *State) {
		s.Applied = []Applied{{Key: "implementer", Report: implBody}}
		s.Rows = append(s.Rows, implementerRow(200))
		s.MovedAt = 200
		s.LastEffect = 1
	})
}

// toldAt is the notice to the owner that the completion at h2 waits on the pull request, which stands
// open at head.
func toldAt(id core.EffectID, head string) Effect {
	return Effect{ID: id, Kind: EffectNotice, Notice: Notice{To: owner, Kind: "pull-request-missing", Task: "a", Place: 2, Why: "LEG-7's implementer completed at h2, and its pull request #42 on acme/widgets legion/LEG-7 is open at " + head +
		" as the daemon records it, so LEG-7 stays in implementing: the daemon moves it on only on a pull request at the commit the completion reports. " +
		"Tell its implementer (envoy_publish to `notifications.role.LEG-7/implementer`): if " + head + " holds h2, to stand on it (`jj -R \"$LEGION_WORKSPACE\" git fetch`, then `jj -R \"$LEGION_WORKSPACE\" new legion/LEG-7@origin`), and complete again with a report whose `head` is " + head + "; " +
		"if h2 is newer, GitHub did not move the pull request onto the push, so to carry it with an empty commit of its own (`jj -R \"$LEGION_WORKSPACE\" new --no-edit --insert-after @- -m 'LEG-7: carry the pull request to the pushed commit'`), push it, and complete there with a report whose `head` is that new `@-`. " +
		"The daemon moves LEG-7 to the next step of its task once the pull request's head is the commit its completion reports. " +
		"When the work should not go on, decide LEG-7's phase as for a pull request closed without merging."}}
}

// pullRequestAt is a pull request event of task a's pr. It names no Own: the core derives whether pr
// is the task's own pull request from the State it applies to (ownPullRequest).
func pullRequestAt(at core.Time, pr PullRequest, tells bool) Event {
	return NewPullRequest(at, PullRequestEvent{Task: "a", PullRequest: pr, Tells: tells})
}

func atPullRequest(s State, pr PullRequest) State {
	return with(s, func(s *State) { s.PullRequest = pr })
}

func heldSequences() []sequence {
	closedAtCommit := heldPullRequest("h2")
	closedAtCommit.State = PullRequestClosed
	another := heldPullRequest("h2")
	another.Number = 43
	otherRepository := heldPullRequest("h2")
	otherRepository.Repo = "other/widgets"
	noneRecorded := atPullRequest(held(), PullRequest{})
	stacked := heldPullRequest("h2")
	stacked.State, stacked.MergedIntoIssueBase = PullRequestMerged, true
	lingering := with(held(), func(s *State) { s.Lingers = true })
	pastImplementing := with(atTesting(), func(s *State) {
		s.Implementer = cImplementer
		s.PullRequest = heldPullRequest("h1")
	})
	// checkerCompleted is task a at implementing on a step the keyed agent checker started and
	// completed at h2, its implementer's step now worked under the implementer's own claim.
	checkerCompleted := with(heldAt("h1"), func(s *State) {
		s.Tasks[0].Line[1].Claim = cChecker
		s.Runs[1].Claim = cChecker
		s.Rows = append(s.Rows, Row{Task: "a", Place: 2, Role: Implementer, Claim: cChecker, Commit: "h2", Summary: "implemented",
			Record: "rec-impl", Version: 1, Report: implBody, Session: "s-checker", Completed: 200})
	})

	return []sequence{
		{
			name: "a completion GitHub could not be read for, at another head than the record's, is held and told; each pull request event at another head tells it again, and the one at its commit moves the task on",
			control: "GitHubUnread is not read, so the completion moves on at the record's other head; the notice names the record's head where the completion's commit stands; " +
				"a pull request event at another head tells nothing; the event leaves the record's pull request as it was; " +
				"the event at the completion's commit moves nothing, leaves MovedAt, carries no report to the next step, tells the owner no phase-finished, or ends no run",
			start: heldAt("h1"),
			steps: []step{
				{NewReport(200, unread(implementerReport())), held(), []Effect{toldAt(1, "h1")}},
				{pullRequestAt(300, heldPullRequest("h3"), true), with(atPullRequest(held(), heldPullRequest("h3")), func(s *State) { s.LastEffect = 2 }),
					[]Effect{toldAt(2, "h3")}},
				{pullRequestAt(400, heldPullRequest("h2"), true), with(atPullRequest(held(), heldPullRequest("h2")), func(s *State) {
					s.MovedAt = 400
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, run(3, Tester, cTester, 1))
					s.Owed = []Owed{{Effect: 3, Claim: cTester, Task: "a", Place: 3, Role: Tester, Entry: 1}}
					s.LastEffect = 6
				}), []Effect{{ID: 3, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 1,
					Report: Handoff{Word: "implement", Version: 1, Role: Implementer, Session: "s-impl", Head: "h2", Summary: "implemented", Body: implBody}}},
					openStep(4, "LEG-7/a/3/tester/1", 3), finished(5, "a", 2, Implementer, Implementing, "implemented", ""),
					stepEnd(6, StepRecord{Task: "a", Place: 2, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultPassed,
						Record: "rec-impl", Commit: "h2"})}},
			},
		},
		{
			name:    "a pull request event that does not tell, such as a synchronize that moved no head, tells a held completion nothing again",
			control: "Tells is not read, so a head already told is told again",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h1"), false), held(), nil},
			},
		},
		{
			name:    "a pull request event of a pull request that is not the task's own moves nothing and changes nothing",
			control: "the core does not compare the event's pull request with the one State holds, so another pull request at the completion's commit moves the task on",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, another, true), held(), nil},
			},
		},
		{
			name:    "a pull request event of the same number in another repository is not the task's own and changes nothing",
			control: "the core compares the event's pull request with State's by number alone, so a pull request of another repository at the completion's commit moves the task on",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, otherRepository, true), held(), nil},
			},
		},
		{
			name:    "a pull request event where State holds no pull request is no task's own and changes nothing",
			control: "the core takes a pull request event as the task's own where State holds none, so it moves the task on at the completion's commit",
			start:   noneRecorded,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2"), true), noneRecorded, nil},
			},
		},
		{
			name:    "a pull request event before the implementer completed moves nothing and tells nothing",
			control: "the test of the implementer's completion removed, so the event tells of a completion no row holds",
			start:   heldAt("h1"),
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h3"), true), heldAt("h3"), nil},
			},
		},
		{
			name:    "a pull request event at the implementer's commit moves nothing for a task that stands past implementing",
			control: "the test of where the task stands removed, so the event moves a task at testing on",
			start:   pastImplementing,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2"), true), atPullRequest(pastImplementing, heldPullRequest("h2")), nil},
			},
		},
		{
			name:    "a lingering tree's held completion stays held at its commit, and a pull request at another head is still told",
			control: "the move on a pull request event does not read Lingers; and the notice of another head reads it",
			start:   lingering,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h2"), true), atPullRequest(lingering, heldPullRequest("h2")), nil},
				{pullRequestAt(400, heldPullRequest("h3"), true), with(atPullRequest(lingering, heldPullRequest("h3")), func(s *State) { s.LastEffect = 2 }),
					[]Effect{toldAt(2, "h3")}},
			},
		},
		{
			name:    "the notice of a held completion names the topic of the claim the implementer's step works under, not the step's start claim",
			control: "the notice names the claim the step's start ran under",
			start:   checkerCompleted,
			steps: []step{
				{pullRequestAt(300, heldPullRequest("h3"), true), with(atPullRequest(checkerCompleted, heldPullRequest("h3")), func(s *State) { s.LastEffect = 1 }),
					[]Effect{toldAt(1, "h3")}},
			},
		},
		{
			name:    "a synchronize of a pull request the record holds closed moves nothing at the completion's commit",
			control: "the move on a pull request event does not ask whether the pull request lets an implementation move",
			start:   held(),
			steps: []step{
				{pullRequestAt(300, closedAtCommit, true), atPullRequest(held(), closedAtCommit), nil},
			},
		},
		{
			// LEGION 2026-12-17 23:07Z (INFRA-3570): taken, the completion would move nothing and tell no one,
			// so the refusal is the implementer's next move.
			name:    "the implementer's completion on a pull request merged into another issue's branch is refused and records nothing",
			control: "MergedIntoIssueBase is not read, so a merge into another issue's branch moves the implementation on; or the completion is taken and moves nothing",
			start:   atPullRequest(heldAt("h2"), stacked),
			steps: []step{
				{NewReport(200, implementerReport()), with(atPullRequest(heldAt("h2"), stacked), func(s *State) { s.LastEffect = 1 }),
					[]Effect{refuse(1, 409, "HANDOFF_NO_PULL_REQUEST", "pull request acme/widgets#42 of task a is merged into another issue's branch, "+
						"so this completion cannot move the task; nothing was recorded. Open a pull request of the task's branch to its base and complete again.")}},
			},
		},
	}
}
