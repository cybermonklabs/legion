//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	writerProcessProject = "VER"
	writerProcessIssue   = "VER-1"
	writerProcessPull    = 7
	writerProcessHead    = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	writerProcessLog     = "dispatch: verification: posted the check run"
	writerProcessQuiet   = 10 * time.Second
	writerProcessOverlap = 2 * time.Second
)

var writerProcessRevisions = regexp.MustCompile(`(?:--revision |[?&]revision=)(\d+)\b`)

// TestTheVerificationWriterPostsItsDecisionThroughTheRealPublisher boots an api and rooms process
// and a worker on one database with DISPATCH_VERIFICATION on. Their GitHub is the merge window's
// publication fake behind a router that lets through only the App's reads, the token mints within
// the fake's grant and the reads and writes of Dispatch verification runs. Pull request #7 of the
// fake's repository is owned by VER-1, whose assignee alice has not accepted its head, and its head
// branch is no Legion branch. The worker posts one finished failing run through the real publisher
// at the revision of the decision it stored, and the api and rooms process posts none. The live read
// agrees with the stored one, and while the writer's next decision is held back, the live read
// already passes on alice's acceptance while the stored one still fails. The acceptance then patches
// the same run to a finished success at a higher revision, and the first revision still reads the
// failure.
//
//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestTheVerificationWriterPostsItsDecisionThroughTheRealPublisher(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	rig := newWriterProcessRig(t, true)
	api := rig.start("verify-api", "api,rooms")
	worker := rig.start("verify-worker", "worker")
	api.waitHealthy(t)
	worker.waitHealthy(t)
	rig.requireWriterJob(api, "the api and rooms process", false)
	rig.requireWriterJob(worker, "the worker", true)
	worker.awaitLoggedLine(t, logLine("dispatch: verification writer on"))

	opened := time.Now()
	rig.openPull()
	failed := rig.awaitVerdict("the writer's first run", func(v writerProcessVerdict) bool { return v.runID != 0 })
	t.Logf("the first run was journalled %v after the pull request opened", time.Since(opened).Round(time.Millisecond))
	creates := rig.github.creates()
	if len(creates) != 1 {
		t.Fatalf("the writer created %d Dispatch verification runs, want one: %+v", len(creates), creates)
	}
	run := creates[0]
	if run.Name != checknames.DispatchVerificationCheck || run.Head != writerProcessHead || run.Status != "completed" ||
		run.Conclusion != "failure" || run.ID != failed.runID || failed.conclusion != "failure" {
		t.Fatalf("the writer's run is %+v, journalled as %+v; want a completed %q run at %s that fails, as the journal holds it",
			run, failed, checknames.DispatchVerificationCheck, writerProcessHead)
	}
	stored := rig.requireStoredDecision(api, failed, false)
	rig.requireSummaryNames(run, stored.Revision)
	if !slices.ContainsFunc(stored.Missing, writerProcessAcceptanceMissing) {
		t.Fatalf("the stored decision %+v misses no acceptance; want the assignee's acceptance missing", stored)
	}
	worker.awaitLoggedLine(t, logLine(writerProcessLog, "head", writerProcessHead, "conclusion", "failure"))

	gate := rig.holdDecisions()
	rig.accept(api)
	if live, _ := rig.readDecision(api, url.Values{"live": {"true"}}); !live.Pass || len(live.Missing) != 0 || live.Revision != 0 {
		t.Fatalf("with the writer's next decision held back, the live decision after alice's acceptance is %+v; want one decided now that passes", live)
	}
	if newest, _ := rig.readDecision(api, nil); newest.Revision != stored.Revision || newest.Pass {
		t.Fatalf("with the writer's next decision held back, the newest stored decision is %+v; want revision %d, which fails", newest, stored.Revision)
	}
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("release the held table of decisions: %v", err)
	}
	passed := rig.awaitVerdict("the writer's run after alice's acceptance", func(v writerProcessVerdict) bool {
		return v.conclusion == "success" && v.revision > failed.revision
	})
	if creates := rig.github.creates(); len(creates) != 1 {
		t.Fatalf("after the acceptance the writer created %d Dispatch verification runs, want the one run it changes: %+v", len(creates), creates)
	}
	if passed.runID != run.ID {
		t.Fatalf("after the acceptance the journal names run %d, want run %d at the same head", passed.runID, run.ID)
	}
	patch, found := rig.github.lastPatch(run.ID, "success")
	if !found || patch.Head != writerProcessHead || patch.Name != checknames.DispatchVerificationCheck || patch.Status != "completed" {
		t.Fatalf("the stand-in took no patch of run %d at %s to a completed success: %+v", run.ID, writerProcessHead, rig.github.verificationRuns())
	}
	if latest, _ := rig.github.fake.LatestCheckRun(writerProcessHead); latest.ID != run.ID || latest.Conclusion != "success" {
		t.Fatalf("GitHub's latest run at %s is %+v, want run %d with success", writerProcessHead, latest, run.ID)
	}
	accepted := rig.requireStoredDecision(api, passed, true)
	if accepted.Revision <= stored.Revision {
		t.Fatalf("the decision after the acceptance is revision %d, want one above %d", accepted.Revision, stored.Revision)
	}
	rig.requireSummaryNames(patch, accepted.Revision)
	first, _ := rig.readDecision(api, url.Values{"revision": {strconv.FormatInt(stored.Revision, 10)}})
	if first.Revision != stored.Revision || first.Pass || !slices.ContainsFunc(first.Missing, writerProcessAcceptanceMissing) {
		t.Fatalf("revision %d reads %+v after revision %d; want the failure it stored", stored.Revision, first, accepted.Revision)
	}
	worker.awaitLoggedLine(t, logLine(writerProcessLog, "head", writerProcessHead, "conclusion", "success"))
	api.awaitLinesQueuedSoFar(t)
	if api.loggedLine(logLine(writerProcessLog)) {
		t.Fatalf("the api and rooms process posted a run:\n%s", rawLines(api.linesMatching(logLine(writerProcessLog))))
	}
}

