package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

type ownReplyRequests struct {
	client  *Client
	replies replyPrefix
}

func (r ownReplyRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return askOnOwnReply(ctx, r.client, r.replies, &nats.Msg{Subject: subject, Data: data})
}

type fullStoredMessage struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

func readStoredMessage[T any](stream string, answer []byte) (*T, error) {
	var response struct {
		Message *T             `json:"message"`
		Error   *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer, &response); err != nil {
		return nil, fmt.Errorf("bus: read the stored-message answer from %s: %w", stream, err)
	}
	if response.Error != nil {
		return nil, response.Error
	}
	if response.Message == nil {
		return nil, fmt.Errorf("bus: the stored-message answer from %s holds no message", stream)
	}
	return response.Message, nil
}

func leaderEntryOf(operation nats.KeyValueOp, header nats.Header, revision uint64, value []byte) LeaderEntry {
	entry := LeaderEntry{Kind: LeaderPut, Revision: revision, Header: header}
	switch {
	case operation != nats.KeyValuePut:
		entry.Kind = LeaderMarker
	case serverWroteHeaders(header):
		entry.Kind = LeaderServerWritten
	default:
		entry.Value = value
	}
	return entry
}

// StreamsOperatorMade is false: this tree's client creates its own streams.
func (c *Client) StreamsOperatorMade() bool { return false }

// MissingStore is err: this tree has no operator-made stream to name.
func MissingStore(_ string, _, _ bool, err error) error { return err }
