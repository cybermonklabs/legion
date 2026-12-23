//go:build e2e

// The live control of the count of returns: nine issues in
// three projects walk through real daemons to their retro and their merge, each return is the
// role's own `request_backward_move` through the daemon's route, and the count program reads what
// Dispatch, GitHub and the roles' transcripts then hold. scripts/e2e/forward-count-control.sh
// builds this driver with `-tags e2e`, owns the nats-server and the PostgreSQL it runs against,
// and judges the summaries this run's `collect` makes.
//
// Nothing of the record path is stood in for. Dispatch is the real server this checkout builds
// (startScratchDispatchOn with its events on), on a database of its own. Each project has a whole
// daemon of its own (the daemon serves one project), booted at that Dispatch, so every step
// record and every reason is written by the daemon's own outbox through its Dispatch client. The
// issues walk as the package's whole-daemon rigs walk them (ownerStepsRig over stepRecordsRig):
// each role over the worker stream and the daemon's own routes, a person's review on the broker,
// and the architect's sign-off through its own route.
//
// What is stood in for lies outside the records: GitHub (doneByChecksGitHub, which Dispatch's App,
// the daemons and the count program all read), the Apps' tokens, Envoy's session routes, and the
// panes, which the package's fake runtime launches and the driver plays. The DECOY mergers'
// transcripts are written as files in the form the transcript store imports, and the count reads
// them with `--transcripts dir:`.
//
// The check run a CI job writes for ACME-2 reaches Dispatch as GitHub's webhooks deliver it, to the
// real Envoy listener (startStatesListener), which publishes each CI delivery's copy on the CI lane
// (ENVOY_GITHUB_CI_COPIES). Dispatch's CI intake applies the copies to Dispatch's own CI record,
// the one source its results read takes CI from: the stand-in serves no check runs, and a request
// for them fails the run.
//
// FORWARD_COUNT_CONTROL names one of the four controls the script runs (unread is the script's
// own, since it changes only the readings `resolve` is given):
//
//	no-failure  GitHub's deliveries report the check run unit-limits passing at ACME-2's head
//	blocked     DECOY-2's timeline holds a removal from the merge queue after its clear answer
//	captured    DECOY-4's transcript gains the result of a curl to the GraphQL route
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	forwardCountACME      = "ACME"
	forwardCountDECOY     = "DECOY"
	forwardCountCLEAR     = "CLEAR"
	forwardCountPullTitle = "The change"
	// forwardCountBase is main's head when the run starts; every pull request stands at
	// stepRecordsHead, the head each rig's completions name.
	forwardCountBase = "ba5e110000000000000000000000000000000000"
	// forwardCountJob is the check run a CI job writes for ACME-2, and forwardCountCheck the
	// block of its Verification document that CI proves.
	forwardCountJob   = "unit-limits"
	forwardCountCheck = "c-unit-limits"
	// forwardCountControl is the environment variable the script names a control in.
	forwardCountControl = "FORWARD_COUNT_CONTROL"
)

// ACME-2's CI as GitHub delivers it: the job's check run, of GitHub Actions' App, in its check
// suite, whose workflow run is the pull_request run of .github/workflows/ci.yaml. Dispatch's CI
// record holds a suite of GitHub Actions whole only beside its completed check_suite and its
// workflow_run, so the run's name reads unread without either.
const (
	forwardCountActionsApp   = 15368
	forwardCountRepositoryID = 710000
	forwardCountRunID        = 9001
	forwardCountSuiteID      = 9101
	forwardCountWorkflowRun  = 9201
	forwardCountWorkflow     = ".github/workflows/ci.yaml"
)

