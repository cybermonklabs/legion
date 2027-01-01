package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	interestCopyWithheldLine = "listener withheld a frame from a session"
	interestCopyRefused      = "controller_interest_copy_refused"
	keptRoleLetterRefused    = "kept_role_dead_letter_refused"
	originSizeLetterRefused  = "origin_size_notice_refused"
	interestProject          = "ALPHA"
	interestIssueFollow      = "notifications.dispatch.issue.ALPHA.>"
	interestIssueCopy        = "notifications.dispatch.issue.ALPHA.ALPHA-1.issue.updated"
	interestControllerLane   = "notifications.legion.alpha.controller"
	interestTeam             = "notifications.team.deploys.all"
	interestMergeState       = "merge_state"
)

var (
	interestOrdinary   = listenerwire.ControllerDeliveryState{Epoch: 3}
	interestController = listenerwire.ControllerDeliveryState{Epoch: 3, Controller: true}
)

type interestAuthority struct {
	mu      sync.Mutex
	answers map[string]listenerwire.ControllerDeliveryState
	reads   map[string]int
}

func serveInterestAuthority(t *testing.T, client *bus.Client) *interestAuthority {
	t.Helper()
	authority := &interestAuthority{answers: map[string]listenerwire.ControllerDeliveryState{}, reads: map[string]int{}}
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
		state, set := authority.answers[request.SessionID]
		authority.mu.Unlock()
		if !set {
			state = interestOrdinary
		}
		value, err := json.Marshal(state)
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

func (a *interestAuthority) set(sessionID string, state listenerwire.ControllerDeliveryState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers[sessionID] = state
}

func (a *interestAuthority) requireNoRead(t *testing.T, sessionID string) {
	t.Helper()
	a.mu.Lock()
	reads := a.reads[sessionID]
	a.mu.Unlock()
	t.Logf("the relay read the controller delivery state %d times for %s", reads, sessionID)
	if reads != 0 {
		t.Errorf("the relay read the controller delivery state %d times for %s, want none: the guard reads the listener's role claim view", reads, sessionID)
	}
}

type followingSession struct {
	rig       *relayRig
	authority *interestAuthority
	id        string
	standIn   *sessionStandIn
}

func startFollowingSession(t *testing.T, gate, controller bool, follows ...string) followingSession {
	t.Helper()
	var authority *interestAuthority
	rig := newRelayRigPatient(t, func(relays *sessionRelays) {
		relays.cfg.controllerDeliveryGate = gate
		relays.nakDelay = 20 * time.Millisecond
		authority = serveInterestAuthority(t, relays.cfg.client)
	})
	_, err := rig.harness.client.JS().AddStream(&natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	})
	require.NoError(t, err)
	sessionID := "ses_interest_" + strings.ToLower(id.New())
	state := interestOrdinary
	if controller {
		state = interestController
		claimRoles(t, rig.harness.registry, sessionID, contracts.ControllerRoleToken(strings.ToLower(interestProject)))
	}
	authority.set(sessionID, state)
	for _, project := range []string{contracts.NoProject, interestProject} {
		addStreamSubject(t, rig.harness.client.JS(), noticeForm(t, project, sessionID))
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if _, feed := bus.ControllerFeedOf(frame.item); feed {
			return []string{bus.RelayReplyReceived, bus.ControllerFeedAcceptedReply, bus.RelayReplyDone}
		}
		return answerDone(frame)
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", follows...))
	return followingSession{rig: rig, authority: authority, id: sessionID, standIn: standIn}
}

func (s followingSession) store(t *testing.T, subject string, item contracts.Envelope) uint64 {
	t.Helper()
	msgID := ""
	if form, ok := contracts.PerSessionFormOf(subject); ok && form.Kind == contracts.PerSessionFormNotice {
		var err error
		msgID, err = native.NoticeKeptMessageID(id.New())
		require.NoError(t, err)
	}
	return s.storeWith(t, subject, item, msgID, "")
}

func (s followingSession) storeWith(t *testing.T, subject string, item contracts.Envelope, msgID, epoch string) uint64 {
	t.Helper()
	message := natsgo.NewMsg(subject)
	message.Data = marshalListenerEnvelope(t, item)
	if msgID != "" {
		message.Header.Set(natsgo.MsgIdHdr, msgID)
	}
	if epoch != "" {
		message.Header.Set(bus.ControllerDeliveryEpochHeader, epoch)
	}
	ack, err := s.rig.harness.client.JS().PublishMsg(message)
	require.NoError(t, err)
	return ack.Sequence
}

func (s followingSession) requireDropped(t *testing.T, subject string, seq uint64, reason string) {
	t.Helper()
	testwait.Eventually(t, "the listener's line that it withheld the copy on "+subject, func() bool {
		return len(s.rig.logLines(t, interestCopyWithheldLine, s.id)) > 0
	})
	lines := s.rig.logLines(t, interestCopyWithheldLine, s.id)
	require.Len(t, lines, 1, "the listener withheld %d frames from %s, want the one copy", len(lines), s.id)
	require.Equal(t, subject, lines[0]["subject"])
	require.Equal(t, reason, lines[0]["reason"])
	awaitAcked(t, s.rig.consumers, s.id, seq)
	s.rig.noneThroughMarker(t, s.standIn, s.id)
}

func (s followingSession) requireDelivered(t *testing.T, items []contracts.Envelope, seqs []uint64) {
	t.Helper()
	requireFrames(t, s.standIn.receive(t, len(items)), items...)
	for _, seq := range seqs {
		awaitAcked(t, s.rig.consumers, s.id, seq)
	}
	s.rig.noneThroughMarker(t, s.standIn, s.id)
	require.Empty(t, s.rig.logLines(t, interestCopyWithheldLine, s.id))
}

func followedCopy(t *testing.T, subject, source, sender string) contracts.Envelope {
	t.Helper()
	item := listenerTestEnvelope(subject, "interest-copy-"+id.New())
	if source == "dispatch" {
		item = formsEnvelope(t, dispatchFrame(t, "issue.updated on ALPHA-1, naming ALPHA-2 alone in its relationships"))
	}
	if sender != "" {
		item.SourceSession = sender
	}
	item.Source, item.Topic, item.EventID, item.DedupeKey = source, subject, "interest-"+id.New(), "interest-copy-"+id.New()
	return item
}

func daemonRoleNotice(topic, summary string) contracts.Envelope {
	item := listenerTestEnvelope(topic, "legion-daemon-"+id.New())
	item.Source, item.SourceSession, item.PayloadSummary = "agent", contracts.LegionDaemonSessionPrefix+interestProject, summary
	return item
}

func noticeForm(t *testing.T, project, sessionID string) string {
	t.Helper()
	return laneSubject(t, func() (string, error) { return native.NoticeSubject(project, sessionID) })
}

func TestAControllerIsSentNoCopyOfWhatItFollows(t *testing.T) {
	t.Parallel()
	const (
		legacyFollow = "notifications.dispatch.issue.ALPHA-1.>"
		legacy       = "notifications.dispatch.issue.ALPHA-1.issue.updated"
		githubFollow = "notifications.github.acme.widgets.>"
		github       = "notifications.github.acme.widgets.pr.7"
		slackFollow  = "notifications.slack.T1.C1.>"
		slack        = "notifications.slack.T1.C1.message"
		teammate     = "ses_a_teammate"
	)
	for _, row := range []struct {
		name, follow, subject, source, sender string
		controller, gate, delivered           bool
	}{
		{"a controller following an issue", interestIssueFollow, interestIssueCopy, "dispatch", "", true, true, false},
		{"a controller following an issue on the legacy form", legacyFollow, legacy, "dispatch", "", true, true, false},
		{"a controller following a GitHub pull request", githubFollow, github, "github", "", true, true, false},
		{"a controller following a Slack channel", slackFollow, slack, "slack", "", true, true, false},
		{"a controller sent a followed pull request's merge state on its form", "", interestMergeState, "github", "", true, true, false},
		{"a controller following a team a program posts to", interestTeam, interestTeam, "program", "", true, true, false},
		{"a controller following a team an agent posts to", interestTeam, interestTeam, "agent", teammate, true, true, false},
		{"control A: an ordinary session following an issue", interestIssueFollow, interestIssueCopy, "dispatch", "", false, true, true},
		{"control A: an ordinary session following an issue on the legacy form", legacyFollow, legacy, "dispatch", "", false, true, true},
		{"control A: an ordinary session following a GitHub pull request", githubFollow, github, "github", "", false, true, true},
		{"control A: an ordinary session sent a followed pull request's merge state on its form", "", interestMergeState, "github", "", false, true, true},
		{"control A: an ordinary session following a team an agent posts to", interestTeam, interestTeam, "agent", teammate, false, true, true},
		{"control C: a controller following an issue with the gate off", interestIssueFollow, interestIssueCopy, "dispatch", "", true, false, true},
		{"control C: a controller following a team an agent posts to with the gate off", interestTeam, interestTeam, "agent", teammate, true, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var follows []string
			if row.follow != "" {
				follows = append(follows, row.follow)
			}
			s := startFollowingSession(t, row.gate, row.controller, follows...)
			subject := row.subject
			if subject == interestMergeState {
				subject = laneSubject(t, func() (string, error) { return native.MergeStateSubject("acme", "widgets", "7", s.id) })
			}
			item := followedCopy(t, subject, row.source, row.sender)
			seq := s.store(t, subject, item)
			if row.delivered {
				s.requireDelivered(t, []contracts.Envelope{item}, []uint64{seq})
			} else {
				s.requireDropped(t, subject, seq, interestCopyRefused)
			}
			s.authority.requireNoRead(t, s.id)
		})
	}
}

