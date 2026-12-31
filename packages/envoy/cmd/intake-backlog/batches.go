package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"time"
)

const (
	relayBatchSize     = 20
	relayBatchVersion  = 1
	maxRelayBatchBytes = 8 << 10
)

type relayMember struct {
	ID        string    `json:"id"`
	Lane      lane      `json:"lane"`
	Op        operation `json:"op"`
	At        int64     `json:"at"`
	Published int64     `json:"published"`
}

type rejectedRelayMember struct {
	Published int64 `json:"published"`
}

type relayEnvelope struct {
	Version  int   `json:"version"`
	Observed int64 `json:"observed_at"`
	Members  []any `json:"members"`
}

type countMember struct {
	event     *countEvent
	published time.Time
}

type countBatch struct {
	observed time.Time
	members  []countMember
}

func relayEnvelopeFor(pending []delivery, observed time.Time) relayEnvelope {
	members := make([]any, len(pending))
	for i, item := range pending {
		switch {
		case item.published.IsZero():
		case item.event == nil:
			members[i] = rejectedRelayMember{Published: item.published.UnixNano()}
		default:
			event := item.event
			members[i] = relayMember{ID: base64.RawStdEncoding.EncodeToString(event.ID[:]), Lane: event.Lane,
				Op: event.Op, At: event.At, Published: item.published.UnixNano()}
		}
	}
	return relayEnvelope{Version: relayBatchVersion, Observed: observed.UnixNano(), Members: members}
}

func wireInt(raw json.RawMessage) (int64, bool) {
	var value int64
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
		return 0, false
	}
	return value, true
}

func readRelayBatch(data []byte) *countBatch {
	if len(data) > maxRelayBatchBytes {
		return nil
	}
	fields, err := jsonObject(data)
	if err != nil {
		return nil
	}
	for key := range fields {
		switch key {
		case "version", "observed_at", "members":
		default:
			return nil
		}
	}
	version, valid := wireInt(fields["version"])
	var members []json.RawMessage
	if !valid || version != relayBatchVersion || !bytes.HasPrefix(bytes.TrimSpace(fields["members"]), []byte("[")) ||
		json.Unmarshal(fields["members"], &members) != nil || len(members) > relayBatchSize {
		return nil
	}
	batch := &countBatch{members: make([]countMember, len(members))}
	if observed, valid := wireInt(fields["observed_at"]); valid && observed > 0 {
		batch.observed = time.Unix(0, observed)
	}
	for i, raw := range members {
		batch.members[i] = readRelayMember(raw)
	}
	return batch
}

func readRelayMember(raw json.RawMessage) countMember {
	fields, err := jsonObject(raw)
	if err != nil {
		return countMember{}
	}
	var member countMember
	published, valid := wireInt(fields["published"])
	if !valid || published <= 0 {
		return member
	}
	member.published = time.Unix(0, published)
	l, laneValid := wireInt(fields["lane"])
	op, opValid := wireInt(fields["op"])
	at, atValid := wireInt(fields["at"])
	var encoded string
	var id logID
	if len(fields) != 5 || !laneValid || l < 0 || l >= int64(laneCount) || !opValid || op < int64(storeStarted) ||
		op > int64(acknowledged) || !atValid || at <= 0 || json.Unmarshal(fields["id"], &encoded) != nil ||
		len(encoded) != base64.RawStdEncoding.EncodedLen(len(id)) {
		return member
	}
	if n, err := base64.RawStdEncoding.Strict().Decode(id[:], []byte(encoded)); err != nil || n != len(id) {
		return member
	}
	member.event = &countEvent{Lane: lane(l), journalEntry: journalEntry{At: at, ID: id, Op: operation(op)}}
	return member
}
