package main

import (
	"bytes"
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
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAnOrdinaryFrameIsJudgedByTheStoredSubjectItsRelayNames(t *testing.T) {
	t.Parallel()
	const session, other = "ses_ordinary_stored_subject", "ses_ordinary_stored_subject_other"
	own := contracts.LegacyAgentSubject(session)
	socket := &relaySocket{sockets: &relaySockets{}, repositories: &edgeRepositories{withheld: newEdgeWithheldCounter(metrics.New())},
		session: session, admitted: ciphertoken.Caller{Projects: []string{relaySocketProject}}}
	notice := func() []byte {
		item := listenerTestEnvelope(own, "ordinary-stored-subject-"+id.New())
		item.Source = "envoy"
		return marshalListenerEnvelope(t, item)
	}
	hidden := relaySocketOtherProject + "-2"
	event := routed(t, issueEvent(relaySocketProject, "issue.updated", model.IssueEventPayload{Issue: model.Issue{
		Key: relaySocketProject + "-1", Title: "The session's issue", Status: "todo", Parent: &hidden,
	}}), own, "")
	projected := edgeFrameVerdict(nil, []string{relaySocketProject}, storedScope(session, own, event)).data(event)
	if bytes.Equal(projected, event) || bytes.Contains(projected, []byte(hidden)) {
		t.Fatalf("UNKNOWN: the relay's projection of the event left it naming %s: %s", hidden, projected)
	}
	stored := func(values ...string) natsgo.Header {
		header := bus.RelayFrameHeader(own, 7, strings.Repeat("f", bus.StreamIDBytes), 1, time.Now(), false, bus.RelayGapRetention)
		if len(values) > 0 {
			header[bus.RelayHeaderScopeSubject] = values
		}
		return header
	}
	respelt := stored()
	respelt["Envoy-Scope-subject"] = []string{native.NoticePrefix + relaySocketProject + "." + session}
	for _, row := range []struct {
		name   string
		header natsgo.Header
		data   []byte
		want   frameVerdict
	}{
		{"a frame of the session's agent subject", stored(), marshalListenerEnvelope(t, listenerTestEnvelope(own, "ordinary-stored-subject")), framePasses()},
		{"the owning relay's projection of a Dispatch event, read nowhere", stored(), projected, framePasses()},
		{"a copy on the session's own notice lane of a project it holds", stored(native.NoticePrefix + relaySocketProject + "." + session), notice(), framePasses()},
		{"a copy on the session's own notice lane of a project it does not hold", stored(native.NoticePrefix + relaySocketOtherProject + "." + session), notice(), frameDrops(withheldProjectNotHeld)},
		{"a copy whose trusted origin is another session's form of a project it holds", stored(native.NoticePrefix + relaySocketProject + "." + other), notice(), framePasses()},
		{"a copy whose trusted origin is another session's form of a project it does not hold", stored(native.NoticePrefix + relaySocketOtherProject + "." + other), notice(), frameDrops(withheldProjectNotHeld)},
		{"a scope subject that is the frame's own Envoy-Subject", stored(own), notice(), frameEnds(withheldScopeSubject)},
		{"a scope subject named twice", stored(native.NoticePrefix+relaySocketProject+"."+session, native.NoticePrefix+relaySocketProject+"."+session), notice(), frameEnds(withheldScopeSubject)},
		{"a scope subject named in another case", respelt, notice(), frameEnds(withheldScopeSubject)},
	} {
		t.Run(row.name, func(t *testing.T) {
			verdict, cause := socket.frameVerdict(own, &natsgo.Msg{Header: row.header, Data: row.data})
			if verdict.action != row.want.action || verdict.reason != row.want.reason {
				t.Errorf("the socket judged action %v reason %q (%v), want action %v reason %q", verdict.action, verdict.reason, cause, row.want.action, row.want.reason)
			}
		})
	}
}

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
		carried           string
		want              frameVerdict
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
			notice, payload, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: 3, Subject: subject, Data: marshalListenerEnvelope(t, item)},
				"stream", 1<<20+1, 1<<20, relayNoticeTestIssuedAt).fitting(1 << 20)
			if err != nil {
				t.Fatalf("build the notice: %v", err)
			}
			if payload.Repo != row.carried {
				t.Fatalf("UNKNOWN: the notice carries repo %q, want %q", payload.Repo, row.carried)
			}
			if verdict := edgeFrameVerdict(repositories, []string{"PRIV"}, storedScope(session, subject, notice)); verdict != row.want {
				t.Fatalf("edgeFrameVerdict of the notice = {action %d, reason %q, answered %t}, want {action %d, reason %q, answered %t}",
					verdict.action, verdict.reason, verdict.answered, row.want.action, row.want.reason, row.want.answered)
			}
		})
	}
}

type noticeIsolationRig struct {
	owner  *edgeRig
	socket *relaySocketRig
	met    *metrics.Registry
	limit  int64
	bare   bool
	window noticeAckWindow
}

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

func (rig *noticeIsolationRig) open(t *testing.T, session string, projects ...string) *relaySocketClient {
	t.Helper()
	token := "socket-token-of-" + session
	rig.socket.broker.Says(token, relaySocketAnswer(session, rig.socket.caller.JKT(), time.Hour, projects...))
	client := rig.socket.openWith(t, session, token)
	client.subscribeOwn(session)
	return client
}