type interestFrame struct {
	subject string
	item    contracts.Envelope
}

func TestAControllerGetsWhatIsSentToItAndToItsRoles(t *testing.T) {
	t.Parallel()
	role := contracts.ControllerRoleToken(strings.ToLower(interestProject))
	for _, row := range []struct {
		name, follow string
		frames       func(t *testing.T, sessionID string) []interestFrame
	}{
		{"its three controller feeds", "", func(t *testing.T, sessionID string) []interestFrame {
			agent := contracts.LegacyAgentSubject(sessionID)
			before, after := "P2", "P1"
			return []interestFrame{
				{agent, controllerFeedCopy(t, interestProject, 41, "issue.created", model.ControllerFeedChange{Kind: "created", Issue: "ALPHA-41", Title: "Issue created"})},
				{agent, controllerFeedCopy(t, interestProject, 43, "issue.closed", model.ControllerFeedChange{Kind: "closed", Issue: "ALPHA-7", Title: "Issue closed"})},
				{agent, controllerFeedCopy(t, interestProject, 45, "issue.updated", model.ControllerFeedChange{Kind: "priority", Issue: "ALPHA-8", Field: "priority", Before: &before, After: &after, Title: "Priority changed"})},
			}
		}},
		{"a message sent to it on purpose", "", func(t *testing.T, sessionID string) []interestFrame {
			agent := contracts.LegacyAgentSubject(sessionID)
			item := listenerTestEnvelope(agent, "deliberate-"+id.New())
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			return []interestFrame{{agent, item}}
		}},
		{"a message an agent sends it", "", func(t *testing.T, sessionID string) []interestFrame {
			agent := contracts.LegacyAgentSubject(sessionID)
			item := listenerTestEnvelope(agent, "agent-message-"+id.New())
			item.SourceSession = "ses_a_teammate"
			return []interestFrame{{agent, item}}
		}},
		{"a task the daemon sends it", "", func(t *testing.T, sessionID string) []interestFrame {
			agent := contracts.LegacyAgentSubject(sessionID)
			return []interestFrame{{agent, daemonRoleNotice(agent, "A task of ALPHA-8 waits for you")}}
		}},
		{"the daemon's hourly wake to the controller role it holds", "", func(t *testing.T, sessionID string) []interestFrame {
			return []interestFrame{{contracts.LegacyAgentSubject(sessionID), daemonRoleNotice(contracts.RoleTopicPrefix+role, "Hourly wake for ALPHA")}}
		}},
		{"a notice on its project's legacy controller lane", interestControllerLane, func(t *testing.T, sessionID string) []interestFrame {
			return []interestFrame{{interestControllerLane, daemonRoleNotice(interestControllerLane, "ALPHA-8 is paused")}}
		}},
		{"a secret request's wake", "", func(t *testing.T, sessionID string) []interestFrame {
			agent := contracts.LegacyAgentSubject(sessionID)
			item := listenerTestEnvelope(agent, "secret-wake-"+id.New())
			item.Source, item.Payload = "envoy", `{"type":"secret-request","request_id":"req-1","state":"approved"}`
			return []interestFrame{{agent, item}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var follows []string
			if row.follow != "" {
				follows = append(follows, row.follow)
			}
			s := startFollowingSession(t, true, true, follows...)
			var items []contracts.Envelope
			var seqs []uint64
			for _, frame := range row.frames(t, s.id) {
				items, seqs = append(items, frame.item), append(seqs, s.store(t, frame.subject, frame.item))
			}
			s.requireDelivered(t, items, seqs)
			s.authority.requireNoRead(t, s.id)
		})
	}
}

func keptRoleLetter(t *testing.T, sessionID string) (contracts.Envelope, string) {
	t.Helper()
	const role = "reviewer"
	item := listenerCopy(role, sessionID, "a message to the role")
	stored := bus.StoredMessage{Sequence: 9, Time: time.Now().Add(-2 * time.Hour), MsgID: bus.KeptMsgID(item.DedupeKey, role)}
	letter, _ := keptRoleDeadLetter(role, stored, item, time.Now(), rolenotice.Drop{Reason: rolenotice.Expired})
	letter, msgID, err := identifyNotice(letter, newNoticeIdentity())
	require.NoError(t, err)
	return letter, msgID
}

func originSizeLetter(t *testing.T, sessionID string) (contracts.Envelope, string) {
	t.Helper()
	item := listenerCopy("reviewer", sessionID, "a message too large for the bus")
	letter, _ := endedOriginCopy{path: originCopyLane, role: "reviewer", origin: item.Topic, item: item, refusal: errors.New("too large")}.deadLetter(time.Now())
	letter, msgID, err := identifyNotice(letter, newNoticeIdentity())
	require.NoError(t, err)
	return letter, msgID
}

func roleServiceLetter(t *testing.T, sessionID string) (contracts.Envelope, string) {
	t.Helper()
	item := listenerCopy("reviewer", sessionID, "a message to the role")
	msgID, err := native.NoticeRoleMessageID(id.New())
	require.NoError(t, err)
	now := time.Now()
	return rolenotice.ServiceDeadLetter(rolenotice.Notice{
		Role: "reviewer", Copy: item, Key: item.DedupeKey, KeptAt: now.Add(-72 * time.Hour), DroppedAt: now,
		Drop: rolenotice.Drop{Reason: rolenotice.Expired},
	}, id.New(), msgID), msgID
}

func TestALetterOnItsNoticeFormGetsTheVerdictItGetsOnTheAgentSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		project             string
		letter              func(t *testing.T, sessionID string) (contracts.Envelope, string)
		routine, controller bool
		refused             string
	}{
		{name: "a kept-role dead letter of no class to a controller", letter: keptRoleLetter, controller: true, refused: keptRoleLetterRefused},
		{name: "a kept-role dead letter of no class to an ordinary session", letter: keptRoleLetter},
		{name: "a routine kept-role dead letter to a controller", letter: keptRoleLetter, routine: true, controller: true, refused: keptRoleLetterRefused},
		{name: "a routine kept-role dead letter to an ordinary session", letter: keptRoleLetter, routine: true},
		{name: "an origin-size notice of no class to a controller", letter: originSizeLetter, controller: true, refused: originSizeLetterRefused},
		{name: "an origin-size notice of no class to an ordinary session", letter: originSizeLetter, refused: originSizeLetterRefused},
		{name: "a routine origin-size notice to a controller", letter: originSizeLetter, routine: true, controller: true, refused: originSizeLetterRefused},
		{name: "a routine origin-size notice to an ordinary session", letter: originSizeLetter, routine: true},
		{name: "a role service's dead letter on its project's notice form to a controller", project: interestProject, letter: roleServiceLetter, controller: true},
		{name: "a role service's dead letter on the notice form of no project to a controller", letter: roleServiceLetter, controller: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := startFollowingSession(t, true, row.controller)
			letter, msgID := row.letter(t, s.id)
			epoch := ""
			if row.routine {
				letter.ControllerDelivery, epoch = contracts.ControllerDeliveryRoutine, strconv.FormatUint(interestOrdinary.Epoch, 10)
			}
			project := row.project
			if project == "" {
				project = contracts.NoProject
			}
			form := noticeForm(t, project, s.id)
			seq := s.storeWith(t, form, letter, msgID, epoch)
			if row.refused != "" {
				s.requireDropped(t, form, seq, row.refused)
				return
			}
			s.requireDelivered(t, []contracts.Envelope{letter}, []uint64{seq})
		})
	}
}

func TestAnInterestCopyWaitsWhileTheRoleViewCannotAnswer(t *testing.T) {
	t.Parallel()
	t.Run("control B: the role claim view cannot be served", func(t *testing.T) {
		t.Parallel()
		s := startFollowingSession(t, true, false, interestIssueFollow)
		restore := refuseRoleClaimView(t, s.rig.harness.registry)
		item := followedCopy(t, interestIssueCopy, "dispatch", "")
		seq := s.store(t, interestIssueCopy, item)
		testwait.Eventually(t, "the relay giving the copy back while the role claim view cannot answer", func() bool {
			info, err := s.rig.consumers.Info(testwait.Context(t), s.id)
			return err == nil && info.NumRedelivered > 0 && info.AckFloor.Stream < seq
		})
		select {
		case frame := <-s.standIn.frames:
			t.Fatalf("the session got event %s while the role claim view could not answer", frame.item.EventID)
		default:
		}
		require.Empty(t, s.rig.logLines(t, interestCopyWithheldLine, s.id), "the copy was dropped, not given back")
		restore()
		s.requireDelivered(t, []contracts.Envelope{item}, []uint64{seq})
		s.authority.requireNoRead(t, s.id)
	})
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
