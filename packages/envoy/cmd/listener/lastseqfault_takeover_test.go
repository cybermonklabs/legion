//go:build odatrace

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleholder"
)

// The named outcomes of rows A1 and A2, and where their owner names them.
const (
	lsfTakeoverOutcome = "duplicates and a delay (inferred), as the inventory gives them"
	lsfHandoverOutcome = "a skipped role message with no gap told, through the pass's drop of a message stored before the record's base less its keep window (runTakeoverPass, cmd/listener/role_takeover.go) (inferred)"
	lsfOutcomeSource   = "dispatch://INFRA-7052/spec#b-storage-expect-empty"
)

// lsfNoRead is why row A1's second writer makes no read the faulted read can meet.
const lsfNoRead = "the claim route writes the record with no read of its subject before it (publishTakeover, role_takeover.go)"

// The role a takeover or handover record of the lastseqfault rows names, the session it was taken
// from, the session that took it (row A1) and the successor that claimed it naming the previous
// session (row A2), and the principal both sessions of the handover last registered as.
const (
	lsfTakenRole = "lsf-taken-role"
	lsfPrevious  = "ses_lsf_previous"
	lsfTaker     = "ses_lsf_taker"
	lsfSuccessor = "ses_lsf_successor"
	lsfPrincipal = "person:lsf@example.com"
)

const (
	// lsfRoleMessages are the role messages on the previous session's subject before either
	// write, and lsfCopiedFirst how many of them the record's first passes copied before the copy
	// of the next one failed.
	lsfRoleMessages = 4
	lsfCopiedFirst  = 2
	// lsfSweeps is how many sweeps of the record's passes run once the fault has cleared: one that
	// finds the previous session's floor missed, one that copies from where it starts, and one
	// that finds nothing more.
	lsfSweeps = 3
	// lsfReclaimAfter is how long after the first claim row A2's successor claims the role again:
	// past the keep window of a role message with no keep time (roleholder.KeptRoleWindow).
	lsfReclaimAfter = roleholder.KeptRoleWindow + 10*time.Minute
	// lsfInFlightSkew is how far apart the two listeners' clocks are in row A2's in-flight shape,
	// as two deployments' clocks can be.
	lsfInFlightSkew = 3 * time.Second
)

// inFlightNoControl is why an in-flight control's planted reader holds nothing under fault, so the
// control's outcome is none.
func inFlightNoControl(fault lastseqfault.Fault) string {
	why := "the transient fault fails only the second write's check (testnats.LastSeqCheck), so no read answers \"not found\""
	if fault != lastseqfault.Transient {
		why = "no read the planted reader acts on answered \"not found\": the claim route writes a takeover record with no read " +
			"before it (publishTakeover, role_takeover.go), and a handover record after the guard's read of its subject, " +
			"which may find the first record landed or not, its write landing only where that read finds the subject empty " +
			"(publishHandover, role_handover.go; bus.CreateIfAbsent); and the claim's own handover read the record once the " +
			"second write had landed"
	}
	return why + ", so the planted reader held nothing; and the second copy is a fresh " +
		"record like the first, no pass having run between them, so a pass of either starts at the previous session's " +
		"floor or first message (runTakeoverPass, takeoverStart) with bases seconds apart, inside every role " +
		"message's keep window (runTakeoverPass's keptCopyWindow): no plausible change reading two fresh records reaches a skip"
}

// errLastSeqCopyFailed is the failure of the copy that ends the record's first pass (the
// beforeCopy seam), as a copy the stream refuses ends one.
var errLastSeqCopyFailed = errors.New("lastseqfault: the copy of this role message failed")