func (rig *noticeIsolationRig) register(t *testing.T, session string, topics ...string) {
	t.Helper()
	requireStatus(t, rig.owner.subscribe(t, rig.owner.personToken(session, "PRIV"), session, topics...), http.StatusOK, "the registration of "+session)
	rig.window.require(t, rig.owner.consumers, session)
}

func (rig *noticeIsolationRig) store(t *testing.T, subject, shown string, item contracts.Envelope, lane func(nonce string) (string, error)) (contracts.Envelope, []byte, uint64) {
	t.Helper()
	if item.Source == "dispatch" && item.DispatchDeliveryClass() == "" {
		// A Dispatch copy on a session subject must carry a class, and a copy stored by hand has no
		// delivery epoch, so it is a deliberate one, in the form the broker stores.
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	}
	item = item.ForBroker()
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

func (rig *noticeIsolationRig) requireMarkerNext(t *testing.T, client *relaySocketClient, session string) uint64 {
	t.Helper()
	marker, seq := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(listenerWaitBound(t))
	var item contracts.Envelope
	if frame.Op != "msg" || json.Unmarshal(frame.data(t), &item) != nil || item.EventID != marker.EventID {
		t.Fatalf("the socket sent %.300s before the marker %s, want nothing before it", frame.raw, marker.EventID)
	}
	client.pub(frame.Reply, bus.RelayReplyDone)
	return seq
}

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

func TestAnOrdinaryOwnFormFrameKeepsTheSocketsProjectScope(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"notice", "merge-state"} {
		for _, project := range []string{"OTHER", "PRIV"} {
			t.Run(kind+"/"+project, func(t *testing.T) {
				t.Parallel()
				rig := newNoticeIsolationRig(t, testnats.URL(t), 16<<10, false)
				const session = "ses_ordinary_form_scope"
				client := rig.open(t, session, project)
				rig.register(t, session)
				own := contracts.LegacyAgentSubject(session)
				item := listenerTestEnvelope(own, "ordinary-form-"+id.New())
				msg := natsgo.NewMsg(native.NoticePrefix + "PRIV." + session)
				item.Source = "envoy"
				msg.Header.Set(natsgo.MsgIdHdr, writersID(t, native.NoticeKeptMessageID))
				if kind == "merge-state" {
					msg.Subject = "notifications.github._._.merge_state." + session + ".acme.pub.1"
					item.Source = "github"
					item.Payload = `{"kind":"merge_state","repo":"acme/pub"}`
				}
				msg.Data = marshalListenerEnvelope(t, item)
				ack, err := rig.owner.harness.client.JS().PublishMsg(msg)
				if err != nil {
					t.Fatalf("store %s: %v", kind, err)
				}
				if project == "PRIV" {
					frame := client.next(listenerWaitBound(t))
					var got contracts.Envelope
					if frame.Op != "msg" || json.Unmarshal(frame.data(t), &got) != nil || got.EventID != item.EventID {
						t.Fatalf("the authorized socket received %.300s, want %s", frame.raw, item.EventID)
					}
					if shown := frame.Headers[bus.RelayHeaderSubject]; !slices.Equal(shown, []string{own}) {
						t.Errorf("the frame shows %v, want [%s]", shown, own)
					}
					if named, ok := frame.Headers[bus.RelayHeaderScopeSubject]; ok {
						t.Errorf("the host's frame carries %s %v, want the socket to strip the relay's header", bus.RelayHeaderScopeSubject, named)
					}
					client.pub(frame.Reply, bus.RelayReplyDone)
				}
				marker := rig.requireMarkerNext(t, client, session)
				requireSettledBefore(t, rig.owner.consumers, session, ack.Sequence, marker)
			})
		}
	}
}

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
	watchRelay := func(t *testing.T, rig *noticeIsolationRig, session string) (*natsgo.Conn, *natsgo.Subscription) {
		t.Helper()
		watch := testnats.Connect(t, rig.owner.url)
		t.Cleanup(watch.Close)
		relayed, err := watch.SubscribeSync(bus.DeliverSubject(session))
		if err != nil {
			t.Fatalf("watch the relay subject of %s: %v", session, err)
		}
		if err := watch.FlushWithContext(testnats.Context(t)); err != nil {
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
					client.pub(frame.Reply, bus.RelayReplyReceived)
					client.pub(frame.Reply, bus.RelayReplyDone)
					markerSeq := rig.requireMarkerNext(t, client, session)
					requireSettledBefore(t, rig.owner.consumers, session, seq, markerSeq)
				})
			}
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
					if err := watch.FlushWithContext(testnats.Context(t)); err != nil {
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
					if lines := edgeSessionLogLines(rig.socket.logs.String(), "WARN", "listener: the relay socket held a frame", session); len(lines) != 1 || lines[0]["reason"] != withheldNoticeNotCanonical {
						t.Errorf("the socket logged %v for the altered replacement, want one WARN naming %s", lines, withheldNoticeNotCanonical)
					}
					if after := withheld(); after != before {
						t.Errorf("the socket counted the held replacement withheld (%d to %d): a hold is answered nak and counted nowhere", before, after)
					}
					client.pub(frame.Reply, bus.RelayReplyReceived)
					client.pub(frame.Reply, bus.RelayReplyDone)
					markerSeq := rig.requireMarkerNext(t, client, session)
					requireSettledBefore(t, rig.owner.consumers, session, seq, markerSeq)
				})
			}
		})
	}
}
