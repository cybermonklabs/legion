package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	transportInstallationID = 123
	transportToken          = "synthetic-installation-token"
	transportStorageHost    = "productionresultssa4.blob.core.windows.net"
	transportSignedURL      = "https://" + transportStorageHost + "/actions-results/log?sig=synthetic-signed-location"
	transportActivity       = "/repos/example/grades/activity?ref=refs/heads/sample&per_page=100"
	transportProducer       = "/repos/example/grades/actions/jobs/71/steps/9/logs"
)

type ordinaryGradeTestBudget struct {
	t         *testing.T
	deadlines []time.Time
	reserves  int
	finishes  []store.OrdinaryGradeBudgetLease
	readings  []*store.OrdinaryGradeRateReading
	finish    func(context.Context, store.OrdinaryGradeBudgetLease) error
}

func (b *ordinaryGradeTestBudget) ReserveOrdinaryGradeBudget(_ context.Context, installationID int64) (store.OrdinaryGradeBudgetLease, error) {
	b.t.Helper()
	if installationID != transportInstallationID {
		b.t.Fatalf("reserved budget for installation %d", installationID)
	}
	index := b.reserves
	b.reserves++
	if index >= len(b.deadlines) {
		return store.OrdinaryGradeBudgetLease{}, &store.OrdinaryGradeBudgetError{Reason: "reserve_floor"}
	}
	return store.OrdinaryGradeBudgetLease{Deadline: b.deadlines[index]}, nil
}

func (b *ordinaryGradeTestBudget) FinishOrdinaryGradeBudget(ctx context.Context, lease store.OrdinaryGradeBudgetLease, reading *store.OrdinaryGradeRateReading) error {
	b.t.Helper()
	b.finishes = append(b.finishes, lease)
	b.readings = append(b.readings, reading)
	if b.finish != nil {
		return b.finish(ctx, lease)
	}
	return nil
}

type ordinaryGradeTestBody struct {
	io.Reader
	closed   bool
	closeErr error
}

func (b *ordinaryGradeTestBody) Close() error {
	b.closed = true
	return b.closeErr
}

type ordinaryGradeTestReader func([]byte) (int, error)

func (read ordinaryGradeTestReader) Read(p []byte) (int, error) { return read(p) }

type ordinaryGradeTransportFixture struct {
	t                     *testing.T
	forward               *ordinarygrade.Forward
	envelope              []byte
	started               time.Time
	activity, producerLog string
}

