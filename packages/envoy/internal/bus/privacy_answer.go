package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

const (
	PrivacyAnswerBucket     = topology.PrivacyAnswerBucket
	PrivacyAnswerKey        = "answer"
	PrivacyAnswerOpen       = "open"
	PrivacyAnswerRestricted = "restricted"
)

// PrivacyAnswerReplyPrefix starts each address on which the server answers Dispatch, or a listener in the cluster, about
// the stored answer. No grant that a session's program can hold sees an address there or publishes to one.
const PrivacyAnswerReplyPrefix = "_INBOX_envoy._privacy_answer."

const (
	privacyAnswerStream  = "KV_" + PrivacyAnswerBucket
	privacyAnswerSubject = "$KV." + PrivacyAnswerBucket + "." + PrivacyAnswerKey
)

// ReadPrivacyAnswer reads the existing answer from the bucket's leader without creating storage. LeaderAbsent means that
// the leader lists no answer: one that it lists and cannot read is ErrUnreadableSubject.
func ReadPrivacyAnswer(ctx context.Context, client *Client) (LeaderEntry, error) {
	return readPrivacyAnswer(ctx, client, PrivacyAnswerReplyPrefix)
}

// ReadPrivacyAnswerOnOwnInbox is ReadPrivacyAnswer for a listener whose grant does not reach PrivacyAnswerReplyPrefix. An
// edge listener's inbox is its own. A host's listener shares its user with the sessions of its host, so one of them can
// answer in the server's place.
func ReadPrivacyAnswerOnOwnInbox(ctx context.Context, client *Client) (LeaderEntry, error) {
	return readPrivacyAnswer(ctx, client, "")
}

func readPrivacyAnswer(ctx context.Context, client *Client, replies string) (LeaderEntry, error) {
	entry, err := readPrivacyAnswerOnce(ctx, client, replies)
	for reread := false; errors.Is(err, nats.ErrMsgNotFound); reread = true {
		listed, listErr := privacyAnswerListed(ctx, client, replies)
		switch {
		case listErr != nil:
			err = listErr
		case !listed:
			return LeaderEntry{Kind: LeaderAbsent}, nil
		case reread:
			err = &UnreadableSubjectError{Stream: privacyAnswerStream, Subject: privacyAnswerSubject}
		default:
			entry, err = readPrivacyAnswerOnce(ctx, client, replies)
		}
	}
	switch {
	case errors.Is(err, nats.ErrStreamNotFound):
		return LeaderEntry{Kind: LeaderAbsent}, nil
	case err != nil:
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: %w", err)
	}
	return entry, nil
}

func readPrivacyAnswerOnce(ctx context.Context, client *Client, replies string) (LeaderEntry, error) {
	answer, err := askPrivacyAnswerStream(ctx, client, replies, "STREAM.MSG.GET", lastStoredMessageRequest{LastFor: privacyAnswerSubject})
	if err != nil {
		return LeaderEntry{}, err
	}
	stored, err := readStoredMessage[fullStoredMessage](privacyAnswerStream, answer.Data)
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

func privacyAnswerListed(ctx context.Context, client *Client, replies string) (bool, error) {
	answer, err := askPrivacyAnswerStream(ctx, client, replies, "STREAM.INFO", map[string]string{"subjects_filter": privacyAnswerSubject})
	if err != nil {
		return false, err
	}
	info, err := readLeaderStreamInfo("info", privacyAnswerStream, answer.Data)
	if err != nil {
		return false, err
	}
	return info.State.Subjects[privacyAnswerSubject] > 0, nil
}

func askPrivacyAnswerStream(ctx context.Context, client *Client, replies, call string, request any) (*nats.Msg, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return askOnOwnReply(ctx, client, replies, &nats.Msg{Subject: jsAPI(call, privacyAnswerStream), Data: data})
}

// WritePrivacyAnswer puts an answer unconditionally when previous is nil, otherwise at exactly that revision.
func WritePrivacyAnswer(ctx context.Context, client *Client, value string, previous *uint64) (uint64, error) {
	put := &nats.Msg{Subject: privacyAnswerSubject, Data: []byte(value)}
	if previous != nil {
		put.Header = nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(*previous, 10)}}
	}
	answer, err := askOnOwnReply(ctx, client, PrivacyAnswerReplyPrefix, put)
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
