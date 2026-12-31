package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	formsA       = "ses_forms_a"
	formsB       = "ses_forms_b"
	formsProject = "PRIV"
	formsPrivate = "VAULT"
	formsOwner   = "acme"
	formsRepo    = "pub"
	formsPull    = "7"
)

const formFramesFixture = "../../../contracts/fixtures/relayed-per-session-form-frames.json"

var formFramesVolatile = []string{bus.RelayHeaderStreamSeq, bus.RelayHeaderStreamID, bus.RelayHeaderStoredAt, bus.RelayHeaderDelivered}

type formsWriter int

const (
	byDispatch formsWriter = iota
	byWebhook
	byListener
)

func (w formsWriter) String() string {
	return [...]string{"Dispatch", "the webhook listener", "a listener"}[w]
}

type formServer struct {
	url     string
	writers [3]natsgo.JetStreamContext
}

func startFormServer(t *testing.T) *formServer {
	t.Helper()
	grants := [3]natsgrant.Permissions{
		byDispatch: natsgrant.Dispatch("forms-dispatch"),
		byWebhook:  natsgrant.WebhookListener("forms-webhook"),
		byListener: natsgrant.Listener("forms-listener"),
	}
	var seeds [3]string
	var users []testnats.GrantedUser
	for writer, grant := range grants {
		seed, public := testnats.User(t)
		seeds[writer] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}})
	}
	server := testnats.StartGranted(t, users...)
	forms := &formServer{url: server.AdminURL}
	for writer, seed := range seeds {
		js, err := testnats.Connect(t, server.URL(), testnats.SeedOption(t, seed)).JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open the JetStream of %s's user: %v", formsWriter(writer), err)
		}
		forms.writers[writer] = js
	}
	return forms
}

type formsCopy struct {
	subject string
	writer  formsWriter
	eventID string
	data    []byte
	laneID  func(nonce string) (string, error)
}

func newFormsCopy(t *testing.T, subject string, writer formsWriter, item contracts.Envelope, laneID func(string) (string, error)) formsCopy {
	t.Helper()
	return formsCopy{subject: subject, writer: writer, eventID: item.EventID, data: marshalListenerEnvelope(t, item), laneID: laneID}
}

func (s *formServer) store(t *testing.T, c formsCopy) uint64 {
	t.Helper()
	msg := natsgo.NewMsg(c.subject)
	msg.Data = c.data
	if c.laneID != nil {
		msgID, err := c.laneID(id.New())
		if err != nil {
			t.Fatalf("build the message id of %s: %v", c.subject, err)
		}
		msg.Header.Set(natsgo.MsgIdHdr, msgID)
	}
	ack, err := s.writers[c.writer].PublishMsg(msg)
	if err != nil {
		t.Fatalf("store %s on %s as %s's user: %v", c.eventID, c.subject, c.writer, err)
	}
	return ack.Sequence
}

func (s *formServer) storeAll(t *testing.T, copies []formsCopy) []uint64 {
	t.Helper()
	seqs := make([]uint64, len(copies))
	for i, c := range copies {
		seqs[i] = s.store(t, c)
	}
	return seqs
}

func fixedIDs(item contracts.Envelope, eventID string) contracts.Envelope {
	item.EventID, item.TraceID, item.IssuedAt = eventID, "trace-"+eventID, payloadCreated.UnixMilli()
	return item
}

func formsEnvelope(t *testing.T, data []byte) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return item
}

func dispatchFormCopy(t *testing.T, project, session string) formsCopy {
	t.Helper()
	item := formsEnvelope(t, deliberateFrame(t, routed(t, issueEvent(project, "comment.created", comment(project+"-1", "The build is green.")),
		contracts.AgentSubject(project, session), "dispatch-form-"+project)))
	return newFormsCopy(t, formSubject(t, project, session), byDispatch, fixedIDs(item, "forms-dispatch-"+project), nil)
}

func mergeStateFormCopy(t *testing.T, session string) formsCopy {
	t.Helper()
	conflict := mergestate.Copy(mergestate.PullRequest{Owner: formsOwner, Repo: formsRepo, Number: formsPull},
		mergestate.Event{Head: "4f1c2a3b4d5e4f608a1b2c3d4e5f6a7b8c9d0e1f", Base: "main", ConfirmedAt: payloadCreated.UnixMilli()}, session)
	subject, err := native.MergeStateSubject(formsOwner, formsRepo, formsPull, session)
	if err != nil {
		t.Fatal(err)
	}
	return newFormsCopy(t, subject, byWebhook, fixedIDs(conflict, "forms-merge-state"), nil)
}

