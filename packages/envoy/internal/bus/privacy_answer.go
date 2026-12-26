package bus

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

const (
	PrivacyAnswerBucket     = topology.PrivacyAnswerBucket
	PrivacyAnswerKey        = "answer"
	PrivacyAnswerOpen       = "open"
	PrivacyAnswerRestricted = "restricted"
)

// ReadPrivacyAnswer reads the existing answer from the bucket's leader without creating storage.
func ReadPrivacyAnswer(ctx context.Context, client *Client) (LeaderEntry, error) {
	if client == nil || client.Connection() == nil || client.JS() == nil {
		return LeaderEntry{}, ErrReconnecting
	}
	return RequestOnConnectionWithoutWait(ctx, client, func(ctx context.Context) (LeaderEntry, error) {
		kv, err := OpenKeyValue(ctx, client.Connection(), client.JS(), PrivacyAnswerBucket)
		if errors.Is(err, nats.ErrBucketNotFound) || errors.Is(err, nats.ErrStreamNotFound) {
			return LeaderEntry{Kind: LeaderAbsent}, nil
		}
		if err != nil {
			return LeaderEntry{}, err
		}
		return kv.ReadFromLeader(ctx, PrivacyAnswerKey)
	})
}

// WritePrivacyAnswer puts an answer unconditionally when previous is nil, otherwise at exactly that revision.
func WritePrivacyAnswer(ctx context.Context, client *Client, value string, previous *uint64) (uint64, error) {
	if client == nil || client.Connection() == nil || client.JS() == nil {
		return 0, ErrReconnecting
	}
	return RequestOnConnectionWithoutWait(ctx, client, func(ctx context.Context) (uint64, error) {
		kv, err := OpenKeyValue(ctx, client.Connection(), client.JS(), PrivacyAnswerBucket)
		if err != nil {
			return 0, err
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		return refusedBy(client, []string{"$KV." + PrivacyAnswerBucket + "." + PrivacyAnswerKey}, func() (uint64, error) {
			if previous == nil {
				return kv.PutWithin(ctx, PrivacyAnswerKey, []byte(value))
			}
			return kv.UpdateWithin(ctx, PrivacyAnswerKey, []byte(value), *previous)
		})
	})
}
