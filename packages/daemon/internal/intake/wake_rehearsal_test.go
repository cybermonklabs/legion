//go:build legion_stagefault

package intake

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const holdAckWait = 5 * time.Second

var (
	heldConsumer      = consumernames.DaemonConsumerName("SMOKE", consumernames.DaemonWake)
	otherConsumer     = consumernames.DaemonConsumerName("SMOKE", consumernames.DaemonPrivateWake)
	nonWakeReader     = consumernames.DaemonConsumerName("SMOKE", consumernames.DaemonDispatch)
	foreignWakeReader = consumernames.DaemonConsumerName("OTHER", consumernames.DaemonWake)
	brokerWakeReader  = consumernames.DaemonConsumerName(captureProject, consumernames.DaemonWake)
)

func init() {
	stageFaultTestsEnabled = true
}

type heldDelivery struct {
	unexpectedMessage
	metadata jetstream.MsgMetadata
	clock    *clocktest.Fake
	acked    chan struct{}

	mu        sync.Mutex
	ackFails  int
	failedAck int
	progress  []time.Time
	acks      []time.Time
}

func (d *heldDelivery) Metadata() (*jetstream.MsgMetadata, error) {
	metadata := d.metadata
	return &metadata, nil
}

func (d *heldDelivery) Subject() string { return legionWakeSubject }

func (d *heldDelivery) InProgress() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.progress = append(d.progress, d.clock.Now())
	return nil
}

func (d *heldDelivery) Ack() error {
	d.mu.Lock()
	if d.ackFails > 0 {
		d.ackFails--
		d.failedAck++
		d.mu.Unlock()
		return errors.New("the test's NATS connection is closed")
	}
	d.acks = append(d.acks, d.clock.Now())
	d.mu.Unlock()
	select {
	case d.acked <- struct{}{}:
	default:
	}
	return nil
}

func (d *heldDelivery) asked() (progress, acks []time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.progress), slices.Clone(d.acks)
}

func (d *heldDelivery) again() *heldDelivery {
	again := &heldDelivery{unexpectedMessage: d.unexpectedMessage, clock: d.clock, acked: make(chan struct{}, 1), metadata: d.metadata}
	again.metadata.NumDelivered++
	again.metadata.Sequence.Consumer += 100
	return again
}

type holdRig struct {
	t         *testing.T
	file      string
	clock     *clocktest.Fake
	start     time.Time
	heartbeat time.Duration
	run       consumerRun
	seq       uint64
}

func newHoldRig(t *testing.T, file string) *holdRig {
	t.Helper()
	return newHoldRigWithHeartbeat(t, file, 30*time.Second, 10*time.Second)
}

func newHoldRigWithHeartbeat(t *testing.T, file string, ackWait, heartbeat time.Duration) *holdRig {
	t.Helper()
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	clock := clocktest.New(start)
	spec, specErr := normalizedSpec(ConsumerSpec{Project: "SMOKE", AckWait: ackWait, Logger: slog.New(slog.DiscardHandler), Clock: clock, OwnerFaultsFile: file})
	if specErr != nil {
		t.Fatal(specErr)
	}
	spec.holds = newWakeHolds(spec)
	t.Cleanup(spec.holds.close)
	return &holdRig{t: t, file: file, clock: clock, start: start, heartbeat: heartbeat,
		run: consumerRun{spec: spec, remade: &remadeFailures{}}}
}

func faultsFile(t *testing.T, faults string) string {
	file := filepath.Join(t.TempDir(), "owner-faults")
	writeFaults(t, file, faults)
	return file
}

func writeFaults(t *testing.T, file, faults string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(faults), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *holdRig) delivery(consumer string) *heldDelivery {
	r.seq++
	return &heldDelivery{unexpectedMessage: unexpectedMessage{t: r.t}, clock: r.clock, acked: make(chan struct{}, 1), metadata: jetstream.MsgMetadata{
		Sequence: jetstream.SequencePair{Stream: r.seq, Consumer: r.seq}, NumDelivered: 1, Consumer: consumer,
		Stream: notificationStream, Timestamp: r.clock.Now(),
	}}
}

