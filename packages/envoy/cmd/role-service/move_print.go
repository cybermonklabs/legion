package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

// unseenConditions are what has to hold beside the confirmations, each with the way to look. MOVE.md names the same ones in this
// order, for a person who has not started the command yet.
var unseenConditions = []string{
	"No rollout of a listener, of the role service or of Dispatch runs, and none starts while the group moves. Look at their deployments",
	"Where the stack has a Dispatch, it sends its role messages to the role service, and writes none into the log itself. Look for DISPATCH_ROLE_DELIVERY=service on its deployment",
	"Each replica of the role service, each listener and each Dispatch runs a release that passes over the records of a move in the stores. Look at their images",
	"The listener that hands mailbox copies to today's clients runs: it writes the header Envoy-Role-Copy. Look at its image",
	"On a production stack each NATS server writes a message to its disk before it confirms it. Look for sync_interval: always in its configuration",
	"On a stack with two sets of servers each listener knows what to do with a stop mark when the groups' records are gone. Look at their images",
	"Where the stack has a Dispatch, the auth service knows its address (BROKER_PROJECT_ACCESS_URL), so that a session that loses a project loses its roles there. A move can go without it",
}

const (
	wordYes     = "yes"
	wordNo      = "no"
	wordUnknown = "unknown"
)

// standing is how the group stands by its records: who serves it, and whether a move is unfinished.
type standing struct{ side, unfinished string }

var unknownStanding = standing{wordUnknown, wordUnknown}

// standingOf is what both stores say together. A store without a record leaves that to the other one. One that gives no answer
// may hold a newer record, unless a person says that the first one is gone. Of two different records under one number nobody
// can say which one counts.
func standingOf(group string, notes rolemove.NotesRead, firstGone bool) standing {
	stores := recordsOf(group, notes)
	if firstGone {
		return standingBy(stores[1:])
	}
	return standingBy(stores[:])
}

var recordStores = [2]string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}

func recordsOf(group string, notes rolemove.NotesRead) [2]rolemove.NoteRead {
	if group == bus.RoleGroupSmall {
		return notes.Small
	}
	return notes.Rest
}

func standingBy(stores []rolemove.NoteRead) standing {
	var newest roles.Group
	for _, store := range stores {
		said, record := store.Answer.Said, store.Answer.Group
		switch {
		case store.State != rolemove.ReadFound:
			return unknownStanding
		case said == roles.GroupAbsent || said == roles.GroupSpoiled:
		case said != roles.GroupGood || newest.Number > 0 && record.Number == newest.Number && !record.Equal(newest):
			return unknownStanding
		case record.Number > newest.Number:
			newest = record
		}
	}
	switch {
	case newest.Number == 0:
		return unknownStanding
	case newest.StartedAt.IsZero():
		return standing{string(newest.Side), wordNo}
	}
	return standing{string(newest.Side), wordYes}
}

// stopEnds is for a person who reads that a group is stopped. Without the first store's answer no replica may end a stop.
const stopEnds = "A stopped group goes on at its old side within seconds, while a replica of the role service runs and the store " + bus.RoleGroupsBucket + " answers. Else only another run of this command ends the stop."

func hasAnswered(store rolemove.NoteRead) bool {
	return store.State == rolemove.ReadFound && store.Answer.Said != roles.GroupUnread
}

// whereabouts says where the group is by its records. Whoever serves a role goes by one store while the other one is silent, so
// a person hears what that one says, though a program hears "unknown" in the last line.
func whereabouts(group string, notes rolemove.NotesRead, firstGone bool) string {
	var heard []rolemove.NoteRead
	silent := ""
	for i, store := range recordsOf(group, notes) {
		switch {
		case i == 0 && firstGone:
		case !hasAnswered(store):
			silent = recordStores[i]
		default:
			heard = append(heard, store)
		}
	}
	now := standingBy(heard)
	if silent == "" || now == unknownStanding {
		return now.sentence()
	}
	return fmt.Sprintf("%s The store %s could not be read, and can hold a newer record.", now.sentence(), silent)
}

func (s standing) sentence() string {
	switch side := roles.GroupSide(s.side); side {
	case roles.GroupMoving:
		return "The group is stopped now: each call about its roles hears \"try again\". " + stopEnds
	case roles.GroupListener, roles.GroupService:
		open := "no move of it is open"
		if s.unfinished == wordYes {
			open = "its move is not finished"
		}
		return fmt.Sprintf("The group is served by %s now, and %s.", sideWord(rolelease.Side(side)), open)
	}
	return "Nobody can say by the records who serves the group now."
}

