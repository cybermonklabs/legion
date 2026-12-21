package main

import (
	"cmp"
	"context"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// daemonsFirstLines is the logger of the three lines c-daemons-first reads from this process's
// stderr: a statement the storage guard refused (store.WithGuardLog), a change of a Legion daemon's
// declared contract (api.Deps.DeclarationLog) and a document's first widened content
// (docs.Deps.LandingLog). Each is one JSON object, as the native receipts are
// (githubrate.NewReceiptStream's logger), so the deployment's logging takes it into the entry's
// jsonPayload, whose schema field the reading filters on; the default logger is a text one
// (prepareStartup), and every other line keeps it.
var daemonsFirstLines = slog.New(slog.NewJSONHandler(os.Stderr, nil))

// openStore opens the database databaseURL names (store.Open) as every store of this binary is
// opened, the server's and each subcommand's. Its connections declare the block schema version
// this build reads and writes (store.WithSchemaVersion of pmdoc.SchemaVersion, read before the
// caller installs the store's block schema, which never raises it), so the storage guard (migration
// 20261221193000_document_storage_guard) takes this build's writes to a document whose read floor
// is at or below that version and refuses a write of a build below it. Each statement the guard
// refuses writes one line to daemonsFirstLines, naming this build (store.WithGuardLog,
// storeRevision). opts are the caller's own.
func openStore(ctx context.Context, databaseURL string, opts ...store.OpenOption) (*store.Store, error) {
	return store.Open(ctx, databaseURL, append([]store.OpenOption{
		store.WithSchemaVersion(pmdoc.SchemaVersion()),
		store.WithGuardLog(daemonsFirstLines, storeRevision()),
	}, opts...)...)
}

// storeRevision is the build a guard refusal's line names: the commit the image build stamped
// (buildCommit), or what buildversion answers for any other build.
func storeRevision() string {
	return cmp.Or(buildCommit, buildversion.String())
}