func (r *holdRig) acknowledge(d *heldDelivery) bool {
	metadata, _ := d.Metadata()
	return acknowledged(d, metadata, r.run, r.run.position(metadata, false))
}

// hold fails unless the acknowledgement path held the message: it reported no acknowledgement and
// tried none.
func (r *holdRig) hold(d *heldDelivery) {
	r.t.Helper()
	held := !r.acknowledge(d)
	d.mu.Lock()
	tried := d.failedAck + len(d.acks)
	d.mu.Unlock()
	if !held || tried != 0 {
		r.t.Fatalf("the acknowledgement path acknowledged the message to hold (reported acknowledged: %t, acknowledgements tried: %d)", !held, tried)
	}
}

// released waits until the hold of heldConsumer has ended, so that its keeper sends nothing more.
func (r *holdRig) released() {
	r.t.Helper()
	holds := r.run.spec.holds
	testwait.Eventually(r.t, "the hold of "+heldConsumer+" to end", func() bool {
		holds.mu.Lock()
		defer holds.mu.Unlock()
		_, holding := holds.held[heldConsumer]
		return !holding
	})
}

func (r *holdRig) at(beats int) time.Time { return r.start.Add(time.Duration(beats) * r.heartbeat) }

// beat waits until the hold arms its heartbeat for beat and moves the fake clock to it. The hold
// arms a heartbeat after it reports the message in progress.
func (r *holdRig) beat(beat int) {
	r.t.Helper()
	r.armed(beat)
	r.clock.Advance(r.at(beat).Sub(r.clock.Now()))
}

func (r *holdRig) armed(beat int) {
	r.t.Helper()
	r.clock.AwaitArmedAt(r.t, fmt.Sprintf("the hold's heartbeat %d", beat), r.at(beat))
}

func (r *holdRig) beats(from, to int) []time.Time {
	var at []time.Time
	for beat := from; beat <= to; beat++ {
		at = append(at, r.at(beat))
	}
	return at
}

// acknowledgedAtOnce fails unless the acknowledgement path acknowledged the message before it
// returned, with no report of it in progress.
func (r *holdRig) acknowledgedAtOnce(d *heldDelivery, what string) {
	r.t.Helper()
	before := r.clock.Now()
	if !r.acknowledge(d) {
		r.t.Fatalf("%s: the acknowledgement path held the message", what)
	}
	if progress, acks := d.asked(); !slices.Equal(acks, []time.Time{before}) || len(progress) != 0 {
		r.t.Fatalf("%s: acknowledgements %v and reports in progress %v, want one acknowledgement at %v and no report", what, acks, progress, before)
	}
}

func TestAHoldWakeLineHoldsTheFirstMessageOfItsConsumerUntilTheLineGoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		ackWait   time.Duration
		heartbeat time.Duration
	}{
		{"a third of AckWait", 6 * time.Second, 2 * time.Second},
		{"the 10 s cap", time.Minute, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHoldRigWithHeartbeat(t, faultsFile(t, "hold-wake "+heldConsumer+"\n"), tc.ackWait, tc.heartbeat)
			held := r.delivery(heldConsumer)
			r.hold(held)
			last := int(tc.ackWait/r.heartbeat) + 1
			for beat := 1; beat <= last; beat++ {
				r.beat(beat)
			}
			r.armed(last + 1)
			if progress, acks := held.asked(); len(acks) != 0 || !slices.Equal(progress, r.beats(0, last)) {
				t.Fatalf("while the line stays: acknowledgements %v, reports in progress %v; want none, and one report at the hold and at each heartbeat %v",
					acks, progress, r.beats(0, last))
			}

			writeFaults(t, r.file, "")
			r.beat(last + 1)
			testwait.Receive(t, "the held message's acknowledgement after the line went", held.acked)
			r.released()
			if progress, acks := held.asked(); !slices.Equal(acks, []time.Time{r.at(last + 1)}) || !slices.Equal(progress, r.beats(0, last)) {
				t.Fatalf("after the line went: acknowledgements %v, reports in progress %v; want one acknowledgement at the next heartbeat %v and no further report",
					acks, progress, r.at(last+1))
			}
		})
	}
}