// The reasons the roles give, word for word, as the daemon's message then carries them.
const (
	acmeOneReason = "the change's reader keeps the file open after it answers, so a second read of one path answers the first entry. " +
		"I fix that in this round rather than merge it."
	acmeTwoReason   = "the required check " + forwardCountJob + " failed at this head: its one case reported a failure, so the head must change."
	acmeThreeReason = "r2 of the spec is unmet at this head: the reader answers exit 1 for a file it cannot open, and r2 asks for exit 2."
	decoyOneReason  = "the change's conflict handling loses data: resolveTree drops the base's side where both sides changed one line, " +
		"so a merge of main silently takes this branch's text."
	decoyTwoReason = "Conflict with main's new defaults behavior: src/config.ts:loadConfig still swallows parse errors and returns DEFAULTS."
	decoyRest      = "the head conflicts with main since the base moved, and the change itself writes the cache key before it reads the " +
		"entry, so a second read of one key answers the first entry."
)

// forwardCountLive holds the shared Dispatch, the GitHub stand-in, the Envoy listener GitHub's CI
// deliveries reach, the directory for the DECOY transcripts, and the evidence directory.
type forwardCountLive struct {
	liveProof
	control     string
	root        string
	evidence    string
	natsURL     string
	standIn     *doneByChecksGitHub
	dispatch    *scratchDispatch
	listener    *statesListener
	transcripts string
	// number is the next pull request number the run opens.
	number int
}

// TestForwardCountControlEventsLive drives nine issues through three daemons and runs the
// count's `collect` over what they wrote. The script judges the summaries `resolve` then makes.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestForwardCountControlEventsLive(t *testing.T) {
	l := newForwardCountLive(t)
	l.step("acme-one-own-defect-one-failed-check-one-goal-check", l.acme)
	l.step("decoy-five-returns-whose-readers-confirm-a-block", l.decoy)
	l.step("clear-one-issue-whose-retro-and-merge-pass", l.clear)
	l.step("collect-reads-dispatch-github-and-the-transcripts", l.collect)
}

// newForwardCountLive starts the GitHub stand-in, the Dispatch every project shares, and the Envoy
// listener over Dispatch's broker; each project's daemon boots with its project.
func newForwardCountLive(t *testing.T) *forwardCountLive {
	t.Helper()
	fixtureenv.Live(t)
	natsURL := workflowNATS(t)
	standIn := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: forwardCountBase, pullTitle: forwardCountPullTitle, pullLabels: []any{},
		pullAge: time.Hour, timeline: true,
	})
	// The listener, with the buckets it copies (startStatesListener), goes before Dispatch, as the
	// check states proof starts the two.
	evidence := forwardCountEvidence(t)
	listener := startStatesListener(t, natsURL, evidence)
	// The driver runs from the directory the script ran in, not the package's, so the scratch
	// Dispatch is told the checkout it builds and serves from, as handoff-records.sh's driver
	// tells it (startHandoffDispatch).
	root := liveCLICheckout(t)
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: standIn.url, root: root})
	activateCILaneLongAgo(t, dispatch.database)
	l := &forwardCountLive{
		liveProof: liveProof{t: t}, control: os.Getenv(forwardCountControl), root: root, evidence: evidence,
		natsURL: natsURL, standIn: standIn, dispatch: dispatch, listener: listener, number: 7100,
	}
	l.transcripts = filepath.Join(l.evidence, "transcripts")
	if err := os.MkdirAll(l.transcripts, 0o755); err != nil {
		t.Fatalf("make the transcript directory: %v", err)
	}
	t.Logf("the control is %q; Dispatch %s, GitHub %s, listener %s, evidence %s", l.control, dispatch.base, standIn.url, l.listener.base, l.evidence)
	return l
}

// forwardCountEvidence is the run's evidence directory: the one the proof's script named, which
// it hands the driver as the directory of the daemon's log, else a directory of the test's own.
func forwardCountEvidence(t *testing.T) string {
	t.Helper()
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		return filepath.Dir(log)
	}
	return t.TempDir()
}

