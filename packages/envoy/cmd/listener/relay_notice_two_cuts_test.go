package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/controllerdeliverytest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	crossedNoticeMargin = 30
	crossedEpoch        = "1"
)

func crossedReferences(ids ...string) []map[string]string {
	references := make([]map[string]string, len(ids))
	for i, issue := range ids {
		project, _, _ := strings.Cut(issue, "-")
		references[i] = map[string]string{"kind": "issue", "id": issue, "project": project}
	}
	return references
}

func crossedEvent(t *testing.T, subject, title string, ids ...string) []byte {
	t.Helper()
	payload := map[string]any{"title": title}
	if len(ids) > 0 {
		payload["references_changed"] = crossedReferences(ids...)
	}
	return routineCopy(t, dispatchEventFrame(t, "PUB", "issue.updated", payload, subject, ""))
}

func alteredEvent(t *testing.T, data []byte, alter func(*contracts.Envelope)) []byte {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatal(err)
	}
	alter(&item)
	return []byte(payloadJSON(t, item))
}

func routineCopy(t *testing.T, data []byte) []byte {
	t.Helper()
	return alteredEvent(t, data, func(item *contracts.Envelope) { item.ControllerDelivery = contracts.ControllerDeliveryRoutine })
}

func crossedStored(subject string, data []byte) *natsgo.Msg {
	return &natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{bus.ControllerDeliveryEpochHeader: {crossedEpoch}}}
}

func serveCrossedEpoch(t *testing.T, relay *relayRig, session string) {
	t.Helper()
	ctx := testwait.Context(t)
	gate := controllerdeliverytest.New()
	if err := gate.Initialize(ctx, nil); err != nil {
		t.Fatal(err)
	}
	serveControllerAuthority(t, relay.harness.client, gate)
	authority, err := bus.Connect([]string{relay.url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(authority.Close)
	claims, err := serveEdgeControllerClaims(ctx, authority, relay.harness.registry, relay.harness.sessions, relay.harness.config.logger.Slog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = claims.Unsubscribe() })
	if err := authority.Conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if state, err := relay.harness.client.ControllerDeliveryState(ctx, session); err != nil || strconv.FormatUint(state.Epoch, 10) != crossedEpoch || state.Controller || state.Pending {
		t.Fatalf("UNKNOWN: %s's delivery state is %+v (%v), want an ordinary session at epoch %s", session, state, err, crossedEpoch)
	}
}

func statusCommentEvent(t *testing.T, subject, filler, issue string, ids ...string) []byte {
	t.Helper()
	body := "Dispatch moved this issue: " + filler + "\n- " + issue
	return alteredEvent(t, dispatchEventFrame(t, "PUB", "comment.created", map[string]any{
		"id": "c-1", "body": body, "author": map[string]string{"kind": "system", "id": contracts.DispatchStatusCommentActor},
		"references_changed": crossedReferences(ids...),
	}, subject, ""), func(item *contracts.Envelope) {
		item.PayloadSummary, item.ControllerDelivery = contracts.DispatchPayloadSummary("PUB-1", "comment.created", body), contracts.ControllerDeliveryRoutine
	})
}

func crossedCut(t *testing.T, session, subject string, data []byte, projects ...string) []byte {
	t.Helper()
	verdict := edgeFrameVerdict(&edgeRepositories{}, projects, storedScope(session, subject, data))
	if verdict.action != framePass {
		t.Fatalf("UNKNOWN: the event does not reach a reader of %v: %+v", projects, verdict)
	}
	return verdict.data(data)
}

func crossedHeader(subject, streamID string, seq uint64, projects ...string) natsgo.Header {
	header := ordinaryRelayHeader(subject, streamID, seq, projects...)
	header.Set(bus.ControllerDeliveryEpochHeader, crossedEpoch)
	return header
}

func ordinaryRelayHeader(subject, streamID string, seq uint64, projects ...string) natsgo.Header {
	header := bus.RelayFrameHeader(subject, seq, streamID, 1, time.Unix(0, 1), false, bus.RelayGapRetention)
	if len(projects) > 0 {
		header[bus.RelayHeaderProjects] = projects
	}
	return header
}

func headerSize(header natsgo.Header) int {
	return bus.MessageBytes(&natsgo.Msg{Header: header})
}

func requireNothingHidden(t *testing.T, shown []byte, hidden ...string) {
	t.Helper()
	for _, issue := range hidden {
		if bytes.Contains(shown, []byte(issue)) {
			t.Fatalf("the session got %s, which its registration or its socket's token hides: %s", issue, shown)
		}
	}
}

func requireProjectsStripped(t *testing.T, header map[string][]string) {
	t.Helper()
	for key := range header {
		if strings.EqualFold(key, bus.RelayHeaderProjects) {
			t.Errorf("the session's frame carries %s %q, want the socket to strip the relay's header", key, header[key])
		}
	}
}

func requireFullNotice(t *testing.T, shown []byte, header natsgo.Header, subject string, event []byte, seq uint64, streamID string, limit int) {
	t.Helper()
	notice, detail := decodeNotice(t, shown)
	frameSize := len(event) + headerSize(header)
	if detail.Size != len(event) || detail.FrameSize != int64(frameSize) {
		t.Errorf("the notice gives size %d and frame_size %d, want %d and %d, as for an event that never named what is hidden", detail.Size, detail.FrameSize, len(event), frameSize)
	}
	noticeID := id.Keyed("too_large\x00" + streamID + "\x00" + strconv.FormatUint(seq, 10))
	want := payloadJSON(t, contracts.Envelope{
		EventID: noticeID, Source: "envoy", SourceEventID: "dispatch-41", Topic: subject, DedupeKey: "envoy.too_large." + noticeID, IssuedAt: notice.IssuedAt,
		PayloadSummary: fmt.Sprintf("a message too large to deliver: dispatch-41 on %s, %d bytes", subject, len(event)),
		Payload: fmt.Sprintf(`{"reason":"too_large","event_id":"dispatch-41","original_topic":%q,"stream_seq":%d,"size":%d,"frame_size":%d,"max_payload":%d,"source":"dispatch","payload_summary":"issue.updated"}`,
			subject, seq, len(event), frameSize, limit),
		TraceID: "dispatch-41", ControllerDelivery: contracts.ControllerDeliveryRoutine,
	})
	if string(shown) != want {
		t.Errorf("the notice is %s, want the full one: %s", shown, want)
	}
}

type crossedNoticeRig struct {
	session    string
	registered []string
	relay      *relayRig
	edge       *edgeRig
	socket     *relaySocketRig
	client     *relaySocketClient
	relayed    *natsgo.Subscription
}

func newCrossedNoticeRig(t *testing.T, url string, limit int64, session string, registered, admitted []string, configure ...func(*sessionRelays)) *crossedNoticeRig {
	t.Helper()
	projects := []string{"ALT", "MID", "PUB"}
	grant, err := newEdgeGrant("test-machine", projects, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	capped := []bus.ConnectOption{bus.WithMaxPayloadCap(limit)}
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, capped),
		url, relayPauseFirst, relayPauseMax, grant)
	serveCrossedEpoch(t, relay, session)
	edge := newEdgeRigServingOn(t, projects, relay, append(configure, shortenEdgeNakLadder)...)
	socket := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, connectOptions: capped})
	token := "socket-token-of-" + session
	socket.broker.Says(token, relaySocketAnswer(session, socket.caller.JKT(), time.Hour, admitted...))
	client := socket.openWith(t, session, token)
	client.subscribeOwn(session)
	watch := testnats.Connect(t, url)
	t.Cleanup(watch.Close)
	relayed, err := watch.SubscribeSync(bus.DeliverSubject(session))
	if err != nil {
		t.Fatalf("watch the relay subject of %s: %v", session, err)
	}
	if err := watch.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of %s: %v", session, err)
	}
	return &crossedNoticeRig{session: session, registered: registered, relay: relay, edge: edge, socket: socket, client: client, relayed: relayed}
}