// Row A1: the claim route's takeover record (bus.Client.WriteTakeoverRecord, internal/bus/takeover.go,
// written by publishTakeover, role_takeover.go), under a fresh attempt id, so only a resend
// of the same attempt meets a subject that holds a record; the bus sends a conditional write once
// (bus.Client.sendStored), so the resend is the inventory's. Two
// listeners run on the rig, each a delivery configuration of its own
// (newListenerDeliveryHarnessOn) on a connection to the rig's member for its contender. The role's
// claim names the session that took it, and four role messages are on the previous session's
// subject, each stored as the role lane forwards a message (roleForward, forwardAndWait).
//
//   - The first writer is the first listener: its write of the record, as publishTakeover writes it
//     (the attempt fixed, so the case names the subject), and then the record's first passes on
//     that listener (passRecords and runTakeoverPasses, role_takeover.go): one finds the
//     previous session's floor missed, the next copies the first two role messages to the role's
//     kept lane and stops where the copy of the third fails (the beforeCopy seam), writing the
//     record at that message (runTakeoverPass's stop, once keepTakenRoleFrame fails).
//   - The second writer is a resend of the claim's write, byte for byte, through the same
//     WriteTakeoverRecord on the second listener's connection. The claim's own first write is that
//     same body, so the stored copies give it to the second writer, whose value it holds.
//
// Once the fault has cleared, the second listener runs lsfSweeps sweeps of the record's passes,
// passRecords and runTakeoverPasses as a sweep runs them, on its own configuration, whose keeps,
// dead letters and expiry notices are tallied as they answer. Skipped is read from the stream: a
// role message stored before the fault is skipped when the role's kept lane, which hands the role's
// next holder each copy, holds no copy of it after those sweeps, and no dead letter or notice told
// of it; a pass that leaves a role message uncopied publishes nothing (runTakeoverPass).
// Effects are the record's copies on its subject, the record the passes read, and what they copied.
//
// The planted change of both controls is a reader in front of the pass that ignores the fault: it
// reads a fresh record (Next 0) over an earlier copy that had started as a resend of a record
// already run, never as a write that should have been refused, and hands the pass that record
// with its Next moved to where the previous session's subject ends, so as not to copy again what
// the earlier copy copied. The real pass then runs from there.
func TestLastSeqFaultTheTakeoverRecord(t *testing.T) {
	subject := bus.TakeoverSubject(lsfTakenRole, lsfPrevious, id.New())
	var race *takeoverRace
	lastseqfault.Run(t, lastseqfault.Case{
		Row:                "A1",
		Writer:             asks.WriterListener,
		Record:             "a role's takeover record (bus.Client.WriteTakeoverRecord, internal/bus/takeover.go)",
		Owner:              "INFRA-7052",
		NamedOutcome:       lsfTakeoverOutcome,
		NamedOutcomeSource: lsfOutcomeSource,
		NoRead:             lsfNoRead,
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              lastseqfault.AfterLanding,
		Provision:          provisionLastSeqStream,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newTakeoverRace(t, rig, subject, lsfTaker)
			claim := bus.TakeoverRecord{Role: lsfTakenRole, Previous: lsfPrevious, ClaimedAt: race.first.now().UnixMilli()}
			first := &lastseqfault.Contender{
				Name: lastSeqFirstListener,
				Write: func(ctx context.Context) error {
					return race.claimAndPass(ctx, func(ctx context.Context) error {
						return race.first.client.WriteTakeoverRecord(ctx, subject, claim)
					})
				},
				Owns: func(data []byte) bool {
					record, ok := decodeLastSeqRecord(data)
					return ok && record.ClaimedAt == claim.ClaimedAt && (record.Next != 0 || record.FloorMissed)
				},
			}
			second := &lastseqfault.Contender{
				Name:  lastSeqSecondListener,
				Write: func(ctx context.Context) error { return race.second.client.WriteTakeoverRecord(ctx, subject, claim) },
				Owns: func(data []byte) bool {
					record, ok := decodeLastSeqRecord(data)
					return ok && record == claim
				},
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.afterFault(ctx, t, trial).skipped()
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return race.afterFault(ctx, t, trial).effects
		},
	})
}

