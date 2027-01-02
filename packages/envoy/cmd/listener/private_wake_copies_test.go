package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const wakeRowVaultSubject = "notifications.legion.vault.wake"

func (rig *wakeCopiesRig) storeWakesBeside(private *privateProjects) {
	rig.deps.delivery.private = private
	rig.deps.wakes.store = rig.deps.delivery.wakeStore()
}

func requireOwnWakeAlone(t *testing.T, what string, copies map[string][]wakeCopy, own string) wakeCopy {
	t.Helper()
	if len(copies) != 1 || len(copies[own]) != 1 {
		t.Fatalf("%s: the stream holds %v, want one copy, on %s", what, copies, own)
	}
	held := copies[own][0]
	if held.item.Topic != own || held.msgID != bus.ForwardMsgID(held.item.DedupeKey, own) || held.item.EventID != held.item.DedupeKey {
		t.Errorf("%s: the copy %v carries topic %s and event %s; want the topic, the msg id and the event id that the project's copy of a public project has",
			what, held, held.item.Topic, held.item.EventID)
	}
	return held
}

func TestEachWakeOfAPrivateProjectReachesItsOwnDaemonAlone(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	rig.storeWakesBeside(privateList(rig.harness, "ACME"))
	client := rig.harness.client
	const ownDaemon, otherDaemon = "daemon-of-acme", "daemon-of-another-project"
	own := wakeSubjectConsumer(t, client, ownDaemon, wakeRowProjectSubject)
	wakeSubjectConsumer(t, client, otherDaemon, bus.LegionWakeTopic)
	producers := wakeProducers()
	raised := make([]wakeRaised, len(producers))
	for i, producer := range producers {
		raised[i] = producer.raise(t, rig, wakeRowProject)
		requireOwnWakeAlone(t, producer.site, storedWakeCopies(t, client, raised[i].kind, raised[i].name), wakeRowProjectSubject)
	}
	read := consumedWakes(t, client, own, ownDaemon, len(producers))
	for i, producer := range producers {
		if !slices.ContainsFunc(read, func(copy wakeCopy) bool { return wakeNamed(copy.report, raised[i].kind, raised[i].name) }) {
			t.Errorf("%s: the private project's daemon read %v, want the wake among them", producer.site, read)
		}
	}
	requireConsumerHoldsNothing(t, client, otherDaemon)

	for _, producer := range producers {
		public := producer.raise(t, rig, "other")
		requireOneWakeOnEachSubject(t, producer.site+", of a public project", storedWakeCopies(t, client, public.kind, public.name), public, wakeRowOtherSubject)
	}
}

func TestAWakeThatNamesAPrivateProjectStaysOffTheSharedSubject(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const vault, vaultsRole = wakeRowVaultSubject, "VAULT.legion-acme-acme-1-reviewer"
	shared, both := []string{bus.LegionWakeTopic}, []string{bus.LegionWakeTopic, wakeRowProjectSubject}
	listed, unread := privateList(harness, "VAULT"), unreadPrivateList(harness)
	public, noRole := wakeProject{token: wakeRowProject}, wakeProject{cause: wakeCauseNotALegionRole}
	for _, row := range []struct {
		name    string
		store   wakeStore
		project wakeProject
		role    string
		want    []string
		err     error
	}{
		{name: "the session's project is private", store: wakeStore{private: listed}, project: wakeProject{token: "vault"}, want: []string{vault}},
		{name: "a host's listener too", store: wakeStore{sharedOnly: true, private: listed}, project: wakeProject{token: "vault"}, want: []string{vault}},
		{name: "a role of a private project that is no Legion role", store: wakeStore{private: listed}, project: noRole, role: "VAULT.lead", want: []string{vault}},
		{name: "a role of a private project under another project's Legion role name", store: wakeStore{private: listed}, project: public, role: vaultsRole, want: []string{vault}},
		{name: "a role of a private project under another private project's Legion role name", store: wakeStore{private: privateList(harness, "ACME", "VAULT")}, project: public, role: vaultsRole, want: []string{vault}},
		{name: "a role of no project", store: wakeStore{private: unread}, project: noRole, role: "lead", want: shared},
		{name: "the session's project is public", store: wakeStore{private: listed}, project: public, want: both},
		{name: "the session's project is unknown", store: wakeStore{private: listed}, project: wakeProject{cause: wakeCauseUnread}, want: shared},
		{name: "listener_ready", store: wakeStore{private: unread}, want: shared},
		{name: "no list read yet", store: wakeStore{private: unread}, project: public, want: []string{wakeRowProjectSubject}, err: errPrivateProjectsUnknown},
		{name: "no list read yet, and a role of a project that is no Legion role", store: wakeStore{private: unread}, project: noRole, role: "VAULT.lead", err: errPrivateProjectsUnknown},
		{name: "no list read yet, and a role of one project under another's Legion role name", store: wakeStore{private: unread}, project: public, role: vaultsRole, err: errPrivateProjectsUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := row.store.subjects(row.project, row.role); !slices.Equal(got, row.want) || !errors.Is(err, row.err) {
				t.Errorf("the wake goes on %v (error %v), want %v (error %v)", got, err, row.want, row.err)
			}
		})
	}
}

