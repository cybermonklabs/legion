//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func WriteAgentReply(t *testing.T, into core.QueryerForTest, parent, kind, id string, at time.Time) string {
	t.Helper()
	var written string
	if err := into.QueryRow(context.Background(), apitest.WriteAgentReplyInsert,
		parent, kind, id, at.UTC().Format(time.RFC3339Nano)).Scan(&written); err != nil {
		t.Fatalf("write a %s reply under %s: %v", kind, parent, err)
	}
	return written
}

func DatabaseNow(t *testing.T, into core.QueryerForTest) time.Time {
	t.Helper()
	var at time.Time
	if err := into.QueryRow(store.WithSystemWork(context.Background()), `select now()`).Scan(&at); err != nil {
		t.Fatalf("read the transaction's own now(): %v", err)
	}
	return at
}
