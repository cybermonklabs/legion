package sim

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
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

// A kept link classifies a gap holder as issue without holding its next phase. Actual work,
// the holder's own hold and an explicit person wait still take precedence over that link.
func TestAKeptLinkPreservesHolderStatePrecedence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		readAt   string
		person   bool
		holdFrom string
		state    record.HolderState
		since    string
	}{
		{
			name: "active work before the gap", readAt: "10:45",
			state: record.HolderWorking, since: "10:00",
		},
		{
			name: "a gap with an unfinished link", readAt: "11:30",
			state: record.HolderIssue, since: "10:30",
		},
		{
			name: "active work after the gap", readAt: "13:15",
			state: record.HolderWorking, since: "13:00",
		},
		{
			name: "an own hold before the link", readAt: "11:30", holdFrom: "11:15",
			state: record.HolderStopped, since: "11:15",
		},
		{
			name: "a person wait before the link", readAt: "11:30", person: true,
			state: record.HolderPerson, since: "11:00",
		},
		{
			name: "an own hold before a person wait", readAt: "11:30", person: true, holdFrom: "11:15",
			state: record.HolderStopped, since: "11:15",
		},
		{
			name: "active work before an own hold", readAt: "10:45", holdFrom: "10:30",
			state: record.HolderWorking, since: "10:00",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pieces := []window.WorkSegment{work(t, phase.Planning, "10:00", "11:00")}
			if row.person {
				pieces = append(pieces, work(t, phase.AwaitingPerson, "11:00", "12:00"))
			}
			pieces = append(pieces, work(t, phase.Implementing, "13:00", "16:00"))
			holder := fixtureIssue(t, "ACME-1", "10:00", pieces...)
			holder.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:30")}}
			if row.holdFrom != "" {
				heldPhase := phase.Planning
				if row.person {
					heldPhase = phase.AwaitingPerson
				}
				holder.Holds = []window.HoldSpan{{
					Start: at(t, row.holdFrom), End: at(t, "14:00"),
					From: string(heldPhase), EndedBy: "released",
				}}
			}
			w := fixtureWindow(t, 1, holder, fixtureIssue(t, "ACME-9", "09:00"))
			w.To = at(t, row.readAt).Add(time.Minute)
			w.TickInterval = window.Duration(15 * time.Minute)
			r, err := prepare(w, Options{Admission: "legion-v19.57.3", Merge: "recorded", Priority: "rank", Seed: 1})
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			r.loop()
			if !r.now.Equal(at(t, row.readAt)) {
				t.Fatalf("run stopped at %s; want to read its holder at %s", clock(r.now), row.readAt)
			}
			iss := r.issues[holder.Key]
			if !iss.slot {
				t.Fatal("the issue gave back its slot through a kept link")
			}
			state, since := r.holderFacts(iss).state()
			if state != row.state || !since.Equal(at(t, row.since)) {
				t.Errorf("holder reads %s at %s; want %s at %s", state, clock(since), row.state, row.since)
			}
		})
	}
}

// acceptedParentWindow is the window of the tests of a holder whose accepted parent holds its
// start: the tree ACME-1; its member ACME-2, which the record moves into retro at 09:30 and to
// done at 12:15, and of which the run runs no work; and ACME-2's child ACME-3, whose architect
// works at admitted from 09:00 to 09:30 and whose hour of planning falls due at 10:00, an hour
// into its work as the record shows it. ACME-3 takes its slot at 09:00, stands at admitted under
// its accepted parent from 09:30, and starts its planning when the parent leaves retro at 12:15
// (TestNativeAcceptedAncestorsHoldOnlyAdmittedDescendants, "after architect").
func acceptedParentWindow(t *testing.T) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Gates = openedGate(t, "09:00")
	parent := fixtureIssue(t, "ACME-2", "09:00")
	parent.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
	parent.Timeline.Entries = entered(t, root.Key, "09:00")
	parent.Timeline.Moves = []window.PhaseMove{
		{At: at(t, "09:30"), To: string(phase.Retro)},
		{At: at(t, "12:15"), From: string(phase.Retro), To: string(phase.Done)},
	}
	child := fixtureIssue(t, "ACME-3", "09:00", work(t, phase.Admitted, "09:00", "09:30"),
		work(t, phase.Planning, "10:00", "11:00"))
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "09:00")}}
	child.Timeline.Entries = entered(t, root.Key, "09:00")
	return fixtureWindow(t, 3, root, parent, child)
}