func (rig *crossedNoticeRig) register(t *testing.T) {
	t.Helper()
	requireStatus(t, rig.edge.subscribe(t, rig.edge.personToken(rig.session, rig.registered...), rig.session), http.StatusOK, "register the session with the relay's projects")
}

func (rig *crossedNoticeRig) store(t *testing.T, data []byte) uint64 {
	t.Helper()
	ack, err := rig.relay.harness.client.JS().PublishMsg(crossedStored(contracts.LegacyAgentSubject(rig.session), data))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func TestAnOversizedEventIsCutForItsRegistrationAndForItsSocketsToken(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	registered, admitted := []string{"ALT", "PUB"}, []string{"MID", "PUB"}
	for _, row := range []struct {
		name string
		ids  []string
		fits bool
	}{
		{"both cut and the event fits then", []string{"MID-1", "ALT-1", "ALT-2"}, true},
		{"both cut and the event is still too large", []string{"MID-1", "ALT-1", "ALT-2"}, false},
		{"only the registration cuts", []string{"MID-1"}, false},
		{"only the token cuts", []string{"ALT-1"}, true},
		{"nothing is cut", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_notice_crossed_scopes"
			window := newNoticeAckWindow(t)
			rig := newCrossedNoticeRig(t, testnats.URL(t), limit, session, registered, admitted, window.configure)
			rig.register(t)
			window.require(t, rig.relay.consumers, session)
			subject, streamID := contracts.LegacyAgentSubject(session), rig.relay.streamID(t)
			title := bandText(t, func(title string) int {
				size := headerSize(crossedHeader(subject, streamID, 1))
				if row.fits {
					return size + len(crossedCut(t, session, subject, crossedEvent(t, subject, title, row.ids...), registered...))
				}
				return size + len(crossedEvent(t, subject, title))
			}, limit+crossedNoticeMargin)
			want := crossedEvent(t, subject, title)
			seq := rig.store(t, crossedEvent(t, subject, title, row.ids...))

			relayed := nextRelayed(t, rig.relayed)
			if !relayNoticeClaimed(relayed.Data) || bus.MessageBytes(relayed) > limit {
				t.Fatalf("UNKNOWN: the relay sent %d bytes, %.300s; want its notice within %d", bus.MessageBytes(relayed), relayed.Data, limit)
			}
			if named := relayed.Header[bus.RelayHeaderProjects]; !slices.Equal(named, []string{"ALT PUB"}) {
				t.Errorf("the relay names %s %q, want the registration's projects whether or not it cut something", bus.RelayHeaderProjects, named)
			}
			frame := rig.client.next(listenerWaitBound(t))
			shown := frame.data(t)
			requireNothingHidden(t, shown, row.ids...)
			requireProjectsStripped(t, frame.Headers)
			if row.fits {
				if !bytes.Equal(shown, want) {
					t.Fatalf("the session got %s, want the event that never named what is hidden: %s", shown, want)
				}
			} else {
				requireFullNotice(t, shown, frame.Headers, subject, want, seq, streamID, limit)
			}
			answer(rig.client, frame)
			requireFenceNext(t, rig.relay, rig.client, session, seq)
		})
	}
}

