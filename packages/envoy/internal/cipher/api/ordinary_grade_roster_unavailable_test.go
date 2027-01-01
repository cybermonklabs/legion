package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// rosterUnavailableEntries decodes a roster answer's unavailable list, each entry as the writer
// reads it, and fails unless the answer holds a list whose entries have exactly run_uuid,
// admission_id and reason.
func rosterUnavailableEntries(t *testing.T, raw map[string]json.RawMessage) []map[string]string {
	t.Helper()
	listed, ok := raw["unavailable"]
	if !ok {
		t.Fatalf("roster answer has no unavailable: %v", raw)
	}
	var entries []map[string]string
	if err := json.Unmarshal(listed, &entries); err != nil || entries == nil {
		t.Fatalf("roster's unavailable is %s (%v); want a list", listed, err)
	}
	for _, entry := range entries {
		if len(entry) != 3 || entry["run_uuid"] == "" || entry["admission_id"] == "" || entry["reason"] == "" {
			t.Fatalf("roster's unavailable entry %v; want exactly run_uuid, admission_id and reason", entry)
		}
	}
	return entries
}

// A roster with no admission whose evidence was unavailable answers unavailable as an empty list,
// both for an empty population and for one whose every admission has its row.
func TestOrdinaryGradeRosterAnswersAnEmptyUnavailableList(t *testing.T) {
	t.Parallel()
	f := newRosterFixture(t, nil)
	_, raw := f.roster(t)
	if string(raw["unavailable"]) != "[]" {
		t.Fatalf("roster of an empty population answers unavailable %s; want []", raw["unavailable"])
	}
	f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 2)
	f.seedBudget(t, 6000)
	roster, raw := f.roster(t)
	if len(roster.Rows) != 2 || roster.PendingEvidenceUnavailable || string(raw["unavailable"]) != "[]" {
		t.Fatalf("full roster = %d rows, pending_evidence_unavailable %t, unavailable %s; want both rows, no flag and []",
			len(roster.Rows), roster.PendingEvidenceUnavailable, raw["unavailable"])
	}
}

