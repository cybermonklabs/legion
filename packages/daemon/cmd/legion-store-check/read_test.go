package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestAReadThatCannotBeginStopsTheReads(t *testing.T) {
	t.Parallel()
	ctx := pg.Track(t.Context(), pg.ClassBoot)
	st, err := store.Open(ctx, scratchServer(t).dsn)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	r := &reader{ctx: ctx, st: st, found: &readFindings{refused: map[word]*refusedRead{}}, names: &names{}}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		r.all("", []txRead{{"a read", func(context.Context, pgx.Tx) error { return nil }}})
	}()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the reads never end")
	}
	if stopped := r.found.stopped(); stopped == nil || !serverFault(stopped) || r.names.cause(stopped) != "a read could not begin" {
		t.Errorf("the reads stopped with %v; want a fault of the server that says that a read could not begin", stopped)
	}
}
