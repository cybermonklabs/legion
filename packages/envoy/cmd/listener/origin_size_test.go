package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/controllerdeliverytest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sizedCap       = 8 << 10
	sizedMargin    = 16
	sizedSender    = "ses_sized_sender"
	sizedHolder    = "ses_sized_holder"
	sizedPrincipal = "system:serviceaccount:dispatch:sized"
)

type sizedRig struct {
	harness listenerDeliveryHarness
	cfg     listenerDeliveryHandlerConfig
	writer  *bus.Client
}

func newSizedRig(t *testing.T, options ...bus.ConnectOption) *sizedRig {
	t.Helper()
	url := testnats.URL(t)
	client := setupPublishTestClientOn(t, url, append(options, bus.WithMaxPayloadCap(sizedCap))...)
	return newSizedRigWithClients(t, client, setupPublishTestClientOn(t, url, options...))
}

func newSizedRigWithClients(t *testing.T, client, writer *bus.Client, options ...store.OpenOption) *sizedRig {
	t.Helper()
	harness := newListenerDeliveryHarnessWith(t, client, options)
	harness.config.outcomes = newDeliveryOutcomes(harness.metrics)
	cfg := wireTestRoleForwarder(t, harness.config)
	cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
	return &sizedRig{harness: harness, cfg: cfg, writer: writer}
}

func provisionOriginSizeNoticeStream(t *testing.T, url string) {
	t.Helper()
	conn, err := natsgo.Connect(url)
	require.NoError(t, err)
	defer conn.Close()
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	_, err = js.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name:               bus.Stream,
		Subjects:           bus.StreamCarriedSubjects(),
		Storage:            jetstream.MemoryStorage,
		AllowAtomicPublish: true,
	})
	require.NoError(t, err)
}

func originSizeAdmissionOptions() []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithClock(clock.Real()),
		bus.WithPublishAcknowledgementClock(clock.Real()),
	}
}

func originSizeGateOnOptions() []bus.ConnectOption {
	return append(originSizeAdmissionOptions(), bus.WithEnvironment(func(key string) (string, bool) {
		if key == bus.ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))
}

var endedMessageSize = regexp.MustCompile(`a message of (\d+) bytes`)

func requireRefusedNoticeNamed(t *testing.T, line map[string]any, sender string) {
	t.Helper()
	messageID, _ := line["dead_letter_message_id"].(string)
	eventID, _ := line["event_id"].(string)
	size, _ := line["size_bytes"].(float64)
	errorText, _ := line["error"].(string)
	stated := endedMessageSize.FindStringSubmatch(errorText)
	if len(stated) != 2 {
		t.Fatalf("UNKNOWN: the ending's error %q states no message size to check size_bytes against", errorText)
	}
	want, err := strconv.ParseFloat(stated[1], 64)
	if err != nil {
		t.Fatal(err)
	}
	if line["source_session"] != sender || eventID == "" || messageID == "" || size != want {
		t.Errorf("the refused notice's line is %v, want source_session %s, an event_id, a dead_letter_message_id and size_bytes %v", line, sender, want)
	}
}

func newAdmittedSizedRig(t *testing.T, options ...bus.ConnectOption) *sizedRig {
	t.Helper()
	url := testnats.URL(t)
	provisionOriginSizeNoticeStream(t, url)
	options = append(originSizeAdmissionOptions(), options...)
	client := setupPublishTestClientOn(t, url, append(options, bus.WithMaxPayloadCap(sizedCap))...)
	rig := newSizedRigWithClients(t, client, setupPublishTestClientOn(t, url, options...))
	enableOriginSizeNoticeAdmission(t, &rig.cfg, rig.writer)
	rig.cfg = wireTestRoleForwarder(t, rig.cfg)
	return rig
}

func enableOriginSizeNoticeAdmission(t *testing.T, cfg *listenerDeliveryHandlerConfig, authority *bus.Client) *controllerdeliverytest.Authority {
	t.Helper()
	ctx := testwait.Context(t)
	gate := controllerdeliverytest.New()
	require.NoError(t, gate.Initialize(ctx, nil))
	serveControllerAuthority(t, authority, gate)
	cfg.controllerDeliveryGate = true
	return gate
}

func (r *sizedRig) store(t *testing.T, subject string, item contracts.Envelope, msgID, origin string) bus.StoredMessage {
	t.Helper()
	ack, err := r.writer.PublishStoredAckKeptFor(testwait.Context(t), subject, item, msgID, bus.ForwardKeep(origin, bus.Keep{}))
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.EventID, subject, err)
	}
	stored, err := r.writer.NextStoredMessage(testwait.Context(t), subject, ack.Sequence)
	if err != nil {
		t.Fatalf("read %s back from %s: %v", item.EventID, subject, err)
	}
	return stored
}

func (r *sizedRig) handOver(t *testing.T, role, previous, successor string) {
	t.Helper()
	handOverMail(t, r.harness.client, r.cfg, role, previous, successor)
}

func (r *sizedRig) handoverRecord(t *testing.T, role, previous, successor string) bus.StoredTakeoverRecord {
	t.Helper()
	ctx := testwait.Context(t)
	registerScoped(t, r.cfg.known, "person:ada@example.com", nil, previous, successor)
	subject := writeHandoverMailRecord(t, ctx, r.harness.client, r.cfg, role, previous, successor)
	return readTakeoverRecordOn(t, ctx, r.harness.client, role, subject)
}

func handOverMail(t *testing.T, client *bus.Client, cfg listenerDeliveryHandlerConfig, role, previous, successor string) {
	t.Helper()
	registerScoped(t, cfg.known, "person:ada@example.com", nil, previous, successor)
	passHandover(t, client, cfg, role, previous, successor)
}

func passHandover(t *testing.T, client *bus.Client, cfg listenerDeliveryHandlerConfig, role, previous, successor string) {
	t.Helper()
	subject := writeHandoverMailRecord(t, testwait.Context(t), client, cfg, role, previous, successor)
	runPassOfRecord(t, client, cfg, role, subject)
}

func writeHandoverMailRecord(t *testing.T, ctx context.Context, client *bus.Client, cfg listenerDeliveryHandlerConfig, role, previous, successor string) string {
	t.Helper()
	subject := bus.HandoverSubject(role, previous, successor)
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := client.WriteHandoverRecord(ctx, subject, record); err != nil {
		t.Fatalf("write %s's handover record: %v", previous, err)
	}
	return subject
}

func runPassOfRecord(t *testing.T, client *bus.Client, cfg listenerDeliveryHandlerConfig, role, subject string) {
	t.Helper()
	ctx := testwait.Context(t)
	stored := readTakeoverRecordOn(t, ctx, client, role, subject)
	if _, err := runTakeoverPass(ctx, cfg, stored); err != nil {
		t.Fatalf("the pass of %s: %v", subject, err)
	}
}

func readTakeoverRecordOn(t *testing.T, ctx context.Context, client *bus.Client, role, subject string) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := client.TakeoverRecords(ctx, role)
	if err != nil {
		t.Fatalf("read the records of %s: %v", role, err)
	}
	at := slices.IndexFunc(records, func(stored bus.StoredTakeoverRecord) bool { return stored.Subject == subject })
	if at < 0 {
		t.Fatalf("%s has no record on %s", role, subject)
	}
	return records[at]
}

var originCopyEnded = regexp.MustCompile(`envoy_origin_copies_too_large_total\{[^}]*\} [1-9]`)

type sizedSend func(t *testing.T, payload string) (on, eventID, origin string)

func rawCopy(t *testing.T, client *bus.Client, on, eventID string) *natsgo.RawStreamMsg {
	t.Helper()
	held := storedEnvelopes(t, client, on)
	if copies := copiesOf(held, eventID); copies != 1 {
		t.Fatalf("%s holds %d copies of %s, want one", on, copies, eventID)
	}
	at := slices.IndexFunc(held, func(stored storedEnvelope) bool { return stored.item.EventID == eventID })
	raw, err := client.JS().GetMsg(bus.Stream, held[at].seq)
	if err != nil {
		t.Fatalf("read the copy at %d on %s: %v", held[at].seq, on, err)
	}
	return raw
}

func sizedPayload(n int) string { return strings.Repeat("m", n) }

func laneSend(rig *sizedRig, role, on string) sizedSend {
	topic := contracts.RoleTopicPrefix + role
	return func(t *testing.T, payload string) (string, string, string) {
		item := listenerCopy(role, sizedSender, "a role message")
		item.Payload = payload
		coreNATSDeliveryHandler(rig.cfg)(&natsgo.Msg{Subject: topic, Data: marshalListenerEnvelope(t, item)})
		rig.cfg.roleForwards.settled(t)
		return on, item.EventID, topic
	}
}

