package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

// SequenceBinding identifies a stream by metadata ID or CI epoch, but not both.
type SequenceBinding struct {
	StreamID string
	Epoch    int64
}

// SequenceTarget optionally requires a CI receipt from the requested stream to remain within its final observed tail.
type SequenceTarget struct {
	Sequence        uint64
	ReceiptSequence uint64
}

type SequencePresence uint8

const (
	SequenceUnknown SequencePresence = iota
	SequencePresent
	SequenceAbsent
)

// SequenceResult is an exact read or a final membership proof for one selected target. Answered is
// whether the server answered the target's exact read: a batch reads no target after the first one
// that got no answer.
type SequenceResult struct {
	Sequence uint64
	Presence SequencePresence
	Answered bool
	Err      error
}

// ReadKeptClaim reads the exact claimed message. A not-found result requires a
// membership proof that also covers the cursor which records the claim.
func (c *Client) ReadKeptClaim(ctx context.Context, cursor StoredKeptRoleCursor) (StoredMessage, error) {
	sequence := cursor.Cursor.Claiming
	stored, err := c.StoredCopyAt(ctx, sequence)
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return stored, err
	}
	state, err := c.NotificationStreamInfo(ctx)
	if err != nil {
		return StoredMessage{}, err
	}
	result := c.ReadSequencePresence(ctx, Stream, SequenceBinding{Epoch: state.Epoch}, []SequenceTarget{
		{Sequence: sequence, ReceiptSequence: cursor.Sequence},
	})[0]
	if result.Presence == SequenceAbsent {
		return StoredMessage{}, nats.ErrMsgNotFound
	}
	if result.Err != nil {
		return StoredMessage{}, result.Err
	}
	stored, err = c.StoredCopyAt(ctx, sequence)
	if err != nil {
		return StoredMessage{}, sequenceUnknown(sequence, err)
	}
	return stored, nil
}

// ReadKeptPredecessors reads the retained predecessors on the candidate's
// subject. A skipped sequence must have exact evidence of retention or deletion.
func (c *Client) ReadKeptPredecessors(ctx context.Context, after uint64, candidate StoredMessage) ([]StoredMessage, error) {
	state, err := c.NotificationStreamInfo(ctx)
	if err != nil {
		return nil, err
	}
	if state.FirstSeq == 0 || state.LastSeq < candidate.Sequence {
		return nil, sequenceUnknown(candidate.Sequence, errors.New("stream does not cover the handover candidate"))
	}
	var predecessors []StoredMessage
	var missed []SequenceTarget
	for seq := max(after+1, state.FirstSeq); seq < candidate.Sequence; seq++ {
		stored, err := c.storedMessage(ctx, struct {
			Seq uint64 `json:"seq"`
		}{Seq: seq}, leaderReadTry)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			missed = append(missed, SequenceTarget{Sequence: seq, ReceiptSequence: candidate.Sequence})
		case err != nil:
			return nil, sequenceUnknown(seq, err)
		case stored.Sequence != seq:
			return nil, otherSequence(Stream, seq, stored.Sequence)
		case stored.Subject == candidate.Subject:
			predecessors = append(predecessors, stored)
		}
	}
	for _, result := range c.ReadSequencePresence(ctx, Stream, SequenceBinding{Epoch: state.Epoch}, missed) {
		if result.Err != nil {
			return nil, result.Err
		}
		if result.Presence != SequenceAbsent {
			return nil, sequenceUnknown(result.Sequence, errors.New("an earlier read omitted a retained sequence"))
		}
	}
	current, err := c.StoredCopyAt(ctx, candidate.Sequence)
	if err != nil {
		return nil, sequenceUnknown(candidate.Sequence, err)
	}
	if current.Subject != candidate.Subject || !current.Time.Equal(candidate.Time) || !bytes.Equal(current.Data, candidate.Data) {
		return nil, sequenceUnknown(candidate.Sequence, errors.New("candidate changed during the handover scan"))
	}
	return predecessors, nil
}

// ErrNewerStreamLacksSequence is wrapped by the error of an unresolved SequenceResult whose final observation the
// stream's leader answered at an epoch newer than the binding's, with complete, consistent state that places the target
// below the stream's first sequence, among its listed deletions or above its last sequence, and does not report it lost.
var ErrNewerStreamLacksSequence = errors.New("the stream's leader holds it at a newer epoch without the sequence")

