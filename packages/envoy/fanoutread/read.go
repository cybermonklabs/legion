// Package fanoutread reads fan-out's committed progress as its caller, without linking the engine.
// CopiedThrough and AppliedThrough make only these reads: subject-form direct gets of
// $KV.envoy_fanout.readiness and every $KV.envoy_fanout.checkpoint.<partition> for partitions 0
// through P-1, plus $KV.envoy_fanout.checkpoint.router when readiness lists the router slot;
// and $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS to read that stream's current identity.
// Readiness without owner_phases describes the scan layout. Owner phases do not decide either
// answer. The partition count comes from fresh readiness, never from the caller, and every
// checkpoint must name that count and the notifications stream's current identity.
//
// A committed checkpoint at C means every write owed for that partition's sources at or below C
// is committed, except copies and markers a session hold keeps back and copies an open rebuild
// has not yet stored. The checkpoint's lowest-held pair names the earliest held source. When a
// checkpoint carries an open rebuild, its source_seq can stand at a position decided before the
// owner recovered from the restore, above the sources whose copies are stored; the rebuild's
// stored-through bound is max(open_rebuild.after, open_rebuild.progress) under the notifications
// stream's current identity. CopiedThrough requires no hold at or below the requested sequence, no
// hold under another stream identity, and no open rebuild whose stored-through bound is below the
// requested sequence or whose stream identity differs from ENVOY_NOTIFICATIONS' current identity;
// stored sources above that bound therefore answer not yet until a later commit advances progress
// or closes the rebuild. Between a restore of ENVOY_MAILBOXES and the first committed checkpoint
// that carries the rebuild the owner decided from it, a yes can stand for copies that the restored
// stream no longer holds; that rebuild stores them again or covers them with gap markers.
// AppliedThrough omits both copy-specific tests: holds and open copy rebuilds keep back copies and
// markers, not applied state. Under C7's mark-handling rules, each mark through C is applied or
// answered refused, except one that missed the batch bound: it settled without an answer, and only
// its owner's retry of the same N reveals the outcome. AppliedThrough alone proves no answer for
// that retry and supplies no C7 guarantee on a head without those rules.
//
// In the read-once layout, an owner with no relevant routed source commits when the router's next
// commit step asks it. A quiet bucket can therefore keep either answer at not yet until that step.
// Missing, stale or malformed state answers not yet. A refused read returns an error naming its
// subject instead, so a caller without a required grant does not wait for progress it cannot read.
package fanoutread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Answer is one progress reading. Copied reports the requested barrier for either operation.
// Checkpoints are in partition order, followed by the router when readiness names that slot.
// Reason explains a not-yet answer. ReadAt is the caller's clock at the start of the read.
type Answer struct {
	Copied          bool         `json:"copied"`
	Partitions      int          `json:"partitions"`
	NotificationsID string       `json:"notifications_id"`
	Checkpoints     []Checkpoint `json:"checkpoints"`
	ReadAt          time.Time    `json:"read_at"`
	Reason          string       `json:"reason,omitempty"`
}

// Checkpoint is a slot's decoded checkpoint, absent when the direct get did not supply one.
type Checkpoint struct {
	Slot string `json:"slot"`
	*listenerwire.FanoutCheckpoint
}

// CopiedThrough reports whether all copies and markers through seq have committed. The package
// documentation says what a yes means after a restore of ENVOY_MAILBOXES.
func CopiedThrough(ctx context.Context, conn *nats.Conn, seq uint64) (Answer, error) {
	return through(ctx, conn, seq, true)
}

// AppliedThrough reports whether all checkpoints pass seq, without testing held copies or open
// copy rebuilds. Its mark-handling guarantee requires the C7 rules described in the package
// documentation.
func AppliedThrough(ctx context.Context, conn *nats.Conn, seq uint64) (Answer, error) {
	return through(ctx, conn, seq, false)
}

