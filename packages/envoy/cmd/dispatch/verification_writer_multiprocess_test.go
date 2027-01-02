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

// The writer's process tests decide one pull request: #7 of mergewindowtest.Repo, at one head,
// owned by issue VER-1, whose assignee is alice. Its head branch is no Legion branch, so its
// decision reads its checks (the issue has none) and alice's acceptance of the head.
const (
	writerProcessProject = "VER"
	writerProcessIssue   = "VER-1"
	writerProcessPull    = 7
	writerProcessHead    = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	writerProcessLog     = "dispatch: verification: posted the check run"
	// writerProcessQuiet is how long the test with the setting off waits for a run after it opens
	// the pull request: twice the writer's retry, where a writer that runs posts on the wake.
	writerProcessQuiet = 10 * time.Second
)

// writerProcessRevisions finds each revision a run's summary names: the command's --revision and a
// link's revision parameter.
var writerProcessRevisions = regexp.MustCompile(`(?:--revision |[?&]revision=)(\d+)`)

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
	if stored.Missing == nil || !slices.ContainsFunc(stored.Missing, func(m writerProcessMissing) bool { return m.Kind == "acceptance" }) {
		t.Fatalf("the stored decision %+v misses no acceptance; want the assignee's acceptance missing", stored)
	}

	rig.accept(api)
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
	if !found || patch.Head != writerProcessHead || patch.Name != checknames.DispatchVerificationCheck {
		t.Fatalf("the stand-in took no patch of run %d at %s to success: %+v", run.ID, writerProcessHead, rig.github.verificationRuns())
	}
	if latest, _ := rig.github.fake.LatestCheckRun(writerProcessHead); latest.ID != run.ID || latest.Conclusion != "success" {
		t.Fatalf("GitHub's latest run at %s is %+v, want run %d with success", writerProcessHead, latest, run.ID)
	}
	accepted := rig.requireStoredDecision(api, passed, true)
	if accepted.Revision <= stored.Revision {
		t.Fatalf("the decision after the acceptance is revision %d, want one above %d", accepted.Revision, stored.Revision)
	}
	rig.requireSummaryNames(patch, accepted.Revision)
	if !worker.loggedLine(logLine(writerProcessLog, "head", writerProcessHead, "conclusion", "success")) {
		t.Fatalf("the worker logged no post of the success at %s:\n%s", writerProcessHead, worker.Output.String())
	}
	if api.loggedLine(logLine(writerProcessLog)) {
		t.Fatalf("the api and rooms process posted a run:\n%s", rawLines(api.linesMatching(logLine(writerProcessLog))))
	}
}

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
	lease := jobs[jobVerificationWriter].duties[0]
	for _, p := range []*dispatchProcess{api, worker} {
		if lines := p.linesMatching(logLineStarting("dispatch: verification writer")); len(lines) != 0 {
			t.Fatalf("a process with the setting off logged the writer:\n%s", rawLines(lines))
		}
	}
	answer := rig.askDecision(api, nil)
	if answer.status != http.StatusNotFound || answer.code() != "FEATURE_OFF" {
		t.Fatalf("GET /api/v2/verification with the setting off answered %s, want 404 FEATURE_OFF", answer)
	}

	rig.openPull()
	testwait.Eventually(t, "the pull request's head row to mark its issue owed", func() bool {
		return rig.count(`select count(*) from verification_owed where issue_key = $1`, writerProcessIssue) > 0
	})
	testwait.Span(t, writerProcessQuiet, "a writer that does not run leaves no state this test can wait on: "+
		"a run posted, a decision stored or a lease pass within this span, in which a running writer posts on the owed mark's wake, is the setting ignored")
	if runs := rig.github.verificationRuns(); len(runs) != 0 {
		t.Fatalf("the stand-in took Dispatch verification runs with the setting off: %+v", runs)
	}
	if decisions := rig.count(`select count(*) from verification_decisions`); decisions != 0 {
		t.Fatalf("%d decisions were stored with the setting off, want none", decisions)
	}
	for _, p := range []*dispatchProcess{api, worker} {
		if ran, skipped := countLease(p, leaseRan, lease), countLease(p, leaseSkipped, lease); ran+skipped != 0 {
			t.Fatalf("a process with the setting off ran %d and skipped %d passes of the lease %s", ran, skipped, lease)
		}
	}
}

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
	if rig.holdsWriterLease(other, lease) {
		t.Fatalf("%s holds the lease %s beside %s", other, lease, holder)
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
	if !workers[other].loggedLine(logLine(writerProcessLog, "head", writerProcessHead)) {
		t.Fatalf("%s logged no post at %s:\n%s", other, writerProcessHead, workers[other].Output.String())
	}
	if stopped.loggedLine(logLine(writerProcessLog)) {
		t.Fatalf("%s posted before it stopped:\n%s", holder, rawLines(stopped.linesMatching(logLine(writerProcessLog))))
	}
	if decisions := rig.count(`select count(*) from verification_decisions`); decisions != 1 {
		t.Fatalf("%d decisions are stored, want the one decision of the head", decisions)
	}
}

