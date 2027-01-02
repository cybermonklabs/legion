package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roundtrip"
)

func TestAnEdgeRelaysTheGitHubEventsOfItsProjectsRepositories(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_github"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	before := rig.repositories.calls.Load()
	topics := []string{"notifications.github.acme.pub.>", "notifications.github.acme.two.>"}
	answer := rig.subscribe(t, token, sessionID, topics...)
	requireStatus(t, answer, http.StatusOK, fmt.Sprintf("a registration following %v", topics))
	if rig.repositories.calls.Load() == before {
		t.Fatalf("the registration naming %v read no repository answer; the answer is read fresh at each one", topics)
	}
	if got := rig.repositories.lastBearer(); got != "Bearer "+edgeAccountToken {
		t.Fatalf("the repository read presented %q, want the listener's own account", got)
	}
	pub := rig.storeGithubEvent(t, "acme/pub", "pr.1")
	two := rig.storeGithubEvent(t, "acme/two", "issue.2")
	requireFrames(t, standIn.receive(t, 2), pub, two)
}

func TestAnEdgeRefusesAnotherRepositorysEvents(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_other_repository"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	for _, topic := range []string{"notifications.github.acme.priv.>", "notifications.github.acme.>", "notifications.github.>"} {
		requireTopicRefusal(t, rig.subscribe(t, token, sessionID, topic), "repository_not_in_project", topic)
	}
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusOK, "an interest in acme/pub")
	rig.storeGithubEvent(t, "acme/priv", "pr.3")
	pub := rig.storeGithubEvent(t, "acme/pub", "pr.4")
	frames := standIn.receive(t, 1)
	if frames[0].item.Topic != pub.Topic {
		t.Fatalf("the session's first frame is %s, want acme/pub's: the event of acme/priv reached it", frames[0].item.Topic)
	}
	requireFrames(t, frames, pub)
	rig.noneThroughMarker(t, standIn, sessionID)
}

// If this test fails because it is brittle, delete it.
func TestARepositoryThatLeavesTheProjectStopsReachingTheEdge(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_leaving"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>", "notifications.github.acme.two.>"), http.StatusOK, "the registration")
	first := rig.storeGithubEvent(t, "acme/two", "pr.1")
	requireFrames(t, standIn.receive(t, 1), first)

	rig.tick(t)
	rig.repositories.answer("PRIV", "acme/pub")
	rig.tick(t)
	left := rig.storeGithubEvent(t, "acme/two", "pr.2")
	stays := rig.storeGithubEvent(t, "acme/pub", "pr.3")
	frames := standIn.receive(t, 1)
	if frames[0].item.EventID == left.EventID {
		t.Fatalf("the acme/two event %s stored after acme/two left the answer reached the session", left.EventID)
	}
	requireFrames(t, frames, stays)
	rig.awaitWithheld(t, "not_in_project", 1, "the acme/two event withheld")

	rig.tick(t)
	recorder := rig.call(t, http.MethodGet, token, "/v1/registry/"+sessionID, "")
	requireStatus(t, recorder, http.StatusOK, "GET /v1/registry/"+sessionID)
	var info listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	for _, topic := range info.Topics {
		if strings.HasPrefix(topic, "notifications.github.acme.two") {
			t.Fatalf("the session still follows %s after acme/two left the answer: %v", topic, info.Topics)
		}
	}
	if !slices.Contains(info.Topics, "notifications.github.acme.pub.>") {
		t.Fatalf("the session no longer follows acme/pub, which stayed: %v", info.Topics)
	}
}

