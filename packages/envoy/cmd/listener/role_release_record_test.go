package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	freedHolder       = "ses_freed_holder"
	freedNext         = "ses_freed_next"
	freedRole         = "freed-role"
	freedProcess      = "process-of-the-freed-holder"
	unrecordedRelease = "the takeover record of this release did not store, so the role stays with its holder"
)

type handBackWay struct {
	name     string
	giveBack func(rig *crashRig) *httptest.ResponseRecorder
	done     int
}

var handBackWays = []handBackWay{
	{"the session gives the role back", func(rig *crashRig) *httptest.ResponseRecorder {
		return rig.givesBack(freedHolder, freedRole, freedProcess)
	}, http.StatusOK},
	{"the session's interests are removed", func(rig *crashRig) *httptest.ResponseRecorder {
		return rig.send(rig.mux, http.MethodDelete, "/v1/interests/"+freedHolder, "")
	}, http.StatusNoContent},
}

func (rig *crashRig) givesBack(sessionID, role, process string) *httptest.ResponseRecorder {
	rig.t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "topics": []string{contracts.RoleTopicPrefix + role}, "client_instance_id": process})
	if err != nil {
		rig.t.Fatal(err)
	}
	return rig.send(rig.mux, http.MethodPost, "/v1/interests/unsubscribe", string(body))
}

func (rig *crashRig) freedHolds(answer func(relayedFrame) []string) *sessionStandIn {
	rig.t.Helper()
	standIn := rig.relayed(freedHolder, answer)
	requireStatus(rig.t, rig.claimThrough(rig.mux, freedHolder, freedRole, freedProcess), http.StatusOK, freedHolder+"'s claim of "+freedRole)
	return standIn
}

func (rig *crashRig) freedStops(standIn *sessionStandIn) {
	rig.t.Helper()
	stopSession(rig.t, rig.mux, freedHolder, "")
	awaitConsumerDeletes(rig.t, rig.deps.consumers, "the stop of "+freedHolder+" returns")
	awaitConsumerGone(rig.t, rig.consumers, freedHolder, "after its clean stop")
	standIn.close()
	rig.awaitNotLive(freedHolder)
}

func (rig *crashRig) awaitNotLive(sessionID string) {
	rig.t.Helper()
	testwait.Eventually(rig.t, sessionID+" read as not live", func() bool {
		_, state := rig.harness.sessions.Lookup(sessionID)
		return state != session.Live
	})
}

func (rig *crashRig) reap(want store.RoleClaimSweep) {
	rig.t.Helper()
	isAlive := func(sessionID string) bool {
		return roleHolderMayBeLive(rig.harness.config.logger, rig.harness.config.clk(), rig.harness.sessions, sessionID)
	}
	sweep, err := rig.harness.registry.ReapRoleClaims(rig.ctx, isAlive, rig.harness.sessions.TTL(), session.LiveWindow)
	if err != nil || sweep != want {
		rig.t.Fatalf("the reaper's pass answered %+v (%v), want %+v", sweep, err, want)
	}
}

func (rig *crashRig) reapsFreedRole() {
	rig.t.Helper()
	ageRoleClaim(rig.t, rig.deps, freedRole, 2*session.LiveWindow)
	rig.reap(store.RoleClaimSweep{Reaped: 1})
}

func eventsOf(frames []relayedFrame) []string {
	var events []string
	for _, frame := range frames {
		events = append(events, frame.item.EventID)
	}
	return events
}

func (rig *crashRig) requireHeldBy(want, when string) {
	rig.t.Helper()
	if holder := rig.holder(freedRole); holder != want {
		rig.t.Fatalf("role %s is held by %q %s, want %q", freedRole, holder, when, want)
	}
}

func (rig *crashRig) nextHolderGets(what string, want ...string) {
	rig.t.Helper()
	next := rig.relayed(freedNext, answerDone)
	rig.claim(rig.mux, freedNext, freedRole)
	rig.sweep(rig.cfg(), freedRole)
	rig.sweep(rig.cfg(), freedRole)
	crashRequireOneEach(rig.t, fmt.Sprintf("after %s and a claim by %s, the kept lane of %s", what, freedNext, freedRole), rig.kept(freedRole), want)
	got := crashAwaitEvents(rig.t, next, want, nil, "the next holder, after "+what)
	got = append(got, rig.throughHandover(next, freedNext, freedRole)...)
	crashRequireOneEach(rig.t, "after "+what+", what the next holder received", eventsOf(got), want)
}