// A roster lists each admission in scope whose evidence was unavailable once, in rank order, with
// the reason it has no row, so the writer reads each listed run as unknown: run 2, whose ticket the
// scope check refused once its admission was retired during its tip read, is unreadable; run 3,
// whose pending producer completed before its install push, is unverified; and run 4, whose token
// read the roster's time budget ended, is unreached. Run 1 keeps its row. The roster runs on a fake
// clock, which the test moves to the end of the read budget once runs 1 and 2 have read their tips
// and run 4 waits on its token.
func TestOrdinaryGradeRosterListsEachAdmissionWhoseEvidenceWasUnavailable(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().Round(0))
	var waiting sync.Once
	asked := make(chan struct{})
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.Clock = fake
		sources.RepositoryToken = func(ctx context.Context, _, repositoryID int64) (string, string, error) {
			if repositoryID == 43 {
				waiting.Do(func() { close(asked) })
				<-ctx.Done()
				return "", "", ctx.Err()
			}
			return transportToken, rosterRepository(repositoryID), nil
		}
	})
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	admit := func(run int, repositoryID int64, pushed, completed time.Time) ordinarygrade.InstallAdmission {
		t.Helper()
		claim := ordinaryGradeTestInstallClaim(pushed)
		claim.Install.RunUUID = fmt.Sprintf("%032x", run)
		claim.Install.Ref = fmt.Sprintf("refs/heads/sample-%d", run)
		claim.Install.Push.EventID += int64(run)
		claim.Install.Repository, claim.Install.RepositoryID = rosterRepository(repositoryID), repositoryID
		admission, err := f.st.ClaimOrdinaryGradeInstall(t.Context(), claim)
		if err != nil {
			t.Fatal(err)
		}
		f.recordProducer(t, admission, ordinarygrade.PendingGrade{RunID: int64(1000 + run), ProducerAttempt: 1,
			JobID: int64(2000 + run), Push: claim.Install.Push.After, CompletedAt: completed})
		return admission
	}
	listed := admit(1, 42, at, at.Add(1*time.Second))
	refused := admit(2, 42, at, at.Add(2*time.Second))
	unverified := admit(3, 42, at.Add(10*time.Second), at.Add(3*time.Second))
	unreached := admit(4, 43, at, at.Add(4*time.Second))
	tip := func(admission ordinarygrade.InstallAdmission) string {
		return "/repos/example/grades/git/ref/heads/" + strings.TrimPrefix(admission.Install.Ref, "refs/heads/")
	}
	f.upstream = func(uri string) (int, string) {
		for _, admission := range []ordinarygrade.InstallAdmission{listed, refused} {
			if uri != tip(admission) {
				continue
			}
			if admission.AdmissionID == refused.AdmissionID {
				if err := f.st.RetireOrdinaryGradeInstall(context.Background(), refused.AdmissionID); err != nil {
					t.Errorf("retire run 2 during its tip read: %v", err)
				}
			}
			return http.StatusOK, fmt.Sprintf(`{"ref":"%s","object":{"type":"commit","sha":"%s"}}`, admission.Install.Ref, admission.Install.Push.After)
		}
		return http.StatusNotFound, ""
	}
	f.seedBudget(t, 6000)

	started := fake.Now()
	out := httptest.NewRecorder()
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		f.mux.ServeHTTP(out, f.rosterRequestUnder(t, t.Context()))
	}()
	fake.AwaitArmedAt(t, "the end of the roster's read budget", started.Add(ordinaryGradeRosterBudget))
	// Once a tip read reaches GitHub, its row no longer depends on the read budget.
	early := testwait.Until(t, "runs 1 and 2 at GitHub and run 4 at its token, or the roster's answer", func() (bool, bool) {
		select {
		case <-answered:
			return true, true
		default:
		}
		select {
		case <-asked:
		default:
			return false, false
		}
		calls := f.callsSince(0)
		return false, slices.Contains(calls, tip(listed)) && slices.Contains(calls, tip(refused))
	})
	if early {
		t.Fatalf("roster answered %d %s before runs 1 and 2 read their tips and run 4 asked for its token", out.Code, out.Body)
	}
	fake.Advance(ordinaryGradeRosterBudget)
	testwait.Until(t, "the roster's answer", func() (struct{}, bool) {
		select {
		case <-answered:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})

	var roster OrdinaryGradeRoster
	var raw map[string]json.RawMessage
	if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &roster) != nil || json.Unmarshal(out.Body.Bytes(), &raw) != nil {
		t.Fatalf("roster = %d %s; want 200", out.Code, out.Body)
	}
	if len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != listed.AdmissionID || roster.Rows[0].ReadID == "" {
		t.Errorf("roster rows = %+v; want run 1's row alone, with a ticket", roster.Rows)
	}
	if !roster.PendingEvidenceUnavailable {
		t.Errorf("roster's pending_evidence_unavailable is false; want true with entries in unavailable")
	}
	entries := rosterUnavailableEntries(t, raw)
	want := []map[string]string{
		{"run_uuid": refused.Install.RunUUID, "admission_id": refused.AdmissionID, "reason": "unreadable"},
		{"run_uuid": unverified.Install.RunUUID, "admission_id": unverified.AdmissionID, "reason": "unverified"},
		{"run_uuid": unreached.Install.RunUUID, "admission_id": unreached.AdmissionID, "reason": "unreached"},
	}
	if !slices.EqualFunc(entries, want, func(a, b map[string]string) bool {
		return a["run_uuid"] == b["run_uuid"] && a["admission_id"] == b["admission_id"] && a["reason"] == b["reason"]
	}) {
		t.Errorf("roster's unavailable = %v; want runs 2, 3 and 4 in rank order with their reasons: %v", entries, want)
	}
}