func TestAWakeRaisedBeforeTheListIsReadWaitsForItOffTheSharedSubject(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	for _, row := range []struct {
		name    string
		private []string
		shared  int
	}{
		{"the project is private", []string{"ACME"}, 0},
		{"the project is public", nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			private := unreadPrivateList(rig.harness)
			keptClock := clocktest.New(private.now())
			reporter := newWakeReporter(newTestReportKeeper(t, keptClock), client, wakeStore{private: private})
			role := rig.role(wakeRowProject)
			reporter.report(rig.deps.delivery.logger, wakeReport{Kind: wakeKindRole, Role: role}, freshWakeID(),
				func(context.Context, clock.Clock) wakeProject { return roleWakeProject(role) }, nil)
			keptClock.AwaitArmedAt(t, "the kept wake's next try", keptClock.Now().Add(reportRetry))
			requireOwnWakeAlone(t, "before the list is read", storedWakeCopies(t, client, wakeKindRole, role), wakeRowProjectSubject)
			private.recordRead(row.private, "", private.now())
			keptClock.Advance(reportRetry)
			awaitNoWakeInFlight(t, reporter)
			copies := storedWakeCopies(t, client, wakeKindRole, role)
			if len(copies[bus.LegionWakeTopic]) != row.shared || len(copies[wakeRowProjectSubject]) != 1 {
				t.Errorf("once the list is read the stream holds %v, want %d shared copies and the project's one", copies, row.shared)
			}
		})
	}
}

func TestAWakeWaitsOnlyForAnEntryThatALaterReadMayGiveWhileAProjectMayBePrivate(t *testing.T) {
	t.Parallel()
	unread := newPrivateProjects(nil, logging.New("test"))
	failed, entry := legionEntryRead{made: true, err: context.DeadlineExceeded}, legionagents.Entry{LegionProject: "vault"}
	for _, row := range []struct {
		name    string
		private *privateProjects
		read    legionEntryRead
		waits   bool
	}{
		{"a failed read while a project is private", listedCopy("VAULT"), failed, true},
		{"a failed read with no list", unread, failed, true},
		{"a registry that is not open", listedCopy("VAULT"), legionEntryRead{made: true, err: errLegionRegistryNotOpen}, false},
		{"a failed read while no project is private", listedCopy(), failed, false},
		{"a failed read in a listener that reads no list", nil, failed, false},
		{"an entry that does not decode", listedCopy("VAULT"), entryRead(legionagents.DecodeEntry("ses_broken_entry", []byte("{"))), false},
		{"no entry", listedCopy("VAULT"), entryRead(legionagents.Entry{}, legionagents.ErrNotFound), false},
		{"an entry", listedCopy("VAULT"), entryRead(entry, nil), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := (wakeStore{private: row.private}).waitsForEntry(row.read.project()); got != row.waits {
				t.Errorf("the wake waits for its session's entry: %t, want %t", got, row.waits)
			}
		})
	}
}