func (rig *crashRig) refuseFreedRoleDeletes() *roleDeleteRefusal {
	rig.t.Helper()
	deletes := refuseRoleDeletesOf(rig.t, rig.harness.registry, freedRole)
	deletes.refusing.Store(true)
	return deletes
}

func requireReleaseUnrecorded(t *testing.T, answer *httptest.ResponseRecorder, code, what string) {
	t.Helper()
	var body listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the answer of %s, %s: %v", what, answer.Body.String(), err)
	}
	if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" || body.Code != code || !strings.Contains(body.Error, unrecordedRelease) {
		t.Errorf("%s answered %d (Retry-After %q) %s, want 503, Retry-After 1, the code %s and %q",
			what, answer.Code, answer.Header().Get("Retry-After"), strings.TrimSpace(answer.Body.String()), code, unrecordedRelease)
	}
}

// TestTheNextHolderGetsWhatTheFormerHolderOfAFreedRoleDidNotRead: a session holds a role, and a message
// to it is unread. The role is freed without a new holder, and the session stops cleanly before the
// message comes again, so no relay can copy it. The session that claims the role next gets it once. The
// kept lane is read after two sweeps, since a record of a holder that left no place needs both.
func TestTheNextHolderGetsWhatTheFormerHolderOfAFreedRoleDidNotRead(t *testing.T) {
	t.Parallel()
	type row struct {
		name string
		free func(t *testing.T, rig *crashRig, holder *sessionStandIn)
	}
	rows := []row{
		{"the reaper frees the role after a clean stop that gave nothing back", func(_ *testing.T, rig *crashRig, holder *sessionStandIn) {
			rig.freedStops(holder)
			rig.reapsFreedRole()
		}},
		{"the reaper frees the role of a live session, which gave it back and named no process", func(t *testing.T, rig *crashRig, holder *sessionStandIn) {
			requireStatus(t, rig.givesBack(freedHolder, freedRole, ""), http.StatusOK, "the hand-back that names no process")
			rig.requireHeldBy(freedHolder, "after a hand-back that names no process")
			rig.reapsFreedRole()
			rig.freedStops(holder)
		}},
		{"the reaper frees the role and cannot read how far its holder had read", func(t *testing.T, rig *crashRig, holder *sessionStandIn) {
			rig.freedStops(holder)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{floorRead: func(string) error { return errors.New("the floor's read drew no answer") }})
			rig.reapsFreedRole()
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
		}},
	}
	for _, way := range handBackWays {
		rows = append(rows, row{way.name, func(t *testing.T, rig *crashRig, holder *sessionStandIn) {
			requireStatus(t, way.giveBack(rig), way.done, way.name)
			rig.freedStops(holder)
		}})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			holder := rig.freedHolds(crashAnswerReceived)
			unread := rig.sendTo(freedHolder, freedRole, 1, "unread")
			crashAwaitEvents(t, holder, unread, nil, "the holder, which does not read it")
			row.free(t, rig, holder)
			rig.requireHeldBy("", "after "+row.name)
			rig.nextHolderGets(row.name, unread...)
		})
	}
}

// TestTheReaperRecordsARoleWhoseHolderLeftNoPlace reaps a claim whose session never had a consumer, so
// nothing says how far it had read. A message to the role on the session's own subject counts as unread,
// and the next holder gets it. With no such message, the pass writes no record.
func TestTheReaperRecordsARoleWhoseHolderLeftNoPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		sent int
	}{{"a message of the role is stored", 1}, {"no message of the role is stored", 0}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			claimRoleFor(t, rig.harness.registry, rig.harness.sessions, freedHolder, freedRole, nil)
			var stored []string
			for i := range row.sent {
				stored = append(stored, rig.lateForward(freedHolder, freedRole, fmt.Sprintf("unread %d", i)))
			}
			rig.lateForward(freedHolder, "another-role", "of another role")
			rig.storeToSession(freedHolder, 1)
			stopSession(t, rig.mux, freedHolder, "")
			awaitConsumerDeletes(t, rig.deps.consumers, "the stop of "+freedHolder+" returns")
			rig.awaitNotLive(freedHolder)
			if floor, known, err := rig.harness.client.SessionReadFloor(rig.ctx, freedHolder); err != nil || known {
				t.Fatalf("UNKNOWN: %s's floor reads %d, known %t (%v), want none", freedHolder, floor, known, err)
			}
			rig.reapsFreedRole()
			if records := rig.records(freedRole, freedHolder); len(records) != row.sent {
				t.Errorf("the reaper left %d takeover records, want %d", len(records), row.sent)
			}
			rig.nextHolderGets("the reap of a holder that left no place", stored...)
		})
	}
}

