package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// HistoricalKeptMailCursor holds the source-lane evidence and its broker write fence.
// When both flags are clear, a prior forward or expiry may still have an effect.
type HistoricalKeptMailCursor struct {
	Subject  string
	Sequence uint64
	Pending  bool
	Settled  bool
}

// VerifyHistoricalKeptMailOriginal checks the saved bytes before consulting the current cursor.
// Verified candidate custody can outlive JetStream's retention of the original.
func (c *Client) VerifyHistoricalKeptMailOriginal(ctx context.Context, stream HistoricalMailStream, original StoredMessage, candidateQuarantine bool) (HistoricalKeptMailCursor, error) {
	if err := c.CheckHistoricalMailStream(ctx, stream); err != nil {
		return HistoricalKeptMailCursor{}, err
	}
	stored, err := c.StoredCopyAt(ctx, original.Sequence)
	switch {
	case err == nil:
		if stored.Subject != original.Subject || !stored.Time.Equal(original.Time) ||
			!bytes.Equal(stored.Data, original.Data) || !bytes.Equal(stored.HeaderBlock, original.HeaderBlock) {
			return HistoricalKeptMailCursor{}, ErrHistoricalMailCoordinates
		}
	case candidateQuarantine && errors.Is(err, nats.ErrMsgNotFound):
		generation, state, err := c.readHistoricalMailStream(ctx, true)
		if err != nil {
			return HistoricalKeptMailCursor{}, err
		}
		if generation != stream || original.Sequence > state.Last ||
			(original.Sequence >= state.First && !slices.Contains(state.Deleted, original.Sequence)) {
			return HistoricalKeptMailCursor{}, ErrHistoricalMailCoordinates
		}
	default:
		return HistoricalKeptMailCursor{}, err
	}
	return c.ReadHistoricalKeptMailCursor(ctx, stream, original)
}

// ReadHistoricalKeptMailCursor verifies the cursor for the original's exact retained lane.
func (c *Client) ReadHistoricalKeptMailCursor(ctx context.Context, stream HistoricalMailStream, original StoredMessage) (HistoricalKeptMailCursor, error) {
	role, subject, kept := historicalKeptDispatchLane(original.Subject)
	if !kept || original.Sequence == 0 {
		return HistoricalKeptMailCursor{}, ErrHistoricalMailCoordinates
	}
	if err := c.CheckHistoricalMailStream(ctx, stream); err != nil {
		return HistoricalKeptMailCursor{}, err
	}
	stored, err := c.ReadKeptRoleCursorAt(ctx, role, subject)
	if err != nil {
		return HistoricalKeptMailCursor{}, err
	}
	if err := c.CheckHistoricalMailStream(ctx, stream); err != nil {
		return HistoricalKeptMailCursor{}, err
	}
	read := HistoricalKeptMailCursor{Subject: subject, Sequence: stored.Sequence}
	var header nats.Header
	if len(original.HeaderBlock) > 0 {
		header, err = nats.DecodeHeadersMsg(original.HeaderBlock)
		if err != nil {
			return HistoricalKeptMailCursor{}, err
		}
	}
	if KeepOf(original.Subject, header).ForwardUnconfirmed || historicalKeptReleaseUncertain(stored.Cursor, original.Sequence) {
		return read, nil
	}
	read.Settled = stored.Cursor.Finished(original.Sequence)
	read.Pending = !read.Settled
	return read, nil
}

func historicalKeptReleaseUncertain(cursor KeptRoleCursor, sequence uint64) bool {
	if cursor.Claiming == sequence || cursor.ForwardUnconfirmed == sequence {
		return true
	}
	if cursor.Progress != nil {
		for _, copy := range cursor.Progress.Owed {
			if copy.Sequence == sequence {
				return copy.ForwardUnconfirmed || copy.ExpiryClaim != ""
			}
		}
	}
	return false
}

// HistoricalKeptReplacementHeader marks an operator-released copy whose keep expiry ends that copy.
const HistoricalKeptReplacementHeader = "Envoy-Historical-Kept-Replacement"

// IsHistoricalKeptReplacement reports whether the stored default-lane copy carries the release marker.
func IsHistoricalKeptReplacement(stored StoredMessage) bool {
	role, kept := HistoricalKeptDispatchRole(stored.Subject)
	if !kept || stored.Subject != KeptRoleSubject(role) {
		return false
	}
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	return err == nil && header.Get(HistoricalKeptReplacementHeader) == "true" &&
		strings.HasPrefix(header.Get(batchID), "historical-mail-") &&
		header.Get(batchSequence) == "2" && header.Get(batchCommit) == "1"
}