func TestAnUnknownRepositoryAnswerWithholdsOnlyGitHubFrames(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_unknown"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusOK, "the registration")

	rig.repositories.failWith(http.StatusServiceUnavailable)
	requireEdgeRefusal(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusServiceUnavailable, "repositories_unknown",
		"a registration naming acme/pub while the answer is 503")
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.5")
	rig.awaitWithheld(t, "answer_unknown", 1, "the acme/pub event withheld while no answer stands")
	agent, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	if frames[0].item.EventID != agent.EventID {
		t.Fatalf("the session's next frame is %s on %s, want the agent message: the acme/pub event was delivered with an answer %s old",
			frames[0].item.EventID, frames[0].item.Topic, edgeRepositoryAnswerLife+time.Second)
	}
	if got := frames[0].msg.Header.Get(bus.RelayHeaderGap); got != "true" {
		t.Fatalf("the frame after the withheld GitHub event carries %s %q, want true", bus.RelayHeaderGap, got)
	}
	if got := frames[0].msg.Header.Get("Envoy-Gap-Reason"); got != "repository_withheld" {
		t.Fatalf("the frame after the withheld GitHub event carries Envoy-Gap-Reason %q, want repository_withheld: a gap with no reason reads as the stream's retention gap", got)
	}
	if got := rig.withheld(t, "answer_unknown"); got != 1 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason="answer_unknown"} = %d, want 1`, got)
	}
}

func TestARepositoryGapOutlivesARelayRestart(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_gap_epoch"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusOK, "the registration")
	first, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), first)
	awaitEdgeAckOnFirstDelivery(t, rig, sessionID, firstSeq)

	rig.copyReachesEveryMessage(t)
	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.1")
	testwait.Eventually(t, "the edge to withhold the acme/pub event while no answer stands", func() bool {
		return rig.withheld(t, "answer_unknown") >= 1
	})
	awaitConsumerSettled(t, rig, sessionID)
	rig.requireSessionDeliveryCount(t, sessionID, 2)
	rig.repositories.failWith(0)
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-2", "notifications.github.acme.pub.>")),
		http.StatusOK, "the registration under a new delivery epoch")
	next, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, next)
	if gap, reason := frames[0].msg.Header.Get(bus.RelayHeaderGap), frames[0].msg.Header.Get(bus.RelayHeaderGapReason); gap != "true" || reason != bus.RelayGapRepositoryWithheld.Name() {
		t.Fatalf("the first frame after the withheld GitHub event and the relay's restart carries %s %q and %s %q, want true and %s",
			bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason, bus.RelayGapRepositoryWithheld.Name())
	}
}

func TestARepositoryGapOutlivesAMoveToAnotherListener(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_gap_moved"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusOK, "the registration")
	first, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), first)
	awaitEdgeAckOnFirstDelivery(t, rig, sessionID, firstSeq)

	rig.copyReachesEveryMessage(t)
	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.1")
	testwait.Eventually(t, "the edge to withhold the acme/pub event and mark the session's entry", func() bool {
		return rig.withheld(t, "answer_unknown") >= 1 && storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap != ""
	})
	rig.requireSessionDeliveryCount(t, sessionID, 2)

	moved := storedEdgeSessionEntry(t, rig, sessionID)
	moved.MachineID = "another-listener"
	if err := rig.deps.sessions.Put(sessionID, moved); err != nil {
		t.Fatalf("move %s to another listener: %v", sessionID, err)
	}
	testwait.Eventually(t, "this listener's relay to drop the session", func() bool {
		rig.relays.repositoryGapsMu.Lock()
		defer rig.relays.repositoryGapsMu.Unlock()
		_, noted := rig.relays.repositoryGaps[sessionID]
		return !noted
	})

	awaitConsumerSettled(t, rig, sessionID)
	rig.repositories.failWith(0)
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-2", "notifications.github.acme.pub.>")),
		http.StatusOK, "the registration that brings the session back to this listener")
	next, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, next)
	if gap, reason := frames[0].msg.Header.Get(bus.RelayHeaderGap), frames[0].msg.Header.Get(bus.RelayHeaderGapReason); gap != "true" || reason != bus.RelayGapRepositoryWithheld.Name() {
		t.Fatalf("the first frame after the withheld GitHub event and the move carries %s %q and %s %q, want true and %s",
			bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason, bus.RelayGapRepositoryWithheld.Name())
	}
	testwait.Eventually(t, "the sent mark to be cleared from the session's entry", func() bool {
		return storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap == ""
	})
}

// The end of a receive term forgets every gap mark the relay set noted in its process (stopAll),
// and a term that begins after it starts with none: the session's entry keeps the mark for the pod
// that relays the session next, which may send and clear it before this pod relays again. Here the
// edge withholds a GitHub event while no repository answer stands, so the relay notes the event's
// mark; the term ends (durableReceiver.end, sessionRelays.clearOwned), the mark is sent and cleared
// from the entry while this listener relays nothing, as the pod that relayed the session meanwhile
// would, and a term begins again, whose first frame carries no gap mark. Control: with stopAll
// keeping the noted marks, the mark outlives the term's end and the row fails.
func TestAReceiveTermsEndForgetsTheGapMarksItsRelaysNoted(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_gap_term_end"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusOK, "the registration")
	first, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), first)

	noted := func() string {
		rig.relays.repositoryGapsMu.Lock()
		defer rig.relays.repositoryGapsMu.Unlock()
		return rig.relays.repositoryGaps[sessionID]
	}
	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.1")
	testwait.Eventually(t, "the edge to withhold the acme/pub event and note its gap mark", func() bool {
		return rig.withheld(t, "answer_unknown") >= 1 && noted() != ""
	})
	mark := noted()

	rig.relays.clearOwned(nil)
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool { return noted() == "" }) {
		t.Fatalf("the relay set still notes the gap mark %q for %s 10 s after its receive term ended: a mark noted under a term outlives it", noted(), sessionID)
	}
	if err := rig.deps.sessions.ClearRepositoryGap(t.Context(), sessionID, mark, nil); err != nil {
		t.Fatalf("clear %s's mark %q as the next pod's relay does: %v", sessionID, mark, err)
	}
	rig.repositories.failWith(0)
	awaitConsumerSettled(t, rig, sessionID)
	rig.relays.setOwned(endlessTerm())
	if again := noted(); again != "" {
		t.Fatalf("the receive term that began after the end notes the gap mark %q for %s", again, sessionID)
	}

	next, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.collect(t, 1, 10*time.Second)
	requireFrames(t, frames, next)
	if gap, reason := frames[0].msg.Header.Get(bus.RelayHeaderGap), frames[0].msg.Header.Get(bus.RelayHeaderGapReason); gap != "" || reason != "" {
		t.Fatalf("the first frame of the term that began after the end carries %s %q and %s %q: the gap mark %q, which the next pod sent and cleared, is sent again",
			bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason, mark)
	}
}

func edgeConsumerInfo(t *testing.T, rig *edgeRig, sessionID string) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := rig.consumers.Info(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sessionID, err)
	}
	return info
}

func awaitEdgeAckOnFirstDelivery(t *testing.T, rig *edgeRig, sessionID string, seq uint64) {
	t.Helper()
	testwait.Until(t, "the first frame to be acknowledged", func() (uint64, bool) {
		floor := edgeConsumerInfo(t, rig, sessionID).AckFloor.Stream
		return floor, floor >= seq
	})
	rig.requireSessionDeliveryCount(t, sessionID, 1)
}

func awaitConsumerSettled(t *testing.T, rig *edgeRig, sessionID string) {
	t.Helper()
	info, err := rig.consumers.Info(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sessionID, err)
	}
	awaitAcked(t, rig.consumers, sessionID, info.Delivered.Stream)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
}

func TestAClearAfterAHandoverLeavesTheMarkOfALaterWithheldEvent(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_gap_handed_over"
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
	ctx := t.Context()
	relayA := rig.relays
	relayB := &sessionRelays{sessions: rig.deps.sessions, logger: rig.harness.config.logger}
	first, err := relayA.noteRepositoryGap(ctx, sessionID)
	if err != nil {
		t.Fatalf("relay A's mark of the first withheld event: %v", err)
	}
	carried := relayB.owedRepositoryGap(sessionID)
	if carried != first {
		t.Fatalf("UNKNOWN: relay B owes the mark %q, not relay A's %q on the entry, so its frame carries no adopted mark", carried, first)
	}
	later, err := relayA.noteRepositoryGap(ctx, sessionID)
	if err != nil {
		t.Fatalf("relay A's mark of the later withheld event: %v", err)
	}
	relayB.repositoryGapSent(ctx, sessionID, carried)
	if stored := storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap; stored == "" || stored != later {
		t.Fatalf("after relay B cleared the mark its frame carried (%q) the entry carries %q, not relay A's mark of the later withheld event (%q): the later event's gap, which no frame has carried, is lost",
			carried, stored, later)
	}
	if owed := relayA.owedRepositoryGap(sessionID); owed != later {
		t.Fatalf("relay A owes %q after relay B's clear, want its mark of the later withheld event, %q", owed, later)
	}
}

// If this test fails because it is brittle, delete it.
func TestARelaysGapMarkWritesEndWhileTheSessionBucketDoesNotAnswer(t *testing.T) {
	t.Parallel()
	if repositoryGapWriteTimeout >= bus.RequestTimeout {
		t.Fatalf("repositoryGapWriteTimeout is %s, not under bus.RequestTimeout (%s): the relay's gap writes are bounded no tighter than a read with no deadline of its own", repositoryGapWriteTimeout, bus.RequestTimeout)
	}
	for _, stall := range []struct {
		name  string
		apply func(t *testing.T, rig *edgeRig, sessionID string) <-chan context.Context
	}{
		{"the entry's write", func(t *testing.T, rig *edgeRig, sessionID string) <-chan context.Context {
			released := make(chan struct{})
			t.Cleanup(func() { close(released) })
			swapSessionBucket(t, rig.deps.consumers, rig.deps.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
				return stalledSessionEntryKV{stalledSessionGetKV{KeyValue: kv, key: sessionID, released: released}}
			})
			return nil
		}},
		{"the stream leader's read", func(t *testing.T, rig *edgeRig, sessionID string) <-chan context.Context {
			started := make(chan context.Context, 1)
			swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, func(old bus.KeyValue) bus.KeyValue {
				stalled := stalledGapLeaderReadKV{KeyValue: old.Legacy(), leader: old, key: sessionID, started: started}
				return bus.NewKeyValue(stalled, old.WatchHandle(), old.Streams())
			})
			return started
		}},
	} {
		t.Run(stall.name, func(t *testing.T) {
			fake := clocktest.New(time.Unix(0, 0))
			rig := newEdgeRigServing(t, edgeTestProjects(t), func(relay *sessionRelays) { relay.clock = fake })
			const sessionID = "ses_edge_gap_unanswered"
			requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
			if err := rig.deps.sessions.SetRepositoryGap(t.Context(), sessionID, "an-earlier-mark", nil); err != nil {
				t.Fatalf("mark %s's entry: %v", sessionID, err)
			}
			readStarted := stall.apply(t, rig, sessionID)
			ends := func(what string, write func()) {
				t.Helper()
				due := fake.Now().Add(repositoryGapWriteTimeout)
				done := make(chan struct{})
				go func() {
					defer close(done)
					write()
				}()
				fake.AwaitArmedAt(t, what+"'s deadline", due)
				var readCtx context.Context
				if readStarted != nil {
					readCtx = testwait.Receive(t, what+"'s leader read to start", readStarted)
				}
				select {
				case <-done:
					t.Fatalf("%s returned before its deadline", what)
				default:
				}
				fake.Set(due.Add(time.Nanosecond))
				if readCtx != nil && readCtx.Err() == nil {
					t.Fatalf("%s: the stream leader's read context was still live after the relay's deadline (%s)", what, repositoryGapWriteTimeout)
				}
				testwait.Receive(t, what+" to return after its deadline", done)
			}
			var markErr error
			ends("the relay's mark of a withheld event", func() { _, markErr = rig.relays.noteRepositoryGap(t.Context(), sessionID) })
			if !errors.Is(markErr, context.DeadlineExceeded) {
				t.Errorf("the relay's mark of a withheld event while %s does not answer ended with %v, want its deadline", stall.name, markErr)
			}
			ends("the relay's clear of the mark a frame carried", func() { rig.relays.repositoryGapSent(t.Context(), sessionID, "an-earlier-mark") })
		})
	}
	t.Run("the stream leader's read on a frozen connection", func(t *testing.T) {
		fake := clocktest.New(time.Unix(0, 0))
		rig := newEdgeRigServing(t, edgeTestProjects(t), func(relay *sessionRelays) { relay.clock = fake })
		const sessionID, earlierMark = "ses_edge_gap_frozen_leader", "an-earlier-mark"
		requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
		if err := rig.deps.sessions.SetRepositoryGap(t.Context(), sessionID, earlierMark, nil); err != nil {
			t.Fatalf("mark %s's entry: %v", sessionID, err)
		}

		server, uri := testnats.Start(t)
		frozen, err := jetstream.New(testnats.Connect(t, uri))
		if err != nil {
			t.Fatalf("a jetstream context on the server that stops answering: %v", err)
		}
		t.Cleanup(server.Freeze(t))
		swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, func(old bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(old.Legacy(), old.WatchHandle(), frozen)
		})

		cancelWrite := func(what string, write func(context.Context)) {
			t.Helper()
			runCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			due := fake.Now().Add(repositoryGapWriteTimeout)
			done := make(chan struct{})
			go func() {
				defer close(done)
				write(runCtx)
			}()
			fake.AwaitArmedAt(t, what+"'s deadline", due)
			cancel()
			testwait.Receive(t, what+" to return after the relay run is canceled", done)
		}

		var markErr error
		cancelWrite("the relay's mark", func(ctx context.Context) { _, markErr = rig.relays.noteRepositoryGap(ctx, sessionID) })
		if !errors.Is(markErr, context.Canceled) {
			t.Errorf("the relay's mark ended with %v, want context.Canceled", markErr)
		}

		cancelWrite("the relay's clear", func(ctx context.Context) { rig.relays.repositoryGapSent(ctx, sessionID, earlierMark) })
		const clearWarning = "edge listener could not clear the session's repository gap on its entry;"
		lines := edgeSessionLogLines(rig.harness.logs.String(), "WARN", clearWarning, sessionID)
		if len(lines) != 1 {
			t.Fatalf("the relay logged %d clear warnings for %s, want 1", len(lines), sessionID)
		}
		loggedErr, _ := lines[0]["error"].(string)
		if !strings.HasSuffix(loggedErr, ": "+context.Canceled.Error()) {
			t.Errorf("the relay's clear logged error %q, want context.Canceled", loggedErr)
		}
	})
}

type stalledSessionEntryKV struct {
	stalledSessionGetKV
}

func (kv stalledSessionEntryKV) Update(key string, value []byte, last uint64) (uint64, error) {
	if key != kv.key {
		return kv.stalledSessionGetKV.Update(key, value, last)
	}
	<-kv.released
	return 0, errors.New("the session bucket's write of the entry never answered")
}

type stalledGapLeaderReadKV struct {
	natsgo.KeyValue
	leader  bus.KeyValue
	key     string
	started chan<- context.Context
}

func (kv stalledGapLeaderReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key != kv.key {
		return kv.leader.NewestFromLeader(ctx, key)
	}
	kv.started <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAMarkAnotherRelayWritesDuringARunReachesTheRunsNextFrame(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_gap_live_run"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.call(t, http.MethodPost, rig.personToken(sessionID, "PRIV"), "/v1/interests/subscribe",
		consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.PRIV.>")), http.StatusOK, "the registration")
	first, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created")
	requireFrames(t, standIn.receive(t, 1), first)
	other := &sessionRelays{sessions: rig.deps.sessions, logger: rig.harness.config.logger}
	mark, err := other.noteRepositoryGap(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("the other relay's mark: %v", err)
	}
	next, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, next)
	if gap, reason := frames[0].msg.Header.Get(bus.RelayHeaderGap), frames[0].msg.Header.Get(bus.RelayHeaderGapReason); gap != "true" || reason != bus.RelayGapRepositoryWithheld.Name() {
		t.Fatalf("the live run's frame after the other relay's mark %q carries %s %q and %s %q, want true and %s; the entry holds %q for a later run",
			mark, bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason, bus.RelayGapRepositoryWithheld.Name(), storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap)
	}
	testwait.Eventually(t, "the mark the frame carried to be cleared from the session's entry", func() bool {
		return storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap == ""
	})
}

func TestARelayRunCarriesAMarkOnceWhileItsCopyTrailsTheClear(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID, mark = "ses_edge_gap_carried_once", "the-other-listeners-mark"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.call(t, http.MethodPost, rig.personToken(sessionID, "PRIV"), "/v1/interests/subscribe",
		consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.PRIV.>")), http.StatusOK, "the registration")
	first, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created")
	requireFrames(t, standIn.receive(t, 1), first)

	other, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	if err := other.SetRepositoryGap(t.Context(), sessionID, mark, nil); err != nil {
		t.Fatalf("the other listener's mark: %v", err)
	}
	testwait.Eventually(t, "this listener's copy of the entry to show the other listener's mark", func() bool {
		entry, _ := rig.deps.sessions.Lookup(sessionID)
		return entry.RepositoryGap == mark
	})
	rig.deps.sessions.StopWatch()
	if err := other.ClearRepositoryGap(t.Context(), sessionID, mark, nil); err != nil {
		t.Fatalf("the other listener's clear: %v", err)
	}
	if stored := storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap; stored != "" {
		t.Fatalf("UNKNOWN: the bucket's entry carries %q after the other listener's clear, want none", stored)
	}

	carried, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, carried)
	if gap := frames[0].msg.Header.Get(bus.RelayHeaderGap); gap != "true" {
		t.Fatalf("UNKNOWN: the frame after the other listener's mark carries %s %q, not the mark this listener's copy shows, so the row tests nothing", bus.RelayHeaderGap, gap)
	}
	if entry, _ := rig.deps.sessions.Lookup(sessionID); entry.RepositoryGap != mark {
		t.Fatalf("UNKNOWN: this listener's copy of the entry carries %q after the run's clear, not the mark %q it trails the clear of", entry.RepositoryGap, mark)
	}
	next, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-3.comment.created")
	frames = standIn.receive(t, 1)
	requireFrames(t, frames, next)
	if gap, reason := frames[0].msg.Header.Get(bus.RelayHeaderGap), frames[0].msg.Header.Get(bus.RelayHeaderGapReason); gap != "" || reason != "" {
		t.Fatalf("the run's frame after the one that carried mark %q carries %s %q and %s %q: the same gap notice is sent twice while this listener's copy trails the clear",
			mark, bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason)
	}
}

func TestARegistrationKeepsAGapMarkAnotherListenerSetSinceItsRead(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_gap_raced"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration")

	rig.deps.sessions.StopWatch()
	other, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	if err := other.SetRepositoryGap(t.Context(), sessionID, "the-other-listeners-mark", nil); err != nil {
		t.Fatalf("mark %s's entry from the other listener: %v", sessionID, err)
	}
	marked, markedRevision := storedEdgeSessionRecord(t, rig, sessionID)
	if marked.RepositoryGap == "" {
		t.Fatalf("UNKNOWN: the other listener's mark of %s is not on the stored entry", sessionID)
	}
	if cached, err := rig.deps.sessions.Get(sessionID); err != nil || cached.RepositoryGap != "" {
		t.Fatalf("UNKNOWN: this listener's copy of %s's entry reads %+v (%v), not the entry without the mark, so the registration below is not made over a stale read", sessionID, cached, err)
	}
	rig.harness.sessionClock.Advance(time.Millisecond)

	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration after the other listener's mark")
	stored, revision := storedEdgeSessionRecord(t, rig, sessionID)
	if revision <= markedRevision {
		t.Fatalf("UNKNOWN: %s's stored entry %+v was not written by the second registration (revision %d, other listener's mark revision %d)", sessionID, stored, revision, markedRevision)
	}
	if stored.RepositoryGap != "the-other-listeners-mark" {
		t.Fatalf("after this listener's registration %s's stored entry is %+v: the gap mark the other listener set since this listener's read is lost", sessionID, stored)
	}
}

func TestAWithheldEventIsAcknowledgedOnlyOnceItsGapMarkIsStored(t *testing.T) {
	t.Parallel()
	requireWithheldEventGivenBackUntilMarked(t, "ses_edge_gap_durable", func(bucket natsgo.KeyValue, sessionID string) error {
		_, err := bucket.Put(sessionID, []byte(`{"machine_id":7}`))
		return err
	})
}

func TestAWithheldEventIsGivenBackWhileTheSessionHasNoEntry(t *testing.T) {
	t.Parallel()
	requireWithheldEventGivenBackUntilMarked(t, "ses_edge_gap_no_entry", func(bucket natsgo.KeyValue, sessionID string) error {
		return bucket.Delete(sessionID)
	})
}

func requireWithheldEventGivenBackUntilMarked(t *testing.T, sessionID string, spoil func(bucket natsgo.KeyValue, sessionID string) error) {
	t.Helper()
	rig := newEdgeRigServing(t, edgeTestProjects(t), shortenEdgeNakLadder)
	event := giveBackWithheldEvent(t, rig, sessionID, spoil)
	if info := event.consumer(); info.AckFloor.Stream >= event.seq {
		t.Fatalf("%s's consumer acknowledged the withheld acme/pub event (seq %d, ack floor %d) while its entry could not carry the gap mark: a move before the next frame loses the mark",
			sessionID, event.seq, info.AckFloor.Stream)
	}
	if got := rig.withheld(t, "answer_unknown"); got > 0 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason="answer_unknown"} = %d while the event is given back, want it counted only when it is acknowledged`, got)
	}

	event.restore()
	testwait.Eventually(t, "the redelivered event to mark the entry and be acknowledged", func() bool {
		return storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap != "" && event.consumer().AckFloor.Stream >= event.seq
	})
	event.requireNakChain(event.seq, event.consumer().Delivered.Consumer-event.before-1)
	if got := rig.withheld(t, "answer_unknown"); got != 1 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason="answer_unknown"} = %d, want 1: the event is withheld once, however often it was given back`, got)
	}
}

type givenBackEvent struct {
	consumer        func() *jetstream.ConsumerInfo
	standIn         *sessionStandIn
	seq             uint64
	before          uint64
	restore         func()
	requireNakChain func(seq, count uint64)
	requireAck      func(seq, attempt uint64)
}

func shortenEdgeNakLadder(relay *sessionRelays) { relay.nakDelay = 20 * time.Millisecond }

func watchEdgeNaks(t *testing.T, rig *edgeRig, sessionID string) (requireNakChain, requireAck func(uint64, uint64)) {
	t.Helper()
	conn := rig.harness.client.Conn
	name, _ := bus.SessionConsumerName(sessionID)
	acks, err := conn.SubscribeSync("$JS.ACK." + bus.Stream + "." + name + ".>")
	if err != nil {
		t.Fatalf("watch %s's consumer acknowledgments: %v", sessionID, err)
	}
	marker := conn.NewInbox()
	markers, err := conn.SubscribeSync(marker)
	if err != nil {
		t.Fatalf("watch the marker after %s's acknowledgments: %v", sessionID, err)
	}
	ctx := testwait.Context(t)
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("start watching %s's acknowledgments: %v", sessionID, err)
	}
	type delivery struct{ seq, attempt uint64 }
	naked := make(map[delivery]bool)
	acked := make(map[uint64]uint64)
	readThroughMarker := func() {
		t.Helper()
		if err := rig.deps.consumers.consumers.Publish(ctx, &natsgo.Msg{Subject: marker}, nil); err != nil {
			t.Fatalf("send the marker after %s's acknowledgments: %v", sessionID, err)
		}
		if _, err := markers.NextMsgWithContext(ctx); err != nil {
			t.Fatalf("receive the marker after %s's acknowledgments: %v", sessionID, err)
		}
		pending, _, err := acks.Pending()
		if err != nil {
			t.Fatalf("count %s's observed acknowledgments: %v", sessionID, err)
		}
		for range pending {
			msg, err := acks.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read %s's observed acknowledgment: %v", sessionID, err)
			}
			isNak := strings.HasPrefix(string(msg.Data), "-NAK")
			if !isNak && string(msg.Data) != "+ACK" {
				continue
			}
			ack := *msg
			ack.Reply = msg.Subject
			meta, err := ack.Metadata()
			if err != nil {
				t.Fatalf("read the delivery named by acknowledgment %q: %v", msg.Subject, err)
			}
			if isNak {
				naked[delivery{meta.Sequence.Stream, meta.NumDelivered}] = true
			} else {
				acked[meta.Sequence.Stream] = meta.NumDelivered
			}
		}
	}
	requireNakChain = func(seq, count uint64) {
		t.Helper()
		readThroughMarker()
		for i := uint64(1); i <= count; i++ {
			if !naked[delivery{seq, i}] {
				t.Fatalf("%s's relay recorded a give-back of stream seq %d delivery %d but published no NAK; the server would redeliver only after ack wait", sessionID, seq, i)
			}
		}
	}
	requireAck = func(seq, attempt uint64) {
		t.Helper()
		readThroughMarker()
		got, ok := acked[seq]
		if !ok {
			t.Fatalf("%s's relay published no +ACK for stream seq %d; want delivery %d", sessionID, seq, attempt)
		}
		if got != attempt {
			t.Fatalf("%s's relay published +ACK for stream seq %d on delivery %d; want delivery %d", sessionID, seq, got, attempt)
		}
	}
	return requireNakChain, requireAck
}

func edgeGiveBacks(rig *edgeRig, sessionID string) int {
	rig.relays.repositoryGapsMu.Lock()
	defer rig.relays.repositoryGapsMu.Unlock()
	return rig.relays.givenBack[sessionID]
}

func awaitEdgeGiveBack(t *testing.T, rig *edgeRig, sessionID string, event givenBackEvent, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s's relay to record give-back %d", sessionID, count), func() (int, bool) {
		got := edgeGiveBacks(rig, sessionID)
		return got, got >= count
	})
	event.requireNakChain(event.seq, uint64(count))
}

func giveBackWithheldEvent(t *testing.T, rig *edgeRig, sessionID string, spoil func(bucket natsgo.KeyValue, sessionID string) error) givenBackEvent {
	t.Helper()
	requireNakChain, requireAck := watchEdgeNaks(t, rig, sessionID)
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusOK, "the registration")
	first, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), first)
	consumer := func() *jetstream.ConsumerInfo { return edgeConsumerInfo(t, rig, sessionID) }
	awaitEdgeAckOnFirstDelivery(t, rig, sessionID, firstSeq)

	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	whole, err := bucket.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's entry: %v", sessionID, err)
	}
	rig.copyReachesEveryMessage(t)
	rig.deps.sessions.StopWatch()
	if err := spoil(bucket, sessionID); err != nil {
		t.Fatalf("make %s's stored entry one no mark can be written on: %v", sessionID, err)
	}

	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	before := consumer().Delivered.Consumer
	rig.storeGithubEvent(t, "acme/pub", "pr.1")
	info := testwait.Until(t, "the relay to give back or acknowledge the acme/pub event", func() (*jetstream.ConsumerInfo, bool) {
		given := edgeGiveBacks(rig, sessionID)
		info := consumer()
		return info, info.Delivered.Stream > firstSeq && (given >= 1 || info.AckFloor.Stream >= info.Delivered.Stream)
	})
	seq := info.Delivered.Stream
	if info.AckFloor.Stream >= seq {
		t.Fatalf("%s's consumer acknowledged the withheld acme/pub event (seq %d, ack floor %d) while its entry could not carry the gap mark: a move before the next frame loses the mark",
			sessionID, seq, info.AckFloor.Stream)
	}
	requireNakChain(seq, 1)
	testwait.Until(t, "the server to redeliver the first given-back event", func() (uint64, bool) {
		got := consumer().Delivered.Consumer
		return got, got >= before+2
	})
	return givenBackEvent{
		consumer: consumer, standIn: standIn, seq: seq, before: before,
		requireNakChain: requireNakChain, requireAck: requireAck,
		restore: func() {
			t.Helper()
			if _, err := bucket.Put(sessionID, whole.Value()); err != nil {
				t.Fatalf("write %s's entry whole again: %v", sessionID, err)
			}
		},
	}
}

func TestAGivenBackEventIsLoggedOnceUntilItsSessionsEntryTakesAMark(t *testing.T) {
	t.Parallel()
	const gaveBack, marked = "edge listener gave a withheld GitHub event back to the server", "edge listener recorded a gap mark on the session's entry again"
	const sessionID = "ses_edge_gap_logged_once"
	rig := newEdgeRigServing(t, []string{"PRIV"}, shortenEdgeNakLadder)
	event := giveBackWithheldEvent(t, rig, sessionID, func(bucket natsgo.KeyValue, sessionID string) error {
		_, err := bucket.Put(sessionID, []byte(`{"machine_id":7}`))
		return err
	})
	awaitEdgeGiveBack(t, rig, sessionID, event, 2)
	awaitEdgeGiveBack(t, rig, sessionID, event, 3)
	if lines := edgeLogLines(rig.harness.logs.String(), "WARN", gaveBack); len(lines) != 1 || lines[0]["session_id"] != sessionID {
		t.Fatalf("an event given back at each of its deliveries logged %d WARN lines, want 1 naming %s, when the give-backs began:\n%s",
			len(lines), sessionID, rig.harness.logs.String())
	}
	if lines := edgeLogLines(rig.harness.logs.String(), "INFO", marked); len(lines) != 0 {
		t.Fatalf("the entry still takes no mark, and the log says it does:\n%s", rig.harness.logs.String())
	}

	event.restore()
	testwait.Eventually(t, "the redelivered event to mark the entry and be acknowledged", func() bool {
		return event.consumer().AckFloor.Stream >= event.seq
	})
	event.requireNakChain(event.seq, event.consumer().Delivered.Consumer-event.before-1)
	lines := edgeLogLines(rig.harness.logs.String(), "INFO", marked)
	if len(lines) != 1 || lines[0]["session_id"] != sessionID {
		t.Fatalf("the mark that landed after the give-backs logged %d lines saying the entry takes marks again, want 1 naming %s:\n%s",
			len(lines), sessionID, rig.harness.logs.String())
	}
	if given, _ := lines[0]["given_back"].(float64); given < 2 {
		t.Errorf("the line that ends the give-backs counts %v of them, want at least the 2 before the third delivery", lines[0]["given_back"])
	}
}

func TestARunOfGiveBacksEndsWhenAFreshAnswerRelaysTheEvent(t *testing.T) {
	t.Parallel()
	const gaveBack, decided = "edge listener gave a withheld GitHub event back to the server", "edge listener decides the session's GitHub events by a fresh repository answer again"
	const sessionID = "ses_edge_gap_answer_back"
	rig := newEdgeRigServing(t, []string{"PRIV"}, shortenEdgeNakLadder)
	event := giveBackWithheldEvent(t, rig, sessionID, func(bucket natsgo.KeyValue, sessionID string) error {
		_, err := bucket.Put(sessionID, []byte(`{"machine_id":7}`))
		return err
	})
	if lines := edgeLogLines(rig.harness.logs.String(), "WARN", gaveBack); len(lines) != 1 {
		t.Fatalf("UNKNOWN: the first give-back logged %d WARN lines, want 1:\n%s", len(lines), rig.harness.logs.String())
	}

	rig.repositories.failWith(0)
	rig.tick(t)
	testwait.Eventually(t, "the given-back event to be relayed and acknowledged", func() bool {
		return event.consumer().AckFloor.Stream >= event.seq
	})
	event.requireNakChain(event.seq, event.consumer().Delivered.Consumer-event.before-1)
	ends := edgeLogLines(rig.harness.logs.String(), "INFO", decided)
	if len(ends) != 1 || ends[0]["session_id"] != sessionID {
		t.Errorf("the relay of the given-back event by a fresh answer logged %d lines ending the run, want 1 naming %s", len(ends), sessionID)
	} else if given, _ := ends[0]["given_back"].(float64); given < 1 {
		t.Errorf("the line that ends the run counts %v give-backs, want at least 1", ends[0]["given_back"])
	}

	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.2")
	info := testwait.Until(t, "the relay to give back the second outage's event", func() (*jetstream.ConsumerInfo, bool) {
		given := edgeGiveBacks(rig, sessionID)
		info := event.consumer()
		return info, info.Delivered.Stream > event.seq && given >= 1
	})
	event.requireNakChain(info.Delivered.Stream, 1)
	testwait.Eventually(t, "the server to redeliver the second outage's event", func() bool {
		return event.consumer().NumRedelivered >= 1
	})
	if lines := edgeLogLines(rig.harness.logs.String(), "WARN", gaveBack); len(lines) != 2 {
		t.Fatalf("a give-back of a second outage, after a fresh answer ended the first, logged %d WARN lines in all, want 2:\n%s", len(lines), rig.harness.logs.String())
	}
}

func TestADropNoAnswerDecidedLeavesARunOfGiveBacksOpen(t *testing.T) {
	t.Parallel()
	const gaveBack, decided = "edge listener gave a withheld GitHub event back to the server", "edge listener decides the session's GitHub events by a fresh repository answer again"
	const sessionID = "ses_edge_gap_unnamed_drop"
	rig := newEdgeRigServing(t, []string{"PRIV"}, shortenEdgeNakLadder)
	event := giveBackWithheldEvent(t, rig, sessionID, func(bucket natsgo.KeyValue, sessionID string) error {
		_, err := bucket.Put(sessionID, []byte(`{"machine_id":7}`))
		return err
	})
	subject := contracts.GithubRepositoryPrefix("acme", "pub") + ".pr.unnamed"
	item := listenerTestEnvelope(subject, "edge-github-"+id.New())
	item.Source = "github"
	item.Payload = `{"kind":"pr","action":"opened"}`
	unnamed, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a GitHub event that names no repository: %v", err)
	}
	awaitEdgeGiveBack(t, rig, sessionID, event, 2)
	testwait.Eventually(t, "the server to deliver the unnamed event and the given-back event's third delivery", func() bool {
		return event.consumer().Delivered.Consumer >= event.before+4
	})
	rig.noneThroughMarker(t, event.standIn, sessionID)
	event.requireAck(unnamed.Sequence, 1)
	if got := rig.withheld(t, "not_in_project"); got != 1 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason="not_in_project"} = %d, want 1`, got)
	}
	if lines := edgeLogLines(rig.harness.logs.String(), "INFO", decided); len(lines) != 0 {
		t.Errorf("a drop of an event that names no repository logged %d lines ending the run, want 0: no answer decided it", len(lines))
	}
	if lines := edgeLogLines(rig.harness.logs.String(), "WARN", gaveBack); len(lines) != 1 {
		t.Fatalf("the give-backs around a drop no answer decided logged %d WARN lines, want 1: the run goes on:\n%s", len(lines), rig.harness.logs.String())
	}
}

