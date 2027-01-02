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

const (
	// moveLasts leaves a Job of half an hour the time for the last line.
	moveLasts  = 27 * time.Minute
	beforeAnew = 10 * time.Second
	lastLook   = 5 * time.Second
)

var (
	errTimeIsOver = fmt.Errorf("the %v that this command takes at most are over", moveLasts)
	errStopped    = errors.New("the command was ended from outside")
)

// moveStores is what a move reads and writes, over connections that close ends. Ask says what the servers show beside it.
type moveStores struct {
	notes             rolemove.Notes
	listener, service rolemove.Side
	ask               func(ctx context.Context) movecheck.Found
	close             func()
}

// moveReach is how the command gets to the servers. No connection that open makes comes back after a loss: it says lost then.
type moveReach struct {
	builds func(ctx context.Context, sets ...[]movecheck.Server) []movecheck.Build
	open   func(ctx context.Context, call moveCall, lost func(error)) (moveStores, error)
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
	rolemove.EndHolderLost:   resultUnfinished,
	rolemove.EndUnanswered:   resultBlocked,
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
	resultBlocked:      "Do what the lines above say, and start the same call again.",
	resultSuperseded:   "Another mover or a person wrote the group's record. Look at --status, and let the other one go on.",
	resultThreeStops:   "Take the cause away, and start the same call again.",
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
		call, err = call.withSettings(environ)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s %s: %v\n", name, moveGroup, err)
		return p.ends(call, resultBadCall, unknownStanding)
	}
	p.dispatch(call.dispatch)
	if call.isStatus {
		return call.status(ctx, p, reach, stderr)
	}
	ctx, end := context.WithTimeoutCause(ctx, moveLasts, errTimeIsOver)
	defer end()
	var known rolemove.State
	for isFirst := true; ; isFirst = false {
		result, now, anew := call.start(ctx, p, reach, isFirst, &known)
		if anew == nil {
			return p.ends(call, result, now)
		}
		if ctx.Err() == nil {
			p.say("This start ends: %v. The next one comes in %v, over new connections, and goes on as a second call would.", anew, beforeAnew)
			select {
			case <-time.After(beforeAnew):
			case <-ctx.Done():
			}
		}
		if ctx.Err() != nil {
			why := context.Cause(ctx)
			if !errors.Is(why, errTimeIsOver) {
				why = errStopped
			}
			p.say("It ends here: %v. %s", why, stopEnds)
			return p.ends(call, resultUnfinished, now)
		}
	}
}

func (c moveCall) status(ctx context.Context, p *movePrinter, reach moveReach, stderr io.Writer) int {
	p.servers(reach.builds(ctx, c.log, c.own), len(c.own) > 0)
	stores, err := reach.open(ctx, c, func(error) {})
	if err != nil {
		fmt.Fprintf(stderr, "%s %s: no connection to the stores: %v\n", name, moveGroup, err)
		return p.ends(c, resultUnfinished, unknownStanding)
	}
	defer stores.close()
	notes, sides := stores.read(ctx, c.group)
	status := rolemove.StatusOf(c.group, notes, sides)
	p.showStatus(status)
	result := resultStatus
	if len(status.Unread) > 0 || lacksAnswer(status) {
		result.code = resultUnfinished.code
	}
	return p.ends(c, result, standingOf(c.group, notes, false))
}

func lacksAnswer(s rolemove.Status) bool {
	return slices.ContainsFunc(s.Stores[:], func(s rolemove.StoreStatus) bool { return s.Said == roles.GroupUnread })
}

