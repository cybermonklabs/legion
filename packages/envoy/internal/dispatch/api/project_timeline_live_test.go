package api

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
)

// The patched read of the project-timeline view (project_timeline_patch.go) is held to the route's
// body by one rig: HUB, a project whose delivery has two deploy sources (acme/widgets and
// acme/gadgets, each judged by its job "release / release"), a second project OTH, and a history
// of runs and pull requests of both repositories at the days before the hub's still clock. Its
// shapes are the ones each part of the read must hold:
//
//   - widgets W1..W9 ship pull requests of HUB (an issue of HUB), of OTH alone (W4) and of no
//     issue, which count for HUB by the owner key of its default repository (pb and p2, the
//     "owner key read by the project"); W5 and W9 ship nothing, W6's smoke job failed, W7's
//     production job failed, and X, whose production job failed, started the window;
//   - S and T, created before the window's start and finishing in it, are runs the window does not
//     list as its own but its first deploy's earlier rows start from (T's creation), and X's
//     success would move that start to S's: the first fallback of the earlier rows (F10);
//   - pb, merged hours before the window, waits at its start and is shipped by W1, so a flip of W1
//     moves a pull request of the waiting line, which the patched read reads again;
//   - gadgets G1..G3 ship pull requests of HUB (g1, g3) and of OTH (g2), none of its deploys
//     shipping nothing, so the source key of gadgets is a key the held attribution has not read.
//
// Every step writes through SQL as the bench's phase A does (a job's conclusion), lets the hub's
// clock pass the quiet, waits for the view's one recompute and holds its body to the route's for the
// window the body names.

// ptpProduction and ptpSmoke are the names of the jobs every run of the rig holds, the first the
// rule's production job.
const (
	ptpProduction = "release / release"
	ptpSmoke      = "smoke / run"
	ptpView       = "t"
)

// ptpOptions is what a rig seeds beside its history before it subscribes its view: the hub's seam
// (configure), fillers deploy runs of widgets that ship nothing (the F5 case flips more than the
// patched read takes), and a pull request merged two hours past the hub's now, which no read of the
// window holds and which joins it once the clock passes it (the F7 case).
type ptpOptions struct {
	configure func(*deliveryHub)
	fillers   int
	future    bool
}

// ptpRig is the hub of the rig, the view it holds subscribed and what the steps write.
type ptpRig struct {
	t      *testing.T
	rig    *hubRig
	conn   *fakeLiveConn
	now    time.Time
	key    string
	seed   uint64
	issues []string // HUB's issues A, B and C, then OTH's
	nextPR int
	// nextChecks is the id of the last pull-request checks run checksRun wrote.
	nextChecks int64
}

// ago is the moment days before the hub's now at the rig's start.
func (p *ptpRig) ago(days float64) time.Time {
	return p.now.Add(-time.Duration(days * 24 * float64(time.Hour)))
}

// ptpPR is pull request n of repo by octocat, merged at merged, naming issue where it names one.
func ptpPR(repo string, n int, merged time.Time, issue string) delivery.DeliveryPullRequest {
	opened := merged.Add(-2 * time.Hour)
	pr := delivery.DeliveryPullRequest{
		Repo: repo, Number: n, Title: "feat: change " + strconv.Itoa(n), URL: "https://github.com/" + repo + "/pull/" + strconv.Itoa(n),
		Author: "octocat", MergedAt: &merged, CreatedAt: &opened,
	}
	if issue != "" {
		pr.IssueKey = &issue
	}
	return pr
}

