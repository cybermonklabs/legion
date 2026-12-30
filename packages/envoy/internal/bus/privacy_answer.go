package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/topology"
)

const (
	PrivacyAnswerBucket     = topology.PrivacyAnswerBucket
	PrivacyAnswerKey        = "answer"
	PrivacyAnswerOpen       = "open"
	PrivacyAnswerRestricted = "restricted"
)

const (
	privacyAnswerStream  = "KV_" + PrivacyAnswerBucket
	privacyAnswerSubject = "$KV." + PrivacyAnswerBucket + "." + PrivacyAnswerKey
)

// ReadPrivacyAnswer reads the existing answer from the bucket's leader without creating storage. It takes no message
// but the server's own answer to this read (askOnOwnReply), since a listener that reads PrivacyAnswerOpen asks Dispatch
// about nobody.
func ReadPrivacyAnswer(ctx context.Context, client *Client) (LeaderEntry, error) {
	request, err := json.Marshal(map[string]string{"last_by_subj": privacyAnswerSubject})
	if err != nil {
		return LeaderEntry{}, err
	}
	message, err := askPrivacyAnswer(ctx, client, &nats.Msg{Subject: jsAPI("STREAM.MSG.GET", privacyAnswerStream), Data: request})
	if err != nil {
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: %w", err)
	}
	var stored struct {
		Error   *nats.APIError `json:"error"`
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Header   []byte    `json:"hdrs"`
			Data     []byte    `json:"data"`
			Time     time.Time `json:"time"`
		} `json:"message"`
	}
	if err := json.Unmarshal(message.Data, &stored); err != nil {
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: %w", err)
	}
	switch {
	case stored.Error != nil && (stored.Error.ErrorCode == nats.JSErrCodeMessageNotFound || stored.Error.ErrorCode == nats.JSErrCodeStreamNotFound):
		return LeaderEntry{Kind: LeaderAbsent}, nil
	case stored.Error != nil:
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: %w", stored.Error)
	case stored.Message == nil || stored.Message.Subject != privacyAnswerSubject:
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: the server answered %q", message.Data)
	}
	entry := LeaderEntry{Kind: LeaderPut, Revision: stored.Message.Sequence}
	if len(stored.Message.Header) != 0 {
		if entry.Header, err = nats.DecodeHeadersMsg(stored.Message.Header); err != nil {
			return LeaderEntry{}, fmt.Errorf("read the stored privacy answer's headers: %w", err)
		}
	}
	switch {
	case kvOperation(entry.Header) != nats.KeyValuePut:
		entry.Kind = LeaderMarker
	case serverWroteHeaders(entry.Header):
		entry.Kind = LeaderServerWritten
	default:
		entry.Value = stored.Message.Data
	}
	return entry, nil
}

// WritePrivacyAnswer puts an answer unconditionally when previous is nil, otherwise at exactly that revision.
func WritePrivacyAnswer(ctx context.Context, client *Client, value string, previous *uint64) (uint64, error) {
	put := &nats.Msg{Subject: privacyAnswerSubject, Data: []byte(value)}
	if previous != nil {
		put.Header = nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(*previous, 10)}}
	}
	message, err := askPrivacyAnswer(ctx, client, put)
	if err != nil {
		return 0, fmt.Errorf("write the privacy answer: %w", err)
	}
	var stored struct {
		Error    *nats.APIError `json:"error"`
		Stream   string         `json:"stream"`
		Sequence uint64         `json:"seq"`
	}
	if err := json.Unmarshal(message.Data, &stored); err != nil {
		return 0, fmt.Errorf("write the privacy answer: %w", err)
	}
	if stored.Error != nil {
		return 0, fmt.Errorf("write the privacy answer: %w", stored.Error)
	}
	if stored.Stream != privacyAnswerStream || stored.Sequence == 0 {
		return 0, fmt.Errorf("write the privacy answer: the server answered %q", message.Data)
	}
	return stored.Sequence, nil
}

// askPrivacyAnswer makes one request of the bucket, and ends it at once where the server refuses the client its subject.
func askPrivacyAnswer(ctx context.Context, client *Client, request *nats.Msg) (*nats.Msg, error) {
	if client == nil {
		return nil, ErrReconnecting
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = clock.WithShownTimeout(client.ownClock(), ctx, client.ownBucketReadTimeout())
		defer cancel()
	}
	return requestOnOwnReply(ctx, client, func(conn *nats.Conn) string { return conn.NewInbox() + "." }, request)
}

// requestOnOwnReply makes one request with a reply address of its own under replies (askOnOwnReply), and ends it at once
// where the server refuses the client its subject.
func requestOnOwnReply(ctx context.Context, client *Client, replies func(*nats.Conn) string, request *nats.Msg) (*nats.Msg, error) {
	return RequestOnConnectionWithoutWait(ctx, client, func(ctx context.Context) (*nats.Msg, error) {
		return refusedByContext(client, ctx, func() []string { return []string{request.Subject} }, func(ctx context.Context) (*nats.Msg, error) {
			conn := client.Connection()
			if conn == nil {
				return nil, ErrReconnecting
			}
			return askOnOwnReply(ctx, conn, replies(conn), request)
		})
	})
}