func routeSend(rig *senderLimitRig, path, on, origin string, fields map[string]any, want int) sizedSend {
	return func(t *testing.T, payload string) (string, string, string) {
		t.Helper()
		sent := map[string]any{"message": payload, "idempotency_key": uuid.NewString()}
		for name, value := range fields {
			sent[name] = value
		}
		request := postJSON(path, messageJSON(t, sent, nil))
		request = request.WithContext(withVerifiedPrincipal(request.Context(), sizedPrincipal))
		answer := serveLimited(t, rig.mux, rig.harness.logs.String, request)
		if answer.status != want {
			t.Fatalf("%s answered a message of %d bytes %d %.300s, want %d", path, len(payload), answer.status, answer.raw, want)
		}
		return on, answer.EventID, origin
	}
}

func TestTheOriginHeaderAloneStopsNoCopy(t *testing.T) {
	t.Parallel()
	long := func(name string) string { return name + "-" + strings.Repeat("r", 180) }
	holder := contracts.LegacyAgentSubject(sizedHolder)
	held := func(t *testing.T, rig *sizedRig, role string) {
		claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
	}
	laneKeep := func(change func(*listenerDeliveryHandlerConfig)) func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
		return func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, role := newSizedRig(t), "ORIGIN.sized-lane-keep"
			change(&rig.cfg)
			return rig.harness, laneSend(rig, role, bus.KeptRoleSubject(role))
		}
	}
	routeForward := func(change func(*listenerDeliveryHandlerConfig)) func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
		return func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, role := newSizedRoutes(t), long("sized-route")
			change(rig.deps.delivery)
			claimRole(t, rig.deps, sizedHolder, role)
			topic := contracts.RoleTopicPrefix + role
			return rig.harness, routeSend(rig, publishRoute, holder, topic, roleFields(topic), http.StatusOK)
		}
	}
	drain := func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
		rig, role := newSizedRig(t), "ORIGIN.sized-drain"
		held(t, rig, role)
		topic := contracts.RoleTopicPrefix + role
		return rig.harness, func(t *testing.T, payload string) (string, string, string) {
			item := listenerCopy(role, sizedSender, "a kept message")
			item.Payload = payload
			rig.store(t, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role), topic)
			if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
				t.Fatalf("drain role %s's lane: %v", role, err)
			}
			return holder, item.EventID, topic
		}
	}
	takeover := func(change func(*listenerDeliveryHandlerConfig)) func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
		return func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, role, passes := newSizedRig(t), "ORIGIN.sized-pass", 0
			change(&rig.cfg)
			topic := contracts.RoleTopicPrefix + role
			held(t, rig, role)
			return rig.harness, func(t *testing.T, payload string) (string, string, string) {
				passes++
				previous := fmt.Sprintf("ses_sized_pass_%d", passes)
				item := listenerCopy(role, sizedSender, "a taken message")
				item.Payload = payload
				rig.store(t, contracts.LegacyAgentSubject(previous), item, item.DedupeKey, topic)
				rig.handOver(t, role, previous, sizedHolder)
				return bus.KeptRoleSubject(role), item.EventID, topic
			}
		}
	}
	handOver := func(change func(*listenerDeliveryHandlerConfig)) func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
		return func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, passes := newSizedRig(t), 0
			change(&rig.cfg)
			const role = "sized-hand"
			held(t, rig, role)
			return rig.harness, func(t *testing.T, payload string) (string, string, string) {
				passes++
				previous := fmt.Sprintf("ses_sized_hand_%d", passes)
				own := contracts.LegacyAgentSubject(previous)
				item := listenerTestEnvelope(own, "agent.sized."+id.New())
				item.Payload = payload
				rig.store(t, own, item, item.DedupeKey, own)
				rig.handOver(t, role, previous, sizedHolder)
				return holder, item.EventID, own
			}
		}
	}
	for _, row := range []struct {
		name, path string
		drops      int
		start      func(t *testing.T) (listenerDeliveryHarness, sizedSend)
	}{
		{"the role lane's forward", originCopyLane, 1, func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, role := newSizedRig(t), long("sized-lane")
			held(t, rig, role)
			return rig.harness, laneSend(rig, role, holder)
		}},
		{"the role lane's keep", originCopyKeep, 1, laneKeep(asWired)},
		{"the publish route's forward", originCopyRoute, 1, routeForward(asWired)},
		{"the publish route's keep", originCopyKeep, 1, func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, role := newSizedRoutes(t), "ORIGIN.sized-route-keep"
			topic := contracts.RoleTopicPrefix + role
			return rig.harness, routeSend(rig, publishRoute, bus.KeptRoleSubject(role), topic, roleFields(topic), http.StatusAccepted)
		}},
		{"the forward retry", originCopyRoute, 1, sizedRetry},
		{"the kept lane's drain", originCopyDrain, 1, drain},
		{"the takeover copy", originCopyTakeover, 1, takeover(asWired)},
		{"the successor hand-over", originCopyHandover, 1, handOver(asWired)},
		{"the relay's copy", originCopyRelay, 1, func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, role := newSizedRig(t), "ORIGIN.sized-relay"
			topic := contracts.RoleTopicPrefix + role
			return rig.harness, func(t *testing.T, payload string) (string, string, string) {
				item := listenerCopy(role, sizedSender, "a relayed message")
				item.Payload = payload
				stored := rig.store(t, holder, item, item.DedupeKey, topic)
				if _, err := relayCopyFrame(testwait.Context(t), rig.cfg, role, item, stored.Sequence, takenFrameKeep(stored.Keep, item, stored.Time)); err != nil {
					t.Fatalf("copy the relayed frame to the kept lane: %v", err)
				}
				return bus.KeptRoleSubject(role), item.EventID, topic
			}
		}},
		{"the role lane's keep, sent again while its first copy is in process", originCopyKeep, 1, laneKeep(inProcessTwice)},
		{"the takeover copy, sent again while its first copy is in process", originCopyTakeover, 1, takeover(inProcessTwice)},
		{"the successor hand-over, sent again while its first copy is in process", originCopyHandover, 1, handOver(inProcessTwice)},
		{"the publish route's forward, sent again after no answer", originCopyRoute, 1, routeForward(firstForwardUnanswered)},
		{"a late frame's copy", originCopyLate, 1, func(t *testing.T) (listenerDeliveryHarness, sizedSend) {
			rig, role := newSizedRig(t), "ORIGIN.sized-late"
			topic := contracts.RoleTopicPrefix + role
			return rig.harness, func(t *testing.T, payload string) (string, string, string) {
				item := listenerCopy(role, sizedSender, "a late message")
				item.Payload, item.IssuedAt = payload, time.Now().Add(-2*lateFrameAge).UnixMilli()
				stored := rig.store(t, holder, item, item.DedupeKey, topic)
				if withdrawn, err := lateFrameWithdrawn(testwait.Context(t), rig.cfg, item, stored, role); err != nil || withdrawn {
					t.Fatalf("the late frame is withdrawn %t (%v), want its copy stored", withdrawn, err)
				}
				return bus.KeptRoleSubject(role), item.EventID, topic
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, send := row.start(t)
			carries := func(what string, payload string, header bool) *natsgo.RawStreamMsg {
				t.Helper()
				on, eventID, origin := send(t, payload)
				raw := rawCopy(t, harness.client, on, eventID)
				var item contracts.Envelope
				if err := json.Unmarshal(raw.Data, &item); err != nil || item.Payload != payload {
					t.Fatalf("%s is stored with a payload of %d bytes (%v), want it whole at %d", what, len(item.Payload), err, len(payload))
				}
				if role, forward := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); forward && strings.HasPrefix(on, contracts.AgentTopicPrefix) {
					requireFrameEpoch(t, what, raw.Data, epochLeaderClaim(t, harness.registry, role).HolderEpoch())
				} else if item.HolderEpoch != nil {
					t.Fatalf("%s on %s names holder epoch %d, want none: only a role's forward to its holder names one", what, on, *item.HolderEpoch)
				}
				var want []string
				if header {
					want = []string{origin}
				}
				if got := raw.Header[originWire]; !slices.Equal(got, want) {
					t.Fatalf("%s, of %d bytes on %s, carries Envoy-Origin-Subject %q, want %q", what, storedBytes(raw.Header, raw.Data), on, got, want)
				}
				lines := linesIn(harness.logs.String(), originDroppedLine, map[string]any{"level": "WARN", "path": row.path, "source": item.Source, "event_id": eventID, "origin_subject": origin})
				drops := row.drops
				if header {
					drops = 0
				}
				if len(lines) != drops {
					t.Errorf("%s has %d WARN lines for a header left out, want %d", what, len(lines), drops)
				}
				series := `envoy_origin_headers_dropped_total{path="` + row.path + `",source="` + item.Source + `"}`
				if got := max(0, counterValue(t, metricsBody(t, harness), series)); !header && int(got) != drops {
					t.Errorf("%s: %s counts %d, want %d", what, series, got, drops)
				}
				return raw
			}
			const calibration = 300
			first := carries("the first message", sizedPayload(calibration), true)
			header := maps.Clone(first.Header)
			header.Del(bus.KeptKeyedHeader)
			most := sizedCap - storedBytes(header, nil) - (len(first.Data) - calibration)
			carries("the message just inside the limit", sizedPayload(most-sizedMargin), true)
			carries("the message that only its header takes past the limit", sizedPayload(most+sizedMargin), false)
			carries("the message behind it", sizedPayload(calibration), true)
			if ended := originCopyEnded.FindString(metricsBody(t, harness)); ended != "" {
				t.Errorf("a copy ended for its size, want none: %s", ended)
			}
			if letters := sentTo(t, harness.client, sizedSender); len(letters) != 0 {
				t.Errorf("the sender got %+v, want nothing", letters)
			}
		})
	}
}