// TestWithTheVerificationSettingOffNoProcessRunsTheWriter boots an api and rooms process and a worker
// with DISPATCH_VERIFICATION off and every other setting of the writer's other tests. Neither
// starts the writer, and GET /api/v2/verification answers 404 FEATURE_OFF before and after the pull
// request opens. A writer that does not run leaves no state to wait on, so the test waits ten
// seconds after the pull request marks its issue owed: twice the writer's retry, where a running
// writer posts on the mark's wake. In that span both processes keep running, no run is posted and
// no decision stored, and after both stop, neither has logged the writer or a pass of its lease.
//
//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestWithTheVerificationSettingOffNoProcessRunsTheWriter(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	rig := newWriterProcessRig(t, false)
	api := rig.start("verify-off-api", "api,rooms")
	worker := rig.start("verify-off-worker", "worker")
	api.waitHealthy(t)
	worker.waitHealthy(t)
	rig.requireWriterJob(api, "the api and rooms process", false)
	rig.requireWriterJob(worker, "the worker", false)
	rig.requireFeatureOff(api, "before the pull request opens")

	rig.openPull()
	testwait.Eventually(t, "the pull request's head row to mark its issue owed", func() bool {
		return rig.count(`select count(*) from verification_owed where issue_key = $1`, writerProcessIssue) > 0
	})
	testwait.Span(t, writerProcessQuiet, "a writer that does not run leaves no state this test can wait on: "+
		"a run posted, a decision stored or a lease pass within this span, in which a running writer posts on the owed mark's wake, is the setting ignored")
	processes := map[string]*dispatchProcess{"the api and rooms process": api, "the worker": worker}
	for who, p := range processes {
		select {
		case <-p.Exited:
			t.Fatalf("%s exited while the test waited for a writer:\n%s", who, p.Output.String())
		default:
		}
	}
	rig.requireFeatureOff(api, "with the pull request open")
	if runs := rig.github.verificationRuns(); len(runs) != 0 {
		t.Fatalf("the stand-in took Dispatch verification runs with the setting off: %+v", runs)
	}
	if decisions := rig.count(`select count(*) from verification_decisions`); decisions != 0 {
		t.Fatalf("%d decisions were stored with the setting off, want none", decisions)
	}
	lease := jobs[jobVerificationWriter].duties[0]
	for who, p := range processes {
		p.Terminate(t)
		p.WaitExit(t, "SIGTERM")
		if lines := p.linesMatching(logLineStarting("dispatch: verification writer")); len(lines) != 0 {
			t.Fatalf("%s logged the writer with the setting off:\n%s", who, rawLines(lines))
		}
		if ran, skipped := countLease(p, leaseRan, lease), countLease(p, leaseSkipped, lease); ran+skipped != 0 {
			t.Fatalf("%s ran %d and skipped %d passes of the lease %s with the setting off", who, ran, skipped, lease)
		}
	}
}