// A pause probe's notice names the projects that the registration holds at the probe, not those that
// the frame's first copy was judged by. Control: a probe that leaves the frame's projects as they were.
func TestAProbesNoticeNamesTheProjectsOfTheRegistrationAtTheProbe(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	const session = "ses_notice_probe_projects"
	fake := clocktest.New(time.Unix(0, 0))
	window := newNoticeAckWindow(t)
	rig := newCrossedNoticeRig(t, testnats.URL(t), limit, session, []string{"ALT", "PUB"}, []string{"PUB"}, window.configure,
		func(relays *sessionRelays) { relays.clock = fake })
	rig.register(t)
	window.require(t, rig.relay.consumers, session)
	rig.store(t, crossedEvent(t, contracts.LegacyAgentSubject(session), strings.Repeat("t", limit)))
	next := func(copied, projects string) *natsgo.Msg {
		t.Helper()
		relayed := nextRelayed(t, rig.relayed)
		if named := relayed.Header[bus.RelayHeaderProjects]; !relayNoticeClaimed(relayed.Data) || !slices.Equal(named, []string{projects}) {
			t.Fatalf("%s names %s %q in %.300s, want a notice that names %q", copied, bus.RelayHeaderProjects, named, relayed.Data, projects)
		}
		return relayed
	}
	first := next("the first copy", "ALT PUB")

	expireReceiptWait(t, fake)
	fake.AwaitArmedAt(t, "the paused relay's first probe", fake.Now().Add(relayPauseFirst))
	requireStatus(t, rig.edge.subscribe(t, rig.edge.namedToken(session, "PUB"), session), http.StatusOK, "register the session again with a token of fewer projects")
	if probe := next("the probe's copy", "PUB"); probe.Reply != first.Reply {
		t.Fatalf("UNKNOWN: the second notice answers on %s and the first on %s, want one subject, since a probe sends its frame again", probe.Reply, first.Reply)
	}
}

type claimedNoticeRig struct {
	client   *bus.Client
	streamID string
	socket   *relaySocket
	limit    int
}

func newClaimedNoticeRig(t *testing.T, limit int, session string, admitted ...string) *claimedNoticeRig {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithMaxPayloadCap(int64(limit)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	return &claimedNoticeRig{client: client, streamID: streamID, limit: limit, socket: &relaySocket{
		sockets: &relaySockets{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{})},
		session: session, admitted: ciphertoken.Caller{Projects: admitted}, repositories: &edgeRepositories{},
	}}
}

