package bus

import (
	"context"
	"errors"
	"fmt"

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
// the stored answer. Whoever sees an address can answer on it first, also with a direct get, whose reply no publish right
// holds back, so no user that a session shares subscribes there.
const PrivacyAnswerReplyPrefix = "_INBOX_envoy._privacy_answer."

const (
	privacyAnswerStream  = "KV_" + PrivacyAnswerBucket
	privacyAnswerSubject = "$KV." + PrivacyAnswerBucket + "." + PrivacyAnswerKey
)

// ReadPrivacyAnswer reads the existing answer from the bucket's leader without creating storage. LeaderAbsent means that
// there is no bucket, or that the leader lists no answer in it: one that it lists and cannot read is an error.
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
	entry, err := privacyAnswer(replies).read(ctx, client)
	switch {
	case errors.Is(err, nats.ErrStreamNotFound):
		return LeaderEntry{Kind: LeaderAbsent}, nil
	case err != nil:
		return LeaderEntry{}, fmt.Errorf("read the stored privacy answer: %w", err)
	}
	return entry, nil
}

// WritePrivacyAnswer puts an answer unconditionally when previous is nil, otherwise at exactly that revision.
func WritePrivacyAnswer(ctx context.Context, client *Client, value string, previous *uint64) (uint64, error) {
	revision, err := privacyAnswer(repliesUnder(PrivacyAnswerReplyPrefix)).write(ctx, client, []byte(value), previous)
	if err != nil {
		return 0, fmt.Errorf("write the privacy answer: %w", err)
	}
	return revision, nil
}

func privacyAnswer(replies replyPrefix) leaderKey {
	return leaderKey{stream: privacyAnswerStream, subject: privacyAnswerSubject, replies: replies}
}