func asWired(*listenerDeliveryHandlerConfig) {}

func TestAWithdrawalMarkThatLosesItsOriginIsCounted(t *testing.T) {
	t.Parallel()
	const role, holder, calibration = "ORIGIN.sized-mark", "ses_sized_mark", 300
	rig := newSizedRig(t)
	topic := contracts.RoleTopicPrefix + role
	marked := func(seq uint64, length int) (*natsgo.RawStreamMsg, contracts.Envelope) {
		t.Helper()
		item := listenerCopy(role, sizedSender, strings.Repeat("m", length))
		withdrawn, err := withdrawLateForward(testwait.Context(t), rig.cfg, role, holder, item, seq, bus.ForwardKeep(topic, bus.Keep{}))
		if err != nil || !withdrawn {
			t.Fatalf("the withdrawal of a forward with a summary of %d bytes: withdrawn %t, %v", length, withdrawn, err)
		}
		return rawCopy(t, rig.harness.client, bus.KeptRoleSubject(role), item.EventID), item
	}
	first, _ := marked(1, calibration)
	requireOrigin(t, "the first mark", first.Header[originWire], topic)
	second, item := marked(2, sizedCap-storedBytes(first.Header, first.Data)+calibration+sizedMargin)
	if got := second.Header[originWire]; len(got) != 0 {
		t.Fatalf("UNKNOWN: the second mark, of %d bytes, names origin %q: it is not in the gap", storedBytes(second.Header, second.Data), got)
	}
	if lines := linesIn(rig.harness.logs.String(), originDroppedLine, map[string]any{"path": originCopyLate, "event_id": item.EventID, "origin_subject": topic}); len(lines) != 1 {
		t.Errorf("the listener logged %v for the mark, want one line", lines)
	}
	if got := counterValue(t, metricsBody(t, rig.harness), `envoy_origin_headers_dropped_total{path="late",source="agent"}`); got != 1 {
		t.Errorf("the marks count %d dropped headers, want 1", got)
	}
}

func TestAWalkPastAWithdrawnFrameReportsEachMessageThatLosesItsOriginOnce(t *testing.T) {
	t.Parallel()
	const calibration = 300
	for _, row := range []struct {
		name               string
		another, keptLoses bool
	}{
		{"the frame of the kept message itself", false, true},
		{"an earlier message's frame, behind a kept message that keeps its origin", true, false},
		{"an earlier message's frame, behind a kept message that loses its origin too", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, role := newSizedRig(t), "ORIGIN.sized-walk-"+strings.Repeat("r", 120)
			claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
			topic, lane, holder := contracts.RoleTopicPrefix+role, bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(sizedHolder)
			walked := func(keptLength, frameLength int) (again *natsgo.RawStreamMsg, kept, earlier contracts.Envelope) {
				t.Helper()
				kept = listenerCopy(role, sizedSender, "a kept message")
				kept.Payload, earlier = sizedPayload(keptLength), kept
				if row.another {
					earlier.EventID, earlier.Source = id.New(), "slack"
				}
				earlier.Payload = sizedPayload(frameLength)
				late := roleForward{item: earlier, sessionID: sizedHolder}.forwarded()
				late.IssuedAt = time.Now().Add(-2 * lateFrameAge).UnixMilli()
				stored := rig.store(t, holder, late, roleForward{item: kept, sessionID: sizedHolder}.msgID(holder), topic)
				key := strings.TrimPrefix(late.DedupeKey, contracts.RoleForwardDedupePrefix)
				rig.store(t, lane, withdrawnFrame(late, key, stored.Sequence), bus.TakenFrameMsgID(key, role, stored.Sequence), topic)
				rig.store(t, lane, kept, bus.KeptMsgID(kept.DedupeKey, role), topic)
				if row.another {
					recovery := earlier
					recovery.Payload = ""
					rig.store(t, lane, recovery, bus.ForwardMsgID(recovery.EventID, lane), topic)
				}
				if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
					t.Fatalf("drain the role's lane: %v", err)
				}
				for _, held := range storedEnvelopes(t, rig.harness.client, holder) {
					if held.item.EventID != earlier.EventID || held.seq <= stored.Sequence {
						continue
					}
					raw, err := rig.harness.client.JS().GetMsg(bus.Stream, held.seq)
					if err != nil {
						t.Fatalf("read the forward at %d: %v", held.seq, err)
					}
					again = raw
				}
				if again == nil {
					t.Fatalf("UNKNOWN: the walk forwarded nothing past the withdrawn frame at %d", stored.Sequence)
				}
				var recovered contracts.Envelope
				if err := json.Unmarshal(again.Data, &recovered); err != nil || recovered.Payload != earlier.Payload || recovered.PayloadSummary != earlier.PayloadSummary {
					t.Fatalf("the recovered frame lost A's complete content: %v", err)
				}
				if row.another {
					for _, held := range storedEnvelopes(t, rig.harness.client, holder) {
						if held.item.EventID == kept.EventID {
							t.Fatalf("distinct B reached the holder at %d, want terminal key_conflict", held.seq)
						}
					}
					letters := 0
					for _, letter := range sentTo(t, rig.harness.client, sizedSender) {
						if letter.Source == "envoy" && letter.SourceEventID == kept.EventID {
							letters++
						}
					}
					if got := linesIn(rig.harness.logs.String(), roleDeadLetterStoredLine, map[string]any{"event_id": kept.EventID, "reason": "key_conflict"}); letters != 1 || len(got) != 1 {
						t.Fatalf("distinct B has %d letters and %d key_conflict outcomes, want one of each", letters, len(got))
					}
					following := listenerCopy(role, sizedSender, "the copy following distinct B and A's recovery")
					rig.store(t, lane, following, bus.KeptMsgID(following.DedupeKey, role), topic)
					if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
						t.Fatal(err)
					}
					rawCopy(t, rig.harness.client, holder, following.EventID)
				}
				return again, kept, earlier
			}
			lines := func(item contracts.Envelope) int {
				return len(linesIn(rig.harness.logs.String(), originDroppedLine, map[string]any{"path": originCopyDrain, "event_id": item.EventID, "source": item.Source, "origin_subject": topic}))
			}
			first, kept, earlier := walked(calibration, calibration)
			requireOrigin(t, "the first forward past a withdrawn frame", first.Header[originWire], topic)
			if got := lines(kept) + lines(earlier); got != 0 {
				t.Errorf("the first walk reported %d dropped headers, want none", got)
			}
			loses := sizedCap - storedBytes(first.Header, first.Data) + calibration + len(role)/2
			keptLength, keptLines := calibration, 0
			if row.keptLoses {
				keptLength, keptLines = loses, 1
			}
			second, kept, earlier := walked(keptLength, loses)
			if got := second.Header[originWire]; len(got) != 0 {
				t.Fatalf("UNKNOWN: the second forward names origin %q: it is not in the gap", got)
			}
			if row.another {
				if got := lines(earlier); got != 1 {
					t.Errorf("the walk reported %d dropped headers of the frame's message, want 1", got)
				}
				series := `envoy_origin_headers_dropped_total{path="drain",source="slack"}`
				if got := counterValue(t, metricsBody(t, rig.harness), series); got != 1 {
					t.Errorf("%s is %d, want 1", series, got)
				}
			}
			if got := lines(kept); got != keptLines {
				t.Errorf("the walk reported %d dropped headers of the kept message, want %d", got, keptLines)
			}
		})
	}
}

