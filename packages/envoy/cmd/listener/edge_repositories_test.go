package main

// edge_repositories_test.go holds the edge listener's GitHub rows on a real bus: which
// repositories' events a session follows and receives, read from the broker's answer for its
// token's projects (edge_repositories.go), how the answer's refresh, its failure and its case
// decide that, and what a registration is told while no answer can be read. Each row runs under
// the same edge-off control as the rows of edge_mode_test.go (edgeTestProjects).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// An edge session may follow the GitHub events of each repository its project's issues
// resolve to, read fresh through the broker at the registration with the listener's own account,
// and an event of each reaches it.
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

// A GitHub interest in a repository no issue of the project resolves to, or in no single
// repository, is refused 403 repository_not_in_project, and such a repository's event never
// reaches the session.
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
	// Nothing of acme/priv follows either: an agent message stored after both is the next frame.
	rig.noneThroughMarker(t, standIn, sessionID)
}

// A repository that leaves the project's answer stops reaching the session at the first
// refresh that reads the new answer, its event acknowledged undelivered and counted, and the
// session's interest in it is gone at the refresh after. The production refresh runs every 30 s
// and an answer lives 60 s, so both happen within 60 s of the change.
func TestARepositoryThatLeavesTheProjectStopsReachingTheEdge(t *testing.T) {
	t.Parallel()
	if edgeRepositoryRefresh != 30*time.Second || edgeRepositoryAnswerLife != 60*time.Second {
		t.Fatalf("the refresh runs every %s and an answer lives %s, want 30 s and 60 s", edgeRepositoryRefresh, edgeRepositoryAnswerLife)
	}
	rig := newEdgeRig(t)
	const sessionID = "ses_edge_leaving"
	token := rig.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>", "notifications.github.acme.two.>"), http.StatusOK, "the registration")
	first := rig.storeGithubEvent(t, "acme/two", "pr.1")
	requireFrames(t, standIn.receive(t, 1), first)

	rig.tick(t) // Let the refresh loop read the full answer first, as in startFailedRemovalRun.
	rig.repositories.answer("PRIV", "acme/pub")
	rig.tick(t)
	left := rig.storeGithubEvent(t, "acme/two", "pr.2")
	stays := rig.storeGithubEvent(t, "acme/pub", "pr.3")
	// The frames go in stream order, so the event after it arriving first is the proof the one
	// before it was not relayed.
	frames := standIn.receive(t, 1)
	if frames[0].item.EventID == left.EventID {
		t.Fatalf("the acme/two event %s stored after acme/two left the answer reached the session", left.EventID)
	}
	requireFrames(t, frames, stays)
	if got := rig.withheld(t, "not_in_project"); got != 1 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason="not_in_project"} = %d, want 1: the acme/two event withheld`, got)
	}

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

// While no repository answer younger than 60 s stands, a registration naming a GitHub topic
// is 503 repositories_unknown, every GitHub frame is acknowledged undelivered with the gap mark
// on the next frame, named Envoy-Gap-Reason: repository_withheld so a client does not read it as
// the stream's retention gap, and every frame that is not GitHub's flows as before.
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

// The gap mark of a GitHub event the edge withheld while no fresh repository answer stood outlives
// the relay run that withheld it: the session registers again under a new delivery epoch before
// its next frame, which restarts its relay at the ack floor, past the withheld event, and that
// frame still carries Envoy-Gap: true with Envoy-Gap-Reason: repository_withheld. Control: with
// edge mode off nothing is withheld and no frame carries the mark.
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

	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.1")
	// One delivery after the settled agent frame rules out an ack-wait retry of the withheld event.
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

// The gap mark of a GitHub event the edge withheld while no fresh repository answer stood
// outlives a move of the session's relay to another listener: the mark is kept on the session's
// entry, a listener that took the session over drops what it noted in its own process, and the
// next listener to relay the session - here this one again, with nothing of the mark left in its
// process - sends it on the session's next frame and clears it from the entry. Control: with the
// mark kept in the relaying process alone, the frame after the move carries none.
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

	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.1")
	// The relay marks the entry before it acknowledges and counts the withheld event, so the row
	// waits for both: the move below writes the entry over the marked one, as another listener's
	// registration does.
	// One delivery after the settled agent frame rules out an ack-wait retry of the withheld event.
	testwait.Eventually(t, "the edge to withhold the acme/pub event and mark the session's entry", func() bool {
		return rig.withheld(t, "answer_unknown") >= 1 && storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap != ""
	})
	rig.requireSessionDeliveryCount(t, sessionID, 2)

	// Another listener registers the session: its entry names that listener, so this one's relay
	// stops and drops what its process noted.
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

func edgeConsumerInfo(t *testing.T, rig *edgeRig, sessionID string) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := rig.consumers.Info(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sessionID, err)
	}
	return info
}

// awaitEdgeAckOnFirstDelivery settles the only published frame before another event is stored.
func awaitEdgeAckOnFirstDelivery(t *testing.T, rig *edgeRig, sessionID string, seq uint64) {
	t.Helper()
	// A consumer delivery count of one rules out an ack-wait retry of the agent frame.
	testwait.Until(t, "the first frame to be acknowledged", func() (uint64, bool) {
		floor := edgeConsumerInfo(t, rig, sessionID).AckFloor.Stream
		return floor, floor >= seq
	})
	rig.requireSessionDeliveryCount(t, sessionID, 1)
}

// awaitConsumerSettled waits for the server to take every ack of what sessionID's consumer has
// delivered - the session's done for a frame, the relay's own for a GitHub event it withheld - and
// then for the consumer's stored state (awaitSessionConsumerStored), before a row's registration
// under a new delivery epoch restarts the relay at the ack floor. A restart that finds a delivery
// still awaiting its ack deletes the consumer and creates it again at the floor, which sends the
// withheld event once more, and a delete that soon after a delivery or an ack can meet the
// consumer's state write still under way, which fails the create.
func awaitConsumerSettled(t *testing.T, rig *edgeRig, sessionID string) {
	t.Helper()
	info, err := rig.consumers.Info(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sessionID, err)
	}
	awaitAcked(t, rig.consumers, sessionID, info.Delivered.Stream)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
}

// The gap mark a later withheld event owes outlives another relay's clear of an earlier mark:
// while the session moves, its old relay (A) noted a mark for a GitHub event it withheld while no
// repository answer stood, the new relay (B) adopted the mark the entry carries
// (owedRepositoryGap) and published a frame carrying it, and before B clears that mark A withholds
// a later event. A's mark for the later event is an id of its own (noteRepositoryGap), so B's
// clear, which removes only the mark its frame carried (session.SessionRegistry.ClearRepositoryGap),
// leaves it on the entry for the next frame to send. The relays' marks are every listener's, so
// the row passes with edge mode off by design. Control: with noteRepositoryGap writing the mark it
// noted before again, B's clear removes the later event's mark and the row fails.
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

// A relay's write of the gap mark, and its clear of one, end at their deadline
// (repositoryGapWriteTimeout) while the session bucket does not answer them, whatever the relay
// run's own context allows, so a bucket that stops answering holds the session's frames no longer
// than that: the mark's write is then the error, on which the relay gives the withheld event back
// (giveBackWithheld), and the clear's is logged. The mark and the clear each read the entry from
// the stream's leader (session.SessionRegistry.SetRepositoryGap and ClearRepositoryGap), then
// write it back. The test stalls these steps three ways:
//   - The entry's conditional write stalls (stalledSessionEntryKV), with the leader's read answering.
//   - A double stalls the leader read for this session until its context ends (stalledGapLeaderReadKV).
//   - A frozen server stalls the real leader read, with the bucket's own reads and writes answering.
//
// Both writes must arm a deadline on the relay's clock. The first two subtests advance that clock
// to end the writes. The frozen-server subtest leaves the clock alone and cancels the relay run.
// The relays' writes are every listener's, so the row passes with edge mode off by design.
// Controls: using the run context directly arms no deadline. A read that loses the write context
// stays live past the fake deadline in the double, or returns its own timeout instead of the run's
// cancellation on the frozen connection.
func TestARelaysGapMarkWritesEndWhileTheSessionBucketDoesNotAnswer(t *testing.T) {
	t.Parallel()
	// A read with no caller deadline can wait this long on its own. The relay must give
	// up sooner, even when the run it is writing for has no deadline.
	if repositoryGapWriteTimeout >= bus.RequestTimeout {
		t.Fatalf("repositoryGapWriteTimeout is %s, not under bus.RequestTimeout (%s): the relay's gap writes are bounded no tighter than a read with no deadline of its own", repositoryGapWriteTimeout, bus.RequestTimeout)
	}
	for _, stall := range []struct {
		name string
		// apply stalls the named step for sessionID and reports the leader read's context if stalled.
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
			// The clear reads the bucket only for an entry this listener's copy holds marked.
			if err := rig.deps.sessions.SetRepositoryGap(t.Context(), sessionID, "an-earlier-mark"); err != nil {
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
					// Each write makes one stalled read and returns on its error.
					readCtx = testwait.Receive(t, what+"'s leader read to start", readStarted)
				}
				select {
				case <-done:
					t.Fatalf("%s returned before its deadline", what)
				default:
				}
				fake.Set(due.Add(time.Nanosecond))
				// Set ends deadline contexts inline. The read must see the relay's deadline,
				// regardless of when the goroutine that makes it runs again.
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
		// The clear reads the bucket only for an entry this listener's copy holds marked.
		if err := rig.deps.sessions.SetRepositoryGap(t.Context(), sessionID, earlierMark); err != nil {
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

		// The fake clock's timeout context reports no deadline, so NewestFromLeader adds
		// RequestTimeout beneath it. Canceling the run still reaches GetLastMsg through both
		// contexts. A detached read instead returns its own deadline error.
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
		// The logger records the wrapped error as a string.
		loggedErr, _ := lines[0]["error"].(string)
		if !strings.HasSuffix(loggedErr, ": "+context.Canceled.Error()) {
			t.Errorf("the relay's clear logged error %q, want context.Canceled", loggedErr)
		}
	})
}

// stalledSessionEntryKV is stalledSessionGetKV whose conditional write of key does not answer
// either until released is closed, as a bucket that stopped answering the entry's reads and
// writes; every other call is the bucket's own.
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

// stalledGapLeaderReadKV reports the context of a leader read for key. The read waits for
// that context to end, without the fallback request timeout the real handle uses.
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

// A gap mark another relay of the session writes on the entry while this listener's relay run is
// live, for a GitHub event it withheld after this run started, rides the first frame this run
// sends once this listener's copy of the entry shows the mark: the run reads the mark it owes
// from that copy before each frame (owedRepositoryGap), not only when it starts, and clears the
// mark once that frame is published. Here the mark is written through this listener's own
// registry, so its copy shows it at once and the next frame carries it.
// The relays' marks are every listener's, so the row passes with edge mode off by design.
// Control: with the run reading the entry's mark only when it starts (relayNATS before this row),
// the next frame carries no gap mark and the entry keeps the mark for a later run, and the row
// fails.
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

// A relay run carries a mark once: a mark its frame carried is not taken again from this
// listener's copy of the entry while the copy trails the clear, which would send the session the
// same gap notice twice. Here another listener's relay sent the mark and cleared it on the bucket
// while this listener's copy, whose watch is stopped, still holds it, so this run's own clear finds
// nothing to clear and the copy keeps the mark. The run's first frame after the mark carries it, a
// notice the copy cannot yet tell is the other relay's, and its next frame carries none. The
// relays' marks are every listener's, so the row passes with edge mode off by design. Control:
// with the run taking any mark the copy shows before each frame (relayNATS before this row), the
// next frame carries the same mark again, and the row fails.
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
	if err := other.SetRepositoryGap(t.Context(), sessionID, mark); err != nil {
		t.Fatalf("the other listener's mark: %v", err)
	}
	testwait.Eventually(t, "this listener's copy of the entry to show the other listener's mark", func() bool {
		entry, _ := rig.deps.sessions.Lookup(sessionID)
		return entry.RepositoryGap == mark
	})
	rig.deps.sessions.StopWatch()
	if err := other.ClearRepositoryGap(t.Context(), sessionID, mark); err != nil {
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

// A registration keeps the gap mark another listener set on the session's entry after this
// listener last read it: the other listener's relay withheld a GitHub event and marked the entry
// (session.SessionRegistry.SetRepositoryGap) while this listener's copy of the session bucket
// still held the entry without the mark, and this listener's next registration of the session,
// built over that copy, leaves the mark on the stored entry for the next listener's frame to
// carry. Here this listener's copy is held behind the bucket by stopping its watch, so the
// registration is made over an entry the bucket no longer holds. The write is every listener's,
// so the row passes with edge mode off by design. Control: with the entry written
// unconditionally (session.SessionRegistry.PutWithin as it was before this row), the mark is lost
// and the row fails.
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
	if err := other.SetRepositoryGap(t.Context(), sessionID, "the-other-listeners-mark"); err != nil {
		t.Fatalf("mark %s's entry from the other listener: %v", sessionID, err)
	}
	marked, markedRevision := storedEdgeSessionRecord(t, rig, sessionID)
	if marked.RepositoryGap == "" {
		t.Fatalf("UNKNOWN: the other listener's mark of %s is not on the stored entry", sessionID)
	}
	if cached, err := rig.deps.sessions.Get(sessionID); err != nil || cached.RepositoryGap != "" {
		t.Fatalf("UNKNOWN: this listener's copy of %s's entry reads %+v (%v), not the entry without the mark, so the registration below is not made over a stale read", sessionID, cached, err)
	}
	// The registry stamps a registration on the harness's session clock at the millisecond, and
	// that clock stands still until moved: one millisecond on, the second registration is stamped
	// strictly after the first, as a heartbeat seconds later is.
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

// A GitHub event the edge withholds while no fresh repository answer stands is acknowledged only
// once the session's entry carries the gap mark it owes (session.SessionRegistry.SetRepositoryGap):
// a mark write that fails gives the event back to the server, as the takeover gives back a frame
// whose copy did not store, so a redelivery writes the mark once the entry can be written, and a
// move or a restart before the session's next frame finds it. Here the mark write fails because
// the bucket holds a value no read can decode under the session's key, behind this listener's
// copy, which still holds the session's projects (its watch is stopped), and the entry is then
// written whole again. The withheld event is counted once, when it is acknowledged. Control: with
// the event acknowledged before the mark is written (sessionRelays.edgeWithholds before this row),
// the consumer's ack floor passes the event while the entry carries no mark, and the row fails.
func TestAWithheldEventIsAcknowledgedOnlyOnceItsGapMarkIsStored(t *testing.T) {
	t.Parallel()
	requireWithheldEventGivenBackUntilMarked(t, "ses_edge_gap_durable", func(bucket natsgo.KeyValue, sessionID string) error {
		_, err := bucket.Put(sessionID, []byte(`{"machine_id":7}`))
		return err
	})
}

// A GitHub event the edge withholds while no fresh repository answer stands is given back to the
// server, as for a mark write that failed, while the bucket holds no entry of the session at all:
// a mark kept in this process alone is lost with a move, and the delete that took the entry
// records a resume floor past an acknowledged event, while the session's next entry carries no
// mark. Here the entry is deleted behind this listener's copy, which still holds the session's
// projects (its watch is stopped), and is then written whole again: the redelivery marks it, and
// only then is the event acknowledged. Control: with an entry the bucket does not hold answered
// as marked (session.SessionRegistry.SetRepositoryGap before this row), the consumer's ack floor
// passes the event while no entry carries its mark, and the row fails.
func TestAWithheldEventIsGivenBackWhileTheSessionHasNoEntry(t *testing.T) {
	t.Parallel()
	requireWithheldEventGivenBackUntilMarked(t, "ses_edge_gap_no_entry", func(bucket natsgo.KeyValue, sessionID string) error {
		return bucket.Delete(sessionID)
	})
}

// requireWithheldEventGivenBackUntilMarked is the give-back rows' body: the event withheld while
// the session's entry cannot be marked (giveBackWithheldEvent) is given back and not counted, and is
// marked, acknowledged and counted once after the entry is written whole again.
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
	// Every delivery before the final ack must have an explicit NAK, not just an ack-wait retry.
	testwait.Eventually(t, "the redelivered event to mark the entry and be acknowledged", func() bool {
		return storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap != "" && event.consumer().AckFloor.Stream >= event.seq
	})
	event.requireNakChain(event.seq, event.consumer().Delivered.Consumer-event.before-1)
	if got := rig.withheld(t, "answer_unknown"); got != 1 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason="answer_unknown"} = %d, want 1: the event is withheld once, however often it was given back`, got)
	}
}