// Row A2: the claim route's handover record (bus.Client.WriteHandoverRecord, internal/bus/takeover.go,
// written by publishHandover, role_handover.go), whose subject is one for every claim of the
// role by the successor naming the previous session (bus.HandoverSubject). The
// claim route writes it at each such claim (roleSetHandler reads previous_session_id and calls
// claimHandover, which calls publishHandover), and a refusal is an
// earlier claim's record whose passes go on (WriteHandoverRecord answers it nil): "a
// session that claims its role again at every registration costs one record". The rig is row A1's,
// with the role's claim naming the successor, and the known-session store open on each listener
// with both sessions last registered as one principal, as the handover rule requires
// (handoverStands); the previous session has no registration, so no pass reads it live.
//
//   - The first writer is the first listener: the successor's claim, publishHandover on its
//     configuration, and the record's first passes, as in row A1.
//   - The second writer is the successor's claim of the role again, lsfReclaimAfter later,
//     publishHandover on the second listener, whose clock reads that later time, so a record it
//     writes is claimed then (publishHandover's ClaimedAt). It writes one only where the guard of
//     its write (WriteHandoverRecord, bus.CreateIfAbsent) finds the subject empty.
//
// The premise, which the case sets and Effects states: the first record's passes copied only role
// messages 1 and 2 and did not finish within the hour before the re-claim; the copy of the third
// failed and none was made since.
//
// Once the fault has cleared, the second listener runs lsfSweeps sweeps of the record's passes, as
// the claim's own handover runs them on the listener that took the claim (startHandover,
// runTakenRoleDrain, roleSetHandler, role_takeover.go), on its clock. Skipped and Effects are
// read as in row A1; a handover pass copies a role message of any role (takenFrame),
// and drops one stored before the record's base less its keep window (runTakeoverPass).
//
// The planted change of each control takes the guard away: the second writer publishes the record
// at expected sequence 0 with no read before it (publishUnguardedHandover). No reader of a control
// is planted, so the role message it skips is one the real pass dropped, the row's named outcome,
// which each control must show (unguardedHandoverExpect).
func TestLastSeqFaultTheHandoverRecord(t *testing.T) {
	subject := bus.HandoverSubject(lsfTakenRole, lsfPrevious, lsfSuccessor)
	var race *takeoverRace
	lastseqfault.Run(t, lastseqfault.Case{
		Row:                "A2",
		Writer:             asks.WriterListener,
		Record:             "a claim's handover record (bus.Client.WriteHandoverRecord, internal/bus/takeover.go)",
		Owner:              "INFRA-7052",
		NamedOutcome:       lsfHandoverOutcome,
		NamedOutcomeSource: lsfOutcomeSource,
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              lastseqfault.AfterLanding,
		Provision:          provisionLastSeqStream,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newTakeoverRace(t, rig, subject, lsfSuccessor)
			reclaim := publishHandover
			if lastSeqPlanted(trial) {
				race.unguarded, reclaim = true, publishUnguardedHandover
			}
			reclaimed := time.Now().Add(lsfReclaimAfter)
			race.second.now = func() time.Time { return reclaimed }
			first := &lastseqfault.Contender{
				Name: lastSeqFirstListener,
				Write: func(ctx context.Context) error {
					return race.claimAndPass(ctx, func(ctx context.Context) error {
						return publishHandover(ctx, race.first, lsfTakenRole, lsfPrevious, lsfSuccessor)
					})
				},
				Owns: func(data []byte) bool {
					record, ok := decodeLastSeqRecord(data)
					return ok && record.ClaimedAt == race.firstClaimedAt
				},
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecondListener,
				Write: func(ctx context.Context) error {
					return reclaim(ctx, race.second, lsfTakenRole, lsfPrevious, lsfSuccessor)
				},
				// WriteHandoverRecord answers a refusal nil, as the record already there, so the
				// second writer's value is a handover record of the claim standing: the first
				// writer's own first write, a record at Next 0 that no pass moved, holds it too.
				Owns: func(data []byte) bool {
					record, ok := decodeLastSeqRecord(data)
					return ok && (record.ClaimedAt == reclaimed.UnixMilli() ||
						record.ClaimedAt == race.firstClaimedAt && record.Next == 0 && !record.FloorMissed && !record.Finished)
				},
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.afterFault(ctx, t, trial).skipped()
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			lines := []string{fmt.Sprintf("premise: the first record's passes copied only role messages 1 and 2, and did not finish in the %s before the successor's re-claim", lsfReclaimAfter)}
			return append(lines, race.afterFault(ctx, t, trial).effects...)
		},
		Expect: unguardedHandoverExpect(),
	})
}

