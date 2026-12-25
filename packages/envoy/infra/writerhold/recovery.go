package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/id"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const contextRecordsStream = kvStreamPrefix + "envoy_context_records"

// RecoveryRecord is what one recovery of a store that can lose acknowledged writes leaves in the
// configuration metadata of its stream, under topology.RecoveryMetadataPrefix and StreamID: the
// identity the store had, empty for none, the one the recovery gave it, and the last sequence the
// two share. A reader whose position names PreviousStreamID maps it by RestoredThrough, since the
// writes after the recovery use the sequences above it again.
type RecoveryRecord struct {
	RecoveryID       string `json:"recovery_id"`
	PreviousStreamID string `json:"previous_stream_id"`
	StreamID         string `json:"stream_id"`
	RestoredThrough  uint64 `json:"restored_through"`
}

const recoveryIDMaxBytes = 256

// Encode is r's stored text. It refuses what no reader decodes: a recovery id that is not one word
// of graphic characters in at most 256 bytes, a name that is no stream identity, a store that
// replaces its own identity, and a sequence that no JSON number holds exactly.
func (r RecoveryRecord) Encode() (string, error) {
	switch {
	case !recoveryID(r.RecoveryID):
		return "", fmt.Errorf("recovery id %q is not one graphic word of at most %d bytes", r.RecoveryID, recoveryIDMaxBytes)
	case r.PreviousStreamID != "" && !native.ValidStreamID(r.PreviousStreamID):
		return "", fmt.Errorf("previous stream id %q is no stream identity", r.PreviousStreamID)
	case !native.ValidStreamID(r.StreamID):
		return "", fmt.Errorf("stream id %q is no stream identity", r.StreamID)
	case r.PreviousStreamID == r.StreamID:
		return "", fmt.Errorf("stream id %s replaces itself", r.StreamID)
	case r.RestoredThrough > native.JSONSequenceMax:
		return "", fmt.Errorf("sequence %d is above the largest a JSON body carries", r.RestoredThrough)
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	// The readers' own encoder leaves <, > and & as they are.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(r); err != nil {
		return "", err
	}
	return strings.TrimSuffix(text.String(), "\n"), nil
}

