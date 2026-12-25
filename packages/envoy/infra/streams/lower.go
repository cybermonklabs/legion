package streams

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const lowerCommand = "streams lower"

// ErrLowerRefused is a lowering Lower refused before it sent any store update. Each refusal it
// returns wraps it, the refusals joined, so a caller tells a refused run, which lowered no store,
// from one that could not read or update a store.
var ErrLowerRefused = errors.New(lowerCommand + " refused")

// LowerInput is what Lower runs on.
type LowerInput struct {
	Declared []streamset.Stream
	Phase    Phase
	Ledger   Ledger
	// HasBarrier reports whether the hold puts a barrier on stream, and Barrier puts it and is the
	// sequence the stream's leader acknowledged it at: the floor of a reading of what stream stores.
	HasBarrier func(stream string) bool
	Barrier    func(ctx context.Context, stream string) (uint64, error)
	// Publishes reports whether the hold's connection may publish on subject, which decides the
	// consumers Lower changes.
	Publishes func(subject string) bool
	// DrainWithin bounds the wait for the context source (DrainWait).
	DrainWithin time.Duration
}

// LowerReading is one store as Lower read it and decided on it, as its command records it in the
// hold journal. Floor, Bytes, Msgs and LastSeq are set where a byte or a message limit is lowered:
// the acknowledged barrier, and what the store held at a reading at or above it.
type LowerReading struct {
	Store        string            `json:"-"`
	Current      holdrecord.Limits `json:"current"`
	Declared     holdrecord.Limits `json:"declared"`
	Floor        uint64            `json:"floor,omitempty"`
	LastSeq      uint64            `json:"last_seq,omitempty"`
	Bytes        uint64            `json:"bytes,omitempty"`
	Msgs         uint64            `json:"msgs,omitempty"`
	ReserveBytes uint64            `json:"reserve_bytes,omitempty"`
	ReserveMsgs  uint64            `json:"reserve_msgs,omitempty"`
	// Lowered are the settings Lower set to the declaration's, confirmed by the hub, and Unconfirmed
	// those of the update it stopped at, which may have landed.
	Lowered     []string `json:"lowered,omitempty"`
	Unconfirmed []string `json:"-"`
}

// LowerResult is what Lower read and did: a reading for each store that is there, in the declared
// order, what it did about the context source, each consumer whose limit it lowered, and each it
// left above its row on purpose.
type LowerResult struct {
	Readings  []LowerReading
	Drain     Drain
	Consumers []Finding
	Left      []Finding
}

// barrierRecord is the bytes one hold barrier takes in stream's file store: nats-server's record of
// a message (fileStoreMsgSizeRaw: 22 bytes, the subject, a header with its length's 4, the value,
// and an 8-byte checksum) on the barrier's subject, holding a 22-character hold id.
func barrierRecord(stream string) uint64 {
	subject, header, ok := holdrecord.BarrierMessage(stream)
	if !ok {
		return 0
	}
	size := 22 + len(subject) + 22 + 8
	if header > 0 {
		size += 4 + header
	}
	return uint64(size)
}

// BarrierReserve is the room, in bytes and messages, Lower leaves in stream, kept at replicas
// copies, for the barriers of the holds after it, since a discard-new store past its limit refuses
// them. It is three barriers on a stream of more than one copy and two on one of one copy: a
// clustered stream checks each put against its limits with no allowance for the key it replaces, so
// a bucket needs room for the stored barrier key and for the next put's check.
func BarrierReserve(stream string, replicas int) (bytes, msgs uint64) {
	record := barrierRecord(stream)
	if record == 0 {
		return 0, 0
	}
	records := uint64(2)
	if replicas > 1 {
		records = 3
	}
	return records * record, records
}

// OwedMessageSizes are the refusals of each row of declared whose max_msg_size waits for an input
// its owners owe: Lower applies every limit of its rows in one run, so it runs with none owed.
func OwedMessageSizes(declared []streamset.Stream) error {
	var refusals []error
	for _, stream := range declared {
		if stream.Row != nil && stream.Row.MaxMsgSizeOwed != nil {
			refusals = append(refusals, fmt.Errorf("%w: %s: max_msg_size is owed: %s", ErrLowerRefused, stream.Name, strings.Join(stream.Row.MaxMsgSizeOwed.Owed, "; ")))
		}
	}
	return errors.Join(refusals...)
}