// hasTwoLists says whether the stores name different roles for the small group, and no move is open that could mend it. As for
// the steps, the same roles in another order are another list.
func hasTwoLists(small [2]rolemove.NoteRead) bool {
	for _, store := range small {
		if store.State != rolemove.ReadFound || store.Answer.Said != roles.GroupGood || !store.Answer.Group.StartedAt.IsZero() {
			return false
		}
	}
	first, second := small[0].Answer.Group, small[1].Answer.Group
	return first.Number == second.Number && !slices.Equal(first.Roles, second.Roles)
}

func sideWord(side rolelease.Side) string {
	if side == rolelease.SideListener {
		return "the listeners"
	}
	return "the role service"
}

const copiesLong = 10 * time.Minute

// movePrinter prints what a move does, each sentence once and with its time. Next is what a person does at the end, where
// that is not the step of the result. HasConditions says that the conditions which nobody sees are printed.
type movePrinter struct {
	out io.Writer

	hasConditions bool
	hasWritten    bool
	own           roles.Group
	cause         string
	unkept        string
	disputed      []string
	next          string
	until         time.Time
	copiesSince   time.Time
	copiesSaid    time.Time
}

func (p *movePrinter) say(format string, words ...any) {
	fmt.Fprintf(p.out, "%s %s\n", time.Now().UTC().Format("15:04:05Z"), fmt.Sprintf(format, words...))
}

func (p *movePrinter) list(head string, lines []string) {
	p.say("%s", head)
	for _, line := range lines {
		fmt.Fprintf(p.out, "  - %s.\n", line)
	}
}

func (p *movePrinter) dispatch(name string) {
	if name == "" {
		p.say("By the settings this stack has no Dispatch.")
		return
	}
	p.say("By the settings Dispatch signs in at the role service as %s. With a wrong name, a message that it repeats after the move reaches its role twice.", name)
}

func (p *movePrinter) servers(builds []movecheck.Build, hasOwn bool) {
	if !hasOwn {
		p.say("By the settings this stack has one set of servers, and the role service has none of its own.")
	}
	for _, b := range builds {
		if b.Err != nil {
			p.say("The server %s at %s gives no answer: %v.", b.Server.Name, b.Server.Address, b.Err)
			continue
		}
		p.say("The server %s at %s calls itself %s and runs nats-server %s at commit %s.", b.Server.Name, b.Server.Address, b.Said, b.Build.Version, b.Build.GitCommit)
	}
}

// ends prints whom to ask, what to do next, and the last line, which a program can read.
func (p *movePrinter) ends(call moveCall, result moveResult, now standing) int {
	if len(p.disputed) > 0 {
		p.list("Ask each of these sessions whether it still holds its role, and let it release the role if it does not:", p.disputed)
	}
	if what := cmp.Or(p.next, nextStep[result]); what != "" {
		p.say("%s", what)
	}
	fmt.Fprintf(p.out, "result=%s group=%s side=%s unfinished=%s exit=%d\n", result.word, groupWord(call.group), now.side, now.unfinished, result.code)
	return result.code
}

var saidWords = map[roles.GroupSaid]string{
	roles.GroupAbsent:  "holds no record of the group",
	roles.GroupSpoiled: "holds no value that is a record of the group",
	roles.GroupUnread:  "gives no answer",
	roles.GroupOlder:   "gives an answer that is older than one before",
	roles.GroupNewer:   "holds a record that a later release wrote",
}

func (p *movePrinter) showStatus(s rolemove.Status, records [2]rolemove.NoteRead) {
	for i, bucket := range recordStores {
		switch store := s.Stores[i]; {
		case store.Said == roles.GroupGood:
			p.say("The store %s says: side %s, number %d.", bucket, store.Side, store.Number)
		case records[i].State == rolemove.ReadMissing:
			p.say("The store %s does not exist, by the word of its servers.", bucket)
		default:
			p.say("The store %s %s.", bucket, saidWords[store.Said])
		}
	}
	for _, unread := range s.Unread {
		p.say("A side cannot be read, so nobody can count what is missing. %s.", unread)
	}
	if s.StartedAt.IsZero() {
		p.say("By what was read, no move is open.")
		if s.Difference != "" {
			p.say("But look at this: %s.", s.Difference)
		}
		return
	}
	p.say("A move to %s is open since %s.", sideWord(rolelease.Side(s.Goal)), s.StartedAt.UTC().Format(time.RFC3339))
	if len(s.Unread) > 0 {
		return
	}
	p.say("The other side has %d unread messages and %d holders that are not at %s yet.", s.Messages, s.Holders, sideWord(rolelease.Side(s.Goal)))
	if s.Difference != "" {
		p.say("The two sides differ also in this: %s.", s.Difference)
	}
}

