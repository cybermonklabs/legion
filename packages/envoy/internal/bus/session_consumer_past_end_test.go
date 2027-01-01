package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

const clampedStartLine = "session consumer start past the stream's end, created at the stream's first sequence"

const pastTheEnd = 1 << 20

func sessionConsumersLogging(t *testing.T) (*Client, *SessionConsumers, *capturedLogs) {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	logs := captureLogs()
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, logs.logger, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers, logs
}

func sessionLines(t *testing.T, logs *capturedLogs, message, sessionID string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(logs.String()) {
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var record map[string]any
		if err := decoder.Decode(&record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if record["msg"] == message && record["session_id"] == sessionID {
			lines = append(lines, record)
		}
	}
	return lines
}

func requireOneLine(t *testing.T, logs *capturedLogs, level, message, sessionID string, want map[string]any) {
	t.Helper()
	lines := sessionLines(t, logs, message, sessionID)
	if len(lines) != 1 {
		t.Errorf("the log holds %d lines %q for session %s, want exactly one: %v", len(lines), message, sessionID, lines)
		return
	}
	line := lines[0]
	if line["level"] != level {
		t.Errorf("the line %q for session %s is at level %v, want %s", message, sessionID, line["level"], level)
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		value := want[key]
		if number, ok := value.(uint64); ok {
			value = json.Number(strconv.FormatUint(number, 10))
		}
		if line[key] != value {
			t.Errorf("the line %q for session %s has %s = %v, want %v", message, sessionID, key, line[key], value)
		}
	}
}

func streamStateOf(t *testing.T, consumers *SessionConsumers) sessionStreamState {
	t.Helper()
	ctx := testwait.Context(t)
	var state sessionStreamState
	if err := madeAgainOnceBack(ctx, func() (err error) {
		state, err = consumers.streamState(ctx)
		return err
	}); err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	return state
}

func lastSeqOf(t *testing.T, consumers *SessionConsumers) uint64 {
	t.Helper()
	return streamStateOf(t, consumers).lastSeq
}

func requireConsumerStart(t *testing.T, consumers *SessionConsumers, sessionID string, want uint64, why string) {
	t.Helper()
	ctx := testwait.Context(t)
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, sessionID)
		return err
	}); err != nil {
		t.Fatalf("info of %s: %v", sessionID, err)
	}
	if info.Config.OptStartSeq != want {
		t.Errorf("the server reports the consumer of %s starting at %d, want %d: %s", sessionID, info.Config.OptStartSeq, want, why)
	}
}

func requireNext(t *testing.T, pull *SessionPull, seq uint64, why string) SessionMessage {
	t.Helper()
	msg, err := pull.Next(testwait.Context(t))
	if err != nil {
		t.Fatalf("consumer %s handed over nothing (%v), want the message stored at %d: %s", pull.name, err, seq, why)
	}
	if msg.StreamSeq != seq {
		t.Fatalf("consumer %s handed over the message stored at %d, want the one at %d: %s", pull.name, msg.StreamSeq, seq, why)
	}
	return msg
}

func createAsAnEarlierBuild(t *testing.T, consumers *SessionConsumers, sessionID string, subjects []string, past uint64) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	name, filters, err := sessionConsumerTarget(sessionID, subjects)
	if err != nil {
		t.Fatalf("name the consumer of %s: %v", sessionID, err)
	}
	lastSeq := lastSeqOf(t, consumers)
	config := jetstream.ConsumerConfig{
		Durable:       name,
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   lastSeq + past,
	}
	consumers.applySettings(&config, filters)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.upsert(ctx, name, config, "create")
		return err
	}); err != nil {
		t.Fatalf("create the consumer of %s at %d: %v", sessionID, lastSeq+past, err)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, sessionID)
		return err
	}); err != nil {
		t.Fatalf("info of %s: %v", sessionID, err)
	}
	t.Logf("consumer %s created at %d, the stream's last sequence being %d: the server reports its ack floor as %d and its last delivery as %d, and the floor this package reads from that is %d",
		name, info.Config.OptStartSeq, lastSeq, info.AckFloor.Stream, info.Delivered.Stream, ackFloor(info))
	return lastSeq
}

