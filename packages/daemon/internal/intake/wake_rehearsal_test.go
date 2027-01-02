//go:build legion_stagefault

package intake

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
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

	mu         sync.Mutex
	ackFails   int
	failedAck  int
	termFails  int
	failedTerm int
	progress   []time.Time
	acks       []time.Time
	terms      []time.Time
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

func (d *heldDelivery) Term() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.termFails > 0 {
		d.termFails--
		d.failedTerm++
		return errors.New("the test's NATS connection is closed")
	}
	d.terms = append(d.terms, d.clock.Now())
	return nil
}

func (d *heldDelivery) terminations() (terms []time.Time, failed int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.terms), d.failedTerm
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
	spec.holds = newWakeHolds(spec, nil)
	t.Cleanup(spec.holds.close)
	return &holdRig{t: t, file: file, clock: clock, start: start, heartbeat: heartbeat,
		run: consumerRun{spec: spec, remade: &remadeFailures{}, progress: newConsumerProgress(heldConsumer)}}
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

func (r *holdRig) acknowledgedAtOnce(d *heldDelivery, what string) {
	r.t.Helper()
	before := r.clock.Now()
	if !r.acknowledge(d) {
		r.t.Fatalf("%s: the acknowledgement path held the message", what)
	}
	if progress, acks := d.asked(); !slices.Equal(acks, []time.Time{before}) || len(progress) != 0 {
		r.t.Fatalf("%s: acknowledgements %v and reports in progress %v, want one acknowledgement at %v and no report", what, acks, progress, before)
	}
	if terms, failed := d.terminations(); len(terms) != 0 || failed != 0 {
		r.t.Fatalf("%s: terminations %v and %d failed ones, want none", what, terms, failed)
	}
}

func (r *holdRig) terminated(d *heldDelivery, what string) {
	r.t.Helper()
	at := r.clock.Now()
	r.run.progress = newConsumerProgress(heldConsumer)
	r.run.progress.hold(&d.metadata)
	if !r.acknowledge(d) {
		r.t.Fatalf("%s: the acknowledgement path did not report the message settled", what)
	}
	progress, acks := d.asked()
	if terms, failed := d.terminations(); !slices.Equal(terms, []time.Time{at}) || failed != 0 || len(acks) != 0 || len(progress) != 0 {
		r.t.Fatalf("%s: terminations %v (%d failed), acknowledgements %v and reports in progress %v; want one termination at %v and nothing else",
			what, terms, failed, acks, progress, at)
	}
	if held, handled := heldSequences(r.run.progress), r.run.progress.lastHandled(); len(held) != 0 || !handled.Equal(at) {
		r.t.Fatalf("%s: the reader's progress still holds %v and was last handled at %v, want the message settled at %v", what, held, handled, at)
	}
}

func (r *holdRig) takesAgain(fault string) {
	r.t.Helper()
	holds := r.run.spec.holds
	testwait.Eventually(r.t, "the "+fault+" line of "+heldConsumer+" to take a wake again", func() bool {
		holds.mu.Lock()
		defer holds.mu.Unlock()
		return !holds.spent[faultLine{fault, heldConsumer}]
	})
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
// hold acknowledges the delivery it took, once, and no delivery again is acknowledged on its own.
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

// A delivery that found no line acknowledges its message. A delivery again of that message that
// finds a line just added must not take its fault: if the first acknowledgement arrives, it settles it.
func TestAFaultLineTakesOnlyAMessageNewerThanEveryMessageTheDaemonChoseToAcknowledge(t *testing.T) {
	t.Parallel()
	for _, fault := range wakeFaults {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			r := newHoldRig(t, faultsFile(t, ""))
			holds := r.run.spec.holds
			lines := map[faultLine]bool{{fault, heldConsumer}: true, {fault, otherConsumer}: true}
			if took, taken := holds.take(heldWake{heldConsumer, 7}, nil); took != "" || taken {
				t.Fatalf("a delivery that found no line: fault %q, taken %t; want neither", took, taken)
			}
			for _, older := range []uint64{7, 6} {
				if took, taken := holds.take(heldWake{heldConsumer, older}, lines); took != "" || taken {
					t.Fatalf("message %d that found the line after the daemon chose to acknowledge message 7: fault %q, taken %t; want neither", older, took, taken)
				}
			}
			if took, taken := holds.take(heldWake{otherConsumer, 7}, lines); took != fault || !taken {
				t.Fatalf("control: message 7 of another consumer: fault %q, taken %t; want the %s line to take it", took, taken, fault)
			}
			if took, taken := holds.take(heldWake{heldConsumer, 8}, lines); took != fault || !taken {
				t.Fatalf("control: the next message: fault %q, taken %t; want the %s line to take it", took, taken, fault)
			}
		})
	}
}

