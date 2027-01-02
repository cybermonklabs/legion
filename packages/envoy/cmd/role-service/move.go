package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

const moveGroup = "move"

// lastLook bounds the reading for the last line, which also a run that is ended from outside prints.
const lastLook = 5 * time.Second

// moveStores is what a move reads and writes, over connections that close ends. Ask says what the servers show beside it.
type moveStores struct {
	notes             rolemove.Notes
	listener, service rolemove.Side
	ask               func(ctx context.Context) movecheck.Found
	close             func()
}

// moveReach is how the command gets to the servers. Without open it has no way to the stores of the two sides.
type moveReach struct {
	builds func(ctx context.Context, sets ...[]movecheck.Server) []movecheck.Build
	open   func(ctx context.Context, call moveCall) (moveStores, error)
}

// moveResult is how a call ended. Its word stands in the last line, and its code is the exit code of the program.
type moveResult struct {
	word string
	code int
}

var (
	resultMoved        = moveResult{"moved", 0}
	resultAlready      = moveResult{"already", 0}
	resultStatus       = moveResult{"status", 0}
	resultUnfinished   = moveResult{"unfinished", 1}
	resultBadCall      = moveResult{"bad_call", 2}
	resultNotConfirmed = moveResult{"not_confirmed", 3}
	resultBlocked      = moveResult{"blocked", 4}
	resultSuperseded   = moveResult{"superseded", 5}
	resultThreeStops   = moveResult{"three_stops", 6}
	resultOperator     = moveResult{"operator", 7}
	resultLaterRelease = moveResult{"later_release", 8}
)

var resultOf = map[rolemove.EndReason]moveResult{
	rolemove.EndDone:         resultMoved,
	rolemove.EndHolderLost:   resultUnfinished,
	rolemove.EndBlocked:      resultBlocked,
	rolemove.EndSuperseded:   resultSuperseded,
	rolemove.EndStops:        resultThreeStops,
	rolemove.EndOperator:     resultOperator,
	rolemove.EndLaterRelease: resultLaterRelease,
}

// nextStep says what a person does after each end that leaves something to do.
var nextStep = map[moveResult]string{
	resultUnfinished:   "Start the same call again: it goes on from there.",
	resultNotConfirmed: "Check each condition on this stack, and add its argument.",
	resultBlocked:      "Nothing is stopped. Do what the lines above say, and start the same call again.",
	resultSuperseded:   "Another mover or a person wrote the group's record. Look at --status, and let the other one go on.",
	resultThreeStops:   "The group stays where it was. Take the cause away, and start the same call again.",
	resultOperator:     "Write the group's record with change-group --side, by the side that served last.",
	resultLaterRelease: "Use the command of a later release.",
}