func (rig *claimedNoticeRig) store(t *testing.T, subject string, data []byte) uint64 {
	t.Helper()
	ack, err := rig.client.JS().PublishMsg(crossedStored(subject, data))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func (rig *claimedNoticeRig) message(subject string, seq uint64, event []byte, headerBytes int) tooLargeMessage {
	return newTooLargeMessage(bus.SessionMessage{StreamSeq: seq, Subject: subject, Data: event}, rig.streamID,
		int64(len(event)+headerBytes), int64(rig.limit), relayNoticeTestIssuedAt)
}

func (rig *claimedNoticeRig) fitted(t *testing.T, message tooLargeMessage, header natsgo.Header) []byte {
	t.Helper()
	notice, _, err := message.fitting(int64(rig.limit - headerSize(header)))
	if err != nil {
		t.Fatal(err)
	}
	return notice
}

func (rig *claimedNoticeRig) notice(t *testing.T, subject string, seq uint64, event []byte, header natsgo.Header) []byte {
	t.Helper()
	return rig.fitted(t, rig.message(subject, seq, event, headerSize(header)), header)
}

func TestASocketHoldsANoticeWhoseProjectsItCannotConfirm(t *testing.T) {
	t.Parallel()
	const limit, session = 4 << 10, "ses_notice_unconfirmed"
	rig := newClaimedNoticeRig(t, limit, session, "MID", "PUB")
	subject := contracts.LegacyAgentSubject(session)
	ids := []string{"MID-1", "ALT-1", "ALT-2"}
	title := bandText(t, func(title string) int {
		return headerSize(crossedHeader(subject, rig.streamID, 1)) + len(crossedCut(t, session, subject, crossedEvent(t, subject, title, ids...), "ALT", "PUB"))
	}, limit+crossedNoticeMargin)
	data := crossedEvent(t, subject, title, ids...)
	seq := rig.store(t, subject, data)
	relayCut := crossedCut(t, session, subject, data, "ALT", "PUB")
	named := func(values ...string) natsgo.Header { return crossedHeader(subject, rig.streamID, seq, values...) }
	respelt := func(header natsgo.Header) natsgo.Header {
		header["envoy-projects"] = []string{"ALT PUB"}
		return header
	}
	built := func(header natsgo.Header) []byte { return rig.notice(t, subject, seq, relayCut, header) }
	for _, row := range []struct {
		name   string
		header natsgo.Header
		data   []byte
		reason string
	}{
		{"the registration's projects", named("ALT PUB"), built(named("ALT PUB")), ""},
		{"named twice", named("ALT PUB", "ALT PUB"), built(named("ALT PUB", "ALT PUB")), withheldNoticeUnread},
		{"named twice with other projects", named("ALT PUB", "MID PUB"), built(named("ALT PUB", "MID PUB")), withheldNoticeUnread},
		{"named in another case", respelt(named()), built(respelt(named())), withheldNoticeUnread},
		{"named in its own case and another", respelt(named("ALT PUB")), built(respelt(named("ALT PUB"))), withheldNoticeUnread},
		{"empty", named(""), built(named("")), withheldNoticeUnread},
		{"no project keys", named("alt pub"), built(named("alt pub")), withheldNoticeUnread},
		{"in another order than the relay writes", named("PUB ALT"), built(named("PUB ALT")), withheldNoticeUnread},
		{"one project twice", named("ALT ALT PUB"), built(named("ALT ALT PUB")), withheldNoticeUnread},
		{"between commas", named("ALT,PUB"), built(named("ALT,PUB")), withheldNoticeUnread},
		{"other projects than the notice was built for", named("MID PUB"), built(named("MID PUB")), withheldNoticeNotCanonical},
		{"projects that nothing is cut for", named("ALT MID PUB"), built(named("ALT MID PUB")), withheldNoticeNotCanonical},
		{"none, on a notice of another cut than the token's", named(), built(named()), withheldNoticeNotCanonical},
		{"projects whose line the notice does not count", named("ALT PUB"), rig.fitted(t, rig.message(subject, seq, relayCut, headerSize(named())), named("ALT PUB")), withheldNoticeNotCanonical},
	} {
		t.Run(row.name, func(t *testing.T) {
			verdict, err := rig.socket.frameVerdict(subject, &natsgo.Msg{Header: row.header, Data: row.data})
			if row.reason != "" {
				if verdict.action != frameHold || verdict.reason != row.reason || verdict.projected != nil || err == nil {
					t.Fatalf("the socket's verdict is %+v (%v), want a hold for %s that shows nothing", verdict, err, row.reason)
				}
				return
			}
			if want := crossedEvent(t, subject, title); err != nil || verdict.action != framePass || !bytes.Equal(verdict.data(row.data), want) {
				t.Fatalf("the socket's verdict is %+v (%v) and shows %s, want the event cut twice: %s", verdict, err, verdict.data(row.data), want)
			}
		})
	}
}

func TestASocketMeasuresARecoveredEventWithoutTheProjectsLine(t *testing.T) {
	t.Parallel()
	const limit, session = 4 << 10, "ses_notice_recovered_size"
	rig := newClaimedNoticeRig(t, limit, session, "MID", "PUB")
	subject := contracts.LegacyAgentSubject(session)
	for past, name := range []string{"an event whose frame takes the whole max payload", "an event whose frame is one byte past it"} {
		t.Run(name, func(t *testing.T) {
			probe := rig.store(t, subject, []byte("{}"))
			title := bandText(t, func(title string) int {
				return headerSize(crossedHeader(subject, rig.streamID, probe+1)) + len(crossedEvent(t, subject, title))
			}, limit+past)
			data, want := crossedEvent(t, subject, title, "MID-1", "ALT-1"), crossedEvent(t, subject, title)
			seq := rig.store(t, subject, data)
			if seq != probe+1 {
				t.Fatalf("UNKNOWN: the event is at %d, want %d, whose header the title was solved for", seq, probe+1)
			}
			plain, sent := crossedHeader(subject, rig.streamID, seq), crossedHeader(subject, rig.streamID, seq, "ALT PUB")
			notice := rig.notice(t, subject, seq, crossedCut(t, session, subject, data, "ALT", "PUB"), sent)
			verdict, err := rig.socket.noticeVerdict(&natsgo.Msg{Header: sent, Data: notice}, subject)
			if err != nil || verdict.action != framePass {
				t.Fatalf("the socket's verdict is %+v (%v), want a pass", verdict, err)
			}
			if past == 1 {
				want = rig.notice(t, subject, seq, want, plain)
			}
			if got := verdict.data(notice); !bytes.Equal(got, want) {
				t.Fatalf("the session gets %s, want what a relay sends of an event that never named what is hidden: %s", got, want)
			}
		})
	}
}

func TestARebuiltNoticeKeepsWhetherTheRelaysNoticeNamesTheHolderEpoch(t *testing.T) {
	t.Parallel()
	const limit, session, epoch = 4 << 10, "ses_notice_rebuilt_epoch", 7
	rig := newClaimedNoticeRig(t, limit, session, "MID", "PUB")
	subject := contracts.LegacyAgentSubject(session)
	event := func(ids ...string) []byte {
		return alteredEvent(t, crossedEvent(t, subject, strings.Repeat("t", limit), ids...), func(item *contracts.Envelope) { item.HolderEpoch = new(int64(epoch)) })
	}
	data := event("MID-1", "ALT-1")
	seq := rig.store(t, subject, data)
	plain, sent := crossedHeader(subject, rig.streamID, seq), crossedHeader(subject, rig.streamID, seq, "ALT PUB")
	for epochless, name := range map[bool]string{false: "a notice that names it", true: "a notice for an older edge, without it"} {
		t.Run(name, func(t *testing.T) {
			form := func(event []byte, header natsgo.Header) []byte {
				t.Helper()
				message := rig.message(subject, seq, event, headerSize(header))
				if epochless {
					message = message.beforeHolderEpoch()
				}
				return rig.fitted(t, message, header)
			}
			notice := form(crossedCut(t, session, subject, data, "ALT", "PUB"), sent)
			verdict, err := rig.socket.noticeVerdict(&natsgo.Msg{Header: sent, Data: notice}, subject)
			if err != nil || verdict.action != framePass {
				t.Fatalf("the socket's verdict is %+v (%v), want a pass", verdict, err)
			}
			got := verdict.data(notice)
			if item, _ := decodeNotice(t, got); (item.HolderEpoch == nil) != epochless {
				t.Errorf("the session's notice names holder epoch %v, want one: %t", item.HolderEpoch, !epochless)
			}
			if want := form(event(), plain); !bytes.Equal(got, want) {
				t.Errorf("the session gets %s, want the relay's own form and time of the doubly cut event: %s", got, want)
			}
		})
	}
}

func TestANoticeThatOnlyTheProjectsLineLeavesBareIsRebuiltFull(t *testing.T) {
	t.Parallel()
	const limit, session = 4 << 10, "ses_notice_bare_for_projects"
	rig := newClaimedNoticeRig(t, limit, session, "PUB")
	subject := contracts.LegacyAgentSubject(session)
	data := alteredEvent(t, crossedEvent(t, subject, strings.Repeat("t", limit)), func(item *contracts.Envelope) { item.PayloadSummary = strings.Repeat("s", relayNoticeFieldRunes) })
	seq := rig.store(t, subject, data)
	padded := func(padding int, projects ...string) natsgo.Header {
		header := crossedHeader(subject, rig.streamID, seq, projects...)
		header["Envoy-Test-Padding"] = []string{strings.Repeat("h", padding)}
		return header
	}
	full := func(header natsgo.Header) []byte {
		t.Helper()
		form, err := rig.message(subject, seq, data, headerSize(header)).fullNotice()
		if err != nil {
			t.Fatal(err)
		}
		return form.data
	}
	padding := 1 + limit - headerSize(padded(1)) - len(full(padded(1)))
	plain, sent := padded(padding), padded(padding, "ALT PUB")
	notice := rig.notice(t, subject, seq, data, sent)
	if _, detail := decodeNotice(t, notice); detail.EventID != "" || limit-headerSize(plain) != len(full(plain)) {
		t.Fatalf("UNKNOWN: the notice names event %q where a frame without the projects leaves %d bytes for a full one of %d, want a bare one that only their line forces", detail.EventID, limit-headerSize(plain), len(full(plain)))
	}
	verdict, err := rig.socket.noticeVerdict(&natsgo.Msg{Header: sent, Data: notice}, subject)
	if err != nil || verdict.action != framePass || !bytes.Equal(verdict.data(notice), full(plain)) {
		t.Fatalf("the socket's verdict is %+v (%v) and shows %s, want the full notice that the frame has without the projects: %s", verdict, err, verdict.data(notice), full(plain))
	}
}

func TestASocketNeverRebuildsAnEventFromAnOlderRelaysNotice(t *testing.T) {
	t.Parallel()
	const limit, session = 4 << 10, "ses_notice_older_relay"
	issueUpdate := func(ids ...string) func(*testing.T, string, string) []byte {
		return func(t *testing.T, subject, filler string) []byte { return crossedEvent(t, subject, filler, ids...) }
	}
	statusComment := func(ids ...string) func(*testing.T, string, string) []byte {
		return func(t *testing.T, subject, filler string) []byte {
			return statusCommentEvent(t, subject, filler, "MID-1234", ids...)
		}
	}
	for _, row := range []struct {
		name   string
		event  func(t *testing.T, subject, filler string) []byte
		held   bool
		stored bool
	}{
		{"its cut has the length of the token's cut", issueUpdate("MID-1", "ALT-1"), false, false},
		{"its cut has another length than the token's cut", issueUpdate("MID-1", "ALT-1", "ALT-2"), true, false},
		{"its cut keeps the stored length and the token cuts more", statusComment("ALT-1"), true, true},
		{"its cut keeps the stored length and the token cuts nothing", statusComment(), false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newClaimedNoticeRig(t, limit, session, "MID", "PUB")
			subject := contracts.LegacyAgentSubject(session)
			data := row.event(t, subject, bandText(t, func(filler string) int {
				return headerSize(crossedHeader(subject, rig.streamID, 1)) + len(crossedCut(t, session, subject, row.event(t, subject, filler), "ALT", "PUB"))
			}, limit+crossedNoticeMargin))
			seq := rig.store(t, subject, data)
			header := crossedHeader(subject, rig.streamID, seq)
			relayCut := crossedCut(t, session, subject, data, "ALT", "PUB")
			notice := rig.notice(t, subject, seq, relayCut, header)
			if bytes.Equal(relayCut, data) || bytes.Equal(notice, rig.notice(t, subject, seq, data, header)) != row.stored {
				t.Fatalf("UNKNOWN: the older relay's cut leaves %d of %d bytes and its notice is %s; is it the stored event's own notice: want %t", len(relayCut), len(data), notice, row.stored)
			}
			verdict, err := rig.socket.noticeVerdict(&natsgo.Msg{Header: header, Data: notice}, subject)
			requireNothingHidden(t, verdict.data(notice), "MID-1", "ALT-1")
			switch {
			case row.held:
				if verdict.action != frameHold || verdict.reason != withheldNoticeNotCanonical || verdict.projected != nil || err == nil {
					t.Fatalf("the socket's verdict is %+v (%v), want a hold that shows nothing", verdict, err)
				}
			case err != nil || verdict.action != framePass || !bytes.Equal(verdict.data(notice), notice):
				t.Fatalf("the socket's verdict is %+v (%v) and shows %s, want the older relay's notice as it came: %s", verdict, err, verdict.data(notice), notice)
			}
		})
	}
}