type nakAcker struct{ err error }

func (nakAcker) Ack() error                         { return nil }
func (nakAcker) InProgress() error                  { return nil }
func (a nakAcker) NakWithDelay(time.Duration) error { return a.err }

func TestAGiveBackWhoseNakFailsIsLoggedEveryTime(t *testing.T) {
	t.Parallel()
	const gaveBack, unNaked = "edge listener gave a withheld GitHub event back to the server", "edge listener could not give a withheld GitHub event back to the server"
	logs := &cmdtest.LockedBuffer{}
	m := &sessionRelays{logger: logging.NewWithWriter("test", logs)}
	marking := errors.New("mark session ses_nak's repository gap: the bucket holds no entry of it")
	refused := errors.New("nats: connection closed")
	const subject = "notifications.github.acme.pub.pr.1"
	m.giveBackWithheld("ses_nak", bus.SessionMessage{Subject: subject, StreamSeq: 7, Delivered: 1, SessionAcker: nakAcker{}}, marking)
	m.giveBackWithheld("ses_nak", bus.SessionMessage{Subject: subject, StreamSeq: 7, Delivered: 2, SessionAcker: nakAcker{err: refused}}, marking)
	m.giveBackWithheld("ses_nak", bus.SessionMessage{Subject: subject, StreamSeq: 7, Delivered: 3, SessionAcker: nakAcker{}}, marking)
	if lines := edgeLogLines(logs.String(), "WARN", gaveBack); len(lines) != 1 {
		t.Fatalf("three give-backs of one run logged %d WARN lines starting the run, want 1:\n%s", len(lines), logs.String())
	}
	lines := edgeLogLines(logs.String(), "WARN", unNaked)
	if len(lines) != 1 {
		t.Fatalf("the second give-back, whose nak failed, logged %d lines naming the failed nak, want 1:\n%s", len(lines), logs.String())
	}
	if text, _ := lines[0]["error"].(string); lines[0]["session_id"] != "ses_nak" || lines[0]["stream_seq"] != float64(7) || !strings.Contains(text, refused.Error()) {
		t.Errorf("the failed nak's line names session %v, stream_seq %v, error %q; want ses_nak, 7 and %q", lines[0]["session_id"], lines[0]["stream_seq"], text, refused)
	}
}

