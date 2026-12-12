package streams

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// lowerCommand is the command Lower's errors and refusals name.
const lowerCommand = "streams lower"

// ErrLowerRefused is a lowering Lower refused before it sent any store update. Each refusal it
// returns wraps it, the refusals joined (errors.Join), so a caller tells a refused run, which
// changed no store, from one that could not read or update a store (errors.Is).
var ErrLowerRefused = errors.New(lowerCommand + " refused")

// barrierRecordOverhead is what one hold barrier record takes in a bucket's stream beside the
// bucket's name: the rest of its subject, $KV.<bucket>.hold.barrier (holdrecord.Barrier), the
// 22-character nuid hold id its value holds, and the pinned nats-server's 30 bytes of record
// overhead. 69 bytes.
const barrierRecordOverhead = len("$KV..") + len(kvrecords.HoldBarrierKey) + 22 + 30

// BarrierRecordBytes is the bytes one hold barrier record takes in bucket's stream: one message on
// $KV.<bucket>.hold.barrier holding a hold id, the bucket name's length plus 69.
func BarrierRecordBytes(bucket string) uint64 {
	return uint64(len(bucket) + barrierRecordOverhead)
}

// BarrierReserve is the room, in bytes and messages, Lower leaves in the store streamName, kept at
// replicas copies, for the barrier puts of the holds after it: a held read of a bucket first puts
// its barrier key, and a bucket is discard-new. It is three barrier records (BarrierRecordBytes)
// on a bucket (KV_<bucket>) of more than one copy and two on a bucket of one copy, as both hold
// owners approved: with the fixed barrier key a bucket keeps at most one barrier record, and a
// clustered stream checks each discard-new put against its limits with no allowance for a put that
// replaces a key, so a bucket whose key is absent needs room for the stored key and for the next
// put's check, and three leaves room to spare. A stream that is no bucket's no hold barrier writes,
// and its reserve is none.
func BarrierReserve(streamName string, replicas int) (bytes, msgs uint64) {
	return barrierReserve(streamName, replicas, false)
}

// barrierReserve is BarrierReserve, of one barrier record on every bucket when oneRecord is set:
// the fault control of the reserve (lowerGuards.oneRecordReserve).
func barrierReserve(streamName string, replicas int, oneRecord bool) (bytes, msgs uint64) {
	bucket, isBucket := strings.CutPrefix(streamName, "KV_")
	if !isBucket {
		return 0, 0
	}
	records := uint64(2)
	if replicas > 1 {
		records = 3
	}
	if oneRecord {
		records = 1
	}
	return records * BarrierRecordBytes(bucket), records
}

// LowerReading is one existing store as Lower read it and decided on it: the readings its command
// records in the hold journal.
type LowerReading struct {
	// Store is the store's backing stream: a stream's name, or KV_<bucket> for a bucket.
	Store string
	// CurrentMaxBytes, CurrentMaxMsgs and CurrentMaxAge are the store's limits as read, and
	// TargetMaxBytes, TargetMaxMsgs and TargetMaxAge its row's. A limit of 0 or less is no limit,
	// above every finite one.
	CurrentMaxBytes, TargetMaxBytes int64
	CurrentMaxMsgs, TargetMaxMsgs   int64
	CurrentMaxAge, TargetMaxAge     time.Duration
	// Bytes, Msgs and LastSeq are what the store held as read: its stored bytes, its stored
	// messages and its last sequence.
	Bytes, Msgs, LastSeq uint64
	// ReserveBytes and ReserveMsgs are the room Lower leaves for barrier puts (BarrierReserve).
	ReserveBytes, ReserveMsgs uint64
	// BarrierPresent is whether the bucket's barrier key, $KV.<bucket>.hold.barrier, was stored in
	// the same read; false for a stream that is no bucket's.
	BarrierPresent bool
	// Changed is whether Lower's update of the store was sent and accepted.
	Changed bool
}

