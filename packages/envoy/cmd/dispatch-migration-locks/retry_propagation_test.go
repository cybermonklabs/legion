package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestRetryPropagationAssociatesOnlyAnEscapingObservedRequest(t *testing.T) {
	t.Parallel()
	const name = "propagation.up.sql"
	base := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	relation := relationInfo{OID: 17000, Name: "things", Schema: "public", Relname: "things", Kind: "r"}
	request := func(mode string, bound time.Duration, escapes bool) pgmigrate.StatementLock {
		statement := statementOf(mode, "things", mode, bound)
		statement.Requests[0].TimeoutEscapes = escapes
		return statement
	}
	read := func() pgmigrate.StatementLock { return request("AccessShareLock", 100*time.Millisecond, true) }
	write := func() pgmigrate.StatementLock { return request("RowExclusiveLock", 300*time.Millisecond, true) }
	caught := func() pgmigrate.StatementLock { return request("AccessShareLock", 100*time.Millisecond, false) }
	for _, tc := range []struct {
		name       string
		statements []pgmigrate.StatementLock
		modes      []string
		known      bool
		bound      time.Duration
	}{
		{"ordinary_unreachable_write", []pgmigrate.StatementLock{read(), write()}, []string{"AccessShareLock"}, true, 100 * time.Millisecond},
		{"caught_fresh_raise", []pgmigrate.StatementLock{caught()}, []string{"AccessShareLock"}, false, 0},
		{"caught_early_observed_later", []pgmigrate.StatementLock{caught(), write()}, []string{"AccessShareLock", "RowExclusiveLock"}, true, 300 * time.Millisecond},
		{"caught_early_unsampled_later", []pgmigrate.StatementLock{caught(), write()}, []string{"AccessShareLock"}, false, 0},
		{"same_shape_different_bounds", []pgmigrate.StatementLock{read(), request("AccessShareLock", 300*time.Millisecond, true)}, []string{"AccessShareLock"}, false, 0},
		{"same_shape_unproved", []pgmigrate.StatementLock{read(), caught()}, []string{"AccessShareLock"}, false, 0},
		{"two_transparent_observations", []pgmigrate.StatementLock{read(), write()}, []string{"AccessShareLock", "RowExclusiveLock"}, false, 0},
		{"unexplained_observation", []pgmigrate.StatementLock{read()}, []string{"ShareLock", "AccessShareLock"}, false, 0},
		{"zero_bound", []pgmigrate.StatementLock{request("AccessShareLock", 0, true)}, []string{"AccessShareLock"}, false, 0},
		{"missing_metadata", []pgmigrate.StatementLock{{Requests: []pgmigrate.RelationLockRequest{{Relation: "things", Mode: "AccessShareLock", Timeout: pgmigrate.EffectiveLockTimeout{Known: true, Duration: 100 * time.Millisecond}}}}}, []string{"AccessShareLock"}, false, 0},
		{"unknown_bound_candidate", []pgmigrate.StatementLock{read(), {Requests: []pgmigrate.RelationLockRequest{{Relation: "things", Mode: "AccessShareLock", TimeoutEscapes: true}}}}, []string{"AccessShareLock"}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			migration := &target{Migration: pgmigrate.Migration{Name: name}, Statements: tc.statements,
				Catalog: catalog{byOID: map[uint32]relationInfo{relation.OID: relation}, byName: map[string]relationInfo{relation.Name: relation}}}
			child := childRun{Attempts: []childAttempt{{At: base.Add(time.Second), Key: "migration", Name: name, Attempt: 1, Phase: phaseSQL, LockTimeout: "5s"}}}
			var waits []retryContention
			for i, mode := range tc.modes {
				waits = append(waits, retryContention{At: base.Add(time.Duration(i+1) * 100 * time.Millisecond), End: base.Add(time.Duration(i+1)*100*time.Millisecond + time.Millisecond),
					PID: 70, Transaction: "7/1", Holder: 80, Relation: relation.OID, LockType: "relation", Mode: mode})
			}
			for _, observations := range [][]retryContention{waits, reversedContention(waits)} {
				e := readRetry(migration, runOptions{Relation: relation, Holders: []string{holdAccessExclusive}}, child)
				e.attachContention(migration, observations, []uint32{80})
				if len(e.Bounds) != 1 || e.Bounds[0].Known != tc.known || tc.known && e.Bounds[0].Bound != tc.bound {
					t.Fatalf("observed %v: bounds = %+v, want known=%t bound=%s", tc.modes, e.Bounds, tc.known, tc.bound)
				}
				if e.boundsKnown() != tc.known || len(e.Contention) != len(tc.modes) {
					t.Fatalf("association lost observations or credited an unproved request: %+v", e)
				}
			}
		})
	}
}

func reversedContention(waits []retryContention) []retryContention {
	result := slices.Clone(waits)
	slices.Reverse(result)
	return result
}