func TestATermWakeLineTerminatesOneMessageOfItsReaderEachTimeTheLineComesBack(t *testing.T) {
	t.Parallel()
	line := "term-wake " + heldConsumer + "\n"
	r := newHoldRig(t, faultsFile(t, line))
	r.terminated(r.delivery(heldConsumer), "the first message of "+heldConsumer)
	r.acknowledgedAtOnce(r.delivery(otherConsumer), "a message of "+otherConsumer+", which no line names")
	r.acknowledgedAtOnce(r.delivery(heldConsumer), "the second message of "+heldConsumer+" while the line stays")
	r.beat(1)
	r.acknowledgedAtOnce(r.delivery(heldConsumer), "a message of "+heldConsumer+" an interval later, with the line still there")
	r.armed(2)
	writeFaults(t, r.file, "")
	r.beat(2)
	r.takesAgain(termWakeFault)
	r.acknowledgedAtOnce(r.delivery(heldConsumer), "a message of "+heldConsumer+" after the line went")
	writeFaults(t, r.file, line)
	r.terminated(r.delivery(heldConsumer), "the first message of "+heldConsumer+" after the line came back")
}

func TestATermWakeLineWhoseTerminationFailsTerminatesTheMessageWhenItComesBack(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, faultsFile(t, "term-wake "+heldConsumer+"\n"))
	first := r.delivery(heldConsumer)
	first.termFails = 1
	if r.acknowledge(first) {
		t.Fatal("the acknowledgement path reported settled a message whose termination failed")
	}
	progress, acks := first.asked()
	if terms, failed := first.terminations(); len(terms) != 0 || failed != 1 || len(acks) != 0 || len(progress) != 0 {
		t.Fatalf("terminations %v (%d failed), acknowledgements %v and reports in progress %v; want one failed termination and nothing else", terms, failed, acks, progress)
	}
	r.terminated(first.again(), "the delivery again of the message whose termination failed")
	r.acknowledgedAtOnce(r.delivery(heldConsumer), "the next message of "+heldConsumer+" while the line stays")
}

// After the hold acknowledged its message, a delivery again of that message is not held again
// when the line comes back: once JetStream has the acknowledgement, it ignores InProgress for it.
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

func TestAHeldMessageStaysUnacknowledgedAfterACloseBetweenHeartbeats(t *testing.T) {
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
				requireBrokerFaultRefused(t, row, holdWakeFault)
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

func requireBrokerFaultRefused(t *testing.T, row natsgrant.DaemonConsumer, fault string) {
	t.Helper()
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{row.Filter}})
	ctx := testwait.Context(t)
	advisories := watchAdvisories(t, js)
	reader, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: row.Name, FilterSubject: row.Filter, AckPolicy: jetstream.AckExplicitPolicy, AckWait: holdAckWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.OwnerFaultsFile = faultsFile(t, fault+" "+row.Name+"\n")
	spec.AckWait = holdAckWait
	normalized, specErr := normalizedSpec(spec)
	if specErr != nil {
		t.Fatal(specErr)
	}
	spec = normalized
	spec.holds = newWakeHolds(spec, js)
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
	if limit := consumerInfo(t, stream, row.Name).Config.MaxDeliver; limit != unlimitedDeliveries {
		t.Errorf("a %s line refused for %s left its delivery limit at %d, want %d (no limit)", fault, row.Name, limit, unlimitedDeliveries)
	}
	if seen := advisoriesUntilFence(t, stream, advisories); len(seen) != 0 {
		t.Errorf("a %s line refused for %s: JetStream advised %v, want no advisory", fault, row.Name, seen)
	}
}

