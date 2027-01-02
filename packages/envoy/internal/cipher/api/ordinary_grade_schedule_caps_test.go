package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
)

// The roster lists at most 1,000 rows, oldest pending producer first, and names the first
// producer it left out. Without a verified allowance its rows carry no ticket. The expected
// numbers are literals: the 1,000-row limit is a contract with the writer, so the test must not
// read it from the code under test.
func TestOrdinaryGradeScheduledRosterCaps(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		admissions     int
		wantRows       int
		noBudget       bool
		noPending      bool
		checkAck       bool
		invalidPending bool
		tipFailure     bool
		excluded       bool
		// deferredRun and deferredJob name the producer the row limit leaves out, if any.
		deferredRun string
		deferredJob int64
	}{
		{name: "small_roster", admissions: 2, wantRows: 2, checkAck: true},
		// 1,001 admissions: run 1001 has the oldest producer, runs 1-1000 tie and order by run
		// UUID, so the limit leaves out run 1000 (UUID 0x3e8), whose job is 2100 + 1000.
		{name: "row_cap", admissions: 1001, wantRows: 1000, deferredRun: "000000000000000000000000000003e8", deferredJob: 3100},
		{name: "known_age_without_budget", admissions: 2, wantRows: 2, noBudget: true},
		{name: "budget_read_failure_without_pending", admissions: 2, noBudget: true, noPending: true},
		{name: "malformed_pending_keeps_other_admission", admissions: 2, wantRows: 1, invalidPending: true},
		{name: "tip_failure_keeps_other_admission", admissions: 2, wantRows: 1, tipFailure: true},
		{name: "excluded_scope_has_no_outage", admissions: 2, wantRows: 1, excluded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lastUUID := fmt.Sprintf("%032x", tt.admissions)
			f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
				// A held fake reads the real time but fires a timer only when the test moves it,
				// which this test never does. So the roster's 15-second read budget never ends,
				// and a loaded machine cannot cut the 1,000 rows this test counts. No read waits
				// on a timer either: the roster's four readers never meet the in-flight limit of
				// four. TestOrdinaryGradeRosterTimeBudgetReportsUnreachedRowsAndReadsThemFirstNext
				// checks the budget.
				sources.Clock = clocktest.Held()
				sources.AllowsRead = func(a ordinarygrade.InstallAdmission) bool {
					return !tt.excluded || a.Install.RunUUID != lastUUID
				}
			})
			now := time.Now().UTC().Truncate(time.Second)
			installAt, cutoff := now.Add(-48*time.Hour), now.Add(-time.Second)
			heads := make(map[string]string)
			for i := 1; i <= tt.admissions; i++ {
				admission := f.admit(t, installAt, i)
				install := admission.Install
				heads["/repos/example/grades/git/ref/heads/"+strings.TrimPrefix(install.Ref, "refs/heads/")] =
					fmt.Sprintf(`{"ref":"%s","object":{"type":"commit","sha":"%s"}}`, install.Ref, install.Push.After)
				if tt.tipFailure && install.RunUUID == lastUUID {
					delete(heads, "/repos/example/grades/git/ref/heads/"+strings.TrimPrefix(install.Ref, "refs/heads/"))
				}
				if tt.noPending {
					continue
				}
				completedAt := cutoff.Add(-time.Hour)
				if tt.admissions > tt.wantRows {
					completedAt = cutoff.Add(-25 * time.Hour)
				}
				if install.RunUUID == lastUUID {
					completedAt = cutoff.Add(-26 * time.Hour)
				}
				if tt.invalidPending && install.RunUUID == lastUUID {
					completedAt = installAt.Add(-time.Second)
				}
				f.recordProducer(t, admission, ordinarygrade.PendingGrade{RunID: install.Push.EventID + 1000,
					ProducerAttempt: 1, JobID: install.Push.EventID + 2000, Push: install.Push.After, CompletedAt: completedAt})
			}
			f.upstream = func(uri string) (int, string) {
				if body, ok := heads[uri]; ok {
					return http.StatusOK, body
				}
				return http.StatusInternalServerError, ""
			}
			if !tt.noBudget {
				f.seedBudget(t, 15000)
			}
			out := f.do(t, http.MethodGet, rosterInstalls, nil)
			var created int
			if err := f.st.Pool.QueryRow(t.Context(), `select count(*) from ordinary_grade_observations`).Scan(&created); err != nil {
				t.Fatal(err)
			}
			if tt.noPending {
				var body map[string]string
				if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil || body["code"] != "install_unverified" ||
					out.Code != http.StatusServiceUnavailable || created != 0 || len(f.calls) != 0 {
					t.Fatalf("rate evidence failure looked like an empty queue: %d (%s, %v), tickets %d, calls %d",
						out.Code, out.Body, err, created, len(f.calls))
				}
				return
			}
			var roster OrdinaryGradeRoster
			if err := json.Unmarshal(out.Body.Bytes(), &roster); err != nil || out.Code != http.StatusOK {
				t.Fatalf("roster = status %d (%v), body %s", out.Code, err, out.Body)
			}
			if tt.invalidPending || tt.tipFailure || tt.excluded {
				wantUnavailable := !tt.excluded
				if roster.PendingEvidenceUnavailable != wantUnavailable || len(roster.Rows) != tt.wantRows ||
					created != tt.wantRows || roster.OldestDeferred != nil {
					t.Fatalf("unavailable evidence affected valid admissions: coverage missing %t, rows %d, tickets %d, deferred %+v",
						roster.PendingEvidenceUnavailable, len(roster.Rows), created, roster.OldestDeferred)
				}
				for _, row := range roster.Rows {
					if row.Install.RunUUID == lastUUID || row.PendingGrade == nil {
						t.Fatalf("invalid or absent pending producer in roster: %s, %+v", row.Install.RunUUID, row.PendingGrade)
					}
				}
				return
			}
			wantTickets := tt.wantRows
			if tt.noBudget {
				wantTickets = 0
			}
			if len(roster.Rows) != tt.wantRows || created != wantTickets || roster.PendingEvidenceUnavailable {
				t.Fatalf("roster rows %d, persisted tickets %d, want %d rows and %d tickets of %d eligible, flag %t",
					len(roster.Rows), created, tt.wantRows, wantTickets, tt.admissions, roster.PendingEvidenceUnavailable)
			}
			if tt.noBudget && len(f.calls) != 0 {
				t.Fatalf("roster without a verified allowance read GitHub: %v", f.calls[:min(len(f.calls), 3)])
			}
			oldest := roster.Rows[0]
			if oldest.Install.RunUUID != lastUUID || oldest.PendingGrade == nil || oldest.PendingGrade.JobID != int64(tt.admissions)+2100 ||
				!oldest.PendingGrade.CompletedAt.Equal(cutoff.Add(-26*time.Hour)) {
				t.Fatalf("first row %s with producer %+v, want the oldest producer of %s", oldest.Install.RunUUID, oldest.PendingGrade, lastUUID)
			}
			if tt.noBudget && (oldest.ReadID != "" || roster.Remaining != 0 || roster.WriterRemaining != 0) {
				t.Fatalf("roster issued a ticket or allowance with unavailable budget: %q, %d, %d",
					oldest.ReadID, roster.Remaining, roster.WriterRemaining)
			}
			if tt.deferredRun != "" {
				deferred := roster.OldestDeferred
				if deferred == nil || deferred.RunUUID != tt.deferredRun ||
					deferred.PendingGrade.JobID != tt.deferredJob ||
					!deferred.PendingGrade.CompletedAt.Equal(cutoff.Add(-25*time.Hour)) {
					t.Fatalf("first excluded producer = %+v", deferred)
				}
			} else if roster.OldestDeferred != nil {
				t.Fatalf("untrimmed roster reported omitted producer %+v", roster.OldestDeferred)
			}
			if !tt.checkAck {
				return
			}
			ackPath := fmt.Sprintf("%s/%s/observations/%s/import", rosterInstalls, oldest.AdmissionID, oldest.ReadID)
			receipt := ordinarygrade.GradeImportReceipt{PendingGrade: *oldest.PendingGrade,
				JournalSequence: 7, JournalGeneration: 20, JournalDigest: strings.Repeat("d", 64)}
			ack := func(want int, receipt ordinarygrade.GradeImportReceipt) {
				t.Helper()
				wire, err := json.Marshal(receipt)
				if err != nil {
					t.Fatal(err)
				}
				if got := f.do(t, http.MethodPost, ackPath, wire); got.Code != want {
					t.Fatalf("ack returned %d (%s), want %d", got.Code, got.Body, want)
				}
			}
			crossed := receipt
			crossed.PendingGrade.JobID++
			ack(http.StatusForbidden, crossed)
			ack(http.StatusNoContent, receipt)
			ack(http.StatusNoContent, receipt)
			next, _ := f.roster(t)
			if len(next.Rows) != 2 || next.Rows[0].Install.RunUUID == lastUUID ||
				next.Rows[1].Install.RunUUID != lastUUID || next.Rows[1].PendingGrade != nil || next.Rows[1].ReadID == "" {
				t.Fatalf("acknowledged admission did not remain available for observation: %+v", next)
			}
			nextOldest := next.Rows[0]
			if nextOldest.PendingGrade == nil || nextOldest.ReadID == "" {
				t.Fatalf("second producer lacks scheduling evidence or a ticket: %+v", nextOldest)
			}
			ackPath = fmt.Sprintf("%s/%s/observations/%s/import", rosterInstalls, nextOldest.AdmissionID, nextOldest.ReadID)
			receipt.PendingGrade = *nextOldest.PendingGrade
			ack(http.StatusNoContent, receipt)
			empty, _ := f.roster(t)
			if len(empty.Rows) != 2 || empty.PendingEvidenceUnavailable || empty.OldestDeferred != nil {
				t.Fatalf("verified empty import queue = %+v", empty)
			}
			for _, row := range empty.Rows {
				if row.PendingGrade != nil || row.ReadID == "" {
					t.Fatalf("empty import queue lost a background observation: %+v", row)
				}
			}
			last := empty.Rows[1]
			if last.Install.RunUUID != lastUUID {
				last = empty.Rows[0]
			}
			rerun, found, err := f.st.GetOrdinaryGradeInstall(t.Context(), last.AdmissionID)
			if err != nil || !found {
				t.Fatalf("admission %s: %v, %v", last.AdmissionID, found, err)
			}
			f.recordProducer(t, rerun, ordinarygrade.PendingGrade{RunID: rerun.Install.Push.EventID + 1000, ProducerAttempt: 2,
				JobID: rerun.Install.Push.EventID + 3000, Push: rerun.Install.Push.After, CompletedAt: cutoff.Add(-time.Minute)})
			retried, _ := f.roster(t)
			if len(retried.Rows) != 2 || retried.Rows[0].Install.RunUUID != lastUUID ||
				retried.Rows[0].PendingGrade == nil || retried.Rows[0].PendingGrade.ProducerAttempt != 2 {
				t.Fatalf("new attempt did not enter roster: %+v", retried)
			}
		})
	}
}
