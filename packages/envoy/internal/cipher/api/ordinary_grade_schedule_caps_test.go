package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestOrdinaryGradeScheduledRosterCaps(t *testing.T) {
	const (
		installs  = "/v1/linux/ordinary/installs"
		publicURL = "https://broker.example"
		issuer    = "https://issuer.example"
		service   = "fixture-grade-writer"
		account   = "system:serviceaccount:example:grade-writer"
	)
	tests := []struct {
		name           string
		admissions     int
		inventoryBytes int
		wantRows       int
		noBudget       bool
		emptyPending   bool
		checkAck       bool
		invalidPending bool
		invalidScope   string
		scopeOutage    bool
		scopeExcluded  bool
	}{
		{name: "empty_source"},
		{name: "small_roster", admissions: 2, inventoryBytes: 3, wantRows: 2, checkAck: true},
		{name: "row_cap", admissions: ordinaryGradeRosterLimit + 1, inventoryBytes: 3, wantRows: ordinaryGradeRosterLimit},
		{name: "byte_cap", admissions: 49, inventoryBytes: ordinaryGradeInventoryLimit, wantRows: 47},
		{name: "known_age_without_budget", admissions: 2, inventoryBytes: 3, wantRows: 2, noBudget: true},
		{name: "budget_read_failure_without_pending", admissions: 2, inventoryBytes: 3, wantRows: 2, noBudget: true, emptyPending: true},
		{name: "malformed_pending_keeps_other_admission", admissions: 2, inventoryBytes: 3, wantRows: 1, invalidPending: true},
		{name: "unpaired_copy_keeps_other_admission", admissions: 2, inventoryBytes: 3, wantRows: 1, invalidScope: "copy"},
		{name: "oversized_scope_keeps_other_admission", admissions: 2, inventoryBytes: 3, wantRows: 1, invalidScope: "size"},
		{name: "invalid_oldest_does_not_take_byte_slot", admissions: 48, inventoryBytes: ordinaryGradeInventoryLimit, wantRows: 47, invalidScope: "copy"},
		{name: "scope_outage_keeps_other_admission", admissions: 2, inventoryBytes: 3, wantRows: 1, scopeOutage: true},
		{name: "excluded_scope_has_no_outage", admissions: 2, inventoryBytes: 3, wantRows: 1, scopeExcluded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			st := storetest.Open(t)
			now := time.Now().UTC().Truncate(time.Second)
			installAt, cutoff := now.Add(-48*time.Hour), now.Add(-time.Second)
			inventory := make([]byte, tt.inventoryBytes)
			allowed := make(map[string]bool)
			lastUUID := fmt.Sprintf("%032x", tt.admissions)
			for i := 1; i <= tt.admissions; i++ {
				claim := ordinaryGradeTestInstallClaim(installAt)
				claim.Install.RunUUID = fmt.Sprintf("%032x", i)
				claim.Install.Ref = fmt.Sprintf("refs/heads/sample-%d", i)
				claim.Install.Push.EventID += int64(i)
				admission, err := st.ClaimOrdinaryGradeInstall(ctx, claim)
				if err != nil {
					t.Fatalf("admit fixture %d: %v", i, err)
				}
				allowed[admission.AdmissionID] = true
			}
			seed := store.OrdinaryGradeRateReading{InstallationID: 123, ObservedAt: cutoff, ResetAt: now.Add(10 * time.Minute), Remaining: 6000}
			if !tt.noBudget {
				if err := st.SeedOrdinaryGradeBudget(ctx, seed); err != nil {
					t.Fatal(err)
				}
			}
			readCount := 0
			var rerun bool
			sources := OrdinaryGradeSources{
				Writer:         OrdinaryGradeWriter{Service: service, Issuer: issuer, Subject: account},
				InstallationID: 123,
				AllowsRead: func(_ context.Context, admission ordinarygrade.InstallAdmission) (bool, error) {
					if tt.scopeOutage && admission.Install.RunUUID == lastUUID {
						return false, ordinarygrade.ErrForwardUnknown
					}
					if tt.scopeExcluded && admission.Install.RunUUID == lastUUID {
						return false, nil
					}
					return allowed[admission.AdmissionID], nil
				},
				ReadObservation: func(_ context.Context, admission ordinarygrade.InstallAdmission) (OrdinaryGradeObservationInput, bool, error) {
					readCount++
					install := admission.Install
					rowInventory := inventory
					if tt.name == "byte_cap" && install.RunUUID == fmt.Sprintf("%032x", tt.admissions-1) {
						rowInventory = []byte("p1\n")
					}
					input := OrdinaryGradeObservationInput{Cutoff: cutoff, Inventory: rowInventory,
						CallerBlobs: map[string]string{install.Push.After: install.CallerBlob}}
					completedAt := cutoff.Add(-time.Hour)
					if tt.admissions > tt.wantRows {
						completedAt = cutoff.Add(-25 * time.Hour)
					}
					if install.RunUUID == lastUUID {
						completedAt = cutoff.Add(-26 * time.Hour)
					}
					input.PendingGrade = &ordinarygrade.PendingGrade{RunID: install.Push.EventID + 1000,
						ProducerAttempt: 1, JobID: install.Push.EventID + 2000, Push: install.Push.After, CompletedAt: completedAt}
					if rerun && install.RunUUID == lastUUID {
						input.PendingGrade.ProducerAttempt++
						input.PendingGrade.JobID += 1000
					}
					if tt.invalidPending && install.RunUUID == lastUUID {
						input.PendingGrade.CompletedAt = cutoff.Add(time.Second)
					}
					if install.RunUUID == lastUUID {
						switch tt.invalidScope {
						case "copy":
							input.PublicationBucket = "example-copy"
						case "size":
							for i := 1; i <= 1600; i++ {
								input.CallerBlobs[fmt.Sprintf("%040x", i)] = install.CallerBlob
							}
						}
					}
					if tt.emptyPending {
						input.PendingGrade = nil
						input.PendingGradeChecked = true
					}
					return input, true, nil
				},
				ReadRuns: func(context.Context, ordinarygrade.InstallAdmission, time.Time, time.Time, string, int) ([]ordinarygrade.ForwardRunHint, bool, error) {
					t.Fatal("ranking fetched the exact-run provider feed")
					return nil, false, nil
				},
				InstallationToken: func(context.Context, int64, int64) (string, error) {
					t.Fatal("ranking asked for a GitHub token")
					return "", nil
				},
			}
			key, err := proof.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			thumbprint, err := proof.Thumbprint(&key.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			var launcher, enrollment string
			if err := st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
				values (gen_random_uuid(), $1, 'fixture', $2, '{}', now() + interval '1 hour') returning id::text`, service, thumbprint).Scan(&launcher); err != nil {
				t.Fatal(err)
			}
			if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer)
				values (gen_random_uuid(), 'pod', 'fixture', $1, $2, now() + interval '1 hour', $3, $4) returning id::text`, thumbprint, launcher, account, issuer).Scan(&enrollment); err != nil {
				t.Fatal(err)
			}
			enroller := &enroll.Service{Store: st}
			mux := http.NewServeMux()
			transport := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Fatal("roster spent an upstream request")
				return nil, nil
			})
			Register(mux, Deps{PublicURL: publicURL, OrdinaryGrades: newOrdinaryGrades(st, sources, transport),
				Proof:   &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
				Machine: &requests.Machine{ServicesByAccount: map[string]string{account: service}},
			})
			request := func(method, path string, body []byte) *httptest.ResponseRecorder {
				t.Helper()
				signed, err := proof.Sign(key, enrollment, method, publicURL+path, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(method, path, bytes.NewReader(body)).WithContext(ctx)
				req.Header.Set("Proof", signed)
				out := httptest.NewRecorder()
				mux.ServeHTTP(out, req)
				return out
			}
			out := request(http.MethodGet, installs, nil)
			var created int
			if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_observations`).Scan(&created); err != nil {
				t.Fatal(err)
			}
			if tt.admissions == 0 {
				var body struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil || body.Code != "population_unknown" ||
					out.Code != http.StatusServiceUnavailable || readCount != 0 || created != 0 {
					t.Fatalf("empty source = status %d, reads %d, created %d, body %s (%v)", out.Code, readCount, created, out.Body, err)
				}
				return
			}
			if tt.invalidPending || tt.invalidScope != "" || tt.scopeOutage || tt.scopeExcluded {
				wantReads := tt.admissions
				if tt.scopeOutage || tt.scopeExcluded {
					wantReads = 1
				}
				wantUnavailable := !tt.scopeExcluded
				var roster OrdinaryGradeRoster
				if err := json.Unmarshal(out.Body.Bytes(), &roster); err != nil || out.Code != http.StatusOK ||
					roster.PendingEvidenceUnavailable != wantUnavailable || len(roster.Rows) != tt.wantRows ||
					readCount != wantReads || created != tt.wantRows || roster.OldestDeferred != nil {
					t.Fatalf("unavailable evidence affected valid admissions: status %d (%v), coverage missing %t, rows %d, reads %d, tickets %d, deferred %+v",
						out.Code, err, roster.PendingEvidenceUnavailable, len(roster.Rows), readCount, created, roster.OldestDeferred)
				}
				for _, row := range roster.Rows {
					if row.Install.RunUUID == lastUUID || row.PendingGrade == nil {
						t.Fatalf("invalid or absent pending producer in roster: %s, %+v", row.Install.RunUUID, row.PendingGrade)
					}
				}
				return
			}
			if tt.emptyPending {
				var body struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil || body.Code != "install_unverified" ||
					out.Code != http.StatusServiceUnavailable || readCount != tt.admissions || created != 0 {
					t.Fatalf("rate evidence failure looked like an empty queue: %d (%s, %v), reads %d, tickets %d",
						out.Code, out.Body, err, readCount, created)
				}
				return
			}
			if out.Code != http.StatusOK {
				t.Fatalf("roster = status %d with %d evidence reads and %d persisted tickets, body %s", out.Code, readCount, created, out.Body)
			}
			if out.Body.Len() > ordinaryGradeRosterBytes {
				t.Fatalf("roster is %d bytes, limit %d", out.Body.Len(), ordinaryGradeRosterBytes)
			}
			var roster OrdinaryGradeRoster
			wantTickets := tt.wantRows
			if tt.noBudget {
				wantTickets = 0
			}
			if err := json.Unmarshal(out.Body.Bytes(), &roster); err != nil || len(roster.Rows) != tt.wantRows || created != wantTickets {
				t.Fatalf("roster rows %d, persisted tickets %d, want %d rows and %d tickets of %d eligible (%v)",
					len(roster.Rows), created, tt.wantRows, wantTickets, tt.admissions, err)
			}
			if got := roster.Rows[0].Install.RunUUID; got != lastUUID {
				t.Errorf("first row %s, want oldest-job UUID %s from the end of database order", got, lastUUID)
			}
			oldest := roster.Rows[0]
			if oldest.PendingGrade == nil || oldest.PendingGrade.JobID != int64(tt.admissions)+2100 ||
				!oldest.PendingGrade.CompletedAt.Equal(cutoff.Add(-26*time.Hour)) {
				t.Fatalf("oldest pending producer is %v", oldest.PendingGrade)
			}
			if tt.noBudget && (oldest.ReadID != "" || roster.Remaining != 0 || roster.WriterRemaining != 0) {
				t.Fatalf("roster issued a ticket or allowance with unavailable budget: %q, %d, %d",
					oldest.ReadID, roster.Remaining, roster.WriterRemaining)
			}
			if tt.admissions > tt.wantRows {
				deferred := roster.OldestDeferred
				if deferred == nil || deferred.RunUUID != fmt.Sprintf("%032x", tt.wantRows) ||
					deferred.PendingGrade.JobID != int64(tt.wantRows)+2100 ||
					!deferred.PendingGrade.CompletedAt.Equal(cutoff.Add(-25*time.Hour)) {
					t.Fatalf("first excluded producer = %+v", deferred)
				}
			} else if roster.OldestDeferred != nil {
				t.Fatalf("untrimmed roster reported omitted producer %+v", roster.OldestDeferred)
			}
			if !tt.checkAck {
				return
			}
			ackPath := fmt.Sprintf("%s/%s/observations/%s/import", installs, oldest.AdmissionID, oldest.ReadID)
			receipt := ordinarygrade.GradeImportReceipt{PendingGrade: *oldest.PendingGrade,
				JournalSequence: 7, JournalGeneration: 20, JournalDigest: strings.Repeat("d", 64)}
			ack := func(want int, receipt ordinarygrade.GradeImportReceipt) {
				t.Helper()
				wire, err := json.Marshal(receipt)
				if err != nil {
					t.Fatal(err)
				}
				if got := request(http.MethodPost, ackPath, wire); got.Code != want {
					t.Fatalf("ack returned %d (%s), want %d", got.Code, got.Body, want)
				}
			}
			crossed := receipt
			crossed.PendingGrade.JobID++
			ack(http.StatusForbidden, crossed)
			ack(http.StatusNoContent, receipt)
			ack(http.StatusNoContent, receipt)
			var next OrdinaryGradeRoster
			out = request(http.MethodGet, installs, nil)
			if err := json.Unmarshal(out.Body.Bytes(), &next); err != nil || out.Code != http.StatusOK ||
				len(next.Rows) != 2 || next.Rows[0].Install.RunUUID == lastUUID ||
				next.Rows[1].Install.RunUUID != lastUUID || next.Rows[1].PendingGrade != nil || next.Rows[1].ReadID == "" {
				t.Fatalf("acknowledged admission did not remain available for observation: %d (%s, %v)", out.Code, out.Body, err)
			}
			nextOldest := next.Rows[0]
			if nextOldest.PendingGrade == nil || nextOldest.ReadID == "" {
				t.Fatalf("second producer lacks scheduling evidence or a ticket: %+v", nextOldest)
			}
			ackPath = fmt.Sprintf("%s/%s/observations/%s/import", installs, nextOldest.AdmissionID, nextOldest.ReadID)
			receipt.PendingGrade = *nextOldest.PendingGrade
			ack(http.StatusNoContent, receipt)
			out = request(http.MethodGet, installs, nil)
			var empty OrdinaryGradeRoster
			if err := json.Unmarshal(out.Body.Bytes(), &empty); err != nil || out.Code != http.StatusOK ||
				len(empty.Rows) != 2 || empty.PendingEvidenceUnavailable || empty.OldestDeferred != nil {
				t.Fatalf("verified empty import queue = %d (%s, %v)", out.Code, out.Body, err)
			}
			for _, row := range empty.Rows {
				if row.PendingGrade != nil || row.ReadID == "" {
					t.Fatalf("empty import queue lost a background observation: %+v", row)
				}
			}
			rerun = true
			out = request(http.MethodGet, installs, nil)
			var retried OrdinaryGradeRoster
			if err := json.Unmarshal(out.Body.Bytes(), &retried); err != nil || out.Code != http.StatusOK ||
				len(retried.Rows) != 2 || retried.Rows[0].Install.RunUUID != lastUUID ||
				retried.Rows[0].PendingGrade == nil || retried.Rows[0].PendingGrade.ProducerAttempt != 2 {
				t.Fatalf("new attempt did not enter roster: %d (%s, %v)", out.Code, out.Body, err)
			}
		})
	}
}