func newOrdinaryGradeTransportFixture(t *testing.T) *ordinaryGradeTransportFixture {
	t.Helper()
	boundary := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	head, blob, workflow := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	digest := strings.Repeat("d", 64)
	zero := strings.Repeat("0", 40)
	forward, err := ordinarygrade.NewForward(ordinarygrade.ForwardScope{
		AdmissionID: "admit-synthetic", ObservationID: "observe-synthetic", ExperimentID: "sample",
		Repository: "example/grades", RepositoryID: 42, Ref: "refs/heads/sample", WorkflowID: 11,
		CallerPath: ".github/workflows/example.yml", CallerBlob: blob,
		ProtectedWorkflow: "example/protected/.github/workflows/grade.yml", ProtectedWorkflowRef: "refs/tags/reviewed", WorkflowSHA: workflow,
		Cutoff:                  boundary.Add(9 * time.Second),
		Boundary:                ordinarygrade.ForwardPush{ID: "100", Before: zero, After: head, Type: "branch_creation", At: boundary},
		BoundaryPosition:        1,
		VerifiedCallerRevisions: map[string]string{head: blob}, GradingImages: []string{"example.invalid/grader@sha256:" + digest},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &ordinaryGradeTransportFixture{
		t: t, forward: forward, envelope: forward.InitialEnvelope(), started: boundary.Add(10 * time.Second),
		activity:    fmt.Sprintf(`[{"id":100,"ref":"refs/heads/sample","before":"%s","after":"%s","activity_type":"branch_creation","timestamp":"2026-01-01T00:00:01Z"}]`, zero, head),
		producerLog: fmt.Sprintf(`ordinary_grade.producer={"repository_id":42,"ref":"refs/heads/sample","revision":"%s","run_id":90,"workflow_path":".github/workflows/grade.yml","workflow_sha":"%s","producer_attempt":1,"check_run_id":171,"artifact_id":81,"grading_image":"example.invalid/grader@sha256:%s","grading_image_digest":"sha256:%s","artifact_zip_sha256":"%s","result_tar_sha256":"%s"}`+"\n", head, workflow, digest, digest, digest, digest),
	}
}

func (f *ordinaryGradeTransportFixture) permit(target string) ordinarygrade.ForwardPermit {
	f.t.Helper()
	p, err := f.forward.Authorize(f.envelope, ordinarygrade.ForwardRequest{
		AdmissionID: "admit-synthetic", ObservationID: "observe-synthetic", Method: http.MethodGet,
		Target: target, StartedAt: f.started,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *ordinaryGradeTransportFixture) observe(p ordinarygrade.ForwardPermit, answer ordinarygrade.ForwardResponse) ordinarygrade.ForwardResponse {
	f.t.Helper()
	next, filtered, err := f.forward.Observe(f.envelope, p, answer)
	if err != nil {
		f.t.Fatal(err)
	}
	f.envelope = next
	return filtered
}

func (f *ordinaryGradeTransportFixture) producerPermit() ordinarygrade.ForwardPermit {
	f.t.Helper()
	f.observe(f.permit(transportActivity), ordinarygrade.ForwardResponse{Status: http.StatusOK, Body: []byte(f.activity)})
	head, workflow, digest := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("d", 64)
	created := f.started.Add(-8 * time.Second)
	next, err := f.forward.RecordMissingRun(f.envelope, "100")
	if err != nil {
		f.t.Fatal(err)
	}
	f.envelope = next
	discovery, err := f.forward.DiscoveryTarget(f.envelope)
	if err != nil {
		f.t.Fatal(err)
	}
	run := fmt.Sprintf(`{"id":90,"run_number":23,"run_attempt":1,"workflow_id":11,"path":".github/workflows/example.yml","head_branch":"sample","head_sha":"%s","event":"push","created_at":"%s","repository":{"id":42,"full_name":"example/grades"},"head_repository":{"id":42,"full_name":"example/grades"},"status":"completed","conclusion":"success","referenced_workflows":[{"path":"example/protected/.github/workflows/grade.yml@reviewed","ref":"refs/tags/reviewed","sha":"%s"}]}`, head, created.Format(time.RFC3339), workflow)
	f.observe(f.permit(discovery), ordinarygrade.ForwardResponse{Status: http.StatusOK, Body: []byte(`{"total_count":1,"workflow_runs":[` + run + `]}`)})
	f.observe(f.permit("/repos/example/grades/actions/runs/90"), ordinarygrade.ForwardResponse{Status: http.StatusOK, Body: []byte(run)})
	jobs := fmt.Sprintf(`{"total_count":1,"jobs":[{"id":71,"run_id":90,"run_attempt":1,"head_sha":"%s","name":"grade / merge","status":"completed","conclusion":"success","check_run_url":"https://api.github.com/repositories/42/check-runs/171","steps":[{"number":8,"name":"Upload the grading result","status":"completed","conclusion":"success"},{"number":9,"name":"Bind the uploaded grading result 81 sha256:%s","status":"completed","conclusion":"success"}]}]}`, head, digest)
	f.observe(f.permit("/repos/example/grades/actions/runs/90/attempts/1/jobs?per_page=100&page=1"), ordinarygrade.ForwardResponse{Status: http.StatusOK, Body: []byte(jobs)})
	return f.permit(transportProducer)
}

func ordinaryGradeTestRate(remaining string) http.Header {
	now := time.Now().UTC().Truncate(time.Second)
	h := make(http.Header)
	h.Set("Date", now.Format(http.TimeFormat))
	h.Set("X-RateLimit-Resource", "core")
	h.Set("X-RateLimit-Limit", "15000")
	h.Set("X-RateLimit-Remaining", remaining)
	h.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(30*time.Minute).Unix(), 10))
	return h
}

func TestOrdinaryGradeTransportRefusesWithoutUpstream(t *testing.T) {
	t.Parallel()
	f := newOrdinaryGradeTransportFixture(t)
	p := f.permit(transportActivity)
	roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("refused request reached upstream")
		return nil, nil
	})
	for _, tc := range []struct {
		name     string
		token    string
		permit   ordinarygrade.ForwardPermit
		reserves int
	}{
		{name: "no permit", token: transportToken},
		{name: "no token", permit: p},
		{name: "exhausted budget", token: transportToken, permit: p, reserves: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			budget := &ordinaryGradeTestBudget{t: t}
			answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, tc.token, f.forward, tc.permit, roundTrip)
			var refusal *store.OrdinaryGradeBudgetError
			if tc.reserves == 0 && !errors.Is(err, ordinarygrade.ErrForwardDenied) ||
				tc.reserves == 1 && (!errors.As(err, &refusal) || refusal.Reason != "reserve_floor") {
				t.Fatalf("unexpected refusal: %v", err)
			}
			if answer.Status != 0 || remaining != 0 || budget.reserves != tc.reserves || len(budget.finishes) != 0 {
				t.Fatal("a refused request produced a response or changed the budget unexpectedly")
			}
		})
	}
}