func ownFormCopies(t *testing.T, session string) []formsCopy {
	t.Helper()
	direct := formsEnvelope(t, deliberateFrame(t, withTopic(t, edgeDispatchPayloadTo(t, session,
		apiEvent("", "message.created", message("", "Look at the build.", "session:"+session)),
		map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", ""), contracts.AgentSubject(contracts.NoProject, session))))
	direct.SourceEventID = "forms-direct-message"
	secret := `{"type":"secret-request","request_id":"req-forms-1","state":"approved"}`
	wake := contracts.AgentSendEnvelope(session, "secret-request-req-forms-1", contracts.Message{Source: "envoy", Text: "secret request approved", Payload: &secret})
	wake.SourceEventID = "forms-broker-wake"
	notice := contracts.Envelope{
		Source: "envoy", SourceEventID: "forms-dropped-role-copy", Topic: contracts.LegacyAgentSubject(session),
		DedupeKey:      rolenotice.KeyPrefix + payloadPrivRole + ".4",
		PayloadSummary: "Envoy dropped your message to role " + payloadPrivRole + ": no session took it.",
		Payload:        "Envoy dropped a message that you published to role " + payloadPrivRole + ".\nThe event ID of the message is forms-dropped-role-copy.",
	}
	brokerWake, err := native.BrokerWakeSubject(session)
	if err != nil {
		t.Fatal(err)
	}
	noticeLane, err := native.NoticeSubject(formsProject, session)
	if err != nil {
		t.Fatal(err)
	}
	return []formsCopy{
		dispatchFormCopy(t, formsProject, session),
		newFormsCopy(t, formSubject(t, contracts.NoProject, session), byDispatch, fixedIDs(direct, "forms-dispatch-none"), nil),
		mergeStateFormCopy(t, session),
		newFormsCopy(t, brokerWake, byListener, fixedIDs(wake, "forms-broker-wake"), native.BrokerWakeMessageID),
		newFormsCopy(t, noticeLane, byListener, fixedIDs(notice, "forms-notice"), native.NoticeKeptMessageID),
	}
}

func agentSubjectCopy(t *testing.T, session string) formsCopy {
	t.Helper()
	item := contracts.AgentSendEnvelope(session, "forms-agent", contracts.Message{Source: "dispatch", Text: "approved, go ahead"})
	item.SourceEventID = "forms-agent"
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	item = item.ForBroker()
	return newFormsCopy(t, contracts.LegacyAgentSubject(session), byListener, fixedIDs(item, "forms-agent"), nil)
}

func issueOfProject(t *testing.T) formsCopy {
	t.Helper()
	item := formsEnvelope(t, routed(t, issueEvent(formsProject, "comment.created", comment(formsProject+"-1", "A comment on the issue.")),
		contracts.DispatchIssueSubject(formsProject, formsProject+"-1", "comment.created"), "dispatch-issue"))
	return newFormsCopy(t, item.Topic, byDispatch, fixedIDs(item, "forms-issue-event"), nil)
}

func pullRequestEvent(t *testing.T, owner, repo, number string) formsCopy {
	t.Helper()
	subject := contracts.GithubSubject(owner, repo, "pr."+number+".opened")
	eventID := "forms-pull-request-" + owner + "-" + repo + "-" + number
	item := fixedIDs(contracts.Envelope{
		Source: "github", SourceEventID: eventID, Topic: subject, DedupeKey: "github." + eventID,
		PayloadSummary: owner + "/" + repo + "#" + number + " opened",
		Payload:        fmt.Sprintf(`{"kind":"pr","action":"opened","repo":%q,"number":%s}`, owner+"/"+repo, number),
	}, eventID)
	return newFormsCopy(t, subject, byWebhook, item, nil)
}

func followsOfB(t *testing.T) []string {
	t.Helper()
	mergeState, err := native.MergeStateSubject(formsOwner, formsRepo, formsPull, formsA)
	if err != nil {
		t.Fatal(err)
	}
	return []string{
		"notifications.dispatch.>",
		contracts.GithubSubject(formsOwner, formsRepo, "pr."+formsPull+".>"),
		formSubject(t, formsProject, formsA),
		native.DispatchAgentPrefix + "*." + formsA,
		native.BrokerWakePrefix + formsA,
		native.NoticePrefix + formsProject + "." + formsA,
		mergeState,
	}
}

func captureLanes(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	addStreamSubject(t, js, native.BrokerWakePrefix+">")
	addStreamSubject(t, js, native.NoticePrefix+">")
}

func formsRelayRig(t *testing.T, url string) *relayRig {
	t.Helper()
	rig := newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = math.MaxInt64
	return rig
}

type formsRig struct {
	*relayRig
	server *formServer
	a, b   *sessionStandIn
}

func newFormsRig(t *testing.T, captured bool) *formsRig {
	t.Helper()
	server := startFormServer(t)
	rig := formsRelayRig(t, server.url)
	rig.relays.setOwned(true)
	if captured {
		captureLanes(t, rig.harness.client.JS())
	}
	forms := &formsRig{relayRig: rig, server: server,
		a: startSessionStandIn(t, rig.url, formsA, answerDone), b: startSessionStandIn(t, rig.url, formsB, answerDone)}
	rig.subscribe(t, consumerRegistration(formsA, "epoch-1"))
	rig.subscribe(t, consumerRegistration(formsB, "epoch-1", followsOfB(t)...))
	return forms
}

func requireOwnCopies(t *testing.T, standIn *sessionStandIn, session string, copies []formsCopy, seqs []uint64) []relayedFrame {
	t.Helper()
	own := contracts.LegacyAgentSubject(session)
	frames := standIn.receive(t, len(copies))
	for i, frame := range frames {
		want := copies[i]
		if frame.item.EventID != want.eventID || frame.seq != seqs[i] {
			t.Fatalf("%s's frame %d is event %s at %d, want %s at %d, stored on %s", session, i, frame.item.EventID, frame.seq, want.eventID, seqs[i], want.subject)
		}
		if shown := frame.msg.Header.Values(bus.RelayHeaderSubject); !slices.Equal(shown, []string{own}) {
			t.Errorf("%s's frame of the copy on %s names %s %v, want %s alone", session, want.subject, bus.RelayHeaderSubject, shown, own)
		}
		if !bytes.Equal(frame.msg.Data, want.data) {
			t.Errorf("%s's frame of the copy on %s carries %s, want the stored bytes %s", session, want.subject, frame.msg.Data, want.data)
		}
	}
	return frames
}

func requireEvents(t *testing.T, who string, frames []relayedFrame, want ...formsCopy) {
	t.Helper()
	for i, frame := range frames {
		if frame.item.EventID != want[i].eventID {
			t.Fatalf("%s's frame %d is event %s on %s, want %s stored on %s", who, i, frame.item.EventID, frame.item.Topic, want[i].eventID, want[i].subject)
		}
	}
}

func storeMarker(t *testing.T, rig *relayRig, session string) contracts.Envelope {
	t.Helper()
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	return marker
}

func filterOf(t *testing.T, rig *relayRig, session string) []string {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", session, err)
	}
	return info.Config.FilterSubjects
}

type formFrames struct {
	Session string      `json:"session"`
	Frames  []formFrame `json:"frames"`
}

type formFrame struct {
	Headers map[string]string `json:"headers"`
	Data    string            `json:"data"`
}

func holdToFixture(t *testing.T, session string, frames []relayedFrame) {
	t.Helper()
	received := formFrames{Session: session}
	for _, frame := range frames {
		headers := map[string]string{}
		for name, values := range frame.msg.Header {
			if len(values) != 1 {
				t.Fatalf("the frame at %d carries %s %v, want one value", frame.seq, name, values)
			}
			headers[name] = values[0]
		}
		received.Frames = append(received.Frames, formFrame{Headers: headers, Data: string(frame.msg.Data)})
	}
	if *update {
		out, err := json.MarshalIndent(received, "", "  ")
		if err != nil {
			t.Fatalf("encode the frames: %v", err)
		}
		if err := os.WriteFile(formFramesFixture, append(out, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", formFramesFixture, err)
		}
		t.Logf("wrote %s: %d frames", formFramesFixture, len(received.Frames))
		return
	}
	data, err := os.ReadFile(formFramesFixture)
	if err != nil {
		t.Fatalf("read %s: %v", formFramesFixture, err)
	}
	var recorded formFrames
	if err := json.Unmarshal(data, &recorded); err != nil {
		t.Fatalf("decode %s: %v", formFramesFixture, err)
	}
	stable := func(record formFrames) formFrames {
		for _, frame := range record.Frames {
			for _, name := range formFramesVolatile {
				delete(frame.Headers, name)
			}
		}
		return record
	}
	if got, want := stable(received), stable(recorded); !reflect.DeepEqual(got, want) {
		t.Errorf("A's host received frames %+v, and %s holds %+v: rerun run 2 with -update", got, formFramesFixture, want)
	}
}

func TestEachPerSessionFormReachesOnlyTheSessionItNames(t *testing.T) {
	t.Parallel()

	t.Run("2", func(t *testing.T) {
		t.Parallel()
		t.Run("shared", func(t *testing.T) {
			t.Parallel()
			rig := newFormsRig(t, true)
			copies := ownFormCopies(t, formsA)
			seqs := rig.server.storeAll(t, copies)
			followed := []formsCopy{issueOfProject(t), pullRequestEvent(t, formsOwner, formsRepo, formsPull)}
			rig.server.storeAll(t, followed)
			markerA, markerB := storeMarker(t, rig.relayRig, formsA), storeMarker(t, rig.relayRig, formsB)
			frames := requireOwnCopies(t, rig.a, formsA, copies, seqs)
			rig.a.noneBefore(t, markerA)
			requireEvents(t, formsB, rig.b.receive(t, len(followed)), followed...)
			rig.b.noneBefore(t, markerB)
			holdToFixture(t, formsA, frames)
		})
		t.Run("private", func(t *testing.T) {
			t.Parallel()
			server := startFormServer(t)
			rig := newPrivateRigWith(t, privateRigOptions{url: server.url})
			standIn := startSessionStandIn(t, rig.url, formsA, answerDone)
			requireStatus(t, rig.subscribe(t, rig.namedToken(formsA, formsProject), formsA), http.StatusOK, "A's registration")
			rig.makePrivate(t, formsPrivate)
			own := dispatchFormCopy(t, formsProject, formsA)
			seq := server.store(t, own)
			server.store(t, dispatchFormCopy(t, formsPrivate, formsA))
			marker := storeMarker(t, rig.relayRig, formsA)
			requireOwnCopies(t, standIn, formsA, []formsCopy{own}, []uint64{seq})
			standIn.noneBefore(t, marker)
			if withheld := rig.withheld(t, withheldPrivateProject); withheld != 1 {
				t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 1: A's copy of %s", withheldPrivateProject, withheld, formsPrivate)
			}
		})
		t.Run("edge", func(t *testing.T) {
			t.Parallel()
			server := startFormServer(t)
			rig := newEdgeRigServingOn(t, []string{formsProject}, newRelayRigUnownedOnAs(t, relayRigClient(t, server.url), server.url, relayPauseFirst, relayPauseMax, nil),
				func(relays *sessionRelays) { relays.receiptWait = math.MaxInt64 })
			captureLanes(t, rig.harness.client.JS())
			standIn := startSessionStandIn(t, rig.url, formsA, answerDone)
			requireStatus(t, rig.subscribe(t, rig.personToken(formsA, formsProject), formsA), http.StatusOK, "A's registration at the edge")
			rig.tick(t)
			copies := ownFormCopies(t, formsA)
			seqs := server.storeAll(t, copies)
			server.store(t, dispatchFormCopy(t, formsPrivate, formsA))
			marker := storeMarker(t, rig.relayRig, formsA)
			requireOwnCopies(t, standIn, formsA, copies, seqs)
			standIn.noneBefore(t, marker)
			if withheld := rig.withheld(t, withheldProjectNotHeld); withheld != 1 {
				t.Errorf("envoy_edge_github_withheld_total{reason=%q} = %d, want 1: A's copy of %s", withheldProjectNotHeld, withheld, formsPrivate)
			}
		})
	})

	t.Run("3", func(t *testing.T) {
		t.Parallel()
		server := startFormServer(t)
		client, err := bus.ConnectOwningStream([]string{server.url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(client.Close)
		harness := newListenerDeliveryHarnessOn(t, client)
		ctx := testwait.Context(t)
		agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
		if err != nil {
			t.Fatalf("open the legion agent registry: %v", err)
		}
		if _, err := agents.Put(ctx, legionagents.Entry{
			SessionID: formsA, LegionProject: "infra", Issue: "INFRA-204", Role: "implementer",
			RoleToken: "legion-infra-infra-204-implementer", Title: "Legion implementer · INFRA-204",
			Harness: "omp", StartedAt: "2026-11-08T18:35:44Z",
		}); err != nil {
			t.Fatalf("record A as a Legion agent: %v", err)
		}
		if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
			Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		}); err != nil {
			t.Fatalf("state that the project answers: %v", err)
		}
		cfg := harness.config
		cfg.handoff = &legionHandoff{
			client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
			agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs),
		}
		if _, err := harness.registry.Upsert(store.Interest{SessionID: formsA, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204"}, nil); err != nil {
			t.Fatalf("record the interest row A left: %v", err)
		}
		consumer := "listener-forms-" + id.New()
		subscription, err := startListenerSubscription(t.Context(), client, consumer, uncancelled(jetStreamDeliveryHandler(cfg)), nil)
		if err != nil {
			t.Fatalf("start the durable: %v", err)
		}
		t.Cleanup(func() { _ = subscription.Unsubscribe() })

		forward := formsEnvelope(t, routed(t, issueEvent(formsProject, "comment.created", comment(formsProject+"-1", "Kept for the role.")),
			contracts.RoleSubject(formsProject, "forms-role"), "dispatch-forward"))
		mergeState := mergeStateFormCopy(t, formsA)
		misnamed := formsEnvelope(t, mergeState.data)
		misnamed.Topic = contracts.LegacyAgentSubject(formsB)
		misnamed.DedupeKey += ".misnamed"
		historical := newFormsCopy(t, formSubject(t, formsProject, formsA), byDispatch, fixedIDs(forward, "forms-dispatch-forward"), nil)
		copies := []formsCopy{
			agentSubjectCopy(t, formsA),
			dispatchFormCopy(t, formsProject, formsA),
			historical,
			mergeState,
			newFormsCopy(t, mergeState.subject, byWebhook, fixedIDs(misnamed, "forms-merge-state-that-names-b"), nil),
		}
		seqs := server.storeAll(t, copies)
		last := slices.Max(seqs)
		testwait.Until(t, fmt.Sprintf("the durable %s to have acknowledged through %d", consumer, last), func() (string, bool) {
			info, err := client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("ack floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= last
		})
		messages, err := readStoredFrom(ctx, client, listenerwire.LegionHandoffSubject("infra", formsA), 1)
		if err != nil {
			t.Fatalf("read A's hand-offs: %v", err)
		}
		handed := map[string]int{}
		for _, message := range messages {
			handoff := decodeHandoff(t, message.Data)
			handed[handoff.TargetSession+"/"+formsEnvelope(t, handoff.Envelope).EventID]++
		}
		want := map[string]int{}
		for _, c := range copies {
			if c.eventID != historical.eventID {
				want[formsA+"/"+c.eventID] = 1
			}
		}
		if !reflect.DeepEqual(handed, want) {
			t.Errorf("A's daemon was handed %v, want each copy once but %s, a Dispatch copy with no class that the session's relay takes to custody: %v", handed, historical.eventID, want)
		}
		wake := agentWakeKeyOf(formsA, bus.MsgIDKey(formsEnvelope(t, historical.data)))
		if woken := storedWakeCopies(t, client, wakeKindAgent, formsA)[bus.LegionWakeTopic]; len(woken) != 1 || woken[0].msgID != wake {
			t.Errorf("the stream holds A's agent wakes %v on %s, want one, for %s, under %q", woken, bus.LegionWakeTopic, historical.eventID, wake)
		}
	})

	t.Run("3b", func(t *testing.T) {
		t.Parallel()
		rig := newFormsRig(t, false)
		before := filterOf(t, rig.relayRig, formsA)
		for _, lane := range []string{"notifications.envoy.brokerwake." + formsA, "notifications.envoy.notice.*." + formsA} {
			if !slices.Contains(before, lane) {
				t.Errorf("A's consumer filters on %v, want %s among them though no stream subject captures it", before, lane)
			}
		}
		copies := ownFormCopies(t, formsA)
		onForms, onLanes := copies[:3], copies[3:]
		seqs := rig.server.storeAll(t, onForms)
		followed := []formsCopy{issueOfProject(t), pullRequestEvent(t, formsOwner, formsRepo, formsPull)}
		rig.server.storeAll(t, followed)
		markerA, markerB := storeMarker(t, rig.relayRig, formsA), storeMarker(t, rig.relayRig, formsB)
		requireOwnCopies(t, rig.a, formsA, onForms, seqs)
		rig.a.noneBefore(t, markerA)
		requireEvents(t, formsB, rig.b.receive(t, len(followed)), followed...)
		rig.b.noneBefore(t, markerB)

		captureLanes(t, rig.harness.client.JS())
		seqs = rig.server.storeAll(t, onLanes)
		markerA = storeMarker(t, rig.relayRig, formsA)
		requireOwnCopies(t, rig.a, formsA, onLanes, seqs)
		rig.a.noneBefore(t, markerA)
		if after := filterOf(t, rig.relayRig, formsA); !slices.Equal(after, before) {
			t.Errorf("A's consumer filters on %v once the stream captures the lanes, want the filter it had before, %v", after, before)
		}
	})

	t.Run("3c", func(t *testing.T) {
		t.Parallel()
		rig := newFormsRig(t, true)
		rig.server.storeAll(t, []formsCopy{
			pullRequestEvent(t, formsOwner, formsRepo, "8"),
			pullRequestEvent(t, formsOwner, "two", formsPull),
		})
		own := pullRequestEvent(t, formsOwner, formsRepo, formsPull)
		rig.server.store(t, own)
		marker := storeMarker(t, rig.relayRig, formsB)
		requireEvents(t, formsB, rig.b.receive(t, 1), own)
		rig.b.noneBefore(t, marker)
	})

	t.Run("4", func(t *testing.T) {
		t.Parallel()
		server := startFormServer(t)
		rig := formsRelayRig(t, server.url)
		js := rig.harness.client.JS()
		captureLanes(t, js)
		standIn := startSessionStandIn(t, rig.url, formsA, answerDone)
		rig.subscribe(t, consumerRegistration(formsA, "epoch-1"))
		name, ok := bus.SessionConsumerName(formsA)
		if !ok {
			t.Fatalf("no consumer name for %s", formsA)
		}
		info, err := js.ConsumerInfo(bus.Stream, name, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read A's consumer: %v", err)
		}
		config := info.Config
		config.FilterSubject, config.FilterSubjects = "", []string{"notifications.agent." + formsA, "notifications.agent.*." + formsA}
		if _, err := js.UpdateConsumer(bus.Stream, &config, testnats.MaxWait(t)); err != nil {
			t.Fatalf("filter A's consumer as the release before the forms did: %v", err)
		}
		copies := ownFormCopies(t, formsA)
		seqs := server.storeAll(t, copies)
		marker := storeMarker(t, rig, formsA)
		rig.relays.setOwned(true)
		requireOwnCopies(t, standIn, formsA, copies, seqs)
		standIn.noneBefore(t, marker)
	})

	t.Run("6", func(t *testing.T) {
		t.Parallel()
		server := startFormServer(t)
		rig := newCopiesRigOn(t, server.url)
		captureLanes(t, rig.harness.client.JS())
		const role = "forms-successor"
		old := rig.startHolder(t, formsB)
		rig.claim(t, formsB, role, false)
		rig.crash(t, formsB, old)
		copies := append([]formsCopy{agentSubjectCopy(t, formsB)}, ownFormCopies(t, formsB)...)
		server.storeAll(t, copies)
		rig.sessionClock.advance(session.LiveWindow + 30*time.Second)

		taker := rig.startTaker(t, formsA)
		rig.claimReplacing(t, formsA, role, formsB, "")
		want := make([]string, len(copies))
		for i, c := range copies {
			want[i] = c.eventID
		}
		rig.watch(t, taker, formsA, role, want...)
		handed := contracts.LegacyAgentSubject(formsA)
		var got []string
		for _, message := range rig.stored(t, handed) {
			if slices.Contains(want, message.item.EventID) {
				got = append(got, message.item.EventID)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("A's agent subject holds B's copies %q, want each once in the order the stream stored them: %q", got, want)
		}
		for _, c := range copies {
			requireOrigin(t, "the copy of "+c.eventID+" handed over to A", originsOf(t, rig.harness.client, handed, c.eventID), c.subject)
		}
	})
}