func TestAnEdgeComparesRepositoriesIgnoringCase(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_case"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	before := rig.repositories.calls.Load()
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.Acme.Pub.>"), http.StatusOK, "an interest in Acme/Pub")
	if rig.repositories.calls.Load() == before {
		t.Fatal("the registration naming Acme/Pub read no repository answer; the answer is read fresh at each one")
	}
	event := rig.storeGithubEvent(t, "Acme/Pub", "pr.9")
	requireFrames(t, standIn.receive(t, 1), event)
}

func TestAnEdgeRepositoriesRefusalCopiesNoBrokerText(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const named, stored = "ses_edge_unknown_named", "ses_edge_unknown_stored"
	rig.placeElsewhereFollowing(t, stored, []string{}, "notifications.github.acme.pub.>")
	rig.repositories.failWith(http.StatusServiceUnavailable)
	for _, call := range []struct {
		session string
		topics  []string
	}{
		{named, []string{"notifications.github.acme.pub.>"}},
		{stored, nil},
	} {
		recorder := rig.subscribe(t, rig.personToken(call.session, "PRIV"), call.session, call.topics...)
		requireEdgeRefusal(t, recorder, http.StatusServiceUnavailable, "repositories_unknown", fmt.Sprintf("%s's registration naming %v while the broker answers 503", call.session, call.topics))
		for _, broker := range []string{"REPOSITORIES_UNKNOWN", "the stand-in answers"} {
			if strings.Contains(recorder.Body.String(), broker) {
				t.Errorf("%s's 503 copies the broker's answer (%q): %s", call.session, broker, recorder.Body.String())
			}
		}
	}
}

