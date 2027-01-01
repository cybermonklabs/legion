package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func readmitRoot(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	leaveAs(t, pool, engine, key, "done")
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		issue.Generation++
		issue.Hold, issue.LingerUntil = nil, nil
		issue.Status, issue.DispatchStatus = "todo", "todo"
		if _, err := recordtest.SeedAt(ctx, tx, engine.store, issue, phase.Admitted); err != nil {
			return err
		}
		return engine.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation-1, stepClock)
	})
}

func gateRows(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), "select count(*) from design_gates where issue = $1", key).Scan(&rows); err != nil {
		t.Fatalf("read the gates of %s: %v", key, err)
	}
	return rows
}

func TestARootArchitectsRequestIsJudgedOnTheRecordItsFactReads(t *testing.T) {
	t.Parallel()
	for _, request := range []struct {
		name  string
		fact  func(by claim.Token, read record.Issue) intake.Fact
		acted func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) bool
	}{
		{"close_root", func(by claim.Token, read record.Issue) intake.Fact {
			return intake.CloseRoot{Issue: read.Key, Reason: "a person decided no change", By: by, Generation: read.Generation}
		}, func(t *testing.T, pool *pgxpool.Pool, _ *Engine, key string) bool {
			writes := statusWrites(t, pool, key)
			return len(writes) == 1 && writes[0].Kind == record.CloseStatusRow
		}},
		{"register_gate", func(by claim.Token, read record.Issue) intake.Fact {
			return intake.GateRegistered{Issue: read.Key, ArtifactID: "spec-208", Version: 1, DispatchVersion: 1, By: by, Generation: read.Generation}
		}, func(t *testing.T, pool *pgxpool.Pool, _ *Engine, key string) bool {
			return gateRows(t, pool, key) == 1
		}},
	} {
		for _, readmitted := range []bool{false, true} {
			name := request.name + ": control: the request of the run its route read"
			if readmitted {
				name = request.name + ": the root left and was admitted again at its next generation before the fact"
			}
			t.Run(name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				read := stepRoot(t, pool, phase.Admitted)
				fact := request.fact(claim.Token(treeRoleToken(t, read.Key, claim.RoleArchitect)), read)
				if readmitted {
					readmitRoot(t, pool, engine, read.Key)
				}
				before, gates := standingOf(t, pool, engine, read.Key, false), gateRows(t, pool, read.Key)
				result := applyFacts(t, pool, engine)("request", fact)
				if !readmitted {
					if result.Refusal != nil || !request.acted(t, pool, engine, read.Key) {
						t.Fatalf("the %s = %+v, want it to act", request.name, result.Refusal)
					}
					return
				}
				want := fact.(intake.ArchitectRequest).StaleGeneration(read.Generation + 1)
				if !reflect.DeepEqual(result.Refusal, want) || !result.Unspent {
					t.Fatalf("the %s = %+v (unspent %v), want the refusal %+v, unspent", request.name, result.Refusal, result.Unspent, want)
				}
				if now := standingOf(t, pool, engine, read.Key, false); !reflect.DeepEqual(now, before) || gateRows(t, pool, read.Key) != gates {
					t.Fatalf("the refused %s changed %s:\n before %+v (gates %d)\n after  %+v (gates %d)", request.name, read.Key, before, gates, now, gateRows(t, pool, read.Key))
				}
			})
		}
	}
}