// TestTheVerificationWriterRunsInOneWorkerAndMovesWhenItsHolderStops boots two workers with
// DISPATCH_VERIFICATION on and holds verification_decisions in SHARE mode, which stops a writer's
// insert of a decision and no read. When the pull request opens, exactly one worker holds the
// writer's lease and waits to store the decision, and the other meets the lease held, then neither
// takes the lease nor waits to store a decision while the holder lives. When the holder is killed
// and the table released, the other posts the head's one run and the head has one decision.
//
//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestTheVerificationWriterRunsInOneWorkerAndMovesWhenItsHolderStops(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	rig := newWriterProcessRig(t, true)
	lease := jobs[jobVerificationWriter].duties[0]
	tags := []string{"verify-worker-1", "verify-worker-2"}
	workers := map[string]*dispatchProcess{}
	for _, tag := range tags {
		workers[tag] = rig.start(tag, "worker")
	}
	for _, tag := range tags {
		p := workers[tag]
		p.waitHealthy(t)
		rig.requireWriterJob(p, tag, true)
		p.awaitLoggedLine(t, logLine("dispatch: verification writer on"))
	}

	gate := rig.holdDecisions()
	skipped := map[string]int{}
	for _, tag := range tags {
		skipped[tag] = countLease(workers[tag], leaseSkipped, lease)
	}
	rig.openPull()
	holder := testwait.Until(t, "one worker to hold the writer's lease, its decision waiting on the held table", func() (string, bool) {
		var holding, waiting []string
		for _, tag := range tags {
			if rig.holdsWriterLease(tag, lease) {
				holding = append(holding, tag)
			}
			if rig.decisionWaits(tag) {
				waiting = append(waiting, tag)
			}
		}
		if len(holding) > 1 || len(waiting) > 1 {
			t.Fatalf("both workers run the writer at once: %v hold the lease %s, and %v wait to store the decision", holding, lease, waiting)
		}
		return strings.Join(holding, ""), len(holding) == 1 && slices.Equal(waiting, holding)
	})
	other := tags[0]
	if other == holder {
		other = tags[1]
	}
	testwait.Eventually(t, other+" to meet the lease "+holder+" holds", func() bool {
		return countLease(workers[other], leaseSkipped, lease) > skipped[other]
	})
	if testwait.Holds(writerProcessOverlap, testwait.Poll, func() bool {
		return rig.holdsWriterLease(other, lease) || rig.decisionWaits(other)
	}) {
		t.Fatalf("%s took the lease %s or waited to store a decision while %s held the lease", other, lease, holder)
	}
	if runs := rig.github.verificationRuns(); len(runs) != 0 {
		t.Fatalf("a run was posted while the one holder's decision waited: %+v", runs)
	}

	stopped := workers[holder]
	stopped.signal(t, syscall.SIGKILL)
	stopped.WaitExit(t, "SIGKILL")
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("release the held table of decisions: %v", err)
	}
	verdict := rig.awaitVerdict(other+"'s run after "+holder+" stopped", func(v writerProcessVerdict) bool { return v.runID != 0 })
	creates := rig.github.creates()
	if len(creates) != 1 || creates[0].ID != verdict.runID || creates[0].Head != writerProcessHead || creates[0].Conclusion != "failure" {
		t.Fatalf("after %s stopped the stand-in took %+v, journalled as %+v; want one run at %s that fails", holder, creates, verdict, writerProcessHead)
	}
	workers[other].awaitLoggedLine(t, logLine(writerProcessLog, "head", writerProcessHead))
	if stopped.loggedLine(logLine(writerProcessLog)) {
		t.Fatalf("%s posted before it stopped:\n%s", holder, rawLines(stopped.linesMatching(logLine(writerProcessLog))))
	}
	if decisions := rig.count(`select count(*) from verification_decisions`); decisions != 1 {
		t.Fatalf("%d decisions are stored, want the one decision of the head", decisions)
	}
}