func TestAnEdgeRegistrationRelaysTheBrokersRetryAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, retryAfter string }{
		{"7 s", "7"},
		{"90 s", "90"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRig(t)
			if !rig.edgeOn() {
				t.Fatal("this row tests an edge listener: ENVOY_EDGE_PROJECTS is set empty")
			}
			const sessionID = "ses_edge_retry_after"
			rig.repositories.replay(keySetOutage(t, row.retryAfter))
			recorder := rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID, "notifications.github.acme.pub.>")
			requireEdgeRefusal(t, recorder, http.StatusServiceUnavailable, refusal.RepositoriesUnknown.String(), "a registration naming acme/pub while the broker answers 503 asking "+row.retryAfter+" s")
			if got := recorder.Header().Get("Retry-After"); got != row.retryAfter {
				t.Fatalf("the registration's 503 carries Retry-After %q, want the broker's %s", got, row.retryAfter)
			}
		})
	}
}

func TestAnEdgeRefreshWaitsOutA503sRetryAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		retryAfter string
		readAt     time.Duration
	}{
		{"45 s", "45", 2 * edgeRepositoryRefresh},
		{"5 s at 30 s", "5", edgeRepositoryRefresh},
		{"90 s", "90", 2 * edgeRepositoryRefresh},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRig(t)
			if !rig.edgeOn() {
				t.Fatal("this row tests an edge listener: ENVOY_EDGE_PROJECTS is set empty")
			}
			rig.tick(t)
			rig.repositories.replay(keySetOutage(t, row.retryAfter))
			before := rig.repositories.calls.Load()
			rig.tick(t)
			if asked := rig.repositories.calls.Load() - before; asked != 1 {
				t.Fatalf("the refresh asked the broker %d times, want once, answered 503 asking %s s", asked, row.retryAfter)
			}
			rig.repositories.replay(nil)
			rig.repositories.answer("PRIV", "acme/after")
			for elapsed := edgeRepositoryRefresh; elapsed <= row.readAt; elapsed += edgeRepositoryRefresh {
				rig.clock.advance(edgeRepositoryRefresh)
				before := rig.repositories.calls.Load()
				rig.tick(t)
				asked := rig.repositories.calls.Load() - before
				if elapsed < row.readAt && asked != 0 {
					t.Fatalf("the refresh %s after the 503 asking %s s asked the broker %d times, want none before the wait has passed", elapsed, row.retryAfter, asked)
				}
				if elapsed == row.readAt && asked != 1 {
					t.Fatalf("the refresh %s after the 503 asking %s s asked the broker %d times, want once: the wait has passed", elapsed, row.retryAfter, asked)
				}
			}
			if repositories, complete := rig.reader.standing([]string{"PRIV"}); !complete || !slices.Equal(repositories, []string{"acme/after"}) {
				t.Fatalf("after the read %s on, PRIV stands at %v (complete %t), want the stand-in's 200 naming [acme/after]", row.readAt, repositories, complete)
			}
		})
	}
}

func TestAnEdgeRelaysOnlyTheEventsOfTheRepositoryItsAnswerNames(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_dotted"
	rig.repositories.answer("PRIV", "acme/a.b")
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.a_b.>"), http.StatusOK, "an interest in acme/a.b, which its subject writes acme.a_b")
	other := rig.storeGithubEvent(t, "acme/a_b", "pr.1")
	own := rig.storeGithubEvent(t, "acme/a.b", "pr.2")
	if otherPrefix, ownPrefix := contracts.GithubRepositoryPrefix("acme", "a_b"), contracts.GithubRepositoryPrefix("acme", "a.b"); otherPrefix != ownPrefix {
		t.Fatalf("UNKNOWN: acme/a_b's events are under %s and acme/a.b's under %s, not one subject", otherPrefix, ownPrefix)
	}
	frames := standIn.receive(t, 1)
	if frames[0].item.EventID == other.EventID {
		t.Fatalf("the event of acme/a_b reached a session whose answer names acme/a.b alone")
	}
	requireFrames(t, frames, own)
	rig.awaitWithheld(t, "not_in_project", 1, "the acme/a_b event withheld")
}

func TestAnEdgeRepositoriesRefusalRecordsTheUnrenewedClaims(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID, role = "ses_edge_unknown_renewal", "legion-priv-priv-8-tester"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the session's registration")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role)),
		http.StatusOK, "the claim of "+role)
	rig.repositories.failWith(http.StatusServiceUnavailable)
	requireEdgeRefusal(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>"), http.StatusServiceUnavailable, "repositories_unknown",
		"a registration naming acme/pub while the broker answers 503")
	if _, recorded := rig.deps.registry.RenewalFailedWithin(role, sessionID, time.Minute); !recorded {
		t.Fatalf("the 503 recorded no renewal failure of %s for %s: the claim reads as renewed though the registration renewed nothing", role, sessionID)
	}
}

func TestAnEdgeRepositoryReadFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		_, _ = io.WriteString(w, `{"project":"PRIV","repositories":["acme/other"]}`)
	}))
	t.Cleanup(other.Close)
	broker := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	t.Cleanup(broker.Close)
	reader := newEdgeRepositories(broker.URL, listenerBrokerAccount(edgeAccountToken), []string{"PRIV"},
		newEdgeWithheldCounter(metrics.New()), logging.NewWithWriter("test", &cmdtest.LockedBuffer{}))
	repositories, err := reader.read(t.Context(), "PRIV")
	if !errors.Is(err, errRepositoriesUnknown) || elsewhere.Load() != 0 {
		t.Fatalf("a read that the broker redirects answered %v, %v, and the other server got %d requests; want unknown repositories and no request", repositories, err, elsewhere.Load())
	}
}

func TestAnEdgeRefreshReadsEachProjectOnItsOwn(t *testing.T) {
	t.Parallel()
	var slowWaiting atomic.Int32
	slowEntered := make(chan struct{})
	release := make(chan struct{})
	var readWhileSlowWaited atomic.Bool
	privRead := make(chan struct{})
	transport := roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		project := request.URL.Query().Get("project")
		if project == "SLOW" {
			slowWaiting.Add(1)
			close(slowEntered)
			defer slowWaiting.Add(-1)
			select {
			case <-release:
			case <-request.Context().Done():
				return nil, request.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("{}")), Request: request}, nil
		}
		defer close(privRead)
		select {
		case <-slowEntered:
			readWhileSlowWaited.Store(slowWaiting.Load() == 1)
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
		body := fmt.Sprintf(`{"project":%q,"repositories":["acme/pub"]}`, project)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})
	reader := newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), []string{"SLOW", "PRIV"},
		newEdgeWithheldCounter(metrics.New()), logging.New("test"))
	reader.client = &http.Client{Transport: transport}
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader.refresh(t.Context())
	}()
	testwait.Receive(t, "PRIV's repository read", privRead)
	close(release)
	testwait.Receive(t, "the repository refresh to finish", done)
	if !readWhileSlowWaited.Load() {
		t.Fatal("the refresh read PRIV's answer only once SLOW's read had ended: a project whose read hangs holds back every project after it")
	}
	if repositories, complete := reader.standing([]string{"PRIV"}); !complete || !slices.Equal(repositories, []string{"acme/pub"}) {
		t.Fatalf("after the refresh PRIV stands %v (complete %t), want [acme/pub]", repositories, complete)
	}
}