// ReadSequencePresence collects exact reads from stream before one final absence observation; no observation is reusable by another invocation.
func (c *Client) ReadSequencePresence(ctx context.Context, stream string, binding SequenceBinding, targets []SequenceTarget) []SequenceResult {
	results := make([]SequenceResult, len(targets))
	ambiguous := false
	var collectionErr error
	for i, target := range targets {
		result := &results[i]
		result.Sequence = target.Sequence
		if collectionErr == nil {
			collectionErr = ctx.Err()
		}
		if collectionErr != nil {
			result.Err = sequenceUnknown(target.Sequence, collectionErr)
			continue
		}
		if target.Sequence == 0 {
			result.Err = sequenceUnknown(target.Sequence, errors.New("sequence must be positive"))
			continue
		}
		answer, err := c.readExactSequence(ctx, stream, target.Sequence)
		if err != nil {
			collectionErr = err
			result.Err = sequenceUnknown(target.Sequence, err)
			continue
		}
		result.Answered = true
		switch {
		case answer.present:
			result.Presence = SequencePresent
		case answer.notFound:
			ambiguous = true
		default:
			result.Err = sequenceUnknown(target.Sequence, answer.err)
		}
	}
	if !ambiguous {
		return results
	}
	var snapshot sequenceSnapshot
	err := collectionErr
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		snapshot, err = c.readSequenceSnapshot(ctx, stream, binding)
		if err == nil {
			err = ctx.Err()
		}
	}
	for i := range results {
		result := &results[i]
		if result.Presence != SequenceUnknown || result.Err != nil {
			continue
		}
		cause := err
		if cause == nil {
			cause = snapshot.absence(targets[i])
		}
		if cause != nil {
			result.Err = sequenceUnknown(result.Sequence, cause)
		} else {
			result.Presence = SequenceAbsent
		}
	}
	return results
}

func sequenceUnknown(seq uint64, cause error) error {
	return fmt.Errorf("bus: sequence %d remains unresolved: %w", seq, cause)
}

type exactAnswer struct {
	present, notFound bool
	err               error
}

func (c *Client) readExactSequence(ctx context.Context, stream string, seq uint64) (exactAnswer, error) {
	request := strconv.AppendUint([]byte(`{"seq":`), seq, 10)
	request = append(request, `,"no_hdr":true}`...)
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.MSG.GET."+stream, request)
	if err != nil {
		return exactAnswer{}, err
	}
	var answer exactAnswer
	answer.present, answer.notFound, answer.err = decodeExactSequence(reply.Data, seq)
	if answer.notFound {
		eventline.APIErrorCode("Client.readExactSequence", "STREAM.MSG.GET", int(nats.JSErrCodeMessageNotFound))
	}
	eventline.APIError("Client.readExactSequence", "STREAM.MSG.GET", answer.err)
	return answer, nil
}

func decodeExactSequence(data []byte, seq uint64) (present, notFound bool, err error) {
	var response struct {
		Type    string `json:"type"`
		Message *struct {
			Sequence uint64 `json:"seq"`
		} `json:"message"`
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return false, false, fmt.Errorf("decode exact GET: %w", err)
	}
	if response.Type != "io.nats.jetstream.api.v1.stream_msg_get_response" {
		return false, false, fmt.Errorf("unexpected exact GET response type %q", response.Type)
	}
	if response.Error != nil {
		if response.Message == nil && response.Error.Code == 404 && response.Error.ErrorCode == nats.JSErrCodeMessageNotFound {
			return false, true, nil
		}
		if response.Message != nil {
			return false, false, fmt.Errorf("exact GET returned both a message and error %w", response.Error)
		}
		return false, false, fmt.Errorf("exact GET failed: %w", response.Error)
	}
	if response.Message == nil || response.Message.Sequence != seq {
		return false, false, errors.New("exact GET did not name the requested sequence")
	}
	return true, false, nil
}

type sequenceSnapshot struct {
	state      *streamState
	newerEpoch bool
}

func (c *Client) readSequenceSnapshot(ctx context.Context, stream string, binding SequenceBinding) (sequenceSnapshot, error) {
	if !binding.valid() {
		return sequenceSnapshot{}, errors.New("exact presence requires one nonempty stream identity or positive epoch")
	}
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+stream, []byte(`{"deleted_details":true}`))
	if err != nil {
		return sequenceSnapshot{}, err
	}
	snapshot, err := decodeSequenceSnapshot(reply.Data, stream, binding)
	eventline.APIError("Client.readSequenceSnapshot", "STREAM.INFO", err)
	return snapshot, err
}

func (binding SequenceBinding) valid() bool {
	return binding.StreamID != "" && binding.Epoch == 0 || binding.StreamID == "" && binding.Epoch > 0
}