func TestARetryPastAWithdrawnForwardReportsTheStoredMessageItSends(t *testing.T) {
	t.Parallel()
	const calibration = 300
	for _, row := range []struct {
		name       string
		retryLoses bool
	}{{"a retry that keeps its own origin", false}, {"a retry that loses its own origin too", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listenerURL, sessionsURL := lateForwardHub(t, lateForwardMachine)
			rig := newCrashRigAs(t, listenerURL, sessionsURL, crashConnect(bus.WithMaxPayloadCap(sizedCap)))
			drops := func(source, topic string) (lines int, counted int64) {
				return len(linesIn(rig.harness.logs.String(), originDroppedLine, map[string]any{"path": originCopyRoute, "source": source, "topic": topic})),
					counterValue(t, metricsBody(t, rig.harness), `envoy_origin_headers_dropped_total{path="route",source="`+source+`"}`)
			}
			retried := func(n, firstLength, retryLength int) (again *natsgo.RawStreamMsg, eventID, topic string) {
				t.Helper()
				holder, next := fmt.Sprintf("ses_sized_past_a%d", n), fmt.Sprintf("ses_sized_past_b%d", n)
				role := fmt.Sprintf("ORIGIN.sized-past-%s-%d", strings.Repeat("r", 180), n)
				rig.relayed(next, answerDone)
				rig.gone(holder)
				rig.claim(rig.away, holder, role)
				payload := sizedPayload(firstLength)
				waiting, release := rig.holdForwardOf(func(item contracts.Envelope) bool { return item.Payload == payload })
				body := keyedRoleMessage(t, role, sizedSender, payload)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- rig.serve(rig.mux, http.MethodPost, publishRoute, body) }()
				testwait.Receive(t, "the forward to "+holder+" passing its fence and waiting", waiting)
				rig.claim(rig.mux, next, role)
				rig.idle(rig.cfg(), role)
				rig.clock.advance(56 * time.Minute)
				release()
				first := requireAnswered(t, "the held publish", testwait.Receive(t, "the held publish's answer", answered), next)
				awaitAcked(t, rig.consumers, next, rig.seqOn(contracts.LegacyAgentSubject(next), first.EventID))

				rig.claim(rig.away, holder, role)
				rig.idle(rig.cfg(), role)
				var fields map[string]any
				if err := json.Unmarshal([]byte(body), &fields); err != nil {
					t.Fatal(err)
				}
				fields["source"], fields["message"] = "slack", sizedPayload(retryLength)
				requireAnswered(t, "the retry", rig.send(rig.mux, http.MethodPost, publishRoute, messageJSON(t, fields, nil)), holder)
				var frames []uint64
				for _, held := range storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(holder)) {
					if held.item.EventID == first.EventID {
						frames = append(frames, held.seq)
					}
				}
				if len(frames) != 2 {
					t.Fatalf("UNKNOWN: %s's subject holds the message at %v, want the withdrawn forward and the one past it", holder, frames)
				}
				again, err := rig.harness.client.JS().GetMsg(bus.Stream, frames[1])
				if err != nil {
					t.Fatalf("read the forward at %d: %v", frames[1], err)
				}
				return again, first.EventID, contracts.RoleTopicPrefix + role
			}
			small, _, topic := retried(1, calibration, calibration)
			requireOrigin(t, "the first forward past a withdrawn one", small.Header[originWire], topic)
			loses := sizedCap - storedBytes(small.Header, small.Data) + calibration + 100
			retryLength, retryDrops := calibration, 0
			if row.retryLoses {
				retryLength, retryDrops = loses, 1
			}
			large, eventID, topic := retried(2, loses, retryLength)
			if got := large.Header[originWire]; len(got) != 0 {
				t.Fatalf("UNKNOWN: the second forward past a withdrawn one names origin %q: it is not in the gap", got)
			}
			if lines, counted := drops("agent", topic); lines != 2 || counted != 2 {
				t.Errorf("the publish and its retry logged %d lines and counted %d for the stored message, want one of each request", lines, counted)
			}
			if lines := linesIn(rig.harness.logs.String(), originDroppedLine, map[string]any{"path": originCopyRoute, "event_id": eventID}); len(lines) != 2 {
				t.Errorf("%d lines name the stored message %s, want 2", len(lines), eventID)
			}
			if lines, counted := drops("slack", topic); lines != retryDrops || counted != int64(retryDrops) {
				t.Errorf("the retry logged %d lines and counted %d for its own message, want %d", lines, counted, retryDrops)
			}
		})
	}
}

func inProcessTwice(cfg *listenerDeliveryHandlerConfig) {
	publish := cfg.keepPublish
	var sent sync.Map
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		ack, err := publish(ctx, subject, item, msgID, keep)
		sends, _ := sent.LoadOrStore(msgID, new(atomic.Int64))
		if err == nil && sends.(*atomic.Int64).Add(1) <= 2 {
			return bus.StoredAck{}, fmt.Errorf("the copy: %w: %w", bus.ErrUnacknowledged, bus.ErrDuplicateInProcess)
		}
		return ack, err
	}
}

func firstForwardUnanswered(cfg *listenerDeliveryHandlerConfig) {
	forward := cfg.forwardRole
	var sent sync.Map
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, keep)
		if _, again := sent.LoadOrStore(msgID, true); again || err != nil {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			if ack, err := wait(); err != nil {
				return ack, err
			}
			return bus.StoredAck{}, fmt.Errorf("the forward's answer was lost: %w", bus.ErrForwardNotStored)
		}, nil
	}
}

func roleFields(topic string) map[string]any {
	return map[string]any{"topic": topic, "source": "agent", "source_session": sizedSender}
}

func newSizedRoutes(t *testing.T) *senderLimitRig {
	t.Helper()
	rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(sizedCap))
	useDispatchPrincipal(rig.deps, sizedPrincipal)
	rig.live(t, sizedSender, nil)
	return rig
}

func sizedRetry(t *testing.T) (listenerDeliveryHarness, sizedSend) {
	listenerURL, sessionsURL := lateForwardHub(t, lateForwardMachine)
	rig := newCrashRigAs(t, listenerURL, sessionsURL, crashConnect(bus.WithMaxPayloadCap(sizedCap)))
	sends := 0
	return rig.harness, func(t *testing.T, payload string) (string, string, string) {
		sends++
		withdrawnFrom, next := fmt.Sprintf("ses_sized_retry_a%d", sends), fmt.Sprintf("ses_sized_retry_b%d", sends)
		role := fmt.Sprintf("ORIGIN.sized-retry-%s-%d", strings.Repeat("r", 180), sends)
		rig.relayed(next, answerDone)
		rig.gone(withdrawnFrom)
		rig.claim(rig.away, withdrawnFrom, role)
		waiting, release := rig.holdForwardOf(func(item contracts.Envelope) bool { return item.Payload == payload })
		body := keyedRoleMessage(t, role, sizedSender, payload)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.serve(rig.mux, http.MethodPost, publishRoute, body) }()
		testwait.Receive(t, "the forward to "+withdrawnFrom+" passing its fence and waiting", waiting)
		rig.claim(rig.mux, next, role)
		rig.idle(rig.cfg(), role)
		rig.clock.advance(56 * time.Minute)
		release()
		answer := requireAnswered(t, "the held publish", testwait.Receive(t, "the held publish's answer", answered), next)
		return contracts.LegacyAgentSubject(next), answer.EventID, contracts.RoleTopicPrefix + role
	}
}

func TestTheRoleLaneRefusesAMessageWhoseSubjectAloneNamesItsProject(t *testing.T) {
	t.Parallel()
	const role, text = "sized-named", "the private text"
	arrival := contracts.RoleTopicPrefix + "PRIV." + role
	for _, row := range []struct {
		name, source, sender, mark string
		held                       bool
	}{
		{"from a session, to a held role", "agent", sizedSender, "", true},
		{"from a session, to a role nobody holds", "agent", sizedSender, "", false},
		{"from no session", "agent", "", "", true},
		{"under a publisher's source", "dispatch", sizedSender, "", true},
		{"under a program's source", "program", sizedSender, "", true},
		{"with a role mark whose project no reader finds", "agent", sizedSender, "PRIV." + role + ".x", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAdmittedSizedRig(t)
			on := bus.KeptRoleSubject(role)
			if row.held {
				claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
				on = contracts.LegacyAgentSubject(sizedHolder)
			}
			var refused []string
			for _, length := range []int{300, sizedCap} {
				item := listenerCopy(role, row.sender, text)
				item.Source, item.Role, item.Payload = row.source, row.mark, sizedPayload(length)
				if row.source == "dispatch" {
					item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
				}
				coreNATSDeliveryHandler(rig.cfg)(&natsgo.Msg{Subject: arrival, Data: marshalListenerEnvelope(t, item)})
				rig.cfg.roleForwards.settled(t)
				refused = append(refused, item.EventID)
			}
			for _, eventID := range refused {
				if copies := copiesOf(storedEnvelopes(t, rig.harness.client, on), eventID); copies != 0 {
					t.Errorf("%s holds %d copies of %s, whose subject names PRIV's claim and whose topic the bare one, want none", on, copies, eventID)
				}
				if lines := linesIn(rig.harness.logs.String(), forgedTopicRefusedLine, map[string]any{"event_id": eventID, "subject": arrival, "reason": copyrules.ForgedTopic}); len(lines) != 1 {
					t.Errorf("the role lane logged %v for %s, want one refusal", lines, eventID)
				}
			}
			if letters := sentTo(t, rig.harness.client, sizedSender); len(letters) != 0 {
				t.Errorf("the sender's subject holds %+v, want no dead letter for a refused message", letters)
			}
			requireCounts(t, rig.harness.metrics, outcomeCounts{outcomeSeries(outcomeDeadLetter): 0})
		})
	}
	t.Run("control: a message whose topic names the same claim loses only its header", func(t *testing.T) {
		t.Parallel()
		const claim = "PRIV." + role
		rig := newSizedRig(t)
		claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, claim, nil)
		on := contracts.LegacyAgentSubject(sizedHolder)
		deliver := func(payload string) contracts.Envelope {
			item := listenerCopy(claim, sizedSender, text)
			item.Payload = payload
			coreNATSDeliveryHandler(rig.cfg)(&natsgo.Msg{Subject: arrival, Data: marshalListenerEnvelope(t, item)})
			rig.cfg.roleForwards.settled(t)
			return item
		}
		const calibration = 300
		first := deliver(sizedPayload(calibration))
		raw := rawCopy(t, rig.harness.client, on, first.EventID)
		requireOrigin(t, "the first message's copy", raw.Header[originWire], arrival)
		large := deliver(sizedPayload(sizedCap - storedBytes(raw.Header, raw.Data) + calibration + sizedMargin))
		if got := rawCopy(t, rig.harness.client, on, large.EventID).Header[originWire]; len(got) != 0 {
			t.Errorf("the copy that only its header takes past the limit keeps the header %q, want it dropped: its topic names PRIV too", got)
		}
		if letters := sentTo(t, rig.harness.client, sizedSender); len(letters) != 0 {
			t.Errorf("the sender's subject holds %+v, want no dead letter", letters)
		}
	})
}