// givenBackEvent is a withheld GitHub event the relay took while the session's entry could not be
// marked (giveBackWithheldEvent): consumer reads the session's consumer now, seq is the event's
// stream sequence, before is the consumer's delivered sequence before the event was stored, so
// each delivery of the event moves it on by one, and restore writes the session's entry whole
// again.
type givenBackEvent struct {
	consumer        func() *jetstream.ConsumerInfo
	standIn         *sessionStandIn
	seq             uint64
	before          uint64
	restore         func()
	requireNakChain func(seq, count uint64)
	requireAck      func(seq, attempt uint64)
}

// shortenEdgeNakLadder speeds up server redelivery without setting a limit on any wait.
func shortenEdgeNakLadder(relay *sessionRelays) { relay.nakDelay = 20 * time.Millisecond }

// watchEdgeNaks watches the relay's ACKs and NAKs without answering them. A marker on the relay's
// connection follows every acknowledgment the relay has already sent. When the marker reaches
// the observer, those acknowledgments are queued there, so a missing one fails without waiting
// for redelivery.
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
		if err := rig.deps.consumers.consumers.Publish(ctx, &natsgo.Msg{Subject: marker}); err != nil {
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
			ack.Reply = msg.Subject // Metadata reads the delivery's reply address.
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

// awaitEdgeGiveBack waits for the relay's own record, then checks the NAK it actually sent.
func awaitEdgeGiveBack(t *testing.T, rig *edgeRig, sessionID string, event givenBackEvent, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s's relay to record give-back %d", sessionID, count), func() (int, bool) {
		got := edgeGiveBacks(rig, sessionID)
		return got, got >= count
	})
	event.requireNakChain(event.seq, uint64(count))
}

