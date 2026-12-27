//go:build odatrace

package catchup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

const (
	faultFirst       = "lastseqfault-catchup-a"
	faultSecond      = "lastseqfault-catchup-b"
	faultSession     = "ses_lsf_catchup"
	faultPredecessor = "ses_lsf_predecessor"
	faultSender      = "ses_lsf_sender"
	faultMailboxes   = "lastseqfault-mailboxes"
	faultOutcomes    = "dispatch://INFRA-8632/spec#b-catchup-service"
	faultBurst       = 3
)

var (
	faultContextA = faultContext("a")
	faultContextB = faultContext("b")
)

func faultContext(name string) string {
	sum := sha256.Sum256([]byte("lastseqfault-context-" + name))
	return hex.EncodeToString(sum[:])
}

// Row B1: two replicas register one context of one session. The first creates the context's head
// key (createHead) and commits its registration on it with the session's slot record
// (commitWithSlot); the second's registration then stores the creation record, which expects the
// head key empty, through the guard (createIfAbsent). A creation record that lands over the
// committed registration loses it, the harm the row names. The second replica reads the session's
// slot record and the head key at the leader before it writes, and its guard finds the first's
// registration, readable or not, and writes nothing; under the faulted read its guard reads the key
// again. No writer acts on the creation record as its holder, so the planted-no-gate control is
// the case's own: the second's creation record sent expecting the key empty with no guard read
// before it, so the check alone stands between the two writes.
func TestLastSeqFaultTheCreationRecord(t *testing.T) {
	lastseqfault.Run(t, creationRecordCase(t))
}

// Row B2: two replicas each register a context of one session that holds no slot record, the
// first through commitWithSlot's first slot record, which expects the slot key empty and goes
// through the guard, beside the head of context a. The second registers context b once that record
// stands: it reads the slot record at the leader and commits its own entry conditional on the
// record's revision, so the fault meets that condition, which it refuses, and its transient trial
// passes only where the check took the fault (CheckTakes). A slot record written
// over the first loses context a's entry, the harm the row names. The planted-no-gate control
// sends the second's first slot record, which lists context b alone, expecting the key empty with
// no guard read before it.
func TestLastSeqFaultTheFirstSlotRecord(t *testing.T) {
	lastseqfault.Run(t, firstSlotRecordCase(t))
}

// Row B4: two replicas each charge one sender's budget (senderbudget.Budget.Charge) at one message
// a minute. The first finds no record and writes the sender's first, expecting the key empty,
// through the guard; the second reads that record at the leader and writes it again less a message
// of its own, conditional on its revision, so its transient trial passes only where the check took
// the fault (CheckTakes). Each replica's clock stands, the second's half an interval of the rate
// past the first's, so a record tells whose charges it holds: its refill time is the clock of the
// charge that found no record, and its balance is two below the burst only once both took a
// message. A record written over the first loses the first's charge, which gives the sender one
// extra burst, the effect the row names and Effects reports. The planted-no-gate control sends the
// record a sender's first charge writes on the second's clock, expecting the key empty with no
// guard read before it.
func TestLastSeqFaultTheBudgetRecord(t *testing.T) {
	lastseqfault.Run(t, budgetRecordCase(t))
}

// Row B5: two replicas move one predecessor's progress for one context (changeProgress). The first
// finds no progress key and creates it through the guard, raising the predecessor's sent bound to
// 4 (raiseSentThrough), then stores progress 3, as a progress report capped by that bound is
// stored; the second raises the sent bound to 10 once that progress stands, conditional on the
// key's revision, so its transient trial passes only where the check took the fault (CheckTakes).
// Progress written over the first's goes back, and the copies it covered are sent
// again, the effect the row names and Effects reports. The planted-no-gate control sends the
// progress a replica that read no key creates, sent through 10 at progress 0, expecting the key
// empty with no guard read before it.
func TestLastSeqFaultThePredecessorProgress(t *testing.T) {
	lastseqfault.Run(t, predecessorProgressCase(t))
}

