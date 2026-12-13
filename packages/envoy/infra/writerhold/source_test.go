package writerhold

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// sourceHold is a hub holding the protected streams, the declared mailbox and the consumer
// source of the row model's test declaration (testnats.SourceRows): the origin bucket, stamped
// with an envoy_stream_id, and the destination stream sourcing it through the first epoch's
// durable, with two admitted records copied and one origin record no filter admits. ctx declares
// the build's set, the mailbox's row and both source rows (declaredStreamsKey). The operator
// users hold natsgrant.Operator(phase) and the reads this fixture's preflight, census and drain
// proof send, which the production grants do not hold: both streams' info and messages, and the
// origin's consumer list and consumer info.
type sourceHold struct {
	ctx    context.Context
	hub    *grantHub
	admin  *nats.Conn
	js     nats.JetStreamContext
	source topology.ConsumerSource
}

// newSourceHold starts a sourceHold, the destination's two copies stored and the source drained.
func newSourceHold(t *testing.T) *sourceHold {
	t.Helper()
	stores := testnats.SourceRows(1)
	declared := slices.Clone(streamDeclarations(mailboxTestContext(t)))
	for _, store := range stores {
		declared = append(declared, streamset.Row(store, streamset.Settings{Replicas: 1}))
	}
	ctx := context.WithValue(t.Context(), declaredStreamsKey{}, declared)
	grant := mailboxTestGrant()
	grant.Publish = append(grant.Publish,
		"$JS.API.STREAM.INFO."+testnats.SourceOrigin, "$JS.API.STREAM.INFO."+testnats.SourceDestination,
		"$JS.API.STREAM.MSG.GET."+testnats.SourceOrigin, "$JS.API.STREAM.MSG.GET."+testnats.SourceDestination,
		"$JS.API.CONSUMER.INFO."+testnats.SourceOrigin+".*", "$JS.API.CONSUMER.LIST."+testnats.SourceOrigin)
	hub := startGrantHub(t, grant)
	admin, _, js := hub.admin(t)
	seedProtected(t, js)
	seedMailbox(t, admin, mailboxTestRow())
	for _, store := range stores {
		config := store.Config()
		if store.Name() == testnats.SourceOrigin {
			config.Metadata = map[string]string{topology.StreamIDMetadataKey: "test-origin-incarnation"}
		}
		testnats.CreateStreamOn(t, admin, config)
	}
	h := &sourceHold{ctx, hub, admin, js, *stores[1].ConsumerSource}
	h.makeEpoch(t, 1, 1)
	h.setSources(t, []topology.WireSource{h.source.Source(1)})
	for _, key := range []string{"h.alpha.beta", "h.sync", "excluded.tail"} {
		_, err := js.Publish("$KV."+testnats.SourceOriginBucket+"."+key, []byte(key))
		require.NoError(t, err)
	}
	testwait.Eventually(t, "the source to store both admitted records, excluding the origin's tail", func() bool {
		info, found, err := StreamInfo(ctx, admin, testnats.SourceDestination)
		return err == nil && found && info.State.Msgs == 2 && len(info.Sources) == 1 && info.Sources[0].Lag == 0 && info.Sources[0].Seq == 2 && info.Sources[0].Error == nil
	})
	return h
}

// makeEpoch has the admin make epoch's durable on the origin in the declared shape, from start.
func (h *sourceHold) makeEpoch(t *testing.T, epoch, start uint64) {
	t.Helper()
	config := h.source.Consumer(epoch, start, 1)
	require.NoError(t, streams.Request(h.ctx, h.admin, "$JS.API.CONSUMER.DURABLE.CREATE."+h.source.Origin+"."+config.Durable,
		map[string]any{"stream_name": h.source.Origin, "config": config, "action": "create"}, nil))
}

// setSources has the admin update the destination with sources in place of its own.
func (h *sourceHold) setSources(t *testing.T, sources []topology.WireSource) {
	t.Helper()
	info, found, err := StreamInfo(h.ctx, h.admin, testnats.SourceDestination)
	require.NoError(t, err)
	require.True(t, found)
	config := info.UpdateConfig(info.Config)
	config.Sources = sources
	require.NoError(t, streamset.StreamAPI(h.ctx, h.admin, "UPDATE", testnats.SourceDestination, config, nil))
}

