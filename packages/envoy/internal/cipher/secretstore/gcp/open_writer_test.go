package gcp_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
)

func openWriter(tb testing.TB, o gcp.Options) (secretstore.Writer, error) {
	tb.Helper()
	return openWriterWithin(tb, o, 0)
}

func openWriterWithin(tb testing.TB, o gcp.Options, deadline secretstore.CallDeadline) (secretstore.Writer, error) {
	tb.Helper()
	w, err := gcp.Backend{}.OpenWriter(context.Background(), gcptest.Settings(), secretstore.WriterOptions{Run: gcptest.Run, CallDeadline: deadline, Stores: []secretstore.StoreOptions{o}})
	if err != nil {
		return nil, err
	}
	tb.Cleanup(func() { _ = w.Close() })
	return w, nil
}

func create(tb testing.TB, w secretstore.Writer, id, value string, tags map[string]string) {
	tb.Helper()
	ctx := context.Background()
	c := w.PrepareCreate(id, tags)
	if _, err := c.Begin(ctx); err != nil {
		tb.Fatalf("create %s: Begin: %v", id, err)
	}
	if err := c.Store(ctx, value); err != nil {
		tb.Fatalf("create %s: Store: %v", id, err)
	}
}