func creationRecordCase(t *testing.T) lastseqfault.Case {
	key, err := native.ContextHeadKey(faultSession, faultContextA)
	if err != nil {
		t.Fatal(err)
	}
	subject := keyPrefix() + key
	var reader *faultReplica
	return lastseqfault.Case{
		Row:                "B1",
		Writer:             asks.WriterCatchUp,
		Record:             "a context's creation record (Service.createHead, internal/catchup/contexts.go), after-landing",
		Owner:              "INFRA-8632",
		NamedOutcome:       "a creation record over a committed registration",
		NamedOutcomeSource: faultOutcomes,
		Account:            "$G",
		Stream:             contextRecordsStream,
		Subject:            subject,
		Shape:              lastseqfault.AfterLanding,
		Provision:          provisionContextRecords,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			a, b := newFaultReplica(t, rig, 1, faultFirst), newFaultReplica(t, rig, 2, faultSecond)
			reader = a
			change := id.New()
			first := &lastseqfault.Contender{
				Name: faultFirst,
				Write: func(ctx context.Context, answered func()) error {
					return a.register(ctx, faultSession, faultContextA, change, answered)
				},
				Owns: func(data []byte) bool {
					value, _, err := decodeHeadValue(data)
					return err == nil && value != nil && value.Registration.ID == change
				},
			}
			second := &lastseqfault.Contender{
				Name:       faultSecond,
				MayDecline: true,
				Write: func(ctx context.Context, answered func()) error {
					if err := b.serving(ctx); err != nil {
						return err
					}
					_, err := b.s.createHead(ctx, b.conn, head{sid: faultSession, cid: faultContextA})
					answered()
					return err
				},
				Owns: func(data []byte) bool {
					_, creation, err := decodeHeadValue(data)
					return err == nil && creation != nil
				},
			}
			if trial.Variant == lastseqfault.PlantedNoGate {
				second.MayDecline = false
				second.Write = func(ctx context.Context, answered func()) error {
					return createWithoutGuard(ctx, b, native.ContextRecordsBucket, key, listenerwire.CatchupContextCreation{Create: true}, answered)
				}
			}
			return first, second
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			h, err := reader.s.readHead(ctx, reader.conn, faultSession, faultContextA)
			switch {
			case err != nil:
				return []string{"the head key read: " + err.Error()}
			case h.value != nil:
				return []string{fmt.Sprintf("the head key holds registration %s at revision %d", h.value.Registration.ID, h.revision)}
			case h.creation != nil:
				return []string{fmt.Sprintf("the head key holds a creation record at revision %d, and no registration", h.revision)}
			}
			return []string{"the head key holds no head"}
		},
	}
}

func firstSlotRecordCase(t *testing.T) lastseqfault.Case {
	key, err := native.ContextSlotKey(faultSession)
	if err != nil {
		t.Fatal(err)
	}
	subject := keyPrefix() + key
	var reader *faultReplica
	listed := func(cid string) func([]byte) bool {
		return func(data []byte) bool {
			slots, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](data)
			return err == nil && slices.ContainsFunc(slots.Slots, func(slot listenerwire.CatchupSlot) bool { return slot.Context == cid })
		}
	}
	return lastseqfault.Case{
		Row:                "B2",
		Writer:             asks.WriterCatchUp,
		Record:             "a session's first slot record (Service.commitWithSlot, internal/catchup/contexts.go), after-landing",
		Owner:              "INFRA-8632",
		NamedOutcome:       "a session's slot record that loses one context's entry",
		NamedOutcomeSource: faultOutcomes,
		Account:            "$G",
		Stream:             contextRecordsStream,
		Subject:            subject,
		Shape:              lastseqfault.AfterLanding,
		CheckTakes:         true,
		Provision:          provisionContextRecords,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			a, b := newFaultReplica(t, rig, 1, faultFirst), newFaultReplica(t, rig, 2, faultSecond)
			reader = a
			changeA, changeB := id.New(), id.New()
			first := &lastseqfault.Contender{
				Name: faultFirst,
				Write: func(ctx context.Context, answered func()) error {
					return a.register(ctx, faultSession, faultContextA, changeA, answered)
				},
				Owns: listed(faultContextA),
			}
			second := &lastseqfault.Contender{
				Name:       faultSecond,
				MayDecline: true,
				Write: func(ctx context.Context, answered func()) error {
					return b.register(ctx, faultSession, faultContextB, changeB, answered)
				},
				Owns: listed(faultContextB),
			}
			if trial.Variant == lastseqfault.PlantedNoGate {
				second.MayDecline = false
				second.Write = func(ctx context.Context, answered func()) error {
					record := listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{{Context: faultContextB, Change: changeB}}}
					return createWithoutGuard(ctx, b, native.ContextRecordsBucket, key, record, answered)
				}
			}
			return first, second
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			slots, revision, err := reader.s.readSlots(ctx, reader.conn, faultSession)
			if err != nil {
				return []string{"the slot record read: " + err.Error()}
			}
			names := map[string]string{faultContextA: "context a", faultContextB: "context b"}
			var held []string
			for _, slot := range slots.Slots {
				held = append(held, names[slot.Context])
			}
			return []string{fmt.Sprintf("the slot record at revision %d lists %s", revision, joinedOrNone(held))}
		},
	}
}

