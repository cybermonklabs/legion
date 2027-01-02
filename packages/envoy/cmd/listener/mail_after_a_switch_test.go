package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const otherPrivEvent = "notifications.dispatch.issue.OTHER.OTHER-1.comment.created"

type switchRig struct {
	*privateRig
	clock    *clocktest.Fake
	switched time.Time
	relays   *sessionRelays
}

func newSwitchRig(t *testing.T) *switchRig {
	t.Helper()
	clk := clocktest.New(time.Now().Truncate(time.Millisecond))
	rig := newPrivateRigWith(t, privateRigOptions{now: clk.Now, nakDelay: 20 * time.Millisecond})
	return &switchRig{
		privateRig: rig, clock: clk, switched: clk.Now().Add(-20 * time.Second),
		relays: &sessionRelays{sessions: rig.deps.sessions, private: rig.private},
	}
}

func (r *switchRig) checkedAt(t *testing.T, sessionID string, checked time.Time, projects ...string) {
	t.Helper()
	if err := r.deps.sessions.Put(sessionID, session.SessionEntry{
		MachineID: "test-machine", Projects: projects, BrokerToken: true, ProjectsCheckedAt: checked.UnixMilli(),
	}); err != nil {
		t.Fatalf("store the entry of %s: %v", sessionID, err)
	}
}

func (r *switchRig) requireJudged(t *testing.T, when, sessionID, subject string, want frameAction) {
	t.Helper()
	msg := bus.SessionMessage{Subject: subject, Data: marshalListenerEnvelope(t, listenerTestEnvelope(subject, "judged-after-a-switch"))}
	live := r.relays.privateWithholds(sessionID, msg)
	if live.action != want {
		t.Errorf("%s, a message on %s for %s has action %d (%q), want %d", when, subject, sessionID, live.action, live.reason, want)
	}
	requireRecordedVerdict(t, when, r.relays, sessionID, msg, live)
}

func TestMailStoredTenSecondsAfterASwitchToPrivateNeverReachesAnAgentWhoseNextTokenLeavesTheProjectOut(t *testing.T) {
	t.Parallel()
	r := newCipherMailRigBeforeTheClick(t)
	const id = "ses_mail_switch_machine"
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, r.mint(t, id, true))
	before, _ := r.storeEvent(t, privEvent)
	requireFrames(t, stand.receive(t, 1), before)

	r.at(t, r.clock.Now().Add(time.Minute))
	switched := r.clock.Now()
	r.switchPrivate(t, "PRIV", switched)
	acks := watchAcks(t, r.url)
	for _, after := range []time.Duration{10*time.Second + time.Millisecond, 80 * time.Second} {
		r.at(t, switched.Add(after))
		r.read(t)
		_, seq := r.storeEvent(t, privEvent)
		public, _ := r.storeEvent(t, infraEvent)
		when := fmt.Sprintf("%s after the switch", after)
		requireMailWaits(t, acks, id, seq, when)
		requireMarkerFirst(t, id+" "+when, stand, public)
	}

	r.at(t, switched.Add(90*time.Second))
	r.register(t, id, r.mintPerson(t, mailPerson, id))
	r.awaitWithheld(t, withheldPrivateProject, 2, "PRIV's two messages, once the next token names no project")
	r.requirePrivateMail(t, id, stand)
}

func TestMailThatWaitsAfterASwitchToPrivateArrivesOnceAfterTheNextRegistrationThatNamesTheProject(t *testing.T) {
	t.Parallel()
	r := newCipherMailRigBeforeTheClick(t)
	const id = "ses_mail_switch_member"
	r.dispatch.SetRow("OTHER", projectaccesstest.Row{Visibility: "private", Owner: mailPerson})
	r.makePrivate(t, "OTHER")
	token := r.mintPerson(t, mailPerson, id, "OTHER", "PRIV")
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)

	r.at(t, r.clock.Now().Add(time.Minute))
	switched := r.clock.Now()
	r.switchPrivate(t, "PRIV", switched)
	r.at(t, switched.Add(11*time.Second))
	acks := watchAcks(t, r.url)
	private, seq := r.storeEvent(t, privEvent)
	other, _ := r.storeEvent(t, otherPrivEvent)
	public, _ := r.storeEvent(t, infraEvent)
	requireMailWaits(t, acks, id, seq, "11 seconds after the switch")
	requireFrames(t, stand.receive(t, 2), other, public)

	r.at(t, switched.Add(90*time.Second))
	r.checkedNow(t, id, func() { r.register(t, id, token) })
	r.requirePrivateMail(t, id, stand, private.EventID)
	if got := r.withheld(t, withheldPrivateProject); got != -1 {
		t.Errorf("%d messages were dropped for an agent whose token names both private projects, want none", got)
	}
}