func TestAHoldWakeLineAcknowledgesAnotherConsumersMessageAtOnce(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, "hold-wake "+heldConsumer+"\n"))
	held := r.delivery(heldConsumer)
	r.hold(held)
	r.beat(1)
	other := r.delivery(otherConsumer)
	// The same stream message: two consumers of one stream can each take it.
	other.metadata.Sequence.Stream = held.metadata.Sequence.Stream
	r.acknowledgedAtOnce(other, "a message of "+otherConsumer+" while "+heldConsumer+" holds the same stream message")
	if _, acks := held.asked(); len(acks) != 0 {
		t.Fatalf("the held message of %s was acknowledged at %v while its line stays", heldConsumer, acks)
	}
}

func TestWithoutAHoldWakeLineEveryMessageIsAcknowledgedAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file func(t *testing.T) string
	}{
		{"OWNER_FAULTS_FILE unset", func(*testing.T) string { return "" }},
		{"the file missing", func(t *testing.T) string { return filepath.Join(t.TempDir(), "owner-faults") }},
		{"the file empty", func(t *testing.T) string { return faultsFile(t, "") }},
		{"no line holds a wake", func(t *testing.T) string {
			return faultsFile(t, "ack-pace\nstop-self\n# hold-wake "+heldConsumer+"\nhold-wake\nhold-wake "+heldConsumer+" "+otherConsumer+"\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHoldRig(t, tc.file(t))
			if r.file == "" && r.run.spec.holds != nil {
				t.Fatal("with OWNER_FAULTS_FILE unset the acknowledgement path has fault holds, which read the file")
			}
			for _, consumer := range []string{heldConsumer, heldConsumer, otherConsumer} {
				r.acknowledgedAtOnce(r.delivery(consumer), "a message of "+consumer)
			}
			if armed := r.clock.Armed(); len(armed) != 0 {
				t.Fatalf("a hold armed heartbeats %v", armed)
			}
		})
	}
}

func TestASecondMessageOfAHeldConsumerIsAcknowledgedAtOnceAndTheFirstStaysHeld(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, "hold-wake "+heldConsumer+"\n"))
	first := r.delivery(heldConsumer)
	r.hold(first)
	r.beat(1)
	r.acknowledgedAtOnce(r.delivery(heldConsumer), "the second message of "+heldConsumer+" while the first is held")
	r.beat(2)
	r.armed(3)
	if _, acks := first.asked(); len(acks) != 0 {
		t.Fatalf("the first message was acknowledged at %v while its line stays", acks)
	}

	writeFaults(t, r.file, "")
	r.beat(3)
	testwait.Receive(t, "the first message's acknowledgement after the line went", first.acked)
	r.released()
	if _, acks := first.asked(); !slices.Equal(acks, []time.Time{r.at(3)}) {
		t.Fatalf("the first message's acknowledgements %v, want one at %v", acks, r.at(3))
	}
}

// JetStream takes the acknowledgement of any delivery of a stream message for the message, so the
// hold acknowledges the first delivery once and no delivery again is acknowledged on its own.
func TestADeliveryAgainOfTheHeldMessageStaysHeldAndOnlyTheHoldAcknowledges(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, "hold-wake "+heldConsumer+"\n"))
	first := r.delivery(heldConsumer)
	r.hold(first)
	r.beat(1)
	r.armed(2)
	whileHeld := first.again()
	r.hold(whileHeld)
	writeFaults(t, r.file, "")
	afterTheLine := whileHeld.again()
	r.hold(afterTheLine)
	r.beat(2)
	testwait.Receive(t, "the held message's acknowledgement after the line went", first.acked)
	r.released()
	if progress, acks := first.asked(); !slices.Equal(acks, []time.Time{r.at(2)}) || !slices.Equal(progress, r.beats(0, 1)) {
		t.Fatalf("the first delivery: acknowledgements %v, reports in progress %v; want one acknowledgement at %v and reports %v", acks, progress, r.at(2), r.beats(0, 1))
	}
	for name, again := range map[string]*heldDelivery{"while the line stayed": whileHeld, "after the line went": afterTheLine} {
		if progress, acks := again.asked(); len(acks) != 0 || len(progress) != 0 {
			t.Errorf("the delivery again %s: acknowledgements %v, reports in progress %v; want none", name, acks, progress)
		}
	}
}