// giveBackWithheldEvent registers sessionID at the edge to follow acme/pub. It stops the registry
// watch and uses spoil to make the stored entry one the relay cannot mark, without changing
// the listener's copy. It stores an acme/pub event while no repository answer stands.
// The helper fails if the relay acknowledges the event. It returns only after it observes
// the relay's first NAK and the server redelivers the event. The result carries the stand-in,
// the event's stream sequence, the prior delivery count, and functions to read the consumer,
// restore the entry, and check later NAKs (requireNakChain) or an ACK (requireAck).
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
	rig.deps.sessions.StopWatch()
	if err := spoil(bucket, sessionID); err != nil {
		t.Fatalf("make %s's stored entry one no mark can be written on: %v", sessionID, err)
	}

	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	before := consumer().Delivered.Consumer
	rig.storeGithubEvent(t, "acme/pub", "pr.1")
	// The relay's give-back record and its first wire NAK rule out an ack-wait retry.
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

// A withheld GitHub event the edge gives back because the session's entry cannot record its gap
// mark is logged once, when the give-backs start, however often the server delivers it again
// meanwhile (on the server's NAK ladder, relayNakDelayFor), and once more when a mark
// write of the session lands again, with the count of give-backs between. Control: with a WARN at
// each give-back and no line at the end, as before this row, the second give-back logs a second
// WARN and the row fails.
func TestAGivenBackEventIsLoggedOnceUntilItsSessionsEntryTakesAMark(t *testing.T) {
	t.Parallel()
	const gaveBack, marked = "edge listener gave a withheld GitHub event back to the server", "edge listener recorded a gap mark on the session's entry again"
	const sessionID = "ses_edge_gap_logged_once"
	rig := newEdgeRigServing(t, []string{"PRIV"}, shortenEdgeNakLadder)
	event := giveBackWithheldEvent(t, rig, sessionID, func(bucket natsgo.KeyValue, sessionID string) error {
		_, err := bucket.Put(sessionID, []byte(`{"machine_id":7}`))
		return err
	})
	// Three relay records and three wire NAKs prove the give-backs, not just ack-wait deliveries.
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
	// Every delivery before the final ack must have an explicit NAK, not just an ack-wait retry.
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

// A run of give-backs also ends when a fresh repository answer decides the session's GitHub events
// again while its entry still takes no mark: the given-back event comes back, a fresh answer that
// names its repository relays it, and that ends the run with its INFO line. A later outage in which
// the entry still takes no mark starts a new run, logged with its own WARN. Control: with the run
// ended only by a mark write that lands or the session leaving, as at 3031034d82, the count of the
// first run stands, the second run's give-back logs nothing, and the row fails.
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

	// The broker answers again, and the refresh reads a fresh answer naming acme/pub, so the
	// given-back event is relayed when it comes back, while the entry still takes no mark.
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

	// A second outage, the entry still taking no mark: its first give-back starts a new run. The
	// event is delivered again only after its give-back, which logs at once.
	rig.repositories.failWith(http.StatusServiceUnavailable)
	rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
	rig.storeGithubEvent(t, "acme/pub", "pr.2")
	// The second event's own first wire NAK precedes its redelivery; an ack-wait retry cannot supply it.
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

// A drop that no repository answer decided does not end a run of give-backs: a GitHub event whose
// payload names no repository is dropped not_in_project whatever the answer says, so it ends no run
// and logs no end line, and the given-back event's next give-back starts no new run. Control: with
// the run ended at every drop, as at e263b68294, the no-repository event writes the end line, the
// next give-back writes a second WARN, and the row fails.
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
	// The first event's first two wire NAKs account for its redeliveries, not ack wait.
	awaitEdgeGiveBack(t, rig, sessionID, event, 2)
	testwait.Eventually(t, "the server to deliver the unnamed event and the given-back event's third delivery", func() bool {
		return event.consumer().Delivered.Consumer >= event.before+4
	})
	// The relay handles the unnamed event before sending the later agent frame. Read the ACKs
	// through a wire marker now, so a missing first-delivery ACK does not wait for ack wait.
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

// nakAcker is a pulled message's answers whose NakWithDelay ends with err.
type nakAcker struct{ err error }

func (nakAcker) Ack() error                         { return nil }
func (nakAcker) InProgress() error                  { return nil }
func (a nakAcker) NakWithDelay(time.Duration) error { return a.err }

// A give-back whose nak the server does not take is logged at every give-back, the first of a run
// or not: the event then waits out the consumer's ack wait rather than the nak's delay, which is not
// the repeated "the entry takes no mark" a run logs once. The repeated mark error is still logged
// once a run. Control: with the nak's error logged only at a run's first give-back, as at
// 3031034d82, the second give-back's failed nak is logged nowhere and the row fails.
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

// Dispatch answers a repository in lower case and the intake keeps GitHub's case, so the
// edge compares owner and name ignoring case: an interest in Acme/Pub is admitted through an
// answer of acme/pub, and the event the intake publishes for Acme/Pub reaches the session.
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

// A registration the edge refuses 503 repositories_unknown is told the listener's own sentence:
// nothing of what the broker answered reaches the client, its error code and its text among it.
// It holds both for a GitHub topic the registration names and for one the session's row holds,
// which the edge reads the answer for as well.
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

// TestAnEdgeRegistrationRelaysTheBrokersRetryAfter: the broker answers the edge's read of a
// project's repositories 503 asking for a wait when it could not check the listener's own account
// token because the key set of that token's issuer could not be read. A registration refused on
// that read is answered 503 repositories_unknown asking for the same wait, so its session
// registers again no sooner than the broker asked: a wait past a minute too, which the project's
// refresh reads as a minute (TestAnEdgeRefreshWaitsOutA503sRetryAfter) but a registration is told
// whole. The stand-in replays the broker's own answer, captured from its server
// (unreadablekeysettest), asking for the row's wait.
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
			requireEdgeRefusal(t, recorder, http.StatusServiceUnavailable, edgeRepositoriesUnknown, "a registration naming acme/pub while the broker answers 503 asking "+row.retryAfter+" s")
			if got := recorder.Header().Get("Retry-After"); got != row.retryAfter {
				t.Fatalf("the registration's 503 carries Retry-After %q, want the broker's %s", got, row.retryAfter)
			}
		})
	}
}

// TestAnEdgeRefreshWaitsOutA503sRetryAfter: a project whose refresh read the broker answered 503
// asking for a wait, as it does when it could not check the listener's own account token because
// the key set of that token's issuer could not be read, is read again no sooner than the wait
// has passed: the refresh at each tick (edgeRepositoryRefresh, 30 s) skips it until then. So a
// wait of 45 s is read out at the 60 s tick, one of 5 s at the next 30 s tick, the loop's own
// step, and one of 90 s, read as 60 s, at the 60 s tick and never later. Each row ends with the
// stand-in's 200, whose answer is the project's fresh one. The stand-in replays the broker's own
// answer, captured from its server (unreadablekeysettest), asking for the row's wait.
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
			// The loop takes a tick only once its first read has ended, so every read the row
			// counts from here on is a tick's.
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

// A subject writes a dot in a repository's name as an underscore, so acme/a.b and acme/a_b
// publish on one subject (notifications.github.acme.a_b): the session follows it through an
// answer that names acme/a.b, and the event of acme/a_b on that subject is withheld
// not_in_project, while the event of acme/a.b reaches it. The relay holds each event to the
// repository its own payload names.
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
	if got := rig.withheld(t, "not_in_project"); got != 1 {
		t.Fatalf(`envoy_edge_github_withheld_total{reason="not_in_project"} = %d, want 1: the acme/a_b event withheld`, got)
	}
}

// A registration the edge refuses 503 for want of a repository answer for the GitHub topic it
// names renews none of the session's claims, and records that against each role the session
// holds, as the 503 for a stored GitHub topic does, so POST /v1/roles/set reads the claim as one
// its holder did not renew.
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

// edgeBrokerTransport answers each request the edge's repository reader sends with answer, on the
// reader's own goroutine, as the broker would over the network.
type edgeBrokerTransport func(*http.Request) (*http.Response, error)

