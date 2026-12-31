package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func (r *backfillRig) stoppableIntake(window delivery.CIWindow) (stop func()) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	connect := func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{r.natsURL}, envoybustest.WithName(name))
	}
	halt, err := delivery.StartDedicatedCIIntake(ctx, connect, r.db.Pool, storetest.RawLeases(r.t, r.db.Pool), nil, window)
	if err != nil {
		cancel()
		r.t.Fatalf("start the CI intake: %v", err)
	}
	testwait.Until(r.t, "the intake's positions", func() (int, bool) {
		var count int
		err := r.db.Pool.QueryRow(ctx, `select count(*) from ci_event_positions where worker = 0 and durable = any($1)`,
			[]string{envoybustest.DispatchCICopiesPosition, cievidence.ReceiptsDurable, cievidence.NotificationsDurable}).Scan(&count)
		return count, err == nil && count == 3
	})
	stop = sync.OnceFunc(func() { cancel(); halt() })
	r.t.Cleanup(stop)
	return stop
}

func (r *backfillRig) repairStep() *cievents.RepairStep {
	r.t.Helper()
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ci-repair", PEM: r.env["DISPATCH_APP_PEM_B64"]}, r.github.url,
		githubapp.WithRateCounter(githubrate.NewCounter()), githubapp.WithUserAgent(ciRepairUserAgent))
	if err != nil {
		r.t.Fatal(err)
	}
	connection, err := envoybustest.Connect([]string{r.natsURL})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { envoybustest.Close(r.t, connection) })
	publisher := &lanerepair.Publisher{GitHub: client, Bus: connection, Readers: cievents.Readers(), RawStream: testnatsstream.NotificationsStream}
	return cievents.NewRepairStep(r.db.Pool, publisher, cievents.DefaultWaits, slog.Default(), metrics.New())
}

func (r *backfillRig) recordedGap() {
	r.t.Helper()
	r.deliverStatus(backfillSHA(9), "ci/after", "success", 9009, time.Now(), "legion-bot[bot]", 77)
	testwait.Until(r.t, "the intake to record the gap", func() (string, bool) {
		tag, err := r.db.Pool.Exec(r.t.Context(), `update ci_event_gaps set gap_from = gap_from - interval '5 minutes', gap_to = gap_to - interval '5 minutes'
			where closed_at is not null`)
		return fmt.Sprintf("%s, %v", tag, err), err == nil && tag.RowsAffected() == 1
	})
}

