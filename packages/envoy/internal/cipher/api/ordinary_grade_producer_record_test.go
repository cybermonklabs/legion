package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

// The broker records the grading producer that its own observation verified, and the next roster
// lists it as the admission's pending grade. Each case reads through the read service's forward
// path, so every successor settles through FinishOrdinaryGradeObservation and nothing else writes
// ordinary_grade_producers. A publication-only retry republishes an earlier result: its producer is
// the origin attempt's merge job, never the copy in the retry, so the retry keeps its grade.
func TestOrdinaryGradeObservationRecordsTheVerifiedProducer(t *testing.T) {
	t.Parallel()
	const (
		repo       = "/repos/example/grades"
		activity   = repo + "/activity?ref=refs/heads/sample&per_page=100"
		tip        = repo + "/git/ref/heads/sample"
		discovery  = repo + "/actions/workflows/11/runs?"
		run        = repo + "/actions/runs/90"
		first      = run + "/attempts/1"
		firstJobs  = first + "/jobs?per_page=100&page=1"
		retryJobs  = run + "/attempts/2/jobs?per_page=100&page=1"
		mergeSteps = `[{"number":8,"name":"Upload the grading result","status":"completed","conclusion":"success"},` +
			`{"number":9,"name":"Bind the uploaded grading result 81 sha256:` +
			"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd" + `","status":"completed","conclusion":"success"}]`
	)
	for _, tc := range []struct {
		name string
		// attempt is the run's latest attempt; reads are the forwarded targets after discovery.
		attempt int
		reads   []string
		// job and jobAttempt identify the merge job the producer record must name.
		job, jobAttempt int64
	}{
		{name: "completed merge", attempt: 1, reads: []string{run, firstJobs}, job: 71, jobAttempt: 1},
		{name: "publication-only retry keeps the origin attempt's merge", attempt: 2,
			reads: []string{run, retryJobs, first, firstJobs}, job: 71, jobAttempt: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := storetest.Open(t)
			now := time.Now().UTC().Truncate(time.Second)
			at := now.Add(-time.Minute)
			claim := ordinaryGradeTestInstallClaim(at)
			head, before := claim.Install.Push.After, claim.Install.Push.Before
			workflow := claim.Install.WorkflowSHA
			admission, err := st.ClaimOrdinaryGradeInstall(ctx, claim)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SeedOrdinaryGradeBudget(ctx, store.OrdinaryGradeRateReading{InstallationID: 123,
				ObservedAt: now.Add(-time.Second), ResetAt: now.Add(10 * time.Minute), Remaining: 6000}); err != nil {
				t.Fatal(err)
			}
			stamp := func(offset time.Duration) string { return at.Add(offset).Format(time.RFC3339) }
			runRow := func(attempt int, started time.Duration, referenced bool) string {
				row := fmt.Sprintf(`{"id":90,"run_number":23,"run_attempt":%d,"workflow_id":11,"path":".github/workflows/example.yml",`+
					`"head_branch":"sample","head_sha":"%s","event":"push","created_at":"%s","run_started_at":"%s",`+
					`"repository":{"id":42,"full_name":"example/grades"},"head_repository":{"id":42,"full_name":"example/grades"},`+
					`"status":"completed","conclusion":"success"`, attempt, head, stamp(time.Second), stamp(started))
				if referenced {
					row += fmt.Sprintf(`,"referenced_workflows":[{"path":"example/protected/.github/workflows/grade.yml@reviewed",`+
						`"ref":"refs/tags/reviewed","sha":"%s"}]`, workflow)
				}
				return row + "}"
			}
			job := func(id, attempt int, name, steps string, started, completed time.Duration) string {
				return fmt.Sprintf(`{"id":%d,"run_id":90,"run_attempt":%d,"head_sha":"%s","name":"%s","status":"completed",`+
					`"conclusion":"success","check_run_url":"https://api.github.com/repositories/42/check-runs/%d","steps":%s,`+
					`"started_at":"%s","completed_at":"%s"}`, id, attempt, head, name, id+100, steps, stamp(started), stamp(completed))
			}
			// Attempt 1 starts 1s after the push and its merge completes at 10s. The retry, attempt 2,
			// starts at 21s: GitHub copies the successful merge into it with the first attempt's times,
			// and only the publish job runs again.
			merge := job(71, 1, "grade / merge", mergeSteps, 5*time.Second, 10*time.Second)
			copied := job(205, 2, "grade / merge", mergeSteps, 5*time.Second, 10*time.Second)
			publish := job(72, 2, "grade / publish", `[{"number":5,"name":"Record retained grade publication","status":"completed","conclusion":"success"}]`,
				21*time.Second, 25*time.Second)
			answers := map[string]string{
				activity: fmt.Sprintf(`[{"id":100,"repository_id":42,"ref":"refs/heads/sample","before":"%s","after":"%s","activity_type":"push","timestamp":"%s"}]`,
					before, head, stamp(0)),
				tip:       fmt.Sprintf(`{"ref":"refs/heads/sample","object":{"type":"commit","sha":"%s"}}`, head),
				run:       runRow(tc.attempt, time.Duration(tc.attempt-1)*20*time.Second+time.Second, true),
				first:     runRow(1, time.Second, true),
				firstJobs: `{"total_count":1,"jobs":[` + merge + `]}`,
				retryJobs: `{"total_count":2,"jobs":[` + copied + "," + publish + `]}`,
			}
			transport := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
				uri := req.URL.RequestURI()
				body, ok := answers[uri]
				if strings.HasPrefix(uri, discovery) {
					body, ok = `{"total_count":1,"workflow_runs":[`+runRow(tc.attempt, time.Second, false)+`]}`, true
				}
				if !ok {
					t.Errorf("unexpected upstream URI %q", uri)
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
			})
			grades := newOrdinaryGrades(st, OrdinaryGradeSources{
				Writer:         OrdinaryGradeWriter{Service: "ordinary-writer", Issuer: "https://issuer.example", Subject: "grade-writer"},
				InstallationID: 123, PublicationBucket: "example-copies",
				AllowsRead: func(a ordinarygrade.InstallAdmission) bool { return a.AdmissionID == admission.AdmissionID },
				RepositoryToken: func(context.Context, int64, int64) (string, string, error) {
					return transportToken, "example/grades", nil
				},
			}, transport)

			roster, err := grades.Reads.Installs(ctx)
			if err != nil || len(roster.Rows) != 1 || roster.Rows[0].ReadID == "" || roster.Rows[0].PendingGrade != nil {
				t.Fatalf("first roster = %+v, %v; want one row with a ticket and no pending grade", roster, err)
			}
			ticket, cutoff := roster.Rows[0].ReadID, roster.Rows[0].Cutoff
			if answer, err := grades.Reads.Forward(ctx, admission.AdmissionID, ticket, activity); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("forward activity = %d, %v", answer.Status, err)
			}
			hints, err := grades.Reads.Runs(ctx, admission.AdmissionID, ticket, at, cutoff)
			if err != nil || len(hints) != 1 || hints[0].RunID != 90 || hints[0].Attempt != int64(tc.attempt) {
				t.Fatalf("runs = %+v, %v; want run 90 at attempt %d from discovery", hints, err, tc.attempt)
			}
			for _, target := range tc.reads {
				if answer, err := grades.Reads.Forward(ctx, admission.AdmissionID, ticket, target); err != nil || answer.Status != http.StatusOK {
					t.Fatalf("forward %s = %d, %v", target, answer.Status, err)
				}
			}

			want := ordinarygrade.PendingGrade{RunID: 90, JobID: tc.job, ProducerAttempt: tc.jobAttempt, Push: head,
				CompletedAt: at.Add(10 * time.Second)}
			producers, err := st.ReadOrdinaryGradePendingProducers(ctx, []string{admission.AdmissionID})
			if recorded, ok := producers[admission.AdmissionID]; err != nil || len(producers) != 1 || !ok || recorded != want {
				t.Fatalf("recorded producers = %+v, %v; want only %+v from the broker's own observation", producers, err, want)
			}
			next, err := grades.Reads.Installs(ctx)
			if err != nil || len(next.Rows) != 1 || next.Rows[0].PendingGrade == nil || *next.Rows[0].PendingGrade != want {
				t.Fatalf("next roster = %+v, %v; want the row's pending grade %+v", next, err, want)
			}
		})
	}
}