// Lower lowers each declared store that is there to its declaration's byte, message-count and
// per-message size limits and its replica count, and each declared consumer its connection may
// update to its row's max_ack_pending. It changes no other setting: each update is the store's
// configuration as read with only those limits set, so its discard, retention, subjects, storage,
// sources, envoy_stream_id and every key nats.go does not decode stay, and it writes no topology
// stamp, which only the `streams update` after it does.
//
// It decides on every store before it lowers any, and a refusal lowers none. It refuses, naming the
// store:
//   - a lower age, unlimited to finite included, and a lower per-subject limit: each deletes stored
//     messages, an age as soon as the server installs it;
//   - a byte or message limit that does not hold what the store stores with the reserve for later
//     barriers (BarrierReserve). It reads that behind the hold's barrier: an answer whose last
//     sequence is below the acknowledged barrier comes from a server that has not applied every
//     write before it, so it counts as no answer, and the run stops with nothing lowered;
//   - a byte or message limit of a store the hold puts no barrier on, and of one the server writes
//     with no client (a source, a mirror, a message schedule, a delete marker), which no hold stops:
//     no reading of either can say what it stores at the update.
//
// The one source it takes a reading beside is the context source of ENVOY_NOTIFICATIONS, which it
// drains before it lowers a byte, message or message size limit of that stream (LowerResult.Drain).
// A drain that fails, or whose copies do not land within in.DrainWithin, stops the run as an answer
// below the barrier does.
//
// A per-message size limit drops no stored message and a replica decrease removes only copies, so
// neither takes a reading. An owed max_msg_size refuses the run before it reads anything
// (OwedMessageSizes). It leaves a missing store to `streams update`. It leaves the
// clickhouse-notifications consumer as it is and names it when its limit is above its row's.
//
// Before its first update it records the limits it is about to set, and at the end those of every
// store it read, lowered or not (Ledger): the record the final `streams update` compares its
// declarations with. It runs only while phase reads the hold row held (ErrWrongPhase).
func Lower(ctx context.Context, conn *nats.Conn, in LowerInput) (result LowerResult, err error) {
	if err := requirePhase(ctx, lowerCommand, in.Phase, natsgrant.OperatorPhaseHeld); err != nil {
		return LowerResult{}, err
	}
	if err := OwedMessageSizes(in.Declared); err != nil {
		return LowerResult{}, err
	}
	present, unknown := presentStreams(ctx, conn)
	if unknown != "" {
		return LowerResult{}, fmt.Errorf("%s: %s", lowerCommand, unknown)
	}
	var plans []lowerPlan
	var refusals []error
	refuse := func(stream string, whats []string) {
		for _, what := range whats {
			refusals = append(refusals, fmt.Errorf("%w: %s: %s", ErrLowerRefused, stream, what))
		}
	}
	for _, stream := range in.Declared {
		if stream.Transient || !present[stream.Name] {
			continue
		}
		read, err := readPresent(ctx, conn, stream.Name)
		if err != nil {
			return LowerResult{}, err
		}
		plan := planLower(stream, read)
		refuse(stream.Name, plan.refusals(in.HasBarrier(stream.Name)))
		plans = append(plans, plan)
	}
	if len(refusals) > 0 {
		return resultOf(plans), errors.Join(refusals...)
	}
	drain, err := drainBeforeLowering(ctx, conn, plans, in.DrainWithin)
	defer func() { result.Drain = drain }()
	if err != nil {
		return resultOf(plans), err
	}
	for i := range plans {
		if !plans[i].needsReading() {
			continue
		}
		stream := plans[i].stream
		floor, err := in.Barrier(ctx, stream.Name)
		if err != nil {
			return resultOf(plans), fmt.Errorf("%s: put the hold's barrier on %s: %w", lowerCommand, stream.Name, err)
		}
		read, err := readPresent(ctx, conn, stream.Name)
		if err != nil {
			return resultOf(plans), err
		}
		if read.State.LastSeq < floor {
			return resultOf(plans), fmt.Errorf("%s: %s answers last sequence %d, below the hold's barrier at %d: the server that answered has not applied every write before the barrier, so what the stream stores is unknown",
				lowerCommand, stream.Name, read.State.LastSeq, floor)
		}
		drained := plans[i].source
		plans[i] = planLower(stream, read)
		// The first answer can come from a server that had not applied the source's attach, by which
		// the run drained nothing.
		if plans[i].source != drained {
			return resultOf(plans), fmt.Errorf("%s: %s's source changed during the run, so what it stores is unknown", lowerCommand, stream.Name)
		}
		plans[i].atFloor(floor)
		refuse(stream.Name, append(plans[i].refusals(true), plans[i].overfull()...))
	}
	if len(refusals) > 0 {
		return resultOf(plans), errors.Join(refusals...)
	}
	return applyLowerings(ctx, conn, in, plans)
}

