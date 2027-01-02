package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	} else if copies[0].Subject != "notifications.envoy.kept.for.180.role."+role || copies[0].MsgID != bus.KeptMsgID(bus.MsgIDKey(contracts.Envelope{Source: first.Source, DedupeKey: first.DedupeKey}).String(), role) {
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
	if want := fmt.Sprintf("%s:after:%d", bus.KeptMsgID(bus.MsgIDKey(contracts.Envelope{Source: first.Source, DedupeKey: first.DedupeKey}).String(), role), ninety[0].Sequence); defaults[0].MsgID != want {
		t.Errorf("message ID after expiry = %q, want %q", defaults[0].MsgID, want)
	}
}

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

// TestKeepTimeLanesDrainAndSweepEachLane drains a role's other keep-time lanes on a claim while one
// is busy, then that lane in order; and runs a pass whose read past the default lane's first copy
// closes the pass's client. The hook closes the client, not only its connection: the client dials a
// replacement for a lost connection at once and its later reads wait for it, so they would get
// answers.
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
		relay.pause(fmt.Sprintf(`{"seq":%d,"next_by_subj":"notifications.envoy.kept.`, before.sequence+1), 1, faulty.Close)
		cfg := listener.cfg
		cfg.client = faulty
		sweep := newKeptRoleSweep()
		sweepAgain(t, cfg, sweep)
		if got := rig.count(sweepWalkedSeries); got != 1 {
			t.Errorf("the failed scan read %d of four copies, want exactly the first copy", got)
		}
		// The pass cannot read back the newest kept message, which its next walk would start past, so
		// it keeps no state: the next pass walks every kept copy again.
		if sweep.mark.Sequence != 0 || len(sweep.held.open) != 0 {
			t.Errorf("the pass whose connection closed left the sweep through %d with the stretches %+v, want neither: the next pass walks every kept copy again", sweep.mark.Sequence, sweep.held.open)
		}
		if _, found, err := listener.cfg.client.ReadKeptSweepStart(rig.ctx); err != nil || found {
			t.Errorf("after a pass whose connection closed the stream holds a recorded sweep state (found %v, %v), want none", found, err)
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

// TestAStretchReadThatStartsBelowTheStreamsFirstSequenceLeavesTheStretchOpen runs a first pass
// and, with a read floor one second back set two seconds later, keeps an ended copy on a role's
// lane and then two more copies, both past their hour. The next pass's last read lies below the
// floor, so it lists the lanes and reads the role's open stretch from past the cursor, and the test
// holds at a proxy that stretch read's read of the kept prefix from the first of the two copies
// (NextKeptMessage reads from one kept message to the next). While the read waits, the stream
// removes every message below the second copy, as age removes them, so the server answers it with
// the second copy. The pass cannot show that the stream held the read's start, so the stretch must
// stay open over the first copy, and the drain the pass hands the lane to must give that copy up in
// a notice before it ends the second. The control row removes nothing: the drain ends both copies,
// and no notice is stored.
func TestAStretchReadThatStartsBelowTheStreamsFirstSequenceLeavesTheStretchOpen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		removed bool
	}{
		{name: "control: the stream still holds the read's start"},
		{name: "the stream removes the read's start while the read waits", removed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			proxy := testnats.StartProxy(t, uri)
			rig := newHourRigEach(t, [2]string{proxy.URL(), uri})
			direct := rig.listeners[1].harness.client
			const role = "sweep-stretch-read-below-first"
			const stretchReadsSeries = "test_role_kept_sweep_stretch_reads"
			keepEnded(t, direct, role+"-before", 0)
			testwait.Receive(t, "listener 0's first pass, which walks the kept copies from the stream's start", rig.startPass(0))
			if _, err := direct.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(rig.ctx)); err != nil {
				t.Fatalf("store a message past the first pass's end: %v", err)
			}
			time.Sleep(2 * time.Second)
			rig.listeners[0].cfg.keptFloorAge = time.Second
			keepEnded(t, direct, role, 0)
			gone := rig.keep(role, outboxCopy(role, "", "The copy the stream removes"))
			answer := rig.keep(role, outboxCopy(role, "", "The copy the read answers"))
			rig.holdClock(answer.stored.Add(time.Hour + time.Minute))
			prefix, err := json.Marshal(bus.KeptTopicPrefix + ">")
			if err != nil {
				t.Fatal(err)
			}
			read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, fmt.Sprintf(`{"seq":%d,"next_by_subj":%s`, gone.sequence, prefix))
			t.Cleanup(read.Release)
			stretchReads := rig.count(stretchReadsSeries)
			ended := rig.startPass(0)
			testwait.Receive(t, "the pass's read of the kept prefix from role "+role+"'s first copy", read.Held())
			if row.removed {
				if err := direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: answer.sequence}, natsgo.Context(rig.ctx)); err != nil {
					t.Fatalf("remove the messages below %d from the stream, as age removes them: %v", answer.sequence, err)
				}
			}
			read.Release()
			testwait.Receive(t, "the pass and the drain it handed role "+role+" to", ended)
			if reads := rig.count(stretchReadsSeries) - stretchReads; reads == 0 {
				t.Fatalf("the pass whose last read lies below the floor made no read of the lanes it listed, want its reads of role %s's lane head and open stretch", role)
			}

			first, err := direct.FirstStoredSequence(rig.ctx)
			if err != nil {
				t.Fatalf("read the stream's first sequence: %v", err)
			}
			cursor, err := direct.ReadKeptRoleCursorAt(rig.ctx, role, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's cursor: %v", role, err)
			}
			notices := givenUpNoticesOf(t, direct, role)
			expired := rig.expiryNotices(role)
			t.Logf("role %s's copies at %d and %d; the stream's first sequence %d; the cursor %+v; given-up notices %+v; %d expiry notices", role, gone.sequence, answer.sequence, first, cursor.Cursor, notices, len(expired))
			if row.removed && first <= gone.sequence {
				t.Fatalf("UNKNOWN: the stream's first sequence is %d after the purge, not past the copy at %d", first, gone.sequence)
			}
			if cursor.Cursor.Kept < gone.sequence {
				t.Fatalf("UNKNOWN: the drain left the cursor at %d, short of the copy at %d, so nothing passed it", cursor.Cursor.Kept, gone.sequence)
			}
			if !row.removed {
				if len(notices) != 0 || len(expired) != 2 {
					t.Fatalf("with both copies in the stream the drain stored given-up notices %+v and %d expiry notices, want none and two", notices, len(expired))
				}
				return
			}
			covered := slices.ContainsFunc(notices, func(n bus.KeptLaneGivenUp) bool { return n.From <= gone.sequence && gone.sequence <= n.Through })
			if len(notices) != 1 || !covered {
				t.Fatalf("the cursor passed the copy at %d, which the stream removed while the pass's read from it waited, with given-up notices %+v, want one covering it", gone.sequence, notices)
			}
		})
	}
}

