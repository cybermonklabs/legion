package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
)

// rosterCaller sends a request to the fixture as one enrolled session.
type rosterCaller func(method, target string, body []byte) *httptest.ResponseRecorder

// session enrolls a session of kind on the fixture's store, with subject, issuer and operator (""
// stores none), and returns a caller that signs with its key.
func (f *rosterFixture) session(t *testing.T, kind, runtime, subject, issuer, operator string) rosterCaller {
	t.Helper()
	ctx := t.Context()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var launcher, enrollment string
	if err := f.st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(), nullif($1, ''), $2, $3, '{}', now() + interval '1 hour') returning id::text`,
		operator, runtime, thumbprint).Scan(&launcher); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer, operator)
		values (gen_random_uuid(), $1, $2, $3, $4, now() + interval '1 hour', nullif($5, ''), nullif($6, ''), nullif($7, '')) returning id::text`,
		kind, runtime, thumbprint, launcher, subject, issuer, operator).Scan(&enrollment); err != nil {
		t.Fatal(err)
	}
	return func(method, target string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, bytes.NewReader(body)).WithContext(t.Context())
		signed, err := proof.Sign(key, enrollment, method, rosterPublicURL+req.URL.EscapedPath(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Proof", signed)
		out := httptest.NewRecorder()
		f.mux.ServeHTTP(out, req)
		return out
	}
}