// An accepted ancestor holds an admitted holder's first worker start and stops nothing of the
// holder: the daemon holds such an issue in its line (record.HeldUnderAccepted) and reads no
// hold of it as a holder (record.HolderStateOf). So under a built-in rule ACME-3 is working
// through its architect's turn from 09:00, idle from that turn's end at 09:30 while its planning
// waits for its parent's retro, and working again from 12:15, when the parent leaves retro and
// the planning starts. A hold of its own from 10:30 still stops it. A caller's own rule reads no
// acceptance and holds the planning through the parent's recorded hold from 09:45 instead, and
// that inherited hold reads stopped (WaitHeld, run.waitingOn).
func TestAHolderUnderAnAcceptedAncestorIsIdleWhileItsStartWaits(t *testing.T) {
	t.Parallel()
	builtIn := []string{"legion-v19.57.3", "main"}
	for _, row := range []struct {
		name       string
		admissions []string
		readAt     string
		ownHold    bool
		parentHold bool
		held       bool
		state      record.HolderState
		since      string
	}{
		{
			name: "the architect's turn", admissions: builtIn, readAt: "09:15",
			state: record.HolderWorking, since: "09:00",
		},
		{
			name: "the planning waits for the accepted parent", admissions: builtIn, readAt: "12:00",
			held: true, state: record.HolderIdle, since: "09:30",
		},
		{
			name: "the planning after the parent leaves retro", admissions: builtIn, readAt: "12:30",
			state: record.HolderWorking, since: "12:15",
		},
		{
			name: "an own hold under the accepted parent", admissions: builtIn, readAt: "10:45", ownHold: true,
			held: true, state: record.HolderStopped, since: "10:30",
		},
		{
			name: "the parent's hold under a caller's own rule", admissions: []string{"test-cap+cap=3"},
			readAt: "10:45", parentHold: true, held: true, state: record.HolderStopped, since: "09:45",
		},
	} {
		for _, admission := range row.admissions {
			t.Run(row.name+"/"+admission, func(t *testing.T) {
				t.Parallel()
				w := acceptedParentWindow(t)
				if row.ownHold {
					w.Issues["ACME-3"].Holds = []window.HoldSpan{{Start: at(t, "10:30"), End: at(t, "11:30"),
						From: string(phase.Planning), Role: "planner", EndedBy: "released"}}
				}
				if row.parentHold {
					w.Issues["ACME-2"].Holds = []window.HoldSpan{{Start: at(t, "09:45"), End: at(t, "11:00"),
						From: string(phase.Retro), EndedBy: "released"}}
				}
				w.To = at(t, row.readAt).Add(time.Minute)
				w.TickInterval = window.Duration(15 * time.Minute)
				r, err := prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				if err != nil {
					t.Fatalf("prepare: %v", err)
				}
				r.loop()
				if !r.now.Equal(at(t, row.readAt)) {
					t.Fatalf("run stopped at %s; want to read its holder at %s", clock(r.now), row.readAt)
				}
				iss := r.issues["ACME-3"]
				if !iss.slot {
					t.Fatal("ACME-3 holds no slot")
				}
				if held := r.due(iss) && !r.startable(iss); held != row.held {
					t.Errorf("ACME-3's due planning start is held: %t; want %t", held, row.held)
				}
				state, since := r.holderFacts(iss).state()
				if state != row.state || !since.Equal(at(t, row.since)) {
					t.Errorf("holder reads %s at %s; want %s at %s", state, clock(since), row.state, row.since)
				}
			})
		}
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