func TestACheckCountsForAProjectFromTenSecondsAfterItsSwitchToPrivate(t *testing.T) {
	t.Parallel()
	const settles = 10 * time.Second
	for _, row := range []struct {
		name  string
		after time.Duration
		waits bool
	}{
		{"before the switch", -time.Second, true},
		{"at the switch", 0, true},
		{"a millisecond before the ten seconds are over", settles - time.Millisecond, true},
		{"ten seconds after the switch", settles, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newSwitchRig(t)
			const id = "ses_mail_switch_old_token"
			stand := startSessionStandIn(t, r.url, id, answerDone)
			r.switchPrivate(t, "PRIV", r.switched)
			register := func(checked time.Time) {
				t.Helper()
				token := mailTokenAt(r.privateRig, id, checked.UnixMilli(), "PRIV")
				requireStatus(t, r.subscribe(t, token, id, issueWild), http.StatusOK, "the registration with a token that names PRIV")
			}
			register(r.switched.Add(row.after))
			acks := watchAcks(t, r.url)
			private, seq := r.storeEvent(t, privEvent)
			public, _ := r.storeEvent(t, infraEvent)
			if !row.waits {
				requireFrames(t, stand.receive(t, 2), private, public)
				return
			}
			requireMailWaits(t, acks, id, seq, "after a check "+row.name)
			requireMarkerFirst(t, id, stand, public)
			register(r.clock.Now())
			(&cipherMailRig{privateRig: r.privateRig}).requirePrivateMail(t, id, stand, private.EventID)
		})
	}
}

func TestAListenerThatStartsAfterASwitchToPrivateKnowsItsTime(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t)
	const earlier, counting = "ses_mail_switch_earlier_check", "ses_mail_switch_counting_check"
	r.checkedAt(t, earlier, r.switched.Add(-time.Second), "OTHER", "PRIV")
	r.checkedAt(t, counting, r.switched.Add(10*time.Second), "OTHER", "PRIV")
	r.makePrivate(t, "OTHER")
	r.switchPrivate(t, "PRIV", r.switched)

	started := newPrivateProjects(r.harness.client.Connection, logging.New("test"))
	started.now = r.clock.Now
	started.refresh(t.Context())
	r.relays.private = started
	for _, subject := range []string{privEvent, contracts.RoleTopicPrefix + privRole} {
		r.requireJudged(t, "after a start", earlier, subject, frameGiveBack)
		r.requireJudged(t, "after a start", counting, subject, framePass)
	}
	for _, subject := range []string{otherPrivEvent, infraEvent} {
		r.requireJudged(t, "after a start", earlier, subject, framePass)
	}
}

func TestASessionThatMayNotReceiveAProjectDoesNotWaitAfterItsSwitchToPrivate(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t)
	const unnamed, refused, tokenless = "ses_mail_switch_unnamed", "ses_mail_switch_refused", "ses_mail_switch_tokenless"
	checked := r.switched.Add(-time.Second)
	r.checkedAt(t, unnamed, checked, "OTHER")
	now := r.clock.Now().UnixMilli()
	for id, entry := range map[string]session.SessionEntry{
		refused:   {Projects: []string{"PRIV"}, RefusedProjects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: checked.UnixMilli()},
		tokenless: {CredentialAt: now, UpdatedAt: now},
	} {
		entry.MachineID = "test-machine"
		if err := r.deps.sessions.Put(id, entry); err != nil {
			t.Fatalf("store the entry of %s: %v", id, err)
		}
	}
	r.switchPrivate(t, "PRIV", r.switched)
	for _, id := range []string{unnamed, refused, tokenless} {
		r.requireJudged(t, "after the switch", id, privEvent, frameDrop)
		r.requireJudged(t, "after the switch", id, infraEvent, framePass)
	}
}