// HistoricalKeptMailReplacement preserves the role and starts a fresh default keep window.
func HistoricalKeptMailReplacement(original StoredMessage) (nats.Msg, error) {
	role, kept := HistoricalKeptDispatchRole(original.Subject)
	if !kept {
		return nats.Msg{}, ErrHistoricalMailCoordinates
	}
	if _, historical, err := ReadHistoricalKeptDispatchMail(original.Subject, original.Data); err != nil || !historical {
		return nats.Msg{}, ErrHistoricalMailCoordinates
	}
	topic := contracts.RoleTopicPrefix + role
	data, err := historicalKeptReplacementData(topic, original.Data)
	if err != nil {
		return nats.Msg{}, err
	}
	frame, err := roleframe.Read(data)
	if err != nil {
		return nats.Msg{}, err
	}
	item := frame.Envelope()
	if frame.Role != role || item.Topic != topic || item.Source != "dispatch" || item.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
		return nats.Msg{}, errors.New("the retained envelope cannot be delivered as deliberate kept Dispatch mail")
	}
	header, err := historicalMailContentHeaders(original.HeaderBlock)
	if err != nil {
		return nats.Msg{}, err
	}
	dropKeptHeaders(header)
	header.Set(HistoricalKeptReplacementHeader, "true")
	return nats.Msg{Subject: KeptRoleSubject(role), Header: header, Data: data}, nil
}

// HistoricalKeptMailToHolder builds the replacement of a retained kept role copy for the direct
// mailbox of holder, the session that holds its role: what HistoricalMailReplacement builds for
// that mailbox from the retained envelope, without the headers of the role's keep.
func HistoricalKeptMailToHolder(original StoredMessage, holder string) (nats.Msg, error) {
	if _, err := HistoricalKeptMailReplacement(original); err != nil {
		return nats.Msg{}, err
	}
	replacement, err := HistoricalMailReplacement(contracts.LegacyAgentSubject(holder), original.Data, original.HeaderBlock)
	if err != nil {
		return nats.Msg{}, err
	}
	dropKeptHeaders(replacement.Header)
	return replacement, nil
}

func dropKeptHeaders(header nats.Header) {
	for key := range header {
		switch strings.ToLower(key) {
		case strings.ToLower(KeptSinceHeader), strings.ToLower(KeptKeepForHeader), strings.ToLower(KeptKeepKeyHeader),
			strings.ToLower(KeptForwardUnconfirmedHeader), strings.ToLower(native.HeaderOriginSubject),
			strings.ToLower(KeptReceiptsHeader), strings.ToLower(KeptReceiptIDHeader), strings.ToLower(KeptReceiptKeyHeader),
			strings.ToLower(KeptReceiptRoleHeader), strings.ToLower(KeptReceiptProjectHeader), strings.ToLower(HistoricalKeptReplacementHeader),
			strings.ToLower(KeptKeyedHeader), strings.ToLower(keptIdentityHeader):
			delete(header, key)
		}
	}
}

func historicalKeptReplacementData(topic string, original []byte) ([]byte, error) {
	var data bytes.Buffer
	data.Grow(len(original))
	data.WriteString(`{"dispatch_deliberate":true,"topic":`)
	encodedTopic, _ := json.Marshal(topic)
	data.Write(encodedTopic)
	err := roleframe.EachTopLevelField(roleframe.TrimBOM(original), func(key, value []byte) {
		name := roleframe.JSONKey(key)
		if strings.EqualFold(name, "controller_delivery") || strings.EqualFold(name, "dispatch_deliberate") || strings.EqualFold(name, "topic") {
			return
		}
		data.WriteByte(',')
		data.Write(key)
		data.WriteByte(':')
		data.Write(value)
	})
	if err != nil {
		return nil, err
	}
	data.WriteByte('}')
	return data.Bytes(), nil
}

// CommitHistoricalKeptMail fences the effect on the checked source cursor as well as the permit.
func (c *Client) CommitHistoricalKeptMail(ctx context.Context, stream HistoricalMailStream, permit DeliveryPermit, effect nats.Msg, cursor HistoricalKeptMailCursor) error {
	if cursor.Subject == "" || (!cursor.Pending && !cursor.Settled) {
		return ErrHistoricalMailCoordinates
	}
	effect.Header = maps.Clone(effect.Header)
	if effect.Header == nil {
		effect.Header = nats.Header{}
	}
	effect.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(cursor.Sequence, 10))
	effect.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, cursor.Subject)
	return c.CommitHistoricalMail(ctx, stream, permit, effect)
}