func TestOrdinaryGradeTransportSettlesAnExpiredReservationWithoutForwarding(t *testing.T) {
	t.Parallel()
	f := newOrdinaryGradeTransportFixture(t)
	deadline := time.Now().Add(-time.Second)
	budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline}}
	roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("an expired reservation forwarded a request")
		return nil, nil
	})
	answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, f.permit(transportActivity), roundTrip)
	if !errors.Is(err, ordinarygrade.ErrForwardUnknown) || answer.Status != 0 || remaining != 0 ||
		budget.reserves != 1 || len(budget.finishes) != 1 || !budget.finishes[0].Deadline.Equal(deadline) || budget.readings[0] != nil {
		t.Fatalf("expired reservation = %v, reservations %d, settlements %d", err, budget.reserves, len(budget.finishes))
	}
}

// A lease's deadline is in real time, whatever clock bounds the caller's context. A context that
// the fake clock bounds reports its parent's deadline, not its own fake one (clocktest), so the
// attempt's own deadline at the lease's end is what ends the attempt: here its context ends about
// 100 ms after it starts, in real time, while the fake clock stands still and the caller's 45 s
// bound on it never ends.
func TestOrdinaryGradeAttemptEndsAtItsLeaseDeadlineUnderAFakeClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	readCtx, cancel := fake.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	deadline := time.Now().Add(100 * time.Millisecond)
	budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline}}
	attempt, err := startOrdinaryGradeHTTPAttempt(readCtx, budget, transportInstallationID)
	if err != nil {
		t.Fatalf("startOrdinaryGradeHTTPAttempt = %v; want an attempt under the lease", err)
	}
	defer attempt.cancel()
	if _, ended := testwait.Within(attempt.ctx.Done(), 5*time.Second); !ended {
		t.Fatal("the attempt's context did not end within 5 s of real time, with its lease's deadline 100 ms away and the fake clock standing still")
	}
	if err := attempt.ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the attempt's context ended with %v; want context.DeadlineExceeded", err)
	}
	if at, bounded := attempt.ctx.Deadline(); !bounded || !at.Equal(deadline) {
		t.Fatalf("the attempt's deadline = %s, %t; want the lease's %s", at, bounded, deadline)
	}
	if err := readCtx.Err(); err != nil {
		t.Fatalf("the caller's context ended with %v; want it live, since the fake clock did not move", err)
	}
}