// sourceHoldExact: the exact declared source passes the preflight, under the prepare grant, the
// census, the drain proof before the callback and the postcheck, each under the held grant; the
// origin and the destination are in the protected inventory. Moved to the second epoch from
// sequence 4, after the origin's last record, the proof binds to that epoch's start and copies.
func sourceHoldExact(t *testing.T) {
	h := newSourceHold(t)
	before, err := ReadProtectedStreams(h.ctx, h.hub.operator(t, natsgrant.OperatorPhasePrepare), nil)
	require.NoError(t, err, "the preflight refused the declared source")
	require.Contains(t, protectedStreamNames(h.ctx), testnats.SourceOrigin, "the origin left the protected inventory")
	require.True(t, isProtectedStream(h.ctx, testnats.SourceDestination), "the destination left the protected inventory")
	held := h.hub.operator(t, natsgrant.OperatorPhaseHeld)
	_, err = TakeCensus(h.ctx, held, presentStreams(before), nil)
	require.NoError(t, err, "the census refused the declared source")
	before, err = readBeforeChange(h.ctx, held, protectedStreamNames(h.ctx), nil)
	require.NoError(t, err, "the leader did not prove the filtered boundary drained")
	_, err = Postcheck(h.ctx, held, before, nil)
	require.NoError(t, err, "the postcheck refused the declared source")

	// The next epoch begins after the old origin records, and must not re-prove them as its own.
	h.makeEpoch(t, 2, 4)
	h.setSources(t, []topology.WireSource{h.source.Source(2)})
	_, err = h.js.Publish("$KV."+testnats.SourceOriginBucket+".h.next.epoch", []byte("next epoch"))
	require.NoError(t, err)
	testwait.Eventually(t, "epoch two to hold its first copy", func() bool {
		info, _, err := StreamInfo(h.ctx, h.admin, testnats.SourceDestination)
		return err == nil && len(info.Sources) == 1 && info.Sources[0].Seq == 4 && info.Sources[0].Lag == 0
	})
	_, err = readBeforeChange(h.ctx, held, protectedStreamNames(h.ctx), nil)
	require.NoError(t, err, "the drain proof used the previous epoch's boundary")
}

// sourceHoldMismatch plants one change of the exact source and requires the preflight, the
// census and the postcheck each to refuse the destination with today's words: another origin,
// consumer or transform, the epoch's consumer filtering another subject, a second source, and,
// in a forwarded copy of the real answers since nats-server refuses them in an update, a start
// sequence of the source's own, a mirror or message schedules.
func sourceHoldMismatch(t *testing.T, change string) {
	h := newSourceHold(t)
	before, err := ReadProtectedStreams(h.ctx, h.admin, nil)
	require.NoError(t, err)
	planted := h.source.Source(1)
	conn := h.admin
	switch change {
	case "origin":
		planted.Name = "KV_envoy_test_other"
	case "consumer":
		planted.Consumer.Name = "other_1"
	case "transform":
		planted.SubjectTransforms[1].Destination = "test.context.moved"
	case "filter":
		config := h.source.Consumer(1, 1, 1)
		config.FilterSubjects = []string{"$KV." + testnats.SourceOriginBucket + ".h.sync"}
		_, err := h.js.UpdateConsumer(testnats.SourceOrigin, &config)
		require.NoError(t, err)
	case "second source":
		h.setSources(t, []topology.WireSource{planted, {StreamSource: nats.StreamSource{Name: testnats.SourceOrigin, FilterSubject: "$KV." + testnats.SourceOriginBucket + ".excluded.>"}}})
	case "start", "mirror", "schedule":
		// The server rejects some combinations on update. A forwarding responder changes only
		// that field of its real STREAM.INFO/LIST answers, never the admission result.
		conn = h.forward(t, func(subject string, answer map[string]json.RawMessage) {
			sourceHoldEditInfos(t, subject, answer, func(info map[string]json.RawMessage) {
				var config map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(info["config"], &config))
				switch change {
				case "start":
					planted.OptStartSeq = 2
					config["sources"] = sourceHoldJSON(t, []topology.WireSource{planted})
				case "mirror":
					config["mirror"] = sourceHoldJSON(t, nats.StreamSource{Name: testnats.SourceOrigin})
				case "schedule":
					config["allow_msg_schedules"] = json.RawMessage("true")
				}
				info["config"] = sourceHoldJSON(t, config)
			})
		})
	}
	if change == "origin" || change == "consumer" || change == "transform" {
		h.setSources(t, []topology.WireSource{planted})
	}
	for _, reading := range []struct {
		step string
		read func() error
	}{
		{StepPreflight, func() error { _, err := ReadProtectedStreams(h.ctx, conn, nil); return err }},
		{StepCensus, func() error { _, err := TakeCensus(h.ctx, conn, presentStreams(before), nil); return err }},
		{StepPostcheck, func() error { _, err := Postcheck(h.ctx, conn, before, nil); return err }},
	} {
		t.Run(reading.step, func(t *testing.T) {
			err := reading.read()
			requireRefusal(t, err, reading.step, testnats.SourceDestination)
			if change != "mirror" && change != "schedule" {
				require.ErrorContains(t, err, "sources from")
			}
		})
	}
}

