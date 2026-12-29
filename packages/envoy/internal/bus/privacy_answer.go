package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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

// ReadPrivacyAnswer asks the server that calls itself the bucket's leader and creates no storage. LeaderAbsent means that
// this server lists no answer; it does not prove that no other server has stored one, since a former leader can keep an
// old empty list. A stored answer from a former leader can be old too. A missing bucket is LeaderAbsent, except for a client
// with StreamsOperatorMadeEnvVar set: there somebody left out a step, and the read answers ErrStreamNotMade. An answer
// that this server lists and cannot read is an error, and so is a list that differs from its own count
// (ErrIncompleteKeyList). ErrNoLeaderAnswer means that the leader did not answer every request that the read needed:
// whether an answer is stored stays unknown.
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
	api := JetStreamAPI{Requests: ownReplyRequests{client: client, replies: replies}}
	stored, err := lastStored(ctx, api, privacyAnswerStream, privacyAnswerSubject)
	switch {
	case streamNotFound(err):
		if !client.StreamsOperatorMade() {
			return LeaderEntry{Kind: LeaderAbsent}, nil
		}
		err = MissingStore(privacyAnswerStream, true, false, err)
	case errors.Is(err, jetstream.ErrMsgNotFound):
		stored, err = listedValue(ctx, api, privacyAnswerStream, privacyAnswerSubject, "")
		if err == nil && stored.Seq == 0 {
			return LeaderEntry{Kind: LeaderAbsent}, nil
		}
	}
	if err != nil {
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: %w", err)
	}
	if stored.Subject != privacyAnswerSubject {
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: the server answered with a message of %q", stored.Subject)
	}
	return leaderEntryOf(kvOperation(stored.Header), stored.Header, stored.Seq, stored.Data), nil
}

type ownReplyRequests struct {
	client  *Client
	replies replyPrefix
}

func (r ownReplyRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return askOnOwnReply(ctx, r.client, r.replies, &nats.Msg{Subject: subject, Data: data})
}

// WritePrivacyAnswer puts an answer unconditionally when previous is nil, otherwise at exactly that revision.
func WritePrivacyAnswer(ctx context.Context, client *Client, value string, previous *uint64) (uint64, error) {
	ctx, cancel := client.withinBucketRead(ctx)
	defer cancel()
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
		err = stored.Error
		if previous != nil && *previous == 0 {
			err = ExpectedEmptyRefusal(privacyAnswerStream, privacyAnswerSubject, err)
		}
		return 0, fmt.Errorf("write the privacy answer: %w", err)
	case !read || stored.Stream != privacyAnswerStream:
		return 0, fmt.Errorf("write the privacy answer: the server answered %q", answer.Data)
	}
	return stored.Seq, nil
}