func drainBeforeLowering(ctx context.Context, conn *nats.Conn, plans []lowerPlan, within time.Duration) (Drain, error) {
	i := slices.IndexFunc(plans, func(p lowerPlan) bool { return p.stream.Name == bus.Stream })
	switch {
	case i < 0 || !slices.ContainsFunc(plans[i].lowered, func(field string) bool { return field != "num_replicas" }):
		return Drain{Skipped: "no byte, message or message size limit of " + bus.Stream + " is lowered"}, nil
	case plans[i].source == "":
		return Drain{Skipped: bus.Stream + " has no context source"}, nil
	}
	return drainContextSource(ctx, conn, plans[i].source, within)
}

func readPresent(ctx context.Context, conn *nats.Conn, stream string) (reconcile.Reading, error) {
	read, found, err := reconcile.ReadStream(ctx, conn, stream)
	if err == nil && !found {
		err = errors.New("STREAM.INFO answers stream not found, while STREAM.NAMES lists it")
	}
	if err != nil {
		return read, fmt.Errorf("%s: read %s: %w", lowerCommand, stream, err)
	}
	return read, nil
}

type lowerPlan struct {
	stream  streamset.Stream
	read    reconcile.Reading
	reading LowerReading
	lowered []string
	// source is the context source's consumer, "" for a store without that source.
	source string
}

var settable = map[string]func(config *nats.StreamConfig, declared nats.StreamConfig){
	"max_bytes":    func(c *nats.StreamConfig, declared nats.StreamConfig) { c.MaxBytes = declared.MaxBytes },
	"max_msgs":     func(c *nats.StreamConfig, declared nats.StreamConfig) { c.MaxMsgs = declared.MaxMsgs },
	"max_msg_size": func(c *nats.StreamConfig, declared nats.StreamConfig) { c.MaxMsgSize = declared.MaxMsgSize },
	"num_replicas": func(c *nats.StreamConfig, declared nats.StreamConfig) { c.Replicas = declared.Replicas },
}

func planLower(stream streamset.Stream, read reconcile.Reading) lowerPlan {
	plan := lowerPlan{stream: stream, read: read, source: contextConsumer(read), reading: LowerReading{Store: stream.Name, Current: LimitsOf(read.Config), Declared: DeclaredLimits(stream)}}
	for _, field := range limitFields {
		if lowers(field.of(plan.reading.Declared), field.of(plan.reading.Current)) {
			plan.lowered = append(plan.lowered, field.name)
		}
	}
	return plan
}

func (p *lowerPlan) needsReading() bool {
	return slices.Contains(p.lowered, "max_bytes") || slices.Contains(p.lowered, "max_msgs")
}

func (p *lowerPlan) refusals(barrier bool) []string {
	var refusals []string
	for _, field := range limitFields {
		if _, ok := settable[field.name]; !ok && slices.Contains(p.lowered, field.name) {
			refusals = append(refusals, fmt.Sprintf("%s is %s, want %s: a lower one deletes stored messages, so %s keeps the current one",
				field.name, field.text(field.of(p.reading.Current)), field.text(field.of(p.reading.Declared)), lowerCommand))
		}
	}
	if !p.needsReading() {
		return refusals
	}
	if writes := p.serverStores(); len(writes) > 0 {
		refusals = append(refusals, fmt.Sprintf("%s: the server stores messages in it with no client (%s), which no hold stops, so no reading says what it stores",
			strings.Join(p.lowered, ", "), strings.Join(writes, ", ")))
	}
	if !barrier {
		refusals = append(refusals, fmt.Sprintf("%s: the hold puts no barrier on it, so no reading says what it stores", strings.Join(p.lowered, ", ")))
	}
	return refusals
}

func (p *lowerPlan) serverStores() []string {
	var writes []string
	read := p.read
	for _, source := range read.Config.Sources {
		if source != nil && p.source == "" {
			writes = append(writes, fmt.Sprintf("sources %q", source.Name))
		}
	}
	if read.Config.Mirror != nil {
		writes = append(writes, fmt.Sprintf("mirror %q", read.Config.Mirror.Name))
	}
	if string(read.Keys[streamset.SettingMsgSchedules]) == "true" {
		writes = append(writes, streamset.SettingMsgSchedules)
	}
	if read.Config.SubjectDeleteMarkerTTL > 0 {
		writes = append(writes, fmt.Sprintf("subject_delete_marker_ttl %s", read.Config.SubjectDeleteMarkerTTL))
	}
	return writes
}

func (p *lowerPlan) atFloor(floor uint64) {
	state := p.read.State
	p.reading.Floor, p.reading.LastSeq, p.reading.Bytes, p.reading.Msgs = floor, state.LastSeq, state.Bytes, state.Msgs
	p.reading.ReserveBytes, p.reading.ReserveMsgs = BarrierReserve(p.stream.Name, p.read.Config.Replicas)
}