func privateRelays(sessions *session.SessionRegistry) *sessionRelays {
	private, now := newPrivateProjects(nil, nil), time.Now()
	private.now = func() time.Time { return now }
	private.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: now, known: true})
	return &sessionRelays{sessions: sessions, private: private}
}

func requireWithheldWithoutPRIV(t *testing.T, rig *sizedRig, holder string) {
	t.Helper()
	relays, on := privateRelays(rig.harness.sessions), contracts.LegacyAgentSubject(holder)
	if err := rig.harness.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: relays.private.now().UnixMilli()}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	held := storedEnvelopes(t, rig.harness.client, on)
	if len(held) == 0 {
		t.Fatalf("UNKNOWN: %s holds no copy to judge", on)
	}
	for _, stored := range held {
		raw := rawCopy(t, rig.harness.client, on, stored.item.EventID)
		if verdict := relays.privateWithholds(holder, bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, Data: raw.Data}); verdict.action != frameDrop {
			t.Errorf("a holder without PRIV gets the copy of %s, of %d bytes with origin %q: action %d", stored.item.EventID, storedBytes(raw.Header, raw.Data), raw.Header.Get(originWire), verdict.action)
		}
	}
}

func TestARoleMessageOnAPrivateAgentSubjectNeverLosesItsProject(t *testing.T) {
	t.Parallel()
	const role, previous, calibration = "sized-agent-topic", "ses_sized_agent_topic", 300
	rig := newSizedRig(t)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
	subject := contracts.AgentSubject("PRIV", previous)
	relayed := func(length int) (contracts.Envelope, error) {
		item := listenerTestEnvelope(subject, "agent-topic."+id.New())
		item.Role, item.Payload = role, sizedPayload(length)
		stored := rig.store(t, subject, item, item.DedupeKey, "")
		_, err := relayCopyFrame(testwait.Context(t), rig.cfg, role, item, stored.Sequence, takenFrameKeep(stored.Keep, item, stored.Time))
		return item, err
	}
	first, err := relayed(calibration)
	if err != nil {
		t.Fatalf("copy the first message: %v", err)
	}
	raw := rawCopy(t, rig.harness.client, bus.KeptRoleSubject(role), first.EventID)
	requireOrigin(t, "the first message's copy", raw.Header[originWire], subject)
	if _, err := relayed(sizedCap - storedBytes(raw.Header, raw.Data) + calibration + sizedMargin); !originCopyTooLarge(err) {
		t.Errorf("the copy that only its header takes past the limit ended with %v, want it refused for its origin", err)
	}
	if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
		t.Fatalf("drain role %s's lane: %v", role, err)
	}
	requireWithheldWithoutPRIV(t, rig, sizedHolder)
}

func TestAHandedMergeStateCopyOfNoRepositoryNeverLosesItsOrigin(t *testing.T) {
	t.Parallel()
	const previous, calibration = "ses_sized_merge_state", 300
	const form = native.GithubMergeStatePrefix + previous + "._._.7"
	rig := newSizedRig(t)
	handed := func(length int) (contracts.Envelope, error) {
		item := listenerTestEnvelope(form, "merge-state."+id.New())
		item.Source, item.Payload = "github", `{"kind":"merge_state","repo":"acme/secret","note":"`+sizedPayload(length)+`"}`
		stored := rig.store(t, form, item, item.DedupeKey, "")
		frame := checkedStoredFrame(t, stored.Subject, stored.Data)
		return item, handOverDirectFrame(testwait.Context(t), rig.cfg, previous, sizedHolder, frame, stored)
	}
	first, err := handed(calibration)
	if err != nil {
		t.Fatalf("hand the first copy over: %v", err)
	}
	own := contracts.LegacyAgentSubject(sizedHolder)
	raw := rawCopy(t, rig.harness.client, own, first.EventID)
	requireOrigin(t, "the first copy", raw.Header[originWire], form)
	if _, err := handed(sizedCap - storedBytes(raw.Header, raw.Data) + calibration + sizedMargin); !originCopyTooLarge(err) {
		t.Errorf("the copy that only its header takes past the limit ended with %v, want it refused for its origin", err)
	}
	if copies := storedEnvelopes(t, rig.harness.client, own); len(copies) != 1 {
		t.Errorf("the successor's subject holds %d copies, want the first alone", len(copies))
	}
}

func TestACopysClaimedSourceAddsNoSeries(t *testing.T) {
	t.Parallel()
	const role, previous, calibration = "sized-sources", "ses_sized_sources", 300
	rig := newSizedRig(t)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
	own := contracts.LegacyAgentSubject(previous)
	handed := func(source string, length int) contracts.Envelope {
		item := listenerTestEnvelope(own, "sources."+id.New())
		item.Source, item.Payload = source, sizedPayload(length)
		handOverOne(t, rig.cfg, rig.writer, previous, sizedHolder, item)
		return item
	}
	series := func() []string {
		return regexp.MustCompile(`envoy_origin_headers_dropped_total\{[^}]*\}`).FindAllString(metricsBody(t, rig.harness), -1)
	}
	before := series()
	raw := rawCopy(t, rig.harness.client, contracts.LegacyAgentSubject(sizedHolder), handed("agent", calibration).EventID)
	most := sizedCap - storedBytes(raw.Header, raw.Data) + calibration
	for _, source := range []string{"forged-1", "forged-2"} {
		item := handed(source, most-sizedMargin+len("Envoy-Origin-Subject"))
		if lines := linesIn(rig.harness.logs.String(), originDroppedLine, map[string]any{"path": originCopyHandover, "source": source, "event_id": item.EventID}); len(lines) != 1 {
			t.Errorf("the listener logged %v, want one line that names source %s", lines, source)
		}
	}
	if got := counterValue(t, metricsBody(t, rig.harness), `envoy_origin_headers_dropped_total{path="handover",source="other"}`); got != 2 {
		t.Errorf("the copies under a source no envelope has count %d as other, want 2", got)
	}
	if after := series(); !slices.Equal(after, before) {
		t.Errorf("the claimed sources changed the counter's series from %v to %v", before, after)
	}
}

func TestAPersonsHandedMessageThatLosesItsOriginReachesOnlyASuccessorOfEveryProject(t *testing.T) {
	t.Parallel()
	const previous, successor = "ses_sized_person_previous", "ses_sized_person_successor"
	for _, row := range []struct {
		name  string
		entry session.SessionEntry
		want  frameAction
	}{
		{"a successor of every project", session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true}, framePass},
		{"a scoped successor", session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true}, frameDrop},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSizedRig(t)
			relays := privateRelays(rig.harness.sessions)
			row.entry.ProjectsCheckedAt = relays.private.now().UnixMilli()
			if err := rig.harness.sessions.Put(successor, row.entry); err != nil {
				t.Fatalf("register %s: %v", successor, err)
			}
			handed := func(length int, header bool, want frameAction) *natsgo.RawStreamMsg {
				t.Helper()
				item := personsLongMessage(t, previous, sizedPayload(length))
				handOverOne(t, rig.cfg, rig.harness.client, previous, successor, item)
				raw := rawCopy(t, rig.harness.client, contracts.LegacyAgentSubject(successor), item.EventID)
				if got := raw.Header.Get(originWire) != ""; got != header {
					t.Fatalf("the copy of a message of %d bytes carries its origin: %t, want %t", length, got, header)
				}
				if verdict := relays.privateWithholds(successor, bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, Data: raw.Data}); verdict.action != want {
					t.Errorf("the copy of a message of %d bytes: action %d (%q), want %d", length, verdict.action, verdict.reason, want)
				}
				return raw
			}
			const calibration = 300
			first := handed(calibration, true, framePass)
			most := sizedCap - storedBytes(first.Header, nil) - (len(first.Data) - calibration)
			handed(most-sizedMargin, true, framePass)
			handed(most+sizedMargin, false, row.want)
		})
	}
}