func runMove(ctx context.Context, args, environ []string, stdout, stderr io.Writer, reach moveReach) int {
	p := &movePrinter{out: stdout}
	call, err := readMoveArguments(args, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err == nil {
		if missing := call.unconfirmed(); len(missing) > 0 {
			p.list("The move does not start:", missing)
			return p.ends(call, resultNotConfirmed, unknownStanding)
		}
		call, err = call.withSettings(environ)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s %s: %v\n", name, moveGroup, err)
		return p.ends(call, resultBadCall, unknownStanding)
	}
	if reach.open == nil {
		p.say("This release has no way to the stores of the two sides, so it moves no group.")
		return p.ends(call, resultLaterRelease, unknownStanding)
	}
	p.servers(reach.builds(ctx, call.log, call.own), len(call.own) > 0)
	stores, err := reach.open(ctx, call)
	if err != nil {
		fmt.Fprintf(stderr, "%s %s: no connection to the stores, and nothing is written: %v\n", name, moveGroup, err)
		return p.ends(call, resultUnfinished, unknownStanding)
	}
	defer stores.close()
	m := move{moveCall: call, moveStores: stores, movePrinter: p}
	if call.isStatus {
		return m.status(ctx)
	}
	result := m.run(ctx)
	last, stop := context.WithTimeout(context.WithoutCancel(ctx), lastLook)
	defer stop()
	if call.goal == rolelease.SideListener && result.code != 0 {
		m.printUnreadable(last)
	}
	return p.ends(call, result, standingOf(rolemove.StatusOf(call.group, m.notes.Read(last), [2]rolemove.SideRead{}), call.firstGone))
}

type move struct {
	moveCall
	moveStores
	*movePrinter
}

func (m move) state() rolemove.State {
	return rolemove.State{Group: m.group, Goal: m.goal, FirstGone: m.firstGone, Key: m.key, Leave: m.leave}
}

// read asks for the groups' records, and then for what both sides hold by them.
func (m move) read(ctx context.Context) (rolemove.NotesRead, [2]rolemove.SideRead) {
	notes := m.notes.Read(ctx)
	request := rolemove.RequestOf(m.group, notes)
	var sides [2]rolemove.SideRead
	var reads sync.WaitGroup
	for i, side := range []rolemove.Side{m.listener, m.service} {
		reads.Go(func() { sides[i] = side.Read(ctx, request) })
	}
	reads.Wait()
	return notes, sides
}

func (m move) status(ctx context.Context) int {
	notes, sides := m.read(ctx)
	status := rolemove.StatusOf(m.group, notes, sides)
	m.showStatus(status)
	result := resultStatus
	if len(status.Unread) > 0 || slices.ContainsFunc(status.Stores[:], func(s rolemove.StoreStatus) bool { return s.Said == roles.GroupUnread }) {
		result.code = resultUnfinished.code
	}
	return m.ends(m.moveCall, result, standingOf(status, false))
}

func (m move) run(ctx context.Context) moveResult {
	m.say("The group %s goes to %s.", groupWord(m.group), sideWord(m.goal))
	notes, sides := m.read(ctx)
	status := rolemove.StatusOf(m.group, notes, sides)
	m.showStatus(status)
	if why := m.before(ctx, standingOf(status, m.firstGone), notes, sides); len(why) > 0 {
		m.list("The move does not start:", why)
		return resultBlocked
	}
	mover := rolemove.Mover{
		Notes: m.notes, Listener: m.listener, Service: m.service, State: m.state(), Report: m.report,
		Check: func(ctx context.Context) []string { return movecheck.Obstacles(m.ask(ctx)) },
	}
	last, err := mover.Run(ctx)
	switch {
	case err != nil:
		m.say("This run was ended from outside. If the group is stopped, a replica of the role service lets its old side go on.")
		return resultUnfinished
	case last.End == rolemove.EndDone && !m.hasWritten:
		return resultAlready
	case last.Cause != "":
		m.say("It ends here: %s.", last.Cause)
	}
	return resultOf[last.End]
}

// before is what the servers show against a move that is about to begin, with everything else that keeps it from that, so that
// a person hears all of it at once. A group that another mover has stopped, or whose records are at fault, is the steps' to
// judge first. On the way back the same answers are only a warning.
func (m move) before(ctx context.Context, now standing, notes rolemove.NotesRead, sides [2]rolemove.SideRead) []string {
	if m.firstGone || now.side != otherSide(m.goal) {
		return nil
	}
	if m.goal == rolelease.SideListener {
		if doubts := movecheck.Doubts(m.ask(ctx)); len(doubts) > 0 {
			m.list("This does not keep the group from going back, but know it:", doubts)
		}
		return nil
	}
	m.list("The servers show none of these conditions. Whoever starts the move answers for them:", unseenConditions)
	why := movecheck.Obstacles(m.ask(ctx))
	if m.group == bus.RoleGroupSmall && now.unfinished == wordNo {
		why = append(why, movecheck.LegionRoles(rolemove.RequestOf(m.group, notes).Small)...)
	}
	if len(why) == 0 {
		return nil
	}
	return append(why, rolemove.Hindrances(m.state(), rolemove.Input{Now: time.Now(), Notes: &notes, Sides: [2]*rolemove.SideRead{&sides[0], &sides[1]}})...)
}

// printUnreadable prints the file for --leave, if the role service's side has a copy that no server can read and that the
// person does not leave behind yet.
func (m move) printUnreadable(ctx context.Context) {
	_, sides := m.read(ctx)
	unread := sides[1].Unreadable
	if !slices.ContainsFunc(unread, func(u rolemove.Unreadable) bool { return !slices.Contains(m.leave, u.StoredID) }) {
		return
	}
	var copies []leaveCopy
	for _, u := range unread {
		copies = append(copies, leaveCopy{Copy: u.StoredID, Role: u.Role.Key(), Message: u.ID, Sender: senderOf(u)})
	}
	text, _ := json.Marshal(m.newLeaveFile(copies))
	m.say("No server can read %d messages that still wait at the role service. They keep the group there, unless you leave them behind: then nobody gets them, and each known sender hears so. To do that, save the next line as a file, and start the same call with --leave=<that file>.", len(unread))
	fmt.Fprintf(m.out, "%s\n", text)
	m.say("The line above is the whole file.")
}

func senderOf(u rolemove.Unreadable) string {
	if u.From == "" {
		return nobodyKnowsTheSender
	}
	return u.From
}