// TestTheNextHolderOfAFreedRoleGetsNothingThatItsFormerHolderRead is the control of the rows above. The
// reaper looks before it writes, so it writes no record for a holder that left nothing unread.
func TestTheNextHolderOfAFreedRoleGetsNothingThatItsFormerHolderRead(t *testing.T) {
	t.Parallel()
	const reaper = "the reaper frees the role"
	ways := slices.Concat(handBackWays, []handBackWay{{name: reaper}})
	for _, way := range ways {
		for _, sent := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s, %d messages read", way.name, sent), func(t *testing.T) {
				t.Parallel()
				rig := newCrashRig(t)
				holder := rig.freedHolds(answerDone)
				read := rig.sendTo(freedHolder, freedRole, sent, "read")
				for _, frame := range crashAwaitEvents(t, holder, read, nil, "the holder, which reads it") {
					awaitAcked(t, rig.consumers, freedHolder, frame.seq)
				}
				if way.giveBack != nil {
					requireStatus(t, way.giveBack(rig), way.done, way.name)
					rig.freedStops(holder)
				} else {
					rig.freedStops(holder)
					rig.reapsFreedRole()
					if records := rig.records(freedRole, freedHolder); len(records) != 0 {
						t.Errorf("the reaper wrote the takeover records %+v, want none: its holder left nothing unread", records)
					}
				}
				rig.requireHeldBy("", "after "+way.name)
				rig.nextHolderGets(way.name)
			})
		}
	}
}

// TestASessionThatClaimsItsRoleAgainAfterItsHandBackKeepsItsOwnMessage is a control: the record of the
// hand-back stands while the session holds the role again, and its passes copy nothing to anybody else.
func TestASessionThatClaimsItsRoleAgainAfterItsHandBackKeepsItsOwnMessage(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	holder := rig.freedHolds(crashAnswerReceived)
	sent := rig.sendTo(freedHolder, freedRole, 1, "read after the second claim")
	frames := crashAwaitEvents(t, holder, sent, nil, "the holder, before it reads it")
	requireStatus(t, rig.givesBack(freedHolder, freedRole, freedProcess), http.StatusOK, "the hand-back")
	rig.requireHeldBy("", "after its hand-back")
	requireStatus(t, rig.claimThrough(rig.mux, freedHolder, freedRole, freedProcess), http.StatusOK, "the session's second claim")
	rig.sweep(rig.cfg(), freedRole)
	crashRequireOneEach(t, "while the session holds its role again, the kept lane", rig.kept(freedRole), nil)
	frame := frames[len(frames)-1]
	holder.reply(frame, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, freedHolder, frame.seq)
	rig.nextHolderGets("the session read its own message")
}

// TestAHandBackThatFreesNothingWritesNoTakeoverRecord is a control.
func TestAHandBackThatFreesNothingWritesNoTakeoverRecord(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const other = "ses_freed_other"
	rig.freedHolds(answerDone)
	rig.relayed(other, answerDone)
	for _, row := range []struct{ name, session, role, process string }{
		{"another process of the session", freedHolder, freedRole, "another-process"},
		{"a session that does not hold the role", other, freedRole, freedProcess},
		{"a role that nobody holds", freedHolder, "freed-by-nobody", freedProcess},
	} {
		requireStatus(t, rig.givesBack(row.session, row.role, row.process), http.StatusOK, row.name)
		rig.requireHeldBy(freedHolder, "after a hand-back by "+row.name)
		if records := rig.records(row.role, row.session); len(records) != 0 {
			t.Errorf("a hand-back by %s left the takeover records %+v, want none", row.name, records)
		}
	}
}

type unrecordedCause struct {
	err  error
	code string
}

func unrecordedCauses() map[string]unrecordedCause {
	return map[string]unrecordedCause{
		"no answer":              {errors.New("the stream did not answer the record's write"), listenerwire.CodeBusUnanswered},
		"no acknowledgement":     {fmt.Errorf("store the record: %w", bus.ErrUnacknowledged), listenerwire.CodeBusUnanswered},
		"a grant that denies it": {fmt.Errorf("store the record: %w", bus.ErrPublishDenied), listenerwire.CodeBusUnanswered},
		"a refused record":       {fmt.Errorf("store the record: %w", bus.ErrRefused), listenerwire.CodeBusUnanswered},
		"a full stream":          {fmt.Errorf("store the record: %w", bus.ErrStreamFull), listenerwire.CodeStreamFull},
	}
}