// report says what a decision of the mover changes for a person.
func (p *movePrinter) report(d rolemove.Decision) {
	p.hasWritten = p.hasWritten || len(d.Actions) > 0
	if own := d.State.Own; own.Number != p.own.Number {
		was := p.own
		p.own = own
		p.reportRecord(was, own)
	}
	if unkept := d.State.Unkept; unkept != "" && unkept != p.unkept && d.End == "" {
		p.unkept = unkept
		p.say("It goes on, but look at this: %s.", unkept)
	}
	for _, role := range d.State.Disputed {
		if text := role.String(); !slices.Contains(p.disputed, text) {
			p.disputed = append(p.disputed, text)
			p.say("Nobody can say whether this role was given up: %s.", text)
		}
	}
	if d.Cause != p.cause {
		p.cause = d.Cause
		switch {
		case d.Cause == "" || d.Cause == d.State.Unkept || d.End != "":
		case d.Alarm:
			p.say("It goes on, but look at this: %s.", d.Cause)
		default:
			p.say("It cannot go on now: %s.", d.Cause)
		}
	}
	if d.Check {
		p.say("It asks the servers what stands in the way.")
	}
	if !d.Until.Equal(p.until) {
		if p.until = d.Until; time.Until(d.Until) > time.Second {
			p.say("It waits until %s%s.", d.Until.UTC().Format("15:04:05Z"), waitWord(d.State.Step))
		}
	}
	switch {
	case d.State.Own.Side == roles.GroupMoving:
		p.copiesSince = time.Time{}
	case d.State.Step == rolemove.StepAhead:
		p.reportCopies(d.State.Plan)
	}
}

// reportCopies says at most once a minute what is left to copy before a stop. Where messages come in as fast as the steps copy
// them, no stop ever comes, and nothing else shows that.
func (p *movePrinter) reportCopies(plan []rolemove.Action) {
	left, now := 0, time.Now()
	for _, action := range plan {
		if action.Kind == rolemove.ActionCopy {
			left++
		}
	}
	switch {
	case left == 0:
		return
	case p.copiesSince.IsZero():
		p.copiesSince, p.copiesSaid = now, now
		return
	case now.Sub(p.copiesSaid) < time.Minute:
		return
	}
	p.copiesSaid = now
	hint := ""
	if now.Sub(p.copiesSince) >= copiesLong {
		hint = " If this number does not fall, new messages come in about as fast as they are copied. No role is stopped: you can break this off, and start the same call again at a quieter time."
	}
	p.say("It copies since %s, and %d messages are left now.%s", p.copiesSince.UTC().Format("15:04:05Z"), left, hint)
}

func (p *movePrinter) reportRecord(was, own roles.Group) {
	switch {
	case own.Side == roles.GroupMoving:
		p.say("The group is stopped: each call about its roles hears \"try again\".")
	case was.Side == roles.GroupMoving && own.Side == was.From:
		p.say("The stop is given up: the group is served by %s again.", sideWord(rolelease.Side(own.Side)))
	case was.Side == roles.GroupMoving:
		p.say("The group is open: it is served by %s now.", sideWord(rolelease.Side(own.Side)))
	case own.StartedAt.IsZero():
	case was.Number == 0:
		p.say("It goes on with the move that is open since %s.", own.StartedAt.UTC().Format(time.RFC3339))
	case was.StartedAt.IsZero():
		p.say("The move begins, under the number %d.", own.Number)
	default:
		p.say("The move begins anew, under the number %d.", own.Number)
	}
}

func waitWord(step rolemove.Step) string {
	switch step {
	case rolemove.StepStart:
		return ", since another mover has stopped the group"
	case rolemove.StepAhead:
		return ". It copies while the old side serves, and stops the group then"
	case rolemove.StepLook:
		return ", to look once more for messages that still came to the old side"
	}
	return ""
}