func TestATermOrMaxDeliverLineOfAReaderOutsideTheWakeReadersIsRefusedOnTheServer(t *testing.T) {
	t.Parallel()
	rows, err := natsgrant.DaemonConsumers(captureProject)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := natsgrant.DaemonConsumers("OTHER")
	if err != nil {
		t.Fatal(err)
	}
	var outside []natsgrant.DaemonConsumer
	for _, row := range rows {
		if !strings.HasSuffix(row.Filter, ".wake") {
			outside = append(outside, row)
		}
	}
	for _, row := range foreign {
		if row.Name == foreignWakeReader {
			outside = append(outside, row)
		}
	}
	if len(outside) != len(rows)-len(wakeReaderRows(t))+1 {
		t.Fatalf("the readers outside the daemon's wake readers are %v, want the foreign wake reader and each of the daemon's other readers", outside)
	}
	for _, fault := range []string{termWakeFault, maxDeliverOneFault} {
		for _, row := range outside {
			t.Run(fault+"/"+row.Name, func(t *testing.T) {
				t.Parallel()
				requireBrokerFaultRefused(t, row, fault)
			})
		}
	}
}

func TestATermWakeLineTerminatesOneWakeOnTheServerAndJetStreamAdvisesItOnce(t *testing.T) {
	t.Parallel()
	for _, row := range wakeReaderRows(t) {
		wake := row.Name
		t.Run(wake, func(t *testing.T) {
			t.Parallel()
			js, stream := ownWakeStream(t)
			advisories := watchAdvisories(t, js)
			consumers, _, pool := startBrokerHold(t, js, consumerSpec(&lockedBuffer{}), faultsFile(t, "term-wake "+wake+"\n"))

			termed := publish(t, js, row.Filter, nativeWakeEnvelope(t, "termed-wake"))
			assertAcknowledgedThrough(t, stream, wake, termed)
			testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the termination to update the reader's last-handled time", func() bool {
				return !lagNamed(t, consumers.Lag(t.Context()), wake).LastHandledAt.IsZero()
			})
			if held := heldSequences(laneNamed(t, consumers, wake).progress); len(held) != 0 {
				t.Fatalf("after the termination the reader's progress holds %v, want nothing", held)
			}
			later := publish(t, js, row.Filter, nativeWakeEnvelope(t, "later-wake"))
			assertAcknowledgedThrough(t, stream, wake, later)

			want := []advisory{{kind: msgTerminated, consumer: wake, streamSeq: termed.Sequence, deliveries: 1}}
			if seen := advisoriesUntilFence(t, stream, advisories); !slices.Equal(seen, want) {
				t.Fatalf("JetStream advised %v, want %v: one termination, of the first wake, while the line stays", seen, want)
			}
			if writes := writeHandlers(t, pool); !slices.Equal(writes, []string{"termed-wake", "later-wake"}) {
				t.Fatalf("handled wakes %q, want each wake once", writes)
			}
		})
	}
}

func TestAMaxDeliverOneLineFailsOneWakeOnTheServerEachTimeTheLineComesBack(t *testing.T) {
	t.Parallel()
	for _, row := range wakeReaderRows(t) {
		wake := row.Name
		t.Run(wake, func(t *testing.T) {
			t.Parallel()
			js, stream := ownWakeStream(t)
			advisories := watchAdvisories(t, js)
			logs := &lockedBuffer{}
			line := "max-deliver-one " + wake + "\n"
			file := faultsFile(t, line)
			consumers, _, pool := startBrokerHold(t, js, consumerSpec(logs), file)

			first := publish(t, js, row.Filter, nativeWakeEnvelope(t, "first-failed-wake"))
			requireDroppedAtTheLimit(t, stream, wake, first, logs)
			requireSettledAfter(t, consumers, wake, time.Time{})
			later := publish(t, js, row.Filter, nativeWakeEnvelope(t, "later-wake"))
			assertAcknowledgedThrough(t, stream, wake, later)
			if limit := consumerInfo(t, stream, wake).Config.MaxDeliver; limit != 1 {
				t.Fatalf("while the line stays the delivery limit of %s is %d, want 1", wake, limit)
			}

			writeFaults(t, file, "")
			testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the line's departure to lift the delivery limit", func() bool {
				return consumerInfo(t, stream, wake).Config.MaxDeliver == unlimitedDeliveries &&
					strings.Contains(logs.String(), "it takes a wake again when it comes back")
			})
			writeFaults(t, file, line)
			before := laneNamed(t, consumers, wake).progress.lastHandled()
			second := publish(t, js, row.Filter, nativeWakeEnvelope(t, "second-failed-wake"))
			requireDroppedAtTheLimit(t, stream, wake, second, logs)
			requireSettledAfter(t, consumers, wake, before)

			want := []advisory{
				{kind: maxDeliveries, consumer: wake, streamSeq: first.Sequence, deliveries: 1},
				{kind: maxDeliveries, consumer: wake, streamSeq: second.Sequence, deliveries: 1},
			}
			if seen := advisoriesUntilFence(t, stream, advisories); !slices.Equal(seen, want) {
				t.Fatalf("JetStream advised %v, want %v: one wake of each appearance of the line failed at its limit, and none terminated", seen, want)
			}
			if writes := writeHandlers(t, pool); !slices.Equal(writes, []string{"first-failed-wake", "later-wake", "second-failed-wake"}) {
				t.Fatalf("handled wakes %q, want each wake once", writes)
			}
		})
	}
}