type recoveredNoticeRig struct {
	*claimedNoticeRig
	url, session, subject, reply string
	seq                          uint64
	relayCut, event              []byte
}

func newRecoveredNoticeRig(t *testing.T) *recoveredNoticeRig {
	t.Helper()
	const limit, session = 4 << 10, "ses_notice_budget"
	rig := newClaimedNoticeRig(t, limit, session, "MID", "PUB")
	subject := contracts.LegacyAgentSubject(session)
	ids := []string{"MID-1", "ALT-1", "ALT-2"}
	title := bandText(t, func(title string) int {
		return headerSize(crossedHeader(subject, rig.streamID, 1)) + len(crossedCut(t, session, subject, crossedEvent(t, subject, title, ids...), "ALT", "PUB"))
	}, limit+crossedNoticeMargin)
	data := crossedEvent(t, subject, title, ids...)
	return &recoveredNoticeRig{claimedNoticeRig: rig, url: testnats.URL(t), session: session, subject: subject, reply: relayFrameReceipt(session),
		seq: rig.store(t, subject, data), relayCut: crossedCut(t, session, subject, data, "ALT", "PUB"), event: crossedEvent(t, subject, title)}
}

func (rig *recoveredNoticeRig) header(projects ...string) natsgo.Header {
	return crossedHeader(rig.subject, rig.streamID, rig.seq, projects...)
}