func TestAHeldMessageWhoseAcknowledgementFailsIsAcknowledgedAtTheNextHeartbeat(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, "hold-wake "+heldConsumer+"\n"))
	held := r.delivery(heldConsumer)
	held.ackFails = 1
	r.hold(held)
	r.armed(1)
	writeFaults(t, r.file, "")
	r.beat(1)
	r.beat(2)
	testwait.Receive(t, "the held message's acknowledgement at the heartbeat after the failed one", held.acked)
	r.released()
	held.mu.Lock()
	failed := held.failedAck
	held.mu.Unlock()
	if progress, acks := held.asked(); failed != 1 || !slices.Equal(acks, []time.Time{r.at(2)}) || !slices.Equal(progress, r.beats(0, 1)) {
		t.Fatalf("failed acknowledgements %d, acknowledgements %v, reports in progress %v; want 1, one at %v, and reports %v",
			failed, acks, progress, r.at(2), r.beats(0, 1))
	}
}

func TestAHoldWakeLineNamesItsConsumerByItsDurableName(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, "hold-wake "+heldConsumer+"\n"))
	held := r.delivery(heldConsumer)
	r.hold(held)
	r.armed(1)
	writeFaults(t, r.file, "")
	r.beat(1)
	testwait.Receive(t, "the held message's acknowledgement after the line went", held.acked)
	r.released()
	if progress, acks := held.asked(); !slices.Equal(acks, []time.Time{r.at(1)}) || !slices.Equal(progress, r.beats(0, 0)) {
		t.Fatalf("acknowledgements %v, reports in progress %v; want one acknowledgement at %v and one report at the hold", acks, progress, r.at(1))
	}
}

// A delivery that found no line acknowledges its message. A delivery again of that message that
// finds the line just added must not hold it: the first acknowledgement settles it.
func TestAHoldTakesOnlyAMessageNewerThanEveryMessageTheDaemonChoseToAcknowledge(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, ""))
	holds := r.run.spec.holds
	wake := heldWake{heldConsumer, 7}
	if held, taken := holds.take(wake, false); held || taken {
		t.Fatalf("a delivery that found no line: held %t, taken %t; want neither", held, taken)
	}
	for _, older := range []uint64{7, 6} {
		if held, taken := holds.take(heldWake{heldConsumer, older}, true); held || taken {
			t.Fatalf("message %d that found the line after the daemon chose to acknowledge message 7: held %t, taken %t; want neither", older, held, taken)
		}
	}
	if held, taken := holds.take(heldWake{otherConsumer, 7}, true); !held || !taken {
		t.Fatalf("control: message 7 of another consumer: held %t, taken %t; want the hold to take it", held, taken)
	}
	if held, taken := holds.take(heldWake{heldConsumer, 8}, true); !held || !taken {
		t.Fatalf("control: the next message: held %t, taken %t; want the hold to take it", held, taken)
	}
}

// After the hold acknowledged its message, a delivery again of that message is not held again
// when the line comes back: JetStream would ignore InProgress for it.
func TestADeliveryAgainOfAMessageTheHoldAcknowledgedIsNotHeldAgain(t *testing.T) {
	t.Parallel()
	line := "hold-wake " + heldConsumer + "\n"
	r := newHoldRig(t, faultsFile(t, line))
	first := r.delivery(heldConsumer)
	r.hold(first)
	r.armed(1)
	writeFaults(t, r.file, "")
	r.beat(1)
	testwait.Receive(t, "the held message's acknowledgement after the line went", first.acked)
	r.released()
	writeFaults(t, r.file, line)
	again := first.again()
	if !r.acknowledge(again) {
		t.Fatal("a delivery again of the message the hold acknowledged was held again")
	}
	r.hold(r.delivery(heldConsumer))
}