func TestASwitchToPrivateWithoutAReadableTimeCountsFromWhenNATSStoredIt(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t)
	for _, value := range []string{"private", "0 committed", "soon committed", `{"revision":1}`} {
		r.putPrivate(t, "PRIV", value)
		stored, err := r.bucket.Get("PRIV")
		if err != nil {
			t.Fatalf("read PRIV's entry: %v", err)
		}
		const earlier, counting = "ses_mail_switch_earlier_than_stored", "ses_mail_switch_later_than_stored"
		r.checkedAt(t, earlier, stored.Created().Add(10*time.Second-2*time.Millisecond), "PRIV")
		r.checkedAt(t, counting, stored.Created().Add(10*time.Second+2*time.Millisecond), "PRIV")
		r.requireJudged(t, "with the value "+value, earlier, privEvent, frameGiveBack)
		r.requireJudged(t, "with the value "+value, counting, privEvent, framePass)
	}
}

func TestASwitchToPrivateThatIsTakenBackAndMadeAgainCountsFromTheSecondOne(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t)
	const between, after = "ses_mail_switch_between", "ses_mail_switch_after_both"
	first := r.switched.Add(-time.Minute)
	r.checkedAt(t, between, first.Add(30*time.Second), "PRIV")
	r.checkedAt(t, after, r.switched.Add(10*time.Second), "PRIV")

	r.switchPrivate(t, "PRIV", first)
	r.requireJudged(t, "after the first switch", between, privEvent, framePass)
	r.makePublic(t, "PRIV")
	r.requireJudged(t, "while PRIV is public again", between, privEvent, framePass)
	r.switchPrivate(t, "PRIV", r.switched)
	r.requireJudged(t, "after the second switch", between, privEvent, frameGiveBack)
	r.requireJudged(t, "after the second switch", after, privEvent, framePass)
}

func TestASwitchToPrivateStandsWhileTheListDoesNotChange(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t)
	const earlier = "ses_mail_switch_list_unchanged"
	r.checkedAt(t, earlier, r.switched.Add(-time.Second), "PRIV")
	r.switchPrivate(t, "PRIV", r.switched)
	r.read(t)
	r.requireJudged(t, "after a second read of the same list", earlier, privEvent, frameGiveBack)
}

func TestAListenerThatCannotReadTheListAnyMoreStillWaitsAfterASwitchItHasRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, r *switchRig)
	}{
		{"the list is too old", func(_ *testing.T, r *switchRig) {
			r.clock.Set(r.clock.Now().Add(privateProjectsStale))
		}},
		{"the completion marker is gone", func(t *testing.T, r *switchRig) {
			if err := r.bucket.Delete(bus.PrivateProjectsSyncedKey); err != nil {
				t.Fatalf("delete the completion marker: %v", err)
			}
			r.private.refresh(t.Context())
		}},
		{"the bucket is gone", func(t *testing.T, r *switchRig) {
			if err := r.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
				t.Fatalf("delete %s: %v", bus.PrivateProjectsBucket, err)
			}
			r.private.refresh(t.Context())
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newSwitchRig(t)
			const earlier, counting = "ses_mail_switch_list_lost", "ses_mail_switch_list_lost_counting"
			r.checkedAt(t, earlier, r.switched.Add(-time.Second), "OTHER", "PRIV")
			r.checkedAt(t, counting, r.switched.Add(10*time.Second), "OTHER", "PRIV")
			r.makePrivate(t, "OTHER")
			r.switchPrivate(t, "PRIV", r.switched)
			row.lose(t, r)
			if projects, known := r.private.current(); known {
				t.Fatalf("the listener still acts on the list %v", projects)
			}
			r.requireJudged(t, "without the list", earlier, privEvent, frameGiveBack)
			r.requireJudged(t, "without the list", earlier, otherPrivEvent, framePass)
			r.requireJudged(t, "without the list", counting, privEvent, framePass)
		})
	}
}

func TestADirectMessageNamesItsPrivateSenderOnlyOnceTheReadersCheckCountsAfterTheSwitch(t *testing.T) {
	t.Parallel()
	r := newCipherMailRigBeforeTheClick(t)
	const reader, sender = "ses_mail_switch_reader", "ses_mail_switch_sender"
	readerToken, senderToken := r.mint(t, reader, true), r.mint(t, sender, false)
	stand := startSessionStandIn(t, r.url, reader, answerDone)
	r.register(t, reader, readerToken)
	r.registerSender(t, sender, senderToken, cipherSenderRole)
	requireSender := func(when string, want *contracts.EnvelopeSender) {
		t.Helper()
		sent := r.sendMail(t, senderToken, sendRoute, marshalled(t, map[string]any{
			"target_session": reader, "source_session": sender, "message": "from PRIV's agent",
		}), "the direct message "+when)
		r.requireReceivedSender(t, "the direct message "+when, reader, stand.receive(t, 1)[0], sent, want)
	}

	r.at(t, r.clock.Now().Add(time.Minute))
	switched := r.clock.Now()
	r.switchPrivate(t, "PRIV", switched)
	r.at(t, switched.Add(11*time.Second))
	requireSender("11 seconds after the switch", &contracts.EnvelopeSender{SessionID: sender})
	r.at(t, switched.Add(90*time.Second))
	r.checkedNow(t, reader, func() { r.register(t, reader, readerToken) })
	requireSender("after the reader's next registration", cipherSender(sender, cipherSenderRole))
}

