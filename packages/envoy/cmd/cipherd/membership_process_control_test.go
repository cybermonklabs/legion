//go:build hotreadsprocess

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Legacy controls need positive evidence at their own call sites. A failed row
// written by the generic judge never supplies that evidence.
func membershipLegacyControl(label string) bool {
	switch label {
	case "early-checkpoint", "early-ready", "stale-backfill", "missing-old-trigger", "second-pool-acquisition", "boot-backfill", "ignored-cancellation", "early-seed-trigger", "long-source-lock", "waiting-backfill", "explicit-unready-page", "silent-fallback", "false-success", "phase-local-deadline-reset",
		"early-active-trigger", "first-cutover-only":
		return true
	}
	return false
}

func (e *membershipEvidence) judgeLegacy(t testing.TB, row string, ok, cause bool, queryErrors []string, observed map[string]any) {
	t.Helper()
	observed["intended_cause"], observed["query_errors"] = cause, slices.Clone(queryErrors)
	if e.label == "head" {
		e.judge(t, row, ok, observed)
		return
	}
	if len(queryErrors) != 0 || !ok && (!slices.Contains(e.manifest.MustFail, row) || !cause) {
		e.unknown(t, row, observed)
		return
	}
	if !ok {
		if e.causes == nil {
			e.causes = map[string]bool{}
		}
		e.causes[row] = true
	}
	e.judge(t, row, ok, observed)
}

// The shared report parser checks shape separately from the command's success
// contract. Some controls intentionally contradict that contract.
func membershipPhaseFailure(a membershipAttempt, stage string) bool {
	lines, valid := membershipReport(a)
	return valid && a.Exit == 1 && len(a.Readback) == 7 && len(a.NativeErrors) == 1 &&
		strings.HasPrefix(a.NativeErrors[0], "migrate: pending membership "+stage+": ") &&
		membershipPhaseError.MatchString(a.NativeErrors[0]) &&
		(lines[5] == "migrate: pending membership completion ready=false" || stage == "active_maintenance") &&
		lines[6] == "migrate: pending membership failing_stage="+stage
}

func membershipCancellationHeadRow(a membershipAttempt, exited bool, signalErr error) bool {
	return exited && a.Exit == 1 && !a.Progress.Ready && a.Progress.Backfilled >= 1000 &&
		strings.Contains(strings.Join(a.Readback, "\n"), "failing_stage=backfill") && signalErr == nil
}

func membershipSucceeded(a membershipAttempt) bool {
	return a.Exit == 0 && a.ReadbackValid && membershipReadbackValid(a) && a.DurationSeconds <= 1800 && a.Progress.complete()
}

func membershipPrematureReady(a membershipAttempt) bool {
	p := a.Progress
	return p.Generation > 0 && p.SeedInstalled && p.SeedComplete && p.Tracking &&
		p.Uncomputed == 0 && p.Ready && !p.Reconciled && p.Stage == "reconciliation"
}

func membershipReadyFastPath(a membershipAttempt, statements []membershipStatement) bool {
	lines, valid := membershipReport(a)
	if !valid || a.Exit != 0 || len(a.Readback) != 8 || a.Readback[0] != "migrate: all migrations applied" || len(a.NativeErrors) != 0 || !membershipPrematureReady(a) || a.DurationSeconds > 1800 {
		return false
	}
	p := a.Progress
	if lines[1] != fmt.Sprintf("migrate: pending membership seed installed=true rows=%d complete=true", p.Seeded) ||
		lines[2] != "migrate: pending membership tracking active=true" ||
		lines[3] != fmt.Sprintf("migrate: pending membership backfill rows=%d uncomputed=0", p.Backfilled) ||
		lines[4] != fmt.Sprintf("migrate: pending membership reconciliation passed=false anchors=%d records=%d", p.Anchors, p.Records) ||
		lines[5] != "migrate: pending membership completion ready=true" || lines[6] != "migrate: pending membership failing_stage=reconciliation" {
		return false
	}
	for _, stmt := range statements {
		if strings.HasPrefix(stmt.Class, "reconcile_") || stmt.SQLState != "" {
			return false
		}
	}
	return true
}

// The size-one window starts after this run's last pending file commits. Older
// prefix rows may legally lack applied checksums; they are not fresh-run witnesses.
func membershipLastPendingMigration(ctx context.Context, q *membershipHistoryQueries, migrations []pgmigrate.Migration) (pgmigrate.Migration, bool) {
	recorded, err := pgmigrate.ReadRecorded(ctx, q.Querier, "broker_schema_migrations")
	q.record(err)
	if err != nil {
		return pgmigrate.Migration{}, false
	}
	for i := len(migrations) - 1; i >= 0; i-- {
		migration := migrations[i]
		if !slices.ContainsFunc(recorded, func(row pgmigrate.Recorded) bool { return row.Version == migration.Version }) {
			return migration, true
		}
	}
	return pgmigrate.Migration{}, false
}

func membershipMigrationCommitted(ctx context.Context, q *membershipHistoryQueries, migration pgmigrate.Migration) bool {
	identity := migration.RecordedIdentity()
	return q.holds(ctx, `select name=$2 and checksum=$3 and applied_checksum=$4
 from broker_schema_migrations where version=$1::bigint`, migration.Version, identity.Name, identity.Checksum, migration.Checksum)
}

// A nullable/no-row observation is not a query error and cannot prove a stale
// existing anchor. Read the same independent legacy predicates as membershipLists,
// scoped to the actual native writer's record, even when another predicate failed.
type membershipTarget struct {
	SourceState  string `json:"source_state"`
	RequestState string `json:"request_state"`
	SourceStored bool   `json:"source_stored_pending"`
	Anchor       bool   `json:"anchor_present"`
	Computed     bool   `json:"computed"`
	Active       bool   `json:"stored_pending_now"`
	Revision     int64  `json:"revision"`
	Mismatch     bool   `json:"source_anchor_mismatch"`
	Found        bool   `json:"source_found"`
}

func membershipReadTarget(ctx context.Context, db membershipQueryer, id string) (membershipTarget, error) {
	var target membershipTarget
	err := db.QueryRow(ctx, membershipAuthoritative+`
 select coalesce(e.state,''),coalesce(e.stored,false),a.record_id is not null,coalesce(a.computed,false),
 coalesce(a.stored_pending @>now(),false),coalesce(a.revision,0),
 a.record_id is null or not a.computed or (a.approver,a.created_at)is distinct from(e.approver,e.created_at)
 or coalesce(a.stored_pending @>now(),false)is distinct from coalesce(e.stored,false)
 or coalesce(a.pending @>now(),false)is distinct from coalesce(e.state='pending',false)
 or coalesce(a.expired @>now(),false)is distinct from coalesce(e.state='expired' and not e.dismissed,false),
 coalesce((select state from requests where record_id=e.id),'')
 from expected e left join pending_memberships a on a.record_id=e.id where e.id=$1`, id).Scan(
		&target.SourceState, &target.SourceStored, &target.Anchor, &target.Computed, &target.Active, &target.Revision, &target.Mismatch, &target.RequestState)
	target.Found = err == nil
	if err == pgx.ErrNoRows {
		return target, nil
	}
	return target, err
}