func (f edgeBrokerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// One project whose broker read hangs holds back no other project's read: a refresh reads each
// served project on its own, so PRIV's answer is read while SLOW's read is still waiting, and
// PRIV's answer is fresh when the pass ends. Read one after the other, PRIV's would wait for
// SLOW's to time out, and with enough slow projects ahead of it would age past its life.
func TestAnEdgeRefreshReadsEachProjectOnItsOwn(t *testing.T) {
	t.Parallel()
	var slowWaiting atomic.Int32
	slowEntered := make(chan struct{})
	release := make(chan struct{})
	var readWhileSlowWaited atomic.Bool
	privRead := make(chan struct{})
	transport := edgeBrokerTransport(func(request *http.Request) (*http.Response, error) {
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
		// This read waits for SLOW's to have begun, whichever order the reads start in, and then
		// sees whether that one is still waiting. A read that ends before SLOW's begins, its
		// time spent while the refresh runs one read at a time, saw no read beside it.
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

// A run of failed reads of one project's repositories is logged once, when it starts, and once
// more when a read succeeds again, however many refreshes the broker stays away: a WARN at every
// refresh would log a line per project every 30 s for the whole outage. The WARN names when the
// project's sessions lose their GitHub events (withheld_from): the last answer still decides them
// until it is edgeRepositoryAnswerLife old, so the first failed read after a fresh answer withholds
// nothing, and with no answer standing they are withheld from the failed read on. Control: with a
// WARN at each failed read and no line at the end, as before this row, the three failed refreshes
// log three WARN lines and the row fails.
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

	// A reader whose first read fails holds no answer, so the project's GitHub events are
	// withheld from that read on.
	fresh, freshLogs, freshClock := newReader()
	refusing.Store(true)
	fresh.refresh(t.Context())
	warnings = edgeLogLines(freshLogs.String(), "WARN", failed)
	if len(warnings) != 1 {
		t.Fatalf("a failed first read of PRIV logged %d WARN lines, want 1:\n%s", len(warnings), freshLogs.String())
	}
	requireLoggedTime(t, warnings[0], "withheld_from", freshClock.Now())
}

// refusableReader is the edge's repository reader of PRIV on a clock of its own, logging to logs,
// whose broker answers 503 while refusing holds and PRIV's answer of acme/pub otherwise.
func refusableReader(refusing *atomic.Bool) (reader *edgeRepositories, logs *cmdtest.LockedBuffer, clock *listenerClock) {
	logs = &cmdtest.LockedBuffer{}
	clock = &listenerClock{now: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)}
	reader = newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), []string{"PRIV"},
		newEdgeWithheldCounter(metrics.New()), logging.NewWithWriter("test", logs))
	reader.client = &http.Client{Transport: edgeBrokerTransport(func(request *http.Request) (*http.Response, error) {
		if refusing.Load() {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader(`{"error":"unavailable"}`)), Request: request}, nil
		}
		body := fmt.Sprintf(`{"project":%q,"repositories":["acme/pub"]}`, request.URL.Query().Get("project"))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})}
	reader.now = clock.Now
	return reader, logs, clock
}

// A good read of a project ends its run of failed refresh reads whoever makes it: a registration's
// read (readFresh) keeps an answer as a refresh's does, so it writes the run's end line, and when
// that answer ages out while the refreshes still fail, the next failed refresh starts a new run
// whose WARN names that answer's age-out as withheld_from. Control: with the run ended only by a
// refresh's good read, as at e263b68294, the registration's good read logs nothing, the next failed
// refresh logs no WARN, and the row fails.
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

// A session whose interest in a repository that left its projects cannot be removed is logged
// once, when its removals start failing, however many refresh passes they fail at, and the
// removal that then succeeds is logged as every removal is. Here a removal fails because its pass
// runs on a context that has ended, which the removal's bus calls read at once. Control: with a
// WARN at each failed removal, as before this row, three failed passes log three WARN lines and
// the row fails.
func TestAnEdgePruneLogsARunOfFailedRemovalsOnce(t *testing.T) {
	t.Parallel()
	const failed, removed = "edge listener could not remove the interests of a repository that left the session's projects", "edge listener removed the interests of a repository that left the session's projects"
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const sessionID, two = "ses_edge_prune_failing", "notifications.github.acme.two.>"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.github.acme.pub.>", two), http.StatusOK, "the registration")
	// Let the loop read the full answer before giving it one that could make its prune succeed.
	rig.tick(t)
	// The pass the tick runs reads the answer that no longer names acme/two, after its own prune.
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

// A relay socket logs a run of GitHub frames it answers nak for want of a fresh repository answer
// once, when the run starts, however often the relay delivers them again (1 s, 2 s ... 30 s
// apart), and once more when a fresh answer decides a GitHub frame of its session again, here by
// withholding one whose repository the answer does not name. Control: with a line at each nak, as at
// e263b68294, three naks log three lines and the row fails.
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
			if line["answer"] == relayReplyNak {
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

// startFailedRemovalRun registers sessionID at an edge rig following acme/pub and acme/two.
// The first tick waits for the loop's initial refresh to read the full answer, so the next
// tick reads the reduced answer only after its prune. The prune with an ended context then
// fails to remove acme/two and logs the first WARN of the session's run of failed removals.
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

// edgeRowTwo is the topic of acme/two the removal-run rows follow, the repository that leaves.
const edgeRowTwo = "notifications.github.acme.two.>"

// requireRemovalRunEnd fails the test unless the next prune of rig logs exactly one end of
// sessionID's run of failed removals, with why, and no removal.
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

// noneOutsideWhy is the why of a run of failed removals ended because no interest of the session
// is outside its projects' repositories any more, whichever of the session and the answer changed.
const noneOutsideWhy = "no interest of the session is outside its projects' repositories now"

// A run of failed removals that ends with no removal is logged too: here the repository comes back
// to the session's projects while its removals fail, so the next pass finds nothing leaving and
// writes the run's end line, naming why it ended. The new answer is read by a refresh with no prune
// before it, so no removal succeeds between. Control: with a run ended silently when nothing is left
// to remove, as at e263b68294, the pass logs no end line and the row fails.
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

// A run of failed removals that the session ends itself, by unsubscribing from the topic that left,
// is logged with a why that says what the pass found, nothing outside the answer any more, and not
// that the repository came back: acme/two is still outside PRIV's answer. Control: with the why
// "the repository is the session's again", as at 845bd3766e, the row fails on the why.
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

// A run of failed removals ends, logged, when the session's interest record becomes another
// listener's, as when the session registers again through it. Control: with that end's line removed
// (the ended call for another listener's record), the pass logs no end line and the row fails.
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

// A run of failed removals ends, logged, when the session's interest record is gone, as after its
// deregistration. Control: with that end's line removed (the ended call for a session the list no
// longer names), the pass logs no end line and the row fails.
func TestAnEdgePruneLogsTheEndOfARunWhenTheSessionsRecordIsGone(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_prune_gone"
	rig := startFailedRemovalRun(t, sessionID)
	if _, err := rig.deps.registry.Remove(t.Context(), sessionID, nil, store.RoleReleaseAuthority{Force: true}); err != nil {
		t.Fatalf("deregister %s: %v", sessionID, err)
	}
	testwait.Eventually(t, "the listener's copy of the interests to lose the session", func() bool {
		items, err := rig.deps.registry.List()
		return err == nil && !slices.ContainsFunc(items, func(item store.Interest) bool { return item.SessionID == sessionID })
	})
	requireRemovalRunEnd(t, rig, sessionID, "the session's interest record is gone")
}

// A refresh pass that cannot list the interest records, because the listener's copy of the
// interest bucket has not followed the bucket for longer than its stale bound, logs that once,
// when its passes start failing to list, and once more when a list succeeds again, however many
// passes fail between. Control: with a WARN at each failed list and no line at the end, as before
// this row, three failed passes log three WARN lines and the row fails.
func TestAnEdgePruneLogsARunOfFailedListsOnceAndItsEnd(t *testing.T) {
	t.Parallel()
	const failed, again = "edge listener could not list the interests a repository may have left", "edge listener lists the interests again"
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest store: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatalf("warm the interest cache: %v", err)
	}
	clock := &listenerClock{now: time.Now()}
	replaceWatcher(t, registry, "watcher", "interest registry", unwrappedKV, kvwatch.WithNow(clock.Now))
	t.Cleanup(registry.StopWatch)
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

// A broker whose repository read never answers costs the session no more than one that answers
// 503 at once: the heartbeat of a session following a GitHub topic is refused 503
// repositories_unknown, and its session entry is still renewed, since the read ends
// edgeRegistrationReserve before the registration's budget does. The broker stand-in waits for
// the read's context to end. The test advances the listener's clock only after it has the read's
// deadline. A read on the wall clock or one given the whole budget arms no deadline at that moment.
func TestAHungRepositoryReadStillRenewsTheEdgeSession(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	// Let the initial repository refresh finish before replacing the route's reader. The rig
	// does not refresh again unless the test sends another tick.
	rig.tick(t)
	// Keep the setup registration's deadline in the future even in the wall-clock control.
	fake := clocktest.New(time.Now().Add(time.Hour))
	rig.deps.clock = fake
	const sessionID, pub = "ses_edge_hung_broker", "notifications.github.acme.pub.>"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID, pub), http.StatusOK, "the registration following acme/pub")
	_, registered := storedEdgeSessionRecord(t, rig, sessionID)

	useHungEdgeRepositoryRead(rig)
	request := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", token, consumerRegistration(sessionID, "epoch-1", pub))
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
}