type writerProcessRig struct {
	t        *testing.T
	database *store.Store
	natsURL  string
	github   *writerProcessGitHub
	env      map[string]string
}

func newWriterProcessRig(t *testing.T, on bool) *writerProcessRig {
	t.Helper()
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	github := newWriterProcessGitHub(t)
	setting := "off"
	if on {
		setting = "on"
	}
	env := githubAppEnv(t, github.url)
	maps.Copy(env, map[string]string{
		"DISPATCH_APP_ID":                  "1",
		"DISPATCH_APP_SLUG":                "merge-window-test",
		"DISPATCH_MERGE_WINDOW_REPOS":      mergewindowtest.Repo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
		"DISPATCH_VERIFICATION_REPOS":      mergewindowtest.Repo + "=" + writerProcessProject,
		"DISPATCH_VERIFICATION":            setting,
		"DISPATCH_SERVER_URL":              multiprocessServerURL,
	})
	rig := &writerProcessRig{t: t, database: database, natsURL: natsURL, github: github, env: env}
	rig.exec("seed the project", `insert into projects (key, name, default_assignee, default_repo)
		values ($1, 'Verification', 'alice', $2)`, writerProcessProject, mergewindowtest.Repo)
	rig.exec("seed the issue", `insert into issues (key, project_key, number, title, created_by, rank, assignee)
		values ($1, $2, 1, 'The verified change', '{"kind":"user","id":"alice"}', 'A', 'alice')`, writerProcessIssue, writerProcessProject)
	return rig
}

func (r *writerProcessRig) start(tag, roles string) *dispatchProcess {
	r.t.Helper()
	return startTaggedRole(r.t, r.database, tag, roles, dispatchOptions{
		NATSURL: r.natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: r.env,
	})
}

func (r *writerProcessRig) exec(what, query string, args ...any) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(testwait.Context(r.t), query, args...); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

func (r *writerProcessRig) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.database.Pool.QueryRow(testwait.ReadingContext(r.t), query, args...).Scan(&n); err != nil {
		r.t.Fatalf("read %s: %v", query, err)
	}
	return n
}

func (r *writerProcessRig) requireWriterJob(p *dispatchProcess, who string, want bool) {
	r.t.Helper()
	name := jobs[jobVerificationWriter].name
	started := strings.Split(roleLogFields(r.t, p, roleJobsLog)["jobs"], ", ")
	if got := slices.Contains(started, name); got != want {
		r.t.Fatalf("%s started the job %q: %t, want %t; it started %q", who, name, got, want, started)
	}
}

func (r *writerProcessRig) requireFeatureOff(p *dispatchProcess, when string) {
	r.t.Helper()
	if answer := r.askDecision(p, nil); answer.status != http.StatusNotFound || answer.code() != "FEATURE_OFF" {
		r.t.Fatalf("GET /api/v2/verification with the setting off %s answered %s, want 404 FEATURE_OFF", when, answer)
	}
}

