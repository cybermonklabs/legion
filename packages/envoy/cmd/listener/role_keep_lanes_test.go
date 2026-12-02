package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestARepeatOfAKeptSendStoresOneCopy checks the stored copy's deadline and the same
// message ID on every lane while a copy waits, then checks that a finished copy can be kept again.
func TestARepeatOfAKeptSendStoresOneCopy(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	listener := rig.listeners[0]
	useDispatchPrincipal(listener.route, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := messageRoutesMux(t, listener.route, issuer, nil)
	token := issuer.token(t, rigDispatchPrincipal)
	const role, sender, holder = "repeat-kept-lanes", "ses_repeat_lanes_sender", "ses_repeat_lanes_holder"
	fields := roleMessage(role, sender, "Keep one copy at a time")
	fields["idempotency_key"] = "repeat-kept-lanes"
	keep := func(keepFor string) hourAnswer {
		t.Helper()
		if keepFor == "" {
			delete(fields, "keep_for")
		} else {
			fields["keep_for"] = keepFor
		}
		response := postMessage(mux, "publish", token, mustJSON(t, fields))
		var answer hourAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusAccepted || !answer.Kept {
			t.Fatalf("publish with keep_for %q = %d %s (%v), want 202 kept", keepFor, response.Code, response.Body, err)
		}
		rig.settle(role)
		return answer
	}
	first := keep("3h")
	// Locate the first stored copy by its event ID so the repeat itself is exercised even if
	// the listener still puts the first copy on the default lane.
	var firstAt time.Time
	for _, filter := range []string{"notifications.envoy.kept.for.*.role." + role, "notifications.envoy.kept.role." + role} {
		for _, stored := range rig.stored(filter) {
			var item contracts.Envelope
			if err := json.Unmarshal(stored.Data, &item); err != nil {
				t.Fatalf("decode kept copy: %v", err)
			}
			if item.EventID == first.EventID {
				firstAt = stored.Time
			}
		}
	}
	if firstAt.IsZero() {
		t.Fatal("the stream did not store the first copy")
	}
	rig.holdClock(firstAt.Add(30 * time.Minute))
	for _, keepFor := range []string{"90m", ""} {
		repeat := keep(keepFor)
		if want := firstAt.Add(3 * time.Hour).UnixMilli(); repeat.KeptUntil != want || first.KeptUntil != want {
			t.Errorf("first and repeat (%q) deadlines = %d and %d, want both %d", keepFor, first.KeptUntil, repeat.KeptUntil, want)
		}
	}
	legacy := "notifications.envoy.kept.role." + role
	timed := "notifications.envoy.kept.for.*.role." + role
	copies := rig.stored(timed)
	if defaults := rig.stored(legacy); len(copies) != 1 || len(defaults) != 0 {
		t.Errorf("a repeat left %d timed copies and %d default copies, want one timed copy alone", len(copies), len(defaults))
	} else if copies[0].Subject != "notifications.envoy.kept.for.180.role."+role || copies[0].MsgID != bus.KeptMsgID(first.DedupeKey, role) {
		t.Errorf("first copy is on %s under %q, want the 180-minute lane and the unchanged message ID", copies[0].Subject, copies[0].MsgID)
	}

	frames := startStandIn(t, rig.uri, holder)
	rig.claim(listener, holder, role, liveRoleActEntry)
	if got := expectFrames(t, frames, 1)[0]; got.EventID != first.EventID {
		t.Fatalf("holder received %s, want first copy %s", got.EventID, first.EventID)
	}
	rig.settle(role)
	rig.deregister(listener, holder)
	second := keep("90m")
	ninety := rig.stored("notifications.envoy.kept.for.90.role." + role)
	if len(ninety) != 1 || second.EventID == first.EventID || second.KeptUntil != ninety[0].Time.Add(90*time.Minute).UnixMilli() {
		t.Fatalf("repeat after the forward = %+v, with %d copies on the 90-minute lane; want one new copy and its own deadline", second, len(ninety))
	}
	if len(copies) == 1 {
		if want := fmt.Sprintf("%s:after:%d", copies[0].MsgID, copies[0].Sequence); ninety[0].MsgID != want {
			t.Errorf("message ID after forward = %q, want %q", ninety[0].MsgID, want)
		}
	}
	rig.holdClock(ninety[0].Time.Add(91 * time.Minute))
	third := keep("")
	defaults := rig.stored(legacy)
	if len(defaults) != 1 || third.EventID == second.EventID || third.KeptUntil != defaults[0].Time.Add(time.Hour).UnixMilli() {
		t.Fatalf("repeat after the deadline = %+v, with %d copies on the default lane; want one new copy and its own deadline", third, len(defaults))
	}
	if want := fmt.Sprintf("%s:after:%d", bus.KeptMsgID(first.DedupeKey, role), ninety[0].Sequence); defaults[0].MsgID != want {
		t.Errorf("message ID after expiry = %q, want %q", defaults[0].MsgID, want)
	}
}

// TestCopiesOfDifferentKeepTimesEndEachAtItsOwnEnd checks that a waiting 3-hour copy
// neither delays expiry notices and dead letters nor lets the shorter copies go stale.
func TestCopiesOfDifferentKeepTimesEndEachAtItsOwnEnd(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	listener := rig.listeners[0]
	useDispatchPrincipal(listener.route, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := messageRoutesMux(t, listener.route, issuer, nil)
	token := issuer.token(t, rigDispatchPrincipal)
	const role, sender, holder = "kept-different-ends", "ses_different_ends_sender", "ses_different_ends_holder"
	keep := func(keepFor string) hourAnswer {
		t.Helper()
		fields := roleMessage(role, "", keepFor)
		fields["source"], fields["keep_for"], fields["idempotency_key"] = "dispatch", keepFor, "different-ends-"+keepFor
		response := postMessage(mux, "publish", token, mustJSON(t, fields))
		var answer hourAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusAccepted || !answer.Kept {
			t.Fatalf("publish with keep_for %q = %d %s (%v), want 202 kept", keepFor, response.Code, response.Body, err)
		}
		return answer
	}
	long := keep("3h")
	ordinary := rig.kept(listener, roleMessage(role, sender, "This session's copy keeps for one hour"))
	short := keep("30m")
	defaultCopy := rig.copyOf(role, ordinary.EventID)
	rig.settle(role)

	// The response names the deadline to millisecond precision. Move a minute past it, so
	// classification cannot depend on the sub-millisecond portion of the server's store time.
	sweep := newKeptRoleSweep()
	rig.holdClock(time.UnixMilli(short.KeptUntil).Add(time.Minute))
	sweepAgain(t, listener.cfg, sweep)
	notices := rig.expiryNotices(role)
	if len(notices) != 1 || notices[0].notice.EventID != short.EventID || notices[0].notice.DedupeKey != short.DedupeKey || notices[0].notice.KeepFor != "30m0s" {
		t.Errorf("after 31m, notices = %+v, want only the 30-minute copy's notice for key %q", notices, short.DedupeKey)
	}
	if got := rig.deadLetters(sender, ordinary.EventID); len(got) != 0 {
		t.Errorf("after 31m, session dead letters = %+v, want none", got)
	}
	if got := rig.envelopesOn(contracts.AgentTopicPrefix + ">"); len(got) != 0 {
		t.Errorf("after 31m with no holder, agent copies = %+v, want none", got)
	}
	rig.holdClock(defaultCopy.stored.Add(time.Hour + time.Minute))
	sweepAgain(t, listener.cfg, sweep)
	if got := rig.deadLetters(sender, ordinary.EventID); len(got) != 1 {
		t.Errorf("after 61m, session dead letters = %+v, want one for %s", got, ordinary.EventID)
	}
	if got := rig.expiryNotices(role); len(got) != 1 || got[0].notice.EventID != short.EventID {
		t.Errorf("after 61m, notices = %+v, want only the 30-minute copy's notice", got)
	}
	rig.holdClock(defaultCopy.stored.Add(2 * time.Hour))
	startStandIn(t, rig.uri, holder)
	rig.claim(listener, holder, role, liveRoleActEntry)
	rig.settle(role)
	if got := rig.envelopesOn(contracts.LegacyAgentSubject(holder)); len(got) != 1 || got[0].EventID != long.EventID {
		t.Errorf("at 2h the holder received %+v, want only the 3-hour copy %s", got, long.EventID)
	}
	if got := rig.count(hourExpiredStale); got != 0 {
		t.Errorf("stale drops = %d, want none", got)
	}
}

// TestKeepTimeLanesDrainAndSweepEachLane checks independent lane claims and expiry, and
// the one sweep position shared by the lanes even if a scan fails or one lane still holds a copy.
func TestKeepTimeLanesDrainAndSweepEachLane(t *testing.T) {
	t.Parallel()
	t.Run("claim drains other lanes while one is busy, then drains that lane in order", func(t *testing.T) {
		rig := newHourRig(t)
		listener := rig.listeners[0]
		const role, holder = "drain-interleaved-keep-lanes", "ses_drain_interleaved_lanes"
		short := "notifications.envoy.kept.for.30.role." + role
		long := "notifications.envoy.kept.for.180.role." + role
		legacy := "notifications.envoy.kept.role." + role
		storeInterleavedLaneCopy(t, rig, role, long, "3h", "long-first")
		storeInterleavedLaneCopy(t, rig, role, legacy, "", "default-first")
		short1 := storeInterleavedLaneCopy(t, rig, role, short, "30m", "short-first")
		storeInterleavedLaneCopy(t, rig, role, long, "3h", "long-second")
		storeInterleavedLaneCopy(t, rig, role, short, "30m", "short-second")
		legacy2 := storeInterleavedLaneCopy(t, rig, role, legacy, "", "default-second")
		claim := []byte(fmt.Sprintf(`{"kept":0,"claiming":%d}`, short1.Sequence))
		if _, err := rig.client().PublishCursorAt(rig.ctx, "notifications.envoy.kept.for.30.cursor."+role, claim, 0); err != nil {
			t.Fatalf("claim the first 30-minute copy from another walk: %v", err)
		}
		rig.holdClock(legacy2.Time)
		startStandIn(t, rig.uri, holder)
		rig.claim(listener, holder, role, liveRoleActEntry)
		rig.settle(role)
		keys := func() []string {
			t.Helper()
			var found []string
			for _, item := range rig.envelopesOn(contracts.LegacyAgentSubject(holder)) {
				found = append(found, item.PayloadSummary)
			}
			return found
		}
		assertPair := func(got []string, first, second string) {
			t.Helper()
			if i, j := slices.Index(got, first), slices.Index(got, second); i == -1 || j <= i {
				t.Errorf("forwards = %v, want %s before %s", got, first, second)
			}
		}
		got := keys()
		if len(got) != 4 {
			t.Errorf("forwards while the 30-minute lane is claimed = %v, want four copies from the other two lanes", got)
		}
		assertPair(got, "default-first", "default-second")
		assertPair(got, "long-first", "long-second")
		rig.holdClock(legacy2.Time.Add(bus.KeptRoleClaimWindow + time.Minute))
		sweepAgain(t, listener.cfg, newKeptRoleSweep())
		got = keys()
		if len(got) != 6 {
			t.Errorf("forwards after the claim ages out = %v, want the six copies", got)
		}
		assertPair(got, "short-first", "short-second")
	})

	t.Run("failed scan keeps the position and a waiting lane does not block other lanes", func(t *testing.T) {
		rig := newHourRig(t)
		listener := rig.listeners[0]
		const role = "sweep-interleaved-keep-lanes"
		short := "notifications.envoy.kept.for.30.role." + role
		long := "notifications.envoy.kept.for.180.role." + role
		before := rig.keep(role, outboxCopy(role, "", "First copy reached by the scan"))
		waiting := storeInterleavedLaneCopy(t, rig, role, long, "3h", "Still waiting")
		ends := storeInterleavedLaneCopy(t, rig, role, short, "30m", "short-expiry")
		after := rig.keep(role, outboxCopy(role, "", "Last copy reached by the scan"))
		rig.holdClock(ends.Time.Add(31 * time.Minute))

		relay := startListenerRelay(t, rig.uri)
		faulty, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the sweeping listener through the relay: %v", err)
		}
		t.Cleanup(func() { faulty.Close() })
		// Close only the scanning connection after its first read and before its second on the
		// default family. The context stays open, so a scan that reports completion can advance.
		relay.pause(fmt.Sprintf(`{"seq":%d,"next_by_subj":"notifications.envoy.kept.role.`, before.sequence+1), 1, faulty.Conn.Close)
		cfg := listener.cfg
		cfg.client = faulty
		sweep := newKeptRoleSweep()
		sweepAgain(t, cfg, sweep)
		if got := rig.count(sweepWalkedSeries); got != 1 {
			t.Errorf("the failed scan read %d of four copies, want exactly the first copy", got)
		}
		if sweep.from != 0 {
			t.Errorf("a failed scan moved the position to %d, want the original start", sweep.from)
		}

		sweepAgain(t, listener.cfg, sweep)
		if got := rig.expiryNotices(role); len(got) != 1 {
			t.Errorf("notices after the first complete scan = %d, want one while the default lane waits", len(got))
		} else if notice := got[0].notice; notice.Sequence != ends.Sequence || notice.DedupeKey != "publish.original-short-expiry" {
			t.Errorf("first notice = %+v, want the 30-minute expiry at %d with its header key", notice, ends.Sequence)
		}
		if sweep.from != before.sequence {
			t.Errorf("the default lane still waits, sweep starts at %d, want %d", sweep.from, before.sequence)
		}
		rig.holdClock(after.stored.Add(time.Hour + time.Minute))
		sweepAgain(t, listener.cfg, sweep)
		if got := rig.expiryNotices(role); len(got) != 3 || slices.ContainsFunc(got, func(notice storedNotice) bool { return notice.notice.Sequence == waiting.Sequence }) {
			t.Errorf("notices after the default keep ends = %d, want three expired copies and no notice for the 3-hour copy", len(got))
		}
		// The first completed pass took its heads before its handovers, so the next pass can
		// first see the earlier copy finished and advance to the waiting lane's oldest copy.
		sweepAgain(t, listener.cfg, sweep)
		if sweep.from != waiting.Sequence {
			t.Errorf("the waiting lane held the next scan at %d, want %d", sweep.from, waiting.Sequence)
		}
		walked := rig.count(sweepWalkedSeries)
		sweepAgain(t, listener.cfg, sweep)
		if got := rig.count(sweepWalkedSeries) - walked; got != 3 {
			t.Errorf("scan held at %d read %d copies, want all three from that position (through %d and %d)", waiting.Sequence, got, ends.Sequence, after.sequence)
		}
		rig.holdClock(waiting.Time.Add(3*time.Hour + time.Minute))
		sweepAgain(t, listener.cfg, sweep)
		got := rig.expiryNotices(role)
		if len(got) != 4 || got[len(got)-1].notice.Sequence != waiting.Sequence {
			t.Errorf("notices after the 3-hour keep = %d, want four with the 3-hour copy ending last", len(got))
		}
	})
}

// storeInterleavedLaneCopy writes a fixture directly so an automatic handover cannot settle a
// lane before the test installs its claim or starts its sweep.
func storeInterleavedLaneCopy(t *testing.T, rig *hourRig, role, subject, keepFor, label string) bus.StoredMessage {
	t.Helper()
	item := listenerCopy(role, "", label)
	msg := natsgo.NewMsg(subject)
	msg.Data = mustJSON(t, item)
	msg.Header.Set(natsgo.MsgIdHdr, bus.KeptMsgID(item.DedupeKey, role))
	if keepFor != "" {
		msg.Header.Set("Envoy-Keep-For", keepFor)
		msg.Header.Set("Envoy-Keep-Key", "publish.original-"+label)
	}
	ack, err := rig.client().JS().PublishMsg(msg, natsgo.Context(rig.ctx))
	if err != nil {
		t.Fatalf("store %s on %s: %v", label, subject, err)
	}
	stored, err := rig.client().LastStoredMessage(rig.ctx, subject)
	if err != nil || stored.Sequence != ack.Sequence {
		t.Fatalf("read %s from %s: sequence %d, %v; want sequence %d", label, subject, stored.Sequence, err, ack.Sequence)
	}
	return stored
}