// If this test fails because it is brittle, delete it.
func TestASessionConsumerIsNeverCreatedPastTheStreamsEnd(t *testing.T) {
	t.Parallel()
	owner, consumers, logs := sessionConsumersLogging(t)
	ctx := testwait.Context(t)
	for i := range 5 {
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_past_end_bystander"), fmt.Sprintf("bystander %d", i))
	}
	id := streamIDOf(t, consumers)

	for _, tc := range []struct {
		name    string
		session string
		source  func(t *testing.T, session string, lastSeq uint64) (startSeq, asked uint64)
	}{
		{
			name:    "a caller's start",
			session: "ses_past_end_caller",
			source: func(_ *testing.T, _ string, lastSeq uint64) (uint64, uint64) {
				return lastSeq + pastTheEnd + 1, lastSeq + pastTheEnd + 1
			},
		},
		{
			name:    "a pending restart start",
			session: "ses_past_end_pending",
			source: func(_ *testing.T, session string, lastSeq uint64) (uint64, uint64) {
				name, _ := SessionConsumerName(session)
				consumers.setPendingStart(name, lastSeq+pastTheEnd)
				return 0, lastSeq + pastTheEnd
			},
		},
		{
			name:    "a resume record past the end",
			session: "ses_past_end_record",
			source: func(t *testing.T, session string, lastSeq uint64) (uint64, uint64) {
				record, err := json.Marshal(SessionResumeRecord{Floor: lastSeq + pastTheEnd, StreamID: id})
				if err != nil {
					t.Fatalf("marshal the resume record of %s: %v", session, err)
				}
				publishStored(t, owner, SessionResumeSubject(session), string(record))
				return 0, lastSeq + pastTheEnd + 1
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := contracts.LegacyAgentSubject(tc.session)
			var stored []uint64
			for i := range 3 {
				stored = append(stored, publishStored(t, owner, agent, fmt.Sprintf("stored before the create %d", i)))
			}
			state := streamStateOf(t, consumers)
			first, lastSeq := state.firstSeq, state.lastSeq
			if first != 1 {
				t.Fatalf("the stream's first sequence is %d, want 1, the first bystander's: the case needs a first sequence below the messages it stored at %v", first, stored)
			}
			startSeq, asked := tc.source(t, tc.session, lastSeq)
			lastSeq = lastSeqOf(t, consumers)
			var start SessionConsumerStart
			if err := madeAgainOnceBack(ctx, func() (err error) {
				start, err = consumers.Ensure(ctx, tc.session, []string{agent}, startSeq)
				return err
			}); err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if want := (SessionConsumerStart{Name: fixedName(t, tc.session), Created: true, StartSeq: first, Clamped: true, StreamID: id, AckFloor: first - 1, FirstSeq: first, LastSeq: lastSeq,
				CreatedAt: consumerInfo(t, consumers, tc.session).Created}); differ(start, want) {
				t.Errorf("Ensure asked for a start of %d, past the stream's last sequence %d = %+v; want %+v, the consumer created at the stream's first sequence", asked, lastSeq, start, want)
			}
			requireConsumerStart(t, consumers, tc.session, first, "the stream's first sequence")
			requireOneLine(t, logs, "WARN", clampedStartLine, tc.session, map[string]any{
				"asked_start":     asked,
				"stream_last_seq": lastSeq,
				"stream_id":       id,
				"consumer_start":  first,
			})

			written := publishStored(t, owner, agent, "written after the create")
			if written != lastSeq+1 {
				t.Fatalf("the message was stored at %d, want %d: something else was stored since the create read the stream", written, lastSeq+1)
			}
			pull := pullSession(t, consumers, tc.session)
			for _, seq := range stored {
				requireNext(t, pull, seq,
					"a message stored on the session's agent subject before the create; a consumer created past the stream's end, or at the sequence after its last, skips it")
			}
			requireNext(t, pull, written,
				"the first message stored after the create; a consumer created past the stream's end skips it")
		})
	}

	for _, tc := range []struct {
		name    string
		session string
		start   func(lastSeq uint64) uint64
	}{
		{"a caller's start inside the stream", "ses_past_end_inside", func(lastSeq uint64) uint64 { return lastSeq }},
		{"a caller's start at the sequence after the stream's last", "ses_past_end_at_end", func(lastSeq uint64) uint64 { return lastSeq + 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lastSeq := lastSeqOf(t, consumers)
			want := tc.start(lastSeq)
			var start SessionConsumerStart
			if err := madeAgainOnceBack(ctx, func() (err error) {
				start, err = consumers.Ensure(ctx, tc.session, []string{contracts.LegacyAgentSubject(tc.session)}, want)
				return err
			}); err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if !start.Created || start.StartSeq != want || start.Clamped {
				t.Errorf("Ensure asked for a start of %d, the stream's last sequence being %d = %+v; want the consumer created there with Clamped false, which is not past the stream's end", want, lastSeq, start)
			}
			requireConsumerStart(t, consumers, tc.session, want, "the start asked, which is not past the stream's end")
			if lines := sessionLines(t, logs, clampedStartLine, tc.session); len(lines) != 0 {
				t.Errorf("the log holds %v for session %s, whose start %d is not past the stream's last sequence %d; want no line", lines, tc.session, want, lastSeq)
			}
		})
	}
}