type unreadEntryRig struct {
	*noProjectRig
	readable, unreadable *legionAgentRegistry
}

func newUnreadEntryRig(t *testing.T) *unreadEntryRig {
	t.Helper()
	rig := newNoProjectRig(t)
	rig.storeWakesBeside(privateList(rig.harness, "VAULT"))
	conn := testnats.Connect(t, rig.url)
	unreadable := rig.registryOn(t, conn)
	conn.Close()
	return &unreadEntryRig{noProjectRig: rig, readable: rig.deps.handoff.agents, unreadable: unreadable}
}

func (rig *unreadEntryRig) handleAt(at time.Time) {
	rig.deps.delivery.known, rig.deps.delivery.now = rig.known, func() time.Time { return at }
	rig.deps.delivery.messagesNAKed = rig.met.NewCounter("unread_entry_given_back", "Messages given back")
	rig.deps.delivery.ledger = dedupe.NewMemory(deliveryHandlingLimit + ledgerTakeoverMargin)
}

func (rig *unreadEntryRig) followedBy(t *testing.T, session string) (issue string) {
	t.Helper()
	issue = fmt.Sprintf("notifications.dispatch.issue.VAULT.VAULT-%d.", rig.issues.Add(1))
	registerScoped(t, rig.known, "person:ada@example.com", []string{"VAULT"}, session)
	putWakeFollower(t, rig.harness, session, issue+">", true)
	return issue
}

func storedDelivery(t *testing.T, item contracts.Envelope, sequence, delivered uint64, at time.Time) deliveryMessage {
	t.Helper()
	return deliveryMessage{
		frame: checkedStoredFrame(t, item.Topic, marshalListenerEnvelope(t, item)), subject: item.Topic,
		metadata: &natsgo.MsgMetadata{NumDelivered: delivered, Timestamp: at, Sequence: natsgo.SequencePair{Stream: sequence}},
	}
}

