package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestHolderClaimsReadOnlyTheCurrentProcessAndStartLifetime(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	recordSlotsReadingHolder(t, st, at(0))
	for _, row := range []struct {
		name        string
		change      string
		ended, owed bool
	}{
		{"the recorded process and queued start", "", true, true},
		{"an earlier writer advanced the generation", "generation = generation + 1", false, false},
		{"an earlier writer replaced the locator at the same generation", "locator = jsonb_set(locator, '{incarnation}', '\"another-process\"')", false, true},
		{"an earlier writer cleared the locator", "locator = null", false, true},
		{"an earlier writer ended the claim's session", "state = 'queued'", true, true},
		{"an earlier writer retired the claim", "state = 'retired'", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			// These rows share one claim and run in order, each overwriting it from the same seed.
			read, _ := putSlotsReadingClaim(t, st, claim.RoleImplementer, supervise.StateWorking, func(c *supervise.Claim) {
				c.Locator = tmuxClaim(c.Token).Locator
				c.ProcessEnded = supervise.EndedProcess{At: at(2), Generation: c.Generation,
					Incarnation: c.Locator.Incarnation, TurnStart: at(1), TurnClosedAt: at(2), TurnEndBefore: at(0)}
				c.StartOwedSince, c.StartOwedGeneration = at(3), c.Generation
			})
			if row.change != "" {
				execAll(t, st, "update claims set "+row.change)
				if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					cs, err := record.NewStore().HolderClaims(ctx, tx, "acme", "ACME")
					if err == nil {
						read = cs[0]
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if (!read.ProcessEndedAt.IsZero()) != row.ended || (!read.StartOwedSince.IsZero()) != row.owed {
				t.Fatalf("HolderClaims = %+v, want ended %v and queued start %v", read, row.ended, row.owed)
			}
			if row.ended && !read.ProcessEndedAt.Equal(at(2)) || row.owed && !read.StartOwedSince.Equal(at(3)) {
				t.Fatalf("HolderClaims moved a source timestamp: %+v", read)
			}
		})
	}
}

func TestAClaimsProcessLifetimeAndQueuedStartRoundTripIndependently(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	c := tmuxClaim("legion-legion-legion-209-implementer")
	c.ProcessEnded = supervise.EndedProcess{At: at(2), Generation: c.Generation,
		Incarnation: c.Locator.Incarnation, TurnStart: at(1), TurnClosedAt: at(2), TurnEndBefore: at(0)}
	c.StartOwedSince, c.StartOwedGeneration = at(3), c.Generation
	for _, stage := range []string{"both facts", "only the queued start", "neither fact"} {
		if stage == "only the queued start" {
			c.ProcessEnded = supervise.EndedProcess{}
		}
		if stage == "neither fact" {
			c.StartOwedSince, c.StartOwedGeneration = time.Time{}, 0
		}
		if err := st.PutClaim(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		got := onlyClaim(t, st)
		if got.ProcessEnded.Generation != c.ProcessEnded.Generation || got.ProcessEnded.Incarnation != c.ProcessEnded.Incarnation ||
			!got.ProcessEnded.At.Equal(c.ProcessEnded.At) || !got.ProcessEnded.TurnStart.Equal(c.ProcessEnded.TurnStart) ||
			!got.ProcessEnded.TurnClosedAt.Equal(c.ProcessEnded.TurnClosedAt) || !got.ProcessEnded.TurnEndBefore.Equal(c.ProcessEnded.TurnEndBefore) ||
			!got.StartOwedSince.Equal(c.StartOwedSince) || got.StartOwedGeneration != c.StartOwedGeneration {
			t.Fatalf("%s: got process end %+v, start %s/%d; want %+v, %s/%d", stage, got.ProcessEnded,
				got.StartOwedSince, got.StartOwedGeneration, c.ProcessEnded, c.StartOwedSince, c.StartOwedGeneration)
		}
	}
}

// claimProcessLifetimeVersion is the migration that adds the claims' process and start columns,
// which the store's read of a claim names.
const claimProcessLifetimeVersion = 20261207224058

// The upgrade knows no historic observation or queue time. The way back drops all eight new
// columns before an earlier writer runs; rolling forward never reuses a process or start fact
// that writer could not have cleared.
func TestTheClaimsProcessLifetimeUpgradeAndWayBackInventNoHistoricTimes(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, claimProcessLifetimeVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, death_charged, last_turn_start, last_turn_end)
		values ('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, '', '', 'working',
		0, 0, 0, 0, true, '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z')`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const columns = `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'claims' and column_name in ('process_ended_at', 'process_ended_generation', 'process_ended_incarnation',
		'process_turn_start', 'process_turn_closed_at', 'process_turn_end_before', 'start_owed_since', 'start_owed_generation')`
	const empty = `select (process_ended_at is null and process_ended_generation = 0 and process_ended_incarnation = ''
		and process_turn_start is null and process_turn_closed_at is null and process_turn_end_before is null
		and start_owed_since is null and start_owed_generation = 0)::text from claims`
	if got := rowsAsText(t, st, empty); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("the upgrade inferred historic facts: %v", got)
	}
	execAll(t, st, `update claims set process_ended_at = now(), process_ended_generation = 1, process_ended_incarnation = 'process-1',
		process_turn_start = now(), process_turn_closed_at = now(), process_turn_end_before = now(), start_owed_since = now(), start_owed_generation = 1`)
	block := wayBackOf(t, claimProcessLifetimeVersion, "the release that records process and start lifetimes")
	for _, run := range []string{"first", "second"} {
		execAll(t, st, block)
		if got := rowsAsText(t, st, columns); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("the %s way back left lifetime columns: %v", run, got)
		}
	}
	// An earlier writer can still update the old row after the way back.
	execAll(t, st, `update claims set generation = 2, state = 'launching'`)
	if applied, err := st.Migrate(t.Context()); err != nil || applied != 1 {
		t.Fatalf("roll forward applied %d migrations, %v, want this one alone", applied, err)
	}
	if got := rowsAsText(t, st, empty); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("the roll forward reused historic facts: %v", got)
	}
	if got := rowsAsText(t, st, `select generation::text || ' ' || state from claims`); !reflect.DeepEqual(got, []string{"2 launching"}) {
		t.Fatalf("the way back or roll forward changed the earlier writer's claim: %v", got)
	}
}
