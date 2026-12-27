// Package envoybustest sets up hub state that a Dispatch test needs, without handing out a client.
package envoybustest

import (
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// SeedOwedMergeState opens the merge-state bucket on urls and records one pull request that owes a read.
func SeedOwedMergeState(tb testing.TB, urls []string, owner, repo, number string) {
	tb.Helper()
	client, err := bus.Connect(urls)
	if err != nil {
		tb.Fatalf("connect for the merge-state seed: %v", err)
	}
	defer client.Close()
	if err := mergestate.Open(tb.Context(), client, 1); err != nil {
		tb.Fatalf("open the merge-state bucket: %v", err)
	}
	owed := mergestate.Record{PullRequest: mergestate.PullRequest{Owner: owner, Repo: repo, Number: number}, Owed: true, OwedSeq: 1}
	value, err := json.Marshal(owed)
	if err != nil {
		tb.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: client, Log: slog.New(slog.DiscardHandler)}
	if _, err := bucket.Create(mergestate.Key(owed.PullRequest), value); err != nil {
		tb.Fatalf("store the record that owes a read: %v", err)
	}
}
