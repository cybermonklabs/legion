package main

// per_session_form_readers_test.go holds the readers of the four per-session forms
// (contracts.PerSessionFormOf) end to end, one subtest for each run of the verification check
// c-readers that a listener of this build shows: each copy on a form reaches only the session the
// form names, under that session's agent subject, which every deployed client takes as its own.
// Every copy is stored by the user of the writer the form belongs to, each held to its grant on a
// server of the run's own (testnats.StartGranted): Dispatch's form by natsgrant.Dispatch's user,
// the merge-state form by natsgrant.WebhookListener's and the two envoy lanes by
// natsgrant.Listener's.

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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// formsA is the session each form's copy names, and formsB the session beside it that follows
	// Dispatch's lane and one pull request, and registers A's forms as interests.
	formsA = "ses_forms_a"
	formsB = "ses_forms_b"
	// formsProject is A's project, which its token holds, and formsPrivate a project it does not.
	formsProject = "PRIV"
	formsPrivate = "VAULT"
	// formsOwner/formsRepo is formsProject's repository (edgeRepositoryFixture) and formsPull the
	// pull request B follows and the merge-state copy names.
	formsOwner = "acme"
	formsRepo  = "pub"
	formsPull  = "7"
)

// formFramesFixture holds the frames A's host received in run 2, for the envoy-client of the
// release before the forms (packages/envoy-client/src/__tests__/relayed-per-session-form-frames.test.ts),
// which takes and renders each as it does. `go test -count=1 -run
// '^TestEachPerSessionFormReachesOnlyTheSessionItNames$/^2$' ./cmd/listener -update` rewrites it.
const formFramesFixture = "../../../contracts/fixtures/relayed-per-session-form-frames.json"

// formFramesVolatile are the frame headers that change from run to run, which the fixture records
// as one run received them and the comparison leaves out.
var formFramesVolatile = []string{bus.RelayHeaderStreamSeq, bus.RelayHeaderStreamID, bus.RelayHeaderStoredAt, bus.RelayHeaderDelivered}

// formsWriter is the writer whose user stores a copy.
type formsWriter int

const (
	byDispatch formsWriter = iota
	byWebhook
	byListener
)

func (w formsWriter) String() string {
	return [...]string{"Dispatch", "the webhook listener", "a listener"}[w]
}

// formServer is a run's server, which holds the user of each writer to its grant, its admin URL,
// over which the run's listener connects, and a JetStream context of each writer's own user.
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

// formsCopy is one message a run stores: the subject it is stored on, the writer whose user
// stores it, its event id and bytes, and, on a lane, the builder of its writer's message id.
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

// store stores c as its writer's user, under its writer's id with a fresh nonce on a lane, and
// returns its stream sequence.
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

// fixedIDs is item with eventID in place of the ids its builder drew fresh and payloadCreated as
// its time, so a copy is the same bytes at every run and run 2's frames hold to the fixture whole.
func fixedIDs(item contracts.Envelope, eventID string) contracts.Envelope {
	item.EventID, item.TraceID, item.IssuedAt = eventID, "trace-"+eventID, payloadCreated.UnixMilli()
	return item
}

func envelopeOf(t *testing.T, data []byte) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return item
}

// dispatchFormCopy is the outbox's copy of a comment on project's issue to session, on Dispatch's
// form of project.
func dispatchFormCopy(t *testing.T, project, session string) formsCopy {
	t.Helper()
	item := envelopeOf(t, routed(t, issueEvent(project, "comment.created", comment(project+"-1", "The build is green.")),
		contracts.AgentSubject(project, session), "dispatch-form-"+project))
	return newFormsCopy(t, formSubject(t, project, session), byDispatch, fixedIDs(item, "forms-dispatch-"+project), nil)
}