func recoveryID(word string) bool {
	return word != "" && len(word) <= recoveryIDMaxBytes && utf8.ValidString(word) &&
		!strings.ContainsFunc(word, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

// Recovery is one recovery of a store that can lose writes the store acknowledged.
type Recovery struct {
	// Stream is the store's stream.
	Stream string
	// HoldID is the hold the recovery runs in, the recovery_id of its record.
	HoldID string
	// RestoredThrough is the last sequence the recovery kept: of a restore, the one the restore's
	// own answer reports; of a surviving copy, the one its server's store held before the stream
	// took a write again. A client's later read of the stream may be a stale server's.
	RestoredThrough uint64
	// Kept says the recovery kept a surviving copy in place of a restore from an archive.
	Kept bool
}

// RecoveryRefused is why no recovery of stream that can lose acknowledged writes may start, and nil
// where one may. The context records' own record also names the epoch of their source's consumer
// and whether its last sync ended, which catch-up reads and this build does not write, so a caller
// asks before its first write.
func RecoveryRefused(stream string) error {
	if stream == contextRecordsStream {
		return refusef(StepPreflight, "%s is not recovered by this build: catch-up reads the source's epoch and sync_completed from its recovery record, which this build does not write", stream)
	}
	return nil
}

// RecordRecovery gives the stream of r, recovered under its hold, a new identity with its recovery
// record, on nc, the operator's connection under the held grant, and returns the record once the
// stream reads back both. Any other end leaves writers held: its caller's command does not complete.
//
// Before it writes either it puts the hold's barrier on the stream, whose acknowledged sequence
// proves RestoredThrough: right after a restore it is the next one, or some write came between, and
// on a surviving copy it is above it, since a source may store there first. A stream the hold has
// no barrier subject for, and one whose barrier the hub's grant refuses, gets no record.
//
// A rerun for a surviving copy that already holds the record of r's hold returns that record and
// writes nothing, so one recovery gives the copy one identity. A restore's rerun restores the
// archive again, which holds no record of it.
func RecordRecovery(ctx context.Context, nc *nats.Conn, r Recovery) (RecoveryRecord, error) {
	if err := RecoveryRefused(r.Stream); err != nil {
		return RecoveryRecord{}, err
	}
	info, found, err := StreamInfo(ctx, nc, r.Stream)
	switch {
	case err != nil:
		return RecoveryRecord{}, unknownf(StepPostcheck, err, "STREAM.INFO of %s, recovered", r.Stream)
	case !found:
		return RecoveryRecord{}, refusef(StepPostcheck, "%s is absent after its recovery", r.Stream)
	}
	if held, ok := heldRecord(info.Config.Metadata); ok && r.Kept && held.RecoveryID == r.HoldID {
		if held.RestoredThrough != r.RestoredThrough {
			return RecoveryRecord{}, refusef(StepPostcheck, "%s holds hold %s's record of this recovery through %d, not %d: writers stay held", r.Stream, r.HoldID, held.RestoredThrough, r.RestoredThrough)
		}
		return held, nil
	}
	if err := proveRestoredThrough(ctx, nc, r); err != nil {
		return RecoveryRecord{}, err
	}
	record := RecoveryRecord{RecoveryID: r.HoldID, PreviousStreamID: info.Config.Metadata[topology.StreamIDMetadataKey],
		StreamID: id.New(), RestoredThrough: r.RestoredThrough}
	if err := writeRecord(ctx, nc, r.Stream, record); err != nil {
		return RecoveryRecord{}, err
	}
	return record, nil
}

func heldRecord(metadata map[string]string) (RecoveryRecord, bool) {
	var record RecoveryRecord
	identity := metadata[topology.StreamIDMetadataKey]
	err := json.Unmarshal([]byte(metadata[topology.RecoveryMetadataPrefix+identity]), &record)
	return record, err == nil && record.StreamID == identity
}

func proveRestoredThrough(ctx context.Context, nc *nats.Conn, r Recovery) error {
	js, err := jetstream.New(nc)
	if err != nil {
		return err
	}
	var landed uint64
	if err := jsCall(ctx, func(ctx context.Context) error {
		landed, err = holdrecord.StreamBarrier(ctx, js, r.Stream, r.HoldID)
		return err
	}); err != nil {
		subject, _, _ := holdrecord.BarrierMessage(r.Stream)
		// A publish the grant refuses draws no answer, only this error on the connection.
		if refused, ok := refusedPublish(nc); ok && refused == subject {
			return refusef(StepBarrier, "the hub's grant refuses the hold's barrier on %s, so nothing proves the last sequence of %s: it has no recovery record, and writers stay held", subject, r.Stream)
		}
		return unknownf(StepBarrier, err, "the barrier of %s after its recovery: it has no recovery record, and writers stay held", r.Stream)
	}
	switch {
	case r.Kept && landed <= r.RestoredThrough:
		return refusef(StepBarrier, "%s's surviving copy is stated to hold %d, and the hold's barrier landed at %d, not above it: writers stay held", r.Stream, r.RestoredThrough, landed)
	case !r.Kept && landed != r.RestoredThrough+1:
		return refusef(StepBarrier, "%s's restore answered last sequence %d, and the hold's barrier landed at %d, not at the next: another write came between, or the answer is not the stream's: writers stay held", r.Stream, r.RestoredThrough, landed)
	}
	return nil
}

func refusedPublish(nc *nats.Conn) (string, bool) {
	err := nc.LastError()
	if !errors.Is(err, nats.ErrPermissionViolation) {
		return "", false
	}
	return bus.RefusedPublishSubject(err)
}

// writeRecord sends the identity and its record in one update, so no reader finds one without the
// other.
func writeRecord(ctx context.Context, nc *nats.Conn, stream string, record RecoveryRecord) error {
	text, err := record.Encode()
	if err != nil {
		return refusef(StepPostcheck, "the recovery record of %s: %v", stream, err)
	}
	key := topology.RecoveryMetadataPrefix + record.StreamID
	read, found, err := reconcile.ReadStream(ctx, nc, stream)
	if err == nil && !found {
		err = errors.New("stream not found")
	}
	if err != nil {
		return unknownf(StepPostcheck, err, "read %s before its recovery record", stream)
	}
	err = read.Set(ctx, nc, func(config *nats.StreamConfig) {
		config.Metadata = maps.Clone(config.Metadata)
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		config.Metadata[topology.StreamIDMetadataKey] = record.StreamID
		config.Metadata[key] = text
	})
	if err != nil {
		return unknownf(StepPostcheck, err, "write the recovery record of %s, which may now hold identity %s", stream, record.StreamID)
	}
	info, found, err := StreamInfo(ctx, nc, stream)
	if err != nil {
		return unknownf(StepPostcheck, err, "read back the recovery record of %s, written under identity %s", stream, record.StreamID)
	}
	held := info.Config.Metadata
	if !found || held[topology.StreamIDMetadataKey] != record.StreamID || held[key] != text {
		return refusef(StepPostcheck, "%s reads back identity %q and %s %q, not the identity and record written, %s and %s: writers stay held",
			stream, held[topology.StreamIDMetadataKey], key, held[key], record.StreamID, text)
	}
	return nil
}