func (r *backfillRig) holdsRun(sha string, id int64) bool {
	r.t.Helper()
	record, err := cievents.Read(r.t.Context(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatal(err)
	}
	return slices.ContainsFunc(record.Runs, func(run cievidence.CheckRun) bool {
		return run.ID == id && run.Conclusion == cievidence.ConclusionFailure
	})
}

func (r *backfillRig) compared(step *cievents.RepairStep, sha string, lost int64) {
	r.t.Helper()
	testwait.Until(r.t, "the repair to read what the gap lost and to compare the commit", func() (string, bool) {
		step.Run(r.t.Context(), time.Now().Add(time.Minute))
		var state string
		if err := r.db.Pool.QueryRow(r.t.Context(), `select concat_ws('; ', (select json_agg(g)::text from ci_event_gaps g), (select json_agg(l)::text from ci_loss_recovery l),
			(select json_agg(c)::text from ci_silent_commits c), (select json_agg(e)::text from ci_head_evidence e where e.head_sha = $1))`, sha).Scan(&state); err != nil {
			return err.Error(), false
		}
		unproved, err := cievents.Unproved(r.t.Context(), r.db.Pool, backfillRepo, sha)
		return fmt.Sprintf("waits for its comparison %t, %v; %s", unproved, err, state), err == nil && !unproved && r.holdsRun(sha, lost)
	})
}

func (r *backfillRig) serve(generation int) (code int, out string) {
	r.t.Helper()
	var said bytes.Buffer
	code = runCILane(r.t.Context(), []string{"serve", "--generation", strconv.Itoa(generation)}, envGetter(r.env), nil, &said, &said, nil)
	return code, said.String()
}

func failedRun(sha, name string, id, suite, workflow int64, created time.Time) *fakeHead {
	head := &fakeHead{
		runs:         []map[string]any{fakeRunAt(id, suite, sha, name, actionsApp, created, created.Add(time.Second))},
		suites:       []map[string]any{fakeSuiteAt(suite, sha, 1, actionsApp, created)},
		workflowRuns: []map[string]any{fakeWorkflowRunAt(workflow, suite, sha, created)},
	}
	for _, object := range slices.Concat(head.runs, head.suites, head.workflowRuns) {
		object["conclusion"] = "failure"
	}
	return head
}

func (h *fakeHead) beside(sha, name string, id, suite, workflow int64, created time.Time) *fakeHead {
	return &fakeHead{
		runs:         append([]map[string]any{fakeRunAt(id, suite, sha, name, actionsApp, created, created.Add(time.Second))}, h.runs...),
		suites:       append([]map[string]any{fakeSuiteAt(suite, sha, 1, actionsApp, created)}, h.suites...),
		workflowRuns: append([]map[string]any{fakeWorkflowRunAt(workflow, suite, sha, created)}, h.workflowRuns...),
	}
}

func (r *backfillRig) storeWorkflowAt(sha, name string, id, suite, workflow int64, created time.Time) {
	r.t.Helper()
	r.storeRunAt(sha, id, suite, name, created)
	for _, table := range []string{"ci_check_suites", "ci_check_runs"} {
		r.exec(`update `+table+` set app_id = $1, app_slug = $2 where check_suite_id = $3`, actionsApp.id, actionsApp.slug, suite)
	}
	r.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion, run_started_at, updated_at,
			first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, $4, '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', $5, $6, now(), now(), now(), now(), 1, 1, $7)`,
		workflow, suite, backfillRepo, sha, created, created.Add(2*time.Minute), fmt.Sprintf("seeded-workflow-%d", workflow))
}

func (r *backfillRig) approve(number int, sha string) {
	r.t.Helper()
	r.exec(`insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ($1, $2, 'alice', 1, 'APPROVED', $3, now(), true)`, backfillRepo, number, sha)
}

func (r *backfillRig) lose(sha string, lost *fakeHead) {
	r.t.Helper()
	run := lost.runs[0]
	job := map[string]any{
		"id": run["id"], "run_id": lost.workflowRuns[0]["id"], "run_attempt": 1, "head_sha": sha, "name": run["name"], "status": "completed",
		"conclusion": run["conclusion"], "started_at": run["started_at"], "completed_at": run["completed_at"], "labels": []string{},
	}
	for event, object := range map[string]map[string]any{"check_suite": lost.suites[0], "workflow_run": lost.workflowRuns[0], "workflow_job": job, "check_run": run} {
		raw, err := json.Marshal(map[string]any{
			"action": "completed", event: object,
			"repository": map[string]any{"id": 1, "name": "widgets", "full_name": backfillRepo, "owner": map[string]any{"login": "acme"}},
			"sender":     map[string]any{"login": "github-actions[bot]", "id": 41898282},
		})
		if err != nil {
			r.t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			r.t.Fatal(err)
		}
		guid := fmt.Sprintf("lost-%s-%d", event, object["id"])
		item, copied := contracts.GithubCICopy(contracts.GithubEnvelopeInput{Event: event, Delivery: guid, Body: body, EventID: guid, TraceID: guid}, raw)
		if !copied {
			r.t.Fatalf("the %s has no copy on the CI lane", event)
		}
		item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
		data, err := json.Marshal(item)
		if err != nil {
			r.t.Fatal(err)
		}
		ack, err := r.js.PublishMsg(&nats.Msg{Subject: item.Topic, Data: data, Header: nats.Header{nats.MsgIdHdr: []string{item.DedupeKey}}})
		if err != nil || ack.Stream != cievidence.CopiesStream {
			r.t.Fatalf("publish the copy of the %s: ack=%+v, err=%v", event, ack, err)
		}
	}
	if err := r.js.PurgeStream(cievidence.CopiesStream); err != nil {
		r.t.Fatalf("lose the copies of a run: %v", err)
	}
}

func (r *backfillRig) resultsOf(number int, sha, name string) func() []string {
	r.t.Helper()
	options, _ := testserver.ResultsGitHubCountedOptions(r.t, map[string]bool{backfillRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Store = r.db
	handler, _, _, served := testserver.NewRegisteredTestServer(r.t, options)
	testserver.ProbeGitHubOf(r.t, served, backfillRepo)
	issue := testserver.IssueInRepository(r.t, handler, "RESGAP", backfillRepo, "A run that the lane lost")
	apitest.UploadDocument(r.t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+name+`"`))
	apitest.WriteHead(r.t, r.db, backfillRepo, number, sha, "open", issue.Key)
	return func() (states []string) {
		r.t.Helper()
		for _, route := range testserver.CiReadsRoutes {
			state := "none"
			if ci := route.Checks(r.t, handler, issue.Key)["c1"].CI; ci != nil {
				state = ci.State
			}
			states = append(states, state)
		}
		return states
	}
}