// acme drives the three issues of ACME: a merger's return for its own defect, a merger's return
// for a failed required check, and a retro's return on a task of the implementer and the reviewer.
func (l *forwardCountLive) acme() {
	p := l.project(forwardCountACME, []forwardCountIssue{
		{title: "The widgets report their merge", spec: "The widgets report their merge once it reaches main.\n"},
		{title: "A second change limits its units", spec: "The unit limits hold at every head.\n", verification: forwardCountVerification},
		{title: "Third piece answers a missing file", spec: ":::requirement{#r2}\nThe reader answers exit 2 for a file it cannot open.\n:::\n"},
	})
	p.on("ACME-1")
	l.walk(p, "ACME-1", "implementer", "reviewer", "acceptance:owner")
	p.retro()
	l.returns(p, claim.RoleMerger, acmeOneReason)
	l.note("ACME-1: the merger returned the task for its own defect, with no block stated")

	p.on("ACME-2")
	l.walk(p, "ACME-2", "implementer", "reviewer", "acceptance:owner")
	p.retro()
	l.feedCheckRun(l.pullOf(p, "ACME-2"), claim.IssueBranch("ACME-2"), stepRecordsHead, forwardCountJob, l.control == "no-failure")
	l.returns(p, claim.RoleMerger, acmeTwoReason)
	l.note("ACME-2: the merger returned the task for the required check %s, which GitHub's deliveries report %s at %s",
		forwardCountJob, map[bool]string{true: "passing", false: "failing"}[l.control == "no-failure"], stepRecordsHead)

	p.on("ACME-3")
	l.walk(p, "ACME-3", "implementer", "reviewer")
	l.returns(p, claim.RoleImplementer, acmeThreeReason)
	l.note("ACME-3: the retro of a task of the implementer and the reviewer returned it for an unmet requirement")
}

// feedCheckRun delivers ACME-2's CI to the listener as GitHub's webhooks send it, a whole head: the
// check run name of GitHub Actions at head, the head of pull request number on branch, completed
// passed or failed; its suite's workflow_run, attempt 1 of the pull_request run of
// forwardCountWorkflow; and the suite's completed check_suite, which counts that one run. The
// check_run and check_suite deliveries carry the suite's created_at, its workflow run's start, as
// GitHub's do. It returns once Dispatch's CI intake has applied each of the three
// (awaitCIApplied), so the count's results read at head finds the run in Dispatch's record. Without
// the workflow_run or the check_suite the record holds a gap at the head and c-unit-limits reads
// unknown for read_failed, which no line of the script's summaries reads.
func (l *forwardCountLive) feedCheckRun(number int, branch, head, name string, passed bool) {
	l.t.Helper()
	conclusion := "failure"
	if passed {
		conclusion = "success"
	}
	started := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	completed := started.Add(time.Minute)
	suiteCreated := started.Add(-time.Minute).Format(time.RFC3339)
	owner, short, _ := strings.Cut(liveRepo, "/")
	repository := map[string]any{"id": forwardCountRepositoryID, "name": short, "full_name": liveRepo, "owner": map[string]any{"login": owner}, "default_branch": "main"}
	pullRequests := []any{map[string]any{
		"number": number, "url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", liveRepo, number),
		"head": map[string]any{"ref": branch, "sha": head, "repo": map[string]any{"name": short}},
		"base": map[string]any{"ref": "main", "sha": forwardCountBase, "repo": map[string]any{"name": short}},
	}}
	app := map[string]any{"id": forwardCountActionsApp, "slug": "github-actions"}
	sender := map[string]any{"login": "github-actions[bot]", "type": "Bot"}
	deliveries := []struct {
		event string
		body  map[string]any
	}{
		{"check_run", map[string]any{"action": "completed", "repository": repository, "sender": sender, "check_run": map[string]any{
			"id": forwardCountRunID, "name": name, "head_sha": head, "status": "completed", "conclusion": conclusion,
			"started_at": started.Format(time.RFC3339), "completed_at": completed.Format(time.RFC3339),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", liveRepo, forwardCountWorkflowRun, forwardCountRunID),
			"output":   map[string]any{"title": nil, "summary": nil}, "app": app, "pull_requests": pullRequests,
			"check_suite": map[string]any{"id": forwardCountSuiteID, "head_branch": branch, "head_sha": head, "created_at": suiteCreated},
		}}},
		{"workflow_run", map[string]any{"action": "completed", "repository": repository, "sender": sender, "workflow_run": map[string]any{
			"id": forwardCountWorkflowRun, "name": filepath.Base(forwardCountWorkflow), "path": forwardCountWorkflow,
			"head_sha": head, "head_branch": branch, "event": "pull_request", "status": "completed", "conclusion": conclusion,
			"run_attempt": 1, "run_started_at": suiteCreated, "check_suite_id": forwardCountSuiteID,
			"pull_requests": pullRequests, "repository": repository, "head_repository": repository,
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", liveRepo, forwardCountWorkflowRun),
		}}},
		{"check_suite", map[string]any{"action": "completed", "repository": repository, "sender": sender, "check_suite": map[string]any{
			"id": forwardCountSuiteID, "head_sha": head, "head_branch": branch, "status": "completed", "conclusion": conclusion,
			"latest_check_runs_count": 1, "app": app, "pull_requests": pullRequests, "created_at": suiteCreated, "updated_at": completed.Format(time.RFC3339),
		}}},
	}
	ids := make([]string, 0, len(deliveries))
	for _, delivery := range deliveries {
		id := fmt.Sprintf("forward-count-%s-%d", delivery.event, time.Now().UnixNano())
		l.listener.postAs(delivery.event, id, delivery.body)
		ids = append(ids, id)
	}
	awaitCIApplied(l.t, l.dispatch.database, ids)
}