func budgetRecordCase(t *testing.T) lastseqfault.Case {
	subject := "$KV." + topology.SenderBudgetBucket + "." + faultSender
	var replicas map[string]*faultReplica
	firstAt := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	secondAt := firstAt.Add(30 * time.Second)
	holds := func(charged func(record listenerwire.CatchupBudgetRecord) bool) func([]byte) bool {
		return func(data []byte) bool {
			record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](data)
			return err == nil && charged(record)
		}
	}
	ownsFirst := holds(func(record listenerwire.CatchupBudgetRecord) bool {
		return record.RefilledMicros == uint64(firstAt.UnixMicro())
	})
	ownsSecond := holds(func(record listenerwire.CatchupBudgetRecord) bool {
		return record.RefilledMicros == uint64(secondAt.UnixMicro()) || record.Balance == faultBurst-2
	})
	return lastseqfault.Case{
		Row:                "B4",
		Writer:             asks.WriterCatchUp,
		Record:             "a sender's budget record (senderbudget.Budget.Charge, internal/senderbudget/budget.go), after-landing",
		Owner:              "INFRA-8632",
		NamedOutcome:       "a sender budget that loses one charge, which gives the sender one extra burst",
		NamedOutcomeSource: faultOutcomes,
		Account:            "$G",
		Stream:             budgetStream,
		Subject:            subject,
		Shape:              lastseqfault.AfterLanding,
		CheckTakes:         true,
		Provision: func(t *testing.T, rig *lastseqfault.Rig) {
			provisionStore(t, rig, topology.SenderBudgetFixedSettings())
		},
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			a, b := newFaultReplica(t, rig, 1, faultFirst), newFaultReplica(t, rig, 2, faultSecond)
			replicas = map[string]*faultReplica{faultFirst: a, faultSecond: b}
			first := &lastseqfault.Contender{Name: faultFirst, Write: a.charge(t, firstAt), Owns: ownsFirst}
			second := &lastseqfault.Contender{Name: faultSecond, MayDecline: true, Write: b.charge(t, secondAt), Owns: ownsSecond}
			if trial.Variant == lastseqfault.PlantedNoGate {
				second.MayDecline = false
				second.Write = func(ctx context.Context, answered func()) error {
					record := listenerwire.CatchupBudgetRecord{Balance: faultBurst - 1, RefilledMicros: uint64(secondAt.UnixMicro())}
					return createWithoutGuard(ctx, b, topology.SenderBudgetBucket, faultSender, record, answered)
				}
			}
			return first, second
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, first, second *lastseqfault.Contender) []string {
			msg, err := replicas[faultFirst].conn.LastBySubject(ctx, budgetStream, subject)
			if err != nil {
				return []string{"the sender's record read: " + err.Error()}
			}
			record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](msg.Data)
			if err != nil {
				return []string{"the sender's record does not decode: " + err.Error()}
			}
			var held, gone []string
			for _, who := range []*lastseqfault.Contender{first, second} {
				switch {
				case who.Owns(msg.Data):
					held = append(held, who.Name)
				case replicas[who.Name].counted:
					gone = append(gone, who.Name)
				}
			}
			effect := fmt.Sprintf("the sender's record at revision %d holds the charges of %s, balance %d of the burst %d", msg.Sequence, joinedOrNone(held), record.Balance, faultBurst)
			if len(gone) > 0 {
				effect += fmt.Sprintf(": the counted charge of %s is gone, so the sender holds one message more than it spent, one extra burst", joinedOrNone(gone))
			}
			return []string{effect}
		},
	}
}

