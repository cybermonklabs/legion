package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// testingBoundRaceSequences is the testing move's cases of an event that brings what a wait waits for
// before or after its bound told the wait, and of a second bound of the same wait.
func testingBoundRaceSequences() []sequence {
	lintFails := statesHeld("a", "h2", true, []string{"lint", "unit"}, no("lint", "failed"), yes("unit"))
	lintFailed := FailingCheck{Check: "lint", State: "no", Reason: "failed"}
	const lintFailedWords = "these checks do not pass at h2: lint: no (failed)"
	// readAt is the change a read of task a's own pull request brings, answered at at, after the
	// report, at the head the record holds, with the record then holding tested where any is given:
	// a read brings no state, so it decides on the states the record holds when it comes.
	readAt := func(at core.Time, tested ...TestedStates) func(*State) {
		return func(s *State) {
			s.Tasks[0].PullReadAt = at
			if tested != nil {
				s.Tested = tested
			}
		}
	}
	// pushed is the change before a head move: a push of task a's own pull request to h4, which
	// clears the read of its head, with the record then holding tested. The push alone decides
	// nothing, since no read proves the pull request left h2: the head move decides on the states
	// the record holds when it comes.
	pushed := func(tested ...TestedStates) func(*State) {
		return func(s *State) {
			s.PullRequest.Head = "h4"
			s.Tasks[0].PullHead, s.Tasks[0].PullReadAt = "h4", 0
			s.Tested = tested
		}
	}
	// ciEndedAs is what the record holds at h2 once ci's CI job ended there, ci reading state for
	// reason.
	ciEndedAs := func(state, reason string) TestedStates {
		return statesHeld("a", "h2", true, []string{"ci", "unit"}, CheckState{Check: "ci", State: state, Reason: reason, CICase: "unit", Ended: true},
			yes("unit"))
	}
	headMove := func(at core.Time) Event { return NewTesting(at, CauseHeadMove, TestingWait{}) }
	headRead := func(at core.Time) Event { return NewTesting(at, CauseHeadRead, TestingWait{}) }
	ciFailed := FailingCheck{Check: "ci", State: "no", Reason: "failed"}
	const ciFailedWords = "these checks do not pass at h2: ci: no (failed)"
	setReport := step{NewReport(200, r3), setWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForSet, setWords)}}
	lintReport := step{NewReport(200, r3), lintWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks, lintWords, "lint")}}
	headReport := step{NewReport(200, r3), movedTaken, []Effect{readTested(1, waitOf(3)), waitBound(2, waitOf(3)),
		waitTold(3, "tests pass", "h2", WaitsForHead, headWords, "ci")}}
	return []sequence{
		{
			name:    "a second bound of a wait for the set tells nothing",
			control: "tellTestingBoundOnce tells at every bound of the same report",
			start:   statesTesting(noSet),
			steps: []step{
				{NewReport(200, r3), setWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForSet, setWords)}},
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{boundEvent(320, waitOf(3)), boundTold(setWaits, 3), nil},
			},
		},
		{
			name:    "a state event that brings the set before the bound decides the wait for the set, and the bound then tells nothing",
			control: "a state event decides no report that waits for the set, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{stateEvent(300), movedOn(with(setWaits, bringing(allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(setWaits, bringing(allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: bringing(allYes)},
		},
		{
			name:    "a state event that brings the set after the bound told the wait for the set still decides",
			control: "a report whose bound told is decided no more",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{stateEvent(400), movedOn(with(boundTold(setWaits, 3), bringing(allYes)), 400, 4), statesPassed(4, passHandoff)},
			},
			changes: map[int]func(*State){2: bringing(allYes)},
		},
		{
			name:    "a second bound of a wait for a check's state tells nothing",
			control: "tellTestingBoundOnce tells at every bound of the same report",
			start:   statesTesting(lintMissing),
			steps: []step{
				{NewReport(200, r3), lintWaits, []Effect{waitBound(1, waitOf(3)), waitTold(2, "tests pass", "h2", WaitsForChecks, lintWords, "lint")}},
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{boundEvent(320, waitOf(3)), boundTold(lintWaits, 3), nil},
			},
		},
		{
			name:    "a state event that brings the check's state before the bound decides the wait for it, and the bound then tells nothing",
			control: "a state event decides no report that waits for a check, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{stateEvent(300), movedOn(with(lintWaits, bringing(allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(lintWaits, bringing(allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: bringing(allYes)},
		},
		{
			name:    "a state event that brings the check's state after the bound told the wait for it still decides",
			control: "a report whose bound told is decided no more",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{stateEvent(400), returnedTo(with(boundTold(lintWaits, 3), bringing(lintFails)), 400, 2, 4),
					statesReturned(4, 2, passHandoff, lintFailedWords, lintFailed)},
			},
			changes: map[int]func(*State){2: bringing(lintFails)},
		},
		{
			name:    "a second bound of a wait for the read of the head tells nothing",
			control: "tellTestingBoundOnce tells at every bound of the same report",
			start:   movedAway,
			steps: []step{
				{NewReport(200, r3), movedTaken, []Effect{readTested(1, waitOf(3)), waitBound(2, waitOf(3)),
					waitTold(3, "tests pass", "h2", WaitsForHead, headWords, "ci")}},
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{boundEvent(350, waitOf(3)), boundTold(movedTaken, 4), nil},
			},
		},
		{
			name:    "a read answered before the bound decides the wait for the read of the head, and the bound then tells nothing",
			control: "a read decides no report that waits for the head, so the bound tells of the wait; or the bound tells after the task moved back",
			start:   movedAway,
			steps: []step{
				headReport,
				{headRead(300), returnedTo(with(movedTaken, readAt(290)), 300, 2, 4), statesReturned(4, 2, passHandoff, movedWords, ciMovedFailed)},
				{boundEvent(310, waitOf(3)), fired(returnedTo(with(movedTaken, readAt(290)), 300, 2, 4)), nil},
			},
			changes: map[int]func(*State){1: readAt(290)},
		},
		{
			name:    "a read answered after the bound told the wait for the read of the head still decides",
			control: "a report whose bound told is decided no more",
			start:   movedAway,
			steps: []step{
				headReport,
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{headRead(400), returnedTo(with(boundTold(movedTaken, 4), readAt(390)), 400, 2, 5),
					statesReturned(5, 2, passHandoff, movedWords, ciMovedFailed)},
			},
			changes: map[int]func(*State){2: readAt(390)},
		},
		{
			name: "a head move that comes with ci's state at the tested head before the bound decides the wait for the read of the head, " +
				"and the bound then tells nothing",
			control: "a head move decides no report that waits for the head, so the bound tells of the wait; or the bound tells after the " +
				"task moved on",
			start: movedAway,
			steps: []step{
				headReport,
				{headMove(300), movedOn(with(movedTaken, pushed(ciEndedAs(stateYes, ""))), 300, 5),
					append([]Effect{readTested(4, waitOf(3))}, statesPassed(5, passHandoff)...)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(movedTaken, pushed(ciEndedAs(stateYes, ""))), 300, 5)), nil},
			},
			changes: map[int]func(*State){1: pushed(ciEndedAs(stateYes, ""))},
		},
		{
			name:    "a head move that comes with ci's state at the tested head after the bound told the wait for the read of the head still decides",
			control: "a report whose bound told is decided no more; or a head move decides no report",
			start:   movedAway,
			steps: []step{
				headReport,
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{headMove(400), returnedTo(with(boundTold(movedTaken, 4), pushed(ciEndedAs("no", "failed"))), 400, 2, 6),
					append([]Effect{readTested(5, waitOf(3))}, statesReturned(6, 2, passHandoff, ciFailedWords, ciFailed)...)},
			},
			changes: map[int]func(*State){2: pushed(ciEndedAs("no", "failed"))},
		},
		{
			name:    "a state event that brings ci's state before the bound decides the wait for the read of the head, and the bound then tells nothing",
			control: "a state event decides no report that waits for the head, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   movedAway,
			steps: []step{
				headReport,
				{stateEvent(300), movedOn(with(movedTaken, bringing(ciEndedAs(stateYes, ""))), 300, 4), statesPassed(4, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(movedTaken, bringing(ciEndedAs(stateYes, ""))), 300, 4)), nil},
			},
			changes: map[int]func(*State){1: bringing(ciEndedAs(stateYes, ""))},
		},
		{
			name:    "a state event that brings ci's state after the bound told the wait for the read of the head still decides",
			control: "a report whose bound told is decided no more; or a state event decides no report that waits for the head",
			start:   movedAway,
			steps: []step{
				headReport,
				{boundEvent(340, waitOf(3)), boundTold(movedTaken, 4), []Effect{waitTold(4, "tests pass", "h2", WaitsForHead, boundWords+headWords, "ci")}},
				{stateEvent(400), returnedTo(with(boundTold(movedTaken, 4), bringing(ciEndedAs("no", "failed"))), 400, 2, 5),
					statesReturned(5, 2, passHandoff, ciFailedWords, ciFailed)},
			},
			changes: map[int]func(*State){2: bringing(ciEndedAs("no", "failed"))},
		},
		{
			name:    "a head move that comes with the set before the bound decides the wait for the set, and the bound then tells nothing",
			control: "a head move decides no report that waits for the set, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{headMove(300), movedOn(with(setWaits, pushed(allYes)), 300, 4), append([]Effect{readTested(3, waitOf(3))}, statesPassed(4, passHandoff)...)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(setWaits, pushed(allYes)), 300, 4)), nil},
			},
			changes: map[int]func(*State){1: pushed(allYes)},
		},
		{
			name:    "a head move that comes with the set after the bound told the wait for the set still decides",
			control: "a report whose bound told is decided no more; or a head move decides no report",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{headMove(400), movedOn(with(boundTold(setWaits, 3), pushed(allYes)), 400, 5),
					append([]Effect{readTested(4, waitOf(3))}, statesPassed(5, passHandoff)...)},
			},
			changes: map[int]func(*State){2: pushed(allYes)},
		},
		{
			name:    "a read that comes with the set before the bound decides the wait for the set, and the bound then tells nothing",
			control: "a read decides no report that waits for the set, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{headRead(300), movedOn(with(setWaits, readAt(290, allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(setWaits, readAt(290, allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: readAt(290, allYes)},
		},
		{
			name:    "a read that comes with the set after the bound told the wait for the set still decides",
			control: "a report whose bound told is decided no more; or a read decides no report",
			start:   statesTesting(noSet),
			steps: []step{
				setReport,
				{boundEvent(310, waitOf(3)), boundTold(setWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForSet, boundWords+setWords)}},
				{headRead(400), movedOn(with(boundTold(setWaits, 3), readAt(390, allYes)), 400, 4), statesPassed(4, passHandoff)},
			},
			changes: map[int]func(*State){2: readAt(390, allYes)},
		},
		{
			name:    "a head move that comes with the check's state before the bound decides the wait for it, and the bound then tells nothing",
			control: "a head move decides no report that waits for a check, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{headMove(300), movedOn(with(lintWaits, pushed(allYes)), 300, 4), append([]Effect{readTested(3, waitOf(3))}, statesPassed(4, passHandoff)...)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(lintWaits, pushed(allYes)), 300, 4)), nil},
			},
			changes: map[int]func(*State){1: pushed(allYes)},
		},
		{
			name:    "a head move that comes with the check's state after the bound told the wait for it still decides",
			control: "a report whose bound told is decided no more; or a head move decides no report",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{headMove(400), returnedTo(with(boundTold(lintWaits, 3), pushed(lintFails)), 400, 2, 5),
					append([]Effect{readTested(4, waitOf(3))}, statesReturned(5, 2, passHandoff, lintFailedWords, lintFailed)...)},
			},
			changes: map[int]func(*State){2: pushed(lintFails)},
		},
		{
			name:    "a read that comes with the check's state before the bound decides the wait for it, and the bound then tells nothing",
			control: "a read decides no report that waits for a check, so the bound tells of the wait; or the bound tells after the task moved on",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{headRead(300), movedOn(with(lintWaits, readAt(290, allYes)), 300, 3), statesPassed(3, passHandoff)},
				{boundEvent(310, waitOf(3)), fired(movedOn(with(lintWaits, readAt(290, allYes)), 300, 3)), nil},
			},
			changes: map[int]func(*State){1: readAt(290, allYes)},
		},
		{
			name:    "a read that comes with the check's state after the bound told the wait for it still decides",
			control: "a report whose bound told is decided no more; or a read decides no report",
			start:   statesTesting(lintMissing),
			steps: []step{
				lintReport,
				{boundEvent(310, waitOf(3)), boundTold(lintWaits, 3), []Effect{waitTold(3, "tests pass", "h2", WaitsForChecks, boundWords+lintWords, "lint")}},
				{headRead(400), returnedTo(with(boundTold(lintWaits, 3), readAt(390, lintFails)), 400, 2, 4),
					statesReturned(4, 2, passHandoff, lintFailedWords, lintFailed)},
			},
			changes: map[int]func(*State){2: readAt(390, lintFails)},
		},
	}
}