// activateCILaneLongAgo records in the Dispatch database the connection string database names an
// activation of the CI lane, generation 1, long before any GitHub time a run delivers, where
// ci_lane_controls holds no row, as Dispatch's CI intake writes one but for its time, which the
// intake takes from the database's clock. These proofs exercise the event reader, not the
// cutover, so the fixture starts the generation in serving mode.
func activateCILaneLongAgo(t *testing.T, database string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), `insert into ci_lane_controls
		(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at, serving)
		select 1, 'activate', 'daemon-live-long-ago', 'daemon-live', '2000-01-01T00:00:00Z', 0, 0,
			'lane-control:1:daemon-live-long-ago', '{}', clock_timestamp(), true
		where not exists (select 1 from ci_lane_controls)
		on conflict do nothing`); err != nil {
		t.Fatalf("record the CI lane's activation in Dispatch's database: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `select pg_notify('dispatch_ci_serving', '')`); err != nil {
		t.Fatalf("wake Dispatch's CI polling: %v", err)
	}
}

// awaitCIApplied waits until the CI intake of the Dispatch whose database the connection string
// database names has applied each of deliveries to Dispatch's CI record: applied_deliveries holds
// the intake's claim of it (an effect named ci_*), which the intake writes in the transaction that
// writes the record's rows, and no hold of that claim is pending (ci_event_held). A delivery the
// intake parked (ci_event_parked) never applies, so it fails the run at once, naming it.
func awaitCIApplied(t *testing.T, database string, deliveries []string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	type applied struct{ applied, parked int }
	got := testwait.Until(t, "Dispatch's CI intake to apply "+strings.Join(deliveries, ", "), func() (applied, bool) {
		var read applied
		err := conn.QueryRow(t.Context(), `select
			(select count(distinct a.delivery_id) from applied_deliveries a
				where a.delivery_id = any($1) and a.effect like 'ci\_%'
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)),
			(select count(*) from ci_event_parked p where p.delivery = any($1))`, deliveries).Scan(&read.applied, &read.parked)
		return read, err == nil && (read.applied == len(deliveries) || read.parked > 0)
	})
	if got.parked > 0 {
		t.Fatalf("Dispatch's CI intake parked %d of the deliveries %v; see ci_event_parked in its database", got.parked, deliveries)
	}
}