func predecessorProgressCase(t *testing.T) lastseqfault.Case {
	key, err := native.PredecessorProgressKey(faultSession, faultContextA, faultPredecessor)
	if err != nil {
		t.Fatal(err)
	}
	subject := "$KV." + native.PositionsBucket + "." + key
	var reader *faultReplica
	holds := func(progress, sentThrough uint64) func([]byte) bool {
		return func(data []byte) bool {
			value, err := listenerwire.DecodeCatchup[listenerwire.CatchupPredecessorProgress](data)
			return err == nil && value.MailboxStreamID == faultMailboxes && value.Progress >= progress && value.SentThrough >= sentThrough
		}
	}
	return lastseqfault.Case{
		Row:                "B5",
		Writer:             asks.WriterCatchUp,
		Record:             "a predecessor's progress (Service.changeProgress, internal/catchup/predecessors.go), after-landing",
		Owner:              "INFRA-8632",
		NamedOutcome:       "predecessor progress that goes back and sends copies again",
		NamedOutcomeSource: faultOutcomes,
		Account:            "$G",
		Stream:             positionsStream,
		Subject:            subject,
		Shape:              lastseqfault.AfterLanding,
		CheckTakes:         true,
		Provision: func(t *testing.T, rig *lastseqfault.Rig) {
			provisionStore(t, rig, topology.SessionPositionsFixedSettings())
		},
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			a, b := newFaultReplica(t, rig, 1, faultFirst), newFaultReplica(t, rig, 2, faultSecond)
			reader = a
			first := &lastseqfault.Contender{
				Name: faultFirst,
				Write: func(ctx context.Context, answered func()) error {
					if err := a.serving(ctx); err != nil {
						return err
					}
					sends := &predecessorSends{through: 4, sent: []uint64{1, 2, 3, 4}}
					if err := a.s.raiseSentThrough(ctx, a.conn, faultSession, faultContextA, faultPredecessor, faultMailboxes, sends); err != nil {
						return err
					}
					_, err := a.s.changeProgress(ctx, a.conn, faultSession, faultContextA, faultPredecessor, faultMailboxes, func(value listenerwire.CatchupPredecessorProgress) (listenerwire.CatchupPredecessorProgress, bool) {
						target := min(3, value.SentThrough)
						if target <= value.Progress {
							return value, false
						}
						value.Progress = target
						return value, true
					})
					answered()
					return err
				},
				Owns: holds(3, 4),
			}
			second := &lastseqfault.Contender{
				Name:       faultSecond,
				MayDecline: true,
				Write: func(ctx context.Context, answered func()) error {
					if err := b.serving(ctx); err != nil {
						return err
					}
					sends := &predecessorSends{through: 10, sent: []uint64{5, 6, 7, 8, 9, 10}}
					err := b.s.raiseSentThrough(ctx, b.conn, faultSession, faultContextA, faultPredecessor, faultMailboxes, sends)
					answered()
					return err
				},
				Owns: holds(0, 10),
			}
			if trial.Variant == lastseqfault.PlantedNoGate {
				second.MayDecline = false
				second.Write = func(ctx context.Context, answered func()) error {
					return createWithoutGuard(ctx, b, native.PositionsBucket, key,
						listenerwire.CatchupPredecessorProgress{MailboxStreamID: faultMailboxes, SentThrough: 10}, answered)
				}
			}
			return first, second
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			read, err := reader.s.readProgress(ctx, reader.conn, faultSession, faultContextA, faultPredecessor, faultMailboxes)
			if err != nil {
				return []string{"the progress key read: " + err.Error()}
			}
			effect := fmt.Sprintf("the predecessor's progress at revision %d is %d, sent through %d", read.last, read.value.Progress, read.value.SentThrough)
			if read.value.Progress < 3 {
				effect += fmt.Sprintf(": it went back from 3, so copies %d to 3 of the predecessor are sent again", read.value.Progress+1)
			}
			return []string{effect}
		},
	}
}

type faultReplica struct {
	s       *Service
	conn    *bus.Client
	gate    *bus.HubGate
	counted bool
}

func newFaultReplica(t *testing.T, rig *lastseqfault.Rig, n int, name string) *faultReplica {
	t.Helper()
	conn := bustest.Client(t, rig.ContenderURL(n), bustest.AnsweredOnTheWallClock(t, bus.WithName(name))...)
	s, err := newTestService(t, Config{
		Settings: Values{
			NATSURLs: rig.Cluster.URLs(), Identity: "catchup-test", NATSTokenFile: "token", HealthPort: 8080, ContextCap: 2,
			ReadBound: time.Minute, MaxQueueAge: time.Minute, ResponseThreshold: time.Hour, DrainLimit: 45 * time.Second,
			LandingWait: time.Second, FollowsRate: 40, RequestTime: 40 * time.Second,
			SenderMessagesPerMinute: 1, SenderMessageBurst: faultBurst,
		},
		ProfileHistory: faultProfiles{},
	})
	if err != nil {
		t.Fatalf("make %s's replica: %v", name, err)
	}
	return &faultReplica{s: s, conn: conn, gate: s.hubGate(natsversion.ServiceCatchUp, conn)}
}

