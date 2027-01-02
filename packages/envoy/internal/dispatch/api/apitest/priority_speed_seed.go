//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var SpeedCountedTables = speedcorpus.CountedTables

func HoldSpeedCorpusStill(t *testing.T, database *store.Store) {
	t.Helper()
	if err := speedcorpus.HoldStill(context.Background(), database); err != nil {
		t.Fatal(err)
	}
}

func SettleSpeedCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	vacuums, err := speedcorpus.Settle(context.Background(), database, testwait.InHelper)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the tables the counts read settled after %d vacuums", vacuums)
}

func SpeedHeapFetches(t *testing.T, database *store.Store, relation string) (string, float64) {
	t.Helper()
	scan, fetches, err := speedcorpus.HeapFetches(context.Background(), database, relation)
	if err != nil {
		t.Fatal(err)
	}
	return scan, fetches
}