func TestAHandOverLogsEachPublishersAndNoticesCopyFirstPublishedOnAnAgentSubject(t *testing.T) {
	t.Parallel()
	const role, previous = "sized-publishers", "ses_sized_publishers_old"
	rig := newSizedRig(t)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
	own := contracts.LegacyAgentSubject(previous)
	store := func(source, subject string) contracts.Envelope {
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "publishers."+id.New())
		item.Source = source
		if source == "dispatch" {
			item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
		}
		rig.store(t, subject, item, item.DedupeKey, subject)
		return item
	}
	publishers, notice := store("dispatch", own), store("envoy", own)
	store("agent", own)
	onForm := store("dispatch", formSubject(t, "INFRA", previous))
	rig.handOver(t, role, previous, sizedHolder)
	if got := copiesOf(storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(sizedHolder)), onForm.EventID); got != 1 {
		t.Fatalf("the copy on Dispatch's form was handed over %d times, want once", got)
	}
	frame := storedEnvelopes(t, rig.harness.client, own)[0]
	message, err := rig.harness.client.NextStoredMessage(testwait.Context(t), own, frame.seq)
	if err != nil {
		t.Fatal(err)
	}
	read := checkedStoredFrame(t, message.Subject, message.Data)
	if err := handOverDirectFrame(testwait.Context(t), rig.cfg, previous, sizedHolder, read, message); err != nil {
		t.Fatalf("hand the publisher's copy over again: %v", err)
	}
	var logged []string
	for _, line := range linesIn(rig.harness.logs.String(), publishersHandOverLine, map[string]any{"previous_session_id": previous, "session_id": sizedHolder, "origin_subject": own}) {
		logged = append(logged, fmt.Sprint(line["source"], " ", line["event_id"]))
	}
	want := []string{"dispatch " + publishers.EventID, "envoy " + notice.EventID, "dispatch " + publishers.EventID}
	if all := linesIn(rig.harness.logs.String(), publishersHandOverLine, map[string]any{}); !slices.Equal(logged, want) || len(all) != len(want) {
		t.Errorf("the hand-overs from %s to %s logged %v, want a line for each of %v, the copy handed over again among them", previous, sizedHolder, all, want)
	}
}

func TestOriginSizeNoticeRespectsSenderRoleAndKeepsHandoverMoving(t *testing.T) {
	t.Parallel()
	const role, previous, calibration = "sized-notice-handover", "ses_sized_notice_previous", 300
	subject := contracts.LegacyAgentSubject(previous)
	successor := contracts.LegacyAgentSubject(sizedHolder)
	origin := formSubject(t, "PRIV", previous)
	controllerRole := contracts.ControllerRoleToken("infra")
	noticeSubject := contracts.LegacyAgentSubject(sizedSender)

	first := listenerTestEnvelope(subject, "origin-size-calibration")
	first.SourceSession, first.Payload = sizedSender, sizedPayload(calibration)
	sample := newSizedRig(t)
	sample.store(t, subject, first, first.DedupeKey, origin)
	sample.handOver(t, role, previous, sizedHolder)
	raw := rawCopy(t, sample.harness.client, successor, first.EventID)
	requireOrigin(t, "the calibration copy", raw.Header[originWire], origin)

	large := first
	large.EventID, large.DedupeKey = id.New(), "origin-size-oversized"
	large.Payload = sizedPayload(sizedCap - storedBytes(raw.Header, raw.Data) + calibration + sizedMargin)
	next := listenerTestEnvelope(subject, "origin-size-deliberate")
	next.Source, next.ControllerDelivery = "dispatch", contracts.ControllerDeliveryDeliberate
	next.Payload = "The deliberate message after the oversized copy."

	for _, row := range []struct {
		name, refusal string
		letters       int
		holds         bool
	}{
		{name: "ordinary", letters: 1},
		{name: "controller", refusal: "the recipient holds a controller role"},
		{name: "gate_off", refusal: "requires controller delivery admission"},
		{name: "authority_unavailable", refusal: "no responders"},
		{name: "claim_before_commit"},
		{name: "notice_publish_fails", refusal: "the delivery permit changed or no longer exists: canceled after"},
		{name: "notice_unconfirmed", holds: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			url := testnats.URL(t)
			provisionOriginSizeNoticeStream(t, url)
			listenerURL := url
			var relay *testnats.UnansweredRelay
			if row.name == "claim_before_commit" || row.name == "notice_publish_fails" {
				relay = testnats.StartUnansweredRelayOn(t, url, noticeSubject)
				listenerURL = relay.URL()
			}
			client := setupPublishTestClientOn(t, listenerURL, bus.WithMaxPayloadCap(sizedCap))
			writer := setupPublishTestClientOn(t, url)
			rig := newSizedRigWithClients(t, client, writer, store.WithControllerDeliveryClaims(writer))
			var epoch uint64
			if row.name == "authority_unavailable" {
				rig.cfg.controllerDeliveryGate = true
			} else if row.name != "gate_off" {
				gate := enableOriginSizeNoticeAdmission(t, &rig.cfg, writer)
				if row.name == "controller" {
					claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedSender, controllerRole, nil)
				}
				state, err := gate.State(ctx, sizedSender)
				require.NoError(t, err)
				require.Equal(t, row.name == "controller", state.Controller)
				require.False(t, state.Pending)
				require.NotZero(t, state.Epoch)
				epoch = state.Epoch
			}
			var unconfirmed atomic.Int32
			if row.name == "notice_unconfirmed" {
				automatic := rig.cfg.publishAutomaticEnvelope
				rig.cfg.publishAutomatic = func(ctx context.Context, session, subject string, notice contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					if notice.Source == "envoy" && notice.SourceEventID == large.EventID {
						unconfirmed.Add(1)
						return bus.StoredAck{}, errors.Join(bus.ErrUnacknowledged, errors.New("the delivery permit's settlement could not be read"))
					}
					return automatic(ctx, session, subject, notice, msgID, keep)
				}
			}
			oversized := rig.store(t, subject, large, large.DedupeKey, origin)
			later := rig.store(t, subject, next, next.DedupeKey, origin)
			if oversized.Sequence >= later.Sequence {
				t.Fatalf("UNKNOWN: oversized sequence %d must precede deliberate sequence %d", oversized.Sequence, later.Sequence)
			}

			record := rig.handoverRecord(t, role, previous, sizedHolder)
			release := make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			switch row.name {
			case "claim_before_commit":
				relay.HoldNext(release)
			case "notice_publish_fails":
				relay.Arm(1)
			}
			type passResult struct {
				pass takeoverPassResult
				err  error
			}
			finished := make(chan passResult, 1)
			go func() {
				pass, err := runTakeoverPass(ctx, rig.cfg, record)
				finished <- passResult{pass, err}
			}()
			if row.name == "claim_before_commit" {
				testwait.UntilBeforeAnswer(t, "the origin-size notice's final write to reach the hold", "the handover pass", finished, func() (int, bool) {
					sent := relay.Sent()
					return sent, sent == 1
				})
				claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedSender, controllerRole, nil)
				state, err := writer.ControllerDeliveryState(ctx, sizedSender)
				require.NoError(t, err)
				require.True(t, state.Controller)
				require.False(t, state.Pending)
				require.Greater(t, state.Epoch, epoch)
				resume()
			}
			result := testwait.Receive(t, "the handover pass to finish", finished)
			if relay != nil && relay.Sent() == 0 {
				t.Fatal("UNKNOWN: the notice write did not reach the broker fault")
			}
			if row.name == "notice_unconfirmed" && unconfirmed.Load() == 0 {
				t.Fatal("UNKNOWN: the notice write did not reach the unconfirmed publish")
			}
			if row.holds {
				if result.err == nil || !strings.Contains(result.err.Error(), "the dead letter of its message "+large.EventID) {
					t.Fatalf("the handover pass ended with %v, want it held on the uncertain notice for %s", result.err, large.EventID)
				}
				if letters := sentTo(t, rig.harness.client, sizedSender); len(letters) != 0 {
					t.Errorf("%s holds %+v, want no origin-size notice", noticeSubject, letters)
				}
				return
			}
			require.NoError(t, result.err)
			pass := result.pass
			if pass.record.Record.Next <= later.Sequence {
				t.Errorf("the handover saved cursor %d, want it past the deliberate message at %d", pass.record.Record.Next, later.Sequence)
			}
			lines := linesIn(rig.harness.logs.String(), originCopyTooLargeLine, map[string]any{
				"path": originCopyHandover, "event_id": large.EventID, "origin_subject": origin,
			})
			if len(lines) != 1 {
				t.Fatalf("UNKNOWN: the handover logged %v, want one origin-size ending for %s", lines, large.EventID)
			}
			copies := storedEnvelopes(t, rig.harness.client, successor)
			if len(copies) != 1 || copies[0].item.EventID != next.EventID || copies[0].item.Payload != next.Payload ||
				copies[0].item.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
				t.Errorf("%s holds %+v, want only the deliberate message %s", successor, copies, next.EventID)
			}
			letters := sentTo(t, rig.harness.client, sizedSender)
			if len(letters) != row.letters {
				t.Fatalf("%s holds %+v, want %d automatic origin-size notices for %s", noticeSubject, letters, row.letters, large.EventID)
			}
			if row.letters == 0 {
				refusal, _ := lines[0]["dead_letter_refused"].(string)
				if lines[0]["level"] != "ERROR" || refusal == "" || !strings.Contains(refusal, row.refusal) {
					t.Errorf("the origin-size log is %v, want ERROR with a notice refusal containing %q", lines[0], row.refusal)
				}
				requireRefusedNoticeNamed(t, lines[0], sizedSender)
				return
			}
			letter := letters[0]
			if letter.Source != "envoy" || letter.SourceEventID != large.EventID || letter.Topic != noticeSubject || strings.Contains(letter.Payload, sizedPayload(8)) {
				t.Errorf("the origin-size notice is %+v, want the Envoy notice for %s on %s", letter, large.EventID, noticeSubject)
			}
			requireOriginLetter(t, letter, "session "+previous, letterText{hides: []string{sizedHolder}, received: true})
			kept := rawCopy(t, rig.harness.client, noticeSubject, letter.EventID)
			if got := kept.Header.Get(natsgo.MsgIdHdr); got != letter.DedupeKey {
				t.Errorf("the notice was stored with broker message ID %q, want its dedupe key %q", got, letter.DedupeKey)
			}
			if got := kept.Header.Get(bus.ControllerDeliveryEpochHeader); got != strconv.FormatUint(epoch, 10) ||
				letter.DispatchDeliveryClass() != contracts.ControllerDeliveryRoutine {
				t.Errorf("the ordinary notice has class %q and epoch %q, want routine at epoch %d", letter.DispatchDeliveryClass(), got, epoch)
			}
			intake := &sessionRelays{cfg: rig.cfg, logger: rig.cfg.logger}
			frame := bus.SessionMessage{Subject: noticeSubject, Header: kept.Header, Data: kept.Data, StreamSeq: kept.Sequence}
			if verdict := intake.controllerDeliveryFrame(ctx, sizedSender, "", frame); verdict.action != framePass {
				t.Errorf("the listener judged the ordinary notice %+v, want it to pass", verdict)
			}
			if lines[0]["level"] != "WARN" || lines[0]["dead_letter_event_id"] != letter.EventID {
				t.Errorf("the origin-size log is %v, want WARN with notice ID %s", lines[0], letter.EventID)
			}
		})
	}
}