// TestAFailedRegistryReadStandsForEveryWakeForAWhile: the registry fails the read for one session's wake
// and answers from then on. Until the failed read no longer stands, the messages of two other sessions
// are given back with no read of the registry. Where the list then names no private project, no wake waits,
// so a message to a stopped agent is offered to its daemon.
func TestAFailedRegistryReadStandsForEveryWakeForAWhile(t *testing.T) {
	t.Parallel()
	rig := newUnreadEntryRig(t)
	client, at, registry := rig.harness.client, time.Now(), rig.unreadable
	rig.handleAt(at)
	clk := clocktest.New(at)
	rig.deps.delivery.clock, rig.deps.handoff.agents = clk, registry
	failed, waiting, messaged := "ses_registry_failed_"+id.New(), "ses_registry_waiting_"+id.New(), "ses_registry_messaged_"+id.New()
	for _, session := range []string{failed, waiting, messaged} {
		rig.agentOf(t, session, "vault")
	}
	first := listenerTestEnvelope(rig.followedBy(t, failed)+"issue.updated", "first-"+failed)
	second := listenerTestEnvelope(rig.followedBy(t, waiting)+"issue.updated", "second-"+waiting)
	direct := listenerTestEnvelope(contracts.LegacyAgentSubject(messaged), "direct-"+messaged)
	followed := func(item contracts.Envelope, sequence, delivered uint64) (givenBack bool) {
		givenBack, _ = reportFollowedWakes(rig.cfg(), storedDelivery(t, item, sequence, delivered, at), item, nil)
		return givenBack
	}
	stopped := func(delivered uint64) (givenBack bool) {
		before := counterValue(t, registryBody(t, rig.met), "unread_entry_given_back")
		decideStoppedAgentMessage(rig.cfg(), storedDelivery(t, direct, 3, delivered, at), direct, messaged, dedupe.Attempt{})
		return counterValue(t, registryBody(t, rig.met), "unread_entry_given_back") > before
	}

	if !followed(first, 1, 1) {
		t.Fatal("the message whose session's entry was not read was not given back")
	}
	registry.state.Store(rig.readable.state.Load())
	if givenBack, copies := followed(second, 2, 1), storedWakeCopies(t, client, wakeKindFollowed, waiting); !givenBack || len(copies) != 0 {
		t.Errorf("while the failed read stands another session's followed message was given back: %t, and stored %v; want it given back with no read of the registry", givenBack, copies)
	}
	if !stopped(1) {
		t.Error("while the failed read stands a message to another stopped agent was not given back, so the registry was read for it")
	}
	if stopped(3) {
		t.Error("while the failed read stands a message to a stopped agent was given back at its third delivery")
	}
	requireSharedWakeAlone(t, "the third delivery, for which the registry is not read", storedWakeCopies(t, client, wakeKindAgent, messaged))

	offered := "ses_registry_offered_" + id.New()
	rig.agentOf(t, offered, wakeRowProject)
	stateAnswering(t, rig.agents, wakeRowProject, true)
	public, private := listenerTestEnvelope(contracts.LegacyAgentSubject(offered), "direct-"+offered), rig.deps.delivery.private
	private.recordRead(nil, "", private.now())
	decideStoppedAgentMessage(rig.cfg(), storedDelivery(t, public, 4, 1, at), public, offered, dedupe.Attempt{})
	handed, _ := projectHandoffs(t, client, wakeRowProject, offered)
	if wakes := storedWakeCopies(t, client, wakeKindAgent, offered); handed != 1 || len(wakes) != 0 {
		t.Errorf("while the failed read stands and no project is private the message to a stopped agent made %d hand-offs to its daemon and the wakes %v, want one hand-off and no wake", handed, wakes)
	}
	private.recordRead([]string{"VAULT"}, "", private.now())

	clk.Advance(unreadEntryStands)
	if givenBack, copies := followed(second, 2, 2), storedWakeCopies(t, client, wakeKindFollowed, waiting); givenBack || len(copies) != 1 || len(copies[wakeRowVaultSubject]) != 1 {
		t.Errorf("once the failed read no longer stands the followed message was given back: %t, and the stream holds %v; want its wake on %s alone", givenBack, copies, wakeRowVaultSubject)
	}
	if stopped(2) {
		t.Error("once the failed read no longer stands the message to the stopped agent was given back")
	}
}

func TestAFailedHandOffReadIsMadeAgainOnlyWhileAProjectMayBePrivate(t *testing.T) {
	t.Parallel()
	rig := newNoProjectRig(t)
	for _, row := range []struct {
		name    string
		private *privateProjects
		again   bool
	}{
		{"no project is private", privateList(rig.harness), false},
		{"a listener that reads no list", nil, false},
		{"a project is private", privateList(rig.harness, "VAULT"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_failed_hand_off_" + id.New()
			rig.agentOf(t, session, wakeRowProject)
			rig.storeWakesBeside(row.private)
			reportAgentWake(rig.deps, rig.deps.delivery.logger, session, bus.MsgIDKey(listenerTestEnvelope(contracts.LegacyAgentSubject(session), session)),
				legionEntryRead{made: true, err: context.DeadlineExceeded})
			awaitNoWakeInFlight(t, rig.deps.wakes)
			copies := storedWakeCopies(t, rig.harness.client, wakeKindAgent, session)
			if again := len(copies[wakeRowProjectSubject]) == 1; again != row.again || len(copies[bus.LegionWakeTopic]) != 1 {
				t.Errorf("the stream holds %v, want the shared copy, and the project's own, which only a second read of the entry gives: %t", copies, row.again)
			}
		})
	}
}

