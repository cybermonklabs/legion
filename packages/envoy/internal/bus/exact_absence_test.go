package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type exactAbsenceStream struct {
	js    natsgo.JetStreamContext
	info  *bustest.StreamInfoReplies
	id    string
	epoch int64
}

type exactAbsenceRig struct {
	*exactAbsenceStream
	client *bus.Client
	fault  *bustest.UnreadableReads
}

func newExactAbsenceStream(t *testing.T) *exactAbsenceStream {
	t.Helper()
	uri := testnats.URL(t)
	cfg := bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{Replicas: 1})
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= 9; seq++ {
		if ack, err := js.Publish("notifications.agent.ses_exact_absence", []byte("stored")); err != nil || ack.Sequence != seq {
			t.Fatalf("store sequence %d: %+v, %v", seq, ack, err)
		}
	}
	if err := js.DeleteMsg(bus.Stream, 2); err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return &exactAbsenceStream{js: js, info: bustest.StartStreamInfoReplies(t, uri),
		id: cfg.Metadata[bus.StreamIDMetadataKey], epoch: bus.StreamEpoch(stream.Created)}
}

func newExactAbsenceRig(t *testing.T) *exactAbsenceRig {
	t.Helper()
	stream := newExactAbsenceStream(t)
	fault := bustest.StartUnreadableReads(t, stream.info.URL())
	client := bustest.Client(t, fault.URL(), bustest.Answered(t)...)
	return &exactAbsenceRig{exactAbsenceStream: stream, client: client, fault: fault}
}

func (s *exactAbsenceStream) binding(ci bool) bus.SequenceBinding {
	if ci {
		return bus.SequenceBinding{Epoch: s.epoch}
	}
	return bus.SequenceBinding{StreamID: s.id}
}

func (r *exactAbsenceRig) read(t *testing.T, ci bool, seq uint64) bus.SequenceResult {
	t.Helper()
	result := r.client.ReadSequencePresence(testwait.Context(t), bus.Stream, r.binding(ci), []bus.SequenceTarget{{Sequence: seq}})
	if len(result) != 1 || result[0].Sequence != seq {
		t.Fatalf("exact batch returned %+v for sequence %d", result, seq)
	}
	return result[0]
}

func (s *exactAbsenceStream) clientThrough(t *testing.T, subject string, rewrite func([]byte) ([]byte, error), options ...bus.ConnectOption) (*testnats.UnansweredRelay, *bus.Client) {
	t.Helper()
	var relay *testnats.UnansweredRelay
	if rewrite == nil {
		relay = testnats.StartUnansweredRelayOn(t, s.info.URL(), subject)
	} else {
		relay = testnats.StartPublishRewriteRelayOn(t, s.info.URL(), subject, rewrite)
	}
	return relay, bustest.Client(t, relay.URL(), bustest.Answered(t, options...)...)
}

func TestExactSequenceUnreadableTargetIsNotAbsent(t *testing.T) {
	t.Parallel()
	for _, ci := range []bool{false, true} {
		name := "stored_presence"
		if ci {
			name = "ci_missing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newExactAbsenceRig(t)
			rig.fault.Fail(bustest.SequenceRead, "", -1)
			if result := rig.read(t, ci, 4); result.Presence != bus.SequenceUnknown || result.Err == nil {
				t.Errorf("unreadable stored target with unrelated hole: %+v; want unknown", result)
			}
			if detailed := rig.info.Detailed(); detailed != 1 {
				t.Errorf("unreadable target used %d detailed snapshots, want one", detailed)
			}
			rig.fault.Heal()
			before := rig.info.Detailed()
			if result := rig.read(t, ci, 4); result.Presence != bus.SequencePresent || result.Err != nil {
				t.Errorf("healed target: %+v; want present", result)
			}
			if got := rig.info.Detailed() - before; got != 0 {
				t.Errorf("positive exact GET used %d detailed snapshots, want zero", got)
			}
		})
	}
}

