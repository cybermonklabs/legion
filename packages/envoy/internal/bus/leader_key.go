package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

type leaderKey struct {
	stream, subject string
	replies         replyPrefix
}

func (k leaderKey) read(ctx context.Context, client *Client) (LeaderEntry, error) {
	ctx, cancel := client.withinBucketRead(ctx)
	defer cancel()
	entry, err := k.readOnce(ctx, client)
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return entry, err
	}
	requests := wholeListRequests{ownReplyRequests: ownReplyRequests{client: client, replies: k.replies}, stream: k.stream}
	listed, err := ReadSubject(ctx, JetStreamAPI{Requests: requests}, k.stream, k.subject, "")
	switch {
	case err != nil:
		return LeaderEntry{}, err
	case !listed.Listed:
		return LeaderEntry{Kind: LeaderAbsent}, nil
	}
	return k.readOnce(ctx, client)
}

func (k leaderKey) readOnce(ctx context.Context, client *Client) (LeaderEntry, error) {
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: k.subject})
	if err != nil {
		return LeaderEntry{}, err
	}
	answer, err := ownReplyRequests{client: client, replies: k.replies}.RequestWithContext(ctx, jsAPI("STREAM.MSG.GET", k.stream), request)
	if err != nil {
		return LeaderEntry{}, err
	}
	stored, err := readStoredMessage[storedAnswer](k.stream, answer.Data)
	eventline.APIError("leaderKey.readOnce", "STREAM.MSG.GET", err)
	if err != nil {
		return LeaderEntry{}, err
	}
	if stored.Subject != k.subject {
		return LeaderEntry{}, fmt.Errorf("the server answered with a message of %q", stored.Subject)
	}
	var header nats.Header
	if len(stored.Header) != 0 {
		if header, err = nats.DecodeHeadersMsg(stored.Header); err != nil {
			return LeaderEntry{}, fmt.Errorf("its headers: %w", err)
		}
	}
	return leaderEntryOf(kvOperation(header), header, stored.Sequence, stored.Data), nil
}

func (k leaderKey) write(ctx context.Context, client *Client, value []byte, previous *uint64) (uint64, error) {
	put := &nats.Msg{Subject: k.subject, Data: value}
	if previous != nil {
		put.Header = nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(*previous, 10)}}
	}
	answer, err := askOnOwnReply(ctx, client, k.replies, put)
	if err != nil {
		return 0, err
	}
	stored, read := readPublishAcknowledgement(answer.Data)
	switch {
	case stored.Error != nil && previous != nil && *previous == 0:
		return 0, ExpectedEmptyRefusal(k.stream, k.subject, stored.Error)
	case stored.Error != nil:
		return 0, stored.Error
	case !read || stored.Stream != k.stream:
		return 0, fmt.Errorf("the server answered %q", answer.Data)
	}
	return stored.Seq, nil
}

type ownReplyRequests struct {
	client  *Client
	replies replyPrefix
}

func (r ownReplyRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return askOnOwnReply(ctx, r.client, r.replies, &nats.Msg{Subject: subject, Data: data})
}

type wholeListRequests struct {
	ownReplyRequests
	stream string
}

func (r wholeListRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	answer, err := r.ownReplyRequests.RequestWithContext(ctx, subject, data)
	if err != nil || subject != jsAPI("STREAM.INFO", r.stream) {
		return answer, err
	}
	page, err := decodeSubjectsPage(answer.Data)
	eventline.APIError("wholeListRequests.RequestWithContext", "STREAM.INFO", err)
	if err != nil {
		return nil, err
	}
	if len(page.State.Subjects) != page.Total {
		return nil, fmt.Errorf("the stream's leader lists %d of the %d subjects it counts", len(page.State.Subjects), page.Total)
	}
	return answer, nil
}
