package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

const (
	rosterInstalls  = "/v1/linux/ordinary/installs"
	rosterPublicURL = "https://broker.example"
	rosterIssuer    = "https://issuer.example"
	rosterService   = "fixture-grade-writer"
	rosterAccount   = "system:serviceaccount:example:grade-writer"
	rosterRefURI    = "/repos/example/grades/git/ref/heads/sample"
)

// rosterFixture serves the ordinary grade routes over a fresh store for the configured writer.
// upstream answers each GitHub request; calls records them in order.
type rosterFixture struct {
	st       *store.Store
	mux      *http.ServeMux
	sign     func(method, target string) string
	upstream func(uri string) (int, string)
	calls    []string
}

func newRosterFixture(t *testing.T, configure func(*OrdinaryGradeSources)) *rosterFixture {
	t.Helper()
	ctx := t.Context()
	f := &rosterFixture{st: storetest.Open(t)}
	sources := OrdinaryGradeSources{
		Writer:         OrdinaryGradeWriter{Service: rosterService, Issuer: rosterIssuer, Subject: rosterAccount},
		InstallationID: 123, PublicationBucket: "example-copies",
		AllowsRead:        func(ordinarygrade.InstallAdmission) bool { return true },
		InstallationToken: func(context.Context, int64, int64) (string, error) { return transportToken, nil },
	}
	if configure != nil {
		configure(&sources)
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
	if err := f.st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(), $1, 'fixture', $2, '{}', now() + interval '1 hour') returning id::text`, rosterService, thumbprint).Scan(&launcher); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer)
		values (gen_random_uuid(), 'pod', 'fixture', $1, $2, now() + interval '1 hour', $3, $4) returning id::text`, thumbprint, launcher, rosterAccount, rosterIssuer).Scan(&enrollment); err != nil {
		t.Fatal(err)
	}
	f.sign = func(method, target string) string {
		signed, err := proof.Sign(key, enrollment, method, rosterPublicURL+target, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	transport := ordinaryGradeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		f.calls = append(f.calls, req.URL.RequestURI())
		status, body := http.StatusNotFound, ""
		if f.upstream != nil {
			status, body = f.upstream(req.URL.RequestURI())
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})
	enroller := &enroll.Service{Store: f.st}
	f.mux = http.NewServeMux()
	Register(f.mux, Deps{PublicURL: rosterPublicURL, OrdinaryGrades: newOrdinaryGrades(f.st, sources, transport),
		Proof:   &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
		Machine: &requests.Machine{ServicesByAccount: map[string]string{rosterAccount: rosterService}},
	})
	return f
}

func (f *rosterFixture) do(t *testing.T, method, target string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body)).WithContext(t.Context())
	req.Header.Set("Proof", f.sign(method, req.URL.EscapedPath()))
	out := httptest.NewRecorder()
	f.mux.ServeHTTP(out, req)
	return out
}

func (f *rosterFixture) roster(t *testing.T) (OrdinaryGradeRoster, map[string]json.RawMessage) {
	t.Helper()
	out := f.do(t, http.MethodGet, rosterInstalls, nil)
	var roster OrdinaryGradeRoster
	var raw map[string]json.RawMessage
	if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &roster) != nil || json.Unmarshal(out.Body.Bytes(), &raw) != nil {
		t.Fatalf("roster = %d %s", out.Code, out.Body)
	}
	return roster, raw
}

func (f *rosterFixture) admit(t *testing.T, at time.Time, run int) ordinarygrade.InstallAdmission {
	t.Helper()
	claim := ordinaryGradeTestInstallClaim(at)
	if run > 0 {
		claim.Install.RunUUID = fmt.Sprintf("%032x", run)
		claim.Install.Ref = fmt.Sprintf("refs/heads/sample-%d", run)
		claim.Install.Push.EventID += int64(run)
	}
	admission, err := f.st.ClaimOrdinaryGradeInstall(t.Context(), claim)
	if err != nil {
		t.Fatal(err)
	}
	return admission
}