func TestAnEdgeRefreshLogsARunOfFailedReadsOnceAndItsEnd(t *testing.T) {
	t.Parallel()
	const failed, again = "edge listener could not read its project's repositories", "edge listener read its project's repositories again"
	var refusing atomic.Bool
	newReader := func() (*edgeRepositories, *cmdtest.LockedBuffer, *listenerClock) { return refusableReader(&refusing) }

	reader, logs, clock := newReader()
	answered := clock.Now()
	reader.refresh(t.Context())
	refusing.Store(true)
	for pass := range 3 {
		clock.Advance(edgeRepositoryRefresh)
		reader.refresh(t.Context())
		if _, complete := reader.standing([]string{"PRIV"}); pass == 0 && !complete {
			t.Fatalf("one failed read %s after PRIV's answer left PRIV no fresh answer, want the answer, which lives %s, to stand", edgeRepositoryRefresh, edgeRepositoryAnswerLife)
		}
	}
	warnings := edgeLogLines(logs.String(), "WARN", failed)
	if len(warnings) != 1 {
		t.Fatalf("three failed refreshes of PRIV logged %d WARN lines, want 1, when the run of failed reads began:\n%s", len(warnings), logs.String())
	}
	if warnings[0]["project"] != "PRIV" {
		t.Errorf("the WARN names project %v, want PRIV", warnings[0]["project"])
	}
	requireLoggedTime(t, warnings[0], "withheld_from", answered.Add(edgeRepositoryAnswerLife))
	if ends := edgeLogLines(logs.String(), "INFO", again); len(ends) != 0 {
		t.Fatalf("the reads of PRIV still fail, and the log says they succeed again:\n%s", logs.String())
	}

	refusing.Store(false)
	clock.Advance(edgeRepositoryRefresh)
	reader.refresh(t.Context())
	reader.refresh(t.Context())
	ends := edgeLogLines(logs.String(), "INFO", again)
	if len(ends) != 1 {
		t.Fatalf("two good refreshes of PRIV after three failed ones logged %d lines saying its reads succeed again, want 1:\n%s", len(ends), logs.String())
	}
	if ends[0]["project"] != "PRIV" || ends[0]["failed_reads"] != float64(3) {
		t.Errorf("the end of the run names project %v and failed_reads %v, want PRIV and 3", ends[0]["project"], ends[0]["failed_reads"])
	}

	fresh, freshLogs, freshClock := newReader()
	refusing.Store(true)
	fresh.refresh(t.Context())
	warnings = edgeLogLines(freshLogs.String(), "WARN", failed)
	if len(warnings) != 1 {
		t.Fatalf("a failed first read of PRIV logged %d WARN lines, want 1:\n%s", len(warnings), freshLogs.String())
	}
	requireLoggedTime(t, warnings[0], "withheld_from", freshClock.Now())
}

func refusableReader(refusing *atomic.Bool) (reader *edgeRepositories, logs *cmdtest.LockedBuffer, clock *listenerClock) {
	logs = &cmdtest.LockedBuffer{}
	clock = &listenerClock{now: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)}
	reader = newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), []string{"PRIV"},
		newEdgeWithheldCounter(metrics.New()), logging.NewWithWriter("test", logs))
	reader.client = &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		if refusing.Load() {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader(`{"error":"unavailable"}`)), Request: request}, nil
		}
		body := fmt.Sprintf(`{"project":%q,"repositories":["acme/pub"]}`, request.URL.Query().Get("project"))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	reader.now = clock.Now
	return reader, logs, clock
}

func TestAGoodRegistrationReadEndsARunOfFailedRefreshes(t *testing.T) {
	t.Parallel()
	const failed, again = "edge listener could not read its project's repositories", "edge listener read its project's repositories again"
	var refusing atomic.Bool
	reader, logs, clock := refusableReader(&refusing)
	refusing.Store(true)
	reader.refresh(t.Context())

	clock.Advance(edgeRepositoryRefresh)
	refusing.Store(false)
	answered := clock.Now()
	if repositories, err := reader.readFresh(t.Context(), []string{"PRIV"}); err != nil || !slices.Equal(repositories, []string{"acme/pub"}) {
		t.Fatalf("UNKNOWN: the registration's read of PRIV answered %v, %v; want [acme/pub]", repositories, err)
	}
	ends := edgeLogLines(logs.String(), "INFO", again)
	if len(ends) != 1 || ends[0]["failed_reads"] != float64(1) {
		t.Errorf("a registration's good read after one failed refresh logged %d lines ending the run (%v), want 1 with failed_reads 1", len(ends), ends)
	}

	refusing.Store(true)
	clock.Advance(edgeRepositoryRefresh)
	reader.refresh(t.Context())
	warnings := edgeLogLines(logs.String(), "WARN", failed)
	if len(warnings) != 2 {
		t.Fatalf("a failed refresh after a registration's good read logged %d WARN lines in all, want 2: the good read ended the first run:\n%s", len(warnings), logs.String())
	}
	requireLoggedTime(t, warnings[1], "withheld_from", answered.Add(edgeRepositoryAnswerLife))
}

func TestAnEdgePruneLogsARunOfFailedRemovalsOnce(t *testing.T) {
	t.Parallel()
	const failed, removed = "edge listener could not remove the interests of a repository that left the session's projects", "edge listener removed the interests of a repository that left the session's projects"
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const sessionID, two = "ses_edge_prune_failing", "notifications.github.acme.two.>"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>", two), http.StatusOK, "the registration")
	rig.tick(t)
	rig.repositories.answer("PRIV", "acme/pub")
	rig.tick(t)

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 3 {
		pruneEdgeInterests(ended, rig.deps, "test-machine")
	}
	warnings := edgeLogLines(rig.harness.logs.String(), "WARN", failed)
	if len(warnings) != 1 {
		t.Fatalf("three passes that could not remove %s's interest in acme/two logged %d WARN lines, want 1, when its removals began to fail:\n%s",
			sessionID, len(warnings), rig.harness.logs.String())
	}
	if warnings[0]["session_id"] != sessionID {
		t.Errorf("the WARN names session %v, want %s", warnings[0]["session_id"], sessionID)
	}

	pruneEdgeInterests(t.Context(), rig.deps, "test-machine")
	if lines := edgeLogLines(rig.harness.logs.String(), "INFO", removed); len(lines) != 1 || lines[0]["session_id"] != sessionID {
		t.Fatalf("a pass that removed %s's interest in acme/two logged %d removal lines, want 1 naming it:\n%s", sessionID, len(lines), rig.harness.logs.String())
	}
	if row := bucketInterestRow(t, rig.harness.client, sessionID); slices.Contains(row.Topics, two) {
		t.Fatalf("the pass that logged the removal left %s on %s's row: %v", two, sessionID, row.Topics)
	}
}

