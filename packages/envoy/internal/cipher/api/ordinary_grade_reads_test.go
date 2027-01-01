package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

func ordinaryGradeTestInstallClaim(at time.Time) ordinarygrade.InstallClaim {
	head, caller, workflow := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	return ordinarygrade.InstallClaim{
		Install: ordinarygrade.AdmittedInstall{WorkflowID: 11, InstallRequest: ordinarygrade.InstallRequest{
			Mode: ordinarygrade.InstallPodMigration, OperationID: "migration-one",
			InstallIdentity: ordinarygrade.InstallIdentity{ExperimentID: "sample", MLflowExperimentID: 1,
				RunUUID: "0123456789abcdef0123456789abcdef", Repository: "example/grades", RepositoryID: 42,
				Ref: "refs/heads/sample", Start: head},
			InstallPins: ordinarygrade.InstallPins{Release: "grade-v1", ReleaseWrapper: head, ReleaseCommit: head,
				GradingImage: "example.invalid/grader@sha256:" + strings.Repeat("d", 64), WorkflowSHA: workflow,
				CallerPath: ".github/workflows/example.yml", CallerBlob: caller},
			Push: ordinarygrade.InstallPush{Before: strings.Repeat("e", 40), After: head, EventID: 100, Timestamp: at.Format(time.RFC3339)},
		}},
		Actor:          ordinarygrade.InstallActor{Kind: "pod", Subject: "fixture-installer"},
		InstallationID: 123, ProtectedWorkflow: "example/protected/.github/workflows/grade.yml",
		ProtectedWorkflowRef: "refs/tags/reviewed", EventType: "push",
	}
}

