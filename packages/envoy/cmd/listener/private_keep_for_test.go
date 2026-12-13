package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects, sessions and roles of the rows of a keep time Dispatch asks for a closing or
// private project's message: PRIV, whose key the bucket holds and whose value names
// privateKeepPerson, and PUB, which no key names. A session that must see PRIV holds a token
// listing PRIV for that person; one that must not holds a token listing PUB alone.
const (
	privateKeepPrivate = "PRIV"
	privateKeepPublic  = "PUB"
	privateKeepPerson  = "member@example.com"
	privateKeepFor     = 3 * time.Hour

	// privateKeepRole is a role of PRIV.
	privateKeepRole = "legion-priv-priv-71-architect"
	// privateKeepLost holds privateKeepRole and then registers on a token listing PUB alone;
	// privateKeepNext takes the role from it and sees PRIV.
	privateKeepLost = "ses_pkf_lost_holder"
	privateKeepNext = "ses_pkf_next_holder"

	// The roles below name no project (_.<role>), so a message of PRIV sent to one takes PRIV's
	// form and not the role's.
	privateKeepOrphan    = "pf-keep-orphan"
	privateKeepTaken     = "pf-keep-taken"
	privateKeepWithdrawn = "pf-keep-withdrawn"
	privateKeepRelayed   = "pf-keep-relayed"
	privateKeepExpiring  = "pf-keep-expiring"

	// privateKeepTarget is the target Dispatch names in a send marked with a role it does not
	// hold: a session with no record.
	privateKeepTarget = "ses_pkf_stale_target"
	// privateKeepOrphanHolder holds privateKeepOrphan on a token listing PUB alone;
	// privateKeepOrphanHeir takes it over and sees PRIV.
	privateKeepOrphanHolder = "ses_pkf_orphan_holder"
	privateKeepOrphanHeir   = "ses_pkf_orphan_heir"
	// privateKeepTakenFrom holds privateKeepTaken, registered with no stand-in, so it reads none
	// of its frames; privateKeepTaker takes the role over.
	privateKeepTakenFrom = "ses_pkf_taken_from"
	privateKeepTaker     = "ses_pkf_taker"
	// privateKeepLateHolder is the holder whose subject a late forward of privateKeepWithdrawn
	// was stored on.
	privateKeepLateHolder = "ses_pkf_late_holder"
	// privateKeepRefuser holds privateKeepRelayed and refuses its frames until its token stops
	// listing PRIV; privateKeepRelayHeir takes the role over.
	privateKeepRefuser   = "ses_pkf_refuser"
	privateKeepRelayHeir = "ses_pkf_relay_heir"
)