func storeInterleavedLaneCopy(t *testing.T, rig *hourRig, role, subject, keepFor, label string) bus.StoredMessage {
	t.Helper()
	item := listenerCopy(role, "", label)
	if keepFor != "" {
		item.Source = "dispatch"
	}
	msg := natsgo.NewMsg(subject)
	msg.Data = mustJSON(t, item)
	msg.Header.Set(natsgo.MsgIdHdr, bus.KeptMsgID(bus.MsgIDKey(item).String(), role))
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

type laneLookupResult struct {
	lanes []keptLane
	err   error
}

func startLaneLookup(t *testing.T, ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) <-chan laneLookupResult {
	t.Helper()
	guard := heldKeptRoleGuard(t, newRoleKeepGuards(), role)
	done := make(chan laneLookupResult, 1)
	go func() {
		lanes, err := keptRoleLanes(bus.WithLockHeld(ctx), cfg, role, guard)
		done <- laneLookupResult{lanes, err}
	}()
	return done
}

func heldKeptRoleGuard(t *testing.T, guards *roleKeepGuards, role string) *keptRoleGuard {
	t.Helper()
	guard := &keptRoleGuard{take: func(ctx context.Context) (func(), bool) { return guards.hold(ctx, role) }}
	if !guard.retake(testwait.Context(t)) {
		t.Fatalf("take role %s's guard", role)
	}
	return guard
}

func reportsInline(report func()) { report() }

func laneLookupClient(t *testing.T) (*listenerRelay, *bus.Client, *bus.Client) {
	t.Helper()
	_, uri := testnats.Start(t)
	direct, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	relay := startListenerRelay(t, uri)
	client, err := bus.Connect([]string{relay.relayed}, bus.WithPromptReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return relay, client, direct
}

func TestAKeptLaneLookupLostWithItsConnectionIsSentAgain(t *testing.T) {
	t.Parallel()
	relay, client, direct := laneLookupClient(t)
	const role = "lookup-reconnect"
	subject := bus.KeptRoleForSubject(90*time.Minute, role)
	if _, err := direct.JS().Publish(subject, []byte("copy"), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	cfg := listenerDeliveryHandlerConfig{client: client, clock: clocktest.New(time.Now()), logger: logging.NewWithWriter("test", &logs)}
	relay.arm(bus.KeptRoleForSubjects(role), 1)
	done := startLaneLookup(t, testwait.Context(t), cfg, role)
	testwait.Receive(t, "the lookup to reach the relay", relay.swallowed)
	relay.drop()
	result := testwait.Receive(t, "the lookup to finish after reconnect", done)
	reportKeptRoleDrain(cfg, role, result.err)
	want := []keptLane{{role: role}, {role: role, keepFor: 90 * time.Minute}}
	if result.err != nil || !slices.Equal(result.lanes, want) {
		t.Fatalf("lookup after reconnect = %v, %v; want %v and no error", result.lanes, result.err, want)
	}
	if errorLine.MatchString(logs.String()) {
		t.Fatalf("lookup after reconnect logged ERROR: %s", logs.String())
	}
}

func TestAKeptLaneLookupThatFailsOtherwiseIsNotSentAgain(t *testing.T) {
	t.Parallel()
	relay, client, direct := laneLookupClient(t)
	if err := direct.JS().DeleteStream(bus.Stream, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	const role = "lookup-error"
	trigger := bus.KeptRoleForSubjects(role)
	relay.pause(trigger, 2, cancel)
	cfg := listenerDeliveryHandlerConfig{client: client, clock: clocktest.New(time.Now())}
	result := testwait.Receive(t, "the failed lookup to return", startLaneLookup(t, ctx, cfg, role))
	relay.mu.Lock()
	attempts := 0
	for _, link := range relay.links {
		attempts += bytes.Count(link.seen, []byte(trigger))
	}
	relay.mu.Unlock()
	if !errors.Is(result.err, natsgo.ErrStreamNotFound) || attempts != 1 {
		t.Fatalf("lookup of missing stream = %v after %d attempts; want stream-not-found after one attempt", result.err, attempts)
	}
}

func dropLookupAndKeepHold(relay *listenerRelay) {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	for _, link := range relay.links {
		_ = link.client.Close()
		if link.server != nil {
			_ = link.server.Close()
		}
	}
	relay.links = nil
}

type discoveryDeadlineClock struct {
	*clocktest.Fake
	once     sync.Once
	observed chan struct{}
}

func (c *discoveryDeadlineClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	bounded, cancel := c.Fake.WithTimeout(ctx, d)
	return discoveryDeadlineContext{Context: bounded, clock: c}, cancel
}

type discoveryDeadlineContext struct {
	context.Context
	clock *discoveryDeadlineClock
}

func (ctx discoveryDeadlineContext) Err() error {
	err := ctx.Context.Err()
	if err == context.DeadlineExceeded {
		ctx.clock.once.Do(func() { close(ctx.clock.observed) })
	}
	return err
}

func TestAKeptLaneLookupLostUntilItsWindowEndsEndsAtTheWindow(t *testing.T) {
	t.Parallel()
	relay, client, _ := laneLookupClient(t)
	fake := clocktest.New(time.Now())
	deadline := fake.Now().Add(roleKeepDrainWindow)
	checkDeadline := func() {
		t.Helper()
		if armed := fake.Armed(); !slices.Contains(armed, deadline) {
			t.Fatalf("discovery deadlines = %v, want original deadline %v", armed, deadline)
		}
	}
	witness := &discoveryDeadlineClock{Fake: fake, observed: make(chan struct{})}
	cfg := listenerDeliveryHandlerConfig{client: client, clock: witness}
	const role = "lookup-window"
	trigger := bus.KeptRoleForSubjects(role)
	relay.arm(trigger, 1)
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, stop := clock.WithShownDeadline(parent)
	defer stop()
	done := startLaneLookup(t, ctx, cfg, role)
	testwait.Receive(t, "the first lookup to reach the relay", relay.swallowed)
	checkDeadline()
	for lost := range 2 {
		fake.Advance(roleKeepDrainWindow / 3)
		dropLookupAndKeepHold(relay)
		testwait.Until(t, "the next lookup to reach the relay or discovery to return", func() (string, bool) {
			select {
			case result := <-done:
				t.Fatalf("discovery ended after %d lost lookups: %v", lost+1, result.err)
			case <-relay.swallowed:
				return "", true
			default:
				return "next lookup not yet sent", false
			}
			return "", false
		})
		checkDeadline()
	}
	fake.Advance(roleKeepDrainWindow - 2*(roleKeepDrainWindow/3))
	result := testwait.Receive(t, "discovery to end at its window", done)
	select {
	case <-witness.observed:
	default:
		t.Fatal("the lookup returned without observing the discovery clock's deadline")
	}
	if !errors.Is(result.err, context.DeadlineExceeded) || !slices.Equal(result.lanes, []keptLane{{role: role}}) {
		t.Fatalf("lookup at window = %v, %v; want default lane and deadline error", result.lanes, result.err)
	}
}
