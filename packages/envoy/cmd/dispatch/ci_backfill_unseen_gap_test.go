//go:build testhooks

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

	"github.com/jackc/pgx/v5/pgxpool"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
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

const (
	gapRepairSession = "gap-repair"
	noPush           = "No push is needed"
)

func (r *backfillRig) repairStep(github string) *cievents.RepairStep {
	r.t.Helper()
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ci-repair", PEM: r.env["DISPATCH_APP_PEM_B64"]}, github,
		githubapp.WithRateCounter(githubrate.NewCounter()), githubapp.WithUserAgent(ciRepairUserAgent))
	if err != nil {
		r.t.Fatal(err)
	}
	connection, err := envoybustest.Connect([]string{r.natsURL})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { envoybustest.Close(r.t, connection) })
	config := r.db.Pool.Config()
	config.ConnConfig.RuntimeParams["application_name"] = gapRepairSession
	pool, err := pgxpool.NewWithConfig(r.t.Context(), config)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(pool.Close)
	publisher := &lanerepair.Publisher{GitHub: client, Bus: connection, Readers: cievents.Readers()}
	log := slog.New(slog.NewTextHandler(r.t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
	return cievents.NewRepairStep(store.NewPool(pool), publisher, cievents.DefaultWaits, log, metrics.New())
}

func (r *backfillRig) steadyEvents() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	var publisher sync.WaitGroup
	publisher.Go(func() {
		every := time.NewTicker(200 * time.Millisecond)
		defer every.Stop()
		for id := int64(50_000); ; id++ {
			if _, _, err := r.publishStatus(backfillSHA(8), "ci/steady", "success", id, time.Now(), "legion-bot[bot]", 77); err != nil && ctx.Err() == nil {
				r.t.Errorf("publish an event of another commit: %v", err)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-every.C:
			}
		}
	})
	r.t.Cleanup(func() { cancel(); publisher.Wait() })
}

func (r *backfillRig) noteWhoClosesAGap() {
	r.t.Helper()
	r.exec(`create table gap_closers (session text)`)
	r.exec(`create function note_gap_closer() returns trigger language plpgsql as $$
		begin insert into public.gap_closers values (current_setting('application_name')); return null; end $$`)
	r.exec(`create trigger note_gap_closer after update on ci_event_gaps for each row
		when (old.closed_at is null and new.closed_at is not null) execute function note_gap_closer()`)
}

func (r *backfillRig) onlyTheRepairClosedTheGap() {
	r.t.Helper()
	var closers []string
	if err := r.db.Pool.QueryRow(r.t.Context(), `select coalesce(array_agg(session), '{}') from gap_closers`).Scan(&closers); err != nil {
		r.t.Fatal(err)
	}
	if !slices.Equal(closers, []string{gapRepairSession}) {
		r.t.Fatalf("the sessions %q closed a gap, want the repair alone and once", closers)
	}
}

func (r *backfillRig) recordedGapWithoutReceipts() {
	r.t.Helper()
	r.deliverStatus(backfillSHA(9), "ci/after", "success", 9009, time.Now(), "legion-bot[bot]", 77)
	testwait.Until(r.t, "the intake to be past the gap for longer than it waits for quiet", func() (string, bool) {
		var state string
		var past bool
		err := r.db.Pool.QueryRow(r.t.Context(), `select coalesce(string_agg(format('gap to %s closed %s, applied %s', g.gap_to, g.closed_at, p.last_applied_published_at), '; '), 'no gap'),
			count(*) filter (where g.closed_at is null and p.last_applied_published_at > g.gap_to + interval '7 seconds') = 1
			from ci_event_gaps g join ci_event_positions p on p.durable = $1 and p.worker = 0 and p.stream_epoch = g.stream_epoch`,
			envoybustest.DispatchCICopiesPosition).Scan(&state, &past)
		return fmt.Sprintf("%s, %v", state, err), err == nil && past
	})
	r.exec(`update ci_loss_recovery set earliest_at = earliest_at - interval '1 hour'`)
	r.repairStep("http://127.0.0.1:1").Run(r.t.Context(), time.Now().Add(time.Minute))
	r.onlyTheRepairClosedTheGap()
	r.exec(`update ci_event_gaps set gap_from = gap_from - interval '5 minutes', gap_to = gap_to - interval '5 minutes'`)
}