// Row A1, the in-flight shape: a resend of the claim's takeover record sent while the first send is
// unanswered, both in flight together (lastseqfault.BeforeLanding). The rig is row A1's. The first
// writer is the first listener's WriteTakeoverRecord of the claim's record, with no pass of it
// before the second write; the second is the same record body, byte for byte, through
// WriteTakeoverRecord on the second listener, followed, once it is answered nil, by the claim's own
// handover on that listener (claimAndHandOver). The harness still lands the first write before the
// fault and the second after it, which is how a trial places the fault between them. Both writers'
// copies are one body, so each Owns names that body.
//
// The sweeps after the fault, Skipped and Effects are row A1's. The planted change of both
// controls is a reader that ignores the fault: it holds a record STREAM.INFO lists and whose read
// answers "not found" (TakeoverRecords) as removed, while the subject's count stands, as
// TakeoverRecords already holds a finished record while its count stands (finishedTakeovers.read), so
// every later sweep leaves the record out and no pass copies its role messages. It can act only
// where a read answers "not found": in this shape the claim route makes no read before its write,
// and the claim's own handover reads once the second write has landed. Where that read answers the
// record, and under the transient fault, which fails no read, the control outcome is none: the
// case expects it (inFlightExpect), and Effects says it happened.
func TestLastSeqFaultTheTakeoverRecordInFlight(t *testing.T) {
	subject := bus.TakeoverSubject(lsfTakenRole, lsfPrevious, id.New())
	var race *takeoverRace
	lastseqfault.Run(t, lastseqfault.Case{
		Row:                "A1",
		Writer:             asks.WriterListener,
		Record:             "a role's takeover record, the in-flight shape: a resend sent while the first send is unanswered (bus.Client.WriteTakeoverRecord, internal/bus/takeover.go)",
		Owner:              "INFRA-7052",
		NamedOutcome:       lsfTakeoverOutcome,
		NamedOutcomeSource: lsfOutcomeSource,
		NoRead:             lsfNoRead,
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              lastseqfault.BeforeLanding,
		Provision:          provisionLastSeqStream,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newTakeoverRace(t, rig, subject, lsfTaker)
			race.inFlight, race.planted = true, lastSeqPlanted(trial)
			claim := bus.TakeoverRecord{Role: lsfTakenRole, Previous: lsfPrevious, ClaimedAt: race.first.now().UnixMilli()}
			owns := func(data []byte) bool {
				record, ok := decodeLastSeqRecord(data)
				return ok && record == claim
			}
			first := &lastseqfault.Contender{
				Name: lastSeqFirstListener,
				Write: func(ctx context.Context) error {
					return race.claimOnly(ctx, func(ctx context.Context) error {
						return race.first.client.WriteTakeoverRecord(ctx, subject, claim)
					})
				},
				Owns: owns,
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecondListener,
				Write: func(ctx context.Context) error {
					return race.claimAndHandOver(ctx, func(ctx context.Context) error {
						return race.second.client.WriteTakeoverRecord(ctx, subject, claim)
					}, false)
				},
				Owns: owns,
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.afterFault(ctx, t, trial).skipped()
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return race.afterFault(ctx, t, trial).effects
		},
		Expect: inFlightExpect(),
	})
}

// Row A2, the in-flight shape: two claims' handover writes at once, from the two listeners, which
// nothing orders (lastseqfault.BeforeLanding). The rig is row A2's. The first writer is
// publishHandover on the first listener, with no pass before the second write; the second is
// publishHandover on the second listener, whose clock runs lsfInFlightSkew ahead, as two
// deployments' clocks can, followed by that claim's own handover (claimAndHandOver), which the claim
// route starts whatever the handover write answered (roleSetHandler). The harness still lands the
// first write before the fault and the second after it. WriteHandoverRecord answers a refusal nil,
// as the record already there, so the second writer's value is a handover
// record of the claim standing, which the first writer's record holds too.
//
// The sweeps after the fault, Skipped and Effects are row A2's, with no premise: no pass ran before
// the second write. The planted change of both controls is row A1's in-flight one, which acts only
// where a read answers "not found", and the control outcome where none did is none, as the case
// expects (inFlightExpect).
func TestLastSeqFaultTheHandoverRecordInFlight(t *testing.T) {
	subject := bus.HandoverSubject(lsfTakenRole, lsfPrevious, lsfSuccessor)
	var race *takeoverRace
	lastseqfault.Run(t, lastseqfault.Case{
		Row:                "A2",
		Writer:             asks.WriterListener,
		Record:             "a claim's handover record, the in-flight shape: two claims' writes at once from two listeners (bus.Client.WriteHandoverRecord, internal/bus/takeover.go)",
		Owner:              "INFRA-7052",
		NamedOutcome:       lsfHandoverOutcome,
		NamedOutcomeSource: lsfOutcomeSource,
		NoRead:             lastseqfault.NoReadBeforeLanding,
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              lastseqfault.BeforeLanding,
		Provision:          provisionLastSeqStream,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newTakeoverRace(t, rig, subject, lsfSuccessor)
			race.inFlight, race.planted = true, lastSeqPlanted(trial)
			race.second.now = func() time.Time { return time.Now().Add(lsfInFlightSkew) }
			first := &lastseqfault.Contender{
				Name: lastSeqFirstListener,
				Write: func(ctx context.Context) error {
					return race.claimOnly(ctx, func(ctx context.Context) error {
						return publishHandover(ctx, race.first, lsfTakenRole, lsfPrevious, lsfSuccessor)
					})
				},
				Owns: func(data []byte) bool {
					record, ok := decodeLastSeqRecord(data)
					return ok && record.ClaimedAt == race.firstClaimedAt
				},
			}
			second := &lastseqfault.Contender{
				Name: lastSeqSecondListener,
				Write: func(ctx context.Context) error {
					return race.claimAndHandOver(ctx, func(ctx context.Context) error {
						return publishHandover(ctx, race.second, lsfTakenRole, lsfPrevious, lsfSuccessor)
					}, true)
				},
				Owns: func(data []byte) bool {
					record, ok := decodeLastSeqRecord(data)
					return ok && (record.ClaimedAt > race.firstClaimedAt ||
						record.ClaimedAt == race.firstClaimedAt && record.Next == 0 && !record.FloorMissed && !record.Finished)
				},
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.afterFault(ctx, t, trial).skipped()
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return race.afterFault(ctx, t, trial).effects
		},
		Expect: inFlightExpect(),
	})
}