func TestADeadLetterThatTheBusRefusesEndsItsMessageAndHoldsBackNoneBehindIt(t *testing.T) {
	t.Parallel()
	const role, calibration = "sized-refused", 300
	sender := strings.Repeat("s", 4020)
	for _, row := range []struct {
		name, path, on string
		message        func(previous string) (item contracts.Envelope, origin string)
	}{
		{"the takeover pass", originCopyTakeover, bus.KeptRoleSubject(role), func(string) (contracts.Envelope, string) {
			return listenerCopy(role, sender, "a taken message"), contracts.RoleTopicPrefix + "PRIV." + role
		}},
		{"the hand-over pass", originCopyHandover, contracts.LegacyAgentSubject(sizedHolder), func(previous string) (contracts.Envelope, string) {
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "refused."+id.New())
			item.SourceSession = sender
			return item, formSubject(t, "PRIV", previous)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAdmittedSizedRig(t)
			claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
			store := func(previous string, length int) contracts.Envelope {
				item, origin := row.message(previous)
				item.Payload = sizedPayload(length)
				rig.store(t, contracts.LegacyAgentSubject(previous), item, item.DedupeKey, origin)
				return item
			}
			first := store("ses_sized_refused_1", calibration)
			rig.handOver(t, role, "ses_sized_refused_1", sizedHolder)
			raw := rawCopy(t, rig.harness.client, row.on, first.EventID)

			large := store("ses_sized_refused_2", sizedCap-storedBytes(raw.Header, raw.Data)+calibration+sizedMargin)
			next := store("ses_sized_refused_2", calibration)
			rig.handOver(t, role, "ses_sized_refused_2", sizedHolder)
			rawCopy(t, rig.harness.client, row.on, next.EventID)
			if lines := linesIn(rig.harness.logs.String(), originCopyTooLargeLine, map[string]any{"level": "ERROR", "path": row.path, "event_id": large.EventID}); len(lines) != 1 || lines[0]["dead_letter_refused"] == nil {
				t.Errorf("the pass logged %v, want one ERROR line that says the dead letter was refused", lines)
			}
			requireCounts(t, rig.harness.metrics, outcomeCounts{outcomeSeries(outcomeDeadLetter): 0})
		})
	}
}

func TestOriginSizeIntakeSettlesRefusalBeforeRelayingDeliberateMail(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                                         string
		marked, claims, inherited, deliver, conflict bool
	}{
		{name: "ordinary", marked: true, deliver: true},
		{name: "stale", marked: true, claims: true},
		{name: "legacy_controller", claims: true},
		{name: "legacy_unknown"},
		{name: "legacy_handover_unknown", inherited: true},
		{name: "unrelated_conflicting_class", conflict: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			const recipient, previous = "ses_sized_intake", "ses_sized_intake_previous"
			subject := contracts.LegacyAgentSubject(recipient)
			url := testnats.URL(t)
			provisionOriginSizeNoticeStream(t, url)
			client := relayRigClient(t, url)
			harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{store.WithControllerDeliveryClaims(client)})
			if row.marked || row.claims {
				enableOriginSizeNoticeAdmission(t, &harness.config, client)
			}
			proxy := testnats.StartProxy(t, url)
			consumers := newSessionConsumerRigOnHarness(t, harness, url, proxy.URL(), nil, nil)
			rig := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
			rig.relays.delivery.consumers.SetMaxAckPending(1)
			receiver := startSessionStandIn(t, url, recipient, answerDone)
			rig.subscribe(t, consumerRegistration(recipient, "epoch-1"))
			info, err := rig.consumers.Info(ctx, recipient)
			require.NoError(t, err)
			require.Equal(t, 1, info.Config.MaxAckPending)

			sender := recipient
			if row.inherited {
				sender = previous
			}
			const role = "sized-intake-target"
			original := listenerCopy(role, sender, "The original message.")
			notice, key := endedOriginCopy{path: originCopyLane, role: role, item: original}.deadLetter(time.Now())
			switch {
			case row.marked:
				notice.ControllerDelivery = contracts.ControllerDeliveryRoutine
				_, err = client.PublishAutomaticEnvelope(ctx, recipient, subject, notice, key, bus.Keep{})
				require.NoError(t, err)
			case row.conflict:
				unrelated := listenerTestEnvelope(subject, "envoy.dead-letter.role.7")
				unrelated.Source, unrelated.ControllerDelivery = "envoy", contracts.ControllerDeliveryRoutine
				data := marshalListenerEnvelope(t, unrelated)
				_, err = client.JS().Publish(subject, append(data[:len(data)-1], `,"dispatch_deliberate":true}`...))
				require.NoError(t, err)
				notice = unrelated
			default:
				require.NoError(t, client.PublishStoredAs(ctx, notice.Topic, notice, key))
			}
			if row.inherited {
				stored, err := client.LastStoredMessage(ctx, notice.Topic)
				require.NoError(t, err)
				frame := checkedStoredFrame(t, notice.Topic, stored.Data)
				require.NoError(t, handOverDirectFrame(ctx, harness.config, previous, recipient, frame, stored))
			}
			storedNotice := rawCopy(t, client, subject, notice.EventID)
			if row.claims {
				_, claim, err := harness.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
					SessionID: recipient, MachineID: harness.config.machineID, Role: contracts.ControllerRoleToken("infra"),
				})
				require.NoError(t, err)
				require.Equal(t, recipient, claim.HolderSessionID)
				state, err := client.ControllerDeliveryState(ctx, recipient)
				require.NoError(t, err)
				require.True(t, state.Controller)
				require.False(t, state.Pending)
				if row.marked {
					require.NotEmpty(t, storedNotice.Header.Get(bus.ControllerDeliveryEpochHeader))
					require.NotEqual(t, strconv.FormatUint(state.Epoch, 10), storedNotice.Header.Get(bus.ControllerDeliveryEpochHeader))
				}
			}

			next := listenerTestEnvelope(subject, "sized-intake-deliberate")
			next.Source, next.ControllerDelivery = "dispatch", contracts.ControllerDeliveryDeliberate
			next.Payload = "The next deliberate message."
			later, err := client.PublishStoredAck(ctx, subject, next, next.DedupeKey)
			require.NoError(t, err)
			require.Less(t, storedNotice.Sequence, later.Sequence)

			if row.deliver {
				rig.relays.setOwned(endlessTerm())
				received := receiver.receive(t, 2)
				require.Equal(t, notice.EventID, received[0].item.EventID)
				require.Equal(t, next.EventID, received[1].item.EventID)
				awaitAcked(t, rig.consumers, recipient, later.Sequence)
				return
			}
			ack, nak := proxy.Withhold("", "+ACK"), proxy.Withhold("", "-NAK")
			defer ack.Release()
			defer nak.Release()
			rig.relays.setOwned(endlessTerm())
			select {
			case frame := <-receiver.frames:
				t.Fatalf("the first frame reached the host while it should be refused: %s at %d", frame.item.EventID, frame.seq)
			case <-nak.Held():
				if row.conflict {
					return
				}
				t.Fatal("the relay gave the origin-size notice back and held the only pending slot")
			case <-ack.Held():
				if row.conflict {
					t.Fatal("the relay acknowledged unrelated mail with conflicting delivery fields")
				}
				ack.Release()
			case <-ctx.Done():
				t.Fatalf("UNKNOWN: the relay did not reach the notice at %d: %v", storedNotice.Sequence, ctx.Err())
			}
			frame := receiver.receive(t, 1)[0]
			require.Equal(t, next.EventID, frame.item.EventID)
			require.Equal(t, next.Payload, frame.item.Payload)
			awaitAcked(t, rig.consumers, recipient, later.Sequence)
		})
	}
}