func (rig *recoveredNoticeRig) ordinaryHeader(projects ...string) natsgo.Header {
	return ordinaryRelayHeader(rig.subject, rig.streamID, rig.seq, projects...)
}

func (rig *recoveredNoticeRig) frame(header natsgo.Header, data []byte) *natsgo.Msg {
	return &natsgo.Msg{Subject: bus.DeliverSubject(rig.session), Reply: rig.reply, Header: header, Data: data}
}

func (rig *recoveredNoticeRig) noticeFrame(t *testing.T, projects string) *natsgo.Msg {
	t.Helper()
	header := rig.header(projects)
	return rig.frame(header, rig.notice(t, rig.subject, rig.seq, rig.relayCut, header))
}

func (rig *recoveredNoticeRig) eventFrame() *natsgo.Msg {
	return rig.frame(rig.header(), rig.event)
}

func (rig *recoveredNoticeRig) openSocket(t *testing.T, config relaySocketRigConfig) (*relaySocketClient, *relaySocket) {
	t.Helper()
	config.checkEvery, config.connectOptions = time.Hour, []bus.ConnectOption{bus.WithMaxPayloadCap(int64(rig.limit))}
	replica := newRelaySocketReplica(t, rig.url, config)
	const token = "notice-budget-token"
	replica.broker.Says(token, relaySocketAnswer(rig.session, replica.caller.JKT(), time.Hour, "MID", "PUB"))
	client := replica.openWith(t, rig.session, token)
	client.subscribeOwn(rig.session)
	return client, replica.openSocket(t, rig.session)
}