func through(ctx context.Context, conn *nats.Conn, seq uint64, checkHeld bool) (Answer, error) {
	answer := Answer{ReadAt: time.Now().UTC(), Checkpoints: []Checkpoint{}}
	notYet := func(reason string) {
		if answer.Reason == "" {
			answer.Reason = reason
		}
	}
	readinessSubject := "$KV." + fanoutready.Bucket + "." + fanoutready.Key
	msg, err := request(ctx, conn, direct(readinessSubject), nil)
	if err != nil {
		return answer, err
	}
	body, reason := fanoutready.Decode(msg, answer.ReadAt)
	if reason != "" {
		notYet(reason)
		return answer, nil
	}
	answer.Partitions = body.Partitions
	info, err := request(ctx, conn, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	if err != nil {
		return answer, err
	}
	var stream struct {
		Config *struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		Error *struct {
			Code        int    `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
	}
	if info == nil || json.Unmarshal(info.Data, &stream) != nil || stream.Config == nil {
		notYet("ENVOY_NOTIFICATIONS' identity could not be read")
		return answer, nil
	}
	if stream.Error != nil {
		notYet("ENVOY_NOTIFICATIONS' information answered: " + stream.Error.Description)
		return answer, nil
	}
	answer.NotificationsID = stream.Config.Metadata[bus.StreamIDMetadataKey]
	if !native.ValidStreamID(answer.NotificationsID) {
		notYet("ENVOY_NOTIFICATIONS carries no valid identity")
		return answer, nil
	}
	slots := make([]uint32, 0, body.Partitions+1)
	for p := range uint32(body.Partitions) {
		slots = append(slots, p)
	}
	for _, owner := range body.OwnerPhases {
		if owner.Slot == listenerwire.PartitionToken(listenerwire.RouterSlot) {
			slots = append(slots, listenerwire.RouterSlot)
			break
		}
	}
	for _, slot := range slots {
		subject := "$KV." + fanoutready.Bucket + "." + listenerwire.CheckpointKey(slot)
		msg, err := request(ctx, conn, direct(subject), nil)
		if err != nil {
			return answer, err
		}
		entry := Checkpoint{Slot: listenerwire.PartitionToken(slot)}
		if !checkpointMessage(msg, subject) {
			notYet("checkpoint " + subject + " is absent or unreadable")
			answer.Checkpoints = append(answer.Checkpoints, entry)
			continue
		}
		checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
		if err != nil {
			notYet("checkpoint " + subject + " does not decode: " + err.Error())
			answer.Checkpoints = append(answer.Checkpoints, entry)
			continue
		}
		entry.FanoutCheckpoint = &checkpoint
		answer.Checkpoints = append(answer.Checkpoints, entry)
		switch {
		case checkpoint.SourceStreamID != answer.NotificationsID:
			notYet("checkpoint " + subject + " names another notifications identity")
		case checkpoint.Partitions == nil || *checkpoint.Partitions != uint64(body.Partitions):
			notYet("checkpoint " + subject + " does not name readiness's partition count")
		case checkpoint.SourceSeq < seq:
			notYet("checkpoint " + subject + " has not reached the requested sequence")
		case checkHeld && openRebuildLagging(checkpoint.OpenRebuild, answer.NotificationsID, seq):
			notYet("checkpoint " + subject + " has an open rebuild that has not reached the requested sequence")
		case checkHeld && checkpoint.LowestHeldSeq != nil && (checkpoint.LowestHeldStreamID != answer.NotificationsID || *checkpoint.LowestHeldSeq <= seq):
			notYet("checkpoint " + subject + " keeps copies held at or below the requested sequence or under another identity")
		}
	}
	answer.Copied = answer.Reason == ""
	return answer, nil
}

func openRebuildLagging(open *listenerwire.FanoutOpenRebuild, identity string, seq uint64) bool {
	if open == nil {
		return false
	}
	if open.StreamID != identity {
		return true
	}
	through := open.After
	if open.Progress != nil {
		through = max(through, *open.Progress)
	}
	return through < seq
}

func direct(subject string) string {
	return "$JS.API.DIRECT.GET.KV_" + fanoutready.Bucket + "." + subject
}

func request(ctx context.Context, conn *nats.Conn, subject string, data []byte) (*nats.Msg, error) {
	msg, err := bus.RequestConfirmedOnConn(ctx, conn, subject, data)
	if errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, nats.ErrNoResponders) {
		return nil, fmt.Errorf("fanoutread: read %s was refused: %w", subject, err)
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout) {
			return nil, nil
		}
		return nil, fmt.Errorf("fanoutread: read %s: %w", subject, err)
	}
	if status := msg.Header.Get("Status"); status == "401" || status == "403" {
		return nil, fmt.Errorf("fanoutread: read %s was refused: status %s %s", subject, status, msg.Header.Get("Description"))
	}
	return msg, nil
}

func checkpointMessage(msg *nats.Msg, subject string) bool {
	if msg == nil || msg.Header.Get("Status") != "" || msg.Header.Get("KV-Operation") != "" {
		return false
	}
	for _, header := range [...]struct{ name, want string }{
		{nats.JSStream, "KV_" + fanoutready.Bucket}, {nats.JSSubject, subject},
		{nats.JSSequence, ""}, {nats.JSTimeStamp, ""},
	} {
		values := msg.Header.Values(header.name)
		if len(values) != 1 || values[0] == "" || header.want != "" && values[0] != header.want {
			return false
		}
	}
	sequence, err := strconv.ParseUint(msg.Header.Get(nats.JSSequence), 10, 64)
	if err != nil || sequence == 0 {
		return false
	}
	_, err = time.Parse(time.RFC3339Nano, msg.Header.Get(nats.JSTimeStamp))
	return err == nil
}