func TestAHeldMessageStaysUnacknowledgedAfterClose(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, "hold-wake "+heldConsumer+"\n"))
	held := r.delivery(heldConsumer)
	r.hold(held)
	r.armed(1)
	r.run.spec.holds.close()
	writeFaults(t, r.file, "")
	r.hold(held.again())
	r.acknowledgedAtOnce(r.delivery(heldConsumer), "a later message of "+heldConsumer+" after close")
	if progress, acks := held.asked(); len(acks) != 0 || !slices.Equal(progress, r.beats(0, 0)) {
		t.Fatalf("after close: acknowledgements %v, reports in progress %v; want none, and one report at the hold", acks, progress)
	}
}

func TestAHoldWakeLineIgnoresNonWakeAndForeignReaders(t *testing.T) {
	t.Parallel()
	for _, name := range []string{nonWakeReader, foreignWakeReader} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newHoldRig(t, faultsFile(t, "hold-wake "+heldConsumer+"\nhold-wake "+name+"\n"))
			logs := &lockedBuffer{}
			r.run.spec.holds.logger = slog.New(slog.NewTextHandler(logs, nil))
			r.acknowledgedAtOnce(r.delivery(name), "a reader outside the daemon's own wake readers")
			r.hold(r.delivery(heldConsumer))
			if got := strings.Count(logs.String(), "consumer="+name); got != 1 {
				t.Errorf("want one warning for %s, got %d in %s", name, got, logs.String())
			}
		})
	}
}

func TestAHoldWakeLineRequiresABoundedRegularFile(t *testing.T) {
	t.Parallel()
	t.Run("FIFO with no writer", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "owner-faults")
		if err := syscall.Mkfifo(file, 0o600); err != nil {
			t.Fatal(err)
		}
		r := newHoldRig(t, file)
		delivery := r.delivery(heldConsumer)
		acknowledged := make(chan bool, 1)
		go func() { acknowledged <- r.acknowledge(delivery) }()
		if !testwait.ReceiveWithin(t, 5*time.Second, "the acknowledgement with a FIFO as the fault file", "a FIFO with no writer can block a reader indefinitely", acknowledged) {
			t.Fatal("the FIFO delayed the acknowledgement")
		}
	})
	line := "hold-wake " + heldConsumer + "\n"
	atCap := line + strings.Repeat(" ", maxOwnerFaultsBytes-len(line))
	t.Run("regular file at the cap", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, faultsFile(t, atCap))
		r.hold(r.delivery(heldConsumer))
	})
	t.Run("regular file one byte over the cap", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, faultsFile(t, atCap+" "))
		r.acknowledgedAtOnce(r.delivery(heldConsumer), "a valid line in an oversized fault file")
	})
}

func TestStagingBuildHoldsWakeFromOwnerFaultsFile(t *testing.T) {
	file := faultsFile(t, "hold-wake "+brokerWakeReader+"\n")
	t.Setenv("OWNER_FAULTS_FILE", file)
	path := OwnerFaultsFileFromEnv()
	if path != file {
		t.Fatalf("staging build read OWNER_FAULTS_FILE = %q, want %q", path, file)
	}

	js, stream := ownWakeStream(t)
	startBrokerHold(t, js, consumerSpec(&lockedBuffer{}), path)
	held := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "held-from-env"))
	requireBrokerHold(t, stream, brokerWakeReader, held)
	writeFaults(t, file, "")
	assertAcknowledgedThrough(t, stream, brokerWakeReader, held)
}