// inFlightExpect is what the in-flight shape's trials show where it is not the default: each
// planted control shows no harm, for inFlightNoControl's reason.
func inFlightExpect() map[lastseqfault.Trial]lastseqfault.Expectation {
	expect := map[lastseqfault.Trial]lastseqfault.Expectation{}
	for _, trial := range (lastseqfault.Case{Shape: lastseqfault.BeforeLanding}).Trials() {
		if trial.Variant == lastseqfault.PlantedSuccess || trial.Variant == lastseqfault.PlantedNoGate {
			expect[trial] = lastseqfault.Expectation{None: inFlightNoControl(trial.Fault)}
		}
	}
	return expect
}

// unguardedHandoverExpect is what row A2's after-landing controls show: a skipped role message, the
// row's named outcome, and no other harm.
func unguardedHandoverExpect() map[lastseqfault.Trial]lastseqfault.Expectation {
	expect := map[lastseqfault.Trial]lastseqfault.Expectation{}
	for _, trial := range (lastseqfault.Case{Shape: lastseqfault.AfterLanding}).Trials() {
		if lastSeqPlanted(trial) {
			expect[trial] = lastseqfault.Expectation{Harms: []string{"skipped"}}
		}
	}
	return expect
}

// publishUnguardedHandover is publishHandover without the guard's reads: it publishes the same body
// on the same subject at expected sequence 0, within the same bound.
func publishUnguardedHandover(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, previous, successor string) error {
	body, err := json.Marshal(bus.TakeoverRecord{ClaimedAt: cfg.now().UnixMilli()})
	if err != nil {
		return err
	}
	writeCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, sendRequestBound(takeoverRecordWindow))
	defer cancel()
	_, err = cfg.client.JS().Publish(bus.HandoverSubject(role, previous, successor), body,
		natsgo.ExpectLastSequencePerSubject(0), natsgo.RetryAttempts(0), natsgo.Context(writeCtx))
	return err
}

// lastSeqMessage is one role message on the previous session's subject: its sequence there and its
// event id, which a copy keeps.
type lastSeqMessage struct {
	seq   uint64
	event string
}

// takeoverRace is one run of row A1 or A2: the record's subject, the two listeners'
// configurations, the role messages on the previous session's subject, how far the first writer's
// passes copied them, and what the passes after the fault did.
type takeoverRace struct {
	subject       string
	first, second listenerDeliveryHandlerConfig
	messages      []lastSeqMessage
	// firstClaimedAt is the ClaimedAt of the first writer's record, copied is the Next its passes
	// wrote, and firstLast the sequence of its last write: every later copy on the subject is the
	// second writer's.
	firstClaimedAt   int64
	copied           uint64
	firstLast        uint64
	afterFaultResult *takeoverAfter
	// planted is set for a control, whose readers run the planted change, and inFlight for the
	// in-flight shape. unguarded is set for row A2's after-landing controls, whose planted change is
	// the second writer's write. heldRemoved is, for the in-flight shape's planted reader, each
	// subject it read as removed and the count of messages the stream listed on it then; handedOver
	// says what the second writer's claim's own handover read.
	planted     bool
	inFlight    bool
	unguarded   bool
	heldRemoved map[string]uint64
	handedOver  string
}

// claimOnly is the first writer of the in-flight shape: claim, its write of the record, with no
// pass of it before the second write, which is in flight with it.
func (r *takeoverRace) claimOnly(ctx context.Context, claim func(context.Context) error) error {
	if err := claim(ctx); err != nil {
		return err
	}
	stored, ok, err := r.newest(ctx, r.first)
	switch {
	case err != nil:
		return err
	case !ok:
		return fmt.Errorf("the claim's write left no record on %s that a pass reads", r.subject)
	}
	r.firstClaimedAt, r.firstLast = stored.Record.ClaimedAt, stored.Sequence
	return nil
}