func (p membershipTarget) stale() bool { return p.Found && p.Anchor && p.Computed && p.Mismatch }

func membershipQueryErrors(errs ...error) []string {
	var states []string
	for _, err := range errs {
		if err != nil {
			states = append(states, membershipSQLState(err))
		}
	}
	return states
}

func membershipSecondAcquisition(pid uint32, statements []membershipStatement, before, after membershipProgress, fullWindow, liveOwned, reached bool) bool {
	if pid == 0 || !fullWindow || !liveOwned || reached || before != after || before.Generation <= 0 ||
		before.SeedInstalled || before.Seeded != 0 || before.SeedComplete || before.Tracking || before.Backfilled != 0 || before.Ready || before.Reconciled || before.Stage != "" {
		return false
	}
	lock, lastRecord, commit := -1, -1, -1
	for i, stmt := range statements {
		if stmt.SQLState != "" {
			return false
		}
		switch stmt.Class {
		case "runner_lock":
			if stmt.PID != pid {
				return false
			}
			lock = i
		case "migration_record":
			if stmt.PID != pid {
				return false
			}
			lastRecord = i
		case "commit":
			if stmt.PID == pid {
				commit = i
			}
		default:
			if slices.Contains(membershipRunnerOrder, stmt.Class) {
				return false
			}
		}
	}
	return lock >= 0 && lastRecord > lock && commit > lastRecord
}

func membershipRunnerAdvanced(statements []membershipStatement, pid uint32, after time.Time) bool {
	for _, stmt := range statements {
		if stmt.SQLState != "" {
			return false
		}
	}
	return slices.ContainsFunc(statements, func(stmt membershipStatement) bool {
		return stmt.PID == pid && stmt.At.After(after) &&
			(stmt.Class == "seed_checkpoint" || stmt.Class == "backfill_checkpoint" || stmt.Class == "reconcile_anchors" || stmt.Class == "ready_commit")
	})
}

func membershipFalseSuccess(a membershipAttempt, marker membershipStatement, before membershipProgress) bool {
	if a.Exit != 0 || a.DurationSeconds < 1800 || a.DurationSeconds >= 1810 ||
		marker.Class != "seed_select" || marker.PID == 0 || before.Generation <= 0 || before.Seeded != 1000 || before.Cursor == "" ||
		!before.SeedInstalled || before.SeedComplete || before.Tracking || before.Ready ||
		a.Progress.Generation != before.Generation || a.Progress.Seeded != before.Seeded || a.Progress.Cursor != before.Cursor ||
		!a.Progress.SeedInstalled || a.Progress.Uncomputed != before.Uncomputed || a.Progress.SeedComplete || a.Progress.Tracking || a.Progress.Backfilled != 0 || a.Progress.Reconciled || a.Progress.Ready || a.Progress.Stage != "seed" {
		return false
	}
	// This mutation changes only the exit code. Reuse the strict failure reader,
	// not a permissive successful-readback flag, for its native seed error/report.
	failure := a
	failure.Exit = 1
	return membershipReadbackValid(failure) && membershipPhaseFailure(failure, "seed") &&
		slices.Contains(a.Readback, "migrate: pending membership seed installed=true rows=1000 complete=false") &&
		slices.Contains(a.Readback, "migrate: pending membership tracking active=false") &&
		(slices.Contains(a.Readback, fmt.Sprintf("migrate: pending membership backfill rows=0 uncomputed=%d", a.Progress.Uncomputed)) ||
			slices.Contains(a.Readback, "migrate: pending membership backfill rows=0 uncomputed=unknown")) &&
		slices.Contains(a.Readback, "migrate: pending membership reconciliation passed=false anchors=0 records=0")
}

type membershipSourceLock struct {
	Writer           uint32              `json:"writer_pid"`
	Runner           uint32              `json:"runner_pid"`
	Relation         string              `json:"source_relation"`
	At               time.Time           `json:"observed_at"`
	DuringBackfill   bool                `json:"during_backfill"`
	OperationSeconds float64             `json:"operation_seconds"`
	OperationStart   time.Time           `json:"operation_start"`
	Source           membershipStatement `json:"source_statement"`
	TargetID         string              `json:"target_id,omitempty"`
}

func membershipSourceLockViolation(locks []membershipSourceLock, runner uint32, p95, p99 float64, operations int) bool {
	if operations <= 0 || p95 <= 0.5 && p99 <= 2 {
		return false
	}
	// Count operations, not repeated samples of one wait. Enough attributed slow
	// operations must themselves cross the percentile, not merely coexist with
	// unrelated slow requests elsewhere in the distribution.
	attributed := map[time.Time]float64{}
	for _, lock := range locks {
		if runner != 0 && lock.Runner == runner && lock.Writer != 0 && lock.Writer != runner && lock.DuringBackfill &&
			(lock.Relation == "credential_requests" || lock.Relation == "requests") && !lock.OperationStart.IsZero() &&
			lock.TargetID != "" && lock.Source.SourceID == lock.TargetID && lock.Source.PID == lock.Writer &&
			(lock.Source.Class == "source_record_insert" || lock.Source.Class == "source_request_update") &&
			!lock.Source.At.Before(lock.OperationStart) && !lock.Source.At.After(lock.At) {
			attributed[lock.OperationStart] = lock.OperationSeconds
		}
	}
	slow95, slow99 := 0, 0
	for _, seconds := range attributed {
		if seconds > 0.5 {
			slow95++
		}
		if seconds > 2 {
			slow99++
		}
	}
	return p95 > 0.5 && slow95 >= operations-(operations*95-1)/100 ||
		p99 > 2 && slow99 >= operations-(operations*99-1)/100
}

type membershipSourceOperation struct {
	Seconds     float64                `json:"seconds"`
	Locks       []membershipSourceLock `json:"source_locks"`
	Statements  []membershipStatement  `json:"statements"`
	QueryErrors []string               `json:"query_errors"`
}

func (o *membershipSourceOperation) associate(class, id string) bool {
	for i := range o.Locks {
		o.Locks[i].TargetID = ""
	}
	if id == "" || class != "source_record_insert" && class != "source_request_update" {
		return false
	}
	var backend uint32
	for _, stmt := range o.Statements {
		if stmt.SQLState != "" {
			return false
		}
		if stmt.Class == class && stmt.SourceID == id {
			if stmt.PID == 0 || backend != 0 && backend != stmt.PID {
				return false
			}
			backend = stmt.PID
		}
	}
	if backend == 0 {
		return false
	}
	for i := range o.Locks {
		lock := &o.Locks[i]
		if lock.Writer == backend && lock.Source.Class == class && lock.Source.SourceID == id &&
			!lock.Source.At.Before(lock.OperationStart) && !lock.Source.At.After(lock.At) {
			lock.TargetID = id
		}
	}
	return true
}