// LowerResult is what Lower read and did: one reading for each existing store of its rows, in the
// rows' order.
type LowerResult struct {
	Readings []LowerReading
}

// Lower lowers the byte and message-count limits of every existing store of the declared set
// (streamset.Declared of settings) to its row's, and changes no other setting: the post-cut route's
// `streams lower`, which a final `streams update` follows inside the same hold. For each store
// that is there it reads the configuration, stored bytes, stored messages and last sequence once,
// and a bucket's barrier key in the same read (LowerReading), checks every store, and only then
// sends any store update. A store it changes only when every check of it passes:
//
//   - a lowered byte limit holds the stored bytes plus the barrier reserve's bytes, and a lowered
//     message limit the stored messages plus the reserve's messages (BarrierReserve); a limit of 0
//     or less is no limit, above every finite one (streamset.IsLowering);
//   - its row asks no age decrease, unlimited to finite included: Lower lowers no age, and keeps
//     the current one;
//   - neither its row nor its configuration as read sets subject_delete_marker_ttl (markerFailure):
//     nats-server writes delete markers into such a store with no client, so no fit read of it
//     holds.
//
// A refusal is all-or-nothing: with any store refused it returns every refusal, each naming the
// store, the requested limit, the measured value, the reserve and the excess, or both ages, joined
// and wrapping ErrLowerRefused, and sends no store update. A missing store it leaves to `streams
// update`. Each update it sends is the store's own configuration as read with only the lowered byte
// and message limits set: discard, retention, subjects, storage, copies, duplicate window,
// allow_msg_schedules and allow_atomic (streamset.Info.UpdateConfig), every source whole with the
// durable consumer it reads through, the envoy_stream_id and every other metadata key are kept,
// and it writes no topology stamp, which only the final `streams update` writes. A store whose row
// declares a consumer source (streamset.Stream.Source) it refuses, beside its other checks, for
// each finding of that source but a stream that holds none (lowerSourceRefusals), which the final
// `streams update` adds. It runs as the operator inside a hold and refuses to run unless phase
// reads the hold row held (ErrWrongPhase).
func Lower(ctx context.Context, conn *nats.Conn, settings streamset.Settings, phase Phase) (LowerResult, error) {
	return LowerRows(ctx, conn, streamset.Declared(settings), phase)
}

// LowerRows is Lower over rows in place of the declared set.
func LowerRows(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase) (LowerResult, error) {
	return lower(ctx, conn, rows, phase, lowerGuards{})
}

// lowerGuards are the fault controls of lower's checks, each removing only its own: the byte,
// message-count, age and marker checks, and the reserve, one barrier record on every bucket in
// place of BarrierReserve's. Lower runs with none set.
type lowerGuards struct {
	skipByteCheck, skipCountCheck, skipAgeCheck, skipMarkerCheck, oneRecordReserve bool
}

// lowerPlan is one existing store lower read: its info and which of its limits its row lowers.
type lowerPlan struct {
	info        streamset.Info
	bytes, msgs bool
}

