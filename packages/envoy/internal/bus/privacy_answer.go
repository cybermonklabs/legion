package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/topology"
)

const (
	PrivacyAnswerBucket     = topology.PrivacyAnswerBucket
	PrivacyAnswerKey        = "answer"
	PrivacyAnswerOpen       = "open"
	PrivacyAnswerRestricted = "restricted"
)

// PrivacyAnswerReplyPrefix starts each address on which the server answers Dispatch, or a listener in the cluster, about
// the stored answer. Whoever sees an address can answer on it first, also with a direct get, whose reply no publish right
// holds back, so no user that a session shares subscribes there.
const PrivacyAnswerReplyPrefix = "_INBOX_envoy._privacy_answer."

const (
	privacyAnswerStream  = "KV_" + PrivacyAnswerBucket
	privacyAnswerSubject = "$KV." + PrivacyAnswerBucket + "." + PrivacyAnswerKey
)

// ReadPrivacyAnswer reads the existing answer from the bucket's leader without creating storage. LeaderAbsent means that
// there is no bucket, or that the leader lists no answer in it: one that it lists and cannot read is an error. So is a
// missing bucket for a client with StreamsOperatorMadeEnvVar set, since only an operator's step makes it there.
func ReadPrivacyAnswer(ctx context.Context, client *Client) (LeaderEntry, error) {
	return readPrivacyAnswer(ctx, client, repliesUnder(PrivacyAnswerReplyPrefix))
}

// ReadPrivacyAnswerOnOwnInbox is ReadPrivacyAnswer for a listener whose grant does not reach PrivacyAnswerReplyPrefix. An
// edge listener alone sees its inbox. The user of every host sees the inbox of a host's listener, so a session on any host
// can answer in the server's place.
func ReadPrivacyAnswerOnOwnInbox(ctx context.Context, client *Client) (LeaderEntry, error) {
	return readPrivacyAnswer(ctx, client, repliesOnOwnInbox)
}

func readPrivacyAnswer(ctx context.Context, client *Client, replies replyPrefix) (LeaderEntry, error) {
	ctx, cancel := client.withinBucketRead(ctx)
	defer cancel()
	entry, err := readPrivacyAnswerOnce(ctx, client, replies)
	switch {
	case errors.Is(err, nats.ErrStreamNotFound) && client.StreamsOperatorMade():
		err = MissingStore(privacyAnswerStream, true, false, err)
	case errors.Is(err, nats.ErrStreamNotFound):
		return LeaderEntry{Kind: LeaderAbsent}, nil
	case errors.Is(err, nats.ErrMsgNotFound):
		listed, listErr := ReadSubject(ctx, JetStreamAPI{Requests: wholeListRequests{ownReplyRequests{client: client, replies: replies}}}, privacyAnswerStream, privacyAnswerSubject, "")
		switch {
		case listErr != nil:
			err = listErr
		case !listed.Listed:
			return LeaderEntry{Kind: LeaderAbsent}, nil
		default:
			entry, err = readPrivacyAnswerOnce(ctx, client, replies)
		}
	}
	if err != nil {
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: %w", err)
	}
	return entry, nil
}

func readPrivacyAnswerOnce(ctx context.Context, client *Client, replies replyPrefix) (LeaderEntry, error) {
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: privacyAnswerSubject})
	if err != nil {
		return LeaderEntry{}, err
	}
	answer, err := ownReplyRequests{client: client, replies: replies}.RequestWithContext(ctx, jsAPI("STREAM.MSG.GET", privacyAnswerStream), request)
	if err != nil {
		return LeaderEntry{}, err
	}
	stored, err := readStoredMessage[fullStoredMessage](privacyAnswerStream, answer.Data)
	eventline.APIError("readPrivacyAnswerOnce", "STREAM.MSG.GET", err)
	if err != nil {
		return LeaderEntry{}, err
	}
	if stored.Subject != privacyAnswerSubject {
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

type ownReplyRequests struct {
	client  *Client
	replies replyPrefix
}

func (r ownReplyRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return askOnOwnReply(ctx, r.client, r.replies, &nats.Msg{Subject: subject, Data: data})
}

// wholeListRequests refuses a leader's list of subjects that holds fewer than the leader counts. ReadSubject would take
// such a list for one without the answer.
type wholeListRequests struct{ ownReplyRequests }

func (r wholeListRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	answer, err := r.ownReplyRequests.RequestWithContext(ctx, subject, data)
	if err != nil || subject != jsAPI("STREAM.INFO", privacyAnswerStream) {
		return answer, err
	}
	page, err := decodeSubjectsPage(answer.Data)
	if err != nil {
		return nil, err
	}
	if len(page.State.Subjects) != page.Total {
		return nil, fmt.Errorf("the stream's leader lists %d of the %d subjects it counts", len(page.State.Subjects), page.Total)
	}
	return answer, nil
}

// WritePrivacyAnswer puts an answer unconditionally when previous is nil, otherwise at exactly that revision.
func WritePrivacyAnswer(ctx context.Context, client *Client, value string, previous *uint64) (uint64, error) {
	put := &nats.Msg{Subject: privacyAnswerSubject, Data: []byte(value)}
	if previous != nil {
		put.Header = nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(*previous, 10)}}
	}
	answer, err := askOnOwnReply(ctx, client, repliesUnder(PrivacyAnswerReplyPrefix), put)
	if err != nil {
		return 0, fmt.Errorf("write the privacy answer: %w", err)
	}
	stored, read := readPublishAcknowledgement(answer.Data)
	switch {
	case stored.Error != nil:
		return 0, fmt.Errorf("write the privacy answer: %w", stored.Error)
	case !read || stored.Stream != privacyAnswerStream:
		return 0, fmt.Errorf("write the privacy answer: the server answered %q", answer.Data)
	}
	return stored.Seq, nil
}