// start is one run over connections of its own. An error says why the next start goes on.
func (c moveCall) start(ctx context.Context, p *movePrinter, reach moveReach, isFirst bool, known *rolemove.State) (moveResult, standing, error) {
	p.servers(reach.builds(ctx, c.log, c.own), len(c.own) > 0)
	ctx, lost := context.WithCancelCause(ctx)
	defer lost(nil)
	stores, err := reach.open(ctx, c, lost)
	if err != nil {
		return resultUnfinished, unknownStanding, fmt.Errorf("no connection to the stores: %w", err)
	}
	defer stores.close()
	records := &lastNotes{Notes: stores.notes}
	stores.notes = records
	m := &move{moveCall: c, moveStores: stores, movePrinter: p, isFirst: isFirst, records: records, known: known}
	result, anew := m.run(ctx)
	if c.goal == rolelease.SideListener && result == resultBlocked {
		m.printUnreadable(ctx)
	}
	if result == resultBlocked && hasTwoLists(records.last.Small) {
		p.say("Only a person can say which list of the small group is right. Write that one: %s --group small --side <the side that served the group last> --roles <its roles>.", changeGroup)
	}
	last, end := context.WithTimeout(context.WithoutCancel(ctx), lastLook)
	defer end()
	notes := m.notes.Read(last)
	if result == resultBlocked || result == resultThreeStops || result == resultNotConfirmed {
		p.say("%s", whereabouts(c.group, notes, c.firstGone))
	}
	return result, standingOf(c.group, notes, c.firstGone), anew
}

type move struct {
	moveCall
	moveStores
	*movePrinter
	records   *lastNotes
	known     *rolemove.State
	isFirst   bool
	isSilence bool
}

// lastNotes keeps the last reading of the groups' records, whoever asked for it, and the time when it had come.
type lastNotes struct {
	rolemove.Notes
	last rolemove.NotesRead
	at   time.Time
}

func (n *lastNotes) Read(ctx context.Context) rolemove.NotesRead {
	n.last, n.at = n.Notes.Read(ctx), time.Now()
	return n.last
}

func (m *move) state() rolemove.State {
	return rolemove.State{
		Group: m.group, Goal: m.goal, FirstGone: m.firstGone, Key: m.key, Leave: m.leave, CleanAt: m.known.CleanAt, CleanOf: m.known.CleanOf,
	}
}

// read asks for the groups' records, and then for what both sides hold by them.
func (s moveStores) read(ctx context.Context, group string) (rolemove.NotesRead, [2]rolemove.SideRead) {
	notes := s.notes.Read(ctx)
	request := rolemove.RequestOf(group, notes)
	var sides [2]rolemove.SideRead
	var reads sync.WaitGroup
	for i, side := range []rolemove.Side{s.listener, s.service} {
		reads.Go(func() { sides[i] = side.Read(ctx, request) })
	}
	reads.Wait()
	return notes, sides
}

// run ends with an error where new connections can help. A server that starts again gives no answer for a moment, so from the
// second start on a missing answer is such an end. On the first one a person hears of it at once.
func (m *move) run(ctx context.Context) (moveResult, error) {
	m.say("The group %s goes to %s.", groupWord(m.group), sideWord(m.goal))
	notes, sides := m.read(ctx, m.group)
	status := rolemove.StatusOf(m.group, notes, sides)
	m.showStatus(status)
	now := standingOf(m.group, notes, m.firstGone)
	if missing := m.unconfirmed(); len(missing) > 0 && now.side != string(m.goal) {
		if lacksAnswer(status) && (!m.isFirst || ctx.Err() != nil) {
			return resultUnfinished, errors.New("the groups' records gave no answer")
		}
		m.list("The move does not start:", missing)
		return resultNotConfirmed, nil
	}
	if why := m.before(ctx, now, notes, sides); len(why) > 0 && ctx.Err() == nil {
		m.list("The move does not start:", why)
		if m.isSilence && !m.isFirst {
			return resultUnfinished, errors.New("servers gave no answer")
		}
		return resultBlocked, nil
	}
	mover := rolemove.Mover{
		Notes: m.notes, Listener: m.listener, Service: m.service, State: m.state(), Report: m.report,
		Check: func(ctx context.Context) []string { return m.check(ctx, m.movePrinter.own.StartedAt.IsZero()) },
	}
	last, err := mover.Run(ctx)
	*m.known = last.State
	isUnanswered := last.End == rolemove.EndUnanswered || last.End == rolemove.EndBlocked && m.isSilence
	switch {
	case err != nil, isUnanswered && ctx.Err() != nil:
		return resultUnfinished, fmt.Errorf("a connection was lost: %w", context.Cause(ctx))
	case last.End == rolemove.EndHolderLost, isUnanswered && !m.isFirst:
		return resultUnfinished, errors.New(last.Cause)
	}
	if last.Cause != "" {
		m.say("It ends here: %s.", last.Cause)
	}
	switch {
	case last.End == rolemove.EndBlocked && m.firstGone && hasAnswered(recordsOf(m.group, m.records.last)[0]):
		m.next = "Start the call without --first-store-gone."
		return resultBlocked, nil
	case last.End != rolemove.EndDone:
		return resultOf[last.End], nil
	case rolelease.Side(last.State.Own.Side) != m.goal:
		m.say("No move is open any more, and the group stays with %s: none begins while the store %s is gone.", sideWord(rolelease.Side(last.State.Own.Side)), bus.RoleGroupsBucket)
		m.next = "Make that store again, and start the call without --first-store-gone."
		return resultBlocked, nil
	case !m.hasWritten:
		return resultAlready, nil
	}
	return resultMoved, nil
}