// ownFormCopies is a copy on each per-session form for session, in the order the runs store them,
// each as its writer builds it today for the session's agent subject: Dispatch's copy of a comment
// on formsProject's issue, a person's message to the session on Dispatch's form of no project (a
// Dispatch direct message, the one frame of no project an edge passes), the merge-state writer's
// conflict of formsPull, the broker's wake and the listener's notice of formsProject.
func ownFormCopies(t *testing.T, session string) []formsCopy {
	t.Helper()
	direct := envelopeOf(t, withTopic(t, edgeDispatchPayloadTo(t, session,
		apiEvent("", "message.created", message("", "Look at the build.", "session:"+session)),
		map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", ""), contracts.AgentSubject(contracts.NoProject, session)))
	direct.SourceEventID = "forms-direct-message"
	conflict := mergestate.Copy(mergestate.PullRequest{Owner: formsOwner, Repo: formsRepo, Number: formsPull},
		mergestate.Event{Head: "4f1c2a3b4d5e4f608a1b2c3d4e5f6a7b8c9d0e1f", Base: "main", ConfirmedAt: payloadCreated.UnixMilli()}, session)
	secret := `{"type":"secret-request","request_id":"req-forms-1","state":"approved"}`
	wake := contracts.AgentSendEnvelope(session, "secret-request-req-forms-1", contracts.Message{Source: "envoy", Text: "secret request approved", Payload: &secret})
	wake.SourceEventID = "forms-broker-wake"
	notice := contracts.Envelope{
		Source: "envoy", SourceEventID: "forms-dropped-role-copy", Topic: contracts.LegacyAgentSubject(session),
		DedupeKey:      deadLetterKeyPrefix + payloadPrivRole + ".4",
		PayloadSummary: "Envoy dropped your message to role " + payloadPrivRole + ": no session took it.",
		Payload:        "Envoy dropped a message that you published to role " + payloadPrivRole + ".\nThe event ID of the message is forms-dropped-role-copy.",
	}
	mergeState, err := native.MergeStateSubject(formsOwner, formsRepo, formsPull, session)
	if err != nil {
		t.Fatal(err)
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
		newFormsCopy(t, mergeState, byWebhook, fixedIDs(conflict, "forms-merge-state"), nil),
		newFormsCopy(t, brokerWake, byListener, fixedIDs(wake, "forms-broker-wake"), native.BrokerWakeMessageID),
		newFormsCopy(t, noticeLane, byListener, fixedIDs(notice, "forms-notice"), native.NoticeKeptMessageID),
	}
}

// agentSubjectCopy is a Dispatch send to session on its agent subject, which the listener's send
// route stores, so as a listener's user.
func agentSubjectCopy(t *testing.T, session string) formsCopy {
	t.Helper()
	item := contracts.AgentSendEnvelope(session, "forms-agent", contracts.Message{Source: "dispatch", Text: "approved, go ahead"})
	item.SourceEventID = "forms-agent"
	return newFormsCopy(t, contracts.LegacyAgentSubject(session), byListener, fixedIDs(item, "forms-agent"), nil)
}

// issueOfProject is an event of formsProject's issue on its issue subject, which B follows through
// Dispatch's lane.
func issueOfProject(t *testing.T) formsCopy {
	t.Helper()
	item := envelopeOf(t, routed(t, issueEvent(formsProject, "comment.created", comment(formsProject+"-1", "A comment on the issue.")),
		contracts.DispatchIssueSubject(formsProject, formsProject+"-1", "comment.created"), "dispatch-issue"))
	return newFormsCopy(t, item.Topic, byDispatch, fixedIDs(item, "forms-issue-event"), nil)
}

// pullRequestEvent is GitHub's event of pull request number of owner/repo, opened, on its subject.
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

// followsOfB are B's registered topics: Dispatch's lane and formsPull's subjects as follows, and
// A's forms, literally and with a wildcard project, as interests.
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

// captureLanes adds both envoy lanes to the stream, as the deployed stream's own update will.
func captureLanes(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	addStreamSubject(t, js, native.BrokerWakePrefix+">")
	addStreamSubject(t, js, native.NoticePrefix+">")
}

// formsRelayRig is a relay rig on the server at url whose relays relay nothing until the run calls
// relays.setOwned(true) (newRelayRigUnowned), with newRelayRigPatient's receipt wait: the runs read
// exact frames.
func formsRelayRig(t *testing.T, url string) *relayRig {
	t.Helper()
	rig := newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = math.MaxInt64
	return rig
}

// formsRig is runs 2, 3b and 3c's listener: A registered following nothing and B following
// followsOfB, each answered by a stand-in of its host.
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

// requireOwnCopies fails the run unless session's host receives each of copies once, in the order
// they were stored at seqs, under its agent subject alone and with the bytes the stream stored,
// and returns the frames. A frame under another subject fails the run with t.Errorf, so run 2
// still records it under -update.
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

// requireEvents fails the run unless frames carry want's events, in that order.
func requireEvents(t *testing.T, who string, frames []relayedFrame, want ...formsCopy) {
	t.Helper()
	for i, frame := range frames {
		if frame.item.EventID != want[i].eventID {
			t.Fatalf("%s's frame %d is event %s on %s, want %s stored on %s", who, i, frame.item.EventID, frame.item.Topic, want[i].eventID, want[i].subject)
		}
	}
}

// storeMarker stores a message on session's agent subject, which its consumer always takes, after
// everything a run stored for the session: once the run has read its frames, the session's next
// frame must be the marker (sessionStandIn.noneBefore). Stored before the frames are read, a frame
// missing from them is met by the marker in its place, and the run fails at once.
func storeMarker(t *testing.T, rig *relayRig, session string) contracts.Envelope {
	t.Helper()
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	return marker
}

// filterOf is session's consumer's filter as the server holds it.
func filterOf(t *testing.T, rig *relayRig, session string) []string {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", session, err)
	}
	return info.Config.FilterSubjects
}

// formFrames is the fixture: the session the frames were relayed to and each frame.
type formFrames struct {
	Session string      `json:"session"`
	Frames  []formFrame `json:"frames"`
}

// formFrame is one frame as the session's host received it: each header, every one of which
// carries one value, and its body.
type formFrame struct {
	Headers map[string]string `json:"headers"`
	Data    string            `json:"data"`
}

// holdToFixture writes frames to formFramesFixture under -update, and otherwise fails the run
// unless the fixture holds the same frames, each header but formFramesVolatile and each body.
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

// Each per-session form reaches only the session it names, as that session's own message, on every
// client already deployed (check c-readers). Runs 5 and 5b are the listener-filter tests
// TestAPublishToALaneTheListenerOwnsIsRefused, TestTheEnvoyLanesAreFilteredAndNotCarried and
// TestStartListenerSubscriptionMigratesLegacyDurableConsumer, beside run 3b's read of A's consumer.
func TestEachPerSessionFormReachesOnlyTheSessionItNames(t *testing.T) {
	t.Parallel()

	// Run 2: A's host gets each copy once under its agent subject, the frames the client of the
	// release before the forms takes as A's own (formFramesFixture). B, whose consumer takes A's
	// copies through Dispatch's lane and its interests in A's forms, gets none of them, and still
	// gets an issue event of formsProject through its follow of Dispatch's lane and an event of
	// formsPull through its follow of that pull request. A shared listener that holds formsPrivate
	// private withholds and counts A's copy of formsPrivate, which A's token does not name; and an
	// edge listener serving A, whose token holds formsProject, passes A's copies of formsProject
	// and of no project and withholds the one of formsPrivate.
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

	// Run 3: a copy on Dispatch's form for A, stopped as a Legion agent, and one there whose
	// envelope topic is a role's, as Dispatch's keep-again forward stores it, are each handed to A's
	// daemon, which is how the listener wakes a Legion agent, as a copy on A's agent subject is.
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
		// The row A left when it stopped names this listener; no session entry stands for it.
		if _, err := harness.registry.Upsert(store.Interest{SessionID: formsA, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204"}, nil); err != nil {
			t.Fatalf("record the interest row A left: %v", err)
		}
		consumer := "listener-forms-" + id.New()
		subscription, err := startListenerSubscription(t.Context(), client, consumer, jetStreamDeliveryHandler(cfg))
		if err != nil {
			t.Fatalf("start the durable: %v", err)
		}
		t.Cleanup(func() { _ = subscription.Unsubscribe() })

		forward := envelopeOf(t, routed(t, issueEvent(formsProject, "comment.created", comment(formsProject+"-1", "Kept for the role.")),
			contracts.RoleSubject(formsProject, "forms-role"), "dispatch-forward"))
		copies := []formsCopy{
			agentSubjectCopy(t, formsA),
			dispatchFormCopy(t, formsProject, formsA),
			newFormsCopy(t, formSubject(t, formsProject, formsA), byDispatch, fixedIDs(forward, "forms-dispatch-forward"), nil),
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
			handed[handoff.TargetSession+"/"+envelopeOf(t, handoff.Envelope).EventID]++
		}
		want := map[string]int{}
		for _, c := range copies {
			want[formsA+"/"+c.eventID] = 1
		}
		if !reflect.DeepEqual(handed, want) {
			t.Errorf("A's daemon was handed %v, want each copy once: %v", handed, want)
		}
	})

	// Run 3b: on a stream that captures neither envoy lane, A's consumer names both, and every other
	// delivery of run 2 holds. Once the stream captures both, A gets the first copy stored on each,
	// with no new filter on its consumer.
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

	// Run 3c: an event of another pull request of formsRepo and one of formsPull of another
	// repository reach B, which follows formsPull's subjects alone, not at all; its own pull
	// request's event stored after them does.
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

	// Run 4: A's consumer as the release before the forms made it, filtering on A's agent subject
	// alone (its sessionFilterUnexpanded), while no listener of this build relays it. Copies on each
	// form are stored; once this build's listener relays, with no registration since, A takes each.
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

	// Run 6: A takes over B as its successor while B's copy on its agent subject and on each form is
	// unread: the successor hand-over carries each to A's agent subject once, in stream order, each
	// naming the subject it was stored on as its origin.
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