func (p *lowerPlan) overfull() []string {
	var refusals []string
	for _, limit := range []struct {
		setting, unit    string
		current, target  int64
		stored, reserved uint64
	}{
		{"max_bytes", "bytes", p.reading.Current.MaxBytes, p.reading.Declared.MaxBytes, p.reading.Bytes, p.reading.ReserveBytes},
		{"max_msgs", "messages", p.reading.Current.MaxMsgs, p.reading.Declared.MaxMsgs, p.reading.Msgs, p.reading.ReserveMsgs},
	} {
		need := limit.stored + limit.reserved
		if !slices.Contains(p.lowered, limit.setting) || need <= uint64(limit.target) {
			continue
		}
		refusals = append(refusals, fmt.Sprintf("%s is %s, want %d: %d stored %s plus a reserve of %d %s for later hold barriers exceed it by %d %s",
			limit.setting, limitText(limit.current), limit.target, limit.stored, limit.unit, limit.reserved, limit.unit, need-uint64(limit.target), limit.unit))
	}
	return refusals
}

func (p *lowerPlan) after() holdrecord.Limits {
	config := p.read.Config
	p.set(&config)
	return LimitsOf(config)
}

func (p *lowerPlan) set(config *nats.StreamConfig) {
	for _, name := range p.lowered {
		settable[name](config, p.stream.Config)
	}
}

func resultOf(plans []lowerPlan) LowerResult {
	var result LowerResult
	for _, plan := range plans {
		result.Readings = append(result.Readings, plan.reading)
	}
	return result
}

// applyLowerings leaves the intent of an update that failed on record, since the update may have
// landed.
func applyLowerings(ctx context.Context, conn *nats.Conn, in LowerInput, plans []lowerPlan) (result LowerResult, err error) {
	intended, confirmed := map[string]holdrecord.Limits{}, map[string]holdrecord.Limits{}
	for _, plan := range plans {
		if len(plan.lowered) > 0 {
			intended[plan.stream.Name] = plan.after()
			continue
		}
		confirmed[plan.stream.Name] = plan.reading.Current
	}
	if err := in.Ledger.Intend(ctx, intended); err != nil {
		return resultOf(plans), fmt.Errorf("%s: record the limits it is about to set: %w", lowerCommand, err)
	}
	defer func() {
		if recorded := in.Ledger.Applied(ctx, confirmed); recorded != nil {
			err = errors.Join(err, fmt.Errorf("%s: record the limits it confirmed: %w", lowerCommand, recorded))
		}
	}()
	for i := range plans {
		if len(plans[i].lowered) == 0 {
			continue
		}
		if err := plans[i].read.Set(ctx, conn, plans[i].set); err != nil {
			plans[i].reading.Unconfirmed = plans[i].lowered
			return resultOf(plans), fmt.Errorf("%s: %w", lowerCommand, err)
		}
		plans[i].reading.Lowered = plans[i].lowered
		confirmed[plans[i].stream.Name] = intended[plans[i].stream.Name]
	}
	result = resultOf(plans)
	for _, plan := range plans {
		if plan.stream.Row == nil {
			continue
		}
		for _, consumer := range plan.stream.Row.Consumers {
			if err := lowerConsumer(ctx, conn, in.Publishes, plan.stream.Name, consumer, &result); err != nil {
				return result, fmt.Errorf("%s: %w", lowerCommand, err)
			}
		}
	}
	return result, nil
}

// lowerConsumer leaves a consumer whose update the hold's connection may not send to the topology
// service's check, which names the difference.
func lowerConsumer(ctx context.Context, conn *nats.Conn, publishes func(string) bool, stream string, consumer topology.Consumer, result *LowerResult) error {
	declared := consumer.Config
	if declared.MaxAckPending <= 0 || !publishes(reconcile.ConsumerUpdateSubject(stream, declared)) {
		return nil
	}
	read, found, err := reconcile.ReadConsumer(ctx, conn, stream, declared.Durable)
	if err != nil {
		return fmt.Errorf("read consumer %s on %s: %w", declared.Durable, stream, err)
	}
	if !found || !lowers(int64(declared.MaxAckPending), int64(read.Config.MaxAckPending)) {
		return nil
	}
	change := fmt.Sprintf("max_ack_pending from %s to %d", limitText(int64(read.Config.MaxAckPending)), declared.MaxAckPending)
	if declared.Durable == topology.ClickHouseNotificationsDurable {
		result.Left = append(result.Left, Finding{Stream: stream, Consumer: declared.Durable, What: "not lowered: " + change + ": no held command changes this consumer"})
		return nil
	}
	if err := read.Set(ctx, conn, func(c *nats.ConsumerConfig) { c.MaxAckPending = declared.MaxAckPending }); err != nil {
		return err
	}
	result.Consumers = append(result.Consumers, Finding{Stream: stream, Consumer: declared.Durable, What: "lowered: " + change})
	return nil
}