func rawHeaderBlock(header natsgo.Header) []byte {
	block := []byte("NATS/1.0\r\n")
	for key, values := range header {
		for _, value := range values {
			block = append(block, key+": "+value+"\r\n"...)
		}
	}
	return append(block, "\r\n"...)
}

func (rig *recoveredNoticeRig) publish(t *testing.T, sent *natsgo.Msg) {
	t.Helper()
	rawHeaderPublish(t, rig.url, sent.Subject+" "+sent.Reply, rawHeaderBlock(sent.Header), sent.Data)
}

type queueCharge struct{ socket, caller, replica int64 }

func (socket *relaySocket) charge() (int, queueCharge) {
	frames, bytes := socket.held()
	return frames, queueCharge{int64(bytes), socket.caller.buffered.Load(), socket.sockets.buffered.Load()}
}

func (rig *recoveredNoticeRig) charged(t *testing.T, client *relaySocketClient, socket *relaySocket, sent *natsgo.Msg) (queueCharge, *natsgo.Msg) {
	t.Helper()
	socket.writeMu.Lock()
	release := sync.OnceFunc(socket.writeMu.Unlock)
	t.Cleanup(release)
	rig.publish(t, sent)
	charge := testwait.Until(t, "the socket to hold the frame for its client", func() (queueCharge, bool) {
		frames, charge := socket.charge()
		return charge, frames == 1
	})
	release()
	frame := client.next(listenerWaitBound(t))
	testwait.Until(t, "the socket, its caller and the replica to count no bytes once the frame is written", func() (queueCharge, bool) {
		_, left := socket.charge()
		return left, left == queueCharge{}
	})
	return charge, &natsgo.Msg{Subject: frame.Subject, Reply: frame.Reply, Header: frame.Headers, Data: frame.data(t)}
}

func TestASocketCountsAFrameAtTheLargerOfWhatItsSessionGetsAndWhatWasReceived(t *testing.T) {
	t.Parallel()
	rig := newRecoveredNoticeRig(t)
	client, socket := rig.openSocket(t, relaySocketRigConfig{})
	scoped := rig.ordinaryHeader()
	bus.MarkRelayScope(scoped, native.NoticePrefix+"PUB."+rig.session)
	ordinary := marshalListenerEnvelope(t, listenerTestEnvelope(rig.subject, "notice-budget-ordinary"))
	event, shown := rig.eventFrame(), rig.frame(rig.ordinaryHeader(), ordinary)
	withScope, withProjects := rig.frame(scoped, ordinary), rig.frame(rig.ordinaryHeader(strings.Repeat("P", 768<<10)), ordinary)
	for _, row := range []struct {
		name                 string
		sent, shown, counted *natsgo.Msg
	}{
		{"a notice recovered as its larger event", rig.noticeFrame(t, "ALT PUB"), event, event},
		{"an ordinary frame whose scope subject the socket takes off", withScope, shown, withScope},
		{"an ordinary frame whose long list of projects the socket takes off", withProjects, shown, withProjects},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.sent.Size() == row.shown.Size() {
				t.Fatalf("UNKNOWN: the frame takes %d bytes both as the relay sends it and as the session gets it, so its count does not show which was measured", row.sent.Size())
			}
			charge, got := rig.charged(t, client, socket, row.sent)
			if !got.Equal(row.shown) {
				t.Fatalf("the session got %s under %v, want %s under %v", got.Data, got.Header, row.shown.Data, row.shown.Header)
			}
			if size := int64(row.counted.Size()); charge != (queueCharge{size, size, size}) {
				t.Fatalf("the held frame counted %+v bytes, want %d, the larger of the %d that the session gets and the %d that the socket received", charge, size, got.Size(), row.sent.Size())
			}
		})
	}
}

