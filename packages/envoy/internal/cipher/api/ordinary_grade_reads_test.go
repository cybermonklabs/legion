package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

type ordinaryGradeClearanceFunc func(context.Context, string) (ordinarygrade.InstallClearance, int64, error)

func (read ordinaryGradeClearanceFunc) ReadInstallClearance(ctx context.Context, key string) (ordinarygrade.InstallClearance, int64, error) {
	return read(ctx, key)
}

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
		ProtectedWorkflowRef: "refs/tags/reviewed", EventType: "push", ClearanceGeneration: 9,
	}
}

func TestOrdinaryGradeAPIComposesScopedReadsWithDurableBudgetAndResume(t *testing.T) {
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
	at, cutoff := now.Add(-time.Minute), now.Add(-time.Second)
	claim := ordinaryGradeTestInstallClaim(at)
	head, caller, before := claim.Install.Push.After, claim.Install.CallerBlob, claim.Install.Push.Before
	admission, err := st.ClaimOrdinaryGradeInstall(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	seed := store.OrdinaryGradeRateReading{InstallationID: 123, ObservedAt: now.Add(-time.Second), ResetAt: now.Add(10 * time.Minute), Remaining: 6000}
	if err := st.SeedOrdinaryGradeBudget(ctx, seed); err != nil {
		t.Fatal(err)
	}

	calls, hintReads, tokenReads := 0, 0, 0
	activity := fmt.Sprintf(`[{"id":100,"repository_id":42,"ref":"refs/heads/sample","before":"%s","after":"%s","activity_type":"push","timestamp":"%s"}]`, before, head, at.Format(time.RFC3339))
	discovery := "/repos/example/grades/actions/workflows/11/runs?branch=sample&created=" + url.QueryEscape(at.Format(time.RFC3339)+".."+cutoff.Format(time.RFC3339)) + "&event=push&head_sha=" + head + "&page=1&per_page=100"
	discovered := fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":90,"run_number":23,"run_attempt":1,"workflow_id":11,"path":".github/workflows/example.yml","head_branch":"sample","head_sha":"%s","event":"push","created_at":"%s","repository":{"id":42,"full_name":"example/grades"},"head_repository":{"id":42,"full_name":"example/grades"},"status":"completed","conclusion":"success"}]}`, head, at.Format(time.RFC3339))
	transport := ordinaryGradeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		var debits, inFlight int
		if err := st.Pool.QueryRow(req.Context(), `select forwards, (select count(*) from ordinary_grade_budget_leases) from ordinary_grade_budgets where installation_id = 123`).Scan(&debits, &inFlight); err != nil {
			t.Fatal(err)
		}
		if debits != calls || inFlight != 1 || req.URL.Scheme != "https" || req.URL.Host != "api.github.com" || req.Method != "GET" || req.Header.Get("Authorization") != "Bearer "+transportToken {
			t.Fatalf("HTTP leg %d: debits %d, in flight %d, request %s %s", calls, debits, inFlight, req.Method, req.URL.RequestURI())
		}
		body, status := "", http.StatusOK
		switch req.URL.RequestURI() {
		case activityURI:
			body = activity
		case discovery:
			body = discovered
		case runURI:
			status = http.StatusNotFound
		case refURI:
			body = fmt.Sprintf(`{"ref":"refs/heads/sample","object":{"type":"commit","sha":"%s"}}`, head)
		default:
			t.Fatalf("unexpected upstream URI %q", req.URL.RequestURI())
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})
	generation := int64(9)
	clearanceClock := now
	replyClock := now
	supersedeOnToken := false
	clearance := ordinarygrade.InstallClearance{
		OperationID: "migration-one", Mode: ordinarygrade.InstallPodMigration, Identity: claim.Install.InstallIdentity,
		Pins: claim.Install.InstallPins, Actor: claim.Actor, Issuer: "fixture-clearance-issuer", PriorRevision: before,
		Change: "install_caller", RegistrationID: "fixture-registration", LockID: "fixture-lock",
		IssuedAt: at.Add(-time.Minute), ExpiresAt: now.Add(time.Minute),
	}
	sources := OrdinaryGradeSources{
		Writer: OrdinaryGradeWriter{Service: writer, Issuer: issuer, Subject: account}, InstallationID: 123,
		Installer: &ordinarygrade.InstallEngine{
			Now: func() time.Time { return clearanceClock },
			Policy: ordinarygrade.InstallPolicy{
				Allows: func(actor ordinarygrade.InstallActor, req ordinarygrade.InstallRequest) bool {
					return actor == claim.Actor && req == claim.Install.InstallRequest
				},
				GitHubInstallationID: 123, ProtectedWorkflow: claim.ProtectedWorkflow,
				ProtectedWorkflowRef: claim.ProtectedWorkflowRef, ClearanceIssuers: []string{"fixture-clearance-issuer"},
			},
			Clearance: ordinaryGradeClearanceFunc(func(_ context.Context, key string) (ordinarygrade.InstallClearance, int64, error) {
				if key != "clearance/v1/0123456789abcdef0123456789abcdef/migration-one.json" {
					t.Fatalf("unexpected clearance key %q", key)
				}
				return clearance, generation, nil
			}),
		},
		AllowsRead: func(_ context.Context, a ordinarygrade.InstallAdmission) (bool, error) {
			return a.AdmissionID == admission.AdmissionID, nil
		},
		ReadObservation: func(_ context.Context, a ordinarygrade.InstallAdmission) (OrdinaryGradeObservationInput, bool, error) {
			if a != admission {
				t.Fatalf("observation input fetched for %v", a.AdmissionID)
			}
			return OrdinaryGradeObservationInput{Cutoff: cutoff, Inventory: []byte("p1\n"), CallerBlobs: map[string]string{head: caller},
				PublicationBucket: "example-copies", PublicationLayout: "ordinary-v1"}, true, nil
		},
		ReadRuns: func(_ context.Context, a ordinarygrade.InstallAdmission, start, end time.Time, target string, limit int) ([]ordinarygrade.ForwardRunHint, bool, error) {
			hintReads++
			if a != admission || !start.Equal(at) || !end.Equal(cutoff) || target != "100" || limit != 33 {
				t.Fatalf("unbounded or crossed hint read: %s %v..%v target %q limit %d", a.AdmissionID, start, end, target, limit)
			}
			return []ordinarygrade.ForwardRunHint{}, hintReads == 1, nil
		},
		InstallationToken: func(_ context.Context, installation, repo int64) (string, error) {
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
			return transportToken, nil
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
		Clock:   clocktest.WithNow(clock.Real(), func() time.Time { return replyClock }),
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
	readTicket := func(remaining, writerRemaining int) string {
		t.Helper()
		var roster struct {
			Rows []struct {
				AdmissionID       string `json:"admission_id"`
				ReadID            string `json:"read_id"`
				ActivationCleared *bool  `json:"activation_cleared"`
				PublicationBucket string `json:"publication_bucket"`
				PublicationLayout string `json:"publication_layout"`
			} `json:"rows"`
			Remaining       int `json:"remaining"`
			WriterRemaining int `json:"writer_remaining"`
		}
		body := get(installs, 200, true)
		if err := json.Unmarshal(body, &roster); err != nil || len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != admission.AdmissionID ||
			roster.Rows[0].ReadID == "" || roster.Remaining != remaining || roster.WriterRemaining != writerRemaining {
			t.Fatalf("roster = %s, decode error %v", body, err)
		}
		if row := roster.Rows[0]; row.PublicationBucket != "example-copies" || row.PublicationLayout != "ordinary-v1" {
			t.Fatalf("roster does not contain the scoped publication pair: %s", body)
		}
		if roster.Rows[0].ActivationCleared != nil {
			t.Fatalf("unexpected activation clearance on roster %s", body)
		}
		return roster.Rows[0].ReadID
	}

	get(installs, 401, false)
	first := readTicket(6000, 2000)
	prefix := installs + "/" + admission.AdmissionID + "/observations/"
	firstPath := prefix + first
	runs := "?start=" + url.QueryEscape(at.Format(time.RFC3339)) + "&end=" + url.QueryEscape(cutoff.Format(time.RFC3339))
	get(firstPath+"/github"+runURI, 403, true)
	get(firstPath+"/activation", 403, true)
	request(http.MethodHead, firstPath+"/github"+activityURI, http.StatusMethodNotAllowed, true)
	if calls != 0 || tokenReads != 0 {
		t.Fatalf("HEAD used upstream resources: %d HTTP legs, %d token reads", calls, tokenReads)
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
	get(firstPath+"/runs"+runs, 503, true)
	checkActivation := func(wantReason string, expires *time.Time) {
		t.Helper()
		body := get(firstPath+"/activation", 200, true)
		var wire map[string]any
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatal(err)
		}
		var expectedExpiry any
		if expires != nil {
			expectedExpiry = expires.Format(time.RFC3339Nano)
		}
		if len(wire) != 4 || wire["admission_id"] != admission.AdmissionID ||
			wire["read_id"] != first || wire["reason"] != wantReason || wire["expires_at"] != expectedExpiry {
			t.Errorf("activation = %s, want reason %q and expiry %v", body, wantReason, expectedExpiry)
		}
	}
	get(firstPath+"/activation", 401, false)
	get(firstPath+"/activation?override=1", 400, true)
	checkActivation("", &clearance.ExpiresAt)
	replyClock = clearance.ExpiresAt
	checkActivation("activation_clearance_expired", nil)
	replyClock = now
	generation++
	checkActivation("activation_clearance_changed", nil)
	generation--
	clearanceClock = clearance.ExpiresAt
	checkActivation("activation_clearance_expired", nil)
	second := readTicket(5995, 1995)
	get(installs+"?admission="+admission.AdmissionID+"&observation="+second+"&previous="+first, 200, true)
	get(prefix+second+"/github"+activityURI, 200, true)
	if body := get(prefix+second+"/runs"+runs, 200, true); strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("verified empty run feed = %s", body)
	}
	third := readTicket(5994, 1994)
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
	awaitingDiscovery, err := f.RecordRunHints(held.Envelope, []ordinarygrade.ForwardRunHint{},
		&ordinarygrade.ForwardMissingRun{ActivityID: "100"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishOrdinaryGradeObservation(ctx, held, awaitingDiscovery); err != nil {
		t.Fatal(err)
	}
	get(thirdPath+"/github"+discovery, 403, true)
	if body := get(thirdPath+"/runs"+runs, 200, true); !strings.Contains(string(body), `"run_id":90`) {
		t.Fatalf("pending discovery did not return typed run hints: %s", body)
	}
	if calls != 8 || tokenReads != 8 || hintReads != 2 {
		t.Fatalf("upstream calls %d, token reads %d, hint reads %d", calls, tokenReads, hintReads)
	}
	fourth := readTicket(5992, 1992)
	inserted, err := st.Pool.Exec(ctx, `
		with extra as (
			insert into ordinary_grade_install_bindings (run_uuid, experiment_id, mlflow_experiment_id, repository, repository_id, ref)
			select lpad(to_hex(i), 32, '0'), 'inactive-' || i, 1, 'example/grades', 42, 'refs/heads/inactive-' || i
			from generate_series(1, 1000) as series(i)
			returning run_uuid, experiment_id, ref
		)
		insert into ordinary_grade_installs (run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor,
			install, installation_id, protected_workflow, protected_workflow_ref, event_type, clearance_generation)
		select b.run_uuid, a.operation_id, a.mode, a.repository_id, 1000 + row_number() over (order by b.run_uuid),
			a.pushed_at, a.actor, a.install || jsonb_build_object('run_uuid', b.run_uuid, 'experiment_id', b.experiment_id, 'ref', b.ref),
			a.installation_id, a.protected_workflow, a.protected_workflow_ref, a.event_type, a.clearance_generation
		from extra b cross join ordinary_grade_installs a where a.admission_id = $1`, admission.AdmissionID)
	if err != nil || inserted.RowsAffected() != 1000 {
		t.Fatalf("ineligible fixture installs = %d, %v; want 1000", inserted.RowsAffected(), err)
	}
	roster, err := newOrdinaryGrades(st, sources, transport).Reads.Installs(ctx)
	if err != nil || len(roster.Rows) != 1 || roster.Rows[0].AdmissionID != admission.AdmissionID {
		t.Errorf("roster after 1000 ineligible admissions = %d rows, %v; want one exact admission", len(roster.Rows), err)
	}
	supersedeOnToken = true
	get(prefix+fourth+"/github"+activityURI, 403, true)
	if calls != 8 || tokenReads != 9 {
		t.Fatalf("after supersession in token lookup: %d outbound legs, %d token reads", calls, tokenReads)
	}
}

func TestOrdinaryGradeRunsFindsSupersededHeadInSavedObservations(t *testing.T) {
	const (
		root     = "/repos/example/grades"
		activity = root + "/activity?ref=refs/heads/sample&per_page=100"
		ref      = root + "/git/ref/heads/sample"
	)
	ctx := t.Context()
	st := storetest.Open(t)
	now := time.Now().UTC().Truncate(time.Second)
	at, cutoff := now.Add(-time.Minute), now.Add(-time.Second)
	claim := ordinaryGradeTestInstallClaim(at)
	admission, err := st.ClaimOrdinaryGradeInstall(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedOrdinaryGradeBudget(ctx, store.OrdinaryGradeRateReading{
		InstallationID: claim.InstallationID, ObservedAt: cutoff, ResetAt: now.Add(time.Minute), Remaining: 6000,
	}); err != nil {
		t.Fatal(err)
	}

	row := func(id int64, before, after string, at time.Time) map[string]any {
		return map[string]any{"id": id, "ref": claim.Install.Ref, "before": before, "after": after, "activity_type": "push", "timestamp": at}
	}
	oldHead := claim.Install.Push.After
	intermediate, firstTip := strings.Repeat("1", 40), strings.Repeat("2", 40)
	secondTip, currentTip := strings.Repeat("3", 40), strings.Repeat("4", 40)
	firstBoundary := row(102, intermediate, firstTip, at.Add(2*time.Second))
	secondBoundaryAt := at.Add(3 * time.Second)
	secondBoundary := row(103, firstTip, secondTip, secondBoundaryAt)
	currentBoundaryAt := at.Add(4 * time.Second)
	currentBoundary := row(104, secondTip, currentTip, currentBoundaryAt)
	rows := []map[string]any{firstBoundary, row(101, oldHead, intermediate, at.Add(time.Second)),
		row(100, claim.Install.Push.Before, oldHead, at)}
	tip := firstTip
	var feed []ordinarygrade.ForwardRunHint
	service := &ordinaryGradeReadService{
		store: st,
		sources: OrdinaryGradeSources{
			InstallationID: claim.InstallationID,
			AllowsRead: func(_ context.Context, got ordinarygrade.InstallAdmission) (bool, error) {
				return got == admission, nil
			},
			ReadRuns: func(_ context.Context, _ ordinarygrade.InstallAdmission, start, end time.Time, target string, limit int) ([]ordinarygrade.ForwardRunHint, bool, error) {
				if !start.Equal(secondBoundaryAt) || !end.Equal(cutoff) || target != "104" || limit != 33 {
					t.Fatalf("unexpected feed scope %v..%v, target %s, limit %d", start, end, target, limit)
				}
				return feed, false, nil
			},
			InstallationToken: func(_ context.Context, _, _ int64) (string, error) { return transportToken, nil },
		},
		transport: ordinaryGradeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			var answer any
			switch req.URL.RequestURI() {
			case activity:
				answer = rows
			case ref:
				answer = map[string]any{"ref": claim.Install.Ref, "object": map[string]any{"type": "commit", "sha": tip}}
			default:
				t.Fatalf("unexpected upstream request %s", req.URL.RequestURI())
			}
			body, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), ContentLength: int64(len(body))}, nil
		}),
	}
	ticket := func(previous string, position int64) string {
		t.Helper()
		newRow, err := ordinaryGradeRow(admission, OrdinaryGradeObservationInput{
			Cutoff: cutoff, Inventory: []byte("p1\n"), CallerBlobs: map[string]string{oldHead: claim.Install.CallerBlob},
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		readID, err := service.createTicket(ctx, ordinaryGradeRosterCandidate{scope: service.ticketScope(admission, newRow), row: newRow})
		if err != nil {
			t.Fatal(err)
		}
		if previous != "" {
			closed, err := service.ResumeOrdinaryGradeObservation(ctx, admission.AdmissionID, readID, previous)
			if err != nil || closed.Position != position {
				t.Fatalf("resume = %+v, %v, want position %d", closed, err, position)
			}
		}
		return readID
	}
	forward := func(ticket, target string) {
		t.Helper()
		if _, err := service.Forward(ctx, admission.AdmissionID, ticket, target); err != nil {
			t.Fatal(err)
		}
	}
	closeActivity := func(ticket string) {
		t.Helper()
		forward(ticket, ref)
		forward(ticket, activity)
	}

	first := ticket("", 0)
	forward(first, activity)
	closeActivity(first)
	if _, err := st.Pool.Exec(ctx, `update ordinary_grade_observations set expires_at = clock_timestamp() - interval '1 second'
		where observation_id = $1`, first); err != nil {
		t.Fatal(err)
	}

	second := ticket(first, 3)
	rows, tip = []map[string]any{secondBoundary, firstBoundary}, secondTip
	forward(second, activity)
	closeActivity(second)

	rows, tip = []map[string]any{currentBoundary, secondBoundary}, currentTip
	current := ordinarygrade.ForwardRunHint{RunID: 90, Attempt: 1, RepositoryID: claim.Install.RepositoryID,
		Ref: claim.Install.Ref, Revision: currentTip, WorkflowID: claim.Install.WorkflowID,
		Path: claim.Install.CallerPath, CreatedAt: currentBoundaryAt.Add(time.Second)}
	for _, test := range []struct {
		name, head string
		want       error
	}{
		{name: "unrecorded head", head: strings.Repeat("5", 40), want: ordinarygrade.ErrForwardUnknown},
		{name: "recorded superseded head", head: oldHead},
	} {
		t.Run(test.name, func(t *testing.T) {
			latest := ticket(second, 4)
			forward(latest, activity)
			late := current
			late.RunID, late.Revision = 91, test.head
			feed = []ordinarygrade.ForwardRunHint{late, current}
			checkRuns := func() {
				t.Helper()
				hints, err := service.Runs(ctx, admission.AdmissionID, latest, secondBoundaryAt, cutoff)
				if !errors.Is(err, test.want) || (test.want == nil && (len(hints) != 1 || hints[0] != current)) {
					t.Fatalf("runs = %+v, %v, want current run only or %v", hints, err, test.want)
				}
			}
			checkRuns()
			if _, err := service.Forward(ctx, admission.AdmissionID, latest, root+"/actions/runs/91"); !errors.Is(err, ordinarygrade.ErrForwardDenied) {
				t.Fatalf("exact read for the old run = %v, want denied", err)
			}
			closeActivity(latest)
			checkRuns()
		})
	}
}