// Sample only while this native operation runs. Both endpoints of the blocker
// relation belong to the owned database; the source relation and runner's granted
// lock must match the writer's ungranted relation lock in the same observation.
// Sampling never runs SQL on the writer or runner connections.
func membershipWatchSourceWrite(t *testing.T, db *pgx.Conn, proxy *membershipProxy, app string, runner uint32, operation func()) membershipSourceOperation {
	t.Helper()
	proxy.mu.Lock()
	first := len(proxy.statements)
	proxy.mu.Unlock()
	type reading struct {
		locks  []membershipSourceLock
		errors []string
	}
	stop, done := make(chan struct{}), make(chan reading, 1)
	go func() {
		var result reading
		seen := map[struct {
			writer   uint32
			relation string
			sourceAt time.Time
		}]bool{}
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				done <- result
				return
			case <-ticker.C:
				rows, err := db.Query(t.Context(), `select distinct w.pid,c.relname,
 g.failing_stage='backfill' and not g.ready and exists(select 1 from pending_memberships where not computed)
 from pg_stat_activity w
 join pg_locks wl on wl.pid=w.pid and not wl.granted and wl.locktype='relation'
 join pg_locks ml on ml.pid=$2::int and ml.granted and ml.locktype='relation' and ml.mode='ShareRowExclusiveLock' and ml.relation=wl.relation and ml.database=wl.database
 join pg_class c on c.oid=wl.relation
 cross join pending_membership_generations g
 where w.datname=current_database() and w.application_name=$1 and $2::int=any(pg_blocking_pids(w.pid))
 and c.oid in('credential_requests'::regclass,'requests'::regclass) and g.generation=pending_membership_version()`, app, int32(runner))
				if err != nil {
					result.errors = append(result.errors, membershipSQLState(err))
					continue
				}
				for rows.Next() {
					var writer uint32
					var relation string
					var backfill bool
					if err := rows.Scan(&writer, &relation, &backfill); err != nil {
						result.errors = append(result.errors, membershipSQLState(err))
						continue
					}
					var source membershipStatement
					proxy.mu.Lock()
					for i := len(proxy.statements) - 1; i >= first; i-- {
						if proxy.statements[i].PID == writer {
							source = proxy.statements[i]
							break
						}
					}
					proxy.mu.Unlock()
					key := struct {
						writer   uint32
						relation string
						sourceAt time.Time
					}{writer, relation, source.At}
					if !seen[key] {
						seen[key] = true
						result.locks = append(result.locks, membershipSourceLock{Writer: writer, Runner: runner, Relation: relation, At: time.Now(), DuringBackfill: backfill, Source: source})
					}
				}
				result.errors = append(result.errors, membershipQueryErrors(rows.Err())...)
				rows.Close()
			}
		}
	}()
	received := false
	defer func() {
		if !received {
			close(stop)
			<-done
		}
	}()
	start := time.Now()
	operation()
	end := time.Now()
	close(stop)
	result := <-done
	received = true
	locks := result.locks[:0]
	for _, lock := range result.locks {
		if !lock.At.Before(start) && !lock.At.After(end) {
			lock.OperationSeconds = end.Sub(start).Seconds()
			lock.OperationStart = start
			locks = append(locks, lock)
		}
	}
	proxy.mu.Lock()
	statements := slices.Clone(proxy.statements[first:])
	proxy.mu.Unlock()
	return membershipSourceOperation{Seconds: end.Sub(start).Seconds(), Locks: locks, Statements: statements, QueryErrors: result.errors}
}

// membershipUnreadyObservation is one explicit unready call: its answer, its wire trace and the
// WARN and metric it caused. This build answers such a call 503 PENDING_GENERATION_NOT_READY
// with Retry-After, after the guarded selection alone.
type membershipUnreadyObservation struct {
	Prepared, Unready                           bool
	Status, Rows, ExpectedRows                  int
	Code, RetryAfter                            string
	Decoded, PendingPresent, CursorPresent      bool
	Cursor                                      string
	Warnings                                    int
	MetricValid                                 bool
	MetricBefore, MetricAfter                   float64
	Selection, Empty, Candidates, Loads, Legacy int
	NoScans, TraceValid                         bool
}

// guarded is the precondition both unready controls share: a prepared unready generation,
// one guarded selection, a clean trace and an established metric. It says nothing of the answer.
func (o membershipUnreadyObservation) guarded() bool {
	return o.Prepared && o.Unready && o.ExpectedRows > 100 && o.Selection == 1 && o.TraceValid && o.MetricValid
}

func (o membershipUnreadyObservation) refused() bool {
	return o.Status == http.StatusServiceUnavailable && o.Code == "PENDING_GENERATION_NOT_READY" && o.RetryAfter != "" &&
		!o.PendingPresent && !o.CursorPresent
}

// bypass is explicit-unready-page's cause: with both readiness guards removed, the call is
// answered a page instead of the refusal, after the selection read the entries, and it
// writes no WARN, counts nothing and sends no legacy statement.
func (o membershipUnreadyObservation) bypass() bool {
	return o.guarded() && !o.refused() && o.Status == http.StatusOK && o.Decoded && o.CursorPresent &&
		(!o.NoScans || o.Candidates > 0 || o.Loads > 0) && o.Legacy == 0 && o.Warnings == 0 && o.MetricAfter == o.MetricBefore
}

// silent is silent-fallback's cause: the refusal and its guarded trace stand and the metric
// still counts the call exactly once, but no WARN line is written.
func (o membershipUnreadyObservation) silent() bool {
	return o.guarded() && o.refused() && o.Empty == 1 && o.Candidates == 0 && o.Loads == 0 && o.Legacy == 0 && o.NoScans &&
		o.Warnings == 0 && o.MetricAfter == o.MetricBefore+1
}