func TestAStoredMessagesWakeWaitsForItsSessionsUnreadEntryUntilItsThirdDelivery(t *testing.T) {
	t.Parallel()
	rig := newUnreadEntryRig(t)
	client, at := rig.harness.client, time.Now()
	rig.handleAt(at)
	sequences := make(map[string]uint64)
	for _, row := range []struct {
		kind   string
		target func(t *testing.T, session string) (first, second string)
		raise  func(t *testing.T, cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, session string) (givenBack bool)
	}{
		{
			wakeKindAgent,
			func(_ *testing.T, session string) (string, string) {
				return contracts.LegacyAgentSubject(session), contracts.LegacyAgentSubject(session)
			},
			func(t *testing.T, cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, session string) bool {
				before := counterValue(t, registryBody(t, rig.met), "unread_entry_given_back")
				reportNoRecordWake(cfg, message, item, session, session, legionEntryRead{}, dedupe.Attempt{})
				return counterValue(t, registryBody(t, rig.met), "unread_entry_given_back") > before
			},
		},
		{
			wakeKindFollowed,
			func(t *testing.T, session string) (string, string) {
				issue := rig.followedBy(t, session)
				return issue + "issue.updated", issue + "comment.created"
			},
			func(_ *testing.T, cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, _ string) bool {
				givenBack, _ := reportFollowedWakes(cfg, message, item, nil)
				return givenBack
			},
		},
	} {
		t.Run(row.kind, func(t *testing.T) {
			takePlaces := func(taken int) {
				t.Helper()
				rig.deps.delivery.deferredUnplaceable = newUnplaceableDeferrals(capWait)
				preloadDeferrals(t, rig.deps.delivery.deferredUnplaceable, taken)
			}
			takePlaces(0)
			before := noProjectCounts(t, rig.met)
			start := func(session string) (first, second contracts.Envelope) {
				t.Helper()
				rig.agentOf(t, session, "vault")
				topic, other := row.target(t, session)
				return listenerTestEnvelope(topic, "first-"+session), listenerTestEnvelope(other, "second-"+session)
			}
			try := func(session string, item contracts.Envelope, delivered uint64, agents *legionAgentRegistry) (givenBack bool, copies map[string][]wakeCopy) {
				t.Helper()
				rig.deps.handoff.agents = agents
				if sequences[item.EventID] == 0 {
					sequences[item.EventID] = uint64(len(sequences) + 1)
				}
				givenBack = row.raise(t, rig.cfg(), storedDelivery(t, item, sequences[item.EventID], delivered, at), item, session)
				return givenBack, storedWakeCopies(t, client, row.kind, session)
			}

			waiting := "ses_unread_entry_waiting_" + id.New()
			first, second := start(waiting)
			for delivered := uint64(1); delivered <= 2; delivered++ {
				if givenBack, copies := try(waiting, first, delivered, rig.unreadable); !givenBack || len(copies) != 0 {
					t.Fatalf("with the entry unread try %d was given back: %t, and stored %v; want it given back with nothing stored", delivered, givenBack, copies)
				}
			}
			if givenBack, copies := try(waiting, second, 1, rig.readable); givenBack || len(copies) != 1 || len(copies[wakeRowVaultSubject]) != 1 {
				t.Fatalf("with the entry read again the session's next message was given back: %t, and the stream holds %v; want its wake on %s alone", givenBack, copies, wakeRowVaultSubject)
			}
			if givenBack, copies := try(waiting, first, 3, rig.readable); givenBack || len(copies) != 1 || len(copies[wakeRowVaultSubject]) != 2 {
				t.Fatalf("with the entry read again the first message was given back: %t, and the stream holds %v; want both wakes on %s alone", givenBack, copies, wakeRowVaultSubject)
			}

			last := "ses_unread_entry_last_" + id.New()
			first, _ = start(last)
			if givenBack, copies := try(last, first, 2, rig.unreadable); !givenBack || len(copies) != 0 {
				t.Fatalf("the second delivery was given back: %t, and stored %v; want it given back with nothing stored", givenBack, copies)
			}
			givenBack, copies := try(last, first, 3, rig.unreadable)
			if givenBack {
				t.Error("the third delivery was given back, and a wake waits for its entry at two")
			}
			if wake := requireSharedWakeAlone(t, "the third delivery", copies); wake.report.Topic != "" {
				t.Errorf("the wake on the shared subject names the private project's topic %s", wake.report.Topic)
			}
			rig.requireCountedOnce(t, "the wakes of both sessions", before, row.kind, wakeCauseUnread)

			logs := rig.harness.logs
			for _, session := range []string{waiting, last} {
				lines := linesIn(logs.String(), wakeRetriedLine, map[string]any{"session_id": session})
				if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["error"] != errWakeProjectUnread.Error() {
					t.Errorf("the message given back for %s logged %v, want one WARN that says %q", session, lines, errWakeProjectUnread)
				}
			}
			if lines := logs.Lines(wakeRetriedLine); strings.Contains(lines, "VAULT-") {
				t.Errorf("a message given back logged an issue of the private project: %s", lines)
			}

			before = noProjectCounts(t, rig.met)
			takePlaces(unplaceableDeferralCap - 1)
			placed, unplaced := "ses_unread_entry_last_place_"+id.New(), "ses_unread_entry_no_place_"+id.New()
			first, _ = start(placed)
			if givenBack, copies := try(placed, first, 1, rig.unreadable); !givenBack || len(copies) != 0 {
				t.Fatalf("with one place left for a waiting message it was given back: %t, and stored %v; want it given back with nothing stored", givenBack, copies)
			}
			first, _ = start(unplaced)
			givenBack, copies = try(unplaced, first, 1, rig.unreadable)
			if givenBack {
				t.Errorf("with %d messages waiting the next one was given back, so waiting messages can fill the durable", unplaceableDeferralCap)
			}
			requireSharedWakeAlone(t, "the message with no place to wait", copies)
			rig.requireCountedOnce(t, "the message with no place to wait", before, row.kind, wakeCauseUnread)
		})
	}
}