func TestOrdinaryGradeTransportAdvancesAuthorizedActivity(t *testing.T) {
	t.Parallel()
	f := newOrdinaryGradeTransportFixture(t)
	permit := f.permit(transportActivity)
	deadline := time.Now().Add(time.Minute)
	budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline}}
	body := &ordinaryGradeTestBody{Reader: strings.NewReader(f.activity)}
	budget.finish = func(_ context.Context, _ store.OrdinaryGradeBudgetLease) error {
		if !body.closed {
			t.Fatal("settled GitHub lease before closing response")
		}
		return nil
	}
	calls := 0
	roundTrip := ordinaryGradeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet || req.URL.String() != "https://api.github.com"+transportActivity ||
			req.Header.Get("Authorization") != "Bearer "+transportToken || budget.reserves != 1 {
			t.Fatal("GitHub request did not use the exact permit and installation authentication after reserving")
		}
		if got, ok := req.Context().Deadline(); !ok || !got.Equal(deadline) {
			t.Fatalf("request deadline = %v, want %v", got, deadline)
		}
		header := ordinaryGradeTestRate("6372")
		header.Set("Set-Cookie", "synthetic-cookie=private")
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: body, ContentLength: int64(len(f.activity))}, nil
	})
	answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, permit, roundTrip)
	if err != nil || remaining != 6372 || calls != 1 || len(budget.finishes) != 1 {
		t.Fatalf("forward = %v, remaining %d, calls %d, settlements %d", err, remaining, calls, len(budget.finishes))
	}
	if reading := budget.readings[0]; reading == nil || reading.InstallationID != transportInstallationID || reading.Remaining != 6372 {
		t.Fatalf("settled with rate reading %+v", reading)
	}
	filtered := f.observe(permit, answer)
	if filtered.Header.Get("Content-Type") != "application/json" || answer.Header.Get("Set-Cookie") != "" {
		t.Fatal("activity evidence carried the wrong headers")
	}
	f.permit("/repos/example/grades/git/ref/heads/sample")
}

func TestOrdinaryGradeTransportDownloadUsesTwoDebits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		githubReading string
		wantRemaining int
	}{
		{name: "GitHub rate evidence", githubReading: "6341", wantRemaining: 6341},
		{name: "storage rate headers alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrdinaryGradeTransportFixture(t)
			p := f.producerPermit()
			deadline := time.Now().Add(time.Minute)
			budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline, deadline.Add(time.Minute)}}
			redirectBody := &ordinaryGradeTestBody{Reader: strings.NewReader("ignored redirect body")}
			storageBody := &ordinaryGradeTestBody{}
			budget.finish = func(_ context.Context, lease store.OrdinaryGradeBudgetLease) error {
				if !redirectBody.closed || !lease.Deadline.Equal(deadline) && !storageBody.closed {
					t.Fatal("settled lease before closing its response")
				}
				return nil
			}
			var calls int
			roundTrip := ordinaryGradeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if got, ok := req.Context().Deadline(); !ok || !got.Equal(deadline) {
					t.Fatalf("attempt %d deadline = %v, want %v", calls, got, deadline)
				}
				switch calls {
				case 1:
					if budget.reserves != 1 || req.URL.String() != "https://api.github.com"+transportProducer || req.Header.Get("Authorization") != "Bearer "+transportToken {
						t.Fatal("GitHub request lacked the exact permit, credentials or reservation")
					}
					header := make(http.Header)
					if tc.githubReading != "" {
						header = ordinaryGradeTestRate(tc.githubReading)
					}
					header.Set("Location", transportSignedURL)
					header.Set("Set-Cookie", "v=synthetic-cookie")
					return &http.Response{StatusCode: http.StatusFound, Header: header, Body: redirectBody}, nil
				case 2:
					if !redirectBody.closed || budget.reserves != 2 || len(budget.finishes) != 1 {
						t.Fatal("storage called before GitHub settlement and its own reservation")
					}
					if req.URL.String() != transportSignedURL || req.Method != http.MethodGet || len(req.Header) != 0 {
						t.Fatal("storage request changed the signed target or carried credentials")
					}
					reader := strings.NewReader(f.producerLog)
					storageBody.Reader = ordinaryGradeTestReader(func(p []byte) (int, error) {
						if got, ok := req.Context().Deadline(); !ok || !got.Equal(deadline) || req.Context().Err() != nil {
							t.Fatal("storage body lost the live request deadline")
						}
						return reader.Read(p)
					})
					header := ordinaryGradeTestRate("2")
					header.Set("Location", transportSignedURL)
					return &http.Response{StatusCode: http.StatusOK, Header: header, Body: storageBody}, nil
				default:
					t.Fatal("download made another HTTP attempt")
					return nil, nil
				}
			})
			answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, p, roundTrip)
			if err != nil || remaining != tc.wantRemaining || calls != 2 || len(budget.finishes) != 2 {
				t.Fatalf("download = %v, remaining %d, calls %d, settlements %d", err, remaining, calls, len(budget.finishes))
			}
			if (budget.readings[0] != nil) != (tc.githubReading != "") || budget.readings[1] != nil || len(answer.Header) != 0 {
				t.Fatal("storage supplied a rate observation or response headers")
			}
			f.observe(p, answer)
			f.permit("/repos/example/grades/actions/runs/90/artifacts?per_page=100&page=1")
		})
	}
}