// lower is LowerRows with guards' checks removed.
func lower(ctx context.Context, conn *nats.Conn, rows []streamset.Stream, phase Phase, guards lowerGuards) (LowerResult, error) {
	if err := requirePhase(ctx, lowerCommand, phase, natsgrant.OperatorPhaseHeld); err != nil {
		return LowerResult{}, err
	}
	if proof := mailboxProof(ctx, conn, rows); proof.ExitCode() != 0 {
		return LowerResult{}, fmt.Errorf("%w: %s", ErrLowerRefused, strings.Join(proof.Lines(), "; "))
	}
	present, unknown := presentStreams(ctx, conn)
	if unknown != "" {
		return LowerResult{}, fmt.Errorf("%s: %s", lowerCommand, unknown)
	}
	var result LowerResult
	var plans []lowerPlan
	var refusals []error
	for _, row := range rows {
		if row.Transient || !present[row.Name] {
			continue
		}
		info, barrier, found, err := lowerInfo(ctx, conn, row.Name)
		if err != nil {
			return result, fmt.Errorf("%s: read %s: %w", lowerCommand, row.Name, err)
		}
		if !found {
			continue
		}
		reserveBytes, reserveMsgs := barrierReserve(row.Name, info.Config.Replicas, guards.oneRecordReserve)
		reading := LowerReading{
			Store:           row.Name,
			CurrentMaxBytes: info.Config.MaxBytes,
			TargetMaxBytes:  row.Config.MaxBytes,
			CurrentMaxMsgs:  info.Config.MaxMsgs,
			TargetMaxMsgs:   row.Config.MaxMsgs,
			CurrentMaxAge:   info.Config.MaxAge,
			TargetMaxAge:    row.Config.MaxAge,
			Bytes:           info.State.Bytes,
			Msgs:            info.State.Msgs,
			LastSeq:         info.State.LastSeq,
			ReserveBytes:    reserveBytes,
			ReserveMsgs:     reserveMsgs,
			BarrierPresent:  barrier,
		}
		plan := lowerPlan{
			info:  info,
			bytes: streamset.IsLowering(reading.TargetMaxBytes, reading.CurrentMaxBytes),
			msgs:  streamset.IsLowering(reading.TargetMaxMsgs, reading.CurrentMaxMsgs),
		}
		for _, what := range lowerRefusals(row, reading, plan, guards) {
			refusals = append(refusals, fmt.Errorf("%w: %s: %s", ErrLowerRefused, row.Name, what))
		}
		if row.Source != nil {
			found, err := lowerSourceRefusals(ctx, conn, row, info)
			if err != nil {
				return result, fmt.Errorf("%s: read %s's consumer source: %w", lowerCommand, row.Name, err)
			}
			for _, failure := range found {
				refusals = append(refusals, fmt.Errorf("%w: %s", ErrLowerRefused, failure.String()))
			}
		}
		result.Readings = append(result.Readings, reading)
		plans = append(plans, plan)
	}
	if len(refusals) > 0 {
		return result, errors.Join(refusals...)
	}
	for index, plan := range plans {
		if !plan.bytes && !plan.msgs {
			continue
		}
		reading := &result.Readings[index]
		lowered := plan.info.UpdateConfig(plan.info.Config)
		if plan.bytes {
			lowered.MaxBytes = reading.TargetMaxBytes
		}
		if plan.msgs {
			lowered.MaxMsgs = reading.TargetMaxMsgs
		}
		if err := Request(ctx, conn, "$JS.API.STREAM.UPDATE."+reading.Store, lowered, nil); err != nil {
			return result, fmt.Errorf("%s: update %s: %w", lowerCommand, reading.Store, err)
		}
		reading.Changed = true
	}
	return result, nil
}

// lowerRefusals are lower's refusals of the store of row, read as reading, whose row lowers the
// limits plan names, each naming what it refuses, and none for a store it may lower. guards removes
// its checks.
func lowerRefusals(row streamset.Stream, reading LowerReading, plan lowerPlan, guards lowerGuards) []string {
	var refusals []string
	if !guards.skipMarkerCheck {
		if failure, ok := markerFailure(lowerCommand, row.Name, row.Config); ok {
			refusals = append(refusals, failure.What)
		} else if failure, ok := markerFailure(lowerCommand, row.Name, plan.info.Config); ok {
			refusals = append(refusals, failure.What)
		}
	}
	if !guards.skipAgeCheck && streamset.IsLowering(int64(reading.TargetMaxAge), int64(reading.CurrentMaxAge)) {
		refusals = append(refusals, fmt.Sprintf("max_age is %s, want %s: %s lowers no age, and keeps the current one",
			lowerLimitText(int64(reading.CurrentMaxAge), true), lowerLimitText(int64(reading.TargetMaxAge), true), lowerCommand))
	}
	if plan.bytes && !guards.skipByteCheck {
		if refusal := fitRefusal("max_bytes", "bytes", reading.CurrentMaxBytes, reading.TargetMaxBytes, reading.Bytes, reading.ReserveBytes); refusal != "" {
			refusals = append(refusals, refusal)
		}
	}
	if plan.msgs && !guards.skipCountCheck {
		if refusal := fitRefusal("max_msgs", "messages", reading.CurrentMaxMsgs, reading.TargetMaxMsgs, reading.Msgs, reading.ReserveMsgs); refusal != "" {
			refusals = append(refusals, refusal)
		}
	}
	return refusals
}