func TestAHoldWakeLineKeepsAWakeUnacknowledgedOnTheServerUntilTheLineGoes(t *testing.T) {
	t.Parallel()
	rows, err := natsgrant.DaemonConsumers(captureProject)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		wake := row.Name
		t.Run(wake, func(t *testing.T) {
			t.Parallel()
			if !strings.HasSuffix(row.Filter, ".wake") {
				requireBrokerHoldRefused(t, row)
				return
			}
			subject := row.Filter
			js, stream := ownWakeStream(t)
			spec := consumerSpec(&lockedBuffer{})
			file := faultsFile(t, "hold-wake "+wake+"\n")
			consumers, _, _ := startBrokerHold(t, js, spec, file)

			held := publish(t, js, subject, nativeWakeEnvelope(t, "held-wake"))
			requireBrokerHold(t, stream, wake, held)
			later := publish(t, js, subject, nativeWakeEnvelope(t, "later-wake"))
			testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the later wake to be delivered and settled", func() bool {
				info := consumerInfo(t, stream, wake)
				return info.Delivered.Stream >= later.Sequence && info.NumAckPending < 2
			})
			for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
				info := consumerInfo(t, stream, wake)
				if info.Config.AckWait != holdAckWait || info.Delivered.Stream != later.Sequence || info.Delivered.Consumer != 2 ||
					info.NumAckPending != 1 || info.NumRedelivered != 0 || info.AckFloor.Stream >= held.Sequence {
					t.Fatalf("while the line stays: delivered %+v, ack floor %+v, %d pending, %d redelivered, AckWait %s",
						info.Delivered, info.AckFloor, info.NumAckPending, info.NumRedelivered, info.Config.AckWait)
				}
			}

			before := lagNamed(t, consumers.Lag(t.Context()), wake).LastHandledAt
			if before.IsZero() {
				t.Fatal("the later wake did not update LastHandledAt")
			}
			writeFaults(t, file, "")
			assertAcknowledgedThrough(t, stream, wake, later)
			if info := consumerInfo(t, stream, wake); info.Delivered.Consumer != 2 || info.NumAckPending != 0 || info.NumRedelivered != 0 {
				t.Fatalf("after release: delivered %+v, %d pending, %d redelivered", info.Delivered, info.NumAckPending, info.NumRedelivered)
			}
			testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "releasing the hold to update LastHandledAt", func() bool {
				return lagNamed(t, consumers.Lag(t.Context()), wake).LastHandledAt.After(before)
			})
		})
	}
}

func requireBrokerHoldRefused(t *testing.T, row natsgrant.DaemonConsumer) {
	t.Helper()
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{row.Filter}})
	ctx := testwait.Context(t)
	reader, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: row.Name, FilterSubject: row.Filter, AckPolicy: jetstream.AckExplicitPolicy, AckWait: holdAckWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.OwnerFaultsFile = faultsFile(t, "hold-wake "+row.Name+"\n")
	spec.AckWait = holdAckWait
	normalized, specErr := normalizedSpec(spec)
	if specErr != nil {
		t.Fatal(specErr)
	}
	spec = normalized
	spec.holds = newWakeHolds(spec)
	t.Cleanup(spec.holds.close)
	run := consumerRun{spec: spec}

	subject := strings.NewReplacer("*", captureProject, ">", "hold-wake-test").Replace(row.Filter)
	for range 2 {
		published := publish(t, js, subject, nil)
		message, err := reader.Next(jetstream.FetchMaxWait(holdAckWait))
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := message.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		if metadata.Sequence.Stream != published.Sequence || metadata.NumDelivered != 1 {
			t.Fatalf("%s received sequence %d on delivery %d, want sequence %d on delivery 1",
				row.Name, metadata.Sequence.Stream, metadata.NumDelivered, published.Sequence)
		}
		if !acknowledged(message, metadata, run, run.position(metadata, false)) {
			t.Fatalf("%s did not acknowledge the message at once", row.Name)
		}
		assertAcknowledgedThrough(t, stream, row.Name, published)
	}
	if got := strings.Count(logs.String(), "consumer="+row.Name); got != 1 {
		t.Errorf("want one warning for %s, got %d in %s", row.Name, got, logs.String())
	}
}