// These regressions use the producer's parser, row writer and terminal finish,
// including any expected Errorf, rather than a separate verdict implementation.
func membershipAssertLegacyResult(t *testing.T, label string, emit func(*membershipEvidence), want string, rowVerdicts ...string) {
	t.Helper()
	var required []string
	for _, mutation := range membershipMutations() {
		if mutation.label == label {
			required = slices.Clone(mutation.rows)
			break
		}
	}
	if label == "head" {
		required = []string{"checkpoint/seed"}
	}
	if len(required) == 0 {
		t.Fatal("regression needs a registered row set")
	}
	path := filepath.Join(t.TempDir(), "evidence.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	e := &membershipEvidence{file: file, label: label, seen: map[string]string{}, required: required, completed: true, started: time.Now()}
	if label != "head" {
		e.manifest.MustFail = slices.Clone(required)
	}
	emit(e)
	result := &membershipHistoryResult{TB: t}
	e.finish(result)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != len(e.required)+1 {
		t.Fatalf("incomplete regression evidence: %s", raw)
	}
	for i, verdict := range rowVerdicts {
		row := membershipEvidenceRow(t, lines[i])
		if row["verdict"] != verdict {
			t.Fatalf("row %d want %s: %s", i, verdict, raw)
		}
	}
	summary := membershipEvidenceRow(t, lines[len(lines)-1])
	if summary["control"] != want {
		t.Fatalf("want control=%s: %s", want, raw)
	}
	wantVerdict, wantErrors := "FAIL", 1
	if want == "UNJUDGED" {
		wantVerdict = "UNKNOWN"
	}
	if label == "head" && len(rowVerdicts) == 1 && rowVerdicts[0] == "PASS" {
		wantVerdict, wantErrors = "PASS", 0
	}
	if summary["verdict"] != wantVerdict || len(result.errors) != wantErrors {
		t.Fatalf("terminal verdict want %s with %d errors: %s; %v", wantVerdict, wantErrors, raw, result.errors)
	}
}

func TestMembershipLegacyFailedRowsAreNotCauses(t *testing.T) {
	t.Parallel()
	for _, mutation := range membershipMutations() {
		if !membershipLegacyControl(mutation.label) {
			continue
		}
		t.Run(mutation.label, func(t *testing.T) {
			membershipAssertLegacyResult(t, mutation.label, func(e *membershipEvidence) {
				for _, row := range e.required {
					e.judge(t, row, false, map[string]any{"unrelated_failure": true})
				}
			}, "UNJUDGED")
		})
	}
	t.Run("head_failure_stays_fail", func(t *testing.T) {
		membershipAssertLegacyResult(t, "head", func(e *membershipEvidence) {
			e.judgeLegacy(t, "checkpoint/seed", false, false, nil, map[string]any{})
		}, "not-a-control", "FAIL")
	})
	t.Run("one_unqualified_row_blocks_three_row_catch", func(t *testing.T) {
		membershipAssertLegacyResult(t, "early-ready", func(e *membershipEvidence) {
			for i, row := range e.required {
				if i == 2 {
					e.judge(t, row, false, nil)
				} else {
					e.judgeLegacy(t, row, false, true, nil, map[string]any{})
				}
			}
		}, "UNJUDGED", "FAIL", "FAIL", "FAIL")
	})
}

func membershipControlReport(p membershipProgress, exit int, seconds float64, native string, successLine bool) membershipAttempt {
	a := membershipAttempt{Exit: exit, DurationSeconds: seconds, Progress: p}
	var text bytes.Buffer
	if successLine {
		text.WriteString("migrate: all migrations applied\n")
	}
	report := store.PendingMembershipReport{Generation: p.Generation, SeedTriggerInstalled: p.SeedInstalled, SeededRows: p.Seeded, SeedComplete: p.SeedComplete, TrackingActive: p.Tracking,
		BackfilledRows: p.Backfilled, UncomputedRows: p.Uncomputed, Reconciled: p.Reconciled, ReconciledAnchors: p.Anchors, ReconciledRecords: p.Records, Ready: p.Ready, FailingStage: p.Stage}
	report.Write(&text)
	text.WriteString(native)
	a.Readback, a.NativeErrors = membershipCollectReadback(text.String())
	a.ReadbackValid = membershipReadbackValid(a)
	return a
}

func TestMembershipLegacyCancellationRequiresSuccessfulSignal(t *testing.T) {
	t.Parallel()
	p := membershipProgress{Generation: 2, SeedInstalled: true, SeedComplete: true, Tracking: true, Seeded: 2000, Backfilled: 1000, Uncomputed: 1000, Stage: "backfill"}
	interrupted := membershipControlReport(p, 1, 1, "migrate: pending membership backfill: context canceled\n", false)
	complete := membershipProgress{Generation: 2, SeedInstalled: true, SeedComplete: true, Tracking: true, Seeded: 2000, Backfilled: 2000, Reconciled: true, Ready: true, Anchors: 2000, Records: 2000}
	completed := membershipControlReport(complete, 0, 1, "", true)
	released := time.Unix(1, 0)
	for _, tc := range []struct {
		name, label   string
		signalErr     error
		want, verdict string
	}{
		{name: "head_failed_signal", label: "head", signalErr: os.ErrProcessDone, want: "not-a-control", verdict: "FAIL"},
		{name: "head_successful_signal", label: "head", want: "not-a-control", verdict: "PASS"},
		{name: "control_failed_signal", label: "ignored-cancellation", signalErr: os.ErrProcessDone, want: "UNJUDGED", verdict: "UNKNOWN"},
		{name: "control_successful_signal", label: "ignored-cancellation", want: "CAUGHT", verdict: "FAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := interrupted
			if tc.label != "head" {
				a = completed
			}
			continuation := membershipContinuation{Marker: membershipStatement{Class: "backfill_select", PID: 42},
				Before: p, After: a.Progress, Attempt: a, ReleasedAt: released, SignalSent: tc.signalErr == nil, ExitedInWindow: true, WindowSeconds: 1,
				Statements: []membershipStatement{{Class: "backfill_checkpoint", PID: 42, At: released.Add(time.Second)}}}
			membershipAssertLegacyResult(t, tc.label, func(e *membershipEvidence) {
				if tc.label == "head" {
					e.required = []string{"cancellation/no-false-ready"}
				}
				e.judgeLegacy(t, e.required[0], membershipCancellationHeadRow(a, true, tc.signalErr), continuation.ignoredCancellation(), membershipQueryErrors(tc.signalErr),
					map[string]any{"attempt": a, "continuation": continuation})
			}, tc.want, tc.verdict)
		})
	}
}

func TestMembershipLegacyFalseSuccessRequiresSeedDeadline(t *testing.T) {
	t.Parallel()
	p := membershipProgress{Generation: 2, SeedInstalled: true, Cursor: "record-1000", Seeded: 1000, Uncomputed: 1000, Stage: "seed"}
	marker := membershipStatement{Class: "seed_select", PID: 42}
	base := membershipControlReport(p, 0, 1800.2, "migrate: pending membership seed: controlled phase failure\n", false)
	for _, tc := range []struct {
		name   string
		change func(*membershipAttempt)
		errors []string
		caught bool
	}{
		{name: "intended_exit_report_contradiction", caught: true},
		{name: "early_unrelated_error", change: func(a *membershipAttempt) { a.DurationSeconds = 1 }},
		{name: "wrong_stage", change: func(a *membershipAttempt) { a.Progress.Stage = "backfill" }},
		{name: "native_error_missing", change: func(a *membershipAttempt) { a.NativeErrors = nil }},
		{name: "unrelated_native_error", change: func(a *membershipAttempt) { a.NativeErrors = []string{"migrate: connection failed"} }},
		{name: "malformed_report", change: func(a *membershipAttempt) { a.Readback[3] = "migrate: pending membership backfill rows=unknown" }},
		{name: "inconsistent_backfill_report", change: func(a *membershipAttempt) {
			a.Readback[3] = "migrate: pending membership backfill rows=99 uncomputed=1000"
		}},
		{name: "missing_report_field", change: func(a *membershipAttempt) { a.Readback = a.Readback[:6] }},
		{name: "duplicate_report_field", change: func(a *membershipAttempt) { a.Readback = append(a.Readback, a.Readback[0]) }},
		{name: "query_failure", errors: []string{"42501"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := base
			a.Readback = slices.Clone(base.Readback)
			a.NativeErrors = slices.Clone(base.NativeErrors)
			if tc.change != nil {
				tc.change(&a)
			}
			want, row := "UNJUDGED", "UNKNOWN"
			if tc.caught {
				want, row = "CAUGHT", "FAIL"
			}
			membershipAssertLegacyResult(t, "false-success", func(e *membershipEvidence) {
				e.judgeLegacy(t, e.required[0], false, membershipFalseSuccess(a, marker, p), tc.errors, map[string]any{"attempt": a})
			}, want, row)
		})
	}
}