// sourceHoldCollision narrows the destination's deployed subjects to test.context.sync, so that
// nats-server takes another stream on test.context.*.*, the destination language of the source's
// first transform: a protected KV_ stream or an unprotected one. The exact source is then refused
// at the preflight, the census and the postcheck, naming the overlap.
func sourceHoldCollision(t *testing.T, collision string) {
	h := newSourceHold(t)
	before, err := ReadProtectedStreams(h.ctx, h.admin, nil)
	require.NoError(t, err)
	info, err := h.js.StreamInfo(testnats.SourceDestination)
	require.NoError(t, err)
	info.Config.Subjects = []string{"test.context.sync"}
	whole, _, err := StreamInfo(h.ctx, h.admin, testnats.SourceDestination)
	require.NoError(t, err)
	require.NoError(t, streamset.StreamAPI(h.ctx, h.admin, "UPDATE", testnats.SourceDestination, whole.UpdateConfig(info.Config), nil))
	const collided = "test.context.*.*"
	name := "OTHER"
	if collision == "protected" {
		name = "KV_test_collision"
	}
	testnats.CreateStreamOn(t, h.admin, nats.StreamConfig{Name: name, Subjects: []string{collided}, Storage: nats.MemoryStorage})
	_, err = ReadProtectedStreams(h.ctx, h.admin, nil)
	requireRefusal(t, err, StepPreflight, testnats.SourceDestination, "overlaps", collided)
	_, err = TakeCensus(h.ctx, h.admin, presentStreams(before), nil)
	requireRefusal(t, err, StepCensus, testnats.SourceDestination, "overlaps", collided)
	_, err = Postcheck(h.ctx, h.admin, before, nil)
	requireRefusal(t, err, StepPostcheck, testnats.SourceDestination, "overlaps", collided)
}

// forward relays the real server's API replies, editing only the fault under test. All requests
// retain their bodies, so record enumeration and paged inventory still exercise the real store.
func (h *sourceHold) forward(t *testing.T, edit func(string, map[string]json.RawMessage)) *nats.Conn {
	t.Helper()
	_, url := testnats.StartConfig(t, "", nil, true)
	responder, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(responder.Close)
	_, err = responder.Subscribe("$JS.API.>", func(msg *nats.Msg) {
		reply, err := h.admin.RequestWithContext(testwait.Context(t), msg.Subject, msg.Data)
		if err != nil {
			_ = msg.Respond(sourceHoldJSON(t, map[string]any{"error": map[string]any{"code": 503, "description": err.Error()}}))
			return
		}
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			_ = msg.Respond(reply.Data)
			return
		}
		edit(msg.Subject, answer)
		_ = msg.Respond(sourceHoldJSON(t, answer))
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	conn, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

// sourceHoldJSON is value as JSON.
func sourceHoldJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(value)
	require.NoError(t, err)
	return body
}

// sourceHoldEditInfos applies edit to the destination's info in a STREAM.INFO or STREAM.LIST
// answer.
func sourceHoldEditInfos(t *testing.T, subject string, answer map[string]json.RawMessage, edit func(map[string]json.RawMessage)) {
	t.Helper()
	if subject == "$JS.API.STREAM.INFO."+testnats.SourceDestination {
		edit(answer)
	}
	if subject == "$JS.API.STREAM.LIST" {
		var listed []map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(answer["streams"], &listed))
		for _, info := range listed {
			var config nats.StreamConfig
			require.NoError(t, json.Unmarshal(info["config"], &config))
			if config.Name == testnats.SourceDestination {
				edit(info)
			}
		}
		answer["streams"] = sourceHoldJSON(t, listed)
	}
}