func TestOrdinaryGradeTransportRefusesUnvalidatedDownloads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		locations      []string
		status         int
		wrongOperation bool
		wantReserve    int
	}{
		{name: "host outside GitHub's results accounts", locations: []string{"https://elsewhere.blob.core.windows.net/actions-results/log?sig=synthetic"}},
		{name: "container outside actions-results", locations: []string{"https://" + transportStorageHost + "/container/log?sig=synthetic"}},
		{name: "explicit port", locations: []string{"https://" + transportStorageHost + ":443/actions-results/log?sig=synthetic"}},
		{name: "insecure scheme", locations: []string{"http://" + transportStorageHost + "/actions-results/log?sig=synthetic"}},
		{name: "duplicate location", locations: []string{transportSignedURL, transportSignedURL}},
		{name: "unsupported redirect status", locations: []string{transportSignedURL}, status: http.StatusPermanentRedirect},
		{name: "wrong operation", locations: []string{transportSignedURL}, wrongOperation: true},
		{name: "exhausted storage budget", locations: []string{transportSignedURL}, status: http.StatusTemporaryRedirect, wantReserve: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrdinaryGradeTransportFixture(t)
			p := f.permit(transportActivity)
			if !tc.wrongOperation {
				p = f.producerPermit()
			}
			deadline := time.Now().Add(time.Minute)
			budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline}}
			body := &ordinaryGradeTestBody{Reader: strings.NewReader("ignored")}
			calls := 0
			roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if calls != 1 {
					t.Fatal("storage was contacted for a refused redirect")
				}
				status := tc.status
				if status == 0 {
					status = http.StatusFound
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Location": tc.locations}, Body: body}, nil
			})
			answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, p, roundTrip)
			wantReserve := max(1, tc.wantReserve)
			if err == nil || answer.Status != 0 || remaining != 0 || calls != 1 || budget.reserves != wantReserve || len(budget.finishes) != 1 || !body.closed {
				t.Fatalf("refusal = %v, calls %d, reservations %d, settlements %d", err, calls, budget.reserves, len(budget.finishes))
			}
			if tc.wantReserve == 2 {
				var refusal *store.OrdinaryGradeBudgetError
				if !errors.As(err, &refusal) || refusal.Reason != "reserve_floor" {
					t.Fatalf("storage budget refusal = %v", err)
				}
			}
		})
	}
}

func TestOrdinaryGradeTransportSettlesAfterBodyCancellation(t *testing.T) {
	t.Parallel()
	f := newOrdinaryGradeTransportFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deadline := time.Now().Add(time.Minute)
	budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline}}
	body := &ordinaryGradeTestBody{}
	budget.finish = func(cleanup context.Context, _ store.OrdinaryGradeBudgetLease) error {
		if ctx.Err() != context.Canceled || cleanup.Err() != nil || !body.closed {
			t.Fatal("cleanup was canceled or started before the response was closed")
		}
		if end, ok := cleanup.Deadline(); !ok || !end.Before(deadline) {
			t.Fatal("cleanup lacked a short deadline")
		}
		return nil
	}
	roundTrip := ordinaryGradeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		body.Reader = ordinaryGradeTestReader(func([]byte) (int, error) {
			if end, ok := req.Context().Deadline(); !ok || !end.Equal(deadline) || req.Context().Err() != nil {
				t.Fatal("GitHub body lost its live lease deadline")
			}
			cancel()
			return 0, req.Context().Err()
		})
		return &http.Response{StatusCode: http.StatusOK, Header: ordinaryGradeTestRate("6341"), Body: body}, nil
	})
	answer, remaining, err := forwardOrdinaryGradeWithTransport(ctx, budget, transportInstallationID, transportToken, f.forward, f.permit(transportActivity), roundTrip)
	if !errors.Is(err, ordinarygrade.ErrForwardUnknown) || answer.Status != 0 || remaining != 0 || len(budget.finishes) != 1 {
		t.Fatalf("canceled body result = %v, settlements %d", err, len(budget.finishes))
	}
	if reading := budget.readings[0]; reading == nil || reading.Remaining != 6341 {
		t.Fatalf("canceled body discarded its verified rate reading: %+v", reading)
	}
}

func TestOrdinaryGradeTransportRedactsFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		download     bool
		unsettledAt  int
		wantAttempts int
	}{
		{name: "GitHub connection error", wantAttempts: 1},
		{name: "storage connection error", download: true, wantAttempts: 2},
		{name: "GitHub settlement error", download: true, unsettledAt: 1, wantAttempts: 1},
		{name: "storage settlement error", download: true, unsettledAt: 2, wantAttempts: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrdinaryGradeTransportFixture(t)
			p := f.permit(transportActivity)
			if tc.download {
				p = f.producerPermit()
			}
			deadline := time.Now().Add(time.Minute)
			budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline, deadline}}
			unsafeError := errors.New(transportSignedURL + " " + transportToken)
			if tc.unsettledAt != 0 {
				budget.finish = func(context.Context, store.OrdinaryGradeBudgetLease) error {
					if len(budget.finishes) >= tc.unsettledAt {
						return unsafeError
					}
					return nil
				}
			}
			calls := 0
			roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if tc.download && calls == 1 {
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {transportSignedURL}}, Body: http.NoBody}, nil
				}
				if tc.unsettledAt != 0 {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(f.producerLog))}, nil
				}
				return nil, unsafeError
			})
			answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, p, roundTrip)
			wantErr := ordinarygrade.ErrForwardUnknown
			wantSettlements := tc.wantAttempts
			if tc.unsettledAt != 0 {
				wantErr = errOrdinaryGradeBudgetUnsettled
				wantSettlements++
			}
			if !errors.Is(err, wantErr) || strings.Contains(err.Error(), transportSignedURL) || strings.Contains(err.Error(), transportToken) ||
				answer.Status != 0 || remaining != 0 || calls != tc.wantAttempts || budget.reserves != tc.wantAttempts || len(budget.finishes) != wantSettlements {
				t.Fatal("failure leaked upstream data, used the wrong number of debits or settlements, repeated a request, or returned the wrong error")
			}
		})
	}
}

func TestOrdinaryGradeTransportRetriesOnlySettlement(t *testing.T) {
	t.Parallel()
	f := newOrdinaryGradeTransportFixture(t)
	deadline := time.Now().Add(time.Minute)
	budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline}}
	body := &ordinaryGradeTestBody{Reader: strings.NewReader(f.activity)}
	budget.finish = func(ctx context.Context, lease store.OrdinaryGradeBudgetLease) error {
		if ctx.Err() != nil || !lease.Deadline.Equal(deadline) || !body.closed {
			t.Fatal("settlement did not retry the exact ended attempt")
		}
		if len(budget.finishes) == 1 {
			return errors.New("transient settlement failure")
		}
		return nil
	}
	calls := 0
	roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Header: ordinaryGradeTestRate("6000"), Body: body}, nil
	})
	permit := f.permit(transportActivity)
	answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, permit, roundTrip)
	if err != nil || remaining != 6000 || calls != 1 || budget.reserves != 1 || len(budget.finishes) != 2 {
		t.Fatalf("forward = %v, remaining %d, upstream calls %d, debits %d, settlements %d", err, remaining, calls, budget.reserves, len(budget.finishes))
	}
	if reading := budget.readings[1]; reading == nil || reading.Remaining != 6000 {
		t.Fatalf("settlement retry lost the rate reading: %+v", reading)
	}
	f.observe(permit, answer)
}