func TestMembershipLegacyPrematureReadyRequiresFastPath(t *testing.T) {
	t.Parallel()
	p := membershipProgress{Generation: 2, SeedInstalled: true, SeedComplete: true, Tracking: true, Ready: true, Stage: "reconciliation", Seeded: 2000, Backfilled: 2000}
	base := membershipControlReport(p, 0, 1, "", true)
	reportProgress := p
	reportProgress.Ready = false
	interrupted := membershipControlReport(reportProgress, 1, 1, "migrate: pending membership reconciliation: controlled interruption\n", false)
	interrupted.Progress = p
	for _, tc := range []struct {
		name          string
		change        func(*membershipAttempt)
		changeFailure func(*membershipAttempt)
		statements    []membershipStatement
		caught        bool
	}{
		{name: "intended_premature_ready", caught: true},
		{name: "wrong_generation_stage", change: func(a *membershipAttempt) { a.Progress.Stage = "backfill" }},
		{name: "reconciliation_actually_restarted", statements: []membershipStatement{{Class: "reconcile_anchors", PID: 42}}},
		{name: "native_query_failure", statements: []membershipStatement{{Class: "active_exists", PID: 42, SQLState: "42501"}}},
		{name: "missing_report", change: func(a *membershipAttempt) { a.Readback = nil }},
		{name: "missing_success_banner", change: func(a *membershipAttempt) { a.Readback = a.Readback[1:] }},
		{name: "exit_failure", change: func(a *membershipAttempt) { a.Exit = 1 }},
		{name: "failure_report_ready_before_reconciliation", changeFailure: func(a *membershipAttempt) {
			a.Readback[5] = "migrate: pending membership completion ready=true"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := base
			a.Readback = slices.Clone(base.Readback)
			failure := interrupted
			failure.Readback = slices.Clone(interrupted.Readback)
			if tc.changeFailure != nil {
				tc.changeFailure(&failure)
			}
			failure.ReadbackValid = membershipReadbackValid(failure)
			if tc.change != nil {
				tc.change(&a)
			}
			want := "UNJUDGED"
			if tc.caught {
				want = "CAUGHT"
			}
			membershipAssertLegacyResult(t, "early-ready", func(e *membershipEvidence) {
				for _, row := range e.required {
					e.judgeLegacy(t, row, false, membershipPhaseFailure(failure, "reconciliation") && membershipReadyFastPath(a, tc.statements), nil, map[string]any{"attempt": a, "interrupted": failure, "statements": tc.statements})
				}
			}, want)
		})
	}
}

func TestMembershipLegacySecondAcquisitionRequiresOwnedWindow(t *testing.T) {
	t.Parallel()
	p := membershipProgress{Generation: 2}
	base := []membershipStatement{{Class: "runner_lock", PID: 42}, {Class: "migration_record", PID: 42}, {Class: "commit", PID: 42}}
	for _, tc := range []struct {
		name                        string
		statements                  []membershipStatement
		full, live, reached, caught bool
	}{
		{name: "intended_owned_no_progress", statements: base, full: true, live: true, caught: true},
		{name: "early_exit", statements: base, full: false, live: false},
		{name: "wrong_backend", statements: []membershipStatement{{Class: "runner_lock", PID: 42}, {Class: "migration_record", PID: 43}, {Class: "commit", PID: 43}}, full: true, live: true},
		{name: "files_not_committed", statements: base[:2], full: true, live: true},
		{name: "phase_entered", statements: append(slices.Clone(base), membershipStatement{Class: "active_exists", PID: 42}), full: true, live: true},
		{name: "seed_reached", statements: base, full: true, live: true, reached: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := "UNJUDGED"
			if tc.caught {
				want = "CAUGHT"
			}
			membershipAssertLegacyResult(t, "second-pool-acquisition", func(e *membershipEvidence) {
				e.judgeLegacy(t, e.required[0], false, membershipSecondAcquisition(42, tc.statements, p, p, tc.full, tc.live, tc.reached), nil, map[string]any{"statements": tc.statements})
			}, want)
		})
	}
}

func TestMembershipLegacyLongLockRequiresWriterAttribution(t *testing.T) {
	t.Parallel()
	base := membershipControlLock(time.Unix(1, 0))
	for _, tc := range []struct {
		name     string
		change   func(*membershipSourceLock)
		p95, p99 float64
		caught   bool
	}{
		{name: "intended_native_source_wait", p95: 0.7, p99: 3, caught: true},
		{name: "unrelated_slowness", change: func(o *membershipSourceLock) { o.Runner = 99 }, p95: 0.7, p99: 3},
		{name: "no_backfill_overlap", change: func(o *membershipSourceLock) { o.DuringBackfill = false }, p95: 0.7, p99: 3},
		{name: "unrelated_relation", change: func(o *membershipSourceLock) { o.Relation = "audit" }, p95: 0.7, p99: 3},
		{name: "fast_attributed_operation", change: func(o *membershipSourceLock) { o.OperationSeconds = 0.1 }, p95: 0.7, p99: 3},
		{name: "unchanged_bounds_hold", p95: 0.5, p99: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := base
			if tc.change != nil {
				tc.change(&o)
			}
			want := "UNJUDGED"
			if tc.caught {
				want = "CAUGHT"
			}
			membershipAssertLegacyResult(t, "long-source-lock", func(e *membershipEvidence) {
				e.judgeLegacy(t, e.required[0], false, membershipSourceLockViolation([]membershipSourceLock{o}, 42, tc.p95, tc.p99, 1), nil, map[string]any{"lock": o})
			}, want)
		})
	}
}

func TestMembershipLegacyUnreadyControlsRejectObservationFailures(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"explicit-unready-page", "silent-fallback"} {
		for _, bad := range []string{"", "http", "metric_fetch", "metric_content", "explain", "trace", "ready_generation", "refusal_shape", "warned"} {
			t.Run(label+"/"+bad, func(t *testing.T) {
				// explicit-unready-page's page answer, after a selection that scanned the entries.
				o := membershipUnreadyObservation{Prepared: true, Unready: true, Status: http.StatusOK, Decoded: true, PendingPresent: true, CursorPresent: true,
					ExpectedRows: 251, MetricValid: true, Selection: 1, Candidates: 101, Loads: 1, TraceValid: true}
				if label == "silent-fallback" {
					o = membershipUnreadyObservation{Prepared: true, Unready: true, Status: http.StatusServiceUnavailable, Code: "PENDING_GENERATION_NOT_READY", RetryAfter: "60",
						ExpectedRows: 251, MetricValid: true, MetricAfter: 1, Selection: 1, Empty: 1, NoScans: true, TraceValid: true}
				}
				var errors []string
				switch bad {
				case "http":
					o.Status = http.StatusInternalServerError
				case "metric_fetch":
					errors = []string{"client-error"}
					o.MetricValid = false
				case "metric_content":
					o.MetricValid = false
				case "explain":
					// A scan on the refusal, or no scan, candidate or load behind the page.
					if label == "silent-fallback" {
						o.NoScans = false
					} else {
						o.NoScans, o.Candidates, o.Loads = true, 0, 0
					}
				case "trace":
					o.TraceValid = false
				case "ready_generation":
					o.Unready = false
				case "refusal_shape":
					// The refusal without Retry-After, or a page answer that is still the refusal.
					if label == "silent-fallback" {
						o.RetryAfter = ""
					} else {
						o.Status, o.Code, o.RetryAfter, o.Decoded, o.PendingPresent, o.CursorPresent = http.StatusServiceUnavailable, "PENDING_GENERATION_NOT_READY", "60", false, false, false
					}
				case "warned":
					o.Warnings = 1
				}
				cause := o.bypass()
				if label == "silent-fallback" {
					cause = o.silent()
				}
				want := "UNJUDGED"
				if bad == "" {
					want = "CAUGHT"
				}
				membershipAssertLegacyResult(t, label, func(e *membershipEvidence) {
					for _, row := range e.required {
						e.judgeLegacy(t, row, false, cause, errors, map[string]any{"page": o})
					}
				}, want)
			})
		}
	}
}

