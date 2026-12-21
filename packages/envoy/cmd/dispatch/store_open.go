package main

import (
	"cmp"
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// openStore opens the database databaseURL names (store.Open) as every store of this binary is
// opened, the server's and each subcommand's. Its connections declare the block schema version
// this build reads and writes (store.WithSchemaVersion of pmdoc.SchemaVersion, read before the
// caller installs the store's block schema, which never raises it), so the storage guard (migration
// 20261221193000_document_storage_guard) takes this build's writes to a document whose read floor
// is at or below that version and refuses a write of a build below it. Each statement the guard
// refuses writes one line to the default logger, naming this build (store.WithGuardLog,
// storeRevision). opts are the caller's own.
func openStore(ctx context.Context, databaseURL string, opts ...store.OpenOption) (*store.Store, error) {
	return store.Open(ctx, databaseURL, append([]store.OpenOption{
		store.WithSchemaVersion(pmdoc.SchemaVersion()),
		store.WithGuardLog(slog.Default(), storeRevision()),
	}, opts...)...)
}

// storeRevision is the build a guard refusal's line names: the commit the image build stamped
// (buildCommit), or what buildversion answers for any other build.
func storeRevision() string {
	return cmp.Or(buildCommit, buildversion.String())
}