func TestADirectMessageToAnAgentOnTheNewPathGoesByTheTimeOfItsLastList(t *testing.T) {
	t.Parallel()
	relay := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	records := followMoves(t, relay.sessionConsumerRig)
	rig := newPrivateRigWith(t, privateRigOptions{relay: relay})
	rig.readsListEntries(t)
	const reader, sender = "ses_new_path_reader", "ses_new_path_sender"
	records.put(t, reader, moveEnded(native.SideNative, false))
	records.look(t)
	rig.putListEntry(t, reader, "PRIV", nil)
	rig.rebuildRoutes()
	token := rig.namedToken(sender, "PRIV")
	rig.registerSender(t, sender, token, cipherSenderRole)
	listed, err := rig.harness.client.LastStoredMessage(testwait.Context(t), native.SessionListPrefix+reader)
	if err != nil {
		t.Fatalf("read the list entry of %s: %v", reader, err)
	}
	rig.deps.delivery.recipients.clock = clocktest.New(listed.Time.Add(30 * time.Second))
	for _, switched := range []struct {
		when string
		at   time.Time
		want *contracts.EnvelopeSender
	}{
		{"after the list", listed.Time.Add(time.Millisecond), &contracts.EnvelopeSender{SessionID: sender}},
		{"9 seconds before the list", listed.Time.Add(-9 * time.Second), &contracts.EnvelopeSender{SessionID: sender}},
		{"11 seconds before the list", listed.Time.Add(-11 * time.Second), cipherSender(sender, cipherSenderRole)},
	} {
		rig.switchPrivate(t, "PRIV", switched.at)
		what := "the direct message after a switch " + switched.when
		sent := rig.sendMail(t, token, sendRoute, marshalled(t, map[string]any{
			"target_session": reader, "source_session": sender, "message": "from PRIV's agent",
		}), what)
		stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(reader))
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		requireCipherSender(t, what, stored.Data, sent, switched.want)
	}
}

func TestMailWaitsAfterAStartUntilAReadOfTheListIsAnswered(t *testing.T) {
	t.Parallel()
	own := func(r *switchRig) *natsgo.Conn { return r.harness.client.Connection() }
	for _, row := range []struct {
		name    string
		answers func(t *testing.T, r *switchRig) *natsgo.Conn
		want    frameAction
	}{
		{"the list", func(t *testing.T, r *switchRig) *natsgo.Conn {
			r.switchPrivate(t, "PRIV", r.switched)
			return own(r)
		}, frameGiveBack},
		{"a list without its completion marker", func(t *testing.T, r *switchRig) *natsgo.Conn {
			if err := r.bucket.Delete(bus.PrivateProjectsSyncedKey); err != nil {
				t.Fatalf("delete the completion marker: %v", err)
			}
			return own(r)
		}, framePass},
		{"no bucket", func(t *testing.T, r *switchRig) *natsgo.Conn {
			if err := r.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
				t.Fatalf("delete %s: %v", bus.PrivateProjectsBucket, err)
			}
			return own(r)
		}, framePass},
		{"a refused grant", func(t *testing.T, _ *switchRig) *natsgo.Conn {
			seed, public := testnats.User(t)
			client, err := bus.Connect([]string{testnats.StartNkeyGranted(t, public, "_INBOX.>").URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			return client.Connection()
		}, framePass},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newSwitchRig(t)
			const id = "ses_mail_start"
			r.checkedAt(t, id, r.switched.Add(-time.Second), "INFRA", "PRIV")
			conn := row.answers(t, r)
			started := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
			started.now, started.missingIsUnread = r.clock.Now, true
			r.relays.private = started
			requireWaits := func(when string) {
				t.Helper()
				for _, subject := range []string{privEvent, infraEvent} {
					r.requireJudged(t, when, id, subject, frameGiveBack)
				}
			}
			requireWaits("before the first read")
			over, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			defer cancel()
			started.refresh(over)
			if started.lastErr == nil {
				t.Fatal("control: the read past its deadline was answered")
			}
			requireWaits("after a read without an answer")
			started.refresh(t.Context())
			r.requireJudged(t, "after an answered read", id, privEvent, row.want)
			r.requireJudged(t, "after an answered read", id, infraEvent, framePass)
		})
	}
}

