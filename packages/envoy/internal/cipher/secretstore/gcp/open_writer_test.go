package gcp_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// openWriter opens the GCP writer as the agent-secrets CLI opens it (gcp.Backend.OpenWriter): on
// gcptest.Settings, with o as its options and gcptest.Run as the runner of every gcloud it starts. It answers the
// writer, or the refusal that stopped the open, the settings' or the sign-in's. A writer it opens
// is closed when tb ends.
func openWriter(tb testing.TB, o gcp.Options) (secretstore.Writer, error) {
	tb.Helper()
	return openWriterWithin(tb, o, 0)
}

// openWriterWithin is openWriter with deadline the bound on each store call (zero: the default).
func openWriterWithin(tb testing.TB, o gcp.Options, deadline secretstore.CallDeadline) (secretstore.Writer, error) {
	tb.Helper()
	w, err := gcp.Backend{}.OpenWriter(context.Background(), gcptest.Settings(), secretstore.WriterOptions{Run: gcptest.Run, CallDeadline: deadline, Stores: []secretstore.StoreOptions{o}})
	if err != nil {
		return nil, err
	}
	tb.Cleanup(func() { _ = w.Close() })
	return w, nil
}

// create makes the secret id, tagged tags and holding value, through w as a secret form's create
// makes it: PrepareCreate, then Begin, which makes the secret empty, then Store, which adds the
// value. It fails tb where Begin or Store fails.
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