// TestARoleWhoseTakeoverRecordDoesNotStoreStaysWithTheSessionThatGivesItBack answers each such hand-back
// 503 with Retry-After 1, whatever refused the record, and the same hand-back then frees the role.
func TestARoleWhoseTakeoverRecordDoesNotStoreStaysWithTheSessionThatGivesItBack(t *testing.T) {
	t.Parallel()
	for _, way := range handBackWays {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			rig.freedHolds(answerDone)
			for name, cause := range unrecordedCauses() {
				setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{claimRecordWrite: func(string, string) error { return cause.err }})
				requireReleaseUnrecorded(t, way.giveBack(rig), cause.code, way.name+", whose record meets "+name)
				rig.requireHeldBy(freedHolder, "after a release whose record met "+name)
			}
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
			requireStatus(t, way.giveBack(rig), way.done, way.name+", once the record stores")
			rig.requireHeldBy("", "after the same release again")
		})
	}
}

// TestTheReaperLeavesARoleWhoseTakeoverRecordDoesNotStoreToItsNextPass: the pass counts the claim as
// skipped and the role stays held. The next pass frees it, and the next holder gets the unread message.
func TestTheReaperLeavesARoleWhoseTakeoverRecordDoesNotStoreToItsNextPass(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	holder := rig.freedHolds(crashAnswerReceived)
	unread := rig.sendTo(freedHolder, freedRole, 1, "unread")
	crashAwaitEvents(t, holder, unread, nil, "the holder, which does not read it")
	rig.freedStops(holder)
	ageRoleClaim(t, rig.deps, freedRole, 2*session.LiveWindow)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{claimRecordWrite: func(string, string) error { return errors.New("the record did not store") }})
	rig.reap(store.RoleClaimSweep{Skipped: 1})
	rig.requireHeldBy(freedHolder, "after a pass that could not store its record")
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	rig.reap(store.RoleClaimSweep{Reaped: 1})
	rig.nextHolderGets("the reaper's second pass", unread...)
}

// TestARecordWhoseReleaseFailsHandsNobodyACopy stores the record and then fails the delete of the claim.
// The role is still held, so each pass of the record waits for its holder.
func TestARecordWhoseReleaseFailsHandsNobodyACopy(t *testing.T) {
	t.Parallel()
	const reaper = "the reaper"
	ways := slices.Concat(handBackWays, []handBackWay{{name: reaper}})
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			holder := rig.freedHolds(crashAnswerReceived)
			unread := rig.sendTo(freedHolder, freedRole, 1, "unread")
			crashAwaitEvents(t, holder, unread, nil, "the holder, which does not read it")
			other := rig.relayed(freedNext, answerDone)
			if way.giveBack == nil {
				rig.freedStops(holder)
				ageRoleClaim(t, rig.deps, freedRole, 2*session.LiveWindow)
			}
			deletes := rig.refuseFreedRoleDeletes()
			if way.giveBack != nil {
				requireStatus(t, way.giveBack(rig), http.StatusServiceUnavailable, way.name+", whose delete of the claim fails")
			} else {
				rig.reap(store.RoleClaimSweep{Skipped: 1})
			}
			if deletes.refused.Load() == 0 {
				t.Fatal("UNKNOWN: the release sent no delete of the claim")
			}
			rig.requireHeldBy(freedHolder, "after a release that failed")
			rig.onlyRecord(freedRole, freedHolder)
			rig.sweep(rig.cfg(), freedRole)
			rig.sweep(rig.cfg(), freedRole)
			crashRequireOneEach(t, "while the role is still held, its kept lane", rig.kept(freedRole), nil)
			if frames := rig.throughMarker(other, freedNext); len(frames) != 0 {
				t.Errorf("another session received %v, want nothing", frameEvents(frames))
			}
		})
	}
}

