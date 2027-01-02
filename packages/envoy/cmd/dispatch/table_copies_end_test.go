//go:build basebuild || twobuild

package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// endTableCopies has the copies that this build's migrations wait for end, as they do in production while the release
// before serves: the job of each copy runs over what that release wrote, until its comparison finds both places equal.
// It changes nothing on a database that has passed those migrations, or that no release with the copies has migrated.
func endTableCopies(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	var waits bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.table_copies') is not null
		and not exists (select from schema_migrations where version = $1)`, storetest.CopiesEndedMigration).Scan(&waits); err != nil {
		t.Fatalf("read whether the migrations that wait for the copies are still to run: %v", err)
	}
	if !waits {
		return
	}
	quiet := slog.New(slog.DiscardHandler)
	alone := func(context.Context, store.Queryer) (bool, error) { return true, nil }
	for _, copied := range []struct {
		name, stage string
		copier      store.TableCopier
	}{
		{refs.TextLinksCopy, "both-ways", refs.NewTextLinks(quiet)},
		{refs.TextEditionsCopy, "edition-numbers", &refs.TextEditions{}},
	} {
		job := database.NewTableCopyJob(copied.name, copied.copier, quiet, clock.Real(), 10*time.Millisecond).CompareAnewOnceAlone(copied.stage, alone)
		testwait.Until(t, "the comparison of "+copied.name+" to find both places equal", func() (string, bool) {
			for {
				more, err := job.Step(ctx)
				if err != nil && !errors.Is(err, store.ErrTableCopyHeld) {
					t.Fatalf("take a step of the copy %s: %v", copied.name, err)
				}
				var equal bool
				var state string
				if err := database.Pool.QueryRow(ctx, `
					select compared_at is not null and coalesce(place ->> 'stage' = $2, false), concat_ws(' ', place, counts, (
						select string_agg(concat_ws(' ', kind, id, why, detail), ', ') from table_copy_open o where o.copy = c.copy))
					from table_copies c where copy = $1`, copied.name, copied.stage).Scan(&equal, &state); err != nil {
					t.Fatalf("read the copy %s: %v", copied.name, err)
				}
				if equal || err != nil || !more {
					return state, equal
				}
			}
		})
	}
}