func TestARecoveredEventCountsAlikeWhateverProjectsItsNoticeNames(t *testing.T) {
	t.Parallel()
	rig := newRecoveredNoticeRig(t)
	client, socket := rig.openSocket(t, relaySocketRigConfig{})
	short, long := rig.noticeFrame(t, "ALT PUB"), rig.noticeFrame(t, "ALT EXTRA PUB SPARE")
	if short.Size() == long.Size() {
		t.Fatalf("UNKNOWN: both notices take %d bytes, want the longer list to take more", short.Size())
	}
	shortCharge, shortShown := rig.charged(t, client, socket, short)
	longCharge, longShown := rig.charged(t, client, socket, long)
	if !shortShown.Equal(longShown) {
		t.Fatalf("the session got %s under %v for the short list and %s under %v for the long one, want the same frame", shortShown.Data, shortShown.Header, longShown.Data, longShown.Header)
	}
	if shortCharge != longCharge {
		t.Fatalf("one frame counted %+v bytes for the short list and %+v for the long one, want the same", shortCharge, longCharge)
	}
}

func TestARecoveredEventPastABudgetClosesItsSocketSlowConsumer(t *testing.T) {
	t.Parallel()
	rig := newRecoveredNoticeRig(t)
	sent, size := rig.noticeFrame(t, "ALT PUB"), rig.eventFrame().Size()
	if sent.Size() >= size {
		t.Fatalf("UNKNOWN: the notice takes %d bytes, want fewer than its event's %d", sent.Size(), size)
	}
	rig.requireBudgetRefusal(t, sent, size)
}

func (rig *recoveredNoticeRig) requireBudgetRefusal(t *testing.T, sent *natsgo.Msg, size int) {
	t.Helper()
	budget := size - 1
	for _, row := range []struct {
		name   string
		config relaySocketRigConfig
	}{
		{"the socket's", relaySocketRigConfig{pendingMsgs: relaySocketPendingMsgs, pendingBytes: budget}},
		{"its caller's", relaySocketRigConfig{callerBudget: int64(budget)}},
		{"the replica's", relaySocketRigConfig{budget: int64(budget)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, socket := rig.openSocket(t, row.config)
			rig.publish(t, sent)
			if code, reason := client.closeCode(listenerWaitBound(t)); code != websocket.CloseTryAgainLater || reason != relaySocketReasonSlowConsumer {
				t.Fatalf("the socket closed %d %q, want %d %q for a frame of %d bytes past the budget of %d", code, reason, websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer, size, budget)
			}
			if frames, left := socket.charge(); frames != 0 || left != (queueCharge{}) {
				t.Fatalf("the closed socket holds %d frames and counts %+v bytes, want none", frames, left)
			}
		})
	}
}

func TestASocketCountsEveryRawHeaderByte(t *testing.T) {
	t.Parallel()
	rig := newRecoveredNoticeRig(t)
	data := marshalListenerEnvelope(t, listenerTestEnvelope(rig.subject, "notice-budget-raw-header"))
	for _, row := range []struct {
		name, key string
		values    []string
	}{
		{"an invalid key and both values", "Envoy Test", []string{strings.Repeat("v", 1<<10), "second"}},
		{"a value with trailing padding", "Envoy-Test", []string{"v" + strings.Repeat(" ", 1<<10)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := rig.ordinaryHeader()
			header[row.key] = row.values
			sent := rig.frame(header, data)
			size := len(sent.Subject) + len(sent.Reply) + len(rawHeaderBlock(header)) + len(sent.Data)
			t.Run("the held frame", func(t *testing.T) {
				client, socket := rig.openSocket(t, relaySocketRigConfig{})
				charge, got := rig.charged(t, client, socket, sent)
				if !got.Equal(sent) {
					t.Fatalf("the session got %s under %v, want %s under %v", got.Data, got.Header, sent.Data, sent.Header)
				}
				if want := int64(size); charge != (queueCharge{want, want, want}) {
					t.Fatalf("the held frame counted %+v bytes, want all %d that the session gets, including every raw header byte", charge, want)
				}
			})
			t.Run("one byte past a budget", func(t *testing.T) {
				rig.requireBudgetRefusal(t, sent, size)
			})
		})
	}
}
