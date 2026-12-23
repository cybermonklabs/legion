package main

// edge_notice_isolation_test.go holds the edge rows of a message too large to relay: the edge's
// frame rule on a notice's own bytes, and the project isolation a notice keeps through the owner's
// relay and a socket replica's real WebSocket (noticeIsolationRig).

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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

// noticeIsolationRig is an edge deployment of two replicas for the notice rows: the owner, whose
// relay relays each session under its edge grant's receipt family (newEdgeRigServingOn over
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
	window noticeAckWindow
}

// newNoticeIsolationRig is the rig on the server at url: the test's shared one (testnats.URL), or
// one the test started itself, whose admin URL it hands over.
func newNoticeIsolationRig(t *testing.T, url string, limit int64, bare bool) *noticeIsolationRig {
	t.Helper()
	grant, err := newEdgeGrant("test-machine", []string{"PRIV"}, metrics.New())
	if err != nil {
		t.Fatalf("the owner's edge grant: %v", err)
	}
	held := []bus.ConnectOption{bus.WithMaxPayloadCap(limit)}
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, held), url, relayPauseFirst, relayPauseMax, grant)
	addStreamSubject(t, relay.harness.client.JS(), native.BrokerWakePrefix+">")
	addStreamSubject(t, relay.harness.client.JS(), native.NoticePrefix+">")
	window := newNoticeAckWindow(t)
	fake := clocktest.New(time.Unix(0, 0))
	owner := newEdgeRigServingOn(t, []string{"PRIV"}, relay, window.configure, shortenEdgeNakLadder, func(relays *sessionRelays) { relays.clock = fake })
	owner.tick(t)
	socket := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, connectOptions: held})
	met := metrics.New()
	at := time.Now()
	socket.sockets.repositories = &edgeRepositories{now: func() time.Time { return at }, withheld: newEdgeWithheldCounter(met), answers: map[string]repositoryAnswer{
		"PRIV":  {repositories: []string{"acme/pub", "acme/two"}, readAt: at},
		"OTHER": {repositories: []string{"acme/priv"}, readAt: at},
	}}
	return &noticeIsolationRig{owner: owner, socket: socket, met: met, limit: limit, bare: bare, window: window}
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
	rig.window.require(t, rig.owner.consumers, session)
}