// check asks what stands in the way. A role of Legion keeps only a fresh move from its start, and not one that is open. Another
// run can have taken the group back since the first reading, so a confirmation that is missing counts here too.
func (m *move) check(ctx context.Context, isFresh bool) []string {
	found := m.ask(ctx)
	why, forAPerson := movecheck.Obstacles(found), m.unconfirmed()
	if m.group == bus.RoleGroupSmall && isFresh {
		forAPerson = append(forAPerson, movecheck.LegionRoles(rolemove.RequestOf(m.group, m.records.last).Small)...)
	}
	m.isSilence = len(why) > 0 && len(forAPerson) == 0 && movecheck.OnlySilence(found)
	return append(why, forAPerson...)
}

// before is what the servers show against a move that is about to begin, with everything else that keeps it from that, so that
// a person hears all of it at once. A group that another mover has stopped, or whose records leave open who serves it, is the
// steps' to judge, and they ask the same before they begin. On the way back the same answers are only a warning.
func (m *move) before(ctx context.Context, now standing, notes rolemove.NotesRead, sides [2]rolemove.SideRead) []string {
	if m.firstGone || now.side == string(m.goal) || now.side == string(roles.GroupMoving) {
		return nil
	}
	if m.goal == rolelease.SideListener {
		if doubts := movecheck.Doubts(m.ask(ctx)); len(doubts) > 0 {
			m.list("This does not keep the group from going back, but know it:", doubts)
		}
		return nil
	}
	if m.isFirst {
		m.list("The servers show none of these conditions. Whoever starts the move answers for them:", unseenConditions)
	}
	if now == unknownStanding {
		return nil
	}
	why := m.check(ctx, now.unfinished == wordNo)
	if len(why) == 0 {
		return nil
	}
	return append(why, rolemove.Hindrances(m.state(), rolemove.Input{
		Now: time.Now(), Notes: &notes, NotesAt: m.records.at, Sides: [2]*rolemove.SideRead{&sides[0], &sides[1]},
	})...)
}

// printUnreadable prints the file for --leave, if the role service's side has a copy that no server can read and that the
// person does not leave behind yet. If another server can still have such a copy, it names that one in place of the file.
func (m *move) printUnreadable(ctx context.Context) {
	unread := m.service.Read(ctx, rolemove.RequestOf(m.group, m.notes.Read(ctx))).Unreadable
	var alone []string
	for _, u := range unread {
		if u.LeaderAlone && !u.Ended {
			alone = append(alone, fmt.Sprintf("%s: the copy %s for the role %s, which is the message %q of the sender %q", u.Store, u.StoredID, u.Role.Key(), u.ID, senderOf(u)))
		}
	}
	if len(alone) > 0 {
		m.list("The leader of a stream of role mail cannot read these copies, and another server can still have them. So nobody may leave them behind, and the group stays at the role service until a leader can read them:", alone)
		return
	}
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