// claimAndHandOver is the second writer of the in-flight shape: claim, its write of the record on
// the second listener, and then, as the claim route starts once a claim lands (startHandover,
// runTakenRoleDrain, roleSetHandler, role_takeover.go), the claim's own handover: the role's
// records read through passRecords and their passes run. A takeover record that did not store
// refuses the claim (takeoverTries.beforeTry), so no handover follows it; a handover
// record's handover runs whatever its write answered (roleSetHandler). The answer is the
// write's. The planted reader holds each subject STREAM.INFO lists that the read left out as
// removed (the test's doc comment).
func (r *takeoverRace) claimAndHandOver(ctx context.Context, claim func(context.Context) error, afterRefusal bool) error {
	answer := claim(ctx)
	if answer != nil && !afterRefusal {
		r.handedOver = "the claim's record write failed, so the claim and its handover were refused"
		return answer
	}
	records, err := passRecords(ctx, r.second, lsfTakenRole)
	if err != nil {
		r.handedOver = "the claim's handover could not read the role's records: " + err.Error()
		return answer
	}
	read := slices.ContainsFunc(records, func(stored bus.StoredTakeoverRecord) bool { return stored.Subject == r.subject })
	r.handedOver = fmt.Sprintf("the claim's handover read the record: %t", read)
	if r.planted && !read {
		counts, err := takeoverSubjectCounts(ctx, r.second.client)
		if err != nil {
			r.handedOver += "; the planted reader could not list the role's records: " + err.Error()
			return answer
		}
		if count := counts[r.subject]; count > 0 {
			r.heldRemoved = map[string]uint64{r.subject: count}
			r.handedOver += fmt.Sprintf("; planted: the reader holds the record as removed at %d messages", count)
		}
	}
	if _, err := runTakeoverPasses(ctx, r.second, records); err != nil {
		r.handedOver += "; its passes ended with: " + err.Error()
	}
	return answer
}

// takeoverSubjectCounts is the count of messages the stream lists on each subject of the role's
// takeover records, read as TakeoverRecords lists them (one STREAM.INFO).
func takeoverSubjectCounts(ctx context.Context, client *bus.Client) (map[string]uint64, error) {
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.TakeoverSubjectPrefix + lsfTakenRole + ".>"}, natsgo.Context(ctx))
	if err != nil {
		return nil, err
	}
	return info.State.Subjects, nil
}

// newTakeoverRace opens the two listeners on the rig, has holder claim the role, opens the
// known-session store on each listener with the previous session and the successor registered as
// one principal, and stores lsfRoleMessages role messages on the previous session's subject as the
// role lane forwards them (roleForward, forwardAndWait).
func newTakeoverRace(t *testing.T, rig *lastseqfault.Rig, subject, holder string) *takeoverRace {
	t.Helper()
	first := lastSeqListener(t, rig.ContenderURL(1), lastSeqFirstListener)
	second := lastSeqListener(t, rig.ContenderURL(2), lastSeqSecondListener)
	claimRoleWith(t, first, holder, lsfTakenRole, liveRoleActEntry)
	race := &takeoverRace{subject: subject, first: first.config, second: second.config}
	race.first.known = openKnownSessionsOn(t, first.client.Conn, time.Now)
	race.second.known = openKnownSessionsOn(t, second.client.Conn, time.Now)
	registerAs(t, race.first.known, lsfPrincipal, lsfPrevious, lsfSuccessor)
	agent := contracts.LegacyAgentSubject(lsfPrevious)
	ctx := testwait.Context(t)
	for n := range lsfRoleMessages {
		handed := roleForward{item: lastSeqRoleMessage(lsfTakenRole, n+1), sessionID: lsfPrevious}
		ack, err := race.first.forwardAndWait(ctx, agent, handed.forwarded(), handed.msgID(agent), roleForwardBound(), bus.Keep{})
		if err != nil {
			t.Fatalf("forward role message %d to %s: %v", n+1, lsfPrevious, err)
		}
		race.messages = append(race.messages, lastSeqMessage{seq: ack.Sequence, event: handed.item.EventID})
	}
	return race
}