func TestOrdinaryGradeTransportRejectsOversizeSuccess(t *testing.T) {
	t.Parallel()
	f := newOrdinaryGradeTransportFixture(t)
	p := f.permit(transportActivity)
	const overJSONLimit = (4 << 20) + 1
	for _, advertised := range []int64{-1, overJSONLimit} {
		budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{time.Now().Add(time.Minute)}}
		bytesRead := 0
		body := &ordinaryGradeTestBody{Reader: ordinaryGradeTestReader(func(buf []byte) (int, error) {
			bytesRead += len(buf)
			if bytesRead > overJSONLimit {
				t.Fatal("read more than the permit limit plus one byte")
			}
			return len(buf), nil
		})}
		roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: ordinaryGradeTestRate("5000"), Body: body, ContentLength: advertised}, nil
		})
		answer, _, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, p, roundTrip)
		if !errors.Is(err, ordinarygrade.ErrForwardUnknown) || len(answer.Body) != 0 || !body.closed || len(budget.finishes) != 1 {
			t.Fatalf("oversize response = %v, body bytes %d, settlements %d", err, len(answer.Body), len(budget.finishes))
		}
		if reading := budget.readings[0]; reading == nil || reading.Remaining != 5000 {
			t.Errorf("oversize response discarded its verified rate reading: %+v", reading)
		}
		if advertised == -1 && bytesRead != overJSONLimit || advertised != -1 && bytesRead != 0 {
			t.Fatalf("oversize response read %d bytes with declared length %d", bytesRead, advertised)
		}
	}
}

func TestOrdinaryGradeTransportSettlesRateOnNotFoundOrGone(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			f := newOrdinaryGradeTransportFixture(t)
			permit := f.permit(transportActivity)
			deadline := time.Now().Add(time.Minute)
			budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{deadline}}
			body := &ordinaryGradeTestBody{Reader: strings.NewReader(`{"message":"synthetic upstream failure"}`)}
			calls := 0
			roundTrip := ordinaryGradeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Header.Get("Authorization") != "Bearer "+transportToken || budget.reserves != 1 {
					t.Fatal("upstream attempt lacked installation authentication or its debit")
				}
				return &http.Response{StatusCode: status, Header: ordinaryGradeTestRate("5000"), Body: body}, nil
			})
			answer, _, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, permit, roundTrip)
			if err != nil || answer.Status != status || len(answer.Header) != 0 || len(answer.Body) != 0 || !body.closed {
				t.Fatalf("forward = status %d, headers %d, body bytes %d, closed %t, error %v", answer.Status, len(answer.Header), len(answer.Body), body.closed, err)
			}
			if _, _, err := f.forward.Observe(f.envelope, permit, answer); !errors.Is(err, ordinarygrade.ErrForwardUnknown) {
				t.Fatalf("observing upstream status %d = %v, want unknown evidence", status, err)
			}
			if calls != 1 || budget.reserves != 1 || len(budget.finishes) != 1 || !budget.finishes[0].Deadline.Equal(deadline) {
				t.Fatalf("upstream calls %d, debits %d, settled leases %+v", calls, budget.reserves, budget.finishes)
			}
			if reading := budget.readings[0]; reading == nil || reading.InstallationID != transportInstallationID || reading.Remaining != 5000 {
				t.Fatalf("settled with rate reading %+v, want 5000 remaining for installation %d", reading, transportInstallationID)
			}
		})
	}
}

