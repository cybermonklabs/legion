package envoybus

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestMergeStateQueriesRefuseNumbersBeforeCallingGitHub(t *testing.T) {
	t.Parallel()
	called := 0
	type marker struct{}
	ctx := context.WithValue(context.Background(), marker{}, "same context")
	query := func(received context.Context, owner, repo, body string) ([]byte, error) {
		called++
		require.Equal(t, "same context", received.Value(marker{}))
		require.Equal(t, "acme", owner)
		require.Equal(t, "repo", repo)
		require.Contains(t, body, "p7: pullRequest(number: 7)")
		return []byte(`{"data":{"repository":{"p7":{"number":7,"state":"OPEN","headRefOid":"head","baseRefName":"main","mergeable":"CONFLICTING"}}}}`), nil
	}
	for _, numbers := range [][]string{nil, {"0"}, {"01"}, {"2147483648"}, {"1 }"}, {"1", "2", "3", "4", "5", "6"}} {
		_, err := ReadMergeStates(ctx, "acme", "repo", numbers, query)
		require.Error(t, err)
	}
	require.Zero(t, called)
	read, err := ReadMergeStates(ctx, "acme", "repo", []string{"7"}, query)
	require.NoError(t, err)
	require.Equal(t, "head", read["7"].Head)
	require.Equal(t, "acme", read["7"].Owner)
	require.Equal(t, 1, called)
	refused := errors.New("GitHub refused")
	_, err = ReadMergeStates(ctx, "acme", "repo", []string{"7"}, func(context.Context, string, string, string) ([]byte, error) { return nil, refused })
	require.ErrorIs(t, err, refused)
}

func TestMergeStateReaderUsesThePublisherAndKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	_, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.MergeStateBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	bound := &mergestate.Bound{Client: publisher.client, Log: slog.Default()}
	for _, number := range []string{"7", "8"} {
		record := mergestate.Record{PullRequest: mergestate.PullRequest{Owner: "acme", Repo: "repo", Number: number}, Owed: true, OwedSeq: 1}
		value, err := json.Marshal(record)
		require.NoError(t, err)
		_, err = bound.Create(mergestate.Key(record.PullRequest), value)
		require.NoError(t, err)
	}
	calls := 0
	reader := publisher.MergeStateReader(slog.Default(), MergeStateCallbacks{Query: func(ctx context.Context, owner, repo, query string) ([]byte, error) {
		calls++
		require.Contains(t, query, "p7: pullRequest(number: 7)")
		require.Contains(t, query, "p8: pullRequest(number: 8)")
		return []byte(`{"data":{"repository":{"p7":{"number":7,"state":"OPEN","headRefOid":"head","baseRefName":"main","mergeable":"MERGEABLE"},"p8":{"number":8,"state":"OPEN","headRefOid":"head","baseRefName":"main","mergeable":"MERGEABLE"}}}}`), nil
	}})
	before := time.Now()
	next := reader.Pass(testwait.Context(t))
	require.Equal(t, 1, calls)
	require.WithinDuration(t, before.Add(MergeStatePassInterval), next, time.Second)
	reader.Pass(testwait.Context(t))
	require.Equal(t, 1, calls)
	publisher.client.Close()
	reader.Pass(testwait.Context(t))
	require.Equal(t, 1, calls)
}