func TestAKeptWakeWaitsForItsSessionsUnreadEntryForAWhile(t *testing.T) {
	t.Parallel()
	rig := newUnreadEntryRig(t)
	client := rig.harness.client
	var registry *legionAgentRegistry
	answer := func() { registry.state.Store(rig.readable.state.Load()) }
	untilTheTryAfter := func(t *testing.T, keptClock *clocktest.Fake, after time.Duration, requireNothingStored, aSecondBefore func()) {
		t.Helper()
		until := keptClock.Now().Add(after)
		for wait := reportRetry; ; wait = min(2*wait, reportRetryCap) {
			keptClock.AwaitArmedAt(t, "the kept wake's next try", keptClock.Now().Add(wait))
			requireNothingStored()
			if !keptClock.Now().Add(wait).Before(until) {
				keptClock.Advance(wait - time.Second)
				aSecondBefore()
				keptClock.Advance(time.Second)
				return
			}
			keptClock.Advance(wait)
		}
	}
	for _, row := range []struct {
		name string
		then func(t *testing.T, keeper *reportKeeper, keptClock *clocktest.Fake, requireNothingStored func())
		want string
	}{
		{"a try reads the entry once the failed read no longer stands", func(t *testing.T, _ *reportKeeper, keptClock *clocktest.Fake, requireNothingStored func()) {
			answer()
			untilTheTryAfter(t, keptClock, unreadEntryStands, requireNothingStored, func() {})
		}, wakeRowVaultSubject},
		{"no try reads the entry", func(t *testing.T, _ *reportKeeper, keptClock *clocktest.Fake, requireNothingStored func()) {
			untilTheTryAfter(t, keptClock, wakeEntryWait, requireNothingStored, func() {})
		}, bus.LegionWakeTopic},
		{"the try that gives up reads the entry", func(t *testing.T, _ *reportKeeper, keptClock *clocktest.Fake, requireNothingStored func()) {
			untilTheTryAfter(t, keptClock, wakeEntryWait, requireNothingStored, answer)
		}, wakeRowVaultSubject},
		{"the read that failed for another session stands at the try that gives up", func(t *testing.T, _ *reportKeeper, keptClock *clocktest.Fake, requireNothingStored func()) {
			untilTheTryAfter(t, keptClock, wakeEntryWait, requireNothingStored, func() {
				rig.cfg().wakeStore().agentWakeProject(t.Context(), keptClock, rig.deps.handoff, "ses_unread_entry_other", legionEntryRead{made: true, err: context.DeadlineExceeded})
				answer()
			})
		}, bus.LegionWakeTopic},
		{"the listener stops", func(t *testing.T, keeper *reportKeeper, _ *clocktest.Fake, _ func()) {
			keeper.stop(testwait.Context(t))
		}, bus.LegionWakeTopic},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_unread_entry_kept_" + id.New()
			rig.agentOf(t, session, "vault")
			registry = newLegionAgentRegistry(rig.unreadable.store())
			rig.withRegistry(t, registry)
			before := noProjectCounts(t, rig.met)
			keptClock := clocktest.New(time.Unix(0, 0))
			keeper := newTestReportKeeper(t, keptClock)
			rig.deps.wakes = newWakeReporter(keeper, client, rig.cfg().wakeStore())
			reportAgentWake(rig.deps, rig.deps.delivery.logger, session, bus.MsgIDKey(listenerTestEnvelope(contracts.LegacyAgentSubject(session), session)),
				legionEntryRead{made: true, err: context.DeadlineExceeded})
			keptClock.AwaitArmedAt(t, "the kept wake's next try", keptClock.Now().Add(reportRetry))
			requireNothingStored := func() {
				t.Helper()
				if copies := storedWakeCopies(t, client, wakeKindAgent, session); len(copies) != 0 {
					t.Fatalf("%s after the wake was raised the stream holds %v, want nothing while the entry is unread", keptClock.Now().Sub(time.Unix(0, 0)), copies)
				}
			}
			requireNothingStored()
			row.then(t, keeper, keptClock, requireNothingStored)
			awaitNoWakeInFlight(t, rig.deps.wakes)
			if copies := storedWakeCopies(t, client, wakeKindAgent, session); len(copies) != 1 || len(copies[row.want]) != 1 {
				t.Errorf("the stream holds %v, want one wake, on %s", copies, row.want)
			}
			if row.want == bus.LegionWakeTopic {
				rig.requireCountedOnce(t, "the wake", before, wakeKindAgent, wakeCauseUnread)
			} else if after := noProjectCounts(t, rig.met); !maps.Equal(after, before) {
				t.Errorf("the counter of wakes without a project reads %v, want %v: the wake has one", after, before)
			}
		})
	}
}