// A repository read leaves the same reserve when the caller's deadline is sooner than the
// listener's budget. A later caller deadline does not extend the budget.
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
			// The request uses a real context deadline on the fake clock's timeline. Seed the
			// fake an hour ahead so that deadline cannot expire on the wall clock during the test.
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

// useHungEdgeRepositoryRead replaces only the registration route's reader, after the initial
// refresh has finished. The broker stand-in returns only when the read's context ends.
func useHungEdgeRepositoryRead(rig *edgeRig) {
	reader := newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), rig.projects,
		newEdgeWithheldCounter(metrics.New()), logging.New("test"))
	reader.client = &http.Client{Transport: edgeBrokerTransport(func(request *http.Request) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	})}
	rig.deps.repositories = reader
}

// The notice of a GitHub event the relay could not publish whole names the event's repository
// where it fits (relayTooLargePayload.Repo), and the edge's rule judges that notice's own bytes by
// that repository as it judges the event's (edgeFrameVerdict, relayVerdict): it passes the notice
// of an event of a repository the fresh answer of the session's projects names, withholds the
// notice of another project's repository, and withholds a notice whose repository was cut as one
// that names none - a cut repository is no repository of anyone's, and is never taken for one the
// session may read, here though the answer names the repository the cut came from. An edge
// socket decides a notice by the message the stream holds (relaySocket.noticeVerdict), which
// TestATooLargeNoticePreservesOriginalProjectIsolation drives through the relay and the socket.
func TestAnEdgeSessionGetsTheTooLargeNoticeOfAGitHubEventOnlyForItsProjectsRepository(t *testing.T) {
	t.Parallel()
	const session = "ses_v"
	longOwner := strings.Repeat("o", githubOwnerRunes+1)
	at := time.Now()
	repositories := &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{
		"PRIV":  {repositories: []string{"acme/pub", longOwner + "/pub"}, readAt: at},
		"OTHER": {repositories: []string{"acme/priv"}, readAt: at},
	}}
	for _, row := range []struct {
		name, owner, repo string
		// carried is the repo the notice carries.
		carried string
		want    frameVerdict
	}{
		{"the notice of an event of the session's project's repository passes", "acme", "pub", "acme/pub", frameVerdict{action: framePass, answered: true}},
		{"the notice of an event of another project's repository is withheld", "acme", "priv", "acme/priv", frameVerdict{action: frameDrop, reason: withheldNotInProject, answered: true}},
		{"the notice whose repository was cut is withheld as one that names none", longOwner, "pub", "", frameDrops(withheldNotInProject)},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject := contracts.GithubRepositoryPrefix(row.owner, row.repo) + ".pull_request.opened"
			item := listenerTestEnvelope(subject, "notice-of-"+id.New())
			item.Source = "github"
			item.Payload = fmt.Sprintf(`{"kind":"pr","action":"opened","repo":%q}`, row.owner+"/"+row.repo)
			notice, payload, err := relayTooLargeNotice(bus.SessionMessage{StreamSeq: 3, Subject: subject, Data: marshalListenerEnvelope(t, item)},
				"stream", 1<<20+1, 1<<20, 1<<20, relayNoticeTestIssuedAt)
			if err != nil {
				t.Fatalf("build the notice: %v", err)
			}
			if payload.Repo != row.carried {
				t.Fatalf("UNKNOWN: the notice carries repo %q, want %q", payload.Repo, row.carried)
			}
			if verdict := edgeFrameVerdict(repositories, session, []string{"PRIV"}, subject, notice); verdict != row.want {
				t.Fatalf("edgeFrameVerdict of the notice = {action %d, reason %q, answered %t}, want {action %d, reason %q, answered %t}",
					verdict.action, verdict.reason, verdict.answered, row.want.action, row.want.reason, row.want.answered)
			}
		})
	}
}