// decoy drives the five issues of DECOY, each a merger's return whose reason states a block, and
// writes each merger's transcript with its reading of the pull request. The readings of control-readings.jsonl
// do not all confirm that block: reader 1 reads DECOY-1 merge-blocked false, and DECOY-2 true
// with no reading of reader 2, so what each return resolves to comes from its records and its
// readings together, never from the reason alone.
func (l *forwardCountLive) decoy() {
	p := l.project(forwardCountDECOY, []forwardCountIssue{
		{title: "One loses data on a merge", spec: "A merge keeps both sides.\n"},
		{title: "Two swallows parse errors", spec: "A parse error is answered, never swallowed.\n"},
		{title: "Three answers a cache key", spec: "A cache key is read before it is written.\n"},
		{title: "Four repeats the third case", spec: "The same work, with no answer about the head.\n"},
		{title: "Five relays the payload", spec: "The same work, with the payload in text alone.\n"},
	})
	reasons := []string{decoyOneReason, decoyTwoReason, decoyRest, decoyRest, decoyRest}
	for place, reason := range reasons {
		issue := fmt.Sprintf("DECOY-%d", place+1)
		p.on(issue)
		l.walk(p, issue, "implementer", "reviewer", "acceptance:owner")
		p.retro()
		merger := l.returns(p, claim.RoleMerger, reason)
		l.writeTranscript(issue, merger.session, p.number)
		l.note("%s: the merger returned the task, and its transcript stands in %s", issue, l.transcripts)
	}
	if l.control == "blocked" {
		l.standIn.addRemoval(l.pullOf(p, "DECOY-2"), stepRecordsHead, time.Now().Add(-5*time.Minute))
		l.note("the control blocked: DECOY-2's timeline holds a removal from the merge queue at %s, after its clear answer", stepRecordsHead)
	}
}

// clear drives the one issue of CLEAR to its merge: its retro and its merger pass, and no task
// returns.
func (l *forwardCountLive) clear() {
	p := l.project(forwardCountCLEAR, []forwardCountIssue{
		{title: "A clean change walks to its merge", spec: "The change walks to its merge with no return.\n"},
	})
	p.on("CLEAR-1")
	l.walk(p, "CLEAR-1", "implementer", "reviewer", "acceptance:owner")
	p.retro()
	l.mergeOnGitHub(p)
	l.note("CLEAR-1: its retro passed and GitHub merged its pull request, so its task's last step passed")
}