// fitRefusal is lower's refusal of lowering setting from current to target, a finite limit below
// it, on a store that holds stored of unit, with reserve of them kept for barrier puts: naming the
// requested limit, the measured value, the reserve and the excess. It is empty when stored plus
// reserve is at most target.
func fitRefusal(setting, unit string, current, target int64, stored, reserve uint64) string {
	need := stored + reserve
	if need <= uint64(target) {
		return ""
	}
	return fmt.Sprintf("%s is %s, want %d: %d stored %s plus a reserve of %d %s for the hold barrier's puts exceed it by %d %s",
		setting, lowerLimitText(current, false), target, stored, unit, reserve, unit, need-uint64(target), unit)
}

// lowerLimitText is a limit as lower's refusal names it, an age as a duration, with "(no limit)"
// after a value of 0 or less, as a streamset.Difference shows one.
func lowerLimitText(limit int64, age bool) string {
	text := fmt.Sprint(limit)
	if age {
		text = time.Duration(limit).String()
	}
	if limit <= 0 {
		text += " (no limit)"
	}
	return text
}

// lowerInfo is store name's info on conn, read as StreamInfo reads it, found false for a store the
// server answers absent; and, for a bucket's stream (KV_<bucket>), whether its barrier key is stored,
// from the same read: a bucket's STREAM.INFO asks for the barrier key's subject alone
// (subjects_filter), so its answer counts that one subject and names no other key.
func lowerInfo(ctx context.Context, conn *nats.Conn, name string) (info streamset.Info, barrier, found bool, err error) {
	bucket, isBucket := strings.CutPrefix(name, "KV_")
	if !isBucket {
		info, found, err = StreamInfo(ctx, conn, name)
		return info, false, found, err
	}
	subject := "$KV." + bucket + "." + kvrecords.HoldBarrierKey
	request := struct {
		SubjectsFilter string `json:"subjects_filter"`
	}{subject}
	var answer streamset.Info
	info, found, err = streamInfoAnswer(name, &answer, Request(ctx, conn, streamInfoSubject(name), request, &answer))
	if err != nil || !found {
		return info, false, found, err
	}
	return info, info.State.Subjects[subject] > 0, true, nil
}

// lowerSourceRefusals are lower's refusals of row's store, info as read, for its consumer source
// (streamset.Stream.Source): it reads the origin and lists its consumers, and refuses each finding
// of the source (streamset.JudgeSource) but a stream that holds none, whose source the final
// `streams update` adds. Each names the stream, or the origin and its consumer.
func lowerSourceRefusals(ctx context.Context, conn *nats.Conn, row streamset.Stream, info streamset.Info) ([]Finding, error) {
	origin, found, err := StreamInfo(ctx, conn, row.Source.Origin)
	if err != nil {
		return nil, err
	}
	var consumers []*nats.ConsumerInfo
	if found {
		if consumers, err = ListConsumers(ctx, conn, row.Source.Origin); err != nil {
			return nil, err
		}
	}
	findings := slices.DeleteFunc(streamset.JudgeSource(row, info, consumers, origin.Config.Replicas), func(finding topology.SourceFinding) bool { return finding.Missing })
	return sourceFailures(row, findings, lowerCommand+" judges a consumer source and changes none of it; a restore or a new epoch puts it right"), nil
}