// A relay socket judges a frame that claims to be a too-large notice by the message the stream
// holds, bound by the frame's own headers (relaySocket.noticeVerdict), on a real in-process bus
// whose connection is held to a max payload of 4 KiB (bus.WithMaxPayloadCap), past which the
// message's frame is too large to relay. The notice the relay sends of the message at those headers
// passes. A frame whose headers do not bind one message is held, answered nak and counted nowhere:
// a header missing, named twice or in another case beside its own, sequence 0, a subject the stream
// holds nothing on at that sequence or a wildcard matching the message's, another stream's
// identity, and a sequence the stream holds nothing at. So is a notice of that message whose bytes
// are not the relay's; the relay's notice with its dedupe key spelt twice, or beside a spelling of
// it in another case, which some reader may still read as a notice's; and the relay's notice of a
// message whose frame the max payload takes, which the relay relays as itself and never replaces. A
// message stored to look like a notice and relayed as itself, byte for byte what the stream holds,
// is judged as every frame is and passes on the session's own subject, never held for good; and a
// frame whose source readers disagree on claims no notice and is withheld as every such frame is.
// The holds a socket answers are logged once for the run, which a verified notice ends with a line
// of its own.
func TestARelaySocketJudgesAClaimedNoticeByTheMessageTheStreamHolds(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	if held := client.PayloadLimit(); held != limit {
		t.Fatalf("UNKNOWN: the socket's connection holds sends to %d bytes, want the cap's %d", held, limit)
	}
	const session = "ses_socket_claimed_notice"
	agent := contracts.LegacyAgentSubject(session)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	store := func(item contracts.Envelope) (uint64, []byte) {
		t.Helper()
		data := marshalListenerEnvelope(t, item)
		ack, err := client.JS().Publish(agent, data)
		if err != nil {
			t.Fatalf("store a message on %s: %v", agent, err)
		}
		return ack.Sequence, data
	}
	headerOf := func(seq uint64) natsgo.Header {
		return bus.RelayFrameHeader(agent, seq, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	}
	// noticeOf is the notice the relay sends of the message of data stored at seq, framed under
	// header, on a connection held to limit (relayTooLargeNotice), whether or not its frame is past
	// limit.
	noticeOf := func(seq uint64, data []byte, header natsgo.Header) []byte {
		t.Helper()
		headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
		notice, _, err := relayTooLargeNotice(bus.SessionMessage{StreamSeq: seq, Subject: agent, Data: data}, streamID,
			int64(len(data))+headerBytes, limit, limit-headerBytes, relayNoticeTestIssuedAt)
		if err != nil {
			t.Fatalf("build the notice of sequence %d: %v", seq, err)
		}
		return notice
	}
	original := listenerTestEnvelope(agent, "socket-claimed-"+id.New())
	original.PayloadSummary = strings.Repeat("s", limit)
	seq, data := store(original)
	header := func(change func(natsgo.Header)) natsgo.Header {
		header := headerOf(seq)
		if change != nil {
			change(header)
		}
		return header
	}
	honest := header(nil)
	if frame := len(data) + bus.MessageBytes(&natsgo.Msg{Header: honest}); frame <= limit {
		t.Fatalf("UNKNOWN: the message reaches the session in a frame of %d bytes, which the max payload of %d takes: it is no message too large to relay", frame, limit)
	}
	notice := func(header natsgo.Header) []byte {
		t.Helper()
		return noticeOf(seq, data, header)
	}
	altered := notice(honest)
	altered = []byte(strings.Replace(string(altered), "a message too large to deliver:", "a message too large to deliver;", 1))
	// respelt is the relay's notice of the message with spelling, a dedupe key of an ordinary
	// message, written before its own dedupe key: a key readers disagree on.
	respelt := func(spelling string) []byte {
		t.Helper()
		own := string(notice(honest))
		respelt := strings.Replace(own, `"dedupe_key":"`, spelling+`"dedupe_key":"`, 1)
		if respelt == own {
			t.Fatalf("UNKNOWN: the notice %.300s names no dedupe key", own)
		}
		return []byte(respelt)
	}
	fitting := listenerTestEnvelope(agent, "socket-fitting-"+id.New())
	fittingSeq, fittingData := store(fitting)
	if frame := len(fittingData) + bus.MessageBytes(&natsgo.Msg{Header: headerOf(fittingSeq)}); frame > limit {
		t.Fatalf("UNKNOWN: the fitting message reaches the session in a frame of %d bytes, past the max payload of %d", frame, limit)
	}
	resembling := listenerTestEnvelope(agent, relayNoticeDedupePrefix+"stored-to-look-like-one")
	resembling.Source = "envoy"
	resemblingSeq, resemblingData := store(resembling)
	doubled := []byte(`{"source":"envoy","source":"agent","dedupe_key":"` + relayNoticeDedupePrefix + `x","topic":"` + agent + `"}`)
	logs := &cmdtest.LockedBuffer{}
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.NewWithWriter("test", logs)}, session: session,
		admitted: ciphertoken.Caller{Projects: []string{"PRIV"}}}
	unread, uncanonical := noticeHold(withheldNoticeUnread), noticeHold(withheldNoticeNotCanonical)
	for _, row := range []struct {
		name   string
		header natsgo.Header
		data   []byte
		want   frameVerdict
	}{
		{"the relay's notice of the message at the frame's headers", honest, notice(honest), framePasses()},
		{"a frame naming no stream identity", header(func(h natsgo.Header) { h.Del(bus.RelayHeaderStreamID) }), notice(honest), unread},
		{"a frame naming its stream sequence twice", header(func(h natsgo.Header) { h.Add(bus.RelayHeaderStreamSeq, strconv.FormatUint(seq, 10)) }), notice(honest), unread},
		{"a frame naming its subject in another case beside its own", header(func(h natsgo.Header) { h["envoy-subject"] = []string{agent} }), notice(honest), unread},
		{"a frame naming stream sequence 0", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamSeq, "0") }), notice(honest), unread},
		{"a frame naming another session's subject", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderSubject, contracts.LegacyAgentSubject("ses_socket_other")) }), notice(honest), unread},
		{"a frame naming a wildcard over the message's subject", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderSubject, contracts.AgentTopicPrefix+"*") }), notice(honest), unread},
		{"a frame naming another stream", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamID, strings.Repeat("f", bus.StreamIDBytes)) }), notice(honest), unread},
		{"a frame naming a sequence the stream holds nothing at", header(func(h natsgo.Header) { h.Set(bus.RelayHeaderStreamSeq, strconv.FormatUint(resemblingSeq+100, 10)) }), notice(honest), unread},
		{"a notice of the message whose bytes are not the relay's", honest, altered, uncanonical},
		{"the relay's notice with its dedupe key spelt twice", honest, respelt(`"dedupe_key":"agent.ordinary-copy",`), uncanonical},
		{"the relay's notice with its dedupe key beside a spelling of it in another case", honest, respelt(`"Dedupe_Key":"agent.ordinary-copy",`), uncanonical},
		{"the relay's notice of a message whose frame the max payload takes", headerOf(fittingSeq), noticeOf(fittingSeq, fittingData, headerOf(fittingSeq)), uncanonical},
		{"a message stored to look like a notice, relayed as itself", headerOf(resemblingSeq), resemblingData, framePasses()},
		{"a frame whose source readers disagree on", honest, doubled, frameDrops(withheldAmbiguousKey)},
	} {
		t.Run(row.name, func(t *testing.T) {
			msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: row.header, Data: row.data}
			if verdict, cause := socket.frameVerdict(row.header.Get(bus.RelayHeaderSubject), msg); verdict != row.want {
				t.Fatalf("the socket's verdict = {action %d, reason %q} (%v), want {action %d, reason %q}", verdict.action, verdict.reason, cause, row.want.action, row.want.reason)
			}
		})
	}

	t.Run("a run of holds is logged once and ended by a verified notice", func(t *testing.T) {
		// A socket that passed the altered notice fails here, not in enqueue, which panics on a socket with no caller.
		msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered}
		if verdict, cause := socket.frameVerdict(agent, msg); verdict != uncanonical {
			t.Fatalf("the socket's verdict on the altered notice = {action %d, reason %q} (%v), want {action %d, reason %q}", verdict.action, verdict.reason, cause, uncanonical.action, uncanonical.reason)
		}
		answers, err := client.Conn.SubscribeSync(bus.RelayReplyPrefix + ">")
		if err != nil {
			t.Fatalf("watch the receipts: %v", err)
		}
		t.Cleanup(func() { _ = answers.Unsubscribe() })
		if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the watch: %v", err)
		}
		for range 2 {
			socket.forward(1, &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: altered})
			answer, err := answers.NextMsgWithContext(testwait.Context(t))
			if err != nil || string(answer.Data) != relayReplyNak {
				t.Fatalf("the socket answered a held notice %v (%v), want nak", answer, err)
			}
		}
		const held, verified = "listener: the relay socket held a notice", "listener: the relay socket verifies its session's notices"
		if lines := edgeSessionLogLines(logs.String(), "WARN", held, session); len(lines) != 1 || lines[0]["reason"] != withheldNoticeNotCanonical {
			t.Fatalf("two held notices logged %v, want one WARN naming %s:\n%s", lines, withheldNoticeNotCanonical, logs.String())
		}
		if verdict, cause := socket.frameVerdict(agent, &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: honest, Data: notice(honest)}); verdict != framePasses() {
			t.Fatalf("the relay's own notice after the holds: {action %d, reason %q} (%v), want it passed", verdict.action, verdict.reason, cause)
		}
		if lines := edgeSessionLogLines(logs.String(), "INFO", verified, session); len(lines) != 1 || lines[0]["held"] != float64(2) {
			t.Fatalf("the verified notice logged %v, want one line naming the 2 notices held:\n%s", lines, logs.String())
		}
	})
}

// noticeIsolationRig is an edge deployment of two replicas for the notice rows: the owner, whose
// relay relays each session under its edge grant's receipt family (newEdgeRigOn over
// relayRigOver) on a connection to NATS held to limit, and the socket replica
// (newRelaySocketReplica) on a connection of its own held to the same limit, which judges what it
// forwards by a repository reader of its own, counted in met. bare is whether limit leaves a
// session's frame room for the bare notice alone.
type noticeIsolationRig struct {
	owner  *edgeRig
	socket *relaySocketRig
	met    *metrics.Registry
	limit  int64
	bare   bool
}

func newNoticeIsolationRig(t *testing.T, limit int64, bare bool) *noticeIsolationRig {
	t.Helper()
	url := testnats.URL(t)
	grant, err := newEdgeGrant("test-machine", []string{"PRIV"}, metrics.New())
	if err != nil {
		t.Fatalf("the owner's edge grant: %v", err)
	}
	held := []bus.ConnectOption{bus.WithMaxPayloadCap(limit)}
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, held), url, relayPauseFirst, relayPauseMax, grant)
	fake := clocktest.New(time.Unix(0, 0))
	owner := newEdgeRigOn(t, relay, []string{"PRIV"}, shortenEdgeNakLadder, func(relays *sessionRelays) { relays.clock = fake })
	owner.tick(t)
	socket := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, connectOptions: held})
	met := metrics.New()
	at := time.Now()
	socket.sockets.repositories = &edgeRepositories{now: func() time.Time { return at }, withheld: newEdgeWithheldCounter(met), answers: map[string]repositoryAnswer{
		"PRIV":  {repositories: []string{"acme/pub", "acme/two"}, readAt: at},
		"OTHER": {repositories: []string{"acme/priv"}, readAt: at},
	}}
	return &noticeIsolationRig{owner: owner, socket: socket, met: met, limit: limit, bare: bare}
}

// open opens session's relay socket on the socket replica with a token listing projects,
// subscribes its relay subject, and returns the socket's client.
func (rig *noticeIsolationRig) open(t *testing.T, session string, projects ...string) *relaySocketClient {
	t.Helper()
	token := "socket-token-of-" + session
	rig.socket.broker.Says(token, relaySocketAnswer(session, rig.socket.caller.JKT(), time.Hour, projects...))
	client := rig.socket.openWith(t, session, token)
	client.subscribeOwn(session)
	return client
}

// register registers session at the owner under a token listing PRIV, following topics.
func (rig *noticeIsolationRig) register(t *testing.T, session string, topics ...string) {
	t.Helper()
	requireStatus(t, rig.owner.subscribe(t, rig.owner.personToken(session, "PRIV"), session, topics...), http.StatusOK, "the registration of "+session)
}

// store stores item on subject as a message in the band of the rig's limit - its event id 160
// runes of '<', which a full notice carries escaped and a bare one leaves out, and its summary past
// the limit - and returns the message, its bytes and its stream sequence. It fails the test unless
// the message's frame is past the limit and the relay's notice of it takes the rig's form: the full
// notice within the room the frame leaves, or, on a bare rig, the bare notice alone.
func (rig *noticeIsolationRig) store(t *testing.T, subject string, item contracts.Envelope) (contracts.Envelope, []byte, uint64) {
	t.Helper()
	item.EventID = strings.Repeat("<", relayNoticeFieldRunes)
	item.PayloadSummary = strings.Repeat("s", int(rig.limit)+1024)
	data := marshalListenerEnvelope(t, item)
	client := rig.owner.harness.client
	ack, err := client.JS().Publish(subject, data)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	stored, err := client.JS().GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the message at stream sequence %d: %v", ack.Sequence, err)
	}
	streamID := rig.owner.streamID(t)
	header := int64(bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, ack.Sequence, streamID, 1, stored.Time, false, bus.RelayGapRetention)}))
	message := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: subject, Data: data}, streamID, int64(len(data))+header, rig.limit, relayNoticeTestIssuedAt)
	full, err := message.fullNotice()
	bare, bareErr := message.bareNotice()
	err = errors.Join(err, bareErr)
	room := rig.limit - header
	if err != nil || int64(len(data))+header <= rig.limit || (int64(len(full.data)) <= room) == rig.bare || int64(len(bare.data)) > room {
		t.Fatalf("UNKNOWN: a message of %d bytes under %d header bytes, against %d, has a full notice of %d bytes and a bare one of %d (%v): the rig's form (bare %t) is not the one the relay builds",
			len(data), header, rig.limit, len(full.data), len(bare.data), err, rig.bare)
	}
	return item, data, ack.Sequence
}