func decodeSequenceSnapshot(data []byte, stream string, binding SequenceBinding) (sequenceSnapshot, error) {
	if !binding.valid() {
		return sequenceSnapshot{}, errors.New("exact presence requires one nonempty stream identity or positive epoch")
	}
	var response struct {
		Type    string    `json:"type"`
		Created time.Time `json:"created"`
		Config  *struct {
			Name     string            `json:"name"`
			Replicas int               `json:"num_replicas"`
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		State   *streamState           `json:"state"`
		Cluster *jetstream.ClusterInfo `json:"cluster"`
		Error   *nats.APIError         `json:"error"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return sequenceSnapshot{}, fmt.Errorf("decode detailed stream info: %w", err)
	}
	if response.Error != nil {
		return sequenceSnapshot{}, response.Error
	}
	if response.Type != "io.nats.jetstream.api.v1.stream_info_response" || response.Config == nil || response.Config.Name != stream {
		return sequenceSnapshot{}, fmt.Errorf("%w: detailed stream info has an unexpected type or stream name", ErrOtherAnswer)
	}
	if err := answeredByLeader(response.Cluster, response.Config.Replicas); err != nil {
		return sequenceSnapshot{}, err
	}
	if binding.StreamID != "" {
		if response.Config.Metadata[StreamIDMetadataKey] != binding.StreamID {
			return sequenceSnapshot{}, errors.New("stream metadata identity changed or is missing")
		}
	} else if response.Created.IsZero() {
		return sequenceSnapshot{}, errors.New("stream creation time is missing")
	}
	state := response.State
	if state == nil || !state.carries(stateMessages|stateFirst|stateLast) {
		return sequenceSnapshot{}, errors.New("detailed stream info lacks required state fields")
	}
	if state.null&(stateNumDeleted|stateDeleted|stateLost) != 0 {
		return sequenceSnapshot{}, errors.New("detailed stream info gives its deleted count, deleted list or lost sequences as null")
	}
	messages, first, last, count := state.Messages, state.FirstSeq, state.LastSeq, state.NumDeleted
	if count != uint64(len(state.Deleted)) {
		return sequenceSnapshot{}, errors.New("deleted list is incomplete")
	}
	if messages == 0 {
		initial := first == 0 && last == 0
		empty := last != math.MaxUint64 && first == last+1
		if (!initial && !empty) || count != 0 {
			return sequenceSnapshot{}, errors.New("empty stream state has invalid bounds or deletions")
		}
	} else {
		if first == 0 || first > last {
			return sequenceSnapshot{}, errors.New("stream state has invalid sequence bounds")
		}
		span := last - first + 1
		if messages > span || count != span-messages {
			return sequenceSnapshot{}, errors.New("stream message and deletion counts disagree with its span")
		}
	}
	for i, seq := range state.Deleted {
		if seq <= first || seq > last || i > 0 && seq <= state.Deleted[i-1] {
			return sequenceSnapshot{}, errors.New("deleted sequences must increase strictly, exceed the retained first sequence, and not exceed the final tail")
		}
	}
	if state.given&stateLost != 0 {
		switch lost := state.Lost; {
		case state.invalid&stateLost != 0:
			return sequenceSnapshot{}, errors.New("invalid lost stream entries")
		case lost.Messages == nil || lost.Bytes == nil:
			return sequenceSnapshot{}, errors.New("lost stream metadata is incomplete")
		case slices.Contains(*lost.Messages, 0):
			return sequenceSnapshot{}, errors.New("lost stream metadata contains an invalid or null sequence")
		}
	}
	snapshot := sequenceSnapshot{state: state}
	if binding.StreamID == "" {
		switch epoch := StreamEpoch(response.Created); {
		case epoch < binding.Epoch:
			return sequenceSnapshot{}, fmt.Errorf("the stream's leader holds it at epoch %d, older than %d", epoch, binding.Epoch)
		case epoch > binding.Epoch:
			snapshot.newerEpoch = true
		}
	}
	return snapshot, nil
}

func (s sequenceSnapshot) absence(target SequenceTarget) error {
	if lost := s.state.Lost.Messages; lost != nil && slices.Contains(*lost, target.Sequence) {
		return errors.New("stream explicitly reports the target lost")
	}
	first, last := s.state.FirstSeq, s.state.LastSeq
	if s.newerEpoch {
		if target.Sequence < first || target.Sequence > last || s.lists(target.Sequence) {
			return ErrNewerStreamLacksSequence
		}
		return errors.New("the stream's leader holds it at a newer epoch, and its state does not place the sequence outside it")
	}
	if target.ReceiptSequence != 0 && last < target.ReceiptSequence {
		return errors.New("final stream tail precedes the CI receipt")
	}
	if target.Sequence < first {
		return nil
	}
	if target.Sequence > last {
		return errors.New("owed target exceeds the final stream tail")
	}
	if s.lists(target.Sequence) {
		return nil
	}
	return errors.New("exact GET failed but final stream metadata does not prove deletion")
}

func (s sequenceSnapshot) lists(seq uint64) bool {
	_, deleted := slices.BinarySearch(s.state.Deleted, seq)
	return deleted
}