// A keep time Dispatch asks for a role of PRIV keeps the role's copy in PRIV's form on the lane of
// that keep time, and every reader of the lane reads it there. A listener with no mode flag, on a
// hub that grants it the bucket and the private form (listenerPrivateGrant), takes Dispatch's
// publish to the role, kept for three hours, while the role's holder no longer sees PRIV:
//
//   - keep: the copy is stored on private.PRIV.notifications.envoy.kept.for.180.role.<role>, under
//     bus.KeptMsgID of the role's default lane in PRIV's form, with its keep headers, and the
//     answer's kept_until is its store time plus three hours (storeKeptRoleCopy,
//     keptRoleCopyUntil, readKeptRoleAt); nothing of it is stored in the public form, and the
//     route's wake is stored in PRIV's form;
//   - discovery and lane head: the role's lanes are its default lane and the 180-minute lane
//     (keptRoleLanes, bus.Client.KeptRoleForLaneSubjects, keptLaneOf), and the 180-minute lane's
//     head is the copy, with no cursor (readKeptLaneHead);
//   - wake: the lane wakes its role at two and a half hours of the copy's age and not at two hours
//     and forty-one minutes (keptLaneWakesItsRole);
//   - holder sight: a handover of the lane reads the live holder that does not see PRIV as lapsed
//     and its walk stops at the copy with no holder (keptLaneHandover.pass, seeingHolder,
//     walkKeptRole), and nothing is forwarded; the sweep then raises the role's wake in PRIV's
//     form (sweepKeptRoleLanes, walkKeptCopies, raiseKeptRoleWake);
//   - repeat: Dispatch's repeat of the send asking for thirty minutes is answered with the copy's
//     own kept_until and stores nothing on any lane (heldKeptRoleCopy);
//   - walk: the role's next holder, which sees PRIV, is handed the copy in PRIV's form, and the
//     lane's cursor is written in PRIV's form and read back past the copy (openLaneCursor,
//     readKeptLaneHead);
//   - kept again: the same send once the walk passed its copy is kept again on the lane, under
//     the keep's id after that copy's sequence (heldKeptRoleCopy);
//   - expiry: at three hours and a minute of that copy's age the sweep ends it with an expiry
//     notice on private.PRIV.notifications.envoy.kept.expired.<role>, naming its keep time and the
//     send's key, and the cursor passes it.
//
// The copy-age clock (cfg.now) is held a minute before the first keep and moved by the row, so
// no row waits for a copy's age.
//
// Negative control: each reader or writer above made to use the public form for a keep-time lane
// alone (the faults recorded beside this change) fails its row, while the rows of the default
// lane's private form (TestPrivateProjectPublishesOnPrivatePrefixWithNoModeFlag) and of an
// all-public keep time (TestARoleSendKeepsForTheTimeItAsks) stay as they are.
func TestAKeepTimeAskedForAPrivateProjectsRoleStaysInThePrivateForm(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true, knownSessions: true, bearers: true})
	revision := rig.putValue(t, rig.projectValue(privateKeepPrivate, nil, []string{privateKeepPerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	asDispatch := dispatchCaller(t, rig)
	ages := clocktest.New(time.Now().Add(-time.Minute))
	rig.deps.delivery.now = ages.Now
	cfg := func() listenerDeliveryHandlerConfig { return *rig.deps.delivery }
	ctx := testwait.Context(t)

	const role = privateKeepRole
	roleTopic := contracts.RoleTopicPrefix + role
	lane := keptLane{role: role, keepFor: privateKeepFor}
	timed := contracts.PrivateSubject(privateKeepPrivate, bus.KeptRoleForSubject(privateKeepFor, role))
	timedCursor := contracts.PrivateSubject(privateKeepPrivate, bus.KeptRoleForCursorSubject(privateKeepFor, role))
	privateDefault := contracts.PrivateSubject(privateKeepPrivate, bus.KeptRoleSubject(role))
	privateWake := contracts.PrivateSubject(privateKeepPrivate, bus.LegionWakeTopic)
	privateProjectWake := contracts.PrivateSubject(privateKeepPrivate, contracts.LegionWakeSubject("priv"))
	wakePayload := `"kind":"role_message","role":"` + role + `"`

	// The holder claims the role while it sees PRIV and then registers on a token listing PUB
	// alone. The handover reads its holder from this listener's copy of the session records first
	// (cachedThenLeaderHolderSessions), so the row waits for that copy before anything is kept.
	lostToken := rig.token(privateKeepLost, privateKeepPerson, privateKeepPrivate)
	rig.startSession(t, lostToken, privateKeepLost)
	rig.claim(t, lostToken, privateKeepLost, role, "")
	rig.register(t, rig.namedToken(privateKeepLost, privateKeepPerson, privateKeepPublic), privateKeepLost)
	awaitCachedSight(t, rig.deps.delivery, privateKeepLost, privateKeepPrivate, false)

	fields := map[string]any{"topic": roleTopic, "source": "dispatch", "message": "For the next holder that sees PRIV", "keep_for": "3h", "idempotency_key": "private-keep-for"}
	before := rig.lastSeq(t)
	first := keptAnswer(t, asDispatch(t, "publish", fields), "Dispatch's publish to "+role+" kept for 3h")
	if want := bus.PublishDedupePrefix + "private-keep-for"; first.DedupeKey != want {
		t.Fatalf("the kept answer names dedupe key %q, want %q", first.DedupeKey, want)
	}
	kept := requireStoredOn(t, rig, before, "the copy kept for three hours", keptCopyOf(first.EventID), timed)
	if want := bus.KeptMsgID(kept.item.DedupeKey, privateDefault); kept.msgID != want {
		t.Fatalf("the copy kept for three hours is stored under message id %q, want %q (bus.KeptMsgID of the default lane in PRIV's form)", kept.msgID, want)
	}
	stored := storedMessageAt(t, rig, timed, kept.seq)
	if want := (bus.Keep{For: privateKeepFor, Key: first.DedupeKey}); stored.Keep != want {
		t.Fatalf("the copy's keep headers read %+v, want %+v", stored.Keep, want)
	}
	if want := stored.Time.Add(privateKeepFor).UnixMilli(); first.KeptUntil != want {
		t.Fatalf("kept_until = %d, want %d (the copy's store time plus three hours)", first.KeptUntil, want)
	}
	requireNothingPublic(t, rig, before, "the copy kept for three hours", first.EventID)
	requireWakeStoredOnce(t, rig, before, "the route's wake of "+role, wakePayload, privateWake, privateProjectWake)

	lanes, err := keptRoleLanes(ctx, cfg(), role)
	if want := []keptLane{{role: role}, lane}; err != nil || !slices.Equal(lanes, want) {
		t.Fatalf("role %s's lanes are %v (%v), want %v: its default lane and the 180-minute lane kept in PRIV's form", role, lanes, err, want)
	}
	head, err := readKeptLaneHead(ctx, rig.harness.client, lane)
	if err != nil || head.last != kept.seq || !head.left || head.cursorSeq != 0 {
		t.Fatalf("the 180-minute lane's head is %+v (%v), want the copy at %d left with no cursor", head, err, kept.seq)
	}
	if wakes, err := keptLaneWakesItsRole(ctx, rig.harness.client, lane, kept.seq, stored.Time.Add(2*time.Hour+30*time.Minute), 1); err != nil || !wakes {
		t.Fatalf("the copy's wake at 2h30m = %t, %v; want true", wakes, err)
	}
	if wakes, err := keptLaneWakesItsRole(ctx, rig.harness.client, lane, kept.seq, stored.Time.Add(2*time.Hour+41*time.Minute), 1); err != nil || wakes {
		t.Fatalf("the copy's wake at 2h41m = %t, %v; want false", wakes, err)
	}

	// The live holder does not see PRIV: the handover reads it as lapsed and its walk stops at the
	// copy, and the sweep raises the role's wake in PRIV's form.
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	outcomes, err := handOverKeptLanes(ctx, cfg(), []keptLane{lane}, ages.Now)
	if err != nil || len(outcomes) != 1 || outcomes[0].lane != lane || outcomes[0].handover.resolved != roles.Lapsed || outcomes[0].handover.waiting != kept.seq {
		t.Fatalf("the handover of the 180-minute lane ended %+v (%v), want one outcome: %s resolved %s, waiting at %d", outcomes, err, privateKeepLost, roles.Lapsed, kept.seq)
	}
	requireNoForward(t, rig, before, "the copy kept for three hours, while its holder does not see PRIV", first.EventID)
	swept := rig.lastSeq(t)
	sweepAgain(t, cfg(), newKeptRoleSweep())
	if subjects := rig.subjectsOf(t, swept, func(item contracts.Envelope) bool { return strings.Contains(item.Payload, wakePayload) }); !slices.Equal(subjects, []string{privateWake, privateProjectWake}) {
		t.Fatalf("the sweep raised %s's wake on %v, want once on %s and once on %s, its project's copy", role, subjects, privateWake, privateProjectWake)
	}

	fields["keep_for"] = "30m"
	repeat := keptAnswer(t, asDispatch(t, "publish", fields), "Dispatch's repeat asking for 30m")
	if repeat.KeptUntil != first.KeptUntil {
		t.Fatalf("the repeat's kept_until is %d, want the first copy's %d: a repeat's own keep time neither cuts nor extends it", repeat.KeptUntil, first.KeptUntil)
	}
	for _, held := range []struct {
		subject string
		copies  int
	}{
		{timed, 1},
		{contracts.PrivateSubject(privateKeepPrivate, bus.KeptRoleForSubject(30*time.Minute, role)), 0},
		{privateDefault, 0},
		{bus.KeptRoleForSubject(privateKeepFor, role), 0},
		{bus.KeptRoleForSubject(30*time.Minute, role), 0},
		{bus.KeptRoleSubject(role), 0},
	} {
		if found, err := readStored(ctx, rig.harness.client, held.subject); err != nil || len(found) != held.copies {
			t.Fatalf("after the repeat %s holds %d copies (%v), want %d", held.subject, len(found), err, held.copies)
		}
	}

	nextToken := rig.token(privateKeepNext, privateKeepPerson, privateKeepPrivate)
	rig.startSession(t, nextToken, privateKeepNext)
	claimed := rig.lastSeq(t)
	rig.claim(t, nextToken, privateKeepNext, role, "")
	requireForwardStored(t, rig, claimed, "the copy kept for three hours, walked to a holder that sees PRIV", first.EventID, agentIn(privateKeepPrivate, privateKeepNext), roleTopic)
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	requireEachStoredOn(t, rig, claimed, "the 180-minute lane's cursor", func(message privateRigStored) bool {
		return contracts.PublicForm(message.subject) == bus.KeptRoleForCursorSubject(privateKeepFor, role)
	}, timedCursor)
	written, err := rig.harness.client.LastStoredMessage(ctx, timedCursor)
	if err != nil {
		t.Fatalf("read the 180-minute lane's cursor on %s: %v", timedCursor, err)
	}
	head, err = readKeptLaneHead(ctx, rig.harness.client, lane)
	if err != nil || head.left || head.cursor.Kept < kept.seq || head.cursorSeq != written.Sequence {
		t.Fatalf("the 180-minute lane's head after the walk is %+v (%v), want nothing left and the cursor at %d past the copy at %d", head, err, written.Sequence, kept.seq)
	}

	rig.stop(t, nextToken, privateKeepNext, role)
	rekept := rig.lastSeq(t)
	fields["keep_for"] = "3h"
	second := keptAnswer(t, asDispatch(t, "publish", fields), "Dispatch's send once the walk passed its copy")
	if second.Duplicate {
		t.Fatalf("the send once the walk passed its copy was answered as a repeat of a held copy (duplicate), want a new copy of its own")
	}
	again := requireStoredOn(t, rig, rekept, "the copy kept again", keptCopyOf(second.EventID), timed)
	if want := fmt.Sprintf("%s:after:%d", bus.KeptMsgID(first.DedupeKey, privateDefault), kept.seq); again.msgID != want {
		t.Fatalf("the copy kept again is stored under %q, want %q", again.msgID, want)
	}
	againStored := storedMessageAt(t, rig, timed, again.seq)
	if want := againStored.Time.Add(privateKeepFor).UnixMilli(); second.KeptUntil != want {
		t.Fatalf("the copy kept again has kept_until %d, want %d", second.KeptUntil, want)
	}

	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	ages.Set(againStored.Time.Add(privateKeepFor + time.Minute))
	expired := rig.lastSeq(t)
	sweepAgain(t, cfg(), newKeptRoleSweep())
	var notices []privateRigStored
	for _, message := range rig.storedSince(t, expired) {
		if contracts.PublicForm(message.subject) == bus.KeptExpiredSubject(role) {
			notices = append(notices, message)
		}
	}
	privateExpired := contracts.PrivateSubject(privateKeepPrivate, bus.KeptExpiredSubject(role))
	if len(notices) != 1 || notices[0].subject != privateExpired {
		t.Fatalf("the sweep at 3h1m stored the expiry notices %v, want one on %s", subjectsOf(notices), privateExpired)
	}
	var told bus.KeptCopyExpiry
	if err := json.Unmarshal(notices[0].data, &told); err != nil {
		t.Fatalf("decode the expiry notice: %v", err)
	}
	if told.KeepFor != "3h0m0s" || told.CopyKind() != bus.KeptCopyDispatchKept || told.DedupeKey != first.DedupeKey || told.Sequence != again.seq || notices[0].msgID != bus.KeptExpiryMsgID(role, again.seq) {
		t.Fatalf("the expiry notice is %+v under %q, want the copy at %d kept for 3h0m0s at Dispatch's request under key %s, under %q",
			told, notices[0].msgID, again.seq, first.DedupeKey, bus.KeptExpiryMsgID(role, again.seq))
	}
	cursor, err := rig.harness.client.ReadKeptRoleCursorAt(ctx, role, timedCursor)
	if err != nil || cursor.Cursor.Kept < again.seq || cursor.Cursor.Claiming != 0 {
		t.Fatalf("the cursor on %s after the expiry is %+v (%v), want the ended copy at %d passed", timedCursor, cursor, err, again.seq)
	}
}

// A role of no project takes the form of the message it is sent, so a keep time Dispatch asks for
// a message of PRIV to such a role keeps PRIV's form on every path that keeps, copies, judges or
// ends it, whatever the role's own form, which here is the public one. The listener, as in
// TestAKeepTimeAskedForAPrivateProjectsRoleStaysInThePrivateForm, takes Dispatch's sends marked
// with roles of no project, each asking for three hours:
//
//   - keep and judge: a send naming no project, to a role whose live holder sees PUB alone, is
//     kept on the public 180-minute lane and handed to that holder; a send naming PRIV to the same
//     role is kept on PRIV's form of the lane, under the keep's id in PRIV's form, with its keep
//     headers, and a handover of the lane hands it to no holder that does not see PRIV, its walk
//     stopping at the copy (storeKeptRoleCopy, judgeKeptRoleCopy); the role's lanes are its
//     default lane and one 180-minute lane, the two forms of it read as one (keptRoleLanes); and a
//     holder that sees PRIV, taking the role over, is handed the copy in PRIV's form;
//   - takeover: the unread send naming PRIV to the holder of a role is copied, when another
//     session takes the role, to PRIV's form of the role's 180-minute lane, under the id of the
//     frame's copy on the default lane in PRIV's form, with the send's keep headers, and an
//     exception about it names the send's own key (keepTakenRoleFrame, takenFrameMsgID);
//   - withdrawal and relay: the withdrawal of a late forward of PRIV to a role no session holds is
//     marked on PRIV's form of that lane under the same id (withdrawLateForward), the relay's
//     copy of the same frame meets the mark and stores nothing (relayCopyFrame), and the mark reads
//     as a withdrawal there (keptMarkAt);
//   - relay of a withheld frame: a send naming PRIV to a role's holder that refuses it until its
//     token stops listing PRIV is copied by the relay to PRIV's form of the role's 180-minute lane
//     with its keep headers (copyRoleFrameToKeptLane), and reaches the role's next holder in PRIV's
//     form;
//   - expiry: a send naming PRIV to a role nobody holds, three hours and a minute after its copy
//     was stored, ends with an expiry notice on PRIV's form of the role's expiry subject.
//
// Negative control: each path made to drop the message's project for a keep-time lane alone (the
// faults recorded beside this change) stores, forwards or ends the copy in the public form, which
// the role of PRIV in TestAKeepTimeAskedForAPrivateProjectsRoleStaysInThePrivateForm, whose own
// project is PRIV, cannot show.
func TestAKeepTimeAskedForAPrivateMessageToARoleOfNoProjectStaysInTheMessagesForm(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true, knownSessions: true, bearers: true})
	revision := rig.putValue(t, rig.projectValue(privateKeepPrivate, nil, []string{privateKeepPerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	asDispatch := dispatchCaller(t, rig)
	cfg := func() listenerDeliveryHandlerConfig { return *rig.deps.delivery }
	ctx := testwait.Context(t)
	inPriv := func(subject string) string { return contracts.PrivateSubject(privateKeepPrivate, subject) }
	timedOf := func(role string) string { return bus.KeptRoleForSubject(privateKeepFor, role) }

	t.Run("keep_and_judge", func(t *testing.T) {
		const role = privateKeepOrphan
		lane := keptLane{role: role, keepFor: privateKeepFor}
		holderToken := rig.token(privateKeepOrphanHolder, privateKeepPerson, privateKeepPublic)
		rig.startSession(t, holderToken, privateKeepOrphanHolder)
		rig.claim(t, holderToken, privateKeepOrphanHolder, role, "")
		awaitCachedSight(t, rig.deps.delivery, privateKeepOrphanHolder, privateKeepPrivate, false)

		before := rig.lastSeq(t)
		public := keptAnswer(t, asDispatch(t, "send", markedSendFields(role, privateKeepTarget, "", "orphan-public", "a message of no project")), "Dispatch's send naming no project to "+role)
		publicCopy := requireStoredOn(t, rig, before, "the copy of the send naming no project", keptCopyOf(public.EventID), timedOf(role))
		if want := bus.KeptMsgID(publicCopy.item.DedupeKey, bus.KeptRoleSubject(role)); publicCopy.msgID != want {
			t.Fatalf("the public copy is stored under %q, want %q", publicCopy.msgID, want)
		}
		requireForwardStored(t, rig, before, "the public copy, handed to the role's holder", public.EventID, contracts.LegacyAgentSubject(privateKeepOrphanHolder), publicCopy.item.Topic)
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)

		before = rig.lastSeq(t)
		private := keptAnswer(t, asDispatch(t, "send", markedSendFields(role, privateKeepTarget, privateKeepPrivate, "orphan-private", "a message of PRIV")), "Dispatch's send naming PRIV to "+role)
		kept := requireStoredOn(t, rig, before, "the copy of the send naming PRIV", keptCopyOf(private.EventID), inPriv(timedOf(role)))
		if want := bus.KeptMsgID(kept.item.DedupeKey, inPriv(bus.KeptRoleSubject(role))); kept.msgID != want {
			t.Fatalf("the copy of the send naming PRIV is stored under %q, want %q (bus.KeptMsgID of the default lane in PRIV's form)", kept.msgID, want)
		}
		stored := storedMessageAt(t, rig, inPriv(timedOf(role)), kept.seq)
		if want := (bus.Keep{For: privateKeepFor, Key: contracts.AgentSendDedupeKey(privateKeepTarget, "orphan-private")}); stored.Keep != want {
			t.Fatalf("the copy's keep headers read %+v, want %+v", stored.Keep, want)
		}
		if want := stored.Time.Add(privateKeepFor).UnixMilli(); private.KeptUntil != want {
			t.Fatalf("kept_until = %d, want %d (the copy's store time plus three hours)", private.KeptUntil, want)
		}
		requireNothingPublic(t, rig, before, "the copy of the send naming PRIV", private.EventID)

		awaitKeptHandoversIdle(t, rig.deps.delivery, role)
		outcomes, err := handOverKeptLanes(ctx, cfg(), []keptLane{lane}, time.Now)
		if err != nil || len(outcomes) != 1 || outcomes[0].handover.resolved != roles.Live || outcomes[0].handover.waiting != kept.seq {
			t.Fatalf("the handover of the 180-minute lane ended %+v (%v), want %s resolved live and the walk waiting at %d", outcomes, err, privateKeepOrphanHolder, kept.seq)
		}
		requireNoForward(t, rig, before, "the copy of PRIV, to a holder that does not see PRIV", private.EventID)
		lanes, err := keptRoleLanes(ctx, cfg(), role)
		if want := []keptLane{{role: role}, lane}; err != nil || !slices.Equal(lanes, want) {
			t.Fatalf("role %s's lanes are %v (%v), want %v: the two forms of its 180-minute lane read as one", role, lanes, err, want)
		}

		heirToken := rig.token(privateKeepOrphanHeir, privateKeepPerson, privateKeepPrivate)
		rig.startSession(t, heirToken, privateKeepOrphanHeir)
		rig.claim(t, heirToken, privateKeepOrphanHeir, role, "")
		requireForwardStored(t, rig, before, "the copy of PRIV, handed to a holder that sees PRIV", private.EventID, agentIn(privateKeepPrivate, privateKeepOrphanHeir), kept.item.Topic)
	})

	t.Run("takeover", func(t *testing.T) {
		const role = privateKeepTaken
		previousToken := rig.token(privateKeepTakenFrom, privateKeepPerson, privateKeepPrivate)
		rig.register(t, previousToken, privateKeepTakenFrom)
		rig.claim(t, previousToken, privateKeepTakenFrom, role, "")
		before := rig.lastSeq(t)
		sent := asDispatch(t, "send", markedSendFields(role, privateKeepTakenFrom, privateKeepPrivate, "taken-private", "a message of PRIV its holder never reads"))
		requireStatus(t, sent, http.StatusOK, "Dispatch's send naming PRIV to the holder of "+role)
		event := eventOf(t, sent)
		forward := requireStoredOn(t, rig, before, "the send to the role's holder", agentCopyOf(event), agentIn(privateKeepPrivate, privateKeepTakenFrom))
		key := contracts.AgentSendDedupeKey(privateKeepTakenFrom, "taken-private")
		if got := storedMessageAt(t, rig, forward.subject, forward.seq).Keep; got != (bus.Keep{For: privateKeepFor, Key: key}) {
			t.Fatalf("the send's keep headers read %+v, want three hours under %s", got, key)
		}

		takerToken := rig.token(privateKeepTaker, privateKeepPerson, privateKeepPrivate)
		rig.startSession(t, takerToken, privateKeepTaker)
		taken := rig.lastSeq(t)
		rig.claim(t, takerToken, privateKeepTaker, role, "")
		original := strings.TrimPrefix(forward.item.DedupeKey, contracts.RoleForwardDedupePrefix)
		copied := requireStoredOn(t, rig, taken, "the takeover's copy of the unread send", func(message privateRigStored) bool {
			return keptCopyOf(event)(message) && message.item.DedupeKey != forward.item.DedupeKey
		}, inPriv(timedOf(role)))
		if want := takenFrameMsgID(original, inPriv(bus.KeptRoleSubject(role)), forward.seq); copied.msgID != want {
			t.Fatalf("the takeover's copy is stored under %q, want %q: the id of the frame's copy on the default lane in PRIV's form", copied.msgID, want)
		}
		if copied.item.DedupeKey != takenFrameDedupeKey(original, forward.seq) {
			t.Fatalf("the takeover's copy carries key %q, want the copy key %q", copied.item.DedupeKey, takenFrameDedupeKey(original, forward.seq))
		}
		if got := storedMessageAt(t, rig, copied.subject, copied.seq).Keep; got != (bus.Keep{For: privateKeepFor, Key: key}) {
			t.Fatalf("the takeover's copy's keep headers read %+v, want the send's three hours under %s", got, key)
		}
		if got := takenFrameOriginal(copied.item, copied.msgID, copied.subject); got.DedupeKey != original {
			t.Fatalf("an exception about the takeover's copy names key %q, want the send's own key %q", got.DedupeKey, original)
		}
		requireForwardStored(t, rig, taken, "the takeover's copy, handed to the role's new holder", event, agentIn(privateKeepPrivate, privateKeepTaker), forward.item.Topic)
		requireNothingPublic(t, rig, before, "the send naming PRIV and its takeover copy", event)
	})

	t.Run("withdrawal_and_relay", func(t *testing.T) {
		const role = privateKeepWithdrawn
		frame := newEnvelope("agent", contracts.RoleTopicPrefix+role, "a late forward of PRIV to a role of no project")
		frame.DedupeKey = contracts.RoleForwardDedupePrefix + "private-keep-withdrawn-" + frame.EventID
		keep := bus.Keep{For: privateKeepFor, Key: bus.PublishDedupePrefix + "private-keep-withdrawn"}
		held := agentIn(privateKeepPrivate, privateKeepLateHolder)
		before := rig.lastSeq(t)
		ack, err := rig.harness.client.PublishStoredAckKeptFor(ctx, held, frame, bus.ForwardMsgID(frame.DedupeKey, held), keep)
		if err != nil || ack.Duplicate {
			t.Fatalf("store the late forward on %s: %+v, %v; want it stored", held, ack, err)
		}
		withdrawn, err := withdrawLateForward(ctx, cfg(), role, privateKeepPrivate, privateKeepLateHolder, frame, ack.Sequence, keep)
		if err != nil || !withdrawn {
			t.Fatalf("the withdrawal of the late forward answered withdrawn %t, %v; want it withdrawn: no session holds %s", withdrawn, err, role)
		}
		key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
		mark := requireStoredOn(t, rig, before, "the withdrawal mark", keptCopyOf(frame.EventID), inPriv(timedOf(role)))
		if want := withdrawnFrameKeyPrefix + takenFrameDedupeKey(key, ack.Sequence); mark.item.DedupeKey != want {
			t.Fatalf("the withdrawal mark carries key %q, want %q", mark.item.DedupeKey, want)
		}
		if want := takenFrameMsgID(key, inPriv(bus.KeptRoleSubject(role)), ack.Sequence); mark.msgID != want {
			t.Fatalf("the withdrawal mark is stored under %q, want %q: the id the frame's copy takes", mark.msgID, want)
		}
		if got := storedMessageAt(t, rig, mark.subject, mark.seq).Keep; got != keep {
			t.Fatalf("the withdrawal mark's keep headers read %+v, want the frame's %+v", got, keep)
		}
		if err := relayCopyFrame(ctx, cfg(), role, privateKeepPrivate, frame, ack.Sequence, keep); err != nil {
			t.Fatalf("the relay's copy of the withdrawn frame: %v", err)
		}
		var onLanes []privateRigStored
		for _, message := range rig.storedSince(t, before) {
			if keptCopyOf(frame.EventID)(message) {
				onLanes = append(onLanes, message)
			}
		}
		if len(onLanes) != 1 || onLanes[0].seq != mark.seq {
			t.Fatalf("the role's lanes hold %v of the withdrawn frame, want the mark alone at %d on %s: the relay's copy meets it", subjectsOf(onLanes), mark.seq, mark.subject)
		}
		if isMark, err := keptMarkAt(ctx, cfg(), mark.subject, mark.seq); err != nil || !isMark {
			t.Fatalf("the message at %d on %s reads as a withdrawal mark = %t (%v), want true", mark.seq, mark.subject, isMark, err)
		}
	})

	t.Run("relay_of_a_withheld_frame", func(t *testing.T) {
		const role = privateKeepRelayed
		refuserToken := rig.token(privateKeepRefuser, privateKeepPerson, privateKeepPrivate)
		refusing := &privateSession{id: privateKeepRefuser, token: refuserToken, standIn: startSessionStandIn(t, rig.adminURL, privateKeepRefuser, answerNak)}
		rig.register(t, refuserToken, privateKeepRefuser)
		rig.claim(t, refuserToken, privateKeepRefuser, role, "")
		before := rig.lastSeq(t)
		sent := asDispatch(t, "send", markedSendFields(role, privateKeepRefuser, privateKeepPrivate, "relayed-private", "a message of PRIV its holder refuses until it no longer sees PRIV"))
		requireStatus(t, sent, http.StatusOK, "Dispatch's send naming PRIV to the holder of "+role)
		event := eventOf(t, sent)
		forward := requireStoredOn(t, rig, before, "the send to the role's holder", agentCopyOf(event), agentIn(privateKeepPrivate, privateKeepRefuser))
		refusing.awaitFrame(t, event)
		rig.register(t, rig.namedToken(privateKeepRefuser, privateKeepPerson, privateKeepPublic), privateKeepRefuser)
		copied := requireStoredOn(t, rig, before, "the relay's copy of the withheld frame", keptCopyOf(event), inPriv(timedOf(role)))
		original := strings.TrimPrefix(forward.item.DedupeKey, contracts.RoleForwardDedupePrefix)
		if want := takenFrameMsgID(original, inPriv(bus.KeptRoleSubject(role)), forward.seq); copied.msgID != want {
			t.Fatalf("the relay's copy is stored under %q, want %q", copied.msgID, want)
		}
		if got, want := storedMessageAt(t, rig, copied.subject, copied.seq).Keep, (bus.Keep{For: privateKeepFor, Key: contracts.AgentSendDedupeKey(privateKeepRefuser, "relayed-private")}); got != want {
			t.Fatalf("the relay's copy's keep headers read %+v, want the send's %+v", got, want)
		}
		heirToken := rig.token(privateKeepRelayHeir, privateKeepPerson, privateKeepPrivate)
		rig.startSession(t, heirToken, privateKeepRelayHeir)
		handed := rig.lastSeq(t)
		rig.claim(t, heirToken, privateKeepRelayHeir, role, "")
		// A handover that read the refuser's record before this listener's copy of it lost PRIV
		// may hand the copy to the refuser once more, in PRIV's form, which its relay withholds
		// again; the heir's own subject is the one this row reads.
		requireStoredOn(t, rig, handed, "the relay's copy, handed to the role's next holder", func(message privateRigStored) bool {
			return message.item.EventID == event && contracts.PublicForm(message.subject) == contracts.LegacyAgentSubject(privateKeepRelayHeir)
		}, agentIn(privateKeepPrivate, privateKeepRelayHeir))
	})

	t.Run("expiry", func(t *testing.T) {
		const role = privateKeepExpiring
		before := rig.lastSeq(t)
		sent := keptAnswer(t, asDispatch(t, "send", markedSendFields(role, privateKeepTarget, privateKeepPrivate, "expiring-private", "a message of PRIV no session takes")), "Dispatch's send naming PRIV to "+role)
		kept := requireStoredOn(t, rig, before, "the copy of the send naming PRIV", keptCopyOf(sent.EventID), inPriv(timedOf(role)))
		stored := storedMessageAt(t, rig, kept.subject, kept.seq)
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)
		ended := cfg()
		ended.now = func() time.Time { return stored.Time.Add(privateKeepFor + time.Minute) }
		outcomes, err := handOverKeptLanes(ctx, ended, []keptLane{{role: role, keepFor: privateKeepFor}}, ended.now)
		if err != nil || len(outcomes) != 1 || outcomes[0].handover.waiting != 0 {
			t.Fatalf("the handover at 3h1m ended %+v (%v), want the lane's one copy ended", outcomes, err)
		}
		notice := requireStoredOn(t, rig, before, "the expiry notice", func(message privateRigStored) bool {
			return contracts.PublicForm(message.subject) == bus.KeptExpiredSubject(role)
		}, inPriv(bus.KeptExpiredSubject(role)))
		var told bus.KeptCopyExpiry
		if err := json.Unmarshal(notice.data, &told); err != nil {
			t.Fatalf("decode the expiry notice: %v", err)
		}
		if key := contracts.AgentSendDedupeKey(privateKeepTarget, "expiring-private"); told.KeepFor != "3h0m0s" || told.DedupeKey != key || told.Sequence != kept.seq {
			t.Fatalf("the expiry notice is %+v, want the copy at %d kept for 3h0m0s under the send's key %s", told, kept.seq, key)
		}
	})
}

// dispatchCaller is a call of the rig's message routes as Dispatch makes one: under the identity
// token of the principal the routes take Dispatch's own fields from (rigDispatchPrincipal, which
// the row names on its routes with useDispatchPrincipal), on a rig built with bearers. Each call
// is the calling row's.
func dispatchCaller(t *testing.T, rig *privateRig) func(t *testing.T, path string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	token := rig.cluster.token(t, rigDispatchPrincipal)
	return func(t *testing.T, path string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.callBearer(t, http.MethodPost, token, "/v1/messages/"+path, string(mustJSON(t, fields)))
	}
}

// markedSendFields is the body of Dispatch's send of message to target marked with role, kept for
// three hours under key, naming project when it is not empty.
func markedSendFields(role, target, project, key, message string) map[string]any {
	fields := map[string]any{"source": "dispatch", "message": message, "keep_for": "3h", "idempotency_key": key, "role": role, "target_session": target}
	if project != "" {
		fields["project"] = project
	}
	return fields
}

// keptAnswer is answer, which must be a 202 kept, decoded.
func keptAnswer(t *testing.T, answer *httptest.ResponseRecorder, what string) hourAnswer {
	t.Helper()
	requireStatus(t, answer, http.StatusAccepted, what)
	var kept hourAnswer
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || !kept.Kept || kept.EventID == "" {
		t.Fatalf("%s answered %s (%v), want 202 kept with its event", what, answer.Body.String(), err)
	}
	return kept
}

// keptCopyOf takes a message of event stored on a role's default or keep-time lane, in either
// form: a kept copy, a takeover's copy or a withdrawal mark, and no cursor or expiry notice.
func keptCopyOf(event string) func(privateRigStored) bool {
	return func(message privateRigStored) bool {
		lane := contracts.PublicForm(message.subject)
		return message.item.EventID == event && (strings.HasPrefix(lane, bus.KeptRoleSubjectPrefix) || strings.HasPrefix(lane, bus.KeptRoleForPrefix))
	}
}

// agentCopyOf takes a message of event stored on an agent subject in either form.
func agentCopyOf(event string) func(privateRigStored) bool {
	return func(message privateRigStored) bool {
		return message.item.EventID == event && strings.HasPrefix(contracts.PublicForm(message.subject), contracts.AgentTopicPrefix)
	}
}

// storedMessageAt is the message the stream holds at seq on subject as the listener reads a stored
// message (bus.Client.NextStoredMessage): its store time and its keep headers among it.
func storedMessageAt(t *testing.T, rig *privateRig, subject string, seq uint64) bus.StoredMessage {
	t.Helper()
	stored, err := rig.harness.client.NextStoredMessage(testwait.Context(t), subject, seq)
	if err != nil || stored.Sequence != seq {
		t.Fatalf("read the message at %d on %s: read %d (%v)", seq, subject, stored.Sequence, err)
	}
	return stored
}

// awaitCachedSight waits until cfg's copy of sessionID's record is live and lists project when
// sees, or does not list it otherwise: a kept lane's handover reads its holder from that copy
// first (cachedThenLeaderHolderSessions), so a row that changes what a holder sees waits for it.
func awaitCachedSight(t *testing.T, cfg *listenerDeliveryHandlerConfig, sessionID, project string, sees bool) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the listener's copy of %s's record to read it live and seeing %s = %t", sessionID, project, sees), func() bool {
		entry, state := cfg.sessions.Lookup(sessionID)
		return state == session.Live && slices.Contains(entry.Projects, project) == sees
	})
}