func TestExactSequenceAbsenceRequiresCompleteFinalMetadata(t *testing.T) {
	t.Parallel()
	for _, row := range bustest.ExactAbsenceCases() {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			rig := newExactAbsenceRig(t)
			rig.fault.Fail(bustest.SequenceRead, "", -1)
			rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
				if !detailed {
					return data, nil
				}
				return row.Rewrite(data)
			})
			for _, ci := range []bool{false, true} {
				if ci && row.PresenceOnly || !ci && row.CIOnly {
					continue
				}
				target := bus.SequenceTarget{Sequence: 4}
				if ci {
					target.ReceiptSequence = 6
				}
				results := rig.client.ReadSequencePresence(testwait.Context(t), bus.Stream, rig.binding(ci), []bus.SequenceTarget{target})
				want := bus.SequenceUnknown
				if row.Absent {
					want = bus.SequenceAbsent
				}
				if len(results) != 1 || results[0].Presence != want || (results[0].Err == nil) != row.Absent {
					t.Errorf("ci=%t final proof: %+v; want %v", ci, results, want)
				} else if lacks := errors.Is(results[0].Err, bus.ErrNewerStreamLacksSequence); lacks != (ci && row.NewerStreamLacks) {
					t.Errorf("ci=%t final proof answered %v, which proves a newer stream lacks the target=%t, want %t", ci, results[0].Err, lacks, ci && row.NewerStreamLacks)
				} else if row.Cause != nil && !errors.Is(results[0].Err, row.Cause) {
					t.Errorf("ci=%t final proof answered %v, want it to carry %v", ci, results[0].Err, row.Cause)
				}
			}
			wantDetails := 2
			if row.CIOnly || row.PresenceOnly {
				wantDetails = 1
			}
			if got := rig.info.Detailed(); got != wantDetails {
				t.Errorf("independent batches used %d detailed snapshots, want %d", got, wantDetails)
			}
		})
	}
}

func TestExactSequenceMissingOrUnansweredFinalProofProvesNoNewerStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		cause   error
		prepare func(rig *exactAbsenceRig, cancel context.CancelFunc, ended <-chan struct{})
	}{
		{name: "stream missing", cause: natsgo.ErrStreamNotFound, prepare: func(rig *exactAbsenceRig, _ context.CancelFunc, _ <-chan struct{}) {
			rig.info.Hooks(func(detailed bool) error {
				if detailed {
					return rig.js.DeleteStream(bus.Stream)
				}
				return nil
			}, nil)
		}},
		{name: "final proof unanswered", cause: context.Canceled, prepare: func(rig *exactAbsenceRig, cancel context.CancelFunc, ended <-chan struct{}) {
			rig.info.Hooks(func(detailed bool) error {
				if detailed {
					cancel()
					<-ended
				}
				return nil
			}, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExactAbsenceRig(t)
			if err := rig.js.DeleteMsg(bus.Stream, 4); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			ended := make(chan struct{})
			row.prepare(rig, cancel, ended)
			results := rig.client.ReadSequencePresence(ctx, bus.Stream, bus.SequenceBinding{Epoch: rig.epoch - 1}, []bus.SequenceTarget{{Sequence: 4}})
			close(ended)
			if len(results) != 1 || results[0].Presence != bus.SequenceUnknown || results[0].Err == nil {
				t.Fatalf("a deleted sequence bound to an earlier epoch read as %+v, want it unresolved", results)
			}
			if errors.Is(results[0].Err, bus.ErrNewerStreamLacksSequence) || !errors.Is(results[0].Err, row.cause) {
				t.Errorf("the read answered %v, want it to carry %v and no proof that a newer stream lacks the target", results[0].Err, row.cause)
			}
			if got := rig.info.Detailed(); got != 1 {
				t.Errorf("the read asked for %d detailed snapshots, want one", got)
			}
		})
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestExactSequenceWritesOneLineForEachErrorAnswer(t *testing.T) {
	rig := newExactAbsenceRig(t)
	rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
		if detailed {
			return []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`), nil
		}
		return data, nil
	})
	lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
	if result := rig.read(t, false, 2); result.Presence != bus.SequenceUnknown || result.Err == nil {
		t.Fatalf("a deleted sequence whose final stream info is refused read as %+v, want it unknown", result)
	}
	want := []eventlinetest.APIError{
		{Family: "STREAM.MSG.GET", Caller: "Client.readExactSequence", Code: int(natsgo.JSErrCodeMessageNotFound)},
		{Family: "STREAM.INFO", Caller: "Client.readSequenceSnapshot", Code: 10008},
	}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Errorf("the exact read wrote the API error lines %+v, want %+v", got, want)
	}
}

func TestExactSequenceMalformedFinalJSONProvesNothing(t *testing.T) {
	t.Parallel()
	rig := newExactAbsenceRig(t)
	rig.fault.Fail(bustest.SequenceRead, "", -1)
	rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
		if detailed {
			return []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","state":`), nil
		}
		return data, nil
	})
	for _, ci := range []bool{false, true} {
		if result := rig.read(t, ci, 4); result.Presence != bus.SequenceUnknown || result.Err == nil {
			t.Errorf("malformed final snapshot: %+v; want unknown", result)
		}
	}
}