// requireNotice fails the test unless frame, a msg frame the socket's client received, is the
// relay's notice of item, the message of data stored on subject at seq, in the rig's form, with repo
// the repository a full notice carries. Each field is read from the frame itself and held to the
// message, not to the builder: the frame's headers name the message, the notice is envoy's naming
// its sequence and size against the rig's limit, a full one carries the message's topic, event
// id, repository and role mark, and a bare one carries none of them and names the stored subject.
func (rig *noticeIsolationRig) requireNotice(t *testing.T, frame relayFrameRead, subject string, item contracts.Envelope, data []byte, seq uint64, repo string) {
	t.Helper()
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want the notice's msg frame", frame.raw)
	}
	if subjects, seqs := frame.Headers[bus.RelayHeaderSubject], frame.Headers[bus.RelayHeaderStreamSeq]; len(subjects) != 1 || subjects[0] != subject || len(seqs) != 1 || seqs[0] != strconv.FormatUint(seq, 10) {
		t.Errorf("the notice's frame names %s %v and %s %v, want %s and %d once each", bus.RelayHeaderSubject, subjects, bus.RelayHeaderStreamSeq, seqs, subject, seq)
	}
	notice, payload := decodeNotice(t, frame.data(t))
	if notice.Source != "envoy" || payload.Reason != "too_large" || payload.StreamSeq != seq || payload.Size != len(data) || payload.MaxPayload != rig.limit {
		t.Errorf("the notice is %s's saying %+v, want envoy's saying too_large of the %d bytes at sequence %d against %d", notice.Source, payload, len(data), seq, rig.limit)
	}
	if rig.bare {
		if notice.Topic != subject || payload.OriginalTopic != subject || payload.EventID != "" || payload.Repo != "" || notice.Role != "" {
			t.Errorf("the bare notice is on %s naming %q, event %q, repo %q and role %q, want the stored subject %s and none of the message's texts",
				notice.Topic, payload.OriginalTopic, payload.EventID, payload.Repo, notice.Role, subject)
		}
	} else if notice.Topic != item.Topic || payload.OriginalTopic != item.Topic || payload.EventID != item.EventID || payload.Repo != repo || notice.Role != item.Role {
		t.Errorf("the full notice is on %s naming %q, an event id of %d bytes, repo %q and role %q, want the message's topic %s, its event id, repo %q and role %q",
			notice.Topic, payload.OriginalTopic, len(payload.EventID), payload.Repo, notice.Role, item.Topic, repo, item.Role)
	}
}

// requireMarkerNext stores a marker on session's own agent subject and fails the test unless it is
// the next frame the socket's client receives: nothing of an earlier message reached it. The client
// answers the marker done, and requireMarkerNext returns the marker's stream sequence.
func (rig *noticeIsolationRig) requireMarkerNext(t *testing.T, client *relaySocketClient, session string) uint64 {
	t.Helper()
	marker, seq := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(listenerWaitBound(t))
	var item contracts.Envelope
	if frame.Op != "msg" || json.Unmarshal(frame.data(t), &item) != nil || item.EventID != marker.EventID {
		t.Fatalf("the socket sent %.300s before the marker %s, want nothing before it", frame.raw, marker.EventID)
	}
	client.pub(frame.Reply, relayReplyDone)
	return seq
}

// nextRelayed is the next message the relay published on a relay subject sub watches, passing over
// the connection probe, which is no frame.
func nextRelayed(t *testing.T, sub *natsgo.Subscription) *natsgo.Msg {
	t.Helper()
	for {
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the relay subject: %v", err)
		}
		if _, probe := msg.Header[bus.ConnectionProbeHeader]; !probe {
			return msg
		}
	}
}