// store stores item on subject, under the message id lane builds of a fresh nonce where lane is
// set, as a message in the band of the rig's limit - its event id 160 runes of '<', which a full
// notice carries escaped and a bare one leaves out, and its summary past the limit - and returns
// the message, its bytes and its stream sequence. It fails the test unless the message's frame,
// whose Envoy-Subject names shown, is past the limit and the relay's notice of it takes the rig's
// form: the full notice within the room the frame leaves, or, on a bare rig, the bare notice alone.
func (rig *noticeIsolationRig) store(t *testing.T, subject, shown string, item contracts.Envelope, lane func(nonce string) (string, error)) (contracts.Envelope, []byte, uint64) {
	t.Helper()
	item.EventID = strings.Repeat("<", relayNoticeFieldRunes)
	item.PayloadSummary = strings.Repeat("s", int(rig.limit)+1024)
	data := marshalListenerEnvelope(t, item)
	msg := &natsgo.Msg{Subject: subject, Header: natsgo.Header{}, Data: data}
	if lane != nil {
		msgID, err := lane(id.New())
		if err != nil {
			t.Fatalf("build the lane's message id: %v", err)
		}
		msg.Header.Set(natsgo.MsgIdHdr, msgID)
	}
	client := rig.owner.harness.client
	ack, err := client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	stored, err := client.JS().GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the message at stream sequence %d: %v", ack.Sequence, err)
	}
	streamID := rig.owner.streamID(t)
	header := int64(bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(shown, ack.Sequence, streamID, 1, stored.Time, false, bus.RelayGapRetention)}))
	message := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: shown, Data: data}, streamID, int64(len(data))+header, rig.limit, relayNoticeTestIssuedAt)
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
// relay's notice of item, the message of data stored at seq that its frame shows under subject, in
// the rig's form, with repo the repository a full notice carries. Each field is read from the frame
// itself and held to the message, not to the builder: the frame's headers name the message, the
// notice is envoy's naming its sequence and size against the rig's limit, a full one carries the
// message's topic, event id, repository and role mark, and a bare one carries none of them and
// names the subject its frame shows.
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
			t.Errorf("the bare notice is on %s naming %q, event %q, repo %q and role %q, want the subject its frame shows, %s, and none of the message's texts",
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
//     it, and the owner counts each. So it withholds a copy on another session's Dispatch form of
//     PRIV, which the session follows by name, under another_session_form.
//   - The socket withholds a message its own token's project does not hold though the relay passed
//     it: the session registers at the owner for PRIV and opens its socket for OTHER, the relay
//     sends the notice of a PRIV message, and the socket judges the message the stream holds, not
//     the notice, answers it done and counts it, and its client sees nothing before the marker.
//   - Under PRIV at both, the notices of PRIV's repository's event, its Dispatch event, its role
//     lane's forward, its role mark's send and a person's direct message on the session's own
//     subject each reach the client, in the rig's form, and the client's done settles the message.
//     So do the notices of the session's own per-session form copies - Dispatch's copy of PRIV's
//     event, a person's direct message on its Dispatch form of no project, a merge-state copy of
//     PRIV's repository, the broker's wake and the notice of PRIV, each lane copy under its writer's
//     message id - each frame and notice under the session's agent subject, never the form's.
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
	github := contracts.GithubRepositoryPrefix("acme", "pub") + ".pr.1"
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
		return decoded(t, edgeDispatchPayloadTo(t, session, apiEvent("", "message.created", message("", "Look at the build.", "session:"+session)),
			map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", ""))
	}
	// dispatchForm is Dispatch's copy of project's event on session's Dispatch form, its topic the
	// session's agent subject in that project's form.
	dispatchForm := func(project string) func(*testing.T, string) contracts.Envelope {
		return func(t *testing.T, session string) contracts.Envelope {
			return decoded(t, routed(t, issueEvent(project, "comment.created", comment(project+"-1", "a comment")), contracts.AgentSubject(project, session), ""))
		}
	}
	formDirectMessage := func(t *testing.T, session string) contracts.Envelope {
		item := directMessage(t, session)
		item.Topic = contracts.AgentSubject(contracts.NoProject, session)
		return item
	}
	mergeStateCopy := func(_ *testing.T, session string) contracts.Envelope {
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(session), "notice-isolation-"+id.New())
		item.Source = "github"
		item.Payload = `{"kind":"merge_state","repo":"acme/pub"}`
		return item
	}
	envoyCopy := func(_ *testing.T, session string) contracts.Envelope {
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(session), "notice-isolation-"+id.New())
		item.Source = "envoy"
		return item
	}
	formOf := func(prefix string) func(session string) string {
		return func(session string) string { return prefix + session }
	}
	const otherSession = "ses_notice_other_session"
	type original struct {
		name   string
		github bool
		item   func(*testing.T, string) contracts.Envelope
		repo   string
		reason string
		// form is the subject the message is stored on for a session, nil for the session's agent
		// subject or a GitHub row's topic; follow registers the session with that subject as a
		// follow; tick passes the owner's repository refresh first, as a GitHub row does, since a
		// merge-state copy is judged by the repository its payload names; lane builds the message's
		// id as its writer does on the broker's lane or the notice lane.
		form   func(session string) string
		follow bool
		tick   bool
		lane   func(nonce string) (string, error)
	}
	authorized := []original{
		{name: "a GitHub event of PRIV's repository", github: true, item: githubEvent("acme/pub"), repo: "acme/pub", reason: withheldNotInProject},
		{name: "a Dispatch event of PRIV", item: dispatchEvent("PRIV"), reason: withheldProjectNotHeld},
		{name: "a forward on PRIV's role lane", item: roleLane(privRole), reason: withheldProjectNotHeld},
		{name: "a send under PRIV's role mark", item: roleMark(privRole), reason: withheldProjectNotHeld},
	}
	unauthorized := []original{
		{name: "a GitHub event naming OTHER's repository", github: true, item: githubEvent("acme/priv"), reason: withheldNotInProject},
		{name: "a Dispatch event of OTHER", item: dispatchEvent("OTHER"), reason: withheldProjectNotHeld},
		{name: "a forward on OTHER's role lane", item: roleLane(otherRole), reason: withheldProjectNotHeld},
		{name: "a send under OTHER's role mark", item: roleMark(otherRole), reason: withheldProjectNotHeld},
		{name: "a copy on another session's Dispatch form of PRIV", item: func(t *testing.T, _ string) contracts.Envelope { return dispatchForm("PRIV")(t, otherSession) },
			form: func(string) string { return "notifications.dispatch.agent.PRIV." + otherSession }, follow: true, reason: withheldAnotherSessionForm},
	}
	ownForms := []original{
		{name: "the session's copy on its Dispatch form of PRIV", item: dispatchForm("PRIV"), form: formOf("notifications.dispatch.agent.PRIV.")},
		{name: "a person's direct message on the session's Dispatch form of no project", item: formDirectMessage, form: formOf("notifications.dispatch.agent._.")},
		{name: "the session's merge-state copy of PRIV's repository", item: mergeStateCopy, repo: "acme/pub", tick: true,
			form: func(session string) string { return "notifications.github._._.merge_state." + session + ".acme.pub.1" }},
		{name: "the session's broker wake", item: envoyCopy, form: formOf(native.BrokerWakePrefix), lane: native.BrokerWakeMessageID},
		{name: "the session's notice of PRIV", item: envoyCopy, form: formOf(native.NoticePrefix + "PRIV."), lane: native.NoticeKeptMessageID},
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
			rig := newNoticeIsolationRig(t, testnats.URL(t), form.limit, form.bare)
			// begin opens session's socket under a token of project and registers the session at
			// the owner, following the repository's topics for a GitHub row and the row's subject
			// for a row that follows one, after a pass of the owner's repository refresh for a row
			// judged by its repository, so its relay judges the event by an answer no older than
			// the row; and answers the socket's client, row's message for session, the subject it
			// is stored on and the subject its frame shows: the session's agent subject for a copy
			// on one of its own forms.
			begin := func(t *testing.T, session, project string, row original) (*relaySocketClient, contracts.Envelope, string, string) {
				t.Helper()
				client := rig.open(t, session, project)
				item, subject := row.item(t, session), contracts.LegacyAgentSubject(session)
				shown := subject
				var topics []string
				switch {
				case row.github:
					topics, subject, shown = githubTopics, item.Topic, item.Topic
				case row.form != nil:
					subject = row.form(session)
					if row.follow {
						topics, shown = []string{subject}, subject
					}
				}
				if row.github || row.tick {
					rig.owner.tick(t)
				}
				rig.register(t, session, topics...)
				return client, item, subject, shown
			}
			for i, row := range unauthorized {
				t.Run("the relay withholds "+row.name, func(t *testing.T) {
					session := fmt.Sprintf("ses_notice_relay_withholds_%s_%d", form.name, i)
					_, relayed := watchRelay(t, rig, session)
					client, item, subject, shown := begin(t, session, "PRIV", row)
					before := counted(func() int64 { return rig.owner.withheld(t, row.reason) })
					rig.store(t, subject, shown, item, row.lane)
					rig.requireMarkerNext(t, client, session)
					var marker contracts.Envelope
					if err := json.Unmarshal(nextRelayed(t, relayed).Data, &marker); err != nil || !strings.HasPrefix(marker.DedupeKey, "relay-test-") {
						t.Errorf("the relay published %+v first (%v), want the marker: it published something of the message it withholds", marker, err)
					}
					// noticeAckWindow excludes automatic redelivery from this exact withheld count.
					// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run.
					if after := counted(func() int64 { return rig.owner.withheld(t, row.reason) }); after != before+1 {
						t.Errorf("the owner counted %d frames withheld under %s, want %d", after, row.reason, before+1)
					}
				})
			}
			for i, row := range authorized {
				t.Run("the socket withholds "+row.name+" from a token of OTHER", func(t *testing.T) {
					session := fmt.Sprintf("ses_notice_socket_withholds_%s_%d", form.name, i)
					client, item, subject, shown := begin(t, session, "OTHER", row)
					before := counted(func() int64 { return withheldOn(t, rig.met, row.reason) })
					_, _, seq := rig.store(t, subject, shown, item, row.lane)
					markerSeq := rig.requireMarkerNext(t, client, session)
					requireSettledBefore(t, rig.owner.consumers, session, seq, markerSeq)
					// The same noticeAckWindow covers the socket's judgement and its done to the owner.
					// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run.
					if after := counted(func() int64 { return withheldOn(t, rig.met, row.reason) }); after != before+1 {
						t.Errorf("the socket counted %d frames withheld under %s, want %d", after, row.reason, before+1)
					}
				})
			}
			delivered := append(slices.Clone(authorized), original{name: "a person's direct message", item: directMessage})
			delivered = append(delivered, ownForms...)
			for i, row := range delivered {
				t.Run("the socket delivers the notice of "+row.name, func(t *testing.T) {
					session := fmt.Sprintf("ses_notice_delivers_%s_%d", form.name, i)
					client, item, subject, shown := begin(t, session, "PRIV", row)
					item, data, seq := rig.store(t, subject, shown, item, row.lane)
					frame := client.next(listenerWaitBound(t))
					rig.requireNotice(t, frame, shown, item, data, seq, row.repo)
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
					item, data, seq := rig.store(t, github, github, githubEvent("acme/pub")(t, session), nil)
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
					// noticeAckWindow leaves the socket's explicit nak as the only redelivery cause.
					// Its 1 h floor leaves more than 3558 s above the measured 41.788 s run.
					if delivered := frame.Headers[bus.RelayHeaderDelivered]; len(delivered) != 1 || delivered[0] != "2" {
						t.Errorf("the client's first frame carries %s %v, want the relay's notice of the message's second delivery, after the socket's nak of the altered one", bus.RelayHeaderDelivered, delivered)
					}
					if floor := ackFloorOf(t, rig.owner.consumers, session); floor >= seq {
						t.Errorf("after the socket held the altered replacement the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, seq)
					}
					// That same window also guards the exact WARN and unchanged-withheld totals.
					// The measured 41.788 s run leaves more than 3558 s below its 1 h floor.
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