func TestOrdinaryGradeTransportKeepsRateWhenBodyCloseFails(t *testing.T) {
	t.Parallel()
	f := newOrdinaryGradeTransportFixture(t)
	budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{time.Now().Add(time.Minute)}}
	body := &ordinaryGradeTestBody{Reader: strings.NewReader("private upstream body"), closeErr: errors.New("synthetic close failure")}
	roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusGone, Header: ordinaryGradeTestRate("5000"), Body: body}, nil
	})
	answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, f.permit(transportActivity), roundTrip)
	if !errors.Is(err, ordinarygrade.ErrForwardUnknown) || answer.Status != 0 || remaining != 0 || !body.closed ||
		budget.reserves != 1 || len(budget.finishes) != 1 {
		t.Fatalf("close failure returned status %d and remaining %d with %d debits and %d settlements: %v",
			answer.Status, remaining, budget.reserves, len(budget.finishes), err)
	}
	if reading := budget.readings[0]; reading == nil || reading.Remaining != 5000 {
		t.Fatalf("close failure discarded its verified rate reading: %+v", reading)
	}
}

func TestOrdinaryGradeTransportIgnoresUnverifiedRateHeaders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(http.Header)
	}{
		{name: "wrong resource", change: func(h http.Header) { h.Set("X-RateLimit-Resource", "search") }},
		{name: "duplicate count", change: func(h http.Header) { h.Add("X-RateLimit-Remaining", "6341") }},
		{name: "duplicate case variant", change: func(h http.Header) { h["x-ratelimit-remaining"] = []string{"6341"} }},
		{name: "noncanonical count", change: func(h http.Header) { h.Set("X-RateLimit-Remaining", "+6341") }},
		{name: "count exceeds limit", change: func(h http.Header) { h.Set("X-RateLimit-Remaining", "15001") }},
		{name: "missing observation time", change: func(h http.Header) { h.Del("Date") }},
		{name: "expired reset", change: func(h http.Header) { h.Set("X-RateLimit-Reset", "1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrdinaryGradeTransportFixture(t)
			budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{time.Now().Add(time.Minute)}}
			roundTrip := ordinaryGradeRoundTripFunc(func(*http.Request) (*http.Response, error) {
				header := ordinaryGradeTestRate("6341")
				tc.change(header)
				return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(f.activity))}, nil
			})
			p := f.permit(transportActivity)
			answer, remaining, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, p, roundTrip)
			if err != nil || remaining != 0 || len(budget.readings) != 1 || budget.readings[0] != nil {
				t.Fatalf("unverified rate header produced rate evidence or stopped forwarding: %v, remaining %d", err, remaining)
			}
			f.observe(p, answer)
		})
	}
}

// GitHub's own answer to a forwarded read is GitHub's, not a refusal of the broker: the 404 of a
// deleted ref and the 410 of an expired archive are counted served under their HTTP status and
// reach the writer as GitHub gave them, so they raise no alert on the broker's refusals. The
// broker's own refusal on the same route is still counted refused.
func TestOrdinaryGradeForwardCountsGitHubsAnswerAsServed(t *testing.T) {
	t.Parallel()
	forward := ordinaryGradeWriterRoutes()[3]
	for _, tc := range []struct {
		name    string
		status  int
		err     error
		counted string
	}{
		{"GitHub's 404", http.StatusNotFound, nil, `broker_answers_total{outcome="served",code="HTTP_404"`},
		{"GitHub's 410", http.StatusGone, nil, `broker_answers_total{outcome="served",code="HTTP_410"`},
		{"the broker's own refusal", http.StatusForbidden, ordinarygrade.ErrForwardDenied, `broker_answers_total{outcome="refused",code="install_unverified"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := newOrdinaryGradeBackendProbe()
			probe.forward, probe.err = ordinarygrade.ForwardResponse{Status: tc.status}, tc.err
			s, writer := ordinaryGradeProbeServer(probe)
			registry := metrics.New()
			handler := answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				forward.serve(s, w, r, writer)
			}), answer.NewAnswers(registry))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, forward.request())
			if w.Code != tc.status || tc.err == nil && w.Body.Len() != 0 {
				t.Fatalf("the forward answered %d %q; want %d as GitHub gave it", w.Code, w.Body, tc.status)
			}
			scrape := httptest.NewRecorder()
			registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			answers := scrape.Body.String()
			if !strings.Contains(answers, tc.counted) || strings.Count(answers, "broker_answers_total{") != 1 {
				t.Fatalf("the answer was counted\n%s\nwant it counted %s alone", answers, tc.counted)
			}
		})
	}
}