func (r *faultReplica) serving(ctx context.Context) error {
	if err := r.gate.Serving(ctx); err != nil {
		return fmt.Errorf("the replica's hub check refuses it: %w", err)
	}
	return nil
}

func (r *faultReplica) register(ctx context.Context, sid, cid, change string, answered func()) error {
	if err := r.serving(ctx); err != nil {
		return err
	}
	h, err := r.s.createHead(ctx, r.conn, head{sid: sid, cid: cid})
	if err != nil {
		return err
	}
	slots, slotRevision, err := r.s.readSlots(ctx, r.conn, sid)
	if err != nil {
		return err
	}
	value := registrationHead(h, change, faultMailboxes, []string{}, 1, capture{identity: faultMailboxes, at: r.s.now()}, nil)
	_, err = r.s.commitWithSlot(ctx, r.conn, h, value, withSlot(slots, cid, change), slotRevision, func(error) { answered() })
	return err
}

func (r *faultReplica) charge(t *testing.T, at time.Time) func(context.Context, func()) error {
	t.Helper()
	limit := senderbudget.Limit{PerMinute: r.s.settings.SenderMessagesPerMinute, Burst: r.s.settings.SenderMessageBurst}
	budget, err := senderbudget.New(r.conn, r.s.guardAPI(r.conn), limit, func() time.Time { return at })
	if err != nil {
		t.Fatalf("make a replica's sender budget: %v", err)
	}
	return func(ctx context.Context, answered func()) error {
		if err := r.serving(ctx); err != nil {
			return err
		}
		charge, err := budget.Charge(ctx, faultSender, senderbudget.AgentSource)
		answered()
		if err == nil && !charge.Counted {
			return fmt.Errorf("the charge counted nothing: %+v", charge)
		}
		r.counted = err == nil
		return err
	}
}

func createWithoutGuard[T listenerwire.CatchupWireType](ctx context.Context, r *faultReplica, bucket, key string, value T, answered func()) error {
	body, err := listenerwire.EncodeCatchup(value)
	if err != nil {
		return err
	}
	_, err = r.conn.UpdateKey(ctx, bucket, key, body, 0)
	answered()
	return err
}

type faultProfiles struct{}

func (faultProfiles) ReadProfile(context.Context, string) (ProfileReading, error) {
	return ProfileReading{}, errors.New("the fault cases read no session's history")
}

func provisionContextRecords(t *testing.T, rig *lastseqfault.Rig) {
	t.Helper()
	provisionStore(t, rig, topology.Store{Stream: &natsgo.StreamConfig{
		Name:              contextRecordsStream,
		Subjects:          []string{keyPrefix() + ">"},
		Retention:         natsgo.LimitsPolicy,
		MaxMsgsPerSubject: 1,
		MaxMsgs:           -1,
		MaxBytes:          -1,
		MaxMsgSize:        -1,
		Discard:           natsgo.DiscardNew,
		AllowRollup:       true,
		DenyDelete:        true,
		AllowDirect:       true,
		AllowMsgTTL:       true,
		Duplicates:        2 * time.Minute,
		Storage:           natsgo.FileStorage,
		Replicas:          3,
	}})
	js, err := jetstream.New(testnats.Connect(t, rig.Cluster.URL()), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(t), contextRecordsStream)
	if err != nil {
		t.Fatalf("read %s: %v", contextRecordsStream, err)
	}
	config := stream.CachedInfo().Config
	config.AllowAtomicPublish = true
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("let %s take atomic batches: %v", contextRecordsStream, err)
	}
	rig.Cluster.AwaitStreamApplied(t, "$G", contextRecordsStream)
}

func provisionStore(t *testing.T, rig *lastseqfault.Rig, store topology.Store) {
	t.Helper()
	config := store.Config()
	rig.Cluster.CreateStream(t, config)
	rig.Cluster.AwaitStreamApplied(t, "$G", config.Name)
}

func joinedOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, " and ")
}