func TestExactSequenceReadableDoesNotRequestSnapshot(t *testing.T) {
	t.Parallel()
	rig := newExactAbsenceRig(t)
	for _, ci := range []bool{false, true} {
		if result := rig.read(t, ci, 4); result.Presence != bus.SequencePresent || result.Err != nil {
			t.Errorf("readable message: %+v; want present", result)
		}
	}
	if got := rig.info.Detailed(); got != 0 {
		t.Errorf("readable targets requested %d detailed snapshots, want zero", got)
	}
}

func TestExactSequenceRealDeletionAndPrefixControls(t *testing.T) {
	t.Parallel()
	for _, removal := range []string{"interior", "prefix", "empty"} {
		t.Run(removal, func(t *testing.T) {
			t.Parallel()
			rig := newExactAbsenceRig(t)
			var err error
			switch removal {
			case "interior":
				err = rig.js.DeleteMsg(bus.Stream, 4)
			case "prefix":
				err = rig.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: 5})
			case "empty":
				err = rig.js.PurgeStream(bus.Stream)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, ci := range []bool{false, true} {
				if result := rig.read(t, ci, 4); result.Presence != bus.SequenceAbsent || result.Err != nil {
					t.Errorf("real %s removal: %+v; want absent", removal, result)
				}
			}
			if got := rig.info.Detailed(); got != 2 {
				t.Errorf("independent %s removal checks used %d detailed snapshots, want one each", removal, got)
			}
		})
	}
}