// TestAReaperPassListsTheSessionsMailOnceAndOnlyWhereItFreesARole counts the requests of two passes: one
// that keeps both claims, and one that frees both.
func TestAReaperPassListsTheSessionsMailOnceAndOnlyWhereItFreesARole(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	roles := []string{"freed-first", "freed-second"}
	for _, role := range roles {
		claimRoleFor(t, rig.harness.registry, rig.harness.sessions, "ses_of_"+role, role, nil)
	}
	wire := watchTakeoverWire(t, rig.url)
	lists := func(alive bool, want store.RoleClaimSweep) int {
		t.Helper()
		sweep, err := rig.harness.registry.ReapRoleClaims(rig.ctx, func(string) bool { return alive }, rig.harness.sessions.TTL(), session.LiveWindow)
		if err != nil || sweep != want {
			t.Fatalf("the pass answered %+v (%v), want %+v", sweep, err, want)
		}
		return wire.count(rig.harness.client).mailLists
	}
	if listed := lists(true, store.RoleClaimSweep{}); listed != 0 {
		t.Errorf("a pass that frees no role listed the mail's lanes %d times, want none", listed)
	}
	for _, role := range roles {
		ageRoleClaim(t, rig.deps, role, 2*session.LiveWindow)
	}
	if listed := lists(false, store.RoleClaimSweep{Reaped: 2}); listed != len(mailLanes) {
		t.Errorf("a pass that frees two roles listed the mail's lanes %d times, want each of the %d lanes once", listed, len(mailLanes))
	}
}

// TestAReaperPassWhoseLookRunsOutOfTimeLooksNoMoreAndRecordsEachRole stalls the look at the first of two
// holders until its time is over. The pass then knows nothing of either holder, so it writes a record for
// both roles, with one line in the log, and does not stall again at the second.
func TestAReaperPassWhoseLookRunsOutOfTimeLooksNoMoreAndRecordsEachRole(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	roles := []string{"stalled-first", "stalled-second"}
	for _, role := range roles {
		claimRoleFor(t, rig.harness.registry, rig.harness.sessions, "ses_of_"+role, role, nil)
		rig.storeToSession("ses_of_"+role, 1)
		ageRoleClaim(t, rig.deps, role, 2*session.LiveWindow)
	}
	bounds, held := rig.harness.config.clock.(*heldBounds)
	if !held {
		t.Fatalf("UNKNOWN: the rig's bounds run on a %T, want a held clock", rig.harness.config.clock)
	}
	var looked []string
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{mailCheckRead: func(ctx context.Context, previous string) error {
		looked = append(looked, previous)
		bounds.Advance(handoverMailCheckWindow)
		<-ctx.Done()
		return ctx.Err()
	}})
	sweep, err := rig.harness.registry.ReapRoleClaims(rig.ctx, func(string) bool { return false }, rig.harness.sessions.TTL(), session.LiveWindow)
	if want := (store.RoleClaimSweep{Reaped: len(roles)}); err != nil || sweep != want {
		t.Errorf("the pass answered %+v (%v), want %+v", sweep, err, want)
	}
	if len(looked) != 1 {
		t.Errorf("the pass stalled at %q, want one holder", looked)
	}
	for _, role := range roles {
		if records := rig.records(role, "ses_of_"+role); len(records) != 1 {
			t.Errorf("the pass wrote %d takeover records of %s, want one", len(records), role)
		}
	}
	if lines := strings.Count(rig.harness.logs.String(), "role reaper could not read what the holder of a claim left unread"); lines != 1 {
		t.Errorf("the pass logged its look %d times, want once", lines)
	}
}

// TestAReaperPassThatMayNotReadAConsumerLooksAtNothingAndRecordsEachRole frees two roles whose holders have
// nothing unread, on a listener that no session consumer's read is granted to, or that gets no answer about it.
// It asks once, lists no mail, and writes a record for both roles.
func TestAReaperPassThatMayNotReadAConsumerLooksAtNothingAndRecordsEachRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		err   error
		lines int
	}{
		{"the grant refuses it", nil, 0},
		{"no answer says whether the grant allows it", errors.New("the consumers' list drew no answer"), 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			roles := []string{"ungranted-first", "ungranted-second"}
			for _, role := range roles {
				claimRoleFor(t, rig.harness.registry, rig.harness.sessions, "ses_of_"+role, role, nil)
				ageRoleClaim(t, rig.deps, role, 2*session.LiveWindow)
			}
			asked := 0
			rig.cfg().consumerGrant.set(func(context.Context) (bool, error) {
				asked++
				return false, row.err
			})
			wire := watchTakeoverWire(t, rig.url)
			sweep, err := rig.harness.registry.ReapRoleClaims(rig.ctx, func(string) bool { return false }, rig.harness.sessions.TTL(), session.LiveWindow)
			if want := (store.RoleClaimSweep{Reaped: len(roles)}); err != nil || sweep != want {
				t.Errorf("the pass answered %+v (%v), want %+v", sweep, err, want)
			}
			if listed := wire.count(rig.harness.client).mailLists; asked != 1 || listed != 0 {
				t.Errorf("the pass asked for the grant %d times and listed the mail's lanes %d times, want once and none", asked, listed)
			}
			for _, role := range roles {
				if records := rig.records(role, "ses_of_"+role); len(records) != 1 {
					t.Errorf("the pass wrote %d takeover records of %s, want one", len(records), role)
				}
			}
			if lines := strings.Count(rig.harness.logs.String(), "role reaper could not read what the holder of a claim left unread"); lines != row.lines {
				t.Errorf("the pass logged its look %d times, want %d", lines, row.lines)
			}
		})
	}
}