// A check passes, runs again and fails, and the lane loses that message with its receipt. A full backfill reads a head
// only where its record holds something open, so it skips one that reads whole. serve then refuses until the repair has
// compared the commit with GitHub, and the record that it switches to names the failed run. Control: SetServing without
// the number of the commits that wait.
func TestAFullBackfillAfterALaneGapReadsTheCheckRunThatTheGapLost(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		status, repairRead, activated, onlyNewer bool
		skipped                                  bool
	}{
		{name: "a head with check runs alone", skipped: true},
		{name: "a head whose status the gap holds (control)", status: true},
		{name: "a head whose status the repair read since the gap", status: true, repairRead: true, skipped: true},
		{name: "an activation after the gap, a fact older than it (control)", activated: true},
		{name: "an activation after the gap, each held fact newer than it", activated: true, onlyNewer: true, skipped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newBackfillRig(t, time.Now())
			rig.github.installation("acme", 7, 15000)
			stop := rig.stoppableIntake(delivery.CIWindow{})
			rig.proveReceiptCoverage()
			rig.exec(`delete from ci_receipt_debts`)
			rig.suspend(2, "gap-prepare")
			rig.activate(3, "gap-first")
			first, generation := rig.moveLaneControl(3, 2*time.Hour), 3
			const held, lost = int64(101), int64(102)
			head := backfillSHA(1)
			rig.openPR(1, head)
			rig.approve(1, head)
			heldAt, lostAt := first.Add(10*time.Minute), first.Add(20*time.Minute)
			if !tc.onlyNewer {
				rig.storeWorkflowAt(head, "build", held, 11, 21, heldAt)
			}
			if tc.status {
				rig.storeStatusAt(head, "ci/other", "success", 7001, heldAt)
			}
			stop()
			failed := failedRun(head, "build", lost, 12, 22, lostAt)
			rig.lose(head, failed)
			rig.startIntake()
			rig.recordedGap()
			if tc.repairRead {
				rig.exec(`update ci_commit_statuses set status_read_at = clock_timestamp() where head_sha = $1`, head)
			}
			if tc.activated {
				rig.suspend(4, "gap-suspend")
				rig.activate(5, "gap-second")
				second := rig.moveLaneControl(5, 30*time.Minute)
				generation = 5
				if tc.onlyNewer {
					heldAt = second.Add(10 * time.Minute)
					rig.storeWorkflowAt(head, "build", held, 11, 21, heldAt)
				}
			}
			onGitHub := failed.beside(head, "build", held, 11, 21, heldAt)
			if tc.status {
				onGitHub.statuses = []map[string]any{fakeStatusAt(7001, "ci/other", "success", heldAt, "legion-bot[bot]", 77)}
			}
			rig.github.head(head, onGitHub)

			code, out := rig.run("--steady-hour", "acme=5400")
			if code != 0 {
				t.Fatalf("the full run exited %d:\n%s", code, out)
			}
			serve, said := rig.serve(generation)
			t.Logf("the full run:\n%sci-lane serve exited %d: %s", out, serve, said)
			if read := rig.holdsRun(head, lost); read == tc.skipped || (serve != 0) != tc.skipped {
				t.Fatalf("after the full run (%d requests for the head) the record names the failed run %t, serve exits %d and the results routes say %v, want the run read %t",
					len(headRequests(rig.github.seen(), head)), read, serve, rig.resultsOf(1, head, "build")(), !tc.skipped)
			}
			if !tc.skipped {
				return
			}
			if !strings.Contains(said, "1 heads of open pull requests") {
				t.Errorf("serve refuses with %q, want the number of the heads that wait", said)
			}
			rig.compared(rig.repairStep(), head, lost)
			if serve, said := rig.serve(generation); serve != 0 || !rig.holdsRun(head, lost) {
				t.Errorf("after the comparison serve exits %d: %s", serve, said)
			}
			if says, want := rig.resultsOf(1, head, "build")(), []string{model.CIStateFail, model.CIStateFail}; !slices.Equal(says, want) {
				t.Errorf("once the lane serves the results routes say %v, want %v", says, want)
			}
		})
	}
}