// writerProcessRig is one database, NATS server and GitHub stand-in, and the settings of each
// Dispatch process a test starts on them, with VER-1 and its project seeded.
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
		// The fake GitHub reads as App 1, "merge-window-test", and names App 1 the creator of each run.
		"DISPATCH_APP_ID":   "1",
		"DISPATCH_APP_SLUG": "merge-window-test",
		// An entry of DISPATCH_VERIFICATION_REPOS names a repository of the merge window's list.
		"DISPATCH_MERGE_WINDOW_REPOS":      mergewindowtest.Repo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
		"DISPATCH_VERIFICATION_REPOS":      mergewindowtest.Repo + "=" + writerProcessProject,
		"DISPATCH_VERIFICATION":            setting,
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
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), query, args...).Scan(&n); err != nil {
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

// openPull stores the pull request's open head row, as the delivery intake stores a pull request
// event, read now by the current attribution rule, so no reconcile reads it again from GitHub.
func (r *writerProcessRig) openPull() {
	r.t.Helper()
	r.exec("open the pull request", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		issue_key, event_at, checked_at, attribution_rule)
		values ($1, $2, $3, 'feature/verified', 'main', 'open', $4, now(), now(), $5)`,
		mergewindowtest.Repo, writerProcessPull, writerProcessHead, writerProcessIssue, delivery.AttributionRuleVersion)
}

// accept records alice's acceptance of the head through the process's route, as she accepts it on
// the issue's page.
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

// writerProcessVerdict is the publication journal's row of the head's Dispatch verification run.
type writerProcessVerdict struct {
	runID      int64
	conclusion string
	revision   int64
	confirmed  bool
}

// verdict reads the journal's row of the head's run. ended is whether the test's wait ended the
// read: testwait.Context ends where testwait.Until gives up.
func (r *writerProcessRig) verdict() (v writerProcessVerdict, found, ended bool) {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	err := r.database.Pool.QueryRow(ctx, `
		select check_run_id, conclusion, decision_revision, confirmed from check_run_verdicts
		where repo = $1 and head_sha = $2 and check_name = $3`,
		mergewindowtest.Repo, writerProcessHead, checknames.DispatchVerificationCheck).Scan(&v.runID, &v.conclusion, &v.revision, &v.confirmed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return v, false, false
	case err != nil && ctx.Err() != nil:
		return v, false, true
	case err != nil:
		r.t.Fatalf("read the journal of the head's run: %v", err)
	}
	return v, true, false
}

// awaitVerdict waits for the journal's row of the head's run to hold. A read the wait's end cuts
// short answers not yet, so the wait reports what it waited for and the last row it read.
func (r *writerProcessRig) awaitVerdict(what string, holds func(writerProcessVerdict) bool) writerProcessVerdict {
	r.t.Helper()
	var last writerProcessVerdict
	return testwait.Until(r.t, what, func() (writerProcessVerdict, bool) {
		v, found, ended := r.verdict()
		if ended {
			return last, false
		}
		last = v
		return v, found && holds(v)
	})
}

// writerProcessDecision is the answer of GET /api/v2/verification.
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

func (r *writerProcessRig) askDecision(p *dispatchProcess, more url.Values) httpAnswer {
	r.t.Helper()
	query := url.Values{"repo": {mergewindowtest.Repo}, "number": {strconv.Itoa(writerProcessPull)}}
	maps.Copy(query, more)
	return p.send(r.t, http.MethodGet, "/api/v2/verification?"+query.Encode(), "", asUser("alice"))
}

// readDecision answers the route's decision, typed and whole.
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

// requireStoredDecision reads the pull request's newest stored decision and requires its revision
// to be the one the journal holds for the run, the read of that revision to answer it, and a live
// read to decide the same: the same head, issue, pass, Legion mark, counted and missing records,
// with revision 0.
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

// holdDecisions holds verification_decisions in SHARE mode, which stops a writer's insert of a
// decision and no read, until the caller ends the transaction.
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

// holdsWriterLease answers whether the lease connection of the process tag names holds the duty
// lease of the writer.
func (r *writerProcessRig) holdsWriterLease(tag, lease string) bool {
	r.t.Helper()
	var held bool
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select exists (
		select from pg_locks l join pg_stat_activity a using (pid)
		where a.application_name = $1 || '/dispatch-leases' and a.datname = current_database()
		  and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $3::int::oid and l.objid = hashtext($2)::oid
	)`, tag, lease, advisorystore.LeaseNamespace).Scan(&held); err != nil {
		r.t.Fatalf("read the holder of the lease %s: %v", lease, err)
	}
	return held
}

