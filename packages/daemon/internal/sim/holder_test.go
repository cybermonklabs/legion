package sim

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The simulator names what a holder of one of the cap's slots is doing with it in the daemon's
// own words, so that a reading of a run and a reading of the deployment say the same thing of
// the same holder: for the facts of one holder, the simulator's state and the moment it entered
// it are the daemon's own (record.HolderStateOf), row by row, precedence and times alike.
//
// Two of the facts the daemon reads are facts no recorded window holds, so the simulator reads
// neither and the rows below hold its state to the rule of R6's text instead: a start of one of
// the holder's roles on its way, which the daemon reads as `working` from the outbox and the
// claims (record.HolderFacts.Starting and PendingTasks), and a claim nothing will wake
// (`claim_stopped` in the issue's `why`, record.HolderFacts.Stranded), which it reads as
// `stopped` beside a held phase. The simulator reads `working` from the work under way and
// `stopped` from the hold alone. The states of a whole run are read through the idle signal,
// whose share is the share of the holders standing at `idle`
// (TestASignalOverItsLimitHoldsAStartBelowP0).
func TestTheSimulatorsHolderStatesAreTheDaemonsWords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		facts holderFacts
		state record.HolderState
		since string
	}{
		{
			name:  "a holder running work is working, from the moment its work began",
			facts: holderFacts{took: at(t, "09:00"), working: at(t, "10:00")},
			state: record.HolderWorking, since: "10:00",
		},
		{
			name:  "work under way stands before a wait on another issue",
			facts: holderFacts{took: at(t, "09:00"), working: at(t, "10:00"), issue: at(t, "09:30")},
			state: record.HolderWorking, since: "10:00",
		},
		{
			name:  "a held holder is stopped, from the start of its hold",
			facts: holderFacts{took: at(t, "09:00"), held: at(t, "10:00")},
			state: record.HolderStopped, since: "10:00",
		},
		{
			name:  "a hold stands before a wait on a person",
			facts: holderFacts{took: at(t, "09:00"), held: at(t, "10:00"), person: at(t, "09:30")},
			state: record.HolderStopped, since: "10:00",
		},
		{
			name:  "a holder waiting on a person is person, from the start of that wait",
			facts: holderFacts{took: at(t, "09:00"), person: at(t, "10:00")},
			state: record.HolderPerson, since: "10:00",
		},
		{
			name:  "a wait on a person stands before a wait on another issue",
			facts: holderFacts{took: at(t, "09:00"), person: at(t, "10:00"), issue: at(t, "09:30")},
			state: record.HolderPerson, since: "10:00",
		},
		{
			name:  "a holder waiting on another issue is issue, from the start of that wait",
			facts: holderFacts{took: at(t, "09:00"), issue: at(t, "10:00")},
			state: record.HolderIssue, since: "10:00",
		},
		{
			name:  "a holder with no work and no wait is idle, from when it took its slot",
			facts: holderFacts{took: at(t, "09:00")},
			state: record.HolderIdle, since: "09:00",
		},
		{
			name:  "an idle holder that has worked is dated from the end of its last work",
			facts: holderFacts{took: at(t, "09:00"), ended: at(t, "11:00")},
			state: record.HolderIdle, since: "11:00",
		},
		{
			name:  "work that ended before this slot was taken is no idle time of this slot",
			facts: holderFacts{took: at(t, "11:00"), ended: at(t, "09:00")},
			state: record.HolderIdle, since: "11:00",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state, since := row.facts.state()
			if state != row.state || !since.Equal(at(t, row.since)) {
				t.Errorf("the simulator reads %s at %s; want %s at %s", state, clock(since), row.state, row.since)
			}
			daemon, daemonSince := record.HolderStateOf(daemonFacts(row.facts))
			if state != daemon {
				t.Errorf("the simulator reads %s and the daemon reads %s", state, daemon)
			}
			if daemonSince == nil || !since.Equal(*daemonSince) {
				t.Errorf("the simulator dates it from %s and the daemon from %s", clock(since), daemonTime(daemonSince))
			}
		})
	}
}

// daemonFacts is one holder's facts as the daemon reads them (record.HolderFacts): the work
// under way is the turn of a role, the hold is the issue standing at the phase held, and the
// idle time is the later of the slot's own moment and the end of the holder's last turn.
func daemonFacts(facts holderFacts) record.HolderFacts {
	daemon := record.HolderFacts{AdmittedAt: facts.took}
	if !facts.working.IsZero() {
		daemon.InTurn = []time.Time{facts.working}
	}
	if !facts.held.IsZero() {
		daemon.Issue.Phase = phase.Held
		daemon.HeldSince = record.KnownTime(facts.held)
	}
	if !facts.person.IsZero() {
		daemon.Person, daemon.PersonSince = true, record.KnownTime(facts.person)
	}
	if !facts.issue.IsZero() {
		daemon.WaitsOnIssue, daemon.WaitSince = true, record.KnownTime(facts.issue)
	}
	daemon.LastTurnEnd = record.KnownTime(facts.ended)
	return daemon
}

// daemonTime is a moment the daemon's reading gives, as a failure message reads it.
func daemonTime(at *time.Time) string {
	if at == nil {
		return "no moment"
	}
	return clock(*at)
}