// claimAndPass is the first writer: claim, its write of the record, and then the record's first
// passes on the first listener (passRecords, runTakeoverPasses), the copy of the third role
// message failing, so they write the record at that message.
func (r *takeoverRace) claimAndPass(ctx context.Context, claim func(context.Context) error) error {
	if err := claim(ctx); err != nil {
		return err
	}
	third := r.messages[lsfCopiedFirst].seq
	failing := takeoverFaultSet{beforeCopy: func(role, previous string, seq uint64) error {
		if role == lsfTakenRole && previous == lsfPrevious && seq >= third {
			return errLastSeqCopyFailed
		}
		return nil
	}}
	r.first.takeoverFaults.set.Store(&failing)
	defer r.first.takeoverFaults.set.Store(nil)
	for range 2 {
		records, err := passRecords(ctx, r.first, lsfTakenRole)
		if err != nil {
			return err
		}
		if _, err := runTakeoverPasses(ctx, r.first, records); err != nil {
			return err
		}
	}
	stored, ok, err := r.newest(ctx, r.first)
	switch {
	case err != nil:
		return err
	case !ok || stored.Record.Next != third:
		return fmt.Errorf("the record's first passes left %+v; want it at %d, the copy that failed", stored, third)
	}
	r.firstClaimedAt, r.copied, r.firstLast = stored.Record.ClaimedAt, stored.Record.Next, stored.Sequence
	return nil
}

// newest is the record of the race's subject as a pass reads it (passRecords), and whether there is
// one.
func (r *takeoverRace) newest(ctx context.Context, cfg listenerDeliveryHandlerConfig) (bus.StoredTakeoverRecord, bool, error) {
	records, err := passRecords(ctx, cfg, lsfTakenRole)
	if err != nil {
		return bus.StoredTakeoverRecord{}, false, err
	}
	i := slices.IndexFunc(records, func(stored bus.StoredTakeoverRecord) bool { return stored.Subject == r.subject })
	if i < 0 {
		return bus.StoredTakeoverRecord{}, false, nil
	}
	return records[i], true, nil
}

// decodeLastSeqRecord is data read as a takeover record's body.
func decodeLastSeqRecord(data []byte) (bus.TakeoverRecord, bool) {
	var record bus.TakeoverRecord
	return record, json.Unmarshal(data, &record) == nil
}

// writerOf names the writer of the record's copy at seq.
func (r *takeoverRace) writerOf(seq uint64) string {
	if seq <= r.firstLast {
		return "first"
	}
	return "second"
}

// takeoverAfter is what the record's passes did once the fault had cleared (afterFault).
type takeoverAfter struct {
	effects []string
	// uncopied are the role messages no copy of which is on the role's kept lane after the
	// passes and that no dead letter or notice told of, each with why.
	uncopied []string
}