func TestAFreshCreatePastTheStreamsEndAnswersClamped(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_fresh_past_end"
	agent := contracts.LegacyAgentSubject(session)
	stored := publishStored(t, owner, agent, "stored before the create")
	state := streamStateOf(t, consumers)
	asked := state.lastSeq + pastTheEnd
	if _, err := store.Write(ctx, session, consumernames.Record{Start: asked}, 0); err != nil {
		t.Fatalf("write the record of %s at %d: %v", session, asked, err)
	}
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !start.Created || start.StartSeq != state.firstSeq || !start.Clamped {
		t.Errorf("Ensure in the fresh mode of a record at %d, past the stream's last sequence %d = %+v; want a fresh name created at the stream's first sequence %d, answered Clamped", asked, state.lastSeq, start, state.firstSeq)
	}
	if record := selectionRecord(t, store, session); record.Current != start.Name || record.Start != state.firstSeq {
		t.Errorf("the record after the create is %+v; want %s current at %d", record, start.Name, state.firstSeq)
	}
	requireNext(t, pullSessionNamed(t, consumers, session, start.Name), stored,
		"the message stored on the session's agent subject before the create; a consumer created past the stream's end skips it")
}

func TestASequencePastAStaleStreamReadIsJudgedAgainstASecondRead(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	for i := range 3 {
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_past_stream_end"), fmt.Sprintf("stored %d", i))
	}
	live := streamStateOf(t, consumers)
	if live.lastSeq < 3 {
		t.Fatalf("the stream's last sequence is %d, want at least 3, the messages stored above: the case needs a read it can lower", live.lastSeq)
	}
	stale := live
	stale.lastSeq = live.lastSeq - 2

	for _, seq := range []uint64{live.lastSeq, live.lastSeq + 1} {
		var read sessionStreamState
		var past bool
		if err := madeAgainOnceBack(ctx, func() (err error) {
			read, past, err = consumers.pastStreamEnd(ctx, "ses_past_stream_end", stale, seq)
			return err
		}); err != nil {
			t.Fatalf("pastStreamEnd of %d against a read that ends at %d: %v", seq, stale.lastSeq, err)
		}
		if past {
			t.Errorf("pastStreamEnd of %d against a read that ends at %d = past the end; want it judged against the stream's own end %d, which it is not past", seq, stale.lastSeq, live.lastSeq)
		}
		if read.at, read.stored = live.at, live.stored; read != live {
			t.Errorf("pastStreamEnd of %d against a read that ends at %d answered the read %+v; want %+v, the second read it made, whose last sequence is the stream's own", seq, stale.lastSeq, read, live)
		}
	}

	consumers.pastEndWait = 200 * time.Millisecond
	beyond := live.lastSeq + 2
	var read sessionStreamState
	var past bool
	if err := madeAgainOnceBack(ctx, func() (err error) {
		read, past, err = consumers.pastStreamEnd(ctx, "ses_past_stream_end", stale, beyond)
		return err
	}); err != nil {
		t.Fatalf("pastStreamEnd of %d, past the stream's end: %v", beyond, err)
	}
	if !past {
		t.Errorf("pastStreamEnd of %d = not past the end, the stream's last sequence being %d; want it past the end", beyond, live.lastSeq)
	}
	if read.at, read.stored = live.at, live.stored; read != live {
		t.Errorf("pastStreamEnd of %d answered the read %+v; want %+v, the last read it made", beyond, read, live)
	}

	consumers.pastEndWait = time.Hour
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if wait := consumers.pastEndWaitWithin(bounded); wait > 5*time.Second {
		t.Errorf("pastStreamEnd may wait %v under a context with 10 s left; want at most half of it, 5 s", wait)
	}
}