// sourceHoldProvenance is raw, a copy's headers, with edit applied to the fields of its
// Nats-Stream-Source: the source's index name, the origin sequence, the filters, the
// destinations, the origin subject and the origin's identity.
func sourceHoldProvenance(t *testing.T, raw []byte, edit func([]string)) []byte {
	t.Helper()
	headers, err := nats.DecodeHeadersMsg(raw)
	require.NoError(t, err)
	fields := strings.Split(headers.Get("Nats-Stream-Source"), " ")
	require.Len(t, fields, 6, "the copy's Nats-Stream-Source %q", headers.Get("Nats-Stream-Source"))
	edit(fields)
	headers.Set("Nats-Stream-Source", strings.Join(fields, " "))
	var encoded strings.Builder
	encoded.WriteString("NATS/1.0\r\n")
	for key, values := range headers {
		for _, value := range values {
			encoded.WriteString(key + ": " + value + "\r\n")
		}
	}
	encoded.WriteString("\r\n")
	return []byte(encoded.String())
}

// sourceHoldDrainFailure runs the drain proof RunHeld runs right before its change callback
// (readBeforeChange) through a forwarded copy of the drained hub's real answers: unchanged, it
// passes; with one fault planted in the destination leader's answers, it refuses, so RunHeld
// returns before the callback. The faults: lag 3; no source state; a source error; a source never
// heard from; no copy of any record; no copy of the first record while the later one, the lag and
// the leader's last copied sequence say drained; and copies whose provenance names another origin
// incarnation or another epoch's consumer.
func sourceHoldDrainFailure(t *testing.T, fault string) {
	h := newSourceHold(t)
	var enabled atomic.Bool
	conn := h.forward(t, func(subject string, answer map[string]json.RawMessage) {
		if !enabled.Load() {
			return
		}
		if subject == "$JS.API.STREAM.INFO."+testnats.SourceDestination {
			var state []map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(answer["sources"], &state))
			switch fault {
			case "lag above zero":
				state[0]["lag"] = json.RawMessage("3")
			case "unreadable lag":
				delete(answer, "sources")
				return
			case "source error":
				state[0]["error"] = sourceHoldJSON(t, nats.APIError{Code: 503, ErrorCode: 10008, Description: "source unavailable"})
			case "inactive source":
				state[0]["active"] = json.RawMessage("-1")
			}
			answer["sources"] = sourceHoldJSON(t, state)
		}
		if subject != "$JS.API.STREAM.MSG.GET."+testnats.SourceDestination || answer["message"] == nil {
			return
		}
		var record sourceMessage
		require.NoError(t, json.Unmarshal(answer["message"], &record))
		switch {
		case fault == "unproved boundary", fault == "missing earlier copy" && record.Seq == 1:
			delete(answer, "message")
			answer["error"] = sourceHoldJSON(t, nats.APIError{Code: 404, ErrorCode: 10037, Description: "message not found"})
		case fault == "wrong incarnation":
			record.Header = sourceHoldProvenance(t, record.Header, func(fields []string) { fields[5] = sourceHash("another incarnation") })
			answer["message"] = sourceHoldJSON(t, record)
		case fault == "wrong epoch":
			record.Header = sourceHoldProvenance(t, record.Header, func(fields []string) {
				fields[0] = testnats.SourceOrigin + ":C=" + sourceHash(h.source.ConsumerName(2))
			})
			answer["message"] = sourceHoldJSON(t, record)
		}
	})
	_, err := readBeforeChange(h.ctx, conn, protectedStreamNames(h.ctx), nil)
	require.NoError(t, err, "control: the forwarded answers of the drained hub prove no drain")
	enabled.Store(true)
	_, err = readBeforeChange(h.ctx, conn, protectedStreamNames(h.ctx), nil)
	want := map[string]string{
		"lag above zero": "lag is 3", "unreadable lag": "unreadable lag", "source error": "source error", "inactive source": "inactive source",
	}[fault]
	if want == "" {
		want = "unproved boundary"
	}
	requireRefusal(t, err, StepPreflight, testnats.SourceDestination, want)
}