// afterFault runs, once, the second listener's sweeps of the record's passes once the fault has
// cleared, under a planted control the planted reader's, and reads what they did (the test's doc
// comment).
func (r *takeoverRace) afterFault(ctx context.Context, t *testing.T, trial lastseqfault.Trial) *takeoverAfter {
	t.Helper()
	if r.afterFaultResult != nil {
		return r.afterFaultResult
	}
	after := &takeoverAfter{}
	r.afterFaultResult = after
	client := r.second.client
	agent := contracts.LegacyAgentSubject(lsfPrevious)

	onSubject, err := readStoredFrom(ctx, client, r.subject, 1)
	if err != nil {
		t.Fatalf("read the copies of %s: %v", r.subject, err)
	}
	var copies []string
	earlierStarted := false
	for i, message := range onSubject {
		record, _ := decodeLastSeqRecord(message.Data)
		copies = append(copies, fmt.Sprintf("%d: the %s writer's (claimed_at %d, next %d, floor_missed %t, finished %t)",
			message.Sequence, r.writerOf(message.Sequence), record.ClaimedAt, record.Next, record.FloorMissed, record.Finished))
		if i < len(onSubject)-1 && (record.Next != 0 || record.FloorMissed) {
			earlierStarted = true
		}
	}
	after.effects = append(after.effects, "the record's copies on its subject: "+strings.Join(copies, "; "))
	if stored, ok, err := r.newest(ctx, r.second); err != nil {
		t.Fatalf("read the record a pass reads: %v", err)
	} else if ok {
		after.effects = append(after.effects, fmt.Sprintf("the record a pass reads is the %s writer's, at %d: next %d, floor_missed %t, finished %t",
			r.writerOf(stored.Sequence), stored.Sequence, stored.Record.Next, stored.Record.FloorMissed, stored.Record.Finished))
	} else {
		after.effects = append(after.effects, "a pass reads no record on the subject")
	}
	if r.handedOver != "" {
		after.effects = append(after.effects, "the second writer's claim: "+r.handedOver)
	}

	tally := &lastSeqTally{}
	cfg := tally.tallied(t, r.second)
	plant := lastSeqPlanted(trial) && earlierStarted && !r.inFlight && !r.unguarded
	for range lsfSweeps {
		records, err := passRecords(ctx, cfg, lsfTakenRole)
		if err != nil {
			t.Fatalf("read the takeover records once the fault cleared: %v", err)
		}
		if plant {
			last, err := client.LastStoredSequence(ctx, agent)
			if err != nil {
				t.Fatalf("read the end of %s: %v", agent, err)
			}
			for i := range records {
				if records[i].Subject == r.subject && records[i].Record.Next == 0 && !records[i].Record.Finished {
					records[i].Record.Next, records[i].Record.FloorMissed = last+1, false
				}
			}
		}
		if r.heldRemoved != nil {
			counts, err := takeoverSubjectCounts(ctx, client)
			if err != nil {
				t.Fatalf("list the role's takeover records once the fault cleared: %v", err)
			}
			records = slices.DeleteFunc(records, func(stored bus.StoredTakeoverRecord) bool {
				held, ok := r.heldRemoved[stored.Subject]
				return ok && counts[stored.Subject] == held
			})
		}
		if _, err := runTakeoverPasses(ctx, cfg, records); err != nil {
			t.Fatalf("run the record's passes once the fault cleared: %v", err)
		}
	}
	switch {
	case r.unguarded:
		after.effects = append(after.effects, "planted: the re-claim wrote its handover record at expected sequence 0 with no read of its subject before it")
	case plant:
		after.effects = append(after.effects, "planted: the reader handed the pass the fresh record with its Next at the end of the previous session's subject")
	case r.heldRemoved != nil:
		after.effects = append(after.effects, "planted: the reader kept the record it held as removed out of every sweep, its subject's count unchanged")
	case r.inFlight && lastSeqPlanted(trial):
		after.effects = append(after.effects, "control outcome: none: "+inFlightNoControl(trial.Fault))
	}

	kept := storedEnvelopesFrom(t, ctx, client, bus.KeptRoleSubject(lsfTakenRole), 1)
	var again, copiedNow, none []uint64
	var duplicates int
	for _, m := range r.messages {
		made, duplicate := publishedOf(tally.kept, m.event)
		switch {
		case made > 0 && m.seq < r.copied:
			again = append(again, m.seq)
			duplicates += duplicate
		case made > 0:
			copiedNow = append(copiedNow, m.seq)
		case m.seq >= r.copied:
			none = append(none, m.seq)
		}
		if copiesOf(kept, m.event) == 0 && !tally.toldOf(m.event) {
			after.uncopied = append(after.uncopied, fmt.Sprintf("%d (event %s)", m.seq, m.event))
		}
	}
	sweeps := fmt.Sprintf("%d sweeps of the record's passes on the second listener", lsfSweeps)
	if len(again) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("%s copied again the role messages the first passes had copied: %s; the stream answered %d of those copies a duplicate of the copy it held",
			sweeps, lastSeqSeqs(again), duplicates))
	}
	if len(copiedNow) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("%s copied the role messages no pass had copied before the fault: %s", sweeps, lastSeqSeqs(copiedNow)))
	}
	if len(none) > 0 {
		after.effects = append(after.effects, fmt.Sprintf("%s copied none of the role messages no pass had copied before the fault: %s", sweeps, lastSeqSeqs(none)))
	}
	if stored, ok, err := r.newest(ctx, r.second); err == nil && ok {
		after.effects = append(after.effects, fmt.Sprintf("the record after the sweeps, at %d: next %d, floor_missed %t, finished %t",
			stored.Sequence, stored.Record.Next, stored.Record.FloorMissed, stored.Record.Finished))
	}
	return after
}

// skipped reports whether a role message stored before the fault is one the role's kept lane holds
// no copy of after the passes, with none told of it.
func (a *takeoverAfter) skipped() (bool, string) {
	if len(a.uncopied) == 0 {
		return false, ""
	}
	return true, fmt.Sprintf("role messages on %s with no copy on role %s's kept lane after the passes, and no dead letter or notice: %s",
		contracts.LegacyAgentSubject(lsfPrevious), lsfTakenRole, strings.Join(a.uncopied, "; "))
}