func TestAWakeNamesATopicOnlyOfAPublicProjectOrItsOwnWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		ofAcme  = "notifications.dispatch.issue.ACME.ACME-1.issue.updated"
		ofInfra = "notifications.dispatch.issue.INFRA.INFRA-1.issue.updated"
		ofVault = "notifications.dispatch.issue.VAULT.VAULT-1.issue.updated"
		github  = "notifications.github.acme.vault-secrets.pr.1"
		team    = "notifications.team.planning"
	)
	every := []string{ofAcme, ofInfra, ofVault, github, team}
	for _, row := range []struct {
		name    string
		private *privateProjects
		project string
		shown   []string
	}{
		{"a wake of a public project", privateList(harness, "VAULT"), "acme", []string{ofAcme, ofInfra}},
		{"a wake of the private project", privateList(harness, "VAULT"), "vault", []string{ofAcme, ofInfra, ofVault}},
		{"a wake of no known project", privateList(harness, "VAULT"), "", []string{ofAcme, ofInfra}},
		{"no list read yet", unreadPrivateList(harness), "acme", []string{ofAcme}},
		{"no list read yet, and no known project", unreadPrivateList(harness), "", nil},
		{"no project is private", privateList(harness), "", every},
		{"a listener that reads no list", nil, "acme", every},
	} {
		t.Run(row.name, func(t *testing.T) {
			var shown []string
			for _, topic := range every {
				if got := (wakeStore{private: row.private}).shownTopic(wakeProject{token: row.project}, topic); got == topic {
					shown = append(shown, topic)
				} else if got != "" {
					t.Errorf("the wake names the topic %q of a message on %s, want it or none", got, topic)
				}
			}
			if !slices.Equal(shown, row.shown) {
				t.Errorf("the wake names the topics %v, want %v", shown, row.shown)
			}
		})
	}
}