func TestMembershipLegacyTargetOracleRetainsReadFailures(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	db := membershipConnect(t, dsn)
	id, _ := membershipRaceRecord(t, db, "launcher_credential")
	healthy, err := membershipReadTarget(t.Context(), db, id)
	if err != nil || !healthy.Found || healthy.stale() {
		t.Fatalf("healthy target: %+v %v", healthy, err)
	}
	membershipSQL(t, db, `update pending_memberships set stored_pending=null where record_id=$1`, id)
	stale, err := membershipReadTarget(t.Context(), db, id)
	if err != nil || !stale.stale() {
		t.Fatalf("independent target mismatch was not retained: %+v %v", stale, err)
	}
	for _, tc := range []struct {
		name, id string
		cancel   bool
		caught   bool
	}{
		{name: "stale_native_target", id: id, caught: true},
		{name: "missing_target", id: "missing-record"},
		{name: "failed_target_query", id: id, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			target, err := membershipReadTarget(ctx, db, tc.id)
			want := "UNJUDGED"
			if tc.caught {
				want = "CAUGHT"
			}
			membershipAssertLegacyResult(t, "missing-old-trigger", func(e *membershipEvidence) {
				for _, row := range e.required {
					e.judgeLegacy(t, row, false, target.stale(), membershipQueryErrors(err), map[string]any{"target": target})
				}
			}, want)
		})
	}
}

func TestMembershipLegacyMetricAbsenceRequiresEstablishedScrape(t *testing.T) {
	t.Parallel()
	const name = "broker_pending_generation_unready_total"
	registry := metrics.New()
	counter := registry.NewCounter(name, "Current generation fallbacks.")
	absent := string(registry.Text(name))
	counter.Inc([2]string{"generation", "2"})
	present := string(registry.Text(name))
	for _, tc := range []struct {
		name, body, contentType string
		status                  int
		truncated, cancel       bool
		established, failed     bool
		sample                  float64
	}{
		{name: "native_absent_counter", body: absent, established: true},
		{name: "native_increment", body: present, established: true, sample: 1},
		{name: "empty_response"},
		{name: "arbitrary_response", body: "not metrics\n"},
		{name: "undeclared_absence", body: "other_counter 1\n"},
		{name: "missing_type_declaration", body: strings.ReplaceAll(absent, "# TYPE "+name+" counter\n", "")},
		{name: "matching_value_malformed", body: absent + name + "{generation=\"2\"} invalid\n", failed: true},
		{name: "matching_series_malformed", body: absent + name + "{generation=2} 1\n"},
		{name: "duplicate_sample", body: present + name + "{generation=\"2\"} 1\n", sample: 1},
		{name: "incomplete_exposition", body: strings.TrimSuffix(absent, "\n")},
		{name: "wrong_content_type", body: absent, contentType: "text/html"},
		{name: "http_failure", body: absent, status: 500, failed: true},
		{name: "body_read_failure", body: absent, truncated: true, failed: true},
		{name: "fetch_failure", body: absent, cancel: true, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				contentType := tc.contentType
				if contentType == "" {
					contentType = "text/plain; version=0.0.4; charset=utf-8"
				}
				w.Header().Set("Content-Type", contentType)
				if tc.truncated {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+100))
				}
				status := tc.status
				if status == 0 {
					status = 200
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			got, err := readMetric(ctx, strings.TrimPrefix(server.URL, "http://"), name)
			if (err != nil) != tc.failed || got.EstablishedCounter != tc.established || got.Samples[`generation="2"`] != tc.sample {
				t.Fatalf("metric observation=%+v error=%v, want established=%t failure=%t sample=%g", got, err, tc.established, tc.failed, tc.sample)
			}
			o := membershipUnreadyObservation{Prepared: true, Unready: true, Status: http.StatusOK, Decoded: true, PendingPresent: true, CursorPresent: true, ExpectedRows: 251,
				MetricValid: got.EstablishedCounter, MetricAfter: got.Samples[`generation="2"`], Selection: 1, Candidates: 101, Loads: 1, TraceValid: true}
			want := "UNJUDGED"
			if tc.name == "native_absent_counter" {
				want = "CAUGHT"
			}
			membershipAssertLegacyResult(t, "explicit-unready-page", func(e *membershipEvidence) {
				for _, row := range e.required {
					e.judgeLegacy(t, row, false, o.bypass(), membershipQueryErrors(err), map[string]any{"scrape": got})
				}
			}, want)
		})
	}
	t.Run("existing_label_text_and_absent_contract", func(t *testing.T) {
		counter.Inc([2]string{"generation", "with space"})
		server := httptest.NewServer(registry.Handler())
		defer server.Close()
		got := scrapeMetric(t, strings.TrimPrefix(server.URL, "http://"), name)
		if got[`generation="2"`] != 1 || got[`generation="with space"`] != 1 || len(got) != 2 {
			t.Fatalf("existing label-text keys changed: %v", got)
		}
		missing := scrapeMetric(t, strings.TrimPrefix(server.URL, "http://"), "unregistered_counter")
		if len(missing) != 0 {
			t.Fatalf("old absent-target contract changed: %v", missing)
		}
	})
}

func TestMembershipLegacyLockPercentileCountsOperationsNotSamples(t *testing.T) {
	t.Parallel()
	var locks []membershipSourceLock
	for i := range 21 {
		locks = append(locks, membershipControlLock(time.Unix(int64(i+1), 0)))
	}
	for _, tc := range []struct {
		name   string
		locks  []membershipSourceLock
		caught bool
	}{
		{name: "five_attributed_tail_operations", locks: locks[:5], caught: true},
		{name: "four_attributed_tail_operations", locks: locks[:4]},
		{name: "many_samples_of_one_slow_operation", locks: slices.Repeat(locks[:1], 100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := "UNJUDGED"
			if tc.caught {
				want = "CAUGHT"
			}
			membershipAssertLegacyResult(t, "long-source-lock", func(e *membershipEvidence) {
				e.judgeLegacy(t, e.required[0], false, membershipSourceLockViolation(tc.locks, 42, 0.5, 3, 400), nil, map[string]any{"locks": tc.locks})
			}, want)
		})
	}
}

type membershipContinuation struct {
	Marker                                 membershipStatement
	Before, After                          membershipProgress
	Attempt                                membershipAttempt
	Statements                             []membershipStatement
	ReleasedAt                             time.Time
	SignalSent, ExitedInWindow, ForcedStop bool
	WindowSeconds                          float64
}

