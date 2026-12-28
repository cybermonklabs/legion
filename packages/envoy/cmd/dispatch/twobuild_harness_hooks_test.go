//go:build testhooks

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const firstRolloutBuildVariable = "DISPATCH_FIRST_ROLLOUT_BUILD"

const firstRolloutRelease = "edb69e0d7588ec037847182e74a04a343a0664c9"

const rankFirstBuildVariable = "DISPATCH_RANK_FIRST_BUILD"

const rankFirstRelease = "4cf2bd80d2bb68ead8850588867fa1cc707a0461"

func openFirstRolloutBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, firstRolloutBuildVariable, firstRolloutRelease, "first-rollout", "firstRolloutRelease")
}

func openRankFirstBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, rankFirstBuildVariable, rankFirstRelease, "rank-first", "rankFirstRelease")
}

func registeredOwnerLockProtocol(t *testing.T, database *store.Store, process *dispatchProcess, name string) int {
	t.Helper()
	registered := testwait.Until(t, "the "+name+" to register its server process", func() (withOutput[[]int], bool) {
		rows, err := database.Pool.Query(context.Background(), `select owner_lock_protocol from server_processes`)
		if err != nil {
			t.Fatalf("read the registered server processes: %v", err)
		}
		protocols, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatalf("read the registered server processes: %v", err)
		}
		if len(protocols) > 1 {
			t.Fatalf("the registry holds %d server processes, at owner lock protocols %v, where the %s's should be its only one",
				len(protocols), protocols, name)
		}
		one := len(protocols) == 1
		if !one {
			select {
			case <-process.Exited:
				t.Fatalf("the %s exited before it registered:\n%s", name, process.Output.String())
			default:
			}
		}
		return readWith(protocols, process.Output), one
	})
	return registered.read[0]
}
