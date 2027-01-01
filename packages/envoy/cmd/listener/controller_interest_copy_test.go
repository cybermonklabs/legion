package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

const (
	automaticCopyWithheldLine = "listener withheld a frame from a session"
	automaticCopyRefused      = "controller_automatic_copy_refused"
)

type interestAnswer struct {
	state listenerwire.ControllerDeliveryState
	err   string
}

var (
	interestOrdinary   = interestAnswer{state: listenerwire.ControllerDeliveryState{Epoch: 3}}
	interestController = interestAnswer{state: listenerwire.ControllerDeliveryState{Epoch: 3, Controller: true}}
	interestPending    = interestAnswer{state: listenerwire.ControllerDeliveryState{Epoch: 3, Pending: true}}
	interestUnreadable = interestAnswer{err: "the controller delivery state cannot be read"}
)

type interestAuthority struct {
	mu      sync.Mutex
	answers map[string]interestAnswer
	reads   map[string]int
}

func serveInterestAuthority(t *testing.T, client *bus.Client) *interestAuthority {
	t.Helper()
	authority := &interestAuthority{answers: map[string]interestAnswer{}, reads: map[string]int{}}
	sub, err := client.ServeControllerDelivery(testwait.Context(t), func(_ context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		if operation != bus.ControllerDeliveryStateOperation {
			return bus.ControllerDeliveryAnswer{Error: "unexpected test operation " + operation}
		}
		var request bus.ControllerDeliveryStateRequest
		if err := json.Unmarshal(data, &request); err != nil {
			return bus.ControllerDeliveryAnswer{Error: err.Error()}
		}
		authority.mu.Lock()
		authority.reads[request.SessionID]++
		answer, set := authority.answers[request.SessionID]
		authority.mu.Unlock()
		if !set {
			answer = interestOrdinary
		}
		if answer.err != "" {
			return bus.ControllerDeliveryAnswer{Error: answer.err}
		}
		value, err := json.Marshal(answer.state)
		if err != nil {
			return bus.ControllerDeliveryAnswer{Error: err.Error()}
		}
		return bus.ControllerDeliveryAnswer{Value: value}
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, client.Conn.FlushWithContext(testwait.Context(t)))
	return authority
}

func (a *interestAuthority) set(sessionID string, answer interestAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers[sessionID] = answer
}

func (a *interestAuthority) readsOf(sessionID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads[sessionID]
}

func newAutomaticCopyRig(t *testing.T, gate bool) (*relayRig, *interestAuthority) {
	t.Helper()
	var authority *interestAuthority
	rig := newRelayRigPatient(t, func(relays *sessionRelays) {
		relays.cfg.controllerDeliveryGate = gate
		relays.nakDelay = 20 * time.Millisecond
		authority = serveInterestAuthority(t, relays.cfg.client)
	})
	return rig, authority
}

func storeInterestCopy(t *testing.T, rig *relayRig, subject, source string) (contracts.Envelope, uint64) {
	t.Helper()
	item := formsEnvelope(t, dispatchFrame(t, "issue.updated on ALPHA-1, naming ALPHA-2 alone in its relationships"))
	if source != "dispatch" {
		item = listenerTestEnvelope(subject, "interest-copy-"+id.New())
	}
	item.Source, item.Topic, item.EventID, item.DedupeKey = source, subject, "interest-"+id.New(), "interest-copy-"+id.New()
	return item, storeCopy(t, rig, subject, item)
}

func storeCopy(t *testing.T, rig *relayRig, subject string, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	require.NoError(t, err)
	return ack.Sequence
}

func daemonCopy(sessionID, topic string) contracts.Envelope {
	item := listenerTestEnvelope(topic, "legion-daemon-"+id.New())
	item.Source, item.SourceSession = "agent", contracts.LegionDaemonSessionPrefix+"ALPHA"
	if topic == "" {
		item.Topic = contracts.LegacyAgentSubject(sessionID)
	}
	return item
}

func requireWithheldOnce(t *testing.T, rig *relayRig, sessionID, subject, reason string) {
	t.Helper()
	testwait.Eventually(t, "the listener's line that it withheld the copy on "+subject, func() bool {
		return len(rig.logLines(t, automaticCopyWithheldLine, sessionID)) > 0
	})
	lines := rig.logLines(t, automaticCopyWithheldLine, sessionID)
	require.Len(t, lines, 1, "the listener withheld %d frames from %s, want the one copy", len(lines), sessionID)
	require.Equal(t, subject, lines[0]["subject"])
	require.Equal(t, reason, lines[0]["reason"])
}

func TestAControllerIsSentNoAutomaticCopyOfWhatItFollows(t *testing.T) {
	t.Parallel()
	const (
		canonicalFollow = "notifications.dispatch.issue.ALPHA.>"
		canonical       = "notifications.dispatch.issue.ALPHA.ALPHA-1.issue.updated"
		legacyFollow    = "notifications.dispatch.issue.ALPHA-1.>"
		legacy          = "notifications.dispatch.issue.ALPHA-1.issue.updated"
		githubFollow    = "notifications.github.acme.widgets.>"
		github          = "notifications.github.acme.widgets.pr.7"
		slackFollow     = "notifications.slack.T1.C1.>"
		slack           = "notifications.slack.T1.C1.message"
		daemonNotice    = "daemon"
	)
	for _, row := range []struct {
		name, follow, subject, source string
		answer                        interestAnswer
		gate, delivered               bool
	}{
		{"a controller following an issue", canonicalFollow, canonical, "dispatch", interestController, true, false},
		{"a controller following an issue on the legacy form", legacyFollow, legacy, "dispatch", interestController, true, false},
		{"a controller following a GitHub pull request", githubFollow, github, "github", interestController, true, false},
		{"a controller following a Slack channel", slackFollow, slack, "slack", interestController, true, false},
		{"a controller sent the daemon's notice to its role", "", "", daemonNotice, interestController, true, false},
		{"control A: an ordinary session following an issue", canonicalFollow, canonical, "dispatch", interestOrdinary, true, true},
		{"control A: an ordinary session following an issue on the legacy form", legacyFollow, legacy, "dispatch", interestOrdinary, true, true},
		{"control A: an ordinary session following a GitHub pull request", githubFollow, github, "github", interestOrdinary, true, true},
		{"control A: an ordinary session sent the daemon's notice to its role", "", "", daemonNotice, interestOrdinary, true, true},
		{"control C: a controller following an issue with the gate off", canonicalFollow, canonical, "dispatch", interestController, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, authority := newAutomaticCopyRig(t, row.gate)
			sessionID := "ses_interest_" + strings.ToLower(id.New())
			authority.set(sessionID, row.answer)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			var topics []string
			if row.follow != "" {
				topics = append(topics, row.follow)
			}
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topics...))
			subject := row.subject
			var item contracts.Envelope
			var seq uint64
			if row.source == daemonNotice {
				role := "reviewer"
				if row.answer.state.Controller {
					role = contracts.ControllerRoleToken("alpha")
				}
				claimRoles(t, rig.harness.registry, sessionID, role)
				subject = contracts.LegacyAgentSubject(sessionID)
				item = daemonCopy(sessionID, contracts.RoleTopicPrefix+role)
				seq = storeCopy(t, rig, subject, item)
			} else {
				item, seq = storeInterestCopy(t, rig, subject, row.source)
			}
			if row.delivered {
				requireFrames(t, standIn.receive(t, 1), item)
				rig.noneThroughMarker(t, standIn, sessionID)
			} else {
				requireWithheldOnce(t, rig, sessionID, subject, automaticCopyRefused)
				awaitAcked(t, rig.consumers, sessionID, seq)
				rig.noneThroughMarker(t, standIn, sessionID)
			}
			reads := authority.readsOf(sessionID)
			t.Logf("the relay read the controller delivery state %d times for the one copy and the marker", reads)
			if !row.gate && reads != 0 || reads > 1 {
				t.Errorf("the relay read the controller delivery state %d times with the gate on %t, want none with the gate off and at most once for the one copy", reads, row.gate)
			}
		})
	}
}