func TestRetryPropagationRetainsEveryDistinctObservedShape(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	attempts := []childAttempt{{At: base.Add(time.Second), Attempt: 1}}
	wait := retryContention{At: base.Add(time.Millisecond), End: base.Add(2 * time.Millisecond), PID: 70, Transaction: "7/1", Holder: 80, Relation: 17000, LockType: "relation", Mode: "AccessShareLock"}
	other := wait
	other.Mode = "RowExclusiveLock"
	duplicate := wait
	duplicate.Holder = 81
	got := contentionAttempts(attempts, []retryContention{wait, other, duplicate}, []uint32{80, 81})
	if len(got) != 2 || !slices.ContainsFunc(got, func(candidate attemptContention) bool { return candidate.Mode == "AccessShareLock" }) ||
		!slices.ContainsFunc(got, func(candidate attemptContention) bool { return candidate.Mode == "RowExclusiveLock" }) {
		t.Fatalf("distinct observed shapes = %+v", got)
	}
}

func TestRetryPropagationKeepsDistinctAttemptAndHolderRequirements(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	attempts := []childAttempt{{At: base.Add(time.Second), Attempt: 1}, {At: base.Add(2 * time.Second), Attempt: 2}}
	waits := []retryContention{
		{At: base.Add(time.Millisecond), End: base.Add(2 * time.Millisecond), PID: 70, Transaction: "7/1", Holder: 80, Relation: 17000, LockType: "relation", Mode: "AccessShareLock"},
		{At: base.Add(time.Second + time.Millisecond), End: base.Add(time.Second + 2*time.Millisecond), PID: 70, Transaction: "7/2", Holder: 80, Relation: 17000, LockType: "relation", Mode: "RowExclusiveLock"},
	}
	if got := contentionAttempts(attempts, waits, []uint32{80}); len(got) != 2 || got[0].Attempt != 1 || got[1].Attempt != 2 {
		t.Fatalf("distinct attempts = %+v", got)
	}
	if got := contentionAttempts(attempts, waits, []uint32{81}); len(got) != 0 {
		t.Fatalf("wrong holder was credited: %+v", got)
	}
}

func TestRetryPropagationUsesReaderMetadata(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql string
		modes     []string
		bound     time.Duration
	}{
		{"ordinary", "set local lock_timeout='100ms'; select * from things; set local lock_timeout='300ms'; update things set id=1", []string{"AccessShareLock"}, 100 * time.Millisecond},
		{"irrelevant_handler", "set local lock_timeout='100ms'; do $$ begin perform 1 from things; exception when unique_violation then null; end $$", []string{"AccessShareLock"}, 100 * time.Millisecond},
		{"bare_raise", "set local lock_timeout='100ms'; do $$ begin perform 1 from things; exception when lock_not_available or query_canceled then raise; end $$", []string{"AccessShareLock"}, 100 * time.Millisecond},
		{"fresh_raise", "set local lock_timeout='100ms'; do $$ begin perform 1 from things; exception when lock_not_available then raise exception 'fresh' using errcode='55P03'; end $$", []string{"AccessShareLock"}, 0},
		{"caught_then_later", "set local lock_timeout='100ms'; do $$ begin perform 1 from things; exception when lock_not_available then null; end $$; set local lock_timeout='300ms'; update things set id=1", []string{"AccessShareLock", "RowExclusiveLock"}, 300 * time.Millisecond},
		{"same_shape_bounds", "set local lock_timeout='100ms'; select * from things; set local lock_timeout='300ms'; select * from things", []string{"AccessShareLock"}, 0},
		{"caught_lock_unsampled_cancel", "set local lock_timeout='100ms'; do $$ begin perform 1 from things; exception when lock_not_available then null; end $$; set local lock_timeout='300ms'; update things set id=1", []string{"AccessShareLock"}, 0},
		{"caught_cancel_unsampled_lock", "set local lock_timeout='100ms'; do $$ begin perform 1 from things; exception when query_canceled then null; end $$; set local lock_timeout='300ms'; update things set id=1", []string{"AccessShareLock"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := pgmigrate.StatementLocks(context.Background(), nil, tc.sql, pgmigrate.LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			relation := relationInfo{OID: 17000, Name: "things", Schema: "public", Relname: "things", Kind: "r"}
			migration := &target{Migration: pgmigrate.Migration{Name: "propagation.up.sql"}, Statements: statements,
				Catalog: catalog{byOID: map[uint32]relationInfo{relation.OID: relation}, byName: map[string]relationInfo{relation.Name: relation}}}
			base := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
			child := childRun{Attempts: []childAttempt{{At: base.Add(time.Second), Key: "migration", Name: migration.Migration.Name, Attempt: 1, Phase: phaseSQL}}}
			var waits []retryContention
			for i, mode := range tc.modes {
				waits = append(waits, retryContention{At: base.Add(time.Duration(i+1) * 100 * time.Millisecond), End: base.Add(time.Duration(i+1)*100*time.Millisecond + time.Millisecond),
					PID: 70, Transaction: "7/1", Holder: 80, Relation: relation.OID, LockType: "relation", Mode: mode})
			}
			for _, observations := range [][]retryContention{waits, reversedContention(waits)} {
				e := readRetry(migration, runOptions{Relation: relation, Holders: []string{holdAccessExclusive}}, child)
				e.attachContention(migration, observations, []uint32{80})
				if len(e.Bounds) != 1 || e.boundsKnown() != (tc.bound > 0) || e.Bounds[0].Bound != tc.bound {
					t.Fatalf("reader-backed association = %+v, want %s", e.Bounds, tc.bound)
				}
			}
		})
	}
}