// sourceHoldCopies makes a head write and a sync write during the held change. With the drain
// baseline, both physical copies are counted; the preflight's reading alone authorizes neither.
func sourceHoldCopies(t *testing.T, baseline bool) {
	h := newSourceHold(t)
	prepare := h.hub.operator(t, natsgrant.OperatorPhasePrepare)
	before, err := ReadProtectedStreams(h.ctx, prepare, nil)
	require.NoError(t, err)
	held := h.hub.operator(t, natsgrant.OperatorPhaseHeld)
	if baseline {
		before, err = readBeforeChange(h.ctx, held, protectedStreamNames(h.ctx), nil)
		require.NoError(t, err)
	}
	h.writeDuringChange(t)
	_, err = Postcheck(h.ctx, held, before, sourceHoldWrites())
	if baseline {
		require.NoError(t, err, "the postcheck did not account for the head and sync copies")
	} else {
		requireRefusal(t, err, StepPostcheck, testnats.SourceDestination, "last_seq", "command's 0 writes")
	}
}

// writeDuringChange makes two origin writes after step 1, each with a header the copy must keep,
// and waits for both copies: a new head key and the fixture's sync key again. No later write
// replaces either new origin record, so the postcheck can still read the record each copy names.
func (h *sourceHold) writeDuringChange(t *testing.T) {
	t.Helper()
	for _, key := range []string{"h.during.change", "h.sync"} {
		message := nats.NewMsg("$KV." + testnats.SourceOriginBucket + "." + key)
		message.Header.Set("Test-Copied-Header", key)
		message.Data = []byte("held change: " + key)
		_, err := h.js.PublishMsg(message)
		require.NoError(t, err)
	}
	testwait.Eventually(t, "the held change's head and sync copies to land", func() bool {
		info, err := h.js.StreamInfo(testnats.SourceDestination)
		return err == nil && info.State.LastSeq == 4 && info.State.Msgs == 4
	})
}

// sourceHoldWrites is the command's independent account of writeDuringChange: two writes to the
// origin, one replacing the existing sync key, and no claimed destination write.
func sourceHoldWrites() map[string]Change {
	return map[string]Change{testnats.SourceOrigin: {Kind: ChangeKept, Writes: 2, Replaced: 1}}
}

// sourceHoldCopyFailure edits only a destination record's real STREAM.MSG.GET answer during
// Postcheck, after an unchanged forwarded run has accounted for both copies. The epoch,
// incarnation, payload and original-subject faults retain an otherwise real source header;
// the headerless record must remain an unexplained write, not acquire a copy allowance.
func sourceHoldCopyFailure(t *testing.T, fault string) {
	h := newSourceHold(t)
	var enabled atomic.Bool
	conn := h.forward(t, func(subject string, answer map[string]json.RawMessage) {
		if !enabled.Load() || subject != "$JS.API.STREAM.MSG.GET."+testnats.SourceDestination || answer["message"] == nil {
			return
		}
		var record sourceMessage
		require.NoError(t, json.Unmarshal(answer["message"], &record))
		if record.Seq != 3 {
			return
		}
		switch fault {
		case "wrong epoch":
			record.Header = sourceHoldProvenance(t, record.Header, func(fields []string) {
				fields[0] = testnats.SourceOrigin + ":C=" + sourceHash(h.source.ConsumerName(2))
			})
		case "wrong incarnation":
			record.Header = sourceHoldProvenance(t, record.Header, func(fields []string) { fields[5] = sourceHash("another incarnation") })
		case "different payload":
			record.Data = []byte("not the origin record")
		case "unmapped original subject":
			record.Header = sourceHoldProvenance(t, record.Header, func(fields []string) {
				fields[4] = "$KV." + testnats.SourceOriginBucket + ".h.other.subject"
			})
		case "no source header":
			record.Header = nil
		}
		answer["message"] = sourceHoldJSON(t, record)
	})
	before, err := readBeforeChange(h.ctx, conn, protectedStreamNames(h.ctx), nil)
	require.NoError(t, err)
	h.writeDuringChange(t)
	_, err = Postcheck(h.ctx, conn, before, sourceHoldWrites())
	require.NoError(t, err, "control: the unchanged forwarded records must account for both copies")
	enabled.Store(true)
	_, err = Postcheck(h.ctx, conn, before, sourceHoldWrites())
	want := map[string]string{
		"wrong epoch":               "not epoch 1's declared route",
		"wrong incarnation":         "origin incarnation",
		"different payload":         "payload or copied headers",
		"unmapped original subject": "do not map",
		"no source header":          "last_seq",
	}[fault]
	requireRefusal(t, err, StepPostcheck, testnats.SourceDestination, want)
}