// While the lane serves, the merge window reads the checks of an approved pull request as unread from the moment at which
// such a gap is recorded, and names the failed check after the comparison. Controls: the window's query without the clause;
// no question of the repair; the clause in ci_window_evidence_current, with which the view after the read is never stored.
func TestTheWindowNamesTheCheckThatALaneGapLost(t *testing.T) {
	rig := newBackfillRig(t, time.Now())
	rig.github.installation("acme", 7, 15000)
	window := delivery.CIWindow{Repos: []string{backfillRepo}}
	stop := rig.stoppableIntake(window)
	const held, lost = int64(101), int64(102)
	head, now := backfillSHA(1), time.Now()
	heldAt, lostAt := now.Add(-40*time.Minute), now.Add(-20*time.Minute)
	rig.exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{build}', now())`, backfillRepo)
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.db.Pool, nil, delivery.PullRequestHead{Repo: backfillRepo, Number: 1, HeadSHA: head, HeadRef: "feature",
		BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	if _, err := delivery.RecordWindowEnvelope(t.Context(), rig.db.Pool, window.Repos, fmt.Sprintf(
		`{"kind":"pr","action":"synchronize","repo":%q,"number":"1","head_sha":%q,"base_ref":"main","draft":"false"}`, backfillRepo, head)); err != nil {
		t.Fatal(err)
	}
	rig.approve(1, head)
	rig.storeWorkflowAt(head, "build", held, 11, 21, heldAt)
	for _, table := range []string{"ci_check_suites", "ci_check_runs", "ci_workflow_runs"} {
		rig.exec(`update `+table+` set stream_epoch = (select stream_epoch from ci_event_positions where durable = $1 and worker = 0)`,
			envoybustest.DispatchCICopiesPosition)
	}
	rig.exec(`update ci_lane_controls set serving = true, backfill_completed_at = clock_timestamp() where generation = 1`)
	if err := window.RecordHead(t.Context(), rig.db.Pool, cievents.StoreReader{Queryer: rig.db.Pool}, backfillRepo, head); err != nil {
		t.Fatal(err)
	}
	results := rig.resultsOf(1, head, "build")
	says := func(when, want string) {
		t.Helper()
		if got := results(); !slices.Equal(got, []string{want, want}) {
			t.Fatalf("%s the results routes say %v, want %s from each", when, got, want)
		}
	}
	checks := func() (failed []string, unread bool) {
		t.Helper()
		read, err := delivery.ReadWindow(t.Context(), rig.db.Pool, backfillRepo)
		if err != nil {
			t.Fatal(err)
		}
		if len(read.PullRequests) != 1 || read.PullRequests[0].Facts == nil {
			t.Fatalf("the window reads %+v, want the approved pull request", read.PullRequests)
		}
		facts := read.PullRequests[0].Facts
		return facts.FailedChecks, slices.Contains(facts.Unread, mergewindow.UnreadChecks)
	}
	if failed, unread := checks(); unread || len(failed) != 0 {
		t.Fatalf("before the gap the window reads the checks as unread %t, failed %v", unread, failed)
	}
	says("before the gap", model.CIStatePass)
	stop()
	failed := failedRun(head, "build", lost, 12, 22, lostAt)
	rig.lose(head, failed)
	rig.stoppableIntake(window)
	rig.recordedGap()
	if _, unread := checks(); !unread {
		t.Fatal("after the gap the window still reads the checks")
	}
	says("after the gap", model.CIStatePass)
	rig.github.head(head, failed.beside(head, "build", held, 11, 21, heldAt))
	rig.compared(rig.repairStep(), head, lost)
	testwait.Until(t, "the window to name the failed check", func() (string, bool) {
		failed, unread := checks()
		return fmt.Sprintf("unread %t, failed %v", unread, failed), !unread && slices.Equal(failed, []string{"build"})
	})
	says("after the comparison", model.CIStateFail)
}