// The messages that waited while the listener was cut off come at once when it is connected again. A
// project can have turned private in the meantime, so the list from before the cut judges none of them.
// Session mail has a connection of its own, so it can also come while the one that reads the list is down.
func TestMailWaitsAfterAReconnectUntilTheListOfPrivateProjectsIsReadAgain(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client := relayRigClient(t, proxy.URL())
	direct := testnats.Connect(t, testnats.URL(t))
	js, err := direct.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	bucket := createSyncedBucket(t, js)
	rig := newPrivateRigWith(t, privateRigOptions{noBucket: true})
	private := privateProjectsFor(config.Service{}, false, client, logging.New("test"), func(string) (string, bool) { return "", false })
	private.refresh(t.Context())
	r := &switchRig{privateRig: rig, clock: clocktest.New(time.Now()), relays: &sessionRelays{sessions: rig.deps.sessions, private: private}}
	const allowed, outside = "ses_mail_reconnect_allowed", "ses_mail_reconnect_outside"
	sessions := []string{allowed, outside}
	r.checkedAt(t, allowed, time.Now(), "INFRA", "PRIV")
	r.checkedAt(t, outside, time.Now(), "INFRA")
	everywhere := func(when string, want frameAction) {
		t.Helper()
		for _, id := range sessions {
			for _, subject := range []string{privEvent, infraEvent} {
				r.requireJudged(t, when, id, subject, want)
			}
		}
	}
	everywhere("with the list read", framePass)

	before := client.Connection().Stats().Reconnects
	proxy.Cut()
	if _, err := bucket.Put("PRIV", fmt.Appendf(nil, "%d committed", time.Now().UnixMicro())); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the listener to see that it is cut off", func() bool { return !client.Connection().IsConnected() })
	everywhere("while the listener is cut off", frameGiveBack)
	proxy.Restore()
	testwait.Eventually(t, "the listener to be connected again", func() bool {
		return client.Connection().IsConnected() && client.Connection().Stats().Reconnects > before
	})
	everywhere("connected again, with the list from before the cut", frameGiveBack)
	if projects, known := private.current(); !known || len(projects) != 0 {
		t.Errorf("connected again, a request goes by the list %v (known: %t), want the one from before the cut", projects, known)
	}

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		private.run(ctx, nil)
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the reads of the list to stop", done)
	}()
	testwait.Eventually(t, "the reconnect alone to have the list read again", func() bool {
		projects, _ := private.current()
		return slices.Contains(projects, "PRIV")
	})
	const again = "with the list read again"
	r.requireJudged(t, again, allowed, privEvent, frameGiveBack)
	r.requireJudged(t, again, outside, privEvent, frameDrop)
	for _, id := range sessions {
		r.requireJudged(t, again, id, infraEvent, framePass)
	}

	if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	private.refresh(t.Context())
	r.requireJudged(t, "without the bucket", allowed, privEvent, frameGiveBack)
	r.requireJudged(t, "without the bucket", allowed, infraEvent, framePass)
}

// The read right after a reconnect comes before JetStream is up again more often than not. Where it gets no answer, what
// the listener answers stays as it was until the next timed read.
func TestAFailedReadRightAfterAReconnectTakesNothingFromARequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		private := newPrivateProjects(nil, logging.New("test"))
		private.view.Store(&privateProjectsView{readAt: time.Now(), known: true, absent: true})
		ticks := make(chan time.Time)
		go private.run(t.Context(), ticks)
		private.reconnected <- struct{}{}
		synctest.Wait()
		if _, ok := private.current(); !ok {
			t.Error("the failed read right after a reconnect left requests without a list")
		}
		ticks <- time.Now()
		synctest.Wait()
		if _, ok := private.current(); ok {
			t.Error("control: a failed timed read left a list, want none where the last one was absent")
		}
	})
}