func TestAnAutomaticCopyWaitsWhileTheControllerStateIsUnsettled(t *testing.T) {
	t.Parallel()
	const follow, subject = "notifications.dispatch.issue.ALPHA.>", "notifications.dispatch.issue.ALPHA.ALPHA-1.issue.updated"
	for _, row := range []struct {
		name   string
		answer interestAnswer
	}{
		{"control B: a pending claim change", interestPending},
		{"control B: an unreadable state", interestUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, authority := newAutomaticCopyRig(t, true)
			sessionID := "ses_interest_unsettled_" + strings.ToLower(id.New())
			authority.set(sessionID, row.answer)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", follow))
			item, _ := storeInterestCopy(t, rig, subject, "dispatch")
			testwait.Eventually(t, "the relay giving the copy back twice", func() bool { return authority.readsOf(sessionID) >= 2 })
			select {
			case frame := <-standIn.frames:
				t.Fatalf("the session got event %s while its controller delivery state was unsettled", frame.item.EventID)
			default:
			}
			require.Empty(t, rig.logLines(t, automaticCopyWithheldLine, sessionID), "the copy was dropped, not given back")
			authority.set(sessionID, interestOrdinary)
			requireFrames(t, standIn.receive(t, 1), item)
			rig.noneThroughMarker(t, standIn, sessionID)
		})
	}
}