func (r *writerProcessRig) openPull() {
	r.t.Helper()
	r.exec("open the pull request", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		issue_key, event_at, checked_at, attribution_rule)
		values ($1, $2, $3, 'feature/verified', 'main', 'open', $4, now(), now(), $5)`,
		mergewindowtest.Repo, writerProcessPull, writerProcessHead, writerProcessIssue, delivery.AttributionRuleVersion)
}

func (r *writerProcessRig) accept(p *dispatchProcess) {
	r.t.Helper()
	id := workflowstore.AcceptanceStepID(writerProcessIssue, mergewindowtest.Repo, writerProcessPull, writerProcessHead)
	body, err := json.Marshal(map[string]any{
		"task": contracts.AssigneeAcceptanceTask, "step": contracts.AssigneeAcceptancePlace,
		"kind": contracts.AssigneeAcceptanceKind, "role": contracts.AssigneeAcceptanceRole,
		"generation": contracts.AssigneeAcceptanceGeneration, "result": "passed", "ended_at": time.Now().UTC(),
		"repo": mergewindowtest.Repo, "pull_request": writerProcessPull, "end_commit": writerProcessHead,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	answer := p.send(r.t, http.MethodPut, "/api/v2/issues/"+writerProcessIssue+"/steps/"+id, string(body), asUser("alice"))
	if answer.status != http.StatusOK {
		r.t.Fatalf("record alice's acceptance of #%d at %s: %s", writerProcessPull, writerProcessHead, answer)
	}
}

type writerProcessVerdict struct {
	runID      int64
	conclusion string
	revision   int64
	confirmed  bool
}

func (r *writerProcessRig) verdict() (writerProcessVerdict, bool) {
	r.t.Helper()
	var v writerProcessVerdict
	err := r.database.Pool.QueryRow(testwait.ReadingContext(r.t), `
		select check_run_id, conclusion, decision_revision, confirmed from check_run_verdicts
		where repo = $1 and head_sha = $2 and check_name = $3`,
		mergewindowtest.Repo, writerProcessHead, checknames.DispatchVerificationCheck).Scan(&v.runID, &v.conclusion, &v.revision, &v.confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, false
	}
	if err != nil {
		r.t.Fatalf("read the journal of the head's run: %v", err)
	}
	return v, true
}

func (r *writerProcessRig) awaitVerdict(what string, holds func(writerProcessVerdict) bool) writerProcessVerdict {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (writerProcessVerdict, bool) {
		v, found := r.verdict()
		return v, found && v.confirmed && holds(v)
	})
}

type writerProcessDecision struct {
	Repo     string                 `json:"repo"`
	Number   int                    `json:"number"`
	Head     string                 `json:"head"`
	Issue    *string                `json:"issue"`
	Revision int64                  `json:"revision"`
	Pass     bool                   `json:"pass"`
	LegionPR bool                   `json:"legion_pr"`
	Missing  []writerProcessMissing `json:"missing"`
}

type writerProcessMissing struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

func writerProcessAcceptanceMissing(m writerProcessMissing) bool { return m.Kind == "acceptance" }

func (r *writerProcessRig) askDecision(p *dispatchProcess, more url.Values) httpAnswer {
	r.t.Helper()
	query := url.Values{"repo": {mergewindowtest.Repo}, "number": {strconv.Itoa(writerProcessPull)}}
	maps.Copy(query, more)
	return p.send(r.t, http.MethodGet, "/api/v2/verification?"+query.Encode(), "", asUser("alice"))
}

func (r *writerProcessRig) readDecision(p *dispatchProcess, more url.Values) (writerProcessDecision, map[string]any) {
	r.t.Helper()
	answer := r.askDecision(p, more)
	if answer.status != http.StatusOK {
		r.t.Fatalf("GET /api/v2/verification %v: %s, want 200", more, answer)
	}
	var typed writerProcessDecision
	var whole map[string]any
	if err := json.Unmarshal(answer.body, &typed); err != nil {
		r.t.Fatalf("decode the decision %s: %v", answer.body, err)
	}
	if err := json.Unmarshal(answer.body, &whole); err != nil {
		r.t.Fatalf("decode the decision %s: %v", answer.body, err)
	}
	return typed, whole
}

func (r *writerProcessRig) requireStoredDecision(p *dispatchProcess, verdict writerProcessVerdict, pass bool) writerProcessDecision {
	r.t.Helper()
	stored, whole := r.readDecision(p, nil)
	if stored.Revision != verdict.revision || stored.Revision <= 0 || stored.Head != writerProcessHead || stored.Pass != pass ||
		stored.Issue == nil || *stored.Issue != writerProcessIssue || stored.LegionPR {
		r.t.Fatalf("the newest stored decision is %+v; want revision %d, the run's, at %s for %s that passes: %t",
			stored, verdict.revision, writerProcessHead, writerProcessIssue, pass)
	}
	if _, named := r.readDecision(p, url.Values{"revision": {strconv.FormatInt(stored.Revision, 10)}}); !reflect.DeepEqual(named, whole) {
		r.t.Fatalf("revision %d reads %v, the newest decision %v", stored.Revision, named, whole)
	}
	live, liveWhole := r.readDecision(p, url.Values{"live": {"true"}})
	if live.Revision != 0 {
		r.t.Fatalf("the live decision has revision %d, want 0", live.Revision)
	}
	stripped := maps.Clone(whole)
	delete(stripped, "revision")
	delete(liveWhole, "revision")
	if !reflect.DeepEqual(liveWhole, stripped) {
		r.t.Fatalf("the live decision %v differs from stored revision %d %v", liveWhole, stored.Revision, stripped)
	}
	return stored
}

func (r *writerProcessRig) requireSummaryNames(run mergewindowtest.PostedCheckRun, revision int64) {
	r.t.Helper()
	link := multiprocessServerURL + "/api/v2/verification?repo=" + url.QueryEscape(mergewindowtest.Repo) +
		"&number=" + strconv.Itoa(writerProcessPull) + "&revision=" + strconv.FormatInt(revision, 10)
	if !strings.Contains(run.Summary, "("+link+")") {
		r.t.Fatalf("the summary of run %d links no decision at %s:\n%s", run.ID, link, run.Summary)
	}
	found := writerProcessRevisions.FindAllStringSubmatch(run.Summary, -1)
	if len(found) == 0 {
		r.t.Fatalf("the summary of run %d names no revision:\n%s", run.ID, run.Summary)
	}
	for _, match := range found {
		if match[1] != strconv.FormatInt(revision, 10) {
			r.t.Fatalf("the summary of run %d names revision %s, want %d:\n%s", run.ID, match[1], revision, run.Summary)
		}
	}
}

func (r *writerProcessRig) holdDecisions() pgx.Tx {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	gate, err := r.database.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the transaction that holds verification_decisions: %v", err)
	}
	r.t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	for _, statement := range []string{
		`set local idle_in_transaction_session_timeout = '60s'`,
		`lock table verification_decisions in share mode`,
	} {
		if _, err := gate.Exec(ctx, statement); err != nil {
			r.t.Fatalf("hold verification_decisions: %s: %v", statement, err)
		}
	}
	return gate
}

func (r *writerProcessRig) holdsWriterLease(tag, lease string) bool {
	r.t.Helper()
	var held bool
	if err := r.database.Pool.QueryRow(testwait.ReadingContext(r.t), `select exists (
		select from pg_locks l join pg_stat_activity a using (pid)
		where a.application_name = $1 || '/dispatch-leases' and a.datname = current_database()
		  and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $3::int::oid and l.objid = hashtext($2)::oid
	)`, tag, lease, advisorystore.LeaseNamespace).Scan(&held); err != nil {
		r.t.Fatalf("read the holder of the lease %s: %v", lease, err)
	}
	return held
}

func (r *writerProcessRig) decisionWaits(tag string) bool {
	r.t.Helper()
	var waits bool
	if err := r.database.Pool.QueryRow(testwait.ReadingContext(r.t), `select exists (
		select from pg_stat_activity
		where application_name = $1 || '/dispatch-leases' and datname = current_database()
		  and `+lockwaittest.Waiting+` and query like '%insert into verification_decisions%'
	)`, tag).Scan(&waits); err != nil {
		r.t.Fatalf("read whether %s's decision waits: %v", tag, err)
	}
	return waits
}

type writerProcessGitHub struct {
	t    *testing.T
	fake *mergewindowtest.GitHub
	url  string

	mu      sync.Mutex
	refused []string
}

func newWriterProcessGitHub(t *testing.T) *writerProcessGitHub {
	t.Helper()
	fake, _ := mergewindowtest.NewPublicationGitHub(t)
	g := &writerProcessGitHub{t: t, fake: fake}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	t.Cleanup(func() {
		if t.Failed() {
			g.mu.Lock()
			defer g.mu.Unlock()
			t.Logf("the GitHub stand-in answered 404 to %d requests: %s", len(g.refused), strings.Join(g.refused, "; "))
		}
	})
	return g
}

func (g *writerProcessGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if g.forwards(r) {
		g.fake.ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/app/installations/1" {
		if err := json.NewEncoder(w).Encode(map[string]any{"id": 1, "app_id": 1, "app_slug": "merge-window-test",
			"account": map[string]string{"login": "o"}, "permissions": writerProcessGrant}); err != nil {
			g.t.Errorf("answer the installation read: %v", err)
		}
		return
	}
	g.mu.Lock()
	g.refused = append(g.refused, r.Method+" "+r.URL.RequestURI())
	g.mu.Unlock()
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"message":"Not Found"}`))
}