func requireDroppedAtTheLimit(t *testing.T, stream jetstream.Stream, wake string, failed *jetstream.PubAck, logs *lockedBuffer) {
	t.Helper()
	if testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		info := consumerInfo(t, stream, wake)
		return info.Config.MaxDeliver == 1 && info.Delivered.Stream >= failed.Sequence && info.AckFloor.Stream < failed.Sequence &&
			info.NumAckPending == 0 && info.NumPending == 0
	}) {
		return
	}
	info := consumerInfo(t, stream, wake)
	t.Fatalf("JetStream did not drop stream sequence %d of %s at its delivery limit in 10 s: limit %d, delivered %+v, ack floor %+v, %d pending acknowledgement, %d redelivered, %d not delivered; the daemon logged:\n%s",
		failed.Sequence, wake, info.Config.MaxDeliver, info.Delivered, info.AckFloor, info.NumAckPending, info.NumRedelivered, info.NumPending, logs.String())
}

func requireSettledAfter(t *testing.T, consumers *Consumers, wake string, before time.Time) {
	t.Helper()
	progress := laneNamed(t, consumers, wake).progress
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the failed wake to update the reader's last-handled time and leave its progress", func() bool {
		return progress.lastHandled().After(before) && len(heldSequences(progress)) == 0
	})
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
	return startHoldWithAckWait(t, js, spec, file, holdAckWait)
}

// cueAckWait is the acknowledgement window of the cue tests. It is shorter than holdAckWait so
// that the tests of the tagged build keep within the deadline of their Bazel target.
const cueAckWait = 2 * time.Second

func startCueHold(t *testing.T, js jetstream.JetStream, file string) {
	t.Helper()
	startHoldWithAckWait(t, js, consumerSpec(&lockedBuffer{}), file, cueAckWait)
}

func startHoldWithAckWait(t *testing.T, js jetstream.JetStream, spec ConsumerSpec, file string, ackWait time.Duration) (*Consumers, func(), *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	createWrites(t, pool)
	spec.AckWait = ackWait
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

// wakeAnswer is one answer that the test's NATS server received on a reader's acknowledgement subject.
type wakeAnswer struct {
	delivered uint64
	streamSeq uint64
	payload   string
}

func inProgress(seq uint64) wakeAnswer {
	return wakeAnswer{delivered: 1, streamSeq: seq, payload: "+WPI"}
}

func watchAnswers(t *testing.T, js jetstream.JetStream, reader string) *nats.Subscription {
	t.Helper()
	sub, err := js.Conn().SubscribeSync("$JS.ACK." + notificationStream + "." + reader + ".>")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := js.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return sub
}

// readAnswer requires the hub's subject form
// $JS.ACK.<stream>.<reader>.<delivery count>.<stream sequence>.<consumer sequence>.<time>.<pending>.
func readAnswer(t *testing.T, message *nats.Msg, reader string) wakeAnswer {
	t.Helper()
	tokens := strings.Split(message.Subject, ".")
	if len(tokens) != 9 || tokens[0] != "$JS" || tokens[1] != "ACK" || tokens[2] != notificationStream || tokens[3] != reader {
		t.Fatalf("an answer on %s, want $JS.ACK.%s.%s and five numbers", message.Subject, notificationStream, reader)
	}
	var numbers [5]uint64
	for i, token := range tokens[4:] {
		n, err := strconv.ParseUint(token, 10, 64)
		if err != nil {
			t.Fatalf("an answer on %s: token %q is not a number", message.Subject, token)
		}
		numbers[i] = n
	}
	return wakeAnswer{delivered: numbers[0], streamSeq: numbers[1], payload: string(message.Data)}
}

// awaitAnswer reads the answers that the server receives until want, within 15 s, and fails on
// an answer that is neither want nor one of also.
func awaitAnswer(t *testing.T, sub *nats.Subscription, reader string, want wakeAnswer, also ...wakeAnswer) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); ; {
		message, err := sub.NextMsg(time.Until(end))
		if err != nil {
			t.Fatalf("the server did not receive %+v on the acknowledgement subject of %s in 15 s: %v", want, reader, err)
		}
		seen := readAnswer(t, message, reader)
		if seen == want {
			return
		}
		if !slices.Contains(also, seen) {
			t.Fatalf("before %+v the server received %+v, want only %+v", want, seen, also)
		}
	}
}