func TestExactSequencePresenceBindsTheNamedStream(t *testing.T) {
	t.Parallel()
	const copies = "ENVOY_CI_COPIES"
	const copySubject = "envoy.ci.copies.test"
	shared := newExactAbsenceStream(t)
	info, err := shared.js.AddStream(&natsgo.StreamConfig{
		Name: copies, Subjects: []string{copySubject}, Replicas: 1, DenyDelete: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	copyEpoch := bus.StreamEpoch(info.Created)
	if copyEpoch <= 0 || copyEpoch == shared.epoch {
		t.Fatalf("copy epoch %d must be positive and distinct from shared epoch %d", copyEpoch, shared.epoch)
	}
	for seq := uint64(1); seq <= 5; seq++ {
		if ack, err := shared.js.Publish(copySubject, []byte("stored copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy sequence %d: %+v, %v", seq, ack, err)
		}
	}

	client := bustest.Client(t, shared.info.URL(), bustest.Answered(t)...)
	ctx := testwait.Context(t)
	targets := []bus.SequenceTarget{{Sequence: 2}, {Sequence: 4}}
	copyBinding := bus.SequenceBinding{Epoch: copyEpoch}
	if got := client.ReadSequencePresence(ctx, bus.Stream, shared.binding(false), targets); !slices.Equal(got, []bus.SequenceResult{
		{Sequence: 2, Presence: bus.SequenceAbsent}, {Sequence: 4, Presence: bus.SequencePresent},
	}) {
		t.Errorf("shared positions 2 and 4: %+v, want absent and present", got)
	}
	if got := client.ReadSequencePresence(ctx, copies, copyBinding, targets); !slices.Equal(got, []bus.SequenceResult{
		{Sequence: 2, Presence: bus.SequencePresent}, {Sequence: 4, Presence: bus.SequencePresent},
	}) {
		t.Errorf("copy positions 2 and 4 before purge: %+v, want both present", got)
	}

	if err := shared.js.PurgeStream(copies, &natsgo.StreamPurgeRequest{Sequence: 5}); err != nil {
		t.Fatal(err)
	}
	if got := client.ReadSequencePresence(ctx, copies, copyBinding, targets); !slices.Equal(got, []bus.SequenceResult{
		{Sequence: 2, Presence: bus.SequenceAbsent}, {Sequence: 4, Presence: bus.SequenceAbsent},
	}) {
		t.Errorf("copy positions 2 and 4 after purge: %+v, want both absent", got)
	}
	wrongEpoch := bus.SequenceBinding{Epoch: shared.epoch}
	if got := client.ReadSequencePresence(ctx, copies, wrongEpoch, targets[:1]); len(got) != 1 || got[0].Sequence != 2 ||
		got[0].Presence != bus.SequenceUnknown || got[0].Err == nil {
		t.Errorf("purged copy position 2 bound to the shared epoch: %+v, want unknown", got)
	}

	relay := testnats.StartUnansweredRelayOn(t, shared.info.URL(), "$JS.API.STREAM.INFO."+copies)
	relay.Misdirect(0, 1, "$JS.API.STREAM.INFO."+bus.Stream)
	misdirected := bustest.Client(t, relay.URL(), bustest.Answered(t)...)
	before := shared.info.Detailed()
	if got := misdirected.ReadSequencePresence(ctx, copies, wrongEpoch, targets[:1]); len(got) != 1 || got[0].Sequence != 2 ||
		got[0].Presence != bus.SequenceUnknown || got[0].Err == nil {
		t.Errorf("copy position 2 with a shared deletion snapshot of the requested epoch: %+v, want unknown", got)
	}
	if used := shared.info.Detailed() - before; used != 1 {
		t.Errorf("misdirected lookup used %d shared detailed snapshots, want one", used)
	}
}

func TestExactSequencePositiveSurvivesFinalSnapshotFailure(t *testing.T) {
	t.Parallel()
	rig := newExactAbsenceRig(t)
	if err := rig.js.DeleteMsg(bus.Stream, 4); err != nil {
		t.Fatal(err)
	}
	rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
		if detailed {
			return []byte(`{`), nil
		}
		return data, nil
	})
	results := rig.client.ReadSequencePresence(testwait.Context(t), bus.Stream, rig.binding(false), []bus.SequenceTarget{{Sequence: 3}, {Sequence: 4}, {Sequence: 5}})
	if len(results) != 3 {
		t.Fatalf("results=%+v, want three", results)
	}
	for _, i := range []int{0, 2} {
		if results[i].Presence != bus.SequencePresent || results[i].Err != nil {
			t.Errorf("positive result was lost: %+v", results[i])
		}
	}
	if results[1].Presence != bus.SequenceUnknown || results[1].Err == nil {
		t.Errorf("failed proof settled candidate: %+v", results[1])
	}
}

func TestExactSequenceCancelledCollectionPreservesEarlierPositive(t *testing.T) {
	t.Parallel()
	rig := newExactAbsenceRig(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	rig.fault.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.SequenceRead && read.Seq == 4 {
			cancel()
		}
	})
	results := rig.client.ReadSequencePresence(ctx, bus.Stream, rig.binding(false), []bus.SequenceTarget{{Sequence: 3}, {Sequence: 4}, {Sequence: 5}})
	if len(results) != 3 || results[0].Presence != bus.SequencePresent || results[0].Err != nil {
		t.Fatalf("earlier positive lost on cancellation: %+v", results)
	}
	for _, result := range results[1:] {
		if result.Presence != bus.SequenceUnknown || !errors.Is(result.Err, context.Canceled) {
			t.Errorf("cancelled target=%+v, want unresolved cancellation", result)
		}
	}
	if got := rig.info.Detailed(); got != 0 {
		t.Errorf("cancelled collection requested %d final snapshots", got)
	}
}

