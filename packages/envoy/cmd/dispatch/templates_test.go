package main

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// restoreTemplate is the template TestKeywordVersionsRestoreWritesEachWholeVectorBack clones:
// project ACME, the short specs that hold each kind of version the pass and the restore handle,
// and a comment, a message and an ask (textversionstest.WriteVersionKinds), and the fill of their
// events with every row whole. The fill is textversions.FillToHorizon, the exported fill, since
// textversions' fill that does not rest between its batches is unexported: it rests after each
// batch as long as the batch ran, a few tens of milliseconds on the short specs, which every run
// of the binary pays. The rows it writes are the same. TestMain names it (storetest.MainEager), so
// the binary writes it once, before the tests.
var restoreTemplate = storetest.Filled{Key: "the restore test's short specs of each version kind", Fill: fillRestoreTemplate}

// restoreKinds is what restoreTemplate's Fill wrote: the writer's answer for the short specs. The
// Fill sets it, once: storetest runs a Filled's Fill once per test binary, before m.Run under
// MainEager, and otherwise inside the sync.Once that each OpenFilled of the template waits on, so a
// test that reads it after its OpenFilled of the template reads what the Fill set. No test changes
// it.
var restoreKinds textversionstest.VersionKinds

// fillRestoreTemplate is restoreTemplate's Fill. Its writers fail through a templateFailer
// (writeTemplate), and take no connection they do not give back: textversionstest's writers run
// each statement on database's pool and each transaction through textversionstest.Commit, which
// rolls it back on every way out, its failer's panic included. The broker and the horizon hold no
// connection of their own between their reads, so there is nothing to close. It keeps what the
// writer answered in restoreKinds once the fill has returned.
func fillRestoreTemplate(ctx context.Context, database *store.Store) error {
	var kinds textversionstest.VersionKinds
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		kinds = textversionstest.WriteVersionKinds(t, database, events.NewBroker())
	}); err != nil {
		return fmt.Errorf("write the versions of each kind: %w", err)
	}
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	restoreKinds = kinds
	return nil
}

// writeTemplate runs write, a template's writes of its fixture, through a templateFailer on ctx,
// and answers the error that failer's Fatalf panicked with, nil where write returned. Any other
// panic goes on.
func writeTemplate(ctx context.Context, write func(t textversionstest.Failer)) (err error) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		failure, ok := recovered.(templateFailure)
		if !ok {
			panic(recovered)
		}
		err = failure.err
	}()
	write(templateFailer{ctx: ctx})
	return nil
}

// templateFailer is the textversionstest.Failer a template's Fill writes its fixture through, since
// a Fill has a context and a store and no test: its Context is the Fill's, and its Fatalf panics
// with a templateFailure, which writeTemplate recovers and answers as the Fill's error, so the
// write stops at its first failure as a test's Fatalf stops it.
type templateFailer struct{ ctx context.Context }

func (templateFailer) Helper() {}

func (f templateFailer) Context() context.Context { return f.ctx }

func (templateFailer) Fatalf(format string, args ...any) {
	panic(templateFailure{err: fmt.Errorf(format, args...)})
}

// templateFailure is the panic of templateFailer's Fatalf.
type templateFailure struct{ err error }