func TestOrdinaryGradeAPIComposesScopedReadsWithDurableBudgetAndResume(t *testing.T) {
	t.Parallel()
	const (
		installs    = "/v1/linux/ordinary/installs"
		publicURL   = "https://broker.example"
		issuer      = "https://issuer.example"
		writer      = "ordinary-writer"
		account     = "system:serviceaccount:example:grade-writer"
		activityURI = "/repos/example/grades/activity?ref=refs/heads/sample&per_page=100"
		refURI      = "/repos/example/grades/git/ref/heads/sample"
		runURI      = "/repos/example/grades/actions/runs/90"
	)
	ctx := t.Context()
	st := storetest.Open(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Minute)
	claim := ordinaryGradeTestInstallClaim(at)
	head, before := claim.Install.Push.After, claim.Install.Push.Before
	admission, err := st.ClaimOrdinaryGradeInstall(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	seed := store.OrdinaryGradeRateReading{InstallationID: 123, ObservedAt: now.Add(-time.Second), ResetAt: now.Add(10 * time.Minute), Remaining: 6000}
	if err := st.SeedOrdinaryGradeBudget(ctx, seed); err != nil {
		t.Fatal(err)
	}

	// calls counts every upstream request; rosterCalls counts the roster's tip reads among them,
	// which spend the installation allowance and not the writer's forwards.
	calls, rosterCalls, tokenReads := 0, 0, 0
	inRoster := false
	activity := fmt.Sprintf(`[{"id":100,"repository_id":42,"ref":"refs/heads/sample","before":"%s","after":"%s","activity_type":"push","timestamp":"%s"}]`, before, head, at.Format(time.RFC3339))
	// Discovery covers the push through the observation's cutoff, which is the roster's clock.
	discovery := "/repos/example/grades/actions/workflows/11/runs?branch=sample&created=" + url.QueryEscape(at.Format(time.RFC3339)+"..")
	discovered := fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":90,"run_number":23,"run_attempt":1,"workflow_id":11,"path":".github/workflows/example.yml","head_branch":"sample","head_sha":"%s","event":"push","created_at":"%s","repository":{"id":42,"full_name":"example/grades"},"head_repository":{"id":42,"full_name":"example/grades"},"status":"completed","conclusion":"success"}]}`, head, at.Format(time.RFC3339))
	discoveries := 0
	transport := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		calls++
		var debits, inFlight int
		if err := st.Pool.QueryRow(req.Context(), `select forwards + roster_reads, (select count(*) from ordinary_grade_budget_leases) from ordinary_grade_budgets where installation_id = 123`).Scan(&debits, &inFlight); err != nil {
			t.Fatal(err)
		}
		if debits != calls || inFlight != 1 || req.URL.Scheme != "https" || req.URL.Host != "api.github.com" || req.Method != "GET" || req.Header.Get("Authorization") != "Bearer "+transportToken {
			t.Fatalf("HTTP leg %d: debits %d, in flight %d, request %s %s", calls, debits, inFlight, req.Method, req.URL.RequestURI())
		}
		body, status := "", http.StatusOK
		switch uri := req.URL.RequestURI(); {
		case uri == activityURI:
			body = activity
		case strings.HasPrefix(uri, discovery):
			discoveries++
			body = discovered
		case uri == runURI:
			status = http.StatusNotFound
		case uri == refURI:
			if inRoster {
				rosterCalls++
			}
			body = fmt.Sprintf(`{"ref":"refs/heads/sample","object":{"type":"commit","sha":"%s"}}`, head)
		default:
			t.Fatalf("unexpected upstream URI %q", uri)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})
	supersedeOnToken := false
	sources := OrdinaryGradeSources{
		Writer: OrdinaryGradeWriter{Service: writer, Issuer: issuer, Subject: account}, InstallationID: 123,
		PublicationBucket: "example-copies",
		AllowsRead: func(a ordinarygrade.InstallAdmission) bool {
			return a.Install.RunUUID == admission.Install.RunUUID && a.Install.Ref == admission.Install.Ref
		},
		RepositoryToken: func(_ context.Context, installation, repo int64) (string, string, error) {
			tokenReads++
			if installation != 123 || repo != 42 {
				t.Fatalf("crossed token scope: %d/%d", installation, repo)
			}
			if supersedeOnToken {
				newClaim := claim
				newClaim.Install.OperationID = "migration-two"
				newClaim.Install.Push.EventID = 101
				newClaim.Install.Push.Timestamp = at.Add(time.Second).Format(time.RFC3339)
				if _, err := st.ClaimOrdinaryGradeInstall(ctx, newClaim); err != nil {
					t.Fatal(err)
				}
			}
			return transportToken, "example/grades", nil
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
		values (gen_random_uuid(),$1,'fixture',$2,'{}',now() + interval '1 hour') returning id::text`, writer, thumbprint).Scan(&launcher); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer)
		values (gen_random_uuid(),'pod','fixture',$1,$2,now() + interval '1 hour',$3,$4) returning id::text`, thumbprint, launcher, account, issuer).Scan(&enrollment); err != nil {
		t.Fatal(err)
	}
	enroller := &enroll.Service{Store: st}
	mux := http.NewServeMux()
	Register(mux, Deps{
		PublicURL: publicURL, OrdinaryGrades: newOrdinaryGrades(st, sources, transport),
		Proof:   &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
		Machine: &requests.Machine{ServicesByAccount: map[string]string{account: writer}},
	})
	request := func(method, path string, status int, authenticated bool) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, nil).WithContext(ctx)
		if authenticated {
			p, err := proof.Sign(key, enrollment, method, publicURL+req.URL.EscapedPath(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Proof", p)
		}
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s = %d %s, want %d", method, path, out.Code, out.Body, status)
		}
		return out.Body.Bytes()
	}
	get := func(path string, status int, authenticated bool) []byte {
		t.Helper()
		return request(http.MethodGet, path, status, authenticated)
	}
	// readTicket lists the roster and answers its one row's ticket and its runs query. Each roster
	// spends one leased read of the ref tip, which is the installation push, from the installation
	// allowance alone.
	readTicket := func() (string, string, string) {
		t.Helper()
		remaining, writerRemaining := 5999-calls, 2000-(calls-rosterCalls)
		var roster OrdinaryGradeRoster
		inRoster = true
		body := get(installs, 200, true)
		inRoster = false
		if err := json.Unmarshal(body, &roster); err != nil || len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != admission.AdmissionID ||
			roster.Rows[0].ReadID == "" || roster.Remaining != remaining || roster.WriterRemaining != writerRemaining {
			t.Fatalf("roster = %s, decode error %v; want remaining %d/%d", body, err, remaining, writerRemaining)
		}
		row := roster.Rows[0]
		if row.PublicationBucket != "example-copies" || row.PublicationLayout != "ordinary-v1" || row.PendingGrade != nil {
			t.Fatalf("roster row = %s", body)
		}
		window := url.QueryEscape(at.Format(time.RFC3339) + ".." + row.Cutoff.Format(time.RFC3339))
		runs := "?start=" + url.QueryEscape(at.Format(time.RFC3339)) + "&end=" + url.QueryEscape(row.Cutoff.Format(time.RFC3339))
		return row.ReadID, runs, discovery + strings.TrimPrefix(window, url.QueryEscape(at.Format(time.RFC3339)+"..")) +
			"&event=push&head_sha=" + head + "&page=1&per_page=100"
	}

	get(installs, 401, false)
	first, runs, _ := readTicket()
	prefix := installs + "/" + admission.AdmissionID + "/observations/"
	firstPath := prefix + first
	get(firstPath+"/github"+runURI, 403, true)
	request(http.MethodHead, firstPath+"/github"+activityURI, http.StatusMethodNotAllowed, true)
	if calls != 1 || tokenReads != 1 {
		t.Fatalf("HEAD used upstream resources: %d HTTP legs, %d token reads after the roster's tip read", calls, tokenReads)
	}
	get(firstPath+"/github"+activityURI, 200, true)
	get(firstPath+"/runs"+strings.Replace(runs, url.QueryEscape(at.Format(time.RFC3339)), url.QueryEscape(at.Add(-time.Second).Format(time.RFC3339)), 1), 403, true)
	if body := get(firstPath+"/runs"+runs, 200, true); !strings.Contains(string(body), `"run_id":90`) {
		t.Fatalf("missing discovered run: %s", body)
	}
	get(firstPath+"/github"+runURI, 503, true)
	get(firstPath+"/github"+runURI, 403, true)
	get(firstPath+"/github"+refURI, 200, true)
	get(firstPath+"/github"+activityURI, 200, true)
	second, runs, _ := readTicket()
	get(installs+"?admission="+admission.AdmissionID+"&observation="+second+"&previous="+first, 200, true)
	get(prefix+second+"/github"+activityURI, 200, true)
	get(prefix+second+"/runs"+runs, 200, true)
	third, runs, discoveryURI := readTicket()
	thirdPath := prefix + third
	get(thirdPath+"/github"+activityURI, 200, true)
	held, err := st.ReserveOrdinaryGradeObservation(ctx, admission.AdmissionID, third)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ordinarygrade.NewForward(held.Scope)
	if err != nil {
		t.Fatal(err)
	}
	awaitingDiscovery, err := f.RecordMissingRun(held.Envelope, "100")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishOrdinaryGradeObservation(ctx, held, awaitingDiscovery); err != nil {
		t.Fatal(err)
	}
	get(thirdPath+"/github"+discoveryURI, 403, true)
	if body := get(thirdPath+"/runs"+runs, 200, true); !strings.Contains(string(body), `"run_id":90`) {
		t.Fatalf("pending discovery did not return typed run hints: %s", body)
	}
	if calls != tokenReads || discoveries < 2 {
		t.Fatalf("upstream calls %d, token reads %d, discoveries %d", calls, tokenReads, discoveries)
	}
	fourth, _, _ := readTicket()
	inserted, err := st.Pool.Exec(ctx, `
		with extra as (
			insert into ordinary_grade_install_bindings (run_uuid, experiment_id, mlflow_experiment_id, repository, repository_id, ref)
			select lpad(to_hex(i), 32, '0'), 'inactive-' || i, 1, 'example/grades', 42, 'refs/heads/inactive-' || i
			from generate_series(1, 1000) as series(i)
			returning run_uuid, experiment_id, ref
		)
		insert into ordinary_grade_installs (run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor,
			install, installation_id, protected_workflow, protected_workflow_ref, event_type)
		select b.run_uuid, a.operation_id, a.mode, a.repository_id, 1000 + row_number() over (order by b.run_uuid),
			a.pushed_at, a.actor, a.install || jsonb_build_object('run_uuid', b.run_uuid, 'experiment_id', b.experiment_id, 'ref', b.ref),
			a.installation_id, a.protected_workflow, a.protected_workflow_ref, a.event_type
		from extra b cross join ordinary_grade_installs a where a.admission_id = $1`, admission.AdmissionID)
	if err != nil || inserted.RowsAffected() != 1000 {
		t.Fatalf("ineligible fixture installs = %d, %v; want 1000", inserted.RowsAffected(), err)
	}
	spent := calls
	roster, err := newOrdinaryGrades(st, sources, transport).Reads.Installs(ctx)
	if err != nil || len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != admission.AdmissionID || calls != spent+1 {
		t.Errorf("roster after 1000 ineligible admissions = %d rows, %v, %d upstream calls; want one exact admission and one tip read", len(roster.Rows), err, calls)
	}
	supersedeOnToken = true
	spent, tokens := calls, tokenReads
	get(prefix+fourth+"/github"+activityURI, 403, true)
	if calls != spent || tokenReads != tokens+1 {
		t.Fatalf("after supersession in token lookup: %d outbound legs, %d token reads", calls, tokenReads)
	}
}