func (f *rosterFixture) seedBudget(t *testing.T, remaining int) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if err := f.st.SeedOrdinaryGradeBudget(t.Context(), store.OrdinaryGradeRateReading{
		InstallationID: 123, ObservedAt: now.Add(-time.Second), ResetAt: now.Add(10 * time.Minute), Remaining: remaining,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *rosterFixture) recordProducer(t *testing.T, admission ordinarygrade.InstallAdmission, grade ordinarygrade.PendingGrade) {
	t.Helper()
	if _, err := f.st.Pool.Exec(t.Context(), `insert into ordinary_grade_producers
		(admission_id, run_id, job_id, producer_attempt, push, completed_at) values ($1, $2, $3, $4, $5, $6)`,
		admission.AdmissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push, grade.CompletedAt); err != nil {
		t.Fatal(err)
	}
}

// ledger reads the window's writer forwards and roster tip reads.
func (f *rosterFixture) ledger(t *testing.T) (forwards, rosterReads int) {
	t.Helper()
	if err := f.st.Pool.QueryRow(t.Context(), `select forwards, roster_reads from ordinary_grade_budgets where installation_id = 123`).Scan(&forwards, &rosterReads); err != nil {
		t.Fatal(err)
	}
	return forwards, rosterReads
}

func rosterRef(sha string) string {
	return fmt.Sprintf(`{"ref":"refs/heads/sample","object":{"type":"commit","sha":"%s"}}`, sha)
}

// A store read with no current admission is a verified empty population: 200 with an empty
// list of rows and no unavailable evidence. Only a failed read of the broker's own store is 503
// population_unknown.
func TestOrdinaryGradeEmptyPopulationIsAVerifiedEmptyRoster(t *testing.T) {
	f := newRosterFixture(t, nil)
	roster, raw := f.roster(t)
	if string(raw["rows"]) != "[]" || roster.PendingEvidenceUnavailable || raw["oldest_deferred"] != nil || len(f.calls) != 0 {
		t.Fatalf("roster of an empty population = %v, GitHub calls %v; want rows [] and pending_evidence_unavailable false", raw, f.calls)
	}
	if _, err := f.st.Pool.Exec(t.Context(), `alter table ordinary_grade_installs rename to ordinary_grade_installs_unreadable`); err != nil {
		t.Fatal(err)
	}
	out := f.do(t, http.MethodGet, rosterInstalls, nil)
	var body map[string]string
	if out.Code != http.StatusServiceUnavailable || json.Unmarshal(out.Body.Bytes(), &body) != nil || body["code"] != "population_unknown" {
		t.Fatalf("roster when the broker cannot read its store = %d %s; want 503 population_unknown", out.Code, out.Body)
	}
}

// A fresh admission has a row and a ticket, no pending grade and no unavailable evidence. The
// cutoff is the broker's clock in whole seconds. The tip read is one leased request when the tip
// is the installation push, and two when it moved: the moved tip's caller joins the row. Tip
// reads spend the installation's allowance and not the writer's forward ceiling.
func TestOrdinaryGradeRosterReadsTheTipUnderTheBudget(t *testing.T) {
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	admission := f.admit(t, at, 0)
	f.seedBudget(t, 6000)
	head, caller := admission.Install.Push.After, admission.Install.CallerBlob
	tip, tipCaller := strings.Repeat("7", 40), strings.Repeat("8", 40)
	f.upstream = func(uri string) (int, string) {
		if uri == rosterRefURI {
			return http.StatusOK, rosterRef(head)
		}
		return http.StatusNotFound, ""
	}
	before := time.Now()
	roster, raw := f.roster(t)
	if len(roster.Rows) != 1 || roster.PendingEvidenceUnavailable {
		t.Fatalf("fresh admission roster = %+v", roster)
	}
	row := roster.Rows[0]
	if row.ReadID == "" || row.PendingGrade != nil || strings.Contains(string(raw["rows"]), "pending_grade") ||
		row.PublicationBucket != "example-copies" || row.PublicationLayout != "ordinary-v1" ||
		len(row.CallerBlobs) != 1 || row.CallerBlobs[head] != caller {
		t.Fatalf("fresh admission row = %+v (%s)", row, raw["rows"])
	}
	if row.Cutoff.Nanosecond() != 0 || row.Cutoff.Before(before.Truncate(time.Second)) || row.Cutoff.After(time.Now()) {
		t.Fatalf("cutoff %v is not the roster's clock in whole seconds (roster started at %v)", row.Cutoff, before)
	}
	if roster.Remaining != 5999 || roster.WriterRemaining != 2000 {
		t.Fatalf("after one tip read remaining = %d, writer_remaining = %d; want 5999 and 2000: a tip read spends the installation allowance, not the writer's forwards", roster.Remaining, roster.WriterRemaining)
	}
	if forwards, reads := f.ledger(t); len(f.calls) != 1 || f.calls[0] != rosterRefURI || forwards != 0 || reads != 1 {
		t.Fatalf("tip read: calls %v, ledger forwards %d and roster reads %d; want one leased ref read", f.calls, forwards, reads)
	}
	contents := "/repos/example/grades/contents/.github/workflows/example.yml?ref=" + tip
	f.upstream = func(uri string) (int, string) {
		switch uri {
		case rosterRefURI:
			return http.StatusOK, rosterRef(tip)
		case contents:
			return http.StatusOK, fmt.Sprintf(`{"type":"file","path":".github/workflows/example.yml","sha":"%s"}`, tipCaller)
		}
		return http.StatusNotFound, ""
	}
	roster, _ = f.roster(t)
	forwards, reads := f.ledger(t)
	if len(roster.Rows) != 1 || roster.Rows[0].CallerBlobs[tip] != tipCaller || roster.Rows[0].CallerBlobs[head] != caller ||
		len(f.calls) != 3 || f.calls[2] != contents || forwards != 0 || reads != 3 || roster.WriterRemaining != 2000 {
		t.Fatalf("moved tip: roster %+v, calls %v, ledger forwards %d and roster reads %d", roster, f.calls, forwards, reads)
	}
}

// When the budget refuses the tip read, the admission is deferred: no row, no GitHub request,
// and no unavailable-evidence signal. The admission the budget allowed keeps its row. A
// deferred admission with a pending grade is the roster's oldest_deferred, so the writer still
// sees the age of the grade it waits on.
func TestOrdinaryGradeRosterDefersAnAdmissionTheBudgetRefuses(t *testing.T) {
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	first, second := f.admit(t, at, 1), f.admit(t, at, 2)
	older := ordinarygrade.PendingGrade{RunID: 71, JobID: 72, ProducerAttempt: 1, Push: first.Install.Push.After, CompletedAt: at.Add(10 * time.Second)}
	newer := ordinarygrade.PendingGrade{RunID: 81, JobID: 82, ProducerAttempt: 1, Push: second.Install.Push.After, CompletedAt: at.Add(20 * time.Second)}
	f.recordProducer(t, first, older)
	f.recordProducer(t, second, newer)
	// One lease above the reserve floor: the first tip read spends it, the second is refused.
	f.seedBudget(t, 5001)
	f.upstream = func(uri string) (int, string) {
		for _, a := range []ordinarygrade.InstallAdmission{first, second} {
			if uri == "/repos/example/grades/git/ref/heads/"+strings.TrimPrefix(a.Install.Ref, "refs/heads/") {
				return http.StatusOK, strings.Replace(rosterRef(a.Install.Push.After), "refs/heads/sample", a.Install.Ref, 1)
			}
		}
		return http.StatusNotFound, ""
	}
	roster, _ := f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != first.AdmissionID || roster.PendingEvidenceUnavailable || len(f.calls) != 1 {
		t.Fatalf("roster with one lease = %+v, calls %v; want the first row alone and no signal", roster, f.calls)
	}
	if deferred := roster.OldestDeferred; deferred == nil || deferred.RunUUID != second.Install.RunUUID || !deferred.PendingGrade.SameJob(newer) {
		t.Fatalf("oldest_deferred = %+v; want the budget-deferred run %s and its pending grade", deferred, second.Install.RunUUID)
	}
	if forwards, reads := f.ledger(t); forwards != 0 || reads != 1 {
		t.Fatalf("ledger forwards %d and roster reads %d; want one roster read", forwards, reads)
	}
}

// The pending grade is the newest producer an observation recorded without an import receipt.
// The same receipt again is 204; another journal reference is 409 import_conflict.
func TestOrdinaryGradeRosterPendingProducerAndImportConflict(t *testing.T) {
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	admission := f.admit(t, at, 0)
	f.seedBudget(t, 6000)
	head := admission.Install.Push.After
	f.upstream = func(uri string) (int, string) { return http.StatusOK, rosterRef(head) }
	older := ordinarygrade.PendingGrade{RunID: 90, JobID: 900, ProducerAttempt: 1, Push: head, CompletedAt: at.Add(time.Minute)}
	newer := ordinarygrade.PendingGrade{RunID: 90, JobID: 901, ProducerAttempt: 2, Push: head, CompletedAt: at.Add(2 * time.Minute)}
	f.recordProducer(t, admission, older)
	f.recordProducer(t, admission, newer)
	roster, _ := f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].PendingGrade == nil || !roster.Rows[0].PendingGrade.SameJob(newer) ||
		!roster.Rows[0].PendingGrade.CompletedAt.Equal(newer.CompletedAt) {
		t.Fatalf("pending grade = %+v, want the newest producer %+v", roster.Rows, newer)
	}
	importPath := rosterInstalls + "/" + admission.AdmissionID + "/observations/" + roster.Rows[0].ReadID + "/import"
	receipt := ordinarygrade.GradeImportReceipt{PendingGrade: newer, JournalSequence: 7, JournalGeneration: 20, JournalDigest: strings.Repeat("d", 64)}
	send := func(receipt ordinarygrade.GradeImportReceipt) *httptest.ResponseRecorder {
		wire, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		return f.do(t, http.MethodPost, importPath, wire)
	}
	if out := send(receipt); out.Code != http.StatusNoContent {
		t.Fatalf("import = %d %s", out.Code, out.Body)
	}
	if out := send(receipt); out.Code != http.StatusNoContent {
		t.Fatalf("same import again = %d %s", out.Code, out.Body)
	}
	conflict := receipt
	conflict.JournalSequence++
	out := send(conflict)
	var body map[string]string
	if out.Code != http.StatusConflict || json.Unmarshal(out.Body.Bytes(), &body) != nil || body["code"] != "import_conflict" {
		t.Fatalf("conflicting import = %d %s; want 409 import_conflict", out.Code, out.Body)
	}
	roster, _ = f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].PendingGrade != nil || roster.PendingEvidenceUnavailable {
		t.Fatalf("roster after the newest producer's import = %+v", roster)
	}
}

