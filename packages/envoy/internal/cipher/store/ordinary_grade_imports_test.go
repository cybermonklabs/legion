package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

type storedImportReceipt struct {
	sequence, generation int64
	digest               string
}

// The same receipt twice stores one row. Another journal reference for the same producer is
// refused with ErrGradeImportConflict and changes nothing.
func TestOrdinaryGradeImportReceiptRefusesAnotherJournal(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	scope := observationScope(admission)
	pending := ordinarygrade.PendingGrade{RunID: 501, JobID: 502, ProducerAttempt: 1, Push: admission.Install.Push.After,
		CompletedAt: admission.Install.Push.At().Add(30 * time.Second).UTC()}
	obs, err := st.CreateScheduledOrdinaryGradeObservation(ctx, scope, ordinaryBudgetNow(t, st).Add(time.Minute), &pending)
	if err != nil {
		t.Fatal(err)
	}
	stored := func() []storedImportReceipt {
		t.Helper()
		rows, err := st.Pool.Query(ctx, `select journal_sequence, journal_generation, journal_digest
			from ordinary_grade_imports where admission_id = $1 order by journal_sequence`, admission.AdmissionID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []storedImportReceipt
		for rows.Next() {
			var row storedImportReceipt
			if err := rows.Scan(&row.sequence, &row.generation, &row.digest); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	ack := func(sequence, generation int64, digest string) error {
		return st.AcknowledgeOrdinaryGradeImport(ctx, admission.AdmissionID, obs.Scope.ObservationID, ordinarygrade.GradeImportReceipt{
			PendingGrade: pending, JournalSequence: sequence, JournalGeneration: generation, JournalDigest: digest})
	}
	first := strings.Repeat("d", 64)
	want := []storedImportReceipt{{7, 20, first}}
	for range 2 {
		if err := ack(7, 20, first); err != nil {
			t.Fatalf("the same receipt = %v, want accepted", err)
		}
	}
	if got := stored(); !slices.Equal(got, want) {
		t.Fatalf("stored receipts after the same receipt twice = %+v, want %+v", got, want)
	}
	for _, other := range []struct {
		name                 string
		sequence, generation int64
		digest               string
	}{
		{"other journal reference", 8, 21, strings.Repeat("e", 64)},
		{"other journal digest only", 7, 20, strings.Repeat("e", 64)},
		{"other journal sequence only", 8, 20, first},
		{"other journal generation only", 7, 21, first},
	} {
		t.Run(other.name, func(t *testing.T) {
			if err := ack(other.sequence, other.generation, other.digest); !errors.Is(err, ordinarygrade.ErrGradeImportConflict) {
				t.Errorf("a receipt with %s = %v, want ErrGradeImportConflict", other.name, err)
			}
			if got := stored(); !slices.Equal(got, want) {
				t.Errorf("stored receipts after %s = %+v, want unchanged %+v", other.name, got, want)
			}
		})
	}
	if err := ack(7, 20, first); err != nil {
		t.Fatalf("the same receipt after refusals = %v, want accepted", err)
	}
}

// The pending producer is the newest recorded producer by completion time, then run and job ID,
// and none once that newest one has an import receipt.
func TestOrdinaryGradePendingProducerIsTheNewestUnacknowledged(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	read := func() (ordinarygrade.PendingGrade, bool) {
		t.Helper()
		pending, err := st.ReadOrdinaryGradePendingProducers(ctx, []string{admission.AdmissionID})
		if err != nil {
			t.Fatal(err)
		}
		grade, ok := pending[admission.AdmissionID]
		return grade, ok
	}
	if pending, ok := read(); ok {
		t.Fatalf("pending producer of a fresh admission = %+v, want none", pending)
	}
	at := admission.Install.Push.At().Add(30 * time.Second).UTC()
	record := func(grade ordinarygrade.PendingGrade) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `insert into ordinary_grade_producers
			(admission_id, run_id, job_id, producer_attempt, push, completed_at) values ($1, $2, $3, $4, $5, $6)`,
			admission.AdmissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push, grade.CompletedAt); err != nil {
			t.Fatal(err)
		}
	}
	push := admission.Install.Push.After
	older := ordinarygrade.PendingGrade{RunID: 501, JobID: 502, ProducerAttempt: 1, Push: push, CompletedAt: at}
	tied := ordinarygrade.PendingGrade{RunID: 503, JobID: 504, ProducerAttempt: 1, Push: push, CompletedAt: at.Add(time.Second)}
	newest := ordinarygrade.PendingGrade{RunID: 503, JobID: 505, ProducerAttempt: 2, Push: push, CompletedAt: at.Add(time.Second)}
	for _, grade := range []ordinarygrade.PendingGrade{older, tied, newest} {
		record(grade)
	}
	if pending, ok := read(); !ok || pending != newest {
		t.Fatalf("pending producer = %+v, %t; want the newest %+v", pending, ok, newest)
	}
	obs, err := st.CreateScheduledOrdinaryGradeObservation(ctx, observationScope(admission), ordinaryBudgetNow(t, st).Add(time.Minute), &newest)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AcknowledgeOrdinaryGradeImport(ctx, admission.AdmissionID, obs.Scope.ObservationID, ordinarygrade.GradeImportReceipt{
		PendingGrade: newest, JournalSequence: 1, JournalGeneration: 1, JournalDigest: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if pending, ok := read(); ok {
		t.Fatalf("pending producer after the newest was imported = %+v, want none", pending)
	}
}

// One read gives the pending producer of every listed admission: the newest recorded producer of
// each, by completion time, then run and job ID, whatever order the producers were recorded in.
// An admission whose newest producer has an import receipt has no entry, even while an older
// producer has none; so have an admission with no producer and an ID with no admission. No ID
// gives an empty map.
func TestOrdinaryGradePendingProducersReadsEachAdmissionsNewestUnacknowledged(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admit := func(run, ref string, event int64) ordinarygrade.InstallAdmission {
		claim := ordinaryInstallClaim()
		claim.Install.RunUUID, claim.Install.Ref = strings.Repeat(run, 32), ref
		claim.Install.Push.EventID += event
		return claimObservationInstall(t, st, claim)
	}
	pending := admit("a", "refs/heads/pending", 1)
	imported := admit("b", "refs/heads/imported", 2)
	unproduced := admit("c", "refs/heads/unproduced", 3)
	record := func(admission ordinarygrade.InstallAdmission, grade ordinarygrade.PendingGrade) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `insert into ordinary_grade_producers
			(admission_id, run_id, job_id, producer_attempt, push, completed_at) values ($1, $2, $3, $4, $5, $6)`,
			admission.AdmissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push, grade.CompletedAt); err != nil {
			t.Fatal(err)
		}
	}
	record(pending, ordinarygrade.PendingGrade{RunID: 1103, JobID: 1104, ProducerAttempt: 2, Push: strings.Repeat("b", 40),
		CompletedAt: time.Date(2025, 1, 15, 2, 0, 20, 0, time.UTC)})
	record(pending, ordinarygrade.PendingGrade{RunID: 1101, JobID: 1102, ProducerAttempt: 1, Push: strings.Repeat("a", 40),
		CompletedAt: time.Date(2025, 1, 15, 2, 0, 10, 0, time.UTC)})
	importedNewest := ordinarygrade.PendingGrade{RunID: 1203, JobID: 1204, ProducerAttempt: 1, Push: strings.Repeat("d", 40),
		CompletedAt: time.Date(2025, 1, 15, 2, 0, 30, 0, time.UTC)}
	record(imported, importedNewest)
	record(imported, ordinarygrade.PendingGrade{RunID: 1201, JobID: 1202, ProducerAttempt: 1, Push: strings.Repeat("c", 40),
		CompletedAt: time.Date(2025, 1, 15, 2, 0, 10, 0, time.UTC)})
	obs, err := st.CreateScheduledOrdinaryGradeObservation(ctx, observationScope(imported), ordinaryBudgetNow(t, st).Add(time.Minute), &importedNewest)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AcknowledgeOrdinaryGradeImport(ctx, imported.AdmissionID, obs.Scope.ObservationID, ordinarygrade.GradeImportReceipt{
		PendingGrade: importedNewest, JournalSequence: 1, JournalGeneration: 1, JournalDigest: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}

	got, err := st.ReadOrdinaryGradePendingProducers(ctx, []string{
		unproduced.AdmissionID, imported.AdmissionID, "no-such-admission", pending.AdmissionID})
	if err != nil {
		t.Fatal(err)
	}
	grade, ok := got[pending.AdmissionID]
	if len(got) != 1 || !ok || grade.RunID != 1103 || grade.JobID != 1104 || grade.ProducerAttempt != 2 ||
		grade.Push != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" ||
		!grade.CompletedAt.Equal(time.Date(2025, 1, 15, 2, 0, 20, 0, time.UTC)) {
		t.Fatalf("pending producers = %+v; want only %s with run 1103, job 1104, attempt 2, push b*40, completed 2025-01-15T02:00:20Z",
			got, pending.AdmissionID)
	}
	if got, err := st.ReadOrdinaryGradePendingProducers(ctx, nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("pending producers of no admission = %#v, %v; want an empty map", got, err)
	}
}

// Settling an observation records the producer it verified, once, in the same transaction; the
// roster's pending grade then reads it. A denied settlement records nothing.
func TestOrdinaryGradeSettlementRecordsTheVerifiedProducer(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	admission := claimObservationInstall(t, st, ordinaryInstallClaim())
	producer := ordinarygrade.PendingGrade{RunID: 601, JobID: 602, ProducerAttempt: 1, Push: admission.Install.Push.After,
		CompletedAt: admission.Install.Push.At().Add(30 * time.Second).UTC()}
	for range 2 {
		obs := makeObservation(t, st, admission)
		held := reserveObservation(t, st, obs.Scope)
		target, answer := observationActivity(held.Scope)
		next := observationSuccessor(t, held, target, answer)
		if err := st.SettleOrdinaryGradeObservationWithProducer(ctx, held, next, producer); err != nil {
			t.Fatal(err)
		}
	}
	var recorded int
	if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_producers where admission_id = $1`, admission.AdmissionID).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	pending, err := st.ReadOrdinaryGradePendingProducers(ctx, []string{admission.AdmissionID})
	got, ok := pending[admission.AdmissionID]
	if err != nil || recorded != 1 || len(pending) != 1 || !ok || !got.SameJob(producer) || !got.CompletedAt.Equal(producer.CompletedAt) {
		t.Fatalf("recorded producers %d, pending %+v, %v; want the one settled producer %+v", recorded, pending, err, producer)
	}
	obs := makeObservation(t, st, admission)
	held := reserveObservation(t, st, obs.Scope)
	target, answer := observationActivity(held.Scope)
	next := observationSuccessor(t, held, target, answer)
	if err := st.RetireOrdinaryGradeInstall(ctx, admission.AdmissionID); err != nil {
		t.Fatal(err)
	}
	other := producer
	other.JobID++
	requireObservationDenied(t, st.SettleOrdinaryGradeObservationWithProducer(ctx, held, next, other))
	if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_producers where admission_id = $1`, admission.AdmissionID).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("recorded producers after a denied settlement = %d, %v; want 1", recorded, err)
	}
}