type registrationWay struct {
	name   string
	topics []string
	done   int
}

var registrationWays = []registrationWay{
	{"a registration whose token does not name the role's project", []string{roleGiveBackLane("INFRA")}, http.StatusOK},
	{"a registration that is refused for a topic of the role's project", []string{roleGiveBackLane("INFRA"), roleGiveBackLane("PRIV")}, http.StatusForbidden},
}

func (g *roleGiveBackRig) registers(t *testing.T, way registrationWay) *httptest.ResponseRecorder {
	t.Helper()
	return g.registration(t, g.token(roleGiveBackHolder, "INFRA"), roleGiveBackHolder, "epoch-1", way.topics...)
}

func (g *roleGiveBackRig) sweepTwice(t *testing.T) {
	t.Helper()
	cfg := keptSweepConfig(*g.rig.deps.delivery, g.rig.relays)
	for range 2 {
		awaitKeptHandoversIdle(t, &cfg, g.key)
		sweepOnce(testwait.Context(t), cfg)
	}
}

func (g *roleGiveBackRig) requireKeptCopies(t *testing.T, forward roleGiveBackForward, want int, when string) {
	t.Helper()
	if kept := g.keptCopies(t, bus.KeptRoleSubject(g.key), forward.eventID); len(kept) != want {
		t.Fatalf("%s the role's kept lane holds %d copies of %s, want %d. In order:\n%s", when, len(kept), forward.eventID, want, g.order(forward.eventID))
	}
}

func givenBackMessage(t *testing.T) (*roleGiveBackRig, roleGiveBackForward) {
	t.Helper()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: relayNakDelayMax})
	rig.makePrivate(t, "PRIV")
	g := newRoleGiveBackOn(t, rig, roleGiveBackHolder, roleGiveBackRole)
	forward := g.unreadForward(t, g.token(roleGiveBackHolder, "INFRA", "PRIV"))
	g.claim(t, g.token(roleGiveBackHolder, "INFRA"), roleGiveBackPublicRole)
	g.requireHolder(t, roleGiveBackHolder)
	g.awaitScope(t, "the claim with a token of INFRA alone", "INFRA")
	standIn := startSessionStandIn(t, rig.url, roleGiveBackHolder, answerDone)
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(roleGiveBackHolder))
	for {
		frame := testwait.Receive(t, "the direct message that was stored after the role's message", standIn.frames)
		if frame.item.EventID == forward.eventID {
			t.Fatalf("UNKNOWN: the holder received %s, which its relay had to give back", forward.eventID)
		}
		if frame.item.EventID == marker.EventID {
			return g, forward
		}
	}
}

// TestTheNextHolderGetsWhatARegistrationTookFromItsFormerHolder: the relay gave a role's message back,
// and a registration of the session releases the role. The session stops cleanly before the message
// comes again. The next holder gets the message once. A direct message that reaches the holder first
// shows that the relay is past the role's message, which comes again only after the longest delay.
func TestTheNextHolderGetsWhatARegistrationTookFromItsFormerHolder(t *testing.T) {
	t.Parallel()
	for _, way := range registrationWays {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			g, forward := givenBackMessage(t)
			requireStatus(t, g.registers(t, way), way.done, way.name)
			g.requireReleased(t, way.name)
			g.step("%s released the role", way.name)
			requireStatus(t, g.rig.call(t, http.MethodDelete, g.token(roleGiveBackHolder, "INFRA"), "/v1/sessions/"+roleGiveBackHolder, ""), http.StatusOK, "the clean stop")
			awaitConsumerDeletes(t, g.rig.deps.consumers, "the stop returns")
			awaitConsumerGone(t, g.rig.consumers, roleGiveBackHolder, "after its clean stop")
			g.step("the holder stopped cleanly")

			next := startSessionStandIn(t, g.rig.url, freedNext, answerDone)
			token := g.token(freedNext, "PRIV")
			requireStatus(t, g.rig.subscribe(t, token, freedNext, roleGiveBackLane("PRIV")), http.StatusOK, "the next holder's registration")
			requireStatus(t, g.rig.claimAs(t, token, freedNext, roleGiveBackRole), http.StatusOK, "the next holder's claim")
			g.sweepTwice(t)
			g.requireKeptCopies(t, forward, 1, "after the next holder's claim")
			crashAwaitEvents(t, next, []string{forward.eventID}, nil, "the next holder")
		})
	}
}