func (g *writerProcessGitHub) forwards(r *http.Request) bool {
	repo := "/repos/" + mergewindowtest.Repo
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && (path == "/app" || path == repo || path == repo+"/installation"):
		return true
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		return writerProcessMintFits(writerProcessBody(r))
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		return r.URL.Query().Get("check_name") == checknames.DispatchVerificationCheck
	case r.Method == http.MethodPost && path == repo+"/check-runs":
		var run struct {
			Name string `json:"name"`
		}
		return json.Unmarshal(writerProcessBody(r), &run) == nil && run.Name == checknames.DispatchVerificationCheck
	case (r.Method == http.MethodGet || r.Method == http.MethodPatch) && strings.HasPrefix(path, repo+"/check-runs/"):
		id, err := strconv.ParseInt(strings.TrimPrefix(path, repo+"/check-runs/"), 10, 64)
		return err == nil && slices.ContainsFunc(g.creates(), func(run mergewindowtest.PostedCheckRun) bool { return run.ID == id })
	}
	return false
}

var writerProcessGrant = map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write"}

func writerProcessMintFits(body []byte) bool {
	var grant struct {
		Permissions   map[string]string `json:"permissions"`
		Repositories  []string          `json:"repositories"`
		RepositoryIDs []int64           `json:"repository_ids"`
	}
	if json.Unmarshal(body, &grant) != nil || len(grant.Permissions) == 0 || len(grant.Repositories) != 0 {
		return false
	}
	scoped := len(grant.RepositoryIDs) != 0
	if scoped && (!slices.Equal(grant.RepositoryIDs, []int64{mergewindowtest.RepositoryID}) || len(grant.Permissions) != 1) {
		return false
	}
	for name, access := range grant.Permissions {
		maximum := writerProcessGrant[name]
		if access != maximum && (maximum != "write" || access != "read") || access == "write" && !scoped {
			return false
		}
	}
	return true
}

func writerProcessBody(r *http.Request) []byte {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	return body
}

func (g *writerProcessGitHub) verificationRuns() []mergewindowtest.PostedCheckRun {
	var runs []mergewindowtest.PostedCheckRun
	for _, run := range g.fake.Posted() {
		if run.Name == checknames.DispatchVerificationCheck {
			runs = append(runs, run)
		}
	}
	return runs
}

func (g *writerProcessGitHub) creates() []mergewindowtest.PostedCheckRun {
	var creates []mergewindowtest.PostedCheckRun
	for _, run := range g.verificationRuns() {
		if run.Method == http.MethodPost {
			creates = append(creates, run)
		}
	}
	return creates
}

func (g *writerProcessGitHub) lastPatch(id int64, conclusion string) (mergewindowtest.PostedCheckRun, bool) {
	runs := g.verificationRuns()
	for i := len(runs) - 1; i >= 0; i-- {
		if run := runs[i]; run.Method == http.MethodPatch && run.ID == id && run.Conclusion == conclusion {
			return run, true
		}
	}
	return mergewindowtest.PostedCheckRun{}, false
}