func TestAnEdgePruneCompletesReconciliationAfterItsRowAnswerIsLost(t *testing.T) {
	t.Parallel()
	const target, kept, removed = "ses_prune_unknown", "notifications.github.acme.pub.>", "notifications.github.acme.two.>"
	rig := newEdgeRigServing(t, []string{"PRIV"})
	rig.relays.clearOwned(nil)
	if rig.deps.known != nil {
		rig.deps.known.StopWatch()
	}
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	token := rig.personToken(target, "PRIV")
	requireStatus(t, rig.subscribe(t, token, target, kept, removed), http.StatusOK, "the registration before its repository leaves")
	rig.tick(t)
	rig.repositories.answer("PRIV", "acme/pub")
	rig.reader.refresh(testwait.Context(t))
	rows := &rowReads{}
	var committed, attempted atomic.Bool
	var armed atomic.Bool
	armed.Store(true)
	probe := &bucketWriteProbe{answer: func(w observedBucketWrite) error {
		if w.key == target && w.kind != "Delete" && armed.CompareAndSwap(true, false) {
			committed.Store(w.revision != 0)
			rows.arm(target, func(context.Context) { attempted.Store(true) }, nil, nil)
			return natsgo.ErrTimeout
		}
		return nil
	}}
	var base bus.KeyValue
	swapRegistryInterestHandle(t, rig.deps.registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return rows.wrap(probe.wrap(current))
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, rig.deps.registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	if !committed.Load() || !attempted.Load() {
		t.Errorf("the pruning pass committed its row %t and attempted required reconciliation %t", committed.Load(), attempted.Load())
	}
	interest, _, err := rig.deps.registry.RefreshAtLeader(testwait.Context(t), target)
	record, found, readErr := rig.deps.known.Read(testwait.Context(t), target)
	if err != nil || readErr != nil || !found || slices.Contains(interest.Topics, removed) || slices.Contains(record.Topics, removed) || !slices.Contains(record.Topics, kept) {
		t.Errorf("the completed prune left row %v and record %v, found %t, errors %v/%v", interest.Topics, record.Topics, found, err, readErr)
	}
}

// startEdgePruneOfRemoved registers target under PRIV with kept and removed, then leaves only kept's
// repository in PRIV, and swaps the interest handle so that answer replaces the answer of the first
// write of target's row that the bucket takes; rows can fail a later leader read of that row.
func startEdgePruneOfRemoved(t *testing.T, target, kept, removed string, answer func(rows *rowReads) error) *edgeRig {
	t.Helper()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	rig.relays.clearOwned(nil)
	if rig.deps.known != nil {
		rig.deps.known.StopWatch()
	}
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	requireStatus(t, rig.subscribe(t, rig.personToken(target, "PRIV"), target, kept, removed), http.StatusOK, "the registration before its repository leaves")
	rig.tick(t)
	if filter := filterOf(t, rig.relayRig, target); !filtersTopic(filter, removed) || !filtersTopic(filter, kept) {
		t.Fatalf("UNKNOWN: %s's consumer filters %v before the removal, want %s and %s", target, filter, kept, removed)
	}
	rig.repositories.answer("PRIV", "acme/pub")
	rig.reader.refresh(testwait.Context(t))
	rows := &rowReads{}
	var armed atomic.Bool
	armed.Store(true)
	probe := &bucketWriteProbe{answer: func(w observedBucketWrite) error {
		if w.key == target && w.kind != "Delete" && w.revision != 0 && armed.CompareAndSwap(true, false) {
			return answer(rows)
		}
		return nil
	}}
	var base bus.KeyValue
	swapRegistryInterestHandle(t, rig.deps.registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return rows.wrap(probe.wrap(current))
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, rig.deps.registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return rig
}

func requireEdgeRemovalRepaired(t *testing.T, rig *edgeRig, target, kept, removed string) {
	t.Helper()
	row := bucketInterestRow(t, rig.harness.client, target)
	record, found, err := rig.deps.known.Read(testwait.Context(t), target)
	if err != nil || !found || slices.Contains(row.Topics, removed) || slices.Contains(record.Topics, removed) || !slices.Contains(record.Topics, kept) {
		t.Errorf("the prune left the row %v and the record %v (found %t, %v), want %s on neither and %s kept", row.Topics, record.Topics, found, err, removed, kept)
	}
	if filter := filterOf(t, rig.relayRig, target); filtersTopic(filter, removed) || !filtersTopic(filter, kept) {
		t.Errorf("the prune left %s's consumer filtering %v, want %s gone and %s kept", target, filter, removed, kept)
	}
}

// filtersTopic says whether a consumer's filter subjects carry a subject of topic, a topic that ends
// in `>` as a repository's does.
func filtersTopic(filter []string, topic string) bool {
	return slices.ContainsFunc(filter, func(subject string) bool { return strings.HasPrefix(subject, strings.TrimSuffix(topic, ">")) })
}

// The removal's answer is lost as its budget ends, after the row took the write. The pass repairs
// the record and the consumer's filter on a budget of its own: the next pass finds the row without
// the topic, so nothing else would.
func TestAnEdgePruneRepairsTheRecordAndTheFilterAfterItsRemovalSpentItsBudget(t *testing.T) {
	t.Parallel()
	const target, kept, removed = "ses_prune_budget_spent", "notifications.github.acme.pub.>", "notifications.github.acme.two.>"
	rig := startEdgePruneOfRemoved(t, target, kept, removed, func(*rowReads) error {
		time.Sleep(listenerSendRequestBudget + 100*time.Millisecond)
		return context.DeadlineExceeded
	})
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	requireEdgeRemovalRepaired(t, rig, target, kept, removed)
}

// The removal's answer is lost, and the repair after it cannot read the row. The topic is gone from
// the row, so only the repair that the pass keeps pending brings the record in line at the next pass.
func TestAnEdgePruneRepairsAtItsNextPassWhatItsLastPassCouldNotRepair(t *testing.T) {
	t.Parallel()
	const target, kept, removed = "ses_prune_repair_pending", "notifications.github.acme.pub.>", "notifications.github.acme.two.>"
	rig := startEdgePruneOfRemoved(t, target, kept, removed, func(rows *rowReads) error {
		rows.arm(target, nil, errors.New("the leader did not answer"), nil)
		return natsgo.ErrTimeout
	})
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	if record, _, err := rig.deps.known.Read(testwait.Context(t), target); err != nil || !slices.Contains(record.Topics, removed) {
		t.Fatalf("UNKNOWN: the first pass left the record %v (%v) without %s, so it leaves no repair to the next pass", record.Topics, err, removed)
	}
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	requireEdgeRemovalRepaired(t, rig, target, kept, removed)
}

// The removal lands while this pod's copy of the session bucket holds no registration of the session,
// whose registration the bucket's leader holds. A copy's miss says nothing of the session: the pass
// writes the consumer's filter by the leader's registration, and the next pass, which finds the row
// without the topic, would not.
func TestAnEdgePruneWritesTheFilterOfASessionThatThePodsCopyMisses(t *testing.T) {
	t.Parallel()
	const target, kept, removed = "ses_prune_copy_miss", "notifications.github.acme.pub.>", "notifications.github.acme.two.>"
	var rig *edgeRig
	rig = startEdgePruneOfRemoved(t, target, kept, removed, func(*rowReads) error {
		rig.harness.sessionClock.Advance(rig.deps.sessions.TTL() + time.Second)
		return nil
	})
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	if _, err := rig.deps.sessions.Get(target); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("UNKNOWN: this pod's copy answers %s's registration (%v), so no copy's miss is under test", target, err)
	}
	if _, found, err := rig.deps.sessions.ReadEntry(testwait.Context(t), target); err != nil || !found {
		t.Fatalf("UNKNOWN: the session bucket's leader holds %s's registration %t (%v), so it is not a copy's miss", target, found, err)
	}
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	requireEdgeRemovalRepaired(t, rig, target, kept, removed)
}

// Between the removal and the pass's write of the record, another write of the record takes the
// topic out with the row, and the repository comes back to the session's projects, so the pass stores
// the topic on the row again; the record's write after that cannot read the row. The pass keeps what
// it stored again and the record it took the topic from, so the repair at the next pass gives the
// record the topic back with the point from which the session followed it, as the pass's own write
// would have.
func TestAnEdgePruneRepairGivesTheRecordBackWhatItsRemovalStoredAgain(t *testing.T) {
	t.Parallel()
	const target, kept, removed = "ses_prune_repair_restored", "notifications.github.acme.pub.>", "notifications.github.acme.two.>"
	const followedAfter = uint64(41)
	var rig *edgeRig
	rig = startEdgePruneOfRemoved(t, target, kept, removed, func(rows *rowReads) error {
		ctx := testwait.Context(t)
		if err := reconcileFollowedTopics(ctx, rig.deps, target, nil, true, nil); err != nil {
			t.Errorf("UNKNOWN: the record's write beside the removal: %v", err)
		}
		rig.repositories.answer("PRIV", "acme/pub", "acme/two")
		rig.reader.refresh(ctx)
		rows.arm(target, func(context.Context) { rows.arm(target, nil, errors.New("the leader did not answer"), nil) }, nil, nil)
		return nil
	})
	follows := func(record session.KnownSession) bool {
		return record.Expiry != nil && slices.Contains(record.Expiry.Follows, session.ExpiryFollow{Topic: removed, AfterSequence: followedAfter})
	}
	if err := rig.deps.known.UpdateExpiry(testwait.Context(t), target, func(record *session.KnownSession, _ uint64) error {
		expiry := session.KnownExpiry{StreamID: "stream-followed-after"}
		if record.Expiry != nil {
			expiry = *record.Expiry
		}
		expiry.Follows = append(slices.DeleteFunc(slices.Clone(expiry.Follows), func(follow session.ExpiryFollow) bool { return follow.Topic == removed }),
			session.ExpiryFollow{Topic: removed, AfterSequence: followedAfter})
		record.Expiry = &expiry
		return nil
	}); err != nil {
		t.Fatalf("record the point from which %s follows %s: %v", target, removed, err)
	}
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	row := bucketInterestRow(t, rig.harness.client, target)
	record, _, err := rig.deps.known.Read(testwait.Context(t), target)
	if err != nil || !slices.Contains(row.Topics, removed) || slices.Contains(record.Topics, removed) || follows(record) {
		t.Fatalf("UNKNOWN: the first pass left the row %v and the record %v with the evidence %+v (%v), want %s stored again on the row and on neither the record nor its evidence, so no kept restoration is under test",
			row.Topics, record.Topics, record.Expiry, err, removed)
	}
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	record, _, err = rig.deps.known.Read(testwait.Context(t), target)
	if err != nil || !slices.Contains(record.Topics, removed) || !slices.Contains(record.Topics, kept) || !follows(record) {
		t.Errorf("the repair left the record %v with the evidence %+v (%v), want %s and %s, and %s followed after message %d",
			record.Topics, record.Expiry, err, kept, removed, removed, followedAfter)
	}
}

func TestARelaySocketLogsARunOfAnswerUnknownNaksOnceAndItsEnd(t *testing.T) {
	t.Parallel()
	const ended = "listener: the relay socket decides its session's GitHub frames by a fresh repository answer again"
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	var refusing atomic.Bool
	reader, _, _ := refusableReader(&refusing)
	logs := &cmdtest.LockedBuffer{}
	const session = "ses_edge_socket_naks"
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.NewWithWriter("test", logs)}, session: session,
		admitted: ciphertoken.Caller{Projects: []string{"PRIV"}}, repositories: reader}
	frame := func(repository string) *natsgo.Msg {
		owner, name, _ := strings.Cut(repository, "/")
		subject := contracts.GithubRepositoryPrefix(owner, name) + ".pr"
		item := listenerTestEnvelope(subject, "socket-"+repository)
		item.Source = "github"
		item.Payload = fmt.Sprintf(`{"kind":"pr","action":"opened","repo":%q}`, repository)
		return &natsgo.Msg{Subject: "relay." + session, Reply: bus.RelayReplyPrefix + "m1.n1." + session + ".t1",
			Header: natsgo.Header{bus.RelayHeaderSubject: []string{subject}}, Data: marshalListenerEnvelope(t, item)}
	}
	naks := func() int {
		count := 0
		for _, line := range edgeLogLines(logs.String(), "INFO", "listener: the relay socket") {
			if line["answer"] == bus.RelayReplyNak {
				count++
			}
		}
		return count
	}

	for range 3 {
		socket.forward(1, frame("acme/pub"))
	}
	if got := naks(); got != 1 {
		t.Fatalf("three naks of a GitHub frame while the replica has no fresh answer logged %d lines, want 1, when the run began:\n%s", got, logs.String())
	}
	if _, err := reader.readFresh(t.Context(), []string{"PRIV"}); err != nil {
		t.Fatalf("UNKNOWN: read PRIV's answer: %v", err)
	}
	socket.forward(1, frame("acme/other"))
	lines := edgeLogLines(logs.String(), "INFO", ended)
	if len(lines) != 1 || lines[0]["session_id"] != session || lines[0]["given_back"] != float64(3) {
		t.Fatalf("a GitHub frame a fresh answer decided after three naks logged %d lines ending the run (%v), want 1 naming %s with given_back 3:\n%s",
			len(lines), lines, session, logs.String())
	}
}

func startFailedRemovalRun(t *testing.T, sessionID string) *edgeRig {
	t.Helper()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID, "notifications.github.acme.pub.>", edgeRowTwo), http.StatusOK, "the registration")
	rig.tick(t)
	rig.repositories.answer("PRIV", "acme/pub")
	rig.tick(t)
	done, cancel := context.WithCancel(t.Context())
	cancel()
	pruneEdgeInterests(done, rig.deps, "test-machine")
	if lines := edgeLogLines(rig.harness.logs.String(), "WARN", "edge listener could not remove the interests of a repository that left the session's projects"); len(lines) != 1 {
		t.Fatalf("UNKNOWN: the failed removal logged %d WARN lines, want 1:\n%s", len(lines), rig.harness.logs.String())
	}
	return rig
}