// TestARegistrationThatCannotRecordOrFreeARoleLeavesItHeld: a registration whose record does not store is
// answered 503 with Retry-After 1, and one whose delete of the claim fails after the record is answered
// 503 too. The role stays held, nobody gets a copy, and the next registration frees the role.
func TestARegistrationThatCannotRecordOrFreeARoleLeavesItHeld(t *testing.T) {
	t.Parallel()
	for _, way := range registrationWays {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			g, forward := givenBackMessage(t)
			for name, cause := range unrecordedCauses() {
				setTakeoverFaults(t, *g.rig.deps.delivery, takeoverFaultSet{claimRecordWrite: func(string, string) error { return cause.err }})
				requireReleaseUnrecorded(t, g.registers(t, way), cause.code, way.name+", whose record meets "+name)
				g.requireHolder(t, roleGiveBackHolder)
			}
			setTakeoverFaults(t, *g.rig.deps.delivery, takeoverFaultSet{})

			deletes := g.refuseRoleDeletes(t)
			deletes.refusing.Store(true)
			requireStatus(t, g.registers(t, way), http.StatusServiceUnavailable, way.name+", whose delete of the claim fails")
			deletes.refusing.Store(false)
			if deletes.refused.Load() == 0 {
				t.Fatal("UNKNOWN: the registration sent no delete of the claim")
			}
			g.requireHolder(t, roleGiveBackHolder)
			records, err := g.rig.harness.client.TakeoverRecords(testwait.Context(t), g.key)
			if err != nil || len(records) != 1 || records[0].Record.Previous != roleGiveBackHolder {
				t.Errorf("the stream holds the takeover records %+v (%v), want the one of the release that then failed", records, err)
			}
			g.sweepTwice(t)
			g.requireKeptCopies(t, forward, 0, "while the role is still held")

			requireStatus(t, g.registers(t, way), way.done, way.name+", once nothing fails")
			g.requireReleased(t, way.name)
		})
	}
}

// TestAStartedListenerRecordsTheRoleThatASessionGivesBack runs the program itself, so it covers that the
// start of the listener puts the record before its releases.
func TestAStartedListenerRecordsTheRoleThatASessionGivesBack(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startListenerProcess(t, listenertest.Binary(t, listenertest.Build{}), uri, "release-record")
	listener.waitHealthy(t)
	registerAsTheClientDoes(t, listener.port, consumerRegistration(freedHolder, "epoch-1"))
	postListener(t, listener.port, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, freedHolder, freedRole, freedProcess))
	postListener(t, listener.port, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":%q}`,
		freedHolder, contracts.RoleTopicPrefix+freedRole, freedProcess))
	records, err := connectPublisher(t, uri).TakeoverRecords(testwait.Context(t), freedRole)
	if err != nil || len(records) != 1 || records[0].Record.Previous != freedHolder {
		t.Fatalf("the stream holds the takeover records %+v (%v), want one of %s", records, err, freedHolder)
	}
}

func (h listenerDeliveryHarness) freedProcessClaims(t *testing.T, sessionID, role string) {
	t.Helper()
	if _, err := h.sessions.PutWithin(testwait.Context(t), sessionID, session.SessionEntry{MachineID: unrelayedMachine, SelfSubscribed: true}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	if _, _, err := h.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{
		SessionID: sessionID, MachineID: unrelayedMachine, Role: role, ClientInstanceID: freedProcess,
	}); err != nil {
		t.Fatalf("claim %s for %s: %v", role, sessionID, err)
	}
}

