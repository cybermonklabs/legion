package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The seed creates named meaning-vector partitions before writing vectors. A server's first
// partition pass therefore moves no seeded vectors and queues no owner repairs.
func TestSeedPlacesMeaningVectorsBeforeTheFirstAttach(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := seed(ctx, database, newSizes(minScale), io.Discard); err != nil {
		t.Fatal(err)
	}
	var sources, copies, defaults int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from embeddings where embedding is not null),
		(select count(*) from meaning_vectors),
		(select count(*) from meaning_vectors_default)`).Scan(&sources, &copies, &defaults); err != nil {
		t.Fatal(err)
	}
	if sources == 0 || copies != sources || defaults != 0 {
		t.Fatalf("after seed: sources=%d copies=%d in default=%d, want matching nonzero sources and copies, none in default", sources, copies, defaults)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("the first partition pass queued %d owner repairs, want 0", queued)
	}
}

// A database migrated by an earlier release has no meaning-vector table. The same seed path must
// still work there, as it does when the command is run with --no-migrate.
func TestSeedSkipsMeaningPartitionsOnAnOlderSchema(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, name := range []string{
		"20261212052526_meaning_vectors_asks",
		"20261212052525_meaning_vectors_messages",
		"20261212052524_meaning_vectors_comments",
		"20261212052523_meaning_vectors_artifacts",
		"20261212052522_meaning_vectors_issues",
		"20261212052521_meaning_vectors_embeddings",
		"20261212052520_meaning_vectors",
	} {
		sql, err := fs.ReadFile(store.Migrations(), "migrations/"+name+".down.sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("roll back %s: %v", name, err)
		}
	}
	var absent bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors') is null`).Scan(&absent); err != nil || !absent {
		t.Fatalf("older schema has no meaning_vectors: %t (%v)", absent, err)
	}
	if _, err := seed(ctx, database, newSizes(minScale), io.Discard); err != nil {
		t.Fatal(err)
	}
	var sources int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where embedding is not null`).Scan(&sources); err != nil || sources == 0 {
		t.Fatalf("older schema has %d embedded sources (%v), want some", sources, err)
	}
}

// beforeRowSecurity is the newest migration before the first row-security migration,
// 20261216193500: a database migrated through it has meaning_vectors, but lacks dispatch_rule_em
// and the other functions that the policies a partition's attach gives the new table call.
const beforeRowSecurity = 20261216090829

// attachLockKey is the advisory lock every attach of a meaning-vector partition takes first
// (store's meaningVectorsPartitionAttachLockKey).
const attachLockKey int64 = 0x4d56454350415254

// dispatch-seed --no-migrate fails, naming the project and the cause, at a meaning-vector partition
// it cannot attach, where the server's own pass logs that project and goes on: the seed would go
// on to write that project's vectors into the default partition, which the step exists to prevent.
// On a database migrated before row security the attach fails, since its policies call a function
// that schema lacks; where another process holds the attach lock, the attach skips the project.
func TestSeedFailsOnAMeaningVectorPartitionItCannotAttach(t *testing.T) {
	t.Parallel()
	seedWithoutMigrating := func(t *testing.T, database *store.Store) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"--database-url", databaseURLOf(t, database),
			"--scale", fmt.Sprint(minScale), "--no-migrate"}, &stdout, &stderr)
		return code, stderr.String()
	}
	t.Run("a schema before row security", func(t *testing.T) {
		t.Parallel()
		key := fmt.Sprintf("this tree's runner through %d (before row security)", beforeRowSecurity)
		database := storetest.OpenFrom(t, key, func(databaseURL string) error {
			ctx := context.Background()
			migrated, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			defer migrated.Pool.Close()
			return migrated.MigrateThrough(ctx, beforeRowSecurity)
		})
		code, stderr := seedWithoutMigrating(t, database)
		if code != 1 {
			t.Fatalf("dispatch-seed --no-migrate through %d exited %d, want 1; stderr %q", beforeRowSecurity, code, stderr)
		}
		if want := "dispatch-seed: meaning vector partitions: attach the meaning vector partition of project "; !strings.HasPrefix(stderr, want) {
			t.Fatalf("stderr %q, want it to begin %q", stderr, want)
		}
		// The attach's first policy is for dispatch_app and calls dispatch_rule_em. Postgres
		// resolves a policy's roles before its expression, so on a cluster where no row-security
		// migration has made dispatch_app, the missing role is the cause.
		if !strings.Contains(stderr, "dispatch_rule_em") && !strings.Contains(stderr, `role "dispatch_app" does not exist`) {
			t.Fatalf("stderr %q names neither dispatch_rule_em nor the role dispatch_app as the cause", stderr)
		}
	})
	t.Run("the attach lock held by another process", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		holder, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Release()
		if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, attachLockKey); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, attachLockKey); err != nil {
				t.Error(err)
			}
		}()
		code, stderr := seedWithoutMigrating(t, database)
		if code != 1 {
			t.Fatalf("dispatch-seed --no-migrate with the attach lock held exited %d, want 1; stderr %q", code, stderr)
		}
		if want := "dispatch-seed: meaning vector partitions: projects "; !strings.HasPrefix(stderr, want) ||
			!strings.Contains(stderr, "have no meaning vector partition after the attach pass") {
			t.Fatalf("stderr %q, want it to begin %q and say the projects have no partition after the attach pass", stderr, want)
		}
	})
}