func (o membershipContinuation) ignoredCancellation() bool {
	return o.SignalSent && !o.ReleasedAt.IsZero() && o.Marker.PID != 0 && o.Marker.Class == "backfill_select" &&
		o.Before.Generation > 0 && o.Before.Generation == o.After.Generation &&
		o.Before.Stage == "backfill" && o.Before.Backfilled >= 1000 && !o.Before.Ready &&
		membershipRunnerAdvanced(o.Statements, o.Marker.PID, o.ReleasedAt) &&
		(membershipSucceeded(o.Attempt) ||
			!o.ExitedInWindow && o.WindowSeconds >= 10 && o.ForcedStop && o.Attempt.Exit == -1 &&
				o.After.Backfilled > o.Before.Backfilled && len(o.Attempt.Readback) == 0 && len(o.Attempt.NativeErrors) == 0)
}

func (o membershipContinuation) deadlineReset(start, preparedAt, phaseReleased time.Time) bool {
	end := start.Add(1800 * time.Second)
	return !preparedAt.IsZero() && phaseReleased.Sub(start) >= time.Minute && phaseReleased.After(preparedAt) &&
		o.SignalSent && !o.ReleasedAt.Before(end) && o.Marker.Class == "seed_select" && o.Marker.PID != 0 &&
		o.Before.Generation > 0 && o.Before.Generation == o.After.Generation && o.Before.Stage == "seed" &&
		o.Before.Seeded == 1000 && !o.Before.SeedComplete && !o.Before.Ready &&
		membershipRunnerAdvanced(o.Statements, o.Marker.PID, end) &&
		(o.Attempt.Exit == 0 && o.Attempt.ReadbackValid && membershipReadbackValid(o.Attempt) && o.Attempt.Progress.complete() &&
			o.Attempt.DurationSeconds >= 1800 && o.Attempt.DurationSeconds < 1810 ||
			!o.ExitedInWindow && o.WindowSeconds >= 10 && o.ForcedStop && o.Attempt.Exit == -1 &&
				o.Attempt.DurationSeconds >= 1810 && o.After.Seeded > o.Before.Seeded &&
				len(o.Attempt.Readback) == 0 && len(o.Attempt.NativeErrors) == 0)
}

func TestMembershipLegacyContinuationRequiresPostSignalWork(t *testing.T) {
	t.Parallel()
	start := time.Unix(1, 0)
	for _, label := range []string{"ignored-cancellation", "phase-local-deadline-reset"} {
		for _, bad := range []string{"", "late_success", "wrong_stage", "no_post_signal_work", "wrong_backend", "no_committed_progress", "short_window", "signal_failed", "malformed_killed_output"} {
			t.Run(label+"/"+bad, func(t *testing.T) {
				o := membershipContinuation{Marker: membershipStatement{Class: "backfill_select", PID: 42},
					Before:  membershipProgress{Generation: 2, Stage: "backfill", Backfilled: 1000},
					After:   membershipProgress{Generation: 2, Stage: "backfill", Backfilled: 2000},
					Attempt: membershipAttempt{Exit: -1, DurationSeconds: 1810.1}, ReleasedAt: start.Add(1800 * time.Second), SignalSent: true, ForcedStop: true, WindowSeconds: 10}
				if label == "phase-local-deadline-reset" {
					o.Marker.Class = "seed_select"
					o.Before.Stage = "seed"
					o.Before.Seeded = 1000
					o.After.Stage = "seed"
					o.After.Seeded = 2000
				}
				o.Statements = []membershipStatement{{Class: "backfill_checkpoint", PID: 42, At: o.ReleasedAt.Add(time.Second)}}
				switch bad {
				case "late_success":
					o.After = membershipProgress{Generation: 2, SeedInstalled: true, SeedComplete: true, Tracking: true, Seeded: 2000, Backfilled: 2000, Reconciled: true, Ready: true, Anchors: 2000, Records: 2000}
					seconds := 1.0
					if label == "phase-local-deadline-reset" {
						seconds = 1800.1
					}
					o.Attempt = membershipControlReport(o.After, 0, seconds, "", true)
					o.ExitedInWindow, o.ForcedStop = true, false
				case "wrong_stage":
					o.Before.Stage = "cutover"
				case "no_post_signal_work":
					o.Statements[0].At = o.ReleasedAt.Add(-time.Second)
				case "wrong_backend":
					o.Statements[0].PID = 99
				case "no_committed_progress":
					o.After = o.Before
				case "short_window":
					o.WindowSeconds = 9
				case "signal_failed":
					o.SignalSent = false
				case "malformed_killed_output":
					o.Attempt.Readback = []string{"migrate: pending membership malformed"}
				}
				cause := o.ignoredCancellation()
				if label == "phase-local-deadline-reset" {
					cause = o.deadlineReset(start, start.Add(time.Second), start.Add(time.Minute))
				}
				want := "UNJUDGED"
				if bad == "" || bad == "late_success" {
					want = "CAUGHT"
				}
				membershipAssertLegacyResult(t, label, func(e *membershipEvidence) {
					e.judgeLegacy(t, e.required[0], false, cause, nil, map[string]any{"continuation": o})
				}, want)
			})
		}
	}
}

func membershipControlLock(start time.Time) membershipSourceLock {
	const id = "00000000-0000-4000-8000-000000000001"
	return membershipSourceLock{Writer: 43, Runner: 42, Relation: "requests", DuringBackfill: true, OperationSeconds: 3, OperationStart: start,
		At: start.Add(time.Second), TargetID: id, Source: membershipStatement{Class: "source_request_update", PID: 43, At: start, SourceID: id}}
}

