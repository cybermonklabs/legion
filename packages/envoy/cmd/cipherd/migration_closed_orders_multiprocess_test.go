//go:build multiprocess

package main

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closedHeldIndex reads the index a held 0061 build has in the catalog: the table it indexes and
// whether it is still INVALID, so not yet a usable index.
type closedHeldIndex struct {
	Table   string `json:"table"`
	Invalid bool   `json:"invalid"`
	OID     uint32 `json:"oid"`
}

func readClosedHeldIndex(t *testing.T, db *pgx.Conn, index string) closedHeldIndex {
	t.Helper()
	var got closedHeldIndex
	if err := db.QueryRow(testwait.Context(t), `select coalesce(i.indrelid::regclass::text,''), coalesce(not i.indisvalid,false), coalesce(i.indexrelid::oid,0)
		from (select to_regclass($1) as oid) c left join pg_index i on i.indexrelid=c.oid`, index).Scan(&got.Table, &got.Invalid, &got.OID); err != nil {
		t.Fatalf("read the held %s: %v", index, err)
	}
	return got
}

// runClosedBuilderOrder runs head's explicit migrate and the actual #9293 serving boot on one
// pending 0061, the first builder's 0061 build held by a writer on its table until the second has
// tried 8330002 twice, waited on it, sent a 0061 statement of its own or exited. A second builder
// that competes for 0061 is stopped before the writer goes, so the record already holds its
// statement. Its backend can outlive the process while it waits on a lock, since PostgreSQL does
// not read the closed socket there, so a deadlock with the first builder stays possible; the
// verdicts read only the records. Each builder's statement-level record
// decides closed-set-builder-exclusion; in the boot-first order the samples through the hold also
// judge closed-set-idle-retry.
func runClosedBuilderOrder(t *testing.T, module, binary string, prior mixedPredecessor, bootFirst bool, e *auditEvidence, selected map[string]bool) auditStatus {
	t.Helper()
	dsn, f, db, indexes := pendingClosedSet(t, module)
	explicitCapture, explicitDSN := closedCapture(t, dsn)
	oldCapture, oldDSN := closedCapture(t, dsn)
	const explicitApp, oldApp = "maintenance-shared-explicit", "maintenance-shared-old"
	monitor := startClosedMonitor(t, dsn, explicitApp, oldApp)
	gate := holdIndexTable(t, dsn, indexes[0].table, "row exclusive")
	var explicit *cmdtest.Process
	var old *brokerProcess
	var builder closedSession
	order := "explicit-first"
	if bootFirst {
		order = "boot-first"
		old = startClosedServing(t, prior.build.Broker, oldDSN, oldApp, f)
		builder = awaitClosedProgress(t, db, old.Exited, oldApp, indexes[0].index)
		explicit = startExplicitRunner(t, binary, explicitDSN, explicitApp)
		awaitClosedAttempt(t, explicit.Exited, explicitCapture, indexes, func() bool { return monitor.waiting(explicitApp) })
	} else {
		explicit = startExplicitRunner(t, binary, explicitDSN, explicitApp)
		builder = awaitClosedProgress(t, db, explicit.Exited, explicitApp, indexes[0].index)
		old = startClosedServing(t, prior.build.Broker, oldDSN, oldApp, f)
		awaitClosedAttempt(t, old.Exited, oldCapture, indexes, func() bool { return monitor.waiting(oldApp) })
	}
	held := readClosedHeldIndex(t, db, indexes[0].index)
	firstCapture, secondCapture, secondApp := explicitCapture, oldCapture, oldApp
	if bootFirst {
		firstCapture, secondCapture, secondApp = oldCapture, explicitCapture, explicitApp
	}
	competing := closedChanges(closedStatements(secondCapture, indexes), 61, time.Time{}, time.Time{}) > 0 || monitor.waiting(secondApp)
	if competing {
		if bootFirst {
			explicit.Terminate(t)
		} else {
			old.Terminate(t)
		}
	}
	heldAtEnd := readClosedHeldIndex(t, db, indexes[0].index)
	holdEnd := time.Now()
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	samples := monitor.finish(t)
	exit := runnerExit(t, explicit, "its closed-set start-order witness")
	health := closedHealth(t, old)
	stopClosedBoot(t, old)
	first, second := closedStatements(firstCapture, indexes), closedStatements(secondCapture, indexes)
	completed := exit == 0 && !health.IsZero()
	observed := map[string]any{"order": order, "predecessor": prior.identity, "first_builder_progress": builder, "held_0061_index": held, "held_0061_index_before_release": heldAtEnd,
		"explicit_statements": closedStatements(explicitCapture, indexes), "old_boot_statements": closedStatements(oldCapture, indexes),
		"second_builder_stopped_before_release": competing, "migrate_exit": exit, "old_health_200_at": health, "samples": samples}
	exclusion := auditUnknown
	if selected["closed-set-builder-exclusion"] {
		var found *bool
		if !bootFirst {
			_, _, record := closedBuildWindow(first, 61)
			read := !record.IsZero() && closedRead61After(second, record)
			found = &read
		}
		failed, unknown, absent, summary := closedExclusionCauses(first, second, completed, found)
		if !builder.Build {
			unknown = append(unknown, "no progress row of the first builder's held 0061 build")
		}
		unknown = withAbsent(failed, unknown, absent)
		exclusion = raceVerdict(failed, unknown)
		observed["exclusion"] = summary
		judgeObservation(e, "closed-set-builder-exclusion", order, "the second builder's complete statement record holds no 0061 build, cleanup or version statement while the first builder's held 0061 build is active; in the explicit-first order the predecessor then reads 0061 recorded", failed, unknown, observed)
	}
	if !bootFirst || !selected["closed-set-idle-retry"] {
		return exclusion
	}
	start, _, oldRecord := closedBuildWindow(first, 61)
	refused := closedRefused(second, start, holdEnd)
	var firstRefused time.Time
	reached := false
	for _, s := range second {
		if s.refused() && firstRefused.IsZero() && !s.Start.Before(start) {
			firstRefused = s.End
		}
		reached = reached || (s.mixedAttempt() || s.Version == 61 && s.Change) && !s.Start.Before(start) && s.Start.Before(holdEnd)
	}
	waiting, busy, blocked := 0, 0, 0
	for _, s := range samples {
		if s.At.Before(start) || s.At.After(holdEnd) {
			continue
		}
		for _, b := range s.Sessions {
			if b.App != explicitApp {
				continue
			}
			if b.MixedWait {
				waiting++
			}
			if b.Blocked {
				blocked++
			}
			trying := b.State == "active" && b.query == "select pg_try_advisory_lock(8330002)"
			if !firstRefused.IsZero() && s.At.After(firstRefused) && !trying && (b.State != "idle" || !b.Idle) {
				busy++
			}
		}
	}
	changes := closedChanges(second, 61, start, holdEnd)
	unnamed := closedUnnamedRecords(second, start, holdEnd)
	if !oldRecord.IsZero() {
		changes += closedChanges(second, 61, oldRecord, time.Time{})
		unnamed += closedUnnamedRecords(second, oldRecord, time.Time{})
	}
	tableCorrect := held.Table == indexes[0].table && indexes[0].table == "oauth_access_tokens" && held.Invalid
	failed, unknown, absent := closedIdleCauses(closedIdleFacts{Refused: refused, Waiting: waiting, Busy: busy, Changes: changes, Unnamed: unnamed,
		Complete: completed, TableCorrect: tableCorrect, PrefixCompatible: reached, OldRecorded: !oldRecord.IsZero(), IndexRemoved: held.OID != heldAtEnd.OID})
	unknown = append(unknown, closedSampleGaps(samples, start, holdEnd)...)
	if !builder.Build {
		unknown = append(unknown, "no progress row of the predecessor's held 0061 build")
	}
	unknown = withAbsent(failed, unknown, absent)
	observed["idle_retry"] = map[string]any{"refused_tries_during_hold": refused, "waiting_8330002_samples": waiting, "busy_between_tries_samples": busy,
		"explicit_blocked_by_predecessor_samples": blocked, "explicit_0061_statements_during_hold_or_after_old_record": changes,
		"explicit_version_inserts_of_unknown_file_during_hold_or_after_old_record": unnamed, "old_0061_record": oldRecord,
		"held_0061_indexes_oauth_access_tokens": tableCorrect, "predecessor_holds_no_lock_the_transactional_prefix_needs": reached, "max_gap_ms": closedMaxGap(samples, start, holdEnd),
		"sample_gaps": closedGapRecords(samples, start, holdEnd)}
	judgeObservation(e, "closed-set-idle-retry", order, "through the predecessor's database-held 0061 build, sampled at most every 100 ms, explicit migrate records refused idle tries of 8330002, never an ungranted 8330002, no open statement or transaction between tries and no 0061 build or cleanup of the in-progress INVALID index; after the predecessor records 0061 explicit builds nothing for it", failed, unknown, observed)
	return exclusion
}

// closedMaxGap is the largest gap between two samples that reach into from..through, in ms.
func closedMaxGap(samples []closedSnapshot, from, through time.Time) float64 {
	gap := 0.0
	for i := 1; i < len(samples); i++ {
		if samples[i].At.Before(from) || samples[i-1].At.After(through) {
			continue
		}
		gap = max(gap, milliseconds(samples[i].At.Sub(samples[i-1].At)))
	}
	return gap
}

// closedRead61After reports whether a record reads 0061 recorded at or after at.
func closedRead61After(statements []closedStatement, at time.Time) bool {
	for _, s := range statements {
		if s.Recorded61 && !s.Start.Before(at) {
			return true
		}
	}
	return false
}