// answersSoFar are the answers the server received before now. The daemon answers on the test's own
// connection, and the server echoes each publish of a connection before it answers the connection's
// next PING, so a flush brings every earlier answer.
func answersSoFar(t *testing.T, js jetstream.JetStream, sub *nats.Subscription, reader string) []wakeAnswer {
	t.Helper()
	if err := js.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	var seen []wakeAnswer
	for {
		pending, _, err := sub.Pending()
		if err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			return seen
		}
		message, err := sub.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, readAnswer(t, message, reader))
	}
}

// replaceFaults changes the fault file in one step, as a ConfigMap update does, so that no read
// sees it half written.
func replaceFaults(t *testing.T, file, faults string) {
	t.Helper()
	next := file + ".next"
	writeFaults(t, next, faults)
	if err := os.Rename(next, file); err != nil {
		t.Fatal(err)
	}
}

// heldFor requires, for more than one acknowledgement window of the cue tests, pending
// unacknowledged wakes of reader, an ack floor below floorBelow, and, where again is false, no wake
// delivered again.
func heldFor(t *testing.T, stream jetstream.Stream, reader, what string, pending int, floorBelow uint64, again bool) {
	t.Helper()
	for end := time.Now().Add(cueAckWait + cueAckWait/4); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		info := consumerInfo(t, stream, reader)
		if info.NumAckPending != pending || info.AckFloor.Stream >= floorBelow || !again && info.NumRedelivered != 0 {
			t.Fatalf("%s: %d pending acknowledgement, %d redelivered, ack floor %+v; want %d pending, the floor below %d, and none delivered again: %t",
				what, info.NumAckPending, info.NumRedelivered, info.AckFloor, pending, floorBelow, !again)
		}
	}
}

// holdTwoWakes stores two wakes of reader while a hold-all-wakes line of it is in the fault file,
// and requires both held apart for more than one acknowledgement window, with only +WPI for each.
func holdTwoWakes(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, answers *nats.Subscription, reader string) (first, second *jetstream.PubAck) {
	t.Helper()
	first = publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "first-held-wake"))
	second = publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "second-held-wake"))
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "both wakes to be delivered and the reader to pull again", func() bool {
		info := consumerInfo(t, stream, reader)
		return info.Delivered.Stream == second.Sequence && info.NumWaiting > 0
	})
	heldFor(t, stream, reader, "while hold-all-wakes holds two wakes", 2, first.Sequence, false)
	reported := map[uint64]bool{}
	for _, seen := range answersSoFar(t, js, answers, reader) {
		if seen != inProgress(first.Sequence) && seen != inProgress(second.Sequence) {
			t.Fatalf("while hold-all-wakes holds two wakes the server received %+v, want only +WPI for wakes %d and %d", seen, first.Sequence, second.Sequence)
		}
		reported[seen.streamSeq] = true
	}
	if !reported[first.Sequence] || !reported[second.Sequence] {
		t.Fatalf("while hold-all-wakes holds two wakes, the wakes reported in progress are %v, want %d and %d", reported, first.Sequence, second.Sequence)
	}
	return first, second
}