func TestExactSequenceBatchDoesNotReusePriorDeletionObservation(t *testing.T) {
	t.Parallel()
	rig := newExactAbsenceRig(t)
	rig.fault.Fail(bustest.SequenceRead, "", -1)
	for _, row := range bustest.ExactAbsenceCases() {
		if row.Name != "genuine_deletion" {
			continue
		}
		rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
			if detailed {
				return row.Rewrite(data)
			}
			return data, nil
		})
	}
	if result := rig.read(t, false, 4); result.Presence != bus.SequenceAbsent || result.Err != nil {
		t.Fatalf("older deletion observation: %+v", result)
	}
	rig.info.Hooks(nil, nil)
	if result := rig.read(t, false, 4); result.Presence != bus.SequenceUnknown || result.Err == nil {
		t.Errorf("later unreadable restored target reused older deletion: %+v", result)
	}
	if got := rig.info.Detailed(); got != 2 {
		t.Errorf("independent batches used %d snapshots, want two", got)
	}
}

func TestExactSequenceAPIErrorPreservesOtherResults(t *testing.T) {
	t.Parallel()
	stream := newExactAbsenceStream(t)
	if err := stream.js.DeleteMsg(bus.Stream, 4); err != nil {
		t.Fatal(err)
	}
	_, client := stream.clientThrough(t, "$JS.API.STREAM.MSG.GET."+bus.Stream, func(data []byte) ([]byte, error) {
		var request struct {
			Sequence uint64 `json:"seq"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			return nil, err
		}
		if request.Sequence == 5 {
			return []byte(`{"seq":"invalid"}`), nil
		}
		return data, nil
	})
	results := client.ReadSequencePresence(testwait.Context(t), bus.Stream, stream.binding(false), []bus.SequenceTarget{{Sequence: 3}, {Sequence: 5}, {Sequence: 4}, {Sequence: 6}})
	if len(results) != 4 {
		t.Fatalf("results=%+v", results)
	}
	if results[0].Presence != bus.SequencePresent || results[3].Presence != bus.SequencePresent || results[2].Presence != bus.SequenceAbsent {
		t.Errorf("one request failure discarded unrelated results: %+v", results)
	}
	if results[1].Presence != bus.SequenceUnknown || results[1].Err == nil {
		t.Errorf("invalid request answer settled as membership: %+v", results[1])
	}
}

func TestExactSequenceConnectionLossPreservesEarlierPositive(t *testing.T) {
	t.Parallel()
	stream := newExactAbsenceStream(t)
	relay, client := stream.clientThrough(t, "$JS.API.STREAM.MSG.GET."+bus.Stream, nil)
	relay.PassThenDrop(2, 1)
	ended := make(chan []bus.SequenceResult, 1)
	ctx := testwait.Context(t)
	go func() {
		ended <- client.ReadSequencePresence(ctx, bus.Stream, stream.binding(false), []bus.SequenceTarget{{Sequence: 3}, {Sequence: 2}, {Sequence: 4}, {Sequence: 5}})
	}()
	testnats.AwaitSent(t, relay, 3, "the batch's third exact GET after the earlier readable and ambiguous replies", ended)
	relay.Cut()
	t.Cleanup(relay.Restore)
	testwait.Until(t, "the client to read its cut connection down", func() (bool, bool) {
		down := !client.Connected()
		return down, down
	})
	relay.Restore()
	results := testwait.Receive(t, "the exact batch to end after its connection loss", ended)
	if sent := relay.Sent(); sent != 3 {
		t.Errorf("the batch sent %d exact GETs, want 3: no GET after the first transport failure", sent)
	}
	if len(results) != 4 || results[0].Presence != bus.SequencePresent || results[0].Err != nil {
		t.Fatalf("connection loss discarded the first positive: %+v", results)
	}
	for _, result := range results[1:] {
		if result.Presence != bus.SequenceUnknown || !errors.Is(result.Err, bus.ErrRequestLostWithConnection) {
			t.Errorf("target after connection loss=%+v, want unresolved with the connection loss as its cause", result)
		}
	}
	if got := stream.info.Detailed(); got != 0 {
		t.Errorf("transport failure requested %d detailed snapshots", got)
	}
}

func TestAnUnansweredExactSequenceRequestIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		targets       []bus.SequenceTarget
		detailed      bool
	}{
		{"the first exact GET", "$JS.API.STREAM.MSG.GET." + bus.Stream, []bus.SequenceTarget{{Sequence: 3}, {Sequence: 5}}, false},
		{"the final detailed stream info", "$JS.API.STREAM.INFO." + bus.Stream, []bus.SequenceTarget{{Sequence: 2}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stream := newExactAbsenceStream(t)
			fake := bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
			relay, client := stream.clientThrough(t, row.subject, nil, bus.WithClock(fake), bus.WithStreamSubjectsRefresh(time.Hour))
			bus.AwaitClientTimers(t, client, fake)
			waiting := make(chan struct{}, 1)
			bus.SetReplyWaitBegins(t, client, func() {
				if relay.Sent() == 1 {
					select {
					case waiting <- struct{}{}:
					default:
					}
				}
			})
			relay.Arm(1)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			ended := make(chan []bus.SequenceResult, 1)
			idle := fake.Armed()
			started := time.Now()
			go func() { ended <- client.ReadSequencePresence(ctx, bus.Stream, stream.binding(false), row.targets) }()
			testnats.AwaitSent(t, relay, 1, "the batch's "+row.name+", which the relay drops", ended)
			testwait.Receive(t, "the dropped request to begin its reply wait", waiting)
			waits := clocktest.ArmedSince(idle, fake.Armed())
			moved := 2 * bus.LeaderReadTry
			for _, at := range waits {
				moved = max(moved, at.Sub(fake.Now()))
			}
			fake.Advance(moved)
			if slices.ContainsFunc(waits, func(at time.Time) bool { return !at.After(fake.Now()) }) {
				testnats.AwaitSent(t, relay, 2, "the batch, once the clock passed every wait it armed on "+row.name, ended)
			}
			cancel()
			results := testwait.Receive(t, "the batch to end once its context ended", ended)
			for _, result := range results {
				if result.Presence != bus.SequenceUnknown || !errors.Is(result.Err, context.Canceled) {
					t.Errorf("after %s went unanswered, sequence %d answered %+v after %s; want it unresolved with the end of the batch's context as its cause", row.name, result.Sequence, result, time.Since(started).Round(time.Millisecond))
				}
			}
			if sent := relay.Sent(); sent != 1 {
				t.Errorf("the batch sent %d of %s with the clock moved %s past it, want 1: an unanswered request is not asked again", sent, row.name, moved)
			}
			if row.detailed {
				if got := stream.info.Detailed(); got != 0 {
					t.Errorf("the batch had %d detailed snapshots answered, want none", got)
				}
			}
		})
	}
}

func TestExactSequenceCancellationDuringFinalProofKeepsEarlierPositive(t *testing.T) {
	t.Parallel()
	rig := newExactAbsenceRig(t)
	if err := rig.js.DeleteMsg(bus.Stream, 4); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	rig.info.Hooks(func(detailed bool) error {
		if detailed {
			cancel()
		}
		return nil
	}, nil)
	results := rig.client.ReadSequencePresence(ctx, bus.Stream, rig.binding(false), []bus.SequenceTarget{{Sequence: 3}, {Sequence: 4}})
	if len(results) != 2 || results[0].Presence != bus.SequencePresent || results[0].Err != nil {
		t.Fatalf("final-proof cancellation discarded readable positive: %+v", results)
	}
	if results[1].Presence != bus.SequenceUnknown || !errors.Is(results[1].Err, context.Canceled) {
		t.Errorf("cancelled final proof=%+v, want unresolved cancellation", results[1])
	}
}