// POST /v1/linux/ordinary/installs/retire-request stores a configured installer's request that the
// writer retire the stored admission of a run whose install push it names, and the roster shows it
// on that admission's row. A session the configured-installer check refuses, the writer and a pod
// that acts for no person, as an experiment pod does, among them, is 403 install_unverified and
// stores nothing. A run with no such admission is 404 install_unknown, one with two is 409
// install_ambiguous, one whose such admission a later push superseded is 409 install_superseded,
// and a repeat answers the stored request unchanged. Every name and address here is invented.
//
// The fixture's ConfiguredInstaller is a stub that stands for the configured check: it admits the
// one operator below. So this test pins what the route does with the check's answer, and not the
// real allow-list. TestOrdinaryGradeAdmissionStatusesOverHTTP in
// packages/envoy/cmd/cipherd/ordinary_grade_admission_http_test.go pins that, through the broker's
// own check, for this route and for the admission route.
func TestOrdinaryGradeRetireRequestFromAConfiguredInstaller(t *testing.T) {
	t.Parallel()
	const (
		route       = rosterInstalls + "/retire-request"
		installer   = "operator@example.com"
		otherPerson = "another@example.com"
	)
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		// A stub of the configured check, which admits the installer alone.
		sources.ConfiguredInstaller = func(actor ordinarygrade.InstallActor) bool { return actor.Operator == installer }
	})
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	admission := f.admit(t, at, 0)
	run, push := admission.Install.RunUUID, admission.Install.Push.After
	f.seedBudget(t, 6000)
	f.upstream = func(string) (int, string) { return http.StatusOK, rosterRef(push) }
	body := func(run, push string) []byte { return []byte(fmt.Sprintf(`{"run_uuid":%q,"push":%q}`, run, push)) }
	code := func(out *httptest.ResponseRecorder) string {
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(out.Body.Bytes(), &refusal)
		return refusal.Code
	}
	stored := func() int {
		t.Helper()
		var count int
		if err := f.st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_installs where retire_requested_push is not null`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	rosterRows := func() []map[string]json.RawMessage {
		t.Helper()
		_, raw := f.roster(t)
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(raw["rows"], &rows); err != nil {
			t.Fatalf("roster rows %s: %v", raw["rows"], err)
		}
		return rows
	}

	if rows := rosterRows(); len(rows) != 1 || rows[0]["retire_requested"] != nil {
		t.Fatalf("roster before any retire request = %v; want one row with no retire_requested", rows)
	}

	asInstaller := f.session(t, "session", "installer-session", "", "", installer)
	writer := rosterCaller(func(method, target string, body []byte) *httptest.ResponseRecorder {
		return f.do(t, method, target, body)
	})
	for _, tc := range []struct {
		name   string
		caller rosterCaller
	}{
		{"the writer", writer},
		{"another person's session", f.session(t, "session", "another-session", "", "", otherPerson)},
		{"a pod that acts for no person, as an experiment pod does", f.session(t, "pod", "experiment-pod", "system:serviceaccount:example:experiment", rosterIssuer, "")},
	} {
		if out := tc.caller(http.MethodPost, route, body(run, push)); out.Code != http.StatusForbidden || code(out) != "install_unverified" {
			t.Errorf("retire request from %s = %d %s; want 403 install_unverified", tc.name, out.Code, out.Body)
		}
		if count := stored(); count != 0 {
			t.Fatalf("after the retire request from %s, %d admissions record one; want none", tc.name, count)
		}
	}

	for _, tc := range []struct {
		name   string
		target string
		body   []byte
		status int
		code   string
	}{
		{"an empty object", route, []byte(`{}`), http.StatusBadRequest, "invalid_install_request"},
		{"another member", route, []byte(fmt.Sprintf(`{"run_uuid":%q,"push":%q,"admission_id":%q}`, run, push, admission.AdmissionID)), http.StatusBadRequest, "invalid_install_request"},
		{"an upper-case push", route, body(run, strings.ToUpper(push)), http.StatusBadRequest, "invalid_install_request"},
		{"a short run UUID", route, body(run[1:], push), http.StatusBadRequest, "invalid_install_request"},
		{"a query", route + "?now=1", body(run, push), http.StatusBadRequest, "invalid_install_request"},
		{"a push no admission of the run has", route, body(run, strings.Repeat("f", 40)), http.StatusNotFound, "install_unknown"},
		{"a run with no admission", route, body(strings.Repeat("f", 32), push), http.StatusNotFound, "install_unknown"},
	} {
		if out := asInstaller(http.MethodPost, tc.target, tc.body); out.Code != tc.status || code(out) != tc.code {
			t.Errorf("retire request with %s = %d %s; want %d %s", tc.name, out.Code, out.Body, tc.status, tc.code)
		}
	}
	if count := stored(); count != 0 {
		t.Fatalf("after the refused retire requests, %d admissions record one; want none", count)
	}

	before := time.Now().UTC().Truncate(time.Second)
	first := asInstaller(http.MethodPost, route, body(run, push))
	var answer struct {
		AdmissionID     string `json:"admission_id"`
		RetireRequested struct {
			Push        string `json:"push"`
			RequestedAt string `json:"requested_at"`
		} `json:"retire_requested"`
	}
	if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &answer) != nil {
		t.Fatalf("retire request from the installer = %d %s; want 200", first.Code, first.Body)
	}
	requestedAt, err := time.Parse(time.RFC3339, answer.RetireRequested.RequestedAt)
	if answer.AdmissionID != admission.AdmissionID || answer.RetireRequested.Push != push || err != nil ||
		!strings.HasSuffix(answer.RetireRequested.RequestedAt, "Z") || requestedAt.Before(before) || requestedAt.After(time.Now()) ||
		!requestedAt.Equal(requestedAt.Truncate(time.Second)) {
		t.Errorf("retire request from the installer = %s; want admission %s, push %s and a UTC time in whole seconds from %s on",
			first.Body, admission.AdmissionID, push, before.Format(time.RFC3339))
	}
	var requestedBy string
	if err := f.st.Pool.QueryRow(ctx, `select retire_requested_by from ordinary_grade_installs where admission_id = $1`, admission.AdmissionID).Scan(&requestedBy); err != nil || requestedBy != installer {
		t.Errorf("the stored request names %q, %v; want the installer %s", requestedBy, err, installer)
	}
	if again := asInstaller(http.MethodPost, route, body(run, push)); again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Errorf("repeated retire request = %d %s; want 200 %s", again.Code, again.Body, first.Body)
	}

	rows := rosterRows()
	var shown OrdinaryGradeRetireRequested
	if len(rows) != 1 || rows[0]["retire_requested"] == nil || json.Unmarshal(rows[0]["retire_requested"], &shown) != nil ||
		shown.Push != push || !shown.RequestedAt.Equal(requestedAt) ||
		!strings.Contains(string(rows[0]["retire_requested"]), `"requested_at":"`+answer.RetireRequested.RequestedAt+`"`) {
		t.Errorf("roster after the retire request = %v; want its row with retire_requested %s, requested_at written as the answer wrote it", rows, answer.RetireRequested)
	}

	// Two admissions of one run with the same install push, as after a force-push back to the
	// first commit, are ambiguous: 409, and neither stores a request.
	twice := ordinaryGradeTestInstallClaim(at)
	twice.Install.RunUUID, twice.Install.Ref, twice.Install.Push.EventID = fmt.Sprintf("%032x", 2), "refs/heads/sample-2", 202
	if _, err := f.st.ClaimOrdinaryGradeInstall(ctx, twice); err != nil {
		t.Fatal(err)
	}
	twice.Install.OperationID, twice.Install.Push.EventID = "migration-two", 203
	twice.Install.Push.Timestamp = at.Add(time.Second).Format(time.RFC3339)
	if _, err := f.st.ClaimOrdinaryGradeInstall(ctx, twice); err != nil {
		t.Fatal(err)
	}
	if out := asInstaller(http.MethodPost, route, body(twice.Install.RunUUID, twice.Install.Push.After)); out.Code != http.StatusConflict || code(out) != "install_ambiguous" {
		t.Errorf("retire request for a run with two admissions of that push = %d %s; want 409 install_ambiguous", out.Code, out.Body)
	}
	if count := stored(); count != 1 {
		t.Errorf("after the ambiguous retire request, %d admissions record one; want the first alone", count)
	}

	// A later push of the run supersedes its first admission, which no roster lists any more, so
	// the writer would never see a request on it: a retire request naming the first admission's
	// install push is 409 install_superseded and stores nothing.
	superseded := ordinaryGradeTestInstallClaim(at)
	superseded.Install.RunUUID, superseded.Install.Ref, superseded.Install.Push.EventID = fmt.Sprintf("%032x", 3), "refs/heads/sample-3", 302
	if _, err := f.st.ClaimOrdinaryGradeInstall(ctx, superseded); err != nil {
		t.Fatal(err)
	}
	later := superseded
	later.Install.OperationID, later.Install.Push.EventID = "migration-later", 303
	later.Install.Push.Before, later.Install.Push.After = superseded.Install.Push.After, strings.Repeat("9", 40)
	later.Install.Push.Timestamp = at.Add(time.Second).Format(time.RFC3339)
	if _, err := f.st.ClaimOrdinaryGradeInstall(ctx, later); err != nil {
		t.Fatal(err)
	}
	if out := asInstaller(http.MethodPost, route, body(superseded.Install.RunUUID, superseded.Install.Push.After)); out.Code != http.StatusConflict || code(out) != "install_superseded" {
		t.Errorf("retire request naming a superseded admission's install push = %d %s; want 409 install_superseded", out.Code, out.Body)
	}
	if count := stored(); count != 1 {
		t.Errorf("after the retire request on a superseded admission, %d admissions record one; want the first alone", count)
	}
}