// TestAHostsListenerFreesARoleThoughItsGrantRefusesTheRecord runs the program under the grant that the sessions
// of its host share, which takes no takeover record and makes no bucket, so a shared listener made them before. A
// release still frees its role, and the reaper still frees the role of a session that is gone.
func TestAHostsListenerFreesARoleThoughItsGrantRefusesTheRecord(t *testing.T) {
	t.Parallel()
	const machine, released, reaped, gone = "freeing-host", "released-at-a-host", "reaped-at-a-host", "ses_gone_from_a_host"
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(natsgrant.FamilyDeny(natsgrant.Host(machine), natsgrant.FamilyGrantHost))})
	binary := listenertest.Binary(t, listenertest.Build{})
	shared := startListenerProcess(t, binary, server.AdminURL, "beside-the-freeing-host")
	shared.waitHealthy(t)
	shared.Terminate(t)
	shared.WaitExit(t, "its SIGTERM")
	admin := setupPublishTestClientOn(t, server.AdminURL)
	hub := newListenerDeliveryHarnessAt(t, admin, time.Now, nil)
	if _, err := hub.registry.Upsert(store.Interest{SessionID: freedHolder, MachineID: unrelayedMachine}, nil); err != nil {
		t.Fatalf("store the interest row of %s: %v", freedHolder, err)
	}
	hub.freedProcessClaims(t, freedHolder, released)
	holder := func(role string) string {
		t.Helper()
		claim, err := hub.registry.RoleClaim(testwait.Context(t), role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		return claim.HolderSessionID
	}

	listener := startListenerProcessAsIs(t, binary, server.URL(), machine,
		bus.NkeySeedEnvVar+"="+seed, bus.ListenerRoleEnvVar+"="+bus.ListenerRoleHost, "ENVOY_ROLE_CLAIM_REAP_INTERVAL=1s")
	listener.waitHealthy(t)
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/interests/unsubscribe",
		fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":%q}`, freedHolder, contracts.RoleTopicPrefix+released, freedProcess))
	if held := holder(released); status != http.StatusOK || held != "" {
		t.Errorf("the release is answered %d %s and leaves %s with %q, want 200 and no holder", status, body, released, held)
	}

	hub.freedProcessClaims(t, gone, reaped)
	if err := hub.sessions.Delete(testwait.Context(t), gone); err != nil {
		t.Fatalf("delete the record of %s: %v", gone, err)
	}
	ageRoleClaimBy(t, admin, reaped, 2*session.LiveWindow)
	testwait.Until(t, "the reaper to free "+reaped+", whose holder is gone", func() (string, bool) {
		held := holder(reaped)
		return fmt.Sprintf("%s is held by %q", reaped, held), held == ""
	})
	for _, role := range []string{released, reaped} {
		if records, err := admin.TakeoverRecords(testwait.Context(t), role); err != nil || len(records) != 0 {
			t.Errorf("the stream holds the takeover records %+v of %s (%v), want none", records, role, err)
		}
	}
}

// TestARoleWhoseNameIsTooLongForARecordIsFreedWithoutOne: the subject of such a role's record passes the bound
// of the bus, so no try of it can store. A release and the reaper free the role, and it stays with nobody.
func TestARoleWhoseNameIsTooLongForARecordIsFreedWithoutOne(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	rig.cfg().consumerGrant.set(func(context.Context) (bool, error) { return false, nil })
	role, holder := strings.Repeat("r", 3900), "ses_"+strings.Repeat("h", 140)
	for _, way := range []struct {
		name string
		free func()
	}{
		{"a release", func() {
			requireStatus(t, rig.givesBack(holder, role, freedProcess), http.StatusOK, "the release")
		}},
		{"the reaper", func() {
			ageRoleClaim(t, rig.deps, role, 2*session.LiveWindow)
			sweep, err := rig.harness.registry.ReapRoleClaims(rig.ctx, func(string) bool { return false }, rig.harness.sessions.TTL(), session.LiveWindow)
			if want := (store.RoleClaimSweep{Reaped: 1}); err != nil || sweep != want {
				t.Errorf("the pass answered %+v (%v), want %+v", sweep, err, want)
			}
		}},
	} {
		rig.harness.freedProcessClaims(t, holder, role)
		if err := publishTakeover(rig.ctx, rig.cfg(), role, holder); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("UNKNOWN: a takeover record of the role answers %v, want %v", err, bus.ErrTooLarge)
		}
		way.free()
		if held := rig.holder(role); held != "" {
			t.Errorf("after %s the role is held by %q, want nobody", way.name, held)
		}
	}
}