func TestClosingConsumersLetsJetStreamRedeliverTheHeldWake(t *testing.T) {
	t.Parallel()
	wake := brokerWakeReader
	js, stream := ownWakeStream(t)
	consumers, stop, _ := startBrokerHold(t, js, consumerSpec(&lockedBuffer{}), faultsFile(t, "hold-wake "+wake+"\n"))
	held := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "held-at-close"))
	requireBrokerHold(t, stream, wake, held)
	stop()
	consumers.Close()

	reader, err := stream.Consumer(t.Context(), wake)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := reader.Fetch(1, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	message, ok := <-batch.Messages()
	if !ok {
		t.Fatalf("closing consumers: held stream sequence %d was not redelivered within 10s: %v", held.Sequence, batch.Error())
	}
	metadata, err := message.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Sequence.Stream != held.Sequence || metadata.NumDelivered != 2 {
		t.Fatalf("after close: stream sequence %d delivery %d, want sequence %d delivery 2", metadata.Sequence.Stream, metadata.NumDelivered, held.Sequence)
	}
	if err := message.DoubleAck(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertAcknowledgedThrough(t, stream, wake, held)
}

func TestAHeldWakeRedeliveredPastTheRetryLimitIsLeftAlone(t *testing.T) {
	t.Parallel()
	wake := brokerWakeReader
	js, stream := ownWakeStream(t)
	spec := consumerSpec(&lockedBuffer{})
	clock := clocktest.New(spec.Clock.Now())
	spec.Clock = clock
	spec.GiveUpDeliveries, spec.GiveUpAfter = 1, time.Nanosecond
	_, _, pool := startBrokerHold(t, js, spec, faultsFile(t, "hold-wake "+wake+"\n"))
	held := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "held-at-retry"))
	requireBrokerHold(t, stream, wake, held)
	clock.AwaitArmedAt(t, "the first hold heartbeat", clock.Now().Add(holdAckWait/3))

	for delivery := uint64(2); delivery <= 3; delivery++ {
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, fmt.Sprintf("the held wake's delivery %d to be processed", delivery), func() bool {
			info := consumerInfo(t, stream, wake)
			return info.Delivered.Consumer >= delivery && info.NumWaiting > 0
		})
		info := consumerInfo(t, stream, wake)
		if info.Delivered.Consumer != delivery || info.NumRedelivered != 1 ||
			info.NumAckPending != 1 || info.AckFloor.Stream >= held.Sequence {
			t.Fatalf("held redelivery %d: delivered %+v, ack floor %+v, %d pending, %d redelivered",
				delivery, info.Delivered, info.AckFloor, info.NumAckPending, info.NumRedelivered)
		}
		clock.Advance(time.Nanosecond)
	}
	if writes := writeHandlers(t, pool); !slices.Equal(writes, []string{"held-at-retry"}) {
		t.Fatalf("handled wakes %q, want the original delivery alone", writes)
	}
	var recorded bool
	err := pool.QueryRow(t.Context(), `select exists(select 1 from intake_failures where consumer = $1 and stream_seq = $2)`, wake, int64(held.Sequence)).Scan(&recorded)
	if err != nil {
		t.Fatal(err)
	}
	if recorded {
		t.Fatal("redelivery of the held wake entered failure handling")
	}
}

func startBrokerHold(t *testing.T, js jetstream.JetStream, spec ConsumerSpec, file string) (*Consumers, func(), *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	createWrites(t, pool)
	spec.AckWait = holdAckWait
	spec.OwnerFaultsFile = file
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	return consumers, runConsumers(t, consumers, factMarks()), pool
}

func requireBrokerHold(t *testing.T, stream jetstream.Stream, wake string, held *jetstream.PubAck) {
	t.Helper()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the first wake to be delivered and the reader to pull again", func() bool {
		info := consumerInfo(t, stream, wake)
		return info.Delivered.Stream == held.Sequence && info.NumWaiting > 0
	})
	if info := consumerInfo(t, stream, wake); info.NumAckPending != 1 || info.NumRedelivered != 0 ||
		info.AckFloor.Stream >= held.Sequence || info.Delivered.Consumer != 1 {
		t.Fatalf("first wake %d was not held on %s: delivered %+v, ack floor %+v, %d pending, %d redelivered",
			held.Sequence, wake, info.Delivered, info.AckFloor, info.NumAckPending, info.NumRedelivered)
	}
}