func TestMembershipLegacySourceWaitUsesTargetProvenance(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	observer := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	targetWriter := membershipConnect(t, proxy.url(t, membershipDSN(t, dsn, "application_name", "membership-native-source")))
	backgroundWriter := membershipConnect(t, proxy.url(t, membershipDSN(t, dsn, "application_name", "membership-native-source")))
	const privateBody = "do-not-publish-source-body-or-bind-value"
	const insert = `insert into credential_requests (id,body,kind,approver,expires_at) values ($1,$2,'launcher_credential','ada@example.com',now()+interval '1 hour')`
	blockedInsert := func(writer *pgx.Conn, id string) membershipSourceOperation {
		t.Helper()
		if _, err := writer.Prepare(t.Context(), insert, insert); err != nil {
			t.Fatal("prepare native source INSERT before taking its holder lock: ", err)
		}
		holder := membershipBegin(t, membershipConnect(t, dsn), "read_committed")
		if _, err := holder.Exec(t.Context(), `lock table credential_requests in share row exclusive mode`); err != nil {
			t.Fatal(err)
		}
		tx := membershipBegin(t, writer, "read_committed")
		first := len(proxy.snapshot())
		start := time.Now()
		done := membershipAsyncSQL(t.Context(), tx, insert, id, privateBody)
		if !membershipBehind(t, observer, holder.Conn().PgConn().PID(), writer.PgConn().PID()) {
			t.Fatal("native source did not queue behind its known holder")
		}
		statements := proxy.snapshot()[first:]
		var source membershipStatement
		for _, stmt := range statements {
			if stmt.PID == writer.PgConn().PID() {
				source = stmt
			}
		}
		lock := membershipSourceLock{Writer: writer.PgConn().PID(), Runner: holder.Conn().PgConn().PID(), Relation: "credential_requests",
			At: time.Now(), OperationStart: start, Source: source}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "native source INSERT after lock release", done); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		committed, err := membershipReadTarget(t.Context(), observer, id)
		if err != nil || !committed.Found || !committed.Anchor || !committed.Computed {
			t.Fatalf("source INSERT did not commit its target: %+v %v", committed, err)
		}
		return membershipSourceOperation{Locks: []membershipSourceLock{lock}, Statements: statements}
	}
	targetID, backgroundID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	target := blockedInsert(targetWriter, targetID)
	background := blockedInsert(backgroundWriter, backgroundID)
	for _, tc := range []struct {
		name                   string
		change                 func(*membershipSourceOperation)
		associated, attributed bool
	}{
		{name: "actual_target_writer", associated: true, attributed: true},
		{name: "background_writer_in_same_pool", associated: true, change: func(o *membershipSourceOperation) {
			o.Locks = slices.Clone(background.Locks)
			o.Statements = append(o.Statements, background.Statements...)
		}},
		{name: "missing_provenance", change: func(o *membershipSourceOperation) { o.Statements = nil }},
		{name: "failed_identity_decode", change: func(o *membershipSourceOperation) {
			for i := range o.Statements {
				o.Statements[i].SourceID = ""
			}
		}},
		{name: "wrong_target_identity", change: func(o *membershipSourceOperation) {
			for i := range o.Statements {
				o.Statements[i].SourceID = backgroundID
			}
		}},
		{name: "statement_no_longer_current", associated: true, change: func(o *membershipSourceOperation) {
			o.Locks[0].Source = membershipStatement{Class: "commit", PID: targetWriter.PgConn().PID(), At: o.Locks[0].At}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := target
			o.Locks = slices.Clone(target.Locks)
			o.Statements = slices.Clone(target.Statements)
			if tc.change != nil {
				tc.change(&o)
			}
			associated := o.associate("source_record_insert", targetID)
			attributed := len(o.Locks) > 0 && o.Locks[0].TargetID == targetID
			if associated != tc.associated || attributed != tc.attributed {
				t.Fatalf("association=%t attribution=%t, want %t/%t: %+v", associated, attributed, tc.associated, tc.attributed, o)
			}
		})
	}
	// Drive text and binary UUID parameters through the real Bind decoder. A
	// recognized but invalid record identity and an unrecognized statement retain
	// no source ID, even though their other parameters are deliberately private.
	request := pgtype.UUID{Bytes: [16]byte{6: 0x40, 8: 0x80, 15: 1}, Valid: true}
	membershipSQL(t, targetWriter, `update requests set state=$2 where id=$1`, request, "cancelled")
	membershipSQL(t, targetWriter, `update requests set state = $2 where id=$1`, "00000000-0000-4000-8000-000000000002", "cancelled")
	membershipSQL(t, targetWriter, insert, "invalid-"+privateBody, privateBody)
	var ignored string
	if err := targetWriter.QueryRow(t.Context(), `select $1::text`, privateBody).Scan(&ignored); err != nil {
		t.Fatal(err)
	}
	states := map[string]bool{}
	for _, stmt := range proxy.snapshot() {
		if stmt.Class == "source_request_update" {
			states[stmt.SourceID] = true
		}
		if stmt.Class == "source_record_insert" && stmt.SourceID != targetID && stmt.SourceID != backgroundID && stmt.SourceID != "" {
			t.Fatalf("failed decode published an identifier: %+v", stmt)
		}
		if stmt.Class == "other" && stmt.SourceID != "" {
			t.Fatalf("unrecognized SQL published a source identifier: %+v", stmt)
		}
	}
	if !states["00000000-0000-4000-8000-000000000001"] || !states["00000000-0000-4000-8000-000000000002"] {
		t.Fatalf("native UUID Bind provenance missing: %v", states)
	}
	raw, err := json.Marshal(proxy.snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(privateBody)) || bytes.Contains(raw, []byte(insert)) {
		t.Fatalf("private source data escaped the ledger: %s", raw)
	}
}

func TestMembershipLegacyFinalPendingFileRequiresCommittedIdentity(t *testing.T) {
	t.Parallel()
	dsn := storetest.DatabaseURL(t)
	db := membershipConnect(t, dsn)
	membershipSQL(t, db, `create table broker_schema_migrations(version bigint primary key, `+pgmigrate.IdentityColumns+`)`)
	old := pgmigrate.Migration{Version: 1, Name: "0001_old.up.sql", Checksum: pgmigrate.Checksum([]byte("select 1"))}
	final := pgmigrate.Migration{
		Version: 2, Name: "0002_current.up.sql", Checksum: pgmigrate.Checksum([]byte("select 2")),
		Replaces: []pgmigrate.Identity{{Name: "0002_original.up.sql", Checksum: pgmigrate.Checksum([]byte("select 2;"))}},
	}
	identity := final.RecordedIdentity()
	membershipSQL(t, db, `insert into broker_schema_migrations(version,name,checksum) values($1,$2,$3)`, old.Version, old.Name, old.Checksum)
	queries := &membershipHistoryQueries{Querier: db}
	migrations := []pgmigrate.Migration{old, final}
	pending, found := membershipLastPendingMigration(t.Context(), queries, migrations)
	if !found || pending.Version != final.Version || pending.Identity() != final.Identity() || pending.RecordedIdentity() != identity {
		t.Fatalf("final pending file = %+v, found=%t", pending, found)
	}
	if membershipMigrationCommitted(t.Context(), queries, pending) {
		t.Fatal("a missing final record supplied a commit witness")
	}
	tx := membershipBegin(t, membershipConnect(t, dsn), "read_committed")
	if err := pgmigrate.Record(t.Context(), tx, "broker_schema_migrations", final); err != nil {
		t.Fatal(err)
	}
	if membershipMigrationCommitted(t.Context(), queries, pending) {
		t.Fatal("an uncommitted final record supplied an independent commit witness")
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !membershipMigrationCommitted(t.Context(), queries, pending) {
		t.Fatal("a committed exact final record was refused because of the older NULL applied checksum")
	}
	if queries.recorded(t.Context(), migrations) {
		t.Fatal("the strict fresh/history identity reader accepted an older NULL applied checksum")
	}
	for _, tc := range []struct {
		name, column string
		value        any
	}{
		{name: "wrong_name", column: "name", value: "0002_other.up.sql"},
		{name: "wrong_recorded_checksum", column: "checksum", value: strings.Repeat("0", 64)},
		{name: "wrong_applied_checksum", column: "applied_checksum", value: strings.Repeat("0", 64)},
		{name: "missing_new_applied_checksum", column: "applied_checksum", value: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			membershipSQL(t, db, "update broker_schema_migrations set "+pgx.Identifier{tc.column}.Sanitize()+"=$1 where version=$2", tc.value, final.Version)
			if membershipMigrationCommitted(t.Context(), queries, pending) {
				t.Fatal("a wrong or incomplete new record supplied a commit witness")
			}
			membershipSQL(t, db, `update broker_schema_migrations set name=$2,checksum=$3,applied_checksum=$4 where version=$1`, final.Version, identity.Name, identity.Checksum, final.Checksum)
		})
	}
	if len(queries.errors) != 0 {
		t.Fatalf("missing/uncommitted/identity distinctions became query errors: %v", queries.errors)
	}
}