// Cases (a2) and (a3) of v-wake-lag-alert: a hold-all-wakes line holds every wake of its reader,
// and a cue line gives its answer to the one held wake that it names, by stream sequence or as
// first, while the reader's other wake stays held until no line holds it. Each answer is tested
// with first, and +ACK and -NAK with a stream sequence too.
func TestACueLineAnswersTheOneHeldWakeItNames(t *testing.T) {
	t.Parallel()
	wake := brokerWakeReader
	type cueCase struct{ answer, named string }
	var cases []cueCase
	for _, answer := range cueAnswers {
		cases = append(cases, cueCase{answer, firstHeldWake})
	}
	cases = append(cases, cueCase{"+ACK", "sequence"}, cueCase{"-NAK", "sequence"})
	for _, c := range cases {
		answer, named := c.answer, c.named
		t.Run(answer+"/"+named, func(t *testing.T) {
			t.Parallel()
			js, stream := ownWakeStream(t)
			answers := watchAnswers(t, js, wake)
			hold := holdAllWakesFault + " " + wake + "\n"
			file := faultsFile(t, hold)
			startCueHold(t, js, file)
			first, second := holdTwoWakes(t, js, stream, answers, wake)

			// first names the older wake. The cue by stream sequence names the newer wake, so that it
			// cannot pass by naming the oldest.
			cued, other, selector := first, second, firstHeldWake
			if named == "sequence" {
				cued, other, selector = second, first, strconv.FormatUint(second.Sequence, 10)
			}
			cue := fmt.Sprintf("%s %s %s %s\n", answerWakeFault, wake, selector, answer)
			payload := answer
			if answer == "empty" {
				payload = ""
			}
			given := wakeAnswer{delivered: 1, streamSeq: cued.Sequence, payload: payload}
			settles := answer != "-NAK" && answer != "+WPI"
			floorBelow := first.Sequence
			if named == firstHeldWake && settles {
				floorBelow = second.Sequence
			}
			pending := 2
			if settles {
				pending = 1
			}
			var cuedAgain []wakeAnswer
			if answer == "+WPI" {
				cuedAgain = []wakeAnswer{inProgress(cued.Sequence)}
			}
			onlyThese := func(what string, allowed []wakeAnswer) {
				t.Helper()
				for _, seen := range answersSoFar(t, js, answers, wake) {
					if !slices.Contains(allowed, seen) {
						t.Fatalf("%s the server received %+v, want only %+v", what, seen, allowed)
					}
				}
			}

			replaceFaults(t, file, hold+cue)
			awaitAnswer(t, answers, wake, given, inProgress(first.Sequence), inProgress(second.Sequence))
			heldFor(t, stream, wake, "after "+strings.TrimSpace(cue)+" while hold-all-wakes stays", pending, floorBelow, answer == "-NAK")
			onlyThese(fmt.Sprintf("after %+v while hold-all-wakes stays,", given), append([]wakeAnswer{inProgress(other.Sequence)}, cuedAgain...))

			replaceFaults(t, file, cue)
			awaitAnswer(t, answers, wake, wakeAnswer{delivered: 1, streamSeq: other.Sequence, payload: "+ACK"}, append([]wakeAnswer{inProgress(other.Sequence)}, cuedAgain...)...)
			if settles {
				assertAcknowledgedThrough(t, stream, wake, second)
				onlyThese("after hold-all-wakes went", nil)
				return
			}
			heldFor(t, stream, wake, "after hold-all-wakes went while "+strings.TrimSpace(cue)+" stays", 1, cued.Sequence, answer == "-NAK")
			onlyThese("after hold-all-wakes went while the cue stays", cuedAgain)
			writeFaults(t, file, "")
			assertAcknowledgedThrough(t, stream, wake, second)
		})
	}
}