// decisionWaits answers whether the lease connection of the process tag names waits for a lock
// to store a decision.
func (r *writerProcessRig) decisionWaits(tag string) bool {
	r.t.Helper()
	var waits bool
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select exists (
		select from pg_stat_activity
		where application_name = $1 || '/dispatch-leases' and datname = current_database()
		  and `+lockwaittest.Waiting+` and query like '%insert into verification_decisions%'
	)`, tag).Scan(&waits); err != nil {
		r.t.Fatalf("read whether %s's decision waits: %v", tag, err)
	}
	return waits
}

// writerProcessGitHub is the GitHub stand-in of the writer's process tests: the publication fake of
// the writer's own package tests (mergewindowtest.GitHub), which checks the scoped Checks write
// token, the explicit permissions and the filtered reads of each run, behind a router that lets
// through only the App read, the repository reads, the token mints within the fake's grant and the
// reads and writes of a Dispatch verification run, and itself answers the App's read of its
// installation. It answers every other request, of every other loop of the processes, 404, and
// lists them where the test fails.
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
		// The App's read of its installation, which the fake does not serve, answers the grant the
		// fake's installation read of the repository answers, so the writer's Checks write mint reads
		// the same grant whichever it reads.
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

// writerProcessGrant is what the fake's installation grants (mergewindowtest.NewPublicationGitHub).
var writerProcessGrant = map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write"}

// writerProcessMintFits answers whether a token mint asks the fake for what it serves: explicit
// permissions within its grant, for every repository or for mergewindowtest.Repo alone by its id,
// and one permission where it names the repository. The publisher's mints of its reading token and
// of its Checks write token fit; a mint the fake would fail the test for goes no further.
func writerProcessMintFits(body []byte) bool {
	var grant struct {
		Permissions   map[string]string `json:"permissions"`
		Repositories  []string          `json:"repositories"`
		RepositoryIDs []int64           `json:"repository_ids"`
	}
	if json.Unmarshal(body, &grant) != nil || len(grant.Permissions) == 0 || len(grant.Repositories) != 0 {
		return false
	}
	if len(grant.RepositoryIDs) != 0 && (!slices.Equal(grant.RepositoryIDs, []int64{mergewindowtest.RepositoryID}) || len(grant.Permissions) != 1) {
		return false
	}
	for name, access := range grant.Permissions {
		if maximum := writerProcessGrant[name]; access != maximum && (maximum != "write" || access != "read") {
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

// verificationRuns is each create and patch of a Dispatch verification run the stand-in took.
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

// lastPatch is the last patch of run id to conclusion.
func (g *writerProcessGitHub) lastPatch(id int64, conclusion string) (mergewindowtest.PostedCheckRun, bool) {
	runs := g.verificationRuns()
	for i := len(runs) - 1; i >= 0; i-- {
		if run := runs[i]; run.Method == http.MethodPatch && run.ID == id && run.Conclusion == conclusion {
			return run, true
		}
	}
	return mergewindowtest.PostedCheckRun{}, false
}