// Retirement is the writer's alone, takes no query or body, answers 204 every time for a stored
// admission and 403 for an unknown one. A retired admission has no row and no resume, and a newer
// admission of the same run is listed. The removed activation route is the router's 404.
func TestOrdinaryGradeRetireInstall(t *testing.T) {
	f := newRosterFixture(t, nil)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	admission := f.admit(t, at, 0)
	f.seedBudget(t, 6000)
	f.upstream = func(uri string) (int, string) { return http.StatusOK, rosterRef(admission.Install.Push.After) }
	roster, _ := f.roster(t)
	if len(roster.Rows) != 1 {
		t.Fatalf("roster before retirement = %+v", roster)
	}
	ticket := roster.Rows[0].ReadID
	if out := f.do(t, http.MethodGet, rosterInstalls+"/"+admission.AdmissionID+"/observations/"+ticket+"/activation", nil); out.Code != http.StatusNotFound ||
		out.Body.String() != "404 page not found\n" {
		t.Fatalf("removed activation route = %d %q; want the router's 404", out.Code, out.Body)
	}
	retire := rosterInstalls + "/" + admission.AdmissionID + "/retire"
	for _, tc := range []struct {
		target string
		body   []byte
		want   int
		code   string
	}{
		{target: retire + "?now=1", want: http.StatusBadRequest, code: "invalid_install_request"},
		{target: retire, body: []byte("{}"), want: http.StatusBadRequest, code: "invalid_install_request"},
		{target: rosterInstalls + "/" + strings.Repeat("f", 32) + "/retire", want: http.StatusForbidden, code: "install_unverified"},
		{target: retire, want: http.StatusNoContent},
		{target: retire, want: http.StatusNoContent},
	} {
		out := f.do(t, http.MethodPost, tc.target, tc.body)
		var body map[string]string
		if out.Code != tc.want || (tc.code != "" && (json.Unmarshal(out.Body.Bytes(), &body) != nil || body["code"] != tc.code)) {
			t.Fatalf("POST %s with %q = %d %s; want %d %s", tc.target, tc.body, out.Code, out.Body, tc.want, tc.code)
		}
	}
	roster, _ = f.roster(t)
	if len(roster.Rows) != 0 || roster.PendingEvidenceUnavailable {
		t.Fatalf("roster after retirement = %+v; want no row and no signal", roster)
	}
	newer := ordinaryGradeTestInstallClaim(at.Add(time.Second))
	newer.Install.OperationID, newer.Install.Push.EventID = "migration-two", 101
	successor, err := f.st.ClaimOrdinaryGradeInstall(t.Context(), newer)
	if err != nil {
		t.Fatal(err)
	}
	roster, _ = f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != successor.AdmissionID {
		t.Fatalf("roster after a newer admission = %+v; want the newer admission", roster)
	}
}