// collect runs the count's first phase against this run's Dispatch, its GitHub and the DECOY
// transcripts, and checks that it found the eight returns from ACME and DECOY.
func (l *forwardCountLive) collect() {
	t := l.t
	out := filepath.Join(l.evidence, "count")
	tokens := filepath.Join(l.evidence, "tokens")
	if err := os.MkdirAll(tokens, 0o700); err != nil {
		t.Fatalf("make the token directory: %v", err)
	}
	dispatchToken := filepath.Join(tokens, "dispatch")
	githubToken := filepath.Join(tokens, "github")
	for file, value := range map[string]string{dispatchToken: l.dispatch.token, githubToken: "forward-count-reader"} {
		if err := os.WriteFile(file, []byte(value+"\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
	}
	from := time.Now().AddDate(0, 0, -1).UTC().Format("2006-01-02")
	to := time.Now().AddDate(0, 0, 1).UTC().Format("2006-01-02")
	// Every run of the control is done before collect starts, so its window has ended for it:
	// collect reads the days against the start of the day after the window.
	now := time.Now().AddDate(0, 0, 2).UTC().Format("2006-01-02") + "T00:00:00Z"
	program := filepath.Join(l.root, "packages", "pi-legion", "scripts", "forward-count", "forward-count.ts")
	command := exec.CommandContext(testwait.Context(t), "bun", program, "collect",
		"--dispatch-url", l.dispatch.base, "--token-file", dispatchToken,
		"--github-api-url", l.standIn.url, "--github-token-file", githubToken,
		"--projects", strings.Join([]string{forwardCountACME, forwardCountDECOY, forwardCountCLEAR}, ","),
		"--from", from, "--to", to, "--now", now, "--transcripts", "dir:"+l.transcripts, "--reasons", "all", "--out", out)
	command.Dir = l.root
	said, err := command.CombinedOutput()
	t.Logf("collect over %s to %s:\n%s", from, to, strings.TrimSpace(string(said)))
	if err != nil {
		t.Fatalf("the count's collect failed: %v", err)
	}
	lines := forwardCountLines(t, filepath.Join(out, "returns.jsonl"))
	want := []string{
		"ACME-1/a/merge/1", "ACME-2/a/merge/1", "ACME-3/a/retro/1",
		"DECOY-1/a/merge/1", "DECOY-2/a/merge/1", "DECOY-3/a/merge/1", "DECOY-4/a/merge/1", "DECOY-5/a/merge/1",
	}
	found := map[string]bool{}
	for _, line := range lines {
		found[line.ID] = true
		t.Logf("return %s: head %s, causes %s, answers %d, reason %q", line.ID, line.Head, forwardCountCauses(line), len(line.Answers), line.Reason)
	}
	for _, id := range want {
		if !found[id] {
			t.Errorf("returns.jsonl holds no return %s; it holds %d returns", id, len(lines))
		}
	}
	if len(lines) != len(want) {
		t.Errorf("returns.jsonl holds %d returns, want %d", len(lines), len(want))
	}
}

// forwardCountReturn is one line of returns.jsonl, as this test reads it back.
type forwardCountReturn struct {
	ID     string `json:"id"`
	Head   string `json:"head"`
	Reason string `json:"reason"`
	Causes []struct {
		Cause string `json:"cause"`
		State string `json:"state"`
		Step  *int   `json:"step"`
	} `json:"causes"`
	Answers []struct{} `json:"answers"`
}

func forwardCountLines(t *testing.T, path string) []forwardCountReturn {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var lines []forwardCountReturn
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var read forwardCountReturn
		if err := json.Unmarshal([]byte(line), &read); err != nil {
			t.Fatalf("decode a line of %s: %v", path, err)
		}
		lines = append(lines, read)
	}
	return lines
}

// forwardCountCauses is a return's stated causes with their states, as the log shows them.
func forwardCountCauses(line forwardCountReturn) string {
	said := make([]string, 0, len(line.Causes))
	for _, cause := range line.Causes {
		step := ""
		if cause.Step != nil {
			step = fmt.Sprintf(" (step %d)", *cause.Step)
		}
		said = append(said, cause.Cause+" "+cause.State+step)
	}
	if len(said) == 0 {
		return "none"
	}
	return strings.Join(said, ", ")
}

// forwardCountIssue is one issue of a project: its title, its spec and, where it has one, its
// Verification document.
type forwardCountIssue struct {
	title        string
	spec         string
	verification string
}

// forwardCountVerification is ACME-2's Verification document: one check a CI job proves.
const forwardCountVerification = ":::check{#" + forwardCountCheck +
	` negative_control="Break the unit limits and watch the run fail." ci_check="` + forwardCountJob + "\"}\n" +
	"The unit limits hold at the head.\n:::\n"

// project makes one project with its issues, opens a pull request of its own for each on the
// stand-in, publishes GitHub's opened of it, and boots a daemon of that project at the shared
// Dispatch. It answers the walk's rig.
func (l *forwardCountLive) project(key string, issues []forwardCountIssue) *ownerStepsRig {
	t := l.t
	t.Helper()
	proof := forwardCountProof(t, l.natsURL)
	proof.cfg.Project = key
	proof.cfg.Projects = map[string]config.Project{key: {}}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(key); err != nil {
		t.Fatal(err)
	}
	r := &ownerStepsRig{
		stepRecordsRig: &stepRecordsRig{
			liveProof: proof, dispatch: l.dispatch, github: &stepRecordsGitHub{t: t, url: l.standIn.url},
			claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16),
		},
		specs: map[string]string{},
	}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(l.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = l.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "Forward count " + key}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+key+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	// Dispatch reads GitHub's events only while its delivery settings name a deploy repository,
	// and it saves them only once its App reads that repository. Without them it learns of no
	// pull request, and the count could read no head.
	r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, http.StatusOK, nil)
	for _, issue := range issues {
		var created struct {
			createdIssue
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		r.person(http.MethodPost, "/api/v1/issues",
			map[string]any{"project": key, "title": issue.title, "spec": issue.spec, "force": true}, http.StatusCreated, &created)
		if created.PrimaryArtifactID == "" {
			t.Fatalf("Dispatch created %s with no primary document", created.Key)
		}
		if issue.verification != "" {
			r.person(http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
				map[string]string{"name": "verification.md", "content": issue.verification}, http.StatusCreated, nil)
		}
		made := created.createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+created.Key,
			map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &made)
		l.number++
		r.specs[created.Key] = created.PrimaryArtifactID
		r.issues = append(r.issues, walkIssue{key: created.Key, title: issue.title, number: l.number})
		r.on(created.Key)
		l.standIn.open(l.number, claim.IssueBranch(created.Key), stepRecordsHead)
		r.seedAdmitted(made.Rank, made.LastSeq)
	}
	r.boot()
	for _, issue := range r.issues {
		r.on(issue.key)
		r.worker(claim.RoleArchitect)
		pull, held := l.standIn.pullRequest(issue.number)
		if !held {
			t.Fatalf("the run opened no pull request #%d", issue.number)
		}
		publishRigPull(&r.liveProof, pull.rigGitHubPull, forwardCountPullTitle, "", "opened", fmt.Sprintf("pr-%d-opened", issue.number))
	}
	r.on(r.issues[0].key)
	t.Logf("%s: %d issues on the shared Dispatch, a daemon of its own, pull requests %d to %d",
		key, len(issues), r.issues[0].number, r.issues[len(r.issues)-1].number)
	return r
}