func TestTheRoleLaneEndsAndTellsOnAnAcceptedPublisherCopy(t *testing.T) {
	t.Parallel()
	const role, origin, text = "accepted-end-lane", "notifications.github.acme.private.push", "the private text"
	for _, row := range []struct {
		name, holder, copies, source, sender string
		sequence                             uint64
	}{
		{"held_role", sizedHolder, contracts.LegacyAgentSubject(sizedHolder), "agent", sizedSender, 40},
		{"role_nobody_holds", "", bus.KeptRoleSubject(role), "agent", sizedSender, 40},
		{"held_role_over_core_NATS", sizedHolder, contracts.LegacyAgentSubject(sizedHolder), "agent", sizedSender, 0},
		{"held_role_from_no_session", sizedHolder, contracts.LegacyAgentSubject(sizedHolder), "agent", "", 40},
		{"held_role_under_a_publisher's_source", sizedHolder, contracts.LegacyAgentSubject(sizedHolder), "dispatch", sizedSender, 40},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAdmittedSizedRig(t)
			if row.holder != "" {
				claimRoleFor(t, rig.harness.registry, rig.harness.sessions, row.holder, role, nil)
			}
			followStopped(t, rig.harness, "ses_sized_follower", origin)
			sub := ackBoundSubscription(t, testnats.URL(t))
			message := func(length int) contracts.Envelope {
				item := listenerCopy(role, row.sender, text)
				item.Source, item.Payload = row.source, sizedPayload(length)
				return item
			}
			deliver := func(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, after uint64) {
				data := marshalListenerEnvelope(t, item)
				if row.sequence == 0 {
					coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: origin, Data: data})
				} else {
					msg := ackedDelivery(sub, bus.ListenerDurable(cfg.machineID), row.sequence+after, 1)
					msg.Subject, msg.Data = origin, data
					jetStreamDeliveryHandler(cfg)(t.Context(), msg)
				}
				cfg.roleForwards.settled(t)
			}
			first := message(300)
			deliver(rig.cfg, first, 0)
			raw := rawCopy(t, rig.harness.client, row.copies, first.EventID)
			large := message(sizedCap - storedBytes(raw.Header, raw.Data) + 300 + sizedMargin)
			deliver(rig.cfg, large, 1)
			another := rig.cfg
			another.ledger = dedupe.NewMemory(deliveryHandlingLimit + ledgerTakeoverMargin)
			deliver(wireTestRoleForwarder(t, another), large, 1)
			next := message(300)
			deliver(rig.cfg, next, 2)
			var held []string
			for _, stored := range storedEnvelopes(t, rig.harness.client, row.copies) {
				held = append(held, stored.item.EventID)
			}
			if !slices.Equal(held, []string{first.EventID, next.EventID}) {
				t.Errorf("%s holds %v, want the first message %s and the one behind the large one, %s", row.copies, held, first.EventID, next.EventID)
			}
			level, told := "WARN", 1
			if row.sender == "" || row.source != "agent" {
				level, told = "ERROR", 0
			}
			requireOriginCopiesEnded(t, rig.harness, level, originCopyLane, large.EventID, 2)
			var sequence float64
			if row.sequence != 0 {
				sequence = float64(row.sequence + 1)
			}
			if lines := linesIn(rig.harness.logs.String(), originCopyTooLargeLine, map[string]any{"event_id": large.EventID, "origin_subject": origin, "sequence": sequence}); len(lines) != 2 {
				t.Errorf("the two listeners logged %v, want one line each naming the message's first subject and its stored sequence", lines)
			}
			if failed := linesIn(rig.harness.logs.String(), roleKeepFailedLine, map[string]any{"event_id": large.EventID}); len(failed) != 0 {
				t.Errorf("the listeners also logged %v for the message they ended", failed)
			}
			requireCounts(t, rig.harness.metrics, outcomeCounts{outcomeSeries(outcomeDeadLetter): float64(2 * told)})
			letters := sentTo(t, rig.harness.client, sizedSender)
			if len(letters) != told {
				t.Fatalf("accepted end-and-tell input produced %d letters, want %d: %s", len(letters), told, rig.harness.logs.String())
			}
			for _, letter := range letters {
				said := letter.PayloadSummary + letter.Payload
				if letter.Source != "envoy" || letter.SourceEventID != large.EventID || !strings.Contains(said, large.EventID) || !strings.Contains(said, "role "+role) ||
					strings.Contains(said, text) || strings.Contains(said, sizedPayload(8)) {
					t.Errorf("the dead letter is %+v, want one from envoy naming %s and role %s and none of the message's text", letter, large.EventID, role)
				}
				requireOriginLetter(t, letter, "role "+role, letterText{hides: []string{sizedHolder}, role: true})
			}
		})
	}
}

func TestAnAcceptedKeptRepeatThatOutgrowsItsKeyTellsItsSender(t *testing.T) {
	t.Parallel()
	rig := newAdmittedSizedRig(t)
	const role, origin = "accepted-repeat", "notifications.github.acme.private.push"
	keep := bus.ForwardKeep(origin, bus.Keep{})
	store := func(length int) (contracts.Envelope, keptRoleCopy) {
		t.Helper()
		item := listenerCopy(role, sizedSender, "the message")
		item.Payload = sizedPayload(length)
		if frame, refusal := copyrules.ReadStoredFrame(origin, marshalListenerEnvelope(t, item)); refusal != "" || frame.Refusal() != "" {
			t.Fatalf("the repeat fixture is not accepted: %s", refusal)
		}
		kept, err := keepRoleMessage(rig.cfg, role, item, keep)
		if err != nil {
			t.Fatalf("keep the accepted fixture: %v", err)
		}
		return item, kept
	}
	calibration, _ := store(300)
	raw := rawCopy(t, rig.harness.client, bus.KeptRoleSubject(role), calibration.EventID)
	item, kept := store(sizedCap - storedBytes(raw.Header, raw.Data) + 300 - 1)
	cursor := mustJSON(t, bus.KeptRoleCursor{Kept: kept.sequence})
	if _, err := rig.harness.client.PublishCursorAt(t.Context(), bus.KeptRoleCursorSubject(role), cursor, 0); err != nil {
		t.Fatal(err)
	}
	_, err := keepRoleMessage(rig.cfg, role, item, keep)
	if !errors.Is(err, errRepeatTooLarge) || !originCopyTooLarge(err) {
		t.Fatalf("accepted repeat past its key's bound: %v; want errRepeatTooLarge and an origin-size refusal", err)
	}
	followStopped(t, rig.harness, "ses_sized_follower", origin)
	jetStreamDeliveryHandler(rig.cfg)(t.Context(), &natsgo.Msg{Subject: origin, Data: marshalListenerEnvelope(t, item)})
	rig.cfg.roleForwards.settled(t)
	requireOriginCopiesEnded(t, rig.harness, "WARN", originCopyLane, item.EventID, 1)
	letters := sentTo(t, rig.harness.client, sizedSender)
	if len(letters) != 1 {
		t.Fatalf("accepted repeated copy produced %d letters, want one", len(letters))
	}
	requireOriginLetter(t, letters[0], "role "+role, letterText{role: true, received: true})
}