// A message too large to relay keeps the isolation of its own project across the notice that
// replaces it: both of the edge's judgments still decide it, through the relay and through the
// real WebSocket of a socket replica, in each of the notice's forms (full, under a limit that
// leaves a frame room for it, and bare, under one that leaves room for the bare notice alone, on
// the owner's and the socket's connections alike, bus.WithMaxPayloadCap).
//
//   - The relay withholds a message of a project its admission does not list - a GitHub event
//     naming another project's repository, another project's Dispatch event, a forward on another
//     project's role lane and a send under another project's role mark - before any notice: the
//     relay subject carries nothing before a later marker, the socket's client sees nothing before
//     it, and the owner counts each.
//   - The socket withholds a message its own token's project does not hold though the relay passed
//     it: the session registers at the owner for PRIV and opens its socket for OTHER, the relay
//     sends the notice of a PRIV message, and the socket judges the message the stream holds, not
//     the notice, answers it done and counts it, and its client sees nothing before the marker.
//   - Under PRIV at both, the notices of PRIV's repository's event, its Dispatch event, its role
//     lane's forward, its role mark's send and a person's direct message on the session's own
//     subject each reach the client, in the rig's form, and the client's done settles the message.
//   - A replacement altered alone - the relay's honest notice of an authorized message, published
//     again under its own headers and receipt with another project's repository and topic, or with
//     its dedupe key spelt twice or beside a spelling of it in another case, so a reader may take
//     it for an ordinary message - is held by the socket, answered nak and counted nowhere: the
//     message stays unacknowledged, the server delivers it again (shortenEdgeNakLadder), and the
//     client's first frame is the relay's honest notice of its second delivery, whose done settles
//     it.
//
// A row that requires a message settled reads it behind a fence: a later marker, which the client
// answers done through the same socket after the message's frame was answered (requireMarkerNext),
// so requireSettledBefore reads the consumer once that done is processed and an answer that settled
// nothing fails at once.
func TestATooLargeNoticePreservesOriginalProjectIsolation(t *testing.T) {
	t.Parallel()
	const privRole, otherRole = "legion-priv-priv-1-tester", "legion-other-other-1-tester"
	github := contracts.GithubRepositoryPrefix("acme", "pub") + ".pull_request.opened"
	githubTopics := []string{contracts.GithubRepositoryPrefix("acme", "pub") + ".>"}
	githubEvent := func(repo string) func(*testing.T, string) contracts.Envelope {
		return func(t *testing.T, _ string) contracts.Envelope {
			item := listenerTestEnvelope(github, "notice-isolation-"+id.New())
			item.Source = "github"
			item.Payload = fmt.Sprintf(`{"kind":"pr","action":"opened","repo":%q}`, repo)
			return item
		}
	}
	decoded := func(t *testing.T, data []byte) contracts.Envelope {
		t.Helper()
		var item contracts.Envelope
		if err := json.Unmarshal(data, &item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	dispatchEvent := func(project string) func(*testing.T, string) contracts.Envelope {
		return func(t *testing.T, session string) contracts.Envelope {
			return decoded(t, routed(t, issueEvent(project, "comment.created", comment(project+"-1", "a comment")), contracts.LegacyAgentSubject(session), ""))
		}
	}
	roleLane := func(role string) func(*testing.T, string) contracts.Envelope {
		return func(*testing.T, string) contracts.Envelope {
			return listenerTestEnvelope(contracts.RoleTopicPrefix+role, "notice-isolation-"+id.New())
		}
	}
	roleMark := func(role string) func(*testing.T, string) contracts.Envelope {
		return func(_ *testing.T, session string) contracts.Envelope {
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(session), "notice-isolation-"+id.New())
			item.Role = role
			return item
		}
	}
	directMessage := func(t *testing.T, session string) contracts.Envelope {
		return decoded(t, sentTo(t, session, apiEvent("", "message.created", message("", "Look at the build.", "session:"+session)),
			map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", ""))
	}
	type original struct {
		name   string
		github bool
		item   func(*testing.T, string) contracts.Envelope
		repo   string
		reason string
	}
	authorized := []original{
		{"a GitHub event of PRIV's repository", true, githubEvent("acme/pub"), "acme/pub", withheldNotInProject},
		{"a Dispatch event of PRIV", false, dispatchEvent("PRIV"), "", withheldProjectNotHeld},
		{"a forward on PRIV's role lane", false, roleLane(privRole), "", withheldProjectNotHeld},
		{"a send under PRIV's role mark", false, roleMark(privRole), "", withheldProjectNotHeld},
	}
	unauthorized := []original{
		{"a GitHub event naming OTHER's repository", true, githubEvent("acme/priv"), "", withheldNotInProject},
		{"a Dispatch event of OTHER", false, dispatchEvent("OTHER"), "", withheldProjectNotHeld},
		{"a forward on OTHER's role lane", false, roleLane(otherRole), "", withheldProjectNotHeld},
		{"a send under OTHER's role mark", false, roleMark(otherRole), "", withheldProjectNotHeld},
	}
	counted := func(read func() int64) int64 { return max(read(), 0) }
	// watchRelay subscribes session's relay subject straight, as a session holding a NATS
	// connection of its own reads it, so a row sees what the relay published apart from what the
	// socket, which judges each frame again, forwards.
	watchRelay := func(t *testing.T, rig *noticeIsolationRig, session string) (*natsgo.Conn, *natsgo.Subscription) {
		t.Helper()
		watch := testnats.Connect(t, rig.owner.url)
		t.Cleanup(watch.Close)
		relayed, err := watch.SubscribeSync(bus.DeliverSubject(session))
		if err != nil {
			t.Fatalf("watch the relay subject of %s: %v", session, err)
		}
		if err := watch.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the watch of %s: %v", session, err)
		}
		return watch, relayed
	}
	for _, form := range []struct {
		name  string
		limit int64
		bare  bool
	}{
		{"full", 16 << 10, false},
		{"bare", 2 << 10, true},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeIsolationRig(t, form.limit, form.bare)
			// begin opens session's socket under a token of project and registers the session at
			// the owner, following the repository's topics for a GitHub row, after a pass of the
			// owner's repository refresh, so its relay judges the event by an answer no older than
			// the row; and answers the socket's client, row's message for session and the subject
			// it is stored on.
			begin := func(t *testing.T, session, project string, row original) (*relaySocketClient, contracts.Envelope, string) {
				t.Helper()
				client := rig.open(t, session, project)
				item, subject := row.item(t, session), contracts.LegacyAgentSubject(session)
				var topics []string
				if row.github {
					rig.owner.tick(t)
					topics, subject = githubTopics, item.Topic
				}
				rig.register(t, session, topics...)
				return client, item, subject
			}
			for i, row := range unauthorized {
				t.Run("the relay withholds "+row.name, func(t *testing.T) {
					session := fmt.Sprintf("ses_notice_relay_withholds_%s_%d", form.name, i)
					_, relayed := watchRelay(t, rig, session)
					client, item, subject := begin(t, session, "PRIV", row)
					before := counted(func() int64 { return rig.owner.withheld(t, row.reason) })
					rig.store(t, subject, item)
					rig.requireMarkerNext(t, client, session)
					var marker contracts.Envelope
					if err := json.Unmarshal(nextRelayed(t, relayed).Data, &marker); err != nil || !strings.HasPrefix(marker.DedupeKey, "relay-test-") {
						t.Errorf("the relay published %+v first (%v), want the marker: it published something of the message it withholds", marker, err)
					}
					if after := counted(func() int64 { return rig.owner.withheld(t, row.reason) }); after != before+1 {
						t.Errorf("the owner counted %d frames withheld under %s, want %d", after, row.reason, before+1)
					}
				})
			}
			for i, row := range authorized {
				t.Run("the socket withholds "+row.name+" from a token of OTHER", func(t *testing.T) {
					session := fmt.Sprintf("ses_notice_socket_withholds_%s_%d", form.name, i)
					client, item, subject := begin(t, session, "OTHER", row)
					before := counted(func() int64 { return withheldOn(t, rig.met, row.reason) })
					_, _, seq := rig.store(t, subject, item)
					markerSeq := rig.requireMarkerNext(t, client, session)
					requireSettledBefore(t, rig.owner.consumers, session, seq, markerSeq)
					if after := counted(func() int64 { return withheldOn(t, rig.met, row.reason) }); after != before+1 {
						t.Errorf("the socket counted %d frames withheld under %s, want %d", after, row.reason, before+1)
					}
				})
			}
			delivered := append(slices.Clone(authorized), original{"a person's direct message", false, directMessage, "", ""})
			for i, row := range delivered {
				t.Run("the socket delivers the notice of "+row.name, func(t *testing.T) {
					session := fmt.Sprintf("ses_notice_delivers_%s_%d", form.name, i)
					client, item, subject := begin(t, session, "PRIV", row)
					item, data, seq := rig.store(t, subject, item)
					frame := client.next(listenerWaitBound(t))
					rig.requireNotice(t, frame, subject, item, data, seq, row.repo)
					if floor := ackFloorOf(t, rig.owner.consumers, session); floor >= seq {
						t.Errorf("before the client answered the notice the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, seq)
					}
					client.pub(frame.Reply, relayReplyReceived)
					client.pub(frame.Reply, relayReplyDone)
					markerSeq := rig.requireMarkerNext(t, client, session)
					requireSettledBefore(t, rig.owner.consumers, session, seq, markerSeq)
				})
			}
			// respelt writes spelling, an ordinary message's dedupe key, before the notice's own
			// dedupe key, so the replacement names a key readers disagree on.
			respelt := func(spelling string) func(*testing.T, []byte) []byte {
				return func(t *testing.T, honest []byte) []byte {
					t.Helper()
					altered := strings.Replace(string(honest), `"dedupe_key":"`, spelling+`"dedupe_key":"`, 1)
					if altered == string(honest) {
						t.Fatalf("UNKNOWN: the relay's notice %.300s names no dedupe key", honest)
					}
					return []byte(altered)
				}
			}
			for i, alteration := range []struct {
				name  string
				alter func(t *testing.T, honest []byte) []byte
			}{
				{"a replacement altered alone", func(t *testing.T, honest []byte) []byte {
					t.Helper()
					notice, payload := decodeNotice(t, honest)
					payload.Repo, payload.OriginalTopic = "acme/priv", contracts.GithubRepositoryPrefix("acme", "priv")+".pull_request.opened"
					encoded, err := json.Marshal(payload)
					if err != nil {
						t.Fatal(err)
					}
					notice.Payload, notice.Topic = string(encoded), payload.OriginalTopic
					return marshalListenerEnvelope(t, notice)
				}},
				{"a replacement whose dedupe key is spelt twice", respelt(`"dedupe_key":"github.ordinary-copy",`)},
				{"a replacement whose dedupe key is spelt beside its own in another case", respelt(`"Dedupe_Key":"github.ordinary-copy",`)},
			} {
				t.Run("the socket holds "+alteration.name, func(t *testing.T) {
					session := fmt.Sprintf("ses_notice_altered_%s_%d", form.name, i)
					watch, relayed := watchRelay(t, rig, session)
					rig.owner.tick(t)
					rig.register(t, session, githubTopics...)
					item, data, seq := rig.store(t, github, githubEvent("acme/pub")(t, session))
					honest := nextRelayed(t, relayed)
					if !relayNoticeClaimed(honest.Data) {
						t.Fatalf("UNKNOWN: the relay published %.300s, want its notice of the message", honest.Data)
					}
					client := rig.open(t, session, "PRIV")
					altered := alteration.alter(t, honest.Data)
					withheld := func() int64 {
						return counted(func() int64 { return withheldOn(t, rig.met, withheldNotInProject) }) +
							counted(func() int64 { return withheldOn(t, rig.met, withheldAmbiguousKey) })
					}
					before := withheld()
					if err := watch.PublishMsg(&natsgo.Msg{Subject: honest.Subject, Reply: honest.Reply, Header: honest.Header, Data: altered}); err != nil {
						t.Fatalf("publish the altered replacement: %v", err)
					}
					if err := watch.FlushWithContext(testwait.Context(t)); err != nil {
						t.Fatalf("flush the altered replacement: %v", err)
					}
					frame := client.next(listenerWaitBound(t))
					rig.requireNotice(t, frame, github, item, data, seq, "acme/pub")
					if delivered := frame.Headers[bus.RelayHeaderDelivered]; len(delivered) != 1 || delivered[0] != "2" {
						t.Errorf("the client's first frame carries %s %v, want the relay's notice of the message's second delivery, after the socket's nak of the altered one", bus.RelayHeaderDelivered, delivered)
					}
					if floor := ackFloorOf(t, rig.owner.consumers, session); floor >= seq {
						t.Errorf("after the socket held the altered replacement the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, seq)
					}
					if lines := edgeSessionLogLines(rig.socket.logs.String(), "WARN", "listener: the relay socket held a notice", session); len(lines) != 1 || lines[0]["reason"] != withheldNoticeNotCanonical {
						t.Errorf("the socket logged %v for the altered replacement, want one WARN naming %s", lines, withheldNoticeNotCanonical)
					}
					if after := withheld(); after != before {
						t.Errorf("the socket counted the held replacement withheld (%d to %d): a hold is answered nak and counted nowhere", before, after)
					}
					client.pub(frame.Reply, relayReplyReceived)
					client.pub(frame.Reply, relayReplyDone)
					markerSeq := rig.requireMarkerNext(t, client, session)
					requireSettledBefore(t, rig.owner.consumers, session, seq, markerSeq)
				})
			}
		})
	}
}