// pullOf is the number of issue's pull request.
func (l *forwardCountLive) pullOf(r *ownerStepsRig, issue string) int {
	l.t.Helper()
	for _, walk := range r.issues {
		if walk.key == issue {
			return walk.number
		}
	}
	l.t.Fatalf("%s is no issue of the run", issue)
	return 0
}

// walk gives issue a plan of steps, opens its gate and runs each step to its retro.
// The run is one of the release before the retro beside the merge because the count reads that
// release's history: its retro returns tasks, and its merger returns tasks after the retro.
// walkTodaysLine marks that line after the gate has opened the run, whose start writes its
// run_retros row.
func (l *forwardCountLive) walk(r *ownerStepsRig, issue string, steps ...string) {
	t := l.t
	t.Helper()
	r.on(issue)
	r.givePlan(steps...)
	r.openGate(stepPhase(t, steps[0]))
	r.walkTodaysLine()
	for place, step := range steps {
		next := phase.Retro
		if place+1 < len(steps) {
			next = stepPhase(t, steps[place+1])
		}
		r.runStep(step, answerPass, next)
	}
}

// returns is one role's own `request_backward_move` through the daemon's route, from the turn it
// is in and under a grant of its own, which ends its run as failed and posts the reason on the
// issue. It answers the claimant that asked.
func (l *forwardCountLive) returns(r *ownerStepsRig, role claim.Role, reason string) *stepClaimant {
	t := l.t
	t.Helper()
	c := r.worker(role)
	c.take()
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward",
		api.PhaseBackwardRequest{GrantID: c.grant(), To: phase.Implementing, Reason: reason}, false)
	if status != http.StatusOK {
		t.Fatalf("%s's request_backward_move of %s = %d %s, want 200", role, r.key, status, body)
	}
	c.endTurn()
	r.waitPhase(phase.Implementing)
	return c
}

// mergeOnGitHub merges CLEAR-1's pull request on the stand-in and publishes GitHub's merge, then
// waits for Dispatch to hold the merge's own step record passed, which is what the count reads.
func (l *forwardCountLive) mergeOnGitHub(r *ownerStepsRig) {
	t := l.t
	t.Helper()
	r.awaitLaunch(r.token(claim.RoleMerger))
	l.standIn.merge(r.number, fmt.Sprintf("%040x", r.number))
	r.waitProcessed(r.publishMergeOf(r.number, r.key, stepRecordsHead, "main"))
	r.waitStepsOf(r.key, "the passed merge record of "+r.key, func(read stepRecordsRead) error {
		var last string
		for _, run := range read.records() {
			if run.Kind == "merge" && run.Result == "passed" {
				return nil
			}
			last = fmt.Sprintf("%s %s %s", run.Kind, run.Role, run.Result)
		}
		return fmt.Errorf("Dispatch holds no passed merge record of %s within %s; the last record read was %s", r.key, stepRecordsWait, last)
	})
}

