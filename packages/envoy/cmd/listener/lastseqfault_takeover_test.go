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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleholder"
)

const (
	lsfTakeoverOutcome = "duplicates and a delay (inferred), as the inventory gives them"
	lsfHandoverOutcome = "a skipped role message with no gap told, through the pass's drop of a message stored before the record's base less its keep window (runTakeoverPass, cmd/listener/role_takeover.go) (inferred)"
	lsfOutcomeSource   = "dispatch://INFRA-7052/spec#b-storage-expect-empty"
)

const lsfNoRead = "the claim route writes the record with no read of its subject before it (publishTakeover, role_takeover.go; publishHandover, role_handover.go)"

const (
	lsfTakenRole = "lsf-taken-role"
	lsfPrevious  = "ses_lsf_previous"
	lsfTaker     = "ses_lsf_taker"
	lsfSuccessor = "ses_lsf_successor"
	lsfPrincipal = "person:lsf@example.com"
)

const (
	lsfRoleMessages = 4
	lsfCopiedFirst  = 2
	lsfSweeps       = 3
	lsfReclaimAfter = roleholder.KeptRoleWindow + 10*time.Minute
	lsfInFlightSkew = 3 * time.Second
)

func inFlightNoControl(fault lastseqfault.Fault) string {
	why := "the transient fault fails only the second write's check (testnats.LastSeqCheck), so no read answers \"not found\""
	if fault != lastseqfault.Transient {
		why = "no read answered \"not found\": the claim route writes the record with no read before it " +
			"(publishTakeover, role_takeover.go; publishHandover, role_handover.go), and the claim's own " +
			"handover read the record once the second write had landed"
	}
	return why + ", so the planted reader held nothing; and the second copy is a fresh " +
		"record like the first, no pass having run between them, so a pass of either starts at the previous session's " +
		"floor or first message (runTakeoverPass, takeoverStart) with bases seconds apart, inside every role " +
		"message's keep window (runTakeoverPass's keptCopyWindow): no plausible change reading two fresh records reaches a skip"
}

var errLastSeqCopyFailed = errors.New("lastseqfault: the copy of this role message failed")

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
		NoRead:             lsfNoRead,
		Account:            "$G",
		Stream:             bus.Stream,
		Subject:            subject,
		Shape:              lastseqfault.AfterLanding,
		Provision:          provisionLastSeqStream,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newTakeoverRace(t, rig, subject, lsfSuccessor)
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
					return publishHandover(ctx, race.second, lsfTakenRole, lsfPrevious, lsfSuccessor)
				},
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
	})
}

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
		NoRead:             lsfNoRead,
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

func inFlightExpect() map[lastseqfault.Trial]lastseqfault.Expectation {
	expect := map[lastseqfault.Trial]lastseqfault.Expectation{}
	for _, trial := range (lastseqfault.Case{Shape: lastseqfault.BeforeLanding}).Trials() {
		if trial.Variant == lastseqfault.PlantedSuccess || trial.Variant == lastseqfault.PlantedNoGate {
			expect[trial] = lastseqfault.Expectation{None: inFlightNoControl(trial.Fault)}
		}
	}
	return expect
}

type lastSeqMessage struct {
	seq   uint64
	event string
}

type takeoverRace struct {
	subject          string
	first, second    listenerDeliveryHandlerConfig
	messages         []lastSeqMessage
	firstClaimedAt   int64
	copied           uint64
	firstLast        uint64
	afterFaultResult *takeoverAfter
	planted          bool
	inFlight         bool
	heldRemoved      map[string]uint64
	handedOver       string
}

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

func takeoverSubjectCounts(ctx context.Context, client *bus.Client) (map[string]uint64, error) {
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.TakeoverSubjectPrefix + lsfTakenRole + ".>"}, natsgo.Context(ctx))
	if err != nil {
		return nil, err
	}
	return info.State.Subjects, nil
}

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

func decodeLastSeqRecord(data []byte) (bus.TakeoverRecord, bool) {
	var record bus.TakeoverRecord
	return record, json.Unmarshal(data, &record) == nil
}

func (r *takeoverRace) writerOf(seq uint64) string {
	if seq <= r.firstLast {
		return "first"
	}
	return "second"
}

type takeoverAfter struct {
	effects  []string
	uncopied []string
}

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
	plant := lastSeqPlanted(trial) && earlierStarted && !r.inFlight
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

func (a *takeoverAfter) skipped() (bool, string) {
	if len(a.uncopied) == 0 {
		return false, ""
	}
	return true, fmt.Sprintf("role messages on %s with no copy on role %s's kept lane after the passes, and no dead letter or notice: %s",
		contracts.LegacyAgentSubject(lsfPrevious), lsfTakenRole, strings.Join(a.uncopied, "; "))
}