const edgeRowTwo = "notifications.github.acme.two.>"

func requireRemovalRunEnd(t *testing.T, rig *edgeRig, sessionID, why string) {
	t.Helper()
	pruneEdgeInterests(t.Context(), rig.deps, "test-machine")
	logged := rig.harness.logs.String()
	lines := edgeLogLines(logged, "INFO", "edge listener no longer removes the interests of a repository that left the session's projects")
	if len(lines) != 1 || lines[0]["session_id"] != sessionID || lines[0]["why"] != why {
		t.Fatalf("the pass after %s's run of failed removals ended logged %d end lines (%v), want 1 naming the session and why %q:\n%s", sessionID, len(lines), lines, why, logged)
	}
	if removals := edgeLogLines(logged, "INFO", "edge listener removed the interests of a repository that left the session's projects"); len(removals) != 0 {
		t.Fatalf("UNKNOWN: a removal of %s's interests succeeded, which ends the run by its own line: %v", sessionID, removals)
	}
}

const noneOutsideWhy = "no interest of the session is outside its projects' repositories now"

func TestAnEdgePruneLogsTheEndOfARunWhenTheRepositoryComesBack(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_prune_comes_back"
	rig := startFailedRemovalRun(t, sessionID)
	rig.repositories.answer("PRIV", "acme/pub", "acme/two")
	rig.reader.refresh(t.Context())
	requireRemovalRunEnd(t, rig, sessionID, noneOutsideWhy)
	if row := bucketInterestRow(t, rig.harness.client, sessionID); !slices.Contains(row.Topics, edgeRowTwo) {
		t.Fatalf("UNKNOWN: %s's row lost %s, which came back, so a removal happened: %v", sessionID, edgeRowTwo, row.Topics)
	}
}

func TestAnEdgePruneLogsTheEndOfARunTheSessionEndsByUnsubscribing(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_prune_unsubscribed"
	rig := startFailedRemovalRun(t, sessionID)
	requireStatus(t, rig.call(t, http.MethodPost, rig.personToken(sessionID, "PRIV"), "/v1/interests/unsubscribe",
		fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, sessionID, edgeRowTwo)), http.StatusOK, "the session's unsubscribe from acme/two")
	testwait.Eventually(t, "the listener's copy of the interests to lose acme/two", func() bool {
		items, err := rig.deps.registry.List()
		return err == nil && !slices.ContainsFunc(items, func(item store.Interest) bool {
			return item.SessionID == sessionID && slices.Contains(item.Topics, edgeRowTwo)
		})
	})
	if _, complete := rig.reader.standing([]string{"PRIV"}); !complete {
		t.Fatalf("UNKNOWN: PRIV's answer is not fresh, so the pass would weigh nothing")
	}
	requireRemovalRunEnd(t, rig, sessionID, noneOutsideWhy)
}

func TestAnEdgePruneLogsTheEndOfARunWhenTheSessionMovesToAnotherListener(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_prune_moved"
	rig := startFailedRemovalRun(t, sessionID)
	if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "shared-listener"}, []string{edgeRowTwo}); err != nil {
		t.Fatalf("write %s's interest row as another listener's: %v", sessionID, err)
	}
	testwait.Eventually(t, "the listener's copy of the interests to name the other listener", func() bool {
		items, err := rig.deps.registry.List()
		return err == nil && slices.ContainsFunc(items, func(item store.Interest) bool {
			return item.SessionID == sessionID && item.MachineID == "shared-listener"
		})
	})
	requireRemovalRunEnd(t, rig, sessionID, "the session's interests are another listener's")
}

func TestAnEdgePruneLogsTheEndOfARunWhenTheSessionsRecordIsGone(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_prune_gone"
	rig := startFailedRemovalRun(t, sessionID)
	interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if err := interests.Delete(sessionID); err != nil {
		t.Fatalf("delete %s's interest record: %v", sessionID, err)
	}
	testwait.Eventually(t, "the listener's copy of the interests to lose the session", func() bool {
		items, err := rig.deps.registry.List()
		return err == nil && !slices.ContainsFunc(items, func(item store.Interest) bool { return item.SessionID == sessionID })
	})
	requireRemovalRunEnd(t, rig, sessionID, "the session's interest record is gone")
}

func TestAnEdgePruneLogsARunOfFailedListsOnceAndItsEnd(t *testing.T) {
	t.Parallel()
	const failed, again = "edge listener could not list the interests a repository may have left", "edge listener lists the interests again"
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest store: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("warm the interest cache: %v", err)
	}
	clock := &listenerClock{now: time.Now()}
	replaceWatcher(t, registry, "watcher", "interest registry", unwrappedKV, kvwatch.WithNow(clock.Now))
	testwait.Eventually(t, "the interest copy's first read", func() bool { return registry.Servable() == nil })
	logs := &cmdtest.LockedBuffer{}
	deps := &listenerDeps{registry: registry, repositories: newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), []string{"PRIV"},
		newEdgeWithheldCounter(metrics.New()), logging.NewWithWriter("test", logs))}

	registry.Disconnected()
	clock.Advance(staleBound + time.Second)
	if _, err := registry.List(); err == nil {
		t.Fatalf("the interest copy lists its records %s after it stopped following its bucket, want it refused", staleBound+time.Second)
	}
	for range 3 {
		pruneEdgeInterests(t.Context(), deps, "test-machine")
	}
	if lines := edgeLogLines(logs.String(), "WARN", failed); len(lines) != 1 {
		t.Fatalf("three passes that could not list the interests logged %d WARN lines, want 1, when the passes began to fail:\n%s", len(lines), logs.String())
	}

	if err := registry.Rewatch(t.Context(), client.Conn); err != nil {
		t.Fatalf("read the interest bucket again: %v", err)
	}
	testwait.Eventually(t, "the interest copy to list again", func() bool { _, err := registry.List(); return err == nil })
	pruneEdgeInterests(t.Context(), deps, "test-machine")
	pruneEdgeInterests(t.Context(), deps, "test-machine")
	if lines := edgeLogLines(logs.String(), "INFO", again); len(lines) != 1 || lines[0]["failed_passes"] != float64(3) {
		t.Fatalf("two passes that listed the interests after three that could not logged %d lines saying they list again, want 1 with failed_passes 3:\n%s", len(lines), logs.String())
	}
}

func TestAHungRepositoryReadStillRenewsTheEdgeSession(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	rig.tick(t)
	fake := clocktest.New(time.Now().Add(time.Hour))
	rig.deps.clock = fake
	const sessionID, pub, role = "ses_edge_hung_broker", "notifications.github.acme.pub.>", "legion-priv-priv-1-tester"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, pub), http.StatusOK, "the registration following acme/pub")
	_, registered := storedEdgeSessionRecord(t, rig, sessionID)
	granted := mustGrantEpochRole(t, rig.deps.registry, sessionID, holdingProcess, role)
	var body listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(consumerRegistration(sessionID, "epoch-1", pub)), &body); err != nil {
		t.Fatal(err)
	}
	body.ClientInstanceID = holdingProcess

	useHungEdgeRepositoryRead(rig)
	request := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", token, string(mustJSON(t, body)))
	heartbeat := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.handler.ServeHTTP(heartbeat, request.WithContext(t.Context()))
	}()
	deadline := fake.Now().Add(sendRequestBudget - edgeRegistrationReserve)
	fake.AwaitArmedAt(t, "the heartbeat's repository read deadline", deadline)
	fake.Set(deadline)
	testwait.Receive(t, "the heartbeat to answer after the repository read ends", done)
	requireEdgeRefusal(t, heartbeat, http.StatusServiceUnavailable, "repositories_unknown", "the heartbeat while the broker never answers")
	if _, got := storedEdgeSessionRecord(t, rig, sessionID); got <= registered {
		t.Fatalf("the heartbeat while the broker never answers left the session entry at revision %d, the registration's %d: the entry ages out", got, registered)
	}
	if after := epochLeaderClaim(t, rig.deps.registry, role); after.Revision <= granted.Revision || after.HolderEpoch() != granted.HolderEpoch() {
		t.Errorf("the heartbeat while the broker never answers left %+v for %s, want %+v renewed at its epoch", after, role, granted)
	}
}

func TestAnEdgeRepositoryReadReservesTimeBeforeTheEarlierDeadline(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		requestEnds  time.Duration
		expectedEnds time.Duration
	}{
		{"request deadline first", sendRequestBudget - edgeRegistrationReserve, sendRequestBudget - 2*edgeRegistrationReserve},
		{"registration budget first", sendRequestBudget + edgeRegistrationReserve, sendRequestBudget - edgeRegistrationReserve},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newEdgeRig(t)
			rig.tick(t)
			start := time.Now().Add(time.Hour)
			fake := clocktest.New(start)
			rig.deps.clock = fake
			useHungEdgeRepositoryRead(rig)
			const sessionID = "ses_edge_repository_deadline"
			request := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe",
				rig.personToken(sessionID, "PRIV"), consumerRegistration(sessionID, "epoch-1", "notifications.github.acme.pub.>"))
			ctx, cancel := context.WithDeadline(t.Context(), start.Add(row.requestEnds))
			defer cancel()
			answer := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				rig.handler.ServeHTTP(answer, request.WithContext(ctx))
			}()
			deadline := start.Add(row.expectedEnds)
			fake.AwaitArmedAt(t, "the repository read deadline", deadline)
			fake.Set(deadline)
			testwait.Receive(t, "the registration to answer after the repository read ends", done)
			requireEdgeRefusal(t, answer, http.StatusServiceUnavailable, "repositories_unknown", "the registration while the broker never answers")
		})
	}
}

func useHungEdgeRepositoryRead(rig *edgeRig) {
	reader := newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), rig.projects,
		newEdgeWithheldCounter(metrics.New()), logging.New("test"))
	reader.client = &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	})}
	rig.deps.repositories = reader
}