// Case (a3) of v-wake-lag-alert at a delivery limit of 1: a -NAK cue, with a max-deliver-one line
// of the reader in the file, sets the limit to 1 and sends -NAK for the first held wake. JetStream
// gives that wake up, while the second stays in progress. The limit goes when the line goes.
func TestANakCueUnderMaxDeliverOneGivesUpOnlyTheWakeItNames(t *testing.T) {
	t.Parallel()
	wake := brokerWakeReader
	js, stream := ownWakeStream(t)
	advisories := watchAdvisories(t, js)
	answers := watchAnswers(t, js, wake)
	hold := holdAllWakesFault + " " + wake + "\n"
	file := faultsFile(t, hold)
	startCueHold(t, js, file)
	first, second := holdTwoWakes(t, js, stream, answers, wake)
	if limit := consumerInfo(t, stream, wake).Config.MaxDeliver; limit != unlimitedDeliveries {
		t.Fatalf("before the cue the delivery limit of %s is %d, want %d (no limit)", wake, limit, unlimitedDeliveries)
	}

	replaceFaults(t, file, hold+maxDeliverOneFault+" "+wake+"\n"+answerWakeFault+" "+wake+" "+firstHeldWake+" -NAK\n")
	awaitAnswer(t, answers, wake, wakeAnswer{delivered: 1, streamSeq: first.Sequence, payload: "-NAK"}, inProgress(first.Sequence), inProgress(second.Sequence))
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the server to give up the first wake at its limit", func() bool {
		return consumerInfo(t, stream, wake).NumAckPending < 2
	})
	for end := time.Now().Add(cueAckWait + cueAckWait/4); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if info := consumerInfo(t, stream, wake); info.Config.MaxDeliver != 1 || info.NumAckPending != 1 || info.NumPending != 0 ||
			info.Delivered.Stream != second.Sequence || info.AckFloor.Stream >= second.Sequence {
			t.Fatalf("after the first wake's -NAK: limit %d, %d pending acknowledgement, %d not delivered, delivered %+v, ack floor %+v; want the first given up and the second open at a limit of 1",
				info.Config.MaxDeliver, info.NumAckPending, info.NumPending, info.Delivered, info.AckFloor)
		}
	}
	later := answersSoFar(t, js, answers, wake)
	for _, seen := range later {
		if seen != inProgress(second.Sequence) {
			t.Fatalf("after the first wake's -NAK the server received %+v, want only +WPI for wake %d", seen, second.Sequence)
		}
	}
	if len(later) == 0 {
		t.Fatalf("after the first wake's -NAK wake %d was not reported in progress", second.Sequence)
	}
	want := []advisory{{kind: maxDeliveries, consumer: wake, streamSeq: first.Sequence, deliveries: 1}}
	if seen := advisoriesUntilFence(t, stream, advisories); !slices.Equal(seen, want) {
		t.Fatalf("JetStream advised %v, want %v: the first wake given up at its limit, and the second still open", seen, want)
	}

	writeFaults(t, file, "")
	assertAcknowledgedThrough(t, stream, wake, second)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the max-deliver-one line's departure to lift the delivery limit", func() bool {
		return consumerInfo(t, stream, wake).Config.MaxDeliver == unlimitedDeliveries
	})
}

// Case (a2) of v-wake-lag-alert: a cue with a time names no wake before that time, so the staging
// test can write the cue before the kubelet brings the file to the pod, and the answer still comes
// at the time the case needs.
func TestACueWithATimeAnswersItsWakeOnlyAtOrAfterThatTime(t *testing.T) {
	t.Parallel()
	wake := brokerWakeReader
	js, stream := ownWakeStream(t)
	answers := watchAnswers(t, js, wake)
	hold := holdAllWakesFault + " " + wake + "\n"
	file := faultsFile(t, hold)
	startCueHold(t, js, file)
	first, second := holdTwoWakes(t, js, stream, answers, wake)

	at := time.Now().Add(2 * cueAckWait).Truncate(time.Second)
	cue := fmt.Sprintf("%s %s %s +ACK %s\n", answerWakeFault, wake, firstHeldWake, at.UTC().Format(time.RFC3339))
	replaceFaults(t, file, hold+cue)
	for time.Now().Before(at.Add(-time.Second)) {
		if info := consumerInfo(t, stream, wake); info.NumAckPending != 2 || info.AckFloor.Stream >= first.Sequence {
			t.Fatalf("%s before %s: %d pending acknowledgement, ack floor %+v; want both wakes held until the cue's time",
				time.Now().UTC().Format(time.RFC3339Nano), at.Format(time.RFC3339), info.NumAckPending, info.AckFloor)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, seen := range answersSoFar(t, js, answers, wake) {
		if seen != inProgress(first.Sequence) && seen != inProgress(second.Sequence) {
			t.Fatalf("before the cue's time %s the server received %+v, want only +WPI for wakes %d and %d", at.Format(time.RFC3339), seen, first.Sequence, second.Sequence)
		}
	}

	awaitAnswer(t, answers, wake, wakeAnswer{delivered: 1, streamSeq: first.Sequence, payload: "+ACK"}, inProgress(first.Sequence), inProgress(second.Sequence))
	heldFor(t, stream, wake, "after the cue's time", 1, second.Sequence, false)
	for _, seen := range answersSoFar(t, js, answers, wake) {
		if seen != inProgress(second.Sequence) {
			t.Fatalf("after the first wake's +ACK the server received %+v, want only +WPI for wake %d", seen, second.Sequence)
		}
	}
	writeFaults(t, file, "")
	assertAcknowledgedThrough(t, stream, wake, second)
}