// sourceHoldEpochSwitch moves the deployed source to epoch two, starting after the origin's
// last record, between step 1 and Postcheck. With no write or new copy to change either stream's
// counters, only the bound epoch check detects the switch.
func sourceHoldEpochSwitch(t *testing.T) {
	h := newSourceHold(t)
	held := h.hub.operator(t, natsgrant.OperatorPhaseHeld)
	before, err := readBeforeChange(h.ctx, held, protectedStreamNames(h.ctx), nil)
	require.NoError(t, err)
	_, err = Postcheck(h.ctx, held, before, nil)
	require.NoError(t, err, "control: the unchanged epoch passes")
	h.makeEpoch(t, 2, 4)
	h.setSources(t, []topology.WireSource{h.source.Source(2)})
	_, err = Postcheck(h.ctx, held, before, nil)
	requireRefusal(t, err, StepPostcheck, testnats.SourceDestination, "epoch is 2", "proved epoch 1")
}

// sourceHoldOriginChanged changes only the origin's envoy_stream_id in Postcheck's forwarded
// STREAM.INFO answers, with no new record. Its counters stay unchanged, but its identity no
// longer matches the drain proof; the destination's admission must use that same origin read.
func sourceHoldOriginChanged(t *testing.T) {
	h := newSourceHold(t)
	var enabled atomic.Bool
	conn := h.forward(t, func(subject string, answer map[string]json.RawMessage) {
		if !enabled.Load() || subject != "$JS.API.STREAM.INFO."+testnats.SourceOrigin {
			return
		}
		var config map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(answer["config"], &config))
		var metadata map[string]string
		require.NoError(t, json.Unmarshal(config["metadata"], &metadata))
		metadata[topology.StreamIDMetadataKey] = "different-origin-incarnation"
		config["metadata"] = sourceHoldJSON(t, metadata)
		answer["config"] = sourceHoldJSON(t, config)
	})
	before, err := readBeforeChange(h.ctx, conn, protectedStreamNames(h.ctx), nil)
	require.NoError(t, err)
	_, err = Postcheck(h.ctx, conn, before, nil)
	require.NoError(t, err, "control: the unchanged origin passes")
	enabled.Store(true)
	_, err = Postcheck(h.ctx, conn, before, nil)
	requireRefusal(t, err, StepPostcheck, testnats.SourceDestination, "different-origin-incarnation", "test-origin-incarnation")
}

// sourceHoldUnboundReading changes one field of only the first destination STREAM.INFO answer,
// readStreams' step-1 reading. The subsequent drain proof sees the real state throughout, so its
// passing boundary cannot authorize that different reading. Removing the binding makes this
// refusal row fail, even though the drain proof itself still passes.
func sourceHoldUnboundReading(t *testing.T, field string) {
	h := newSourceHold(t)
	var enabled atomic.Bool
	var reads atomic.Uint32
	conn := h.forward(t, func(subject string, answer map[string]json.RawMessage) {
		if !enabled.Load() || subject != "$JS.API.STREAM.INFO."+testnats.SourceDestination || reads.Add(1) != 1 {
			return
		}
		if field == "created" {
			var created time.Time
			require.NoError(t, json.Unmarshal(answer["created"], &created))
			answer["created"] = sourceHoldJSON(t, created.Add(time.Second))
			return
		}
		var state nats.StreamState
		require.NoError(t, json.Unmarshal(answer["state"], &state))
		if field == "last_seq" {
			state.LastSeq--
		} else {
			state.Msgs--
		}
		answer["state"] = sourceHoldJSON(t, state)
	})
	_, err := readBeforeChange(h.ctx, conn, protectedStreamNames(h.ctx), nil)
	require.NoError(t, err, "control: unchanged step 1 and drain proof readings bind")
	enabled.Store(true)
	_, err = readBeforeChange(h.ctx, conn, protectedStreamNames(h.ctx), nil)
	requireRefusal(t, err, StepPreflight, testnats.SourceDestination, "unproved boundary", "step 1")
}