// Both constructors refuse to assemble the read service without a RepositoryToken source: the
// roster could not check that a repository still has its admitted name, so the routes stay
// unavailable. With the source, they assemble it.
func TestNewOrdinaryGradesRequiresARepositoryTokenSource(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	sources := OrdinaryGradeSources{
		Writer:         OrdinaryGradeWriter{Service: "ordinary-writer", Issuer: "https://issuer.example", Subject: "grade-writer"},
		InstallationID: 123,
		AllowsRead:     func(ordinarygrade.InstallAdmission) bool { return true },
	}
	transport := roundtrip.Func(func(*http.Request) (*http.Response, error) {
		t.Error("a constructor made a GitHub request")
		return nil, io.EOF
	})
	if grades := NewOrdinaryGrades(st, sources); grades != nil {
		t.Errorf("NewOrdinaryGrades without RepositoryToken = %+v; want nil", grades)
	}
	if grades := newOrdinaryGrades(st, sources, transport); grades != nil {
		t.Errorf("newOrdinaryGrades without RepositoryToken = %+v; want nil", grades)
	}
	sources.RepositoryToken = func(context.Context, int64, int64) (string, string, error) {
		return transportToken, "example/grades", nil
	}
	if NewOrdinaryGrades(st, sources) == nil || newOrdinaryGrades(st, sources, transport) == nil {
		t.Errorf("constructors with RepositoryToken gave nil; want the read service")
	}
}