func TestNoStoredWakeNamesAPrivateProjectToAnotherProjectsDaemon(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	rig.storeWakesBeside(privateList(rig.harness, "VAULT"))
	client := rig.harness.client
	for _, producer := range wakeProducers() {
		producer.raise(t, rig, "vault")
	}
	const ofAcme, ofNone = "ses_wake_bytes_acme", "ses_wake_bytes_none"
	projects := map[string]wakeProject{ofAcme: {token: wakeRowProject}, ofNone: {cause: wakeCauseNoEntry}}
	rig.agentOf(t, ofAcme, wakeRowProject)
	rig.deps.delivery.known = rig.known
	registerScoped(t, rig.known, "person:ada@example.com", []string{"VAULT"}, ofAcme, ofNone)
	for session := range projects {
		putWakeFollower(t, rig.harness, session, "notifications.>", true)
	}
	followed := []string{"notifications.dispatch.issue.VAULT.VAULT-1.issue.updated", "notifications.github.acme.vault-secrets.pr.1"}
	for _, topic := range followed {
		handFollowedMessage(t, client, durableTestHandler(t, rig.cfg()), rig.store(t, listenerTestEnvelope(topic, "wake-bytes-"+topic)))
	}
	senders := []string{"legion-task-waiting/VAULT-1/7", "0a1b:role:VAULT.lead:0"}
	for session, project := range projects {
		for _, sender := range senders {
			key := bus.MsgIDKey(contracts.Envelope{DedupeKey: sender})
			if err := rig.cfg().wakeStore().storeAgentWake(rig.deps.clock, client, rig.deps.delivery.logger, session, key, project); err != nil {
				t.Fatalf("store the wake of %s for the key %s: %v", session, sender, err)
			}
			rig.deps.wakes.report(rig.deps.delivery.logger, wakeReport{Kind: wakeKindAgent, Session: session}, agentWakeID(session, key)+"/reported",
				func(context.Context, clock.Clock) wakeProject { return project }, nil)
		}
	}
	awaitNoWakeInFlight(t, rig.deps.wakes)
	counts := map[string]map[string]int{ofAcme: {}, ofNone: {}}
	for _, copy := range storedWakeReports(t, client) {
		if copy.subject == contracts.LegionWakeSubject("vault") {
			continue
		}
		if stored := strings.ToLower(copy.msgID + " " + string(copy.data)); strings.Contains(stored, "vault") {
			t.Errorf("%s holds a wake that names the private project: msg id %s, %s", copy.subject, copy.msgID, copy.data)
		}
		if held := counts[copy.report.Session]; held != nil {
			held[copy.subject]++
		}
	}
	each := len(followed) + 2*len(senders)
	if want := (map[string]int{bus.LegionWakeTopic: each, wakeRowProjectSubject: each}); !maps.Equal(counts[ofAcme], want) {
		t.Errorf("the public project's session has the wakes %v by subject, want %v", counts[ofAcme], want)
	}
	if want := (map[string]int{bus.LegionWakeTopic: each}); !maps.Equal(counts[ofNone], want) {
		t.Errorf("the session of no known project has the wakes %v by subject, want %v", counts[ofNone], want)
	}
}