func controllerFeedCopy(t *testing.T, project string, event int64, write string, change model.ControllerFeedChange) contracts.Envelope {
	t.Helper()
	role := contracts.ControllerRoleToken(strings.ToLower(project))
	source := strconv.FormatInt(event, 10)
	feed := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "controller-feed-"+source)
	feed.EventID, feed.SourceEventID, feed.Source, feed.SourceSession = "dispatch-"+source, source, "dispatch", ""
	body, err := json.Marshal(model.Event{
		ID: event, Project: project, Seq: 1, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Notify: true, CreatedAt: time.UnixMilli(feed.IssuedAt).UTC(),
		Payload: model.ControllerFeedEventPayload{
			Project: project,
			Write:   model.ControllerFeedWrite{EventType: write, EventID: event - 1, Actor: model.Actor{Kind: "user", ID: "alice"}},
			Changes: []model.ControllerFeedChange{change},
			Text:    change.Title,
		},
	})
	require.NoError(t, err)
	feed.Payload = string(body)
	_, ok := bus.ControllerFeedOf(feed)
	require.True(t, ok, "the fixture envelope is not a controller feed: %+v", feed)
	return feed
}

func TestAControllerStillGetsItsFeedsAndWhatIsSentToIt(t *testing.T) {
	t.Parallel()
	const project = "ALPHA"
	rig, authority := newAutomaticCopyRig(t, true)
	client := rig.harness.client
	_, err := client.JS().AddStream(&natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	})
	require.NoError(t, err)
	sessionID := "ses_interest_controller_" + strings.ToLower(id.New())
	authority.set(sessionID, interestController)
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if _, feed := bus.ControllerFeedOf(frame.item); feed {
			return []string{bus.RelayReplyReceived, bus.ControllerFeedAcceptedReply, bus.RelayReplyDone}
		}
		return answerDone(frame)
	})
	const team = "notifications.team.deploys.all"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.ALPHA.>", team))
	claimRoles(t, rig.harness.registry, sessionID, contracts.ControllerRoleToken(strings.ToLower(project)))
	before, after := "P2", "P1"
	feeds := []contracts.Envelope{
		controllerFeedCopy(t, project, 41, "issue.created", model.ControllerFeedChange{Kind: "created", Issue: "ALPHA-41", Title: "Issue created"}),
		controllerFeedCopy(t, project, 43, "issue.closed", model.ControllerFeedChange{Kind: "closed", Issue: "ALPHA-7", Title: "Issue closed"}),
		controllerFeedCopy(t, project, 45, "issue.updated", model.ControllerFeedChange{Kind: "priority", Issue: "ALPHA-8", Field: "priority", Before: &before, After: &after, Title: "Priority changed"}),
	}
	agent := contracts.LegacyAgentSubject(sessionID)
	deliberate := listenerTestEnvelope(agent, "deliberate-"+id.New())
	deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	task := daemonCopy(sessionID, "")
	task.PayloadSummary = "A task of ALPHA-8 waits for you"
	wake := listenerTestEnvelope(agent, "secret-wake-"+id.New())
	wake.Source, wake.Payload = "envoy", `{"type":"secret-request","request_id":"req-1","state":"approved"}`
	broadcast := listenerTestEnvelope(team, "team-"+id.New())
	broadcast.SourceSession = "ses_a_teammate"
	var want []contracts.Envelope
	var seqs []uint64
	for _, feed := range feeds {
		want, seqs = append(want, feed), append(seqs, storeCopy(t, rig, agent, feed))
	}
	for _, item := range []contracts.Envelope{deliberate, task, wake} {
		want, seqs = append(want, item), append(seqs, storeCopy(t, rig, agent, item))
	}
	want, seqs = append(want, broadcast), append(seqs, storeCopy(t, rig, team, broadcast))
	sent, sentSeq := rig.storeEvent(t, agent)
	want, seqs = append(want, sent), append(seqs, sentSeq)
	requireFrames(t, standIn.receive(t, len(want)), want...)
	for _, seq := range seqs {
		awaitAcked(t, rig.consumers, sessionID, seq)
	}
	rig.noneThroughMarker(t, standIn, sessionID)
	require.Empty(t, rig.logLines(t, automaticCopyWithheldLine, sessionID))
	require.Zero(t, authority.readsOf(sessionID), "the relay read the controller delivery state for a feed or a message sent to the controller")
}