// ptpRun writes deploy run id of repo on main, created at created and started a minute later, whose
// production job holds production and finished at done, and whose smoke job holds smoke, a result
// or "" for none.
func ptpRun(t *testing.T, p *ptpRig, repo string, id int64, created, done time.Time, production, smoke string) {
	t.Helper()
	started := created.Add(time.Minute)
	conclusion := delivery.DeliveryRunConclusionSuccess
	jobs := []delivery.DeliveryRunJob{}
	for _, job := range [][2]string{{ptpProduction, production}, {ptpSmoke, smoke}} {
		if job[1] == "" {
			continue
		}
		result := delivery.DeliveryJobConclusion(job[1])
		if result != delivery.DeliveryJobConclusionSuccess {
			conclusion = delivery.DeliveryRunConclusionFailure
		}
		jobs = append(jobs, delivery.DeliveryRunJob{Repo: repo, RunID: id, Name: job[0], StartedAt: &started, CompletedAt: &done, Conclusion: &result})
	}
	ctx := context.Background()
	if err := delivery.UpsertRun(ctx, p.rig.database.Pool, delivery.DeliveryRun{
		Repo: repo, RunID: id, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha" + strconv.FormatInt(id, 10),
		HeadCommitAt: created.Add(-time.Minute), StartedAt: started, CreatedAt: &created, CompletedAt: &done, Conclusion: &conclusion,
		URL: "https://github.com/" + repo + "/actions/runs/" + strconv.FormatInt(id, 10), HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("upsert deploy run %d: %v", id, err)
	}
	if err := delivery.UpsertRunJobs(ctx, p.rig.database.Pool, repo, id, jobs, true); err != nil {
		t.Fatalf("upsert deploy run %d's jobs: %v", id, err)
	}
}

// ptpIssue creates an issue of project, returning its key.
func ptpIssue(t *testing.T, p *ptpRig, project, title string) string {
	t.Helper()
	response := dispatchRequest(t, p.rig.handler, "POST", "/api/v1/issues", map[string]any{"project": project, "title": title}, "alice")
	if response.Code != 201 {
		t.Fatalf("create issue %q of %s: status = %d, body = %s", title, project, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

// newPtpRig seeds the history, subscribes HUB's 84-day view and lets the hub settle past its first
// feed, which marks every view an event can move: the view then stands as its last full read left
// it, holding that read, with nothing owed.
func newPtpRig(t *testing.T, options ptpOptions) *ptpRig {
	t.Helper()
	rig := newStillHubRig(t, options.configure)
	p := &ptpRig{t: t, rig: rig, now: rig.clock.Now(), seed: ptpSeed(), nextPR: 100, nextChecks: 7000}
	createTestProject(t, rig.handler, "HUB", "OTH")
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set default_repo = 'acme/widgets' where key = 'HUB'`); err != nil {
		t.Fatalf("make acme/widgets HUB's default repository: %v", err)
	}
	saveProjectRules(t, rig.database, "HUB", deployRule("acme/widgets", ptpProduction), deployRule("acme/gadgets", ptpProduction))
	publishDefaultRepos(t, rig.database.Pool)
	a, b, c := ptpIssue(t, p, "HUB", "Ship widgets"), ptpIssue(t, p, "HUB", "Ship gadgets"), ptpIssue(t, p, "HUB", "Ship doodads")
	other := ptpIssue(t, p, "OTH", "Ship other things")
	p.issues = []string{a, b, c, other}

	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	after := func(at time.Time, d time.Duration) time.Time { return at.Add(d) }
	run := func(repo string, id int64, created time.Time, production, smoke string) {
		ptpRun(t, p, repo, id, created, after(created, 20*time.Minute), production, smoke)
	}
	pr := func(repo string, n int, merged time.Time, issue string) {
		upsertPR(t, rig.database, ptpPR(repo, n, merged, issue))
	}
	// widgets: before the window, W0 and the runs S and T that finish in it, then the window's.
	run(widgets, 100, p.ago(90), "success", "")
	ptpRun(t, p, widgets, 101, p.ago(85), p.ago(83), "success", "")
	ptpRun(t, p, widgets, 102, p.ago(84.5), p.ago(81), "success", "")
	run(widgets, 103, p.ago(83), "failure", "") // X: a failed production job, which starts the window
	run(widgets, 110, p.ago(80), "success", "success")
	run(widgets, 120, p.ago(69), "success", "")
	run(widgets, 130, p.ago(59), "success", "")
	run(widgets, 140, p.ago(49), "success", "")
	run(widgets, 150, p.ago(40), "success", "")
	run(widgets, 160, p.ago(30), "success", "failure")
	run(widgets, 170, p.ago(20), "failure", "")
	run(widgets, 180, p.ago(10), "success", "")
	run(widgets, 190, p.ago(3), "success", "")
	for i := range options.fillers {
		run(widgets, int64(1000+i), p.ago(25).Add(time.Duration(i)*time.Minute), "success", "")
	}
	pr(widgets, 1, p.ago(89), "")                   // p0: shipped by S, before the window
	pr(widgets, 2, p.ago(84).Add(-5*time.Hour), "") // pb: waits at the window's start, shipped by W1
	pr(widgets, 3, p.ago(70), a)                    // p1: W2
	pr(widgets, 4, p.ago(70).Add(time.Hour), "")    // p2: W2
	pr(widgets, 5, p.ago(60), b)                    // p4: W3
	pr(widgets, 6, p.ago(50), other)                // p3: W4, the other project's alone
	pr(widgets, 7, p.ago(41), c)                    // p6: W5
	pr(widgets, 8, p.ago(11), a)                    // p5: W8
	if options.future {
		pr(widgets, 9, p.now.Add(2*time.Hour), "")
	}
	// gadgets: G0 before the window, then G1..G3, each shipping one pull request.
	run(gadgets, 200, p.ago(100), "success", "")
	run(gadgets, 210, p.ago(54), "success", "")
	run(gadgets, 220, p.ago(44), "success", "")
	run(gadgets, 230, p.ago(34), "success", "")
	pr(gadgets, 1, p.ago(55), a)     // g1: G1
	pr(gadgets, 2, p.ago(45), other) // g2: G2, the other project's alone
	pr(gadgets, 3, p.ago(35), b)     // g3: G3

	view := projectTimelinePreset("HUB", 84)
	spec, refusal := parseDeliveryLiveView(view)
	if refusal != nil {
		t.Fatalf("read the project-timeline view: %+v", refusal)
	}
	p.key = spec.key
	p.conn = newFakeLiveConn()
	rig.hub.Subscribe(p.conn, subscribeFrame(ptpView, view))
	nextProjectTimelineFrame[DeliveryLiveSnapshot](t, p.conn, ptpView)
	rig.settle(t)
	rig.settlePastQuiet(t)
	p.drain()
	return p
}

// ptpSeed is the seed of the random sequence: PROJECT_TIMELINE_PATCH_SEED where the environment sets
// one, to run a failing sequence again, and else a fixed one.
func ptpSeed() uint64 {
	if text, ok := os.LookupEnv("PROJECT_TIMELINE_PATCH_SEED"); ok {
		if seed, err := strconv.ParseUint(text, 10, 64); err == nil {
			return seed
		}
	}
	return 2918
}

// drain takes every frame the view's sub was sent, which the steps read through the view's body.
func (p *ptpRig) drain() {
	for {
		select {
		case <-p.conn.frames:
		default:
			return
		}
	}
}

// fail is t.Fatalf with the seed first, so a failing sequence is run again.
func (p *ptpRig) fail(format string, args ...any) {
	p.t.Helper()
	p.t.Fatalf("seed %d: %s", p.seed, fmt.Sprintf(format, args...))
}

// viewEnded matches the end of a recompute of view key.
func viewEnded(key string) func(deliveryHubNote) bool {
	return func(note deliveryHubNote) bool { return note.what == "recompute end" && note.view == key }
}

// setJob sets the conclusion of run id's job name in repo, as the bench's phase A writes one.
func (p *ptpRig) setJob(repo string, id int64, name, conclusion string) {
	p.t.Helper()
	tag, err := p.rig.database.Pool.Exec(p.t.Context(), `update delivery_run_jobs set conclusion = $4 where repo = $1 and run_id = $2 and name = $3`, repo, id, name, conclusion)
	if err != nil || tag.RowsAffected() != 1 {
		p.fail("set job %q of run %d of %s to %s: %v (rows affected: %d)", name, id, repo, conclusion, err, tag.RowsAffected())
	}
}

// flip sets run id's production job in repo to conclusion.
func (p *ptpRig) flip(repo string, id int64, conclusion string) {
	p.setJob(repo, id, ptpProduction, conclusion)
}

// record logs one change of kind in the change log's outbox, as the trigger of the table that kind
// writes records one (delivery_change_log_pending), and drains it into the log, as the writer does
// after its commit (delivery.DrainAfterCommit). It writes no row the change names, so it moves no
// answer: what it can move is whether a read takes its change for one to answer.
func (p *ptpRig) record(kind, runKind, repo, ref string, at *time.Time) {
	p.t.Helper()
	if _, err := p.rig.database.Pool.Exec(p.t.Context(),
		`insert into delivery_changes_pending (kind, run_kind, repo, ref, t_old, t_new) values ($1, nullif($2, ''), nullif($3, ''), nullif($4, ''), $5, $5)`,
		kind, runKind, repo, ref, at); err != nil {
		p.fail("record a %s change: %v", kind, err)
	}
	if _, err := delivery.DrainPending(p.t.Context(), p.rig.database.Pool); err != nil {
		p.fail("drain the %s change into the change log: %v", kind, err)
	}
}

// checksRun writes a pull-request checks run of widgets with its one job, as the reconcile writes
// one: its triggers log a run and a run_job change of a pr_checks run, rows no read of the project
// timeline reads.
func (p *ptpRig) checksRun() {
	p.t.Helper()
	p.nextChecks++
	const widgets, job = "acme/widgets", "test / unit"
	id, created := p.nextChecks, p.ago(1)
	started, done := created.Add(time.Minute), created.Add(10*time.Minute)
	conclusion, result := delivery.DeliveryRunConclusionSuccess, delivery.DeliveryJobConclusionSuccess
	ctx := context.Background()
	if err := delivery.UpsertRun(ctx, p.rig.database.Pool, delivery.DeliveryRun{
		Repo: widgets, RunID: id, Kind: delivery.DeliveryRunKindPRChecks, PRNumber: new(int(id)), HeadSHA: "sha" + strconv.FormatInt(id, 10),
		HeadCommitAt: created.Add(-time.Minute), StartedAt: started, CreatedAt: &created, CompletedAt: &done, Conclusion: &conclusion,
		URL: "https://github.com/" + widgets + "/actions/runs/" + strconv.FormatInt(id, 10), HeadBranch: new("feature"), Event: new("pull_request"),
	}); err != nil {
		p.fail("upsert pull-request checks run %d: %v", id, err)
	}
	jobs := []delivery.DeliveryRunJob{{Repo: widgets, RunID: id, Name: job, StartedAt: &started, CompletedAt: &done, Conclusion: &result}}
	if err := delivery.UpsertRunJobs(ctx, p.rig.database.Pool, widgets, id, jobs, true); err != nil {
		p.fail("upsert pull-request checks run %d's job: %v", id, err)
	}
}

// ptpUnmarking is one write of changes that mark no project-timeline view of a preset window
// (TestTheProjectTimelineViewIsMarkedByEveryChangeKindItsReadReads), which the patched read passes
// over as the hub does (projectTimelineChangedRuns).
type ptpUnmarking struct {
	what  string
	write func()
}

// unmarking is the rig's writes of the changes that mark no project-timeline view: an eval_days
// change of a refresher's page and one of its rebuild, as the refresher logs beside each burst of
// job flips it folds, an eval's readings and a version of its definition, a stored Legion fact, a
// filing, a write of the record of deploys and failed changes and the publishing of another
// project's default repository, each recorded and drained as its writer does (record); and a
// pull-request checks run with its job, written as the reconcile writes one (checksRun).
func (p *ptpRig) unmarking() []ptpUnmarking {
	today := p.now.Truncate(24 * time.Hour)
	eval := evals.EvalID("HUB", evals.SlugMergeToProduction)
	return []ptpUnmarking{
		{"a page's eval_days change", func() { p.record(delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByPage, "HUB", eval, &today) }},
		{"a rebuild's eval_days change", func() { p.record(delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByRebuild, "HUB", eval, &today) }},
		{"an eval_readings change", func() { p.record(delivery.ChangeKindEvalReadings, "", "HUB", eval, &today) }},
		{"an eval_versions change", func() { p.record(delivery.ChangeKindEvalVersions, "", "HUB", eval, nil) }},
		{"an issue_facts change", func() { p.record(delivery.ChangeKindIssueFacts, "", "HUB", p.issues[0], nil) }},
		{"an issue_filings change", func() { p.record(delivery.ChangeKindIssueFilings, "", "HUB", p.issues[1], &today) }},
		{"a production_events change", func() { p.record(delivery.ChangeKindProductionEvents, "", "HUB", "1", &today) }},
		{"OTH's default repository published", func() { p.record(delivery.ChangeKindEvalDays, delivery.EvalDaysWrittenByDefaults, "OTH", "", nil) }},
		{"a pull-request checks run and its job", p.checksRun},
	}
}

// step runs write, which commits the changes of one step, and then the recompute of the view they
// mark: it passes the quiet, waits for the view's one recompute, and holds the view's body to the
// route's. It answers the note of that recompute's end, which names the read it ran.
func (p *ptpRig) step(what string, write func()) deliveryHubNote {
	p.t.Helper()
	mark := p.rig.mark()
	write()
	p.rig.passQuiet(p.t)
	p.rig.waitFor(p.t, mark, what+": the end of the view's recompute", viewEnded(p.key))
	p.rig.settle(p.t)
	p.rig.mu.Lock()
	var ended []deliveryHubNote
	for _, note := range p.rig.notes[mark:] {
		if viewEnded(p.key)(note) {
			ended = append(ended, note)
		}
	}
	p.rig.mu.Unlock()
	if len(ended) != 1 {
		p.fail("%s: the view recomputed %d times, want once: %+v", what, len(ended), ended)
	}
	p.drain()
	p.requireOnRoute(what)
	return ended[0]
}

// requireOnRoute fails unless the view's body is the route's, for the window the body names and the
// query the view holds, byte for byte once encoded as a page holds it (liveComparable): a body that
// answers a job a read ago, or a row another read would not, differs.
func (p *ptpRig) requireOnRoute(what string) {
	p.t.Helper()
	p.rig.hub.mu.Lock()
	view := p.rig.hub.generation.views[p.key]
	held := append(json.RawMessage(nil), view.body.body...)
	p.rig.hub.mu.Unlock()
	var shape struct {
		Window delivery.DeliveryWindowView `json:"window"`
	}
	if err := json.Unmarshal(held, &shape); err != nil {
		p.fail("%s: read the body's window: %v", what, err)
	}
	route := getBody(p.t, p.rig.handler, projectTimelineTarget("HUB", shape.Window.From, shape.Window.To, url.Values{}))
	got, want := ptpBytes(p.t, held), ptpBytes(p.t, route)
	if got != want {
		p.fail("%s: the view's body is not the route's for [%s, %s):\nview:  %s\nroute: %s", what, shape.Window.From.Format(time.RFC3339), shape.Window.To.Format(time.RFC3339), got, want)
	}
}

// ptpBytes is a body as a page holds it, the encoding of liveComparable.
func ptpBytes(t *testing.T, body json.RawMessage) string {
	t.Helper()
	raw, err := json.Marshal(liveComparable(t, mustEncodeLive(t, deliveryLiveProjectTimeline, body)))
	if err != nil {
		t.Fatalf("encode the body: %v", err)
	}
	return string(raw)
}

// requireRead fails unless note names the read and the case: read, and fallback, "" for none.
func (p *ptpRig) requireRead(what string, note deliveryHubNote, read, fallback string) {
	p.t.Helper()
	if note.read != read || note.fallback != fallback {
		p.fail("%s: the recompute's note names read %q and fallback %q, want read %q and fallback %q", what, note.read, note.fallback, read, fallback)
	}
}

// TestAProjectTimelineViewAnswersABurstOfDeployJobChangesFromItsHeldRead: an 84-day project-timeline
// view of a history of two source repositories, held after its full read, is answered by the
// patched read for each of the design's steps, one at a time, and after each its body is the
// route's for its window, byte for byte, and the hub's note names the patched read:
//
//   - a production job succeeded and fails, so the pull requests its run shipped move to the next run;
//   - the same job flips back;
//   - a run that shipped pull requests of the other project alone fails, so it ships nothing and
//     joins the project's rows by the source key of its repository;
//   - a run that shipped a pull request fails, so it ships nothing;
//   - a job that is not a production job fails, which changes the run's failed jobs alone;
//   - two runs fail in one change range.
//
// The control, which keeps the held jobs and reads none again, is red from the first step on: the
// body is the one before the flip, which the route's is not.
func TestAProjectTimelineViewAnswersABurstOfDeployJobChangesFromItsHeldRead(t *testing.T) {
	t.Parallel()
	p := newPtpRig(t, ptpOptions{})
	const widgets = "acme/widgets"
	steps := []struct {
		what  string
		write func()
	}{
		{"a production job fails and its pull requests move to the next run", func() { p.flip(widgets, 120, "failure") }},
		{"the same job succeeds again", func() { p.flip(widgets, 120, "success") }},
		{"a run that shipped the other project's pull request alone fails and joins by its source key", func() { p.flip(widgets, 140, "failure") }},
		{"a run that shipped a pull request fails and ships nothing", func() { p.flip(widgets, 180, "failure") }},
		{"a job that is not a production job fails", func() { p.setJob(widgets, 110, ptpSmoke, "failure") }},
		{"two runs fail in one change range", func() { p.flip(widgets, 130, "failure"); p.flip(widgets, 150, "failure") }},
	}
	for _, step := range steps {
		note := p.step(step.what, step.write)
		p.requireRead(step.what, note, readKindPatched, "")
	}
}

// ptpAction is one step of the random sequence: what it writes, and what its recompute may name:
// the cases a read of its changes can end in, the patched read first (a job flip that moves a
// deploy's shipped set can need what the held attribution has not read, F6, or the moment the
// earlier rows are read from, F10, and any other flip needs neither). beside names the writes of
// changes that mark no view it makes beside its flips (ptpUnmarking), none for the rest: they move
// none of the cases its flips allow.
type ptpAction struct {
	what    string
	write   func()
	allowed []string
	beside  []string
}

// TestTheProjectTimelinePatchedReadHoldsTheRoutesBodyOverARandomSequence: a seeded random sequence
// of 64 steps over the rig's history, each of them a flip of a production job of one of the widgets
// and gadgets deploys, a flip of a job that is not a production job, two flips in one change
// range, one of those flips beside one to three writes of the changes that mark no
// project-timeline view (the refresher's eval_days changes and the other kinds, unmarking), or one
// of the changes the patched read never answers (a pull request merged, an issue of a pull request
// retitled, a job of a run before the window), holds the view's body to the route's, byte for
// byte, after every step, and each step's recompute names a read its changes allow. A step whose
// range holds flips and changes that mark no view is allowed what its flips are, never F3, and a
// smoke job's toggle among them the patched read alone, so the sequence fails unless the patched
// read passes over those changes; at least one such step must take it. It prints the seed when it
// fails; PROJECT_TIMELINE_PATCH_SEED runs a seed again.
func TestTheProjectTimelinePatchedReadHoldsTheRoutesBodyOverARandomSequence(t *testing.T) {
	t.Parallel()
	p := newPtpRig(t, ptpOptions{})
	random := rand.New(rand.NewPCG(p.seed, p.seed^0x9e3779b97f4a7c15))
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	type target struct {
		repo string
		id   int64
		job  string
	}
	prod := func(repo string, ids ...int64) []target {
		targets := make([]target, len(ids))
		for i, id := range ids {
			targets[i] = target{repo, id, ptpProduction}
		}
		return targets
	}
	// The jobs a step may flip: the production job of every deploy of the window of either
	// repository but the filler's, those of the four runs before the window, and the smoke jobs of
	// the two runs that hold one. Each is toggled from the conclusion the rig holds for it, so no
	// step writes what a job holds already, which logs no change and leaves the view unmarked.
	targets := append(prod(widgets, 103, 110, 120, 130, 140, 150, 160, 170, 180, 190), prod(gadgets, 210, 220, 230)...)
	before := append(prod(widgets, 100, 101, 102), prod(gadgets, 200)...)
	smokes := []target{{widgets, 110, ptpSmoke}, {widgets, 160, ptpSmoke}}
	state := map[target]string{{widgets, 103, ptpProduction}: "failure", {widgets, 170, ptpProduction}: "failure", {widgets, 160, ptpSmoke}: "failure"}
	toggle := func(t target) {
		next := "failure"
		if state[t] == "failure" {
			next = "success"
		}
		state[t] = next
		p.setJob(t.repo, t.id, t.job, next)
	}
	flipPatched := []string{readKindPatched, fallbackShipped, fallbackEarlier}
	pick := func(of []target) target { return of[random.IntN(len(of))] }
	retitles := 0
	unmarking := p.unmarking()
	// beside is one to three of the writes of changes that mark no view, picked at random, with
	// their names and one write of them all, which a step makes after its flips, as the refresher
	// logs its eval_days changes after the flips it folds.
	beside := func() ([]string, func()) {
		picked := make([]ptpUnmarking, 1+random.IntN(3))
		names := make([]string, len(picked))
		for i := range picked {
			picked[i] = unmarking[random.IntN(len(unmarking))]
			names[i] = picked[i].what
		}
		return names, func() {
			for _, one := range picked {
				one.write()
			}
		}
	}
	actions := []func() ptpAction{
		func() ptpAction {
			t := pick(targets)
			return ptpAction{fmt.Sprintf("flip the production job of run %d of %s", t.id, t.repo), func() { toggle(t) }, flipPatched, nil}
		},
		func() ptpAction {
			t := pick(smokes)
			return ptpAction{fmt.Sprintf("toggle the smoke job of run %d", t.id), func() { toggle(t) }, []string{readKindPatched}, nil}
		},
		func() ptpAction {
			first, second := pick(targets), pick(targets)
			for second == first {
				second = pick(targets)
			}
			return ptpAction{fmt.Sprintf("flip the production jobs of runs %d of %s and %d of %s", first.id, first.repo, second.id, second.repo),
				func() { toggle(first); toggle(second) }, flipPatched, nil}
		},
		func() ptpAction {
			p.nextPR++
			n, merged, issue := p.nextPR, p.ago(float64(1+random.IntN(60))), []string{"", p.issues[0], p.issues[1], p.issues[3]}[random.IntN(4)]
			return ptpAction{fmt.Sprintf("merge pull request %d", n), func() { upsertPR(t, p.rig.database, ptpPR(widgets, n, merged, issue)) }, []string{fallbackChange}, nil}
		},
		func() ptpAction {
			issue := p.issues[random.IntN(3)]
			retitles++
			title := "Retitled " + strconv.Itoa(retitles)
			return ptpAction{fmt.Sprintf("retitle issue %s", issue), func() { patchHubIssue(t, p.rig.handler, issue, map[string]any{"title": title}) }, []string{fallbackOutside}, nil}
		},
		func() ptpAction {
			t := pick(before)
			return ptpAction{fmt.Sprintf("flip the production job of run %d of %s, before the window", t.id, t.repo), func() { toggle(t) }, []string{fallbackRunUnheld}, nil}
		},
		func() ptpAction {
			t := pick(targets)
			names, write := beside()
			return ptpAction{fmt.Sprintf("flip the production job of run %d of %s beside %s", t.id, t.repo, strings.Join(names, ", ")),
				func() { toggle(t); write() }, flipPatched, names}
		},
		func() ptpAction {
			t := pick(smokes)
			names, write := beside()
			return ptpAction{fmt.Sprintf("toggle the smoke job of run %d beside %s", t.id, strings.Join(names, ", ")),
				func() { toggle(t); write() }, []string{readKindPatched}, names}
		},
	}
	weights := []int{8, 3, 3, 2, 2, 2, 3, 2}
	total := 0
	for _, weight := range weights {
		total += weight
	}
	seen := map[string]int{}
	patched, besidePatched := 0, 0
	const steps = 64
	for i := range steps {
		choice := random.IntN(total)
		which := 0
		for ; choice >= weights[which]; which++ {
			choice -= weights[which]
		}
		action := actions[which]()
		what := fmt.Sprintf("step %d: %s", i+1, action.what)
		note := p.step(what, action.write)
		read := note.read
		if note.read == readKindFull {
			read = note.fallback
		}
		allowed := false
		for _, name := range action.allowed {
			allowed = allowed || name == read
		}
		if !allowed {
			p.fail("%s: the recompute's note names read %q and fallback %q, want one of %v", what, note.read, note.fallback, action.allowed)
		}
		seen[read]++
		if note.read == readKindPatched {
			patched++
			if len(action.beside) > 0 {
				besidePatched++
			}
		}
	}
	if patched < steps/2 {
		p.fail("the patched read answered %d of %d steps, want at least half: %v", patched, steps, seen)
	}
	if besidePatched == 0 {
		p.fail("no step whose flips had changes that mark no view beside them took the patched read: %v", seen)
	}
	for _, name := range []string{readKindPatched, fallbackChange, fallbackOutside, fallbackRunUnheld} {
		if seen[name] == 0 {
			p.fail("no step of the sequence ended in %q: %v", name, seen)
		}
	}
	t.Logf("seed %d: %d steps, %d of them patched beside changes that mark no view: %v", p.seed, steps, besidePatched, seen)
}

// TestAProjectTimelineViewTakesTheFullReadInEachFallbackCase: the cases in which the view takes
// the route's full read, each driven once on a view held after its full read, whose recompute's note
// names the full read and the case that sent it there, and whose body is the route's: F1, a view
// of a named window, which never takes the patched read, beside the preset view that does; F2, the
// change log reset; F3, a pull request merged; F4, a job of a run the held read does not list; F5,
// jobs of more runs than the patched read takes; F6, a deploy that ships nothing after a flip, which
// counts for the reader of a repository's source key the held attribution has not read; F7, the
// held read's moment for a row it left out passed; F8, a run whose row is gone; F9, an issue event
// the view's rows name; F10, a flip that moves where the first deploy's earlier rows start; and
// the cap, a hold dropped for the bytes the views hold.
func TestAProjectTimelineViewTakesTheFullReadInEachFallbackCase(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	t.Run("F1 a view of a named window", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		named := projectTimelineRange("HUB", p.ago(70), p.now.Add(24*time.Hour), "")
		spec, refusal := parseDeliveryLiveView(named)
		if refusal != nil {
			t.Fatalf("read the named view: %+v", refusal)
		}
		p.rig.hub.Subscribe(p.conn, subscribeFrame("n", named))
		nextProjectTimelineFrame[DeliveryLiveSnapshot](t, p.conn, "n")
		p.rig.settle(t)
		p.rig.settlePastQuiet(t)
		p.drain()
		mark := p.rig.mark()
		p.flip(widgets, 120, "failure")
		p.rig.passQuiet(t)
		p.rig.waitFor(t, mark, "the end of the named view's recompute", viewEnded(spec.key))
		p.rig.waitFor(t, mark, "the end of the preset view's recompute", viewEnded(p.key))
		p.rig.settle(t)
		p.rig.mu.Lock()
		notes := map[string]deliveryHubNote{}
		for _, note := range p.rig.notes[mark:] {
			if note.what == "recompute end" {
				notes[note.view] = note
			}
		}
		p.rig.mu.Unlock()
		p.requireRead("the named view", notes[spec.key], readKindFull, "")
		p.requireRead("the preset view", notes[p.key], readKindPatched, "")
		p.requireOnRoute("the preset view")
	})
	t.Run("F2 the change log reset", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		note := p.step("a flip after the change log was emptied and restarted", func() {
			truncateChanges(t, p.rig.database)
			p.flip(widgets, 120, "failure")
		})
		p.requireRead("the reset", note, readKindFull, fallbackEpoch)
	})
	t.Run("F3 a pull request merged", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		note := p.step("a pull request merged", func() { upsertPR(t, p.rig.database, ptpPR(widgets, 50, p.ago(5), p.issues[0])) })
		p.requireRead("the merge", note, readKindFull, fallbackChange)
	})
	t.Run("F4 a job of a run the held read does not list", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		note := p.step("the production job of a run before the window fails", func() { p.flip(widgets, 100, "failure") })
		p.requireRead("the run before the window", note, readKindFull, fallbackRunUnheld)
	})
	t.Run("F5 the changes name more runs than the patched read takes", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{fillers: projectTimelinePatchRuns + 6})
		note := p.step("65 runs' production jobs fail in one statement", func() {
			if _, err := p.rig.database.Pool.Exec(t.Context(),
				`update delivery_run_jobs set conclusion = 'failure' where repo = $1 and name = $2 and run_id >= 1000 and run_id < $3`,
				widgets, ptpProduction, 1000+projectTimelinePatchRuns+1); err != nil {
				t.Fatalf("fail %d runs: %v", projectTimelinePatchRuns+1, err)
			}
		})
		p.requireRead("the 65 runs", note, readKindFull, fallbackRuns)
	})
	t.Run("F6 a deploy that ships nothing counts for a source key the held attribution has not read", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		note := p.step("the only deploy of gadgets that ships HUB's pull request fails", func() { p.flip(gadgets, 230, "failure") })
		p.requireRead("the gadgets deploy", note, readKindFull, fallbackShipped)
		// The full read read the key: the next such flip is the patched read's.
		note = p.step("the same deploy succeeds again", func() { p.flip(gadgets, 230, "success") })
		p.requireRead("the same deploy again", note, readKindPatched, "")
	})
	t.Run("F7 a row the held read left out joins the window", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{future: true})
		note := p.step("the clock passes the pull request merged past the window's end", func() { p.rig.clock.Advance(3 * time.Hour) })
		p.requireRead("the entered row", note, readKindFull, fallbackEnters)
	})
	t.Run("F8 a run whose row is gone", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		note := p.step("a production job fails and its run's row is deleted, leaving no change but the job's", func() {
			tx, err := p.rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			var before int64
			if err := tx.QueryRow(t.Context(), `select coalesce(max(seq), 0) from delivery_changes`).Scan(&before); err != nil {
				t.Fatalf("read the change log's head: %v", err)
			}
			for _, statement := range []string{
				`update delivery_run_jobs set conclusion = 'failure' where repo = 'acme/widgets' and run_id = 190 and name = '` + ptpProduction + `'`,
				`delete from delivery_runs where repo = 'acme/widgets' and run_id = 190`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			// The delete logged the run's own change and, as its jobs went with it, a change of each
			// job of a run that is no more, which no read of the log finds a deploy run by; what the
			// patched read must meet is the job's own change before the delete, alone.
			if _, err := tx.Exec(t.Context(), `delete from delivery_changes where seq > $1 and (kind <> 'run_job' or run_kind is distinct from 'deploy')`, before); err != nil {
				t.Fatalf("drop the changes the delete logged: %v", err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit: %v", err)
			}
		})
		p.requireRead("the deleted run", note, readKindFull, fallbackRunGone)
	})
	t.Run("F9 an issue event the view's rows name", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		note := p.step("an issue a pull request names is retitled", func() {
			patchHubIssue(t, p.rig.handler, p.issues[0], map[string]any{"title": "Ship widgets, retitled"})
		})
		p.requireRead("the event", note, readKindFull, fallbackOutside)
	})
	t.Run("F10 a flip moves where the first deploy's earlier rows start", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		note := p.step("the failed run that started the window succeeds", func() { p.flip(widgets, 103, "success") })
		p.requireRead("the first deploy moved", note, readKindFull, fallbackEarlier)
		// The full read holds the earlier rows from the new moment: the flip back moves it again.
		note = p.step("the same run fails again", func() { p.flip(widgets, 103, "failure") })
		p.requireRead("the first deploy moved back", note, readKindFull, fallbackEarlier)
	})
	t.Run("the cap on what the views hold", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{configure: func(h *deliveryHub) { h.heldCap = 1 }})
		p.rig.hub.mu.Lock()
		held, bytes := p.rig.hub.generation.views[p.key].hold, p.rig.hub.generation.heldBytes
		p.rig.hub.mu.Unlock()
		if held != nil || bytes != 0 {
			t.Fatalf("the view holds %v and the generation counts %d bytes, want none past a cap of 1 byte", held != nil, bytes)
		}
		note := p.step("a flip after the cap dropped the hold", func() { p.flip(widgets, 120, "failure") })
		p.requireRead("the dropped hold", note, readKindFull, fallbackCap)
	})
	t.Run("a hold under the cap is counted and let go with its view", func(t *testing.T) {
		p := newPtpRig(t, ptpOptions{})
		heldBytes := func() (int64, int64) {
			p.rig.hub.mu.Lock()
			defer p.rig.hub.mu.Unlock()
			var held int64
			for _, view := range p.rig.hub.generation.views {
				held += view.holdBytes
			}
			return p.rig.hub.generation.heldBytes, held
		}
		counted, held := heldBytes()
		if counted <= 0 || counted != held {
			t.Fatalf("the generation counts %d bytes, its views hold %d, want the same and above 0", counted, held)
		}
		second := projectTimelinePreset("HUB", 28)
		p.rig.hub.Subscribe(p.conn, subscribeFrame("second", second))
		nextProjectTimelineFrame[DeliveryLiveSnapshot](t, p.conn, "second")
		p.rig.settle(t)
		p.rig.settlePastQuiet(t)
		both, held := heldBytes()
		if both <= counted || both != held {
			t.Fatalf("two views hold %d counted bytes of %d held, want more than the first's %d and the same", both, held, counted)
		}
		p.rig.hub.Unsubscribe(p.conn, "second")
		if after, held := heldBytes(); after != counted || held != counted {
			t.Fatalf("after the second view left the generation counts %d bytes of %d held, want the first's %d", after, held, counted)
		}
	})
}

// TestTheProjectTimelineViewIsMarkedByEveryChangeKindItsReadReads holds touchedBy, which the hub
// marks views with and the patched read's F3 asks of each change after the hold's position
// (projectTimelineChangedRuns), to what a project-timeline view of a preset window reads. Each row
// is a change, whether it marks the view, and why: every change kind delivery/changes.go declares
// has at least one row (the kinds are read from its ChangeKind constants, so a kind added later
// fails here until it has one), and a kind whose forms touchedBy tells apart has a row for each
// form. Every kind the timeline's read reads marks the view: runs, run jobs, pull requests, deploy
// runs, the settings, session groups, the moves of the kept and the default repositories, and the
// attribution's inputs. A change that marks it not is one the patched read passes over, as the hub
// passes over it.
func TestTheProjectTimelineViewIsMarkedByEveryChangeKindItsReadReads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	spec, refusal := parseDeliveryLiveView(projectTimelinePreset("HUB", 84))
	if refusal != nil {
		t.Fatalf("read the project-timeline view: %+v", refusal)
	}
	// The view as its last read leaves it: its window runs from 84 days before now to the present.
	view := &deliveryView{spec: spec, from: now.Add(-spec.days())}
	ago := func(days float64) *time.Time {
		at := now.Add(-time.Duration(days * 24 * float64(time.Hour)))
		return &at
	}
	today, later := now.Truncate(24*time.Hour), now.Add(2*time.Hour)
	const widgets = "acme/widgets"
	deploy, checks := string(delivery.DeliveryRunKindDeploy), string(delivery.DeliveryRunKindPRChecks)
	eval := evals.EvalID("HUB", evals.SlugMergeToProduction)
	rows := []struct {
		what   string
		change delivery.Change
		marks  bool
		why    string
	}{
		{"a deploy run started in the window", delivery.Change{Kind: delivery.ChangeKindRun, RunKind: deploy, Repo: widgets, Ref: "7", TOld: ago(10), TNew: ago(10)}, true,
			"the window's deploy runs are rows, and each decides which pull requests a deploy ships first (ShippedBy), by which the deploy counts for a project: an input of the attribution"},
		{"a deploy run created before the window", delivery.Change{Kind: delivery.ChangeKindRun, RunKind: deploy, Repo: widgets, Ref: "8", TOld: ago(100), TNew: ago(100)}, true,
			"a run of any age whose production job lands late ships first a pull request a deploy of the window shipped until then (pop.windowShipped), and the waiting line at the window's start reads deploy runs of any age"},
		{"a pull-request checks run", delivery.Change{Kind: delivery.ChangeKindRun, RunKind: checks, Repo: widgets, Ref: "9", TOld: ago(10), TNew: ago(10)}, false,
			"the read reads the deploy runs on main alone (ReadWindowRuns); a pull-request checks run is a row of the Pipeline and of pr-ci"},
		{"a job of a deploy run of the window", delivery.Change{Kind: delivery.ChangeKindRunJob, RunKind: deploy, Repo: widgets, Ref: "7", TOld: ago(10), TNew: ago(10)}, true,
			"a deploy run's jobs decide whether it shipped and what it shipped first: the one change the patched read answers itself"},
		{"a job of a deploy run created before the window", delivery.Change{Kind: delivery.ChangeKindRunJob, RunKind: deploy, Repo: widgets, Ref: "8", TOld: ago(100), TNew: ago(100)}, true,
			"as the run's own change: its job can move what a deploy of the window ships first, and the patched read sends it to the full read (F4)"},
		{"a job of a pull-request checks run", delivery.Change{Kind: delivery.ChangeKindRunJob, RunKind: checks, Repo: widgets, Ref: "9", TOld: ago(10), TNew: ago(10)}, false,
			"the read reads the jobs of deploy runs alone; a pull-request checks run's jobs are rows of the Pipeline and of pr-ci"},
		{"a pull request merged in the window", delivery.Change{Kind: delivery.ChangeKindPullRequest, Repo: widgets, Ref: "5", TNew: ago(10)}, true,
			"a merge of the window is a row, and its issue key, title, branch and commits are the attribution's inputs, which choose the project it counts for"},
		{"a pull request merged before the window", delivery.Change{Kind: delivery.ChangeKindPullRequest, Repo: widgets, Ref: "6", TOld: ago(100), TNew: ago(100)}, true,
			"the waiting line at the window's start and a deploy's first-shipped set read merges of any age before the window's end"},
		{"a pull request not merged", delivery.Change{Kind: delivery.ChangeKindPullRequest, Repo: widgets, Ref: "7"}, true,
			"a change that carries no time is taken as touching every timeline view (touchedByDeliveryRow), which marks more than the read needs and never less"},
		{"a pull request merged past the present", delivery.Change{Kind: delivery.ChangeKindPullRequest, Repo: widgets, Ref: "8", TNew: &later}, false,
			"merged past the window's end, the present: touchedByDeliveryRow marks a preset view for merges before its end alone, and the patched read passes over it as the hub does"},
		{"a session group", delivery.Change{Kind: delivery.ChangeKindSessionGroup, Ref: "group"}, true,
			"the first page carries the session groups of the sessions its pull requests name (session_groups)"},
		{"a write of the delivery settings", delivery.Change{Kind: delivery.ChangeKindSettings}, true,
			"the settings hold the freshness the body states and every setting the recorded rules do not keep (touchedByDeliveryRow)"},
		{"a stored Legion fact of an issue", delivery.Change{Kind: delivery.ChangeKindIssueFacts, Repo: "HUB", Ref: "HUB-1"}, false,
			"the Legion board alone reads the stored facts; the timeline reads an issue's title, priority and project from the issue, whose writes reach the hub as events (movedBy, F9)"},
		{"readings of an eval of the project", delivery.Change{Kind: delivery.ChangeKindEvalReadings, Repo: "HUB", Ref: eval, TOld: &today, TNew: &today}, false,
			"an eval's readings are rows of the evals and items views, and the project timeline reads none"},
		{"a version of a delivery eval of the project", delivery.Change{Kind: delivery.ChangeKindEvalVersions, Repo: "HUB", Ref: eval}, false,
			"the project timeline carries no measures (the eval routes answer those), so no eval's definition or target moves it"},
		{"a page's day rows of an eval of the project", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenByPage, Repo: "HUB", Ref: eval, TOld: &today, TNew: &today}, false,
			"the refresher's write of the days a burst of flips moves, which lands beside the flips: the project timeline folds no day row"},
		{"a rebuild's day rows of an eval of the project", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenByRebuild, Repo: "HUB", Ref: eval, TOld: &today, TNew: &today}, false,
			"a rebuild's write of an eval's day rows, which the project timeline does not fold"},
		{"the settings rewrite's day rows of an eval", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenBySettingsRewrite, Repo: "HUB", Ref: eval, TOld: &today, TNew: &today}, true,
			"logged by the commit that records the rules every delivery view answers under (readDeliveryRules, evals.BuiltSettingsIn)"},
		{"the settings applied: the kept repositories moved", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenBySettingsRewrite}, true,
			"the commit that moves the source repositories recorded with the day rows (eval_days_rules) records the rules every delivery view answers under"},
		{"the rules recorded", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenBySettingsRewrite, Ref: delivery.SettingsRecordedRef}, true,
			"the refresher's word that it recorded the rules every delivery view answers under"},
		{"the project's default repository published", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenByDefaults, Repo: "HUB"}, true,
			"a row no issue attributes counts for the projects that read the owner key of its repository under the published defaults: an input of the attribution"},
		{"the judging project of a deploy repository moved", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenByDefaults, Repo: widgets, Ref: delivery.DefaultsJudgingRef}, true,
			"a deploy that ships nothing counts for the project whose deploy source reads its repository under the published defaults: an input of the attribution, whose change names the repository and not the projects"},
		{"another project's default repository published", delivery.Change{Kind: delivery.ChangeKindEvalDays, RunKind: delivery.EvalDaysWrittenByDefaults, Repo: "OTH"}, false,
			"a row counts for HUB as HUB's own or through an owner key HUB reads (evals.Attribution): another project's default moves what that project reads, never what HUB reads"},
		{"a filing of a Legion session", delivery.Change{Kind: delivery.ChangeKindIssueFilings, Repo: "HUB", Ref: "HUB-1", TNew: &today}, false,
			"the refresher alone reads a filing, into the Legion evals' day rows"},
		{"a write of the record of deploys and failed changes", delivery.Change{Kind: delivery.ChangeKindProductionEvents, Repo: "HUB", Ref: "1", TNew: &today}, false,
			"the refresher alone reads the record, into the failure evals' day rows; the timeline's deploys are its deploy runs"},
	}
	declared := changeKindsDeclared(t)
	named := map[string]bool{}
	for _, row := range rows {
		if !slices.Contains(declared, row.change.Kind) {
			t.Errorf("%s: kind %q is no ChangeKind constant of delivery/changes.go %v", row.what, row.change.Kind, declared)
		}
		named[row.change.Kind] = true
		if got := view.touchedBy(row.change, now); got != row.marks {
			t.Errorf("%s: touchedBy(a 84-day project-timeline view) = %t, want %t: %s", row.what, got, row.marks, row.why)
		}
	}
	for _, kind := range declared {
		if !named[kind] {
			t.Errorf("change kind %q (delivery/changes.go) has no row: say whether it marks a project-timeline view of a preset window, and why", kind)
		}
	}
}

// changeKindsDeclared is the value of every ChangeKind constant delivery/changes.go declares, read
// from the file, so a kind added there is one a table over every kind must name.
func changeKindsDeclared(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../delivery/changes.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse delivery/changes.go: %v", err)
	}
	var kinds []string
	for _, decl := range file.Decls {
		constants, ok := decl.(*ast.GenDecl)
		if !ok || constants.Tok != token.CONST {
			continue
		}
		for _, spec := range constants.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if !strings.HasPrefix(name.Name, "ChangeKind") {
					continue
				}
				if i >= len(value.Values) {
					t.Fatalf("delivery/changes.go declares %s with no value of its own", name.Name)
				}
				literal, ok := value.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatalf("delivery/changes.go declares %s as no string literal", name.Name)
				}
				kind, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatalf("read %s's value %s: %v", name.Name, literal.Value, err)
				}
				kinds = append(kinds, kind)
			}
		}
	}
	if len(kinds) == 0 {
		t.Fatal("delivery/changes.go declares no ChangeKind constant")
	}
	return kinds
}