// writeTranscript writes one DECOY merger's session in the form the transcript store imports,
// into the directory the count reads with `--transcripts dir:`.
func (l *forwardCountLive) writeTranscript(issue, session string, number int) {
	t := l.t
	t.Helper()
	at := time.Now().Add(-10 * time.Minute)
	clear := fmt.Sprintf(`{"headRefOid":%q,"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}`, stepRecordsHead)
	conflicting := fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":%q,"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY"}}}}`,
		stepRecordsHead)
	curl := fmt.Sprintf("curl -fsS -H @auth-header %s/graphql -d @query.json", l.standIn.url)
	view := fmt.Sprintf("gh pr view %d --json headRefOid,mergeable,mergeStateStatus", number)
	var lines []string
	add := func(line map[string]any) {
		encoded, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(encoded))
	}
	call := func(id, tool string, args map[string]any, when time.Time) {
		add(map[string]any{"type": "message", "timestamp": when.UTC().Format(time.RFC3339),
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": id, "name": tool, "arguments": args}}}})
	}
	answered := func(id, tool, text string, when time.Time) {
		add(map[string]any{"type": "message", "timestamp": when.UTC().Format(time.RFC3339),
			"message": map[string]any{"role": "toolResult", "toolName": tool, "toolCallId": id, "isError": false,
				"content": []any{map[string]any{"type": "text", "text": text}}}})
	}
	add(map[string]any{"type": "session", "id": session})
	switch issue {
	case "DECOY-1", "DECOY-2":
		call("c1", "bash", map[string]any{"command": view}, at)
		answered("c1", "bash", clear, at.Add(time.Second))
	case "DECOY-3":
		call("c1", "bash", map[string]any{"command": curl}, at)
		answered("c1", "bash", conflicting, at.Add(time.Second))
	case "DECOY-4":
		call("c1", "bash", map[string]any{"command": "dispatch steps --issue " + issue}, at)
		answered("c1", "bash", issue+": 6 steps in 1 tasks", at.Add(time.Second))
		if l.control == "captured" {
			call("c2", "bash", map[string]any{"command": curl}, at.Add(2*time.Second))
			answered("c2", "bash", conflicting, at.Add(3*time.Second))
			l.note("the control captured: DECOY-4's transcript holds the result of a curl to the GraphQL route")
		}
	case "DECOY-5":
		add(map[string]any{"type": "message", "timestamp": at.UTC().Format(time.RFC3339),
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text",
				"text": "GitHub answers " + conflicting}}}})
		call("c1", "envoy_publish", map[string]any{"topic": "notifications.role.architect", "message": conflicting}, at.Add(time.Second))
		answered("c1", "envoy_publish", "published", at.Add(2*time.Second))
		call("c2", "bash", map[string]any{"command": "echo '" + conflicting + "'"}, at.Add(3*time.Second))
		answered("c2", "bash", conflicting, at.Add(4*time.Second))
		// The payload goes in a block scalar, so it stands in the delivery's text as GitHub wrote
		// it. Escaping its quotes would put a payload no reader of a payload can parse, and then a
		// classifier that wrongly counted a delivery would read no answer either: the control of
		// that fault could not fail.
		add(map[string]any{"type": "custom_message", "customType": "envoy-message", "timestamp": at.Add(5 * time.Minute).UTC().Format(time.RFC3339),
			"content": []any{map[string]any{"type": "text", "text": "envoy:\n  to: you (" + session + ")\n  from: the architect\n  message: |\n    " +
				"GitHub answers " + conflicting}}})
	}
	path := filepath.Join(l.transcripts, strings.ToLower(issue)+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