func (r *backfillRig) record(sha string) cievents.Head {
	r.t.Helper()
	record, err := cievents.Read(r.t.Context(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatal(err)
	}
	return record
}

func (r *backfillRig) holdsRun(sha string, id int64) bool {
	r.t.Helper()
	return slices.ContainsFunc(r.record(sha).Runs, func(run cievidence.CheckRun) bool {
		return run.ID == id && run.Conclusion == cievidence.ConclusionFailure
	})
}

func (r *backfillRig) compared(step *cievents.RepairStep, sha string, lost int64) {
	r.t.Helper()
	testwait.Until(r.t, "the repair to read what the gap lost and to compare the commit", func() (string, bool) {
		step.Run(r.t.Context(), time.Now().Add(10*time.Second))
		var state string
		if err := r.db.Pool.QueryRow(r.t.Context(), `select concat_ws('; ', (select json_agg(g)::text from ci_event_gaps g), (select json_agg(l)::text from ci_loss_recovery l),
			(select json_agg(p)::text from ci_event_positions p), (select json_agg(c)::text from ci_silent_commits c), (select json_agg(e)::text from ci_head_evidence e where e.head_sha = $1))`, sha).Scan(&state); err != nil {
			return err.Error(), false
		}
		unproved, err := cievents.Unproved(r.t.Context(), r.db.Pool, backfillRepo, sha)
		return fmt.Sprintf("waits for its comparison %t, %v; %s", unproved, err, state), err == nil && !unproved && r.holdsRun(sha, lost)
	})
}

func (r *backfillRig) serve(generation int) (code int, out string) {
	r.t.Helper()
	var said bytes.Buffer
	code = runCILane(r.t.Context(), []string{"serve", "--generation", strconv.Itoa(generation)}, envGetter(r.env), nil, &said, &said, ciLaneHooks{})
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

func (r *backfillRig) windowWatches(window delivery.CIWindow, head string) {
	r.t.Helper()
	r.exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{build}', now())`, backfillRepo)
	if err := delivery.UpsertPullRequestHead(r.t.Context(), r.db.Pool, nil, delivery.PullRequestHead{Repo: backfillRepo, Number: 1, HeadSHA: head, HeadRef: "feature",
		BaseRef: "main", State: "open"}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := delivery.RecordWindowEnvelope(r.t.Context(), r.db.Pool, window.Repos, fmt.Sprintf(
		`{"kind":"pr","action":"synchronize","repo":%q,"number":"1","head_sha":%q,"base_ref":"main","draft":"false"}`, backfillRepo, head)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *backfillRig) windowRecords(window delivery.CIWindow, head string) {
	r.t.Helper()
	if err := window.RecordHead(r.t.Context(), r.db.Pool, cievents.StoreReader{Queryer: r.db.Pool}, backfillRepo, head); err != nil {
		r.t.Fatal(err)
	}
}

func (r *backfillRig) windowReads() (facts *delivery.WindowFacts, unread bool, line string) {
	r.t.Helper()
	read, err := delivery.ReadWindow(r.t.Context(), r.db.Pool, backfillRepo)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(read.PullRequests) != 1 || read.PullRequests[0].Facts == nil {
		r.t.Fatalf("the window reads %+v, want the approved pull request", read.PullRequests)
	}
	snapshot, err := delivery.NewAttributor().WithMergeWindow([]string{backfillRepo}).LoadWindowSnapshot(r.t.Context(), r.db.Pool, backfillRepo, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, head := range mergewindow.Evaluate(snapshot, nil).Heads {
		for _, pull := range head.PullRequests {
			line += pull.Line
		}
	}
	if line == "" {
		r.t.Fatalf("the window says nothing of the pull request: %+v", snapshot.PullRequests)
	}
	facts = read.PullRequests[0].Facts
	return facts, slices.Contains(facts.Unread, mergewindow.UnreadChecks), line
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

// A check passes, runs again and fails, and the lane loses that message. The gap is older than the receipts' stream, so
// no receipt can name what it lost. A full backfill reads a head only where its record holds something open, so it skips
// one that reads whole. serve then refuses until the repair has compared the commit with GitHub, and the record that it
// switches to names the failed run. A lost run from before the activation holds its commit as unread once the comparison has
// stored it, so only a full run after the comparison ends that. Events of another commit come all the time after the gap,
// so the intake never sees the quiet in which it closes one: the repair has to. Controls: SetServing without the number of
// the commits that wait; the repair closes no gap.
func TestAFullBackfillAfterALaneGapReadsTheCheckRunThatTheGapLost(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		status, repairRead, activated, onlyNewer bool
		skipped, comparedFirst                   bool
	}{
		{name: "a head with check runs alone", skipped: true},
		{name: "a head whose status the gap holds (control)", status: true},
		{name: "a head whose status the repair read since the gap", status: true, repairRead: true, skipped: true},
		{name: "the lost run is older than the activation, a held fact too (control)", activated: true},
		{name: "the lost run is older than the activation, each held fact newer", activated: true, onlyNewer: true, skipped: true},
		{name: "the lost run is older than the activation, compared before the full backfill", activated: true, onlyNewer: true, comparedFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newBackfillRig(t, time.Now())
			rig.github.installation("acme", 7, 15000)
			stop := rig.stoppableIntake(delivery.CIWindow{})
			rig.proveReceiptCoverage()
			rig.exec(`delete from ci_receipt_debts`)
			rig.exec(`delete from ci_lane_copy_first`)
			rig.suspend(2, "gap-prepare")
			rig.activate(3, "gap-first")
			first, generation := rig.moveLaneControl(3, 2*time.Hour).Truncate(time.Second), 3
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
			rig.noteWhoClosesAGap()
			rig.steadyEvents()
			rig.startIntake()
			rig.recordedGapWithoutReceipts()
			if tc.repairRead {
				rig.exec(`update ci_commit_statuses set status_read_at = clock_timestamp(), known_at = clock_timestamp(),
					known_status_created_at = created_at, known_status_id = status_id where head_sha = $1`, head)
			}
			if tc.activated {
				rig.suspend(4, "gap-suspend")
				rig.activate(5, "gap-second")
				second := rig.moveLaneControl(5, 30*time.Minute).Truncate(time.Second)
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
			if tc.comparedFirst {
				rig.compared(rig.repairStep(rig.github.url), head, lost)
				if record := rig.record(head); record.Whole() {
					t.Fatalf("after the comparison the record %+v is whole, want it held by the activation", record)
				}
			}

			code, out := rig.run("--steady-hour", "acme=5400")
			if code != 0 {
				t.Fatalf("the full run exited %d:\n%s", code, out)
			}
			serve, said := rig.serve(generation)
			t.Logf("the full run:\n%sci-lane serve exited %d: %s", out, serve, said)
			if read := rig.holdsRun(head, lost); read == tc.skipped || (serve != 0) != tc.skipped {
				t.Fatalf("after the full run (%d requests for the head) the record names the failed run %t and misses %+v, serve exits %d and the results routes say %v, want the run read %t",
					len(headRequests(rig.github.seen(), head)), read, rig.record(head).Missing, serve, rig.resultsOf(1, head, "build")(), !tc.skipped)
			}
			if !tc.skipped {
				if says, want := rig.resultsOf(1, head, "build")(), []string{model.CIStateFail, model.CIStateFail}; tc.comparedFirst && !slices.Equal(says, want) {
					t.Errorf("after the full run the results routes say %v, want %v; the record misses %+v", says, want, rig.record(head).Missing)
				}
				return
			}
			if !strings.Contains(said, "1 heads of open pull requests") {
				t.Errorf("serve refuses with %q, want the number of the heads that wait", said)
			}
			rig.compared(rig.repairStep(rig.github.url), head, lost)
			if serve, said := rig.serve(generation); serve != 0 || !rig.holdsRun(head, lost) {
				t.Errorf("after the comparison serve exits %d: %s", serve, said)
			}
			results := rig.resultsOf(1, head, "build")
			if tc.activated {
				if says, want := results(), []string{model.CIStateUnread, model.CIStateUnread}; !slices.Equal(says, want) {
					t.Errorf("with a run from before the activation the results routes say %v, want %v", says, want)
				}
				window := delivery.CIWindow{Repos: []string{backfillRepo}}
				rig.windowWatches(window, head)
				rig.windowRecords(window, head)
				facts, unread, line := rig.windowReads()
				t.Logf("with a run from before the activation the window reads %v and says: %s", facts.NotPassedChecks, line)
				if held := facts.NotPassedChecks["build"]; unread || !strings.HasPrefix(held, "unread: ") || strings.Contains(held+line, noPush) {
					t.Errorf("with a run from before the activation the window reads all checks as unread %t, build as %q and says %q, want build alone unread and no word against a push",
						unread, held, line)
				}
				if code, out := rig.run("--steady-hour", "acme=5400"); code != 0 {
					t.Fatalf("the further full run exited %d:\n%s", code, out)
				}
			}
			if says, want := results(), []string{model.CIStateFail, model.CIStateFail}; !slices.Equal(says, want) {
				t.Errorf("once the lane serves the results routes say %v, want %v; the record misses %+v", says, want, rig.record(head).Missing)
			}
			rig.onlyTheRepairClosedTheGap()
		})
	}
}

// While the lane serves, the merge window reads the checks of an approved pull request as unread from the moment at which
// such a gap is recorded, and names the failed check after the comparison. Events of another commit come all the time after
// the gap. Controls: the window's query without the clause; no question of the repair; the clause in ci_window_evidence_current, with which the view after the read is never stored.
func TestTheWindowNamesTheCheckThatALaneGapLost(t *testing.T) {
	rig := newBackfillRig(t, time.Now())
	rig.github.installation("acme", 7, 15000)
	window := delivery.CIWindow{Repos: []string{backfillRepo}}
	stop := rig.stoppableIntake(window)
	const held, lost = int64(101), int64(102)
	head, now := backfillSHA(1), time.Now()
	heldAt, lostAt := now.Add(-40*time.Minute), now.Add(-20*time.Minute)
	rig.windowWatches(window, head)
	rig.approve(1, head)
	rig.storeWorkflowAt(head, "build", held, 11, 21, heldAt)
	for _, table := range []string{"ci_check_suites", "ci_check_runs", "ci_workflow_runs"} {
		rig.exec(`update `+table+` set stream_epoch = (select stream_epoch from ci_event_positions where durable = $1 and worker = 0)`,
			envoybustest.DispatchCICopiesPosition)
	}
	rig.exec(`update ci_lane_controls set serving = true, backfill_completed_at = clock_timestamp() where generation = 1`)
	rig.windowRecords(window, head)
	results := rig.resultsOf(1, head, "build")
	says := func(when, want string) {
		t.Helper()
		if got := results(); !slices.Equal(got, []string{want, want}) {
			t.Fatalf("%s the results routes say %v, want %s from each", when, got, want)
		}
	}
	if facts, unread, _ := rig.windowReads(); unread || len(facts.FailedChecks) != 0 {
		t.Fatalf("before the gap the window reads the checks as unread %t, failed %v", unread, facts.FailedChecks)
	}
	says("before the gap", model.CIStatePass)
	stop()
	failed := failedRun(head, "build", lost, 12, 22, lostAt)
	rig.lose(head, failed)
	rig.noteWhoClosesAGap()
	rig.steadyEvents()
	rig.stoppableIntake(window)
	rig.recordedGapWithoutReceipts()
	if _, unread, line := rig.windowReads(); !unread {
		t.Fatal("after the gap the window still reads the checks")
	} else if !strings.Contains(line, noPush) {
		t.Errorf("after the gap the window says %q, want %q in it", line, noPush)
	}
	says("after the gap", model.CIStatePass)
	rig.github.head(head, failed.beside(head, "build", held, 11, 21, heldAt))
	rig.compared(rig.repairStep(rig.github.url), head, lost)
	testwait.Until(t, "the window to name the failed check", func() (string, bool) {
		facts, unread, _ := rig.windowReads()
		return fmt.Sprintf("unread %t, failed %v", unread, facts.FailedChecks), !unread && slices.Equal(facts.FailedChecks, []string{"build"})
	})
	says("after the comparison", model.CIStateFail)
	rig.onlyTheRepairClosedTheGap()
}

func (h *fakeHead) goesOn() *fakeHead {
	for _, object := range slices.Concat(h.runs, h.suites, h.workflowRuns) {
		object["status"], object["conclusion"] = "in_progress", ""
	}
	for _, run := range h.runs {
		run["completed_at"] = nil
	}
	return h
}

func (r *backfillRig) holdsAnswersAboutRuns() (release func()) {
	r.t.Helper()
	r.exec(`create function hold_run_answer() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(7102); return new; end $$`)
	r.exec(`create trigger hold_run_answer before insert on applied_deliveries for each row when (new.effect = 'ci_check_run') execute function hold_run_answer()`)
	hold, err := r.db.Pool.Begin(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	release = sync.OnceFunc(func() { _ = hold.Rollback(context.Background()) })
	r.t.Cleanup(release)
	if _, err := hold.Exec(r.t.Context(), `select pg_advisory_xact_lock(7102)`); err != nil {
		r.t.Fatal(err)
	}
	return release
}

// A run of an open head still goes on, so after a gap only a whole read of the commit whose answers are applied proves
// it. The answer about the run is the last one that the repair brings, and no other follows. While the real intake holds
// it unacknowledged, a pass asks nothing about the commit and leaves it waiting. Once it is applied the next pass sees
// that and asks, and the commit counts again. Controls: the pass judges by the row of the answers' position alone, which
// names the last answer as open until the next one is fetched; an answer that was handed out counts as applied.
func TestTheLastAnswerOfAReadAfterAGapCountsOnceItIsApplied(t *testing.T) {
	rig := newBackfillRig(t, time.Now())
	rig.github.installation("acme", 7, 15000)
	window := delivery.CIWindow{Repos: []string{backfillRepo}}
	stop := rig.stoppableIntake(window)
	head, started := backfillSHA(1), time.Now().Add(-40*time.Minute)
	rig.windowWatches(window, head)
	rig.storeWorkflowAt(head, "build", 101, 11, 21, started)
	rig.exec(`update ci_check_runs set completed_at = null`)
	for _, table := range []string{"ci_check_suites", "ci_check_runs", "ci_workflow_runs"} {
		rig.exec(`update `+table+` set status = 'in_progress', conclusion = '',
			stream_epoch = (select stream_epoch from ci_event_positions where durable = $1 and worker = 0)`, envoybustest.DispatchCICopiesPosition)
	}
	stop()
	goesOn := failedRun(head, "build", 101, 11, 21, started).goesOn()
	rig.lose(head, goesOn)
	rig.noteWhoClosesAGap()
	rig.steadyEvents()
	rig.stoppableIntake(window)
	rig.recordedGapWithoutReceipts()
	rig.github.head(head, goesOn)
	release := rig.holdsAnswersAboutRuns()

	step := rig.repairStep(rig.github.url)
	testwait.Until(t, "the repair to read the commit whole", func() (string, bool) {
		step.Run(t.Context(), time.Now().Add(10*time.Second))
		var read bool
		err := rig.db.Pool.QueryRow(t.Context(), `select exists (select 1 from ci_head_evidence where head_sha = $1 and gap_read_through is not null)`, head).Scan(&read)
		return fmt.Sprintf("read whole %t, %v", read, err), err == nil && read
	})
	answers := func() *nats.StreamInfo {
		t.Helper()
		info, err := rig.js.StreamInfo(lanerepair.AnswersStream)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	last := answers().State.LastSeq
	testwait.Until(t, "the intake to hold the last answer alone", func() (string, bool) {
		info, err := rig.js.ConsumerInfo(lanerepair.AnswersStream, lanerepair.AnswersDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d not fetched, %d not acknowledged", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 1
	})
	questions := func() (n int) {
		for _, request := range rig.github.seen() {
			if request.path == "/graphql" {
				n++
			}
		}
		return n
	}
	nextPass := func(when string, asks int, waits bool) {
		t.Helper()
		before := questions()
		step.Run(t.Context(), time.Now().Add(time.Minute))
		unproved, err := cievents.Unproved(t.Context(), rig.db.Pool, backfillRepo, head)
		if asked := questions() - before; err != nil || asked != asks || unproved != waits {
			t.Fatalf("%s the next pass asked %d questions and the commit waits for its comparison %t, %v; want %d and %t", when, asked, unproved, err, asks, waits)
		}
	}
	nextPass("while the intake holds the last answer", 0, true)
	release()
	rig.awaitCIAck(lanerepair.AnswersStream, lanerepair.AnswersDurable, last)
	nextPass("once the last answer is applied", 1, false)
	if now := answers().State.LastSeq; now != last {
		t.Errorf("the repair brought %d more answers, want none after the last one of the read", now-last)
	}
}
