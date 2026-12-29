//go:build e2e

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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	forwardCountACME      = "ACME"
	forwardCountPullTitle = "The change"
	forwardCountBase      = "ba5e110000000000000000000000000000000000"
	forwardCountJob       = "unit-limits"
	forwardCountCheck     = "c-unit-limits"
	forwardCountControl   = "FORWARD_COUNT_CONTROL"
)

const (
	forwardCountActionsApp   = 15368
	forwardCountRepositoryID = 710000
	forwardCountRunID        = 9001
	forwardCountSuiteID      = 9101
	forwardCountWorkflowRun  = 9201
	forwardCountWorkflow     = ".github/workflows/ci.yaml"
)

const failedCheckReturnReason = "the required check " + forwardCountJob + " failed at this head: its one case reported a failure, so the head must change."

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
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestForwardCountControlEventsLive(t *testing.T) {
	l := newForwardCountLive(t)
	l.step("a-merger-returns-a-head-with-a-required-check", l.failedCheck)
	l.step("collect-reads-the-live-return-and-check", l.collect)
}

func newForwardCountLive(t *testing.T) *forwardCountLive {
	t.Helper()
	fixtureenv.Live(t)
	natsURL := workflowNATS(t)
	standIn := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: forwardCountBase, pullTitle: forwardCountPullTitle, pullLabels: []any{},
		pullAge: time.Hour, timeline: true,
	})
	evidence := forwardCountEvidence(t)
	listener := startStatesListener(t, natsURL, evidence)
	root := proofCheckoutRoot(t)
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: standIn.url, root: root})
	activateCILaneLongAgo(t, dispatch.database)
	l := &forwardCountLive{
		liveProof: liveProof{t: t}, control: os.Getenv(forwardCountControl), root: root, evidence: evidence,
		natsURL: natsURL, standIn: standIn, dispatch: dispatch, listener: listener,
	}
	l.transcripts = filepath.Join(l.evidence, "transcripts")
	if err := os.MkdirAll(l.transcripts, 0o755); err != nil {
		t.Fatalf("make the transcript directory: %v", err)
	}
	t.Logf("the control is %q; Dispatch %s, GitHub %s, listener %s, evidence %s", l.control, dispatch.base, standIn.url, l.listener.base, l.evidence)
	return l
}

func forwardCountEvidence(t *testing.T) string {
	t.Helper()
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		return filepath.Dir(log)
	}
	return t.TempDir()
}

func (l *forwardCountLive) failedCheck() {
	r := l.project()
	l.walk(r, r.key, "implementer", "reviewer", "acceptance:owner")
	r.retro()
	l.feedCheckRun(r.number, claim.IssueBranch(r.key), stepRecordsHead, forwardCountJob, l.control == "no-failure")
	l.returns(r, claim.RoleMerger, failedCheckReturnReason)
}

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
	now := time.Now().AddDate(0, 0, 2).UTC().Format("2006-01-02") + "T00:00:00Z"
	program := os.Getenv("FORWARD_COUNT_PROGRAM")
	if program == "" {
		program = filepath.Join(l.root, "packages", "pi-legion", "scripts", "forward-count", "forward-count.ts")
	}
	command := exec.CommandContext(testwait.Context(t), "bun", program, "collect",
		"--dispatch-url", l.dispatch.base, "--token-file", dispatchToken,
		"--github-api-url", l.standIn.url, "--github-token-file", githubToken,
		"--projects", forwardCountACME,
		"--from", from, "--to", to, "--now", now, "--transcripts", "dir:"+l.transcripts, "--reasons", "all", "--out", out)
	command.Dir = l.root
	said, err := command.CombinedOutput()
	t.Logf("collect over %s to %s:\n%s", from, to, strings.TrimSpace(string(said)))
	if err != nil {
		t.Fatalf("the count's collect failed: %v", err)
	}
	lines := forwardCountLines(t, filepath.Join(out, "returns.jsonl"))
	if len(lines) != 1 || lines[0].ID != "ACME-1/a/merge/1" {
		t.Fatalf("returns.jsonl holds %+v, want only ACME-1/a/merge/1", lines)
	}
	line := lines[0]
	t.Logf("return %s: head %s, causes %s, answers %d, reason %q", line.ID, line.Head, forwardCountCauses(line), len(line.Answers), line.Reason)
	if line.Reason != failedCheckReturnReason {
		t.Fatalf("return %s has reason %q, want %q", line.ID, line.Reason, failedCheckReturnReason)
	}
	wantState := "established"
	if l.control == "no-failure" {
		wantState = "absent"
	}
	if len(line.Causes) != 1 || line.Causes[0].Cause != "ci" || line.Causes[0].State != wantState {
		t.Fatalf("return %s has causes %s, want only ci %s", line.ID, forwardCountCauses(line), wantState)
	}
}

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

const forwardCountPull = 7101

const forwardCountVerification = ":::check{#" + forwardCountCheck +
	` negative_control="Break the unit limits and watch the run fail." ci_check="` + forwardCountJob + "\"}\n" +
	"The unit limits hold at the head.\n:::\n"

func (l *forwardCountLive) project() *ownerStepsRig {
	t := l.t
	t.Helper()
	const key = forwardCountACME
	cfg := workflowConfig(t, l.natsURL)
	cfg.Project = key
	cfg.Projects = map[string]config.Project{key: {}}
	proof := newLiveProofWithConfig(t, cfg, false, true)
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
	r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": forwardCountWorkflow, "population_authors": []string{stepRecordsPerson},
	}, http.StatusOK, nil)
	const title = "A change limits its units"
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": key, "title": title, "spec": "The unit limits hold at every head.\n", "force": true,
	}, http.StatusCreated, &created)
	if created.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch created %s with no primary document", created.Key)
	}
	r.person(http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts", map[string]string{
		"name": "verification.md", "content": forwardCountVerification,
	}, http.StatusCreated, nil)
	made := created.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{
		"status": "in_progress", "labels": []string{"legion"},
	}, http.StatusOK, &made)
	r.specs[created.Key] = created.PrimaryArtifactID
	r.issues = []walkIssue{{key: created.Key, title: title, number: forwardCountPull}}
	r.on(created.Key)
	l.standIn.open(forwardCountPull, claim.IssueBranch(created.Key), stepRecordsHead)
	r.seedAdmitted(made.Rank, made.LastSeq)
	r.boot()
	r.worker(claim.RoleArchitect)
	pull, held := l.standIn.pullRequest(forwardCountPull)
	if !held {
		t.Fatalf("the run opened no pull request #%d", forwardCountPull)
	}
	publishRigPull(&r.liveProof, pull.rigGitHubPull, forwardCountPullTitle, "", "opened", fmt.Sprintf("pr-%d-opened", forwardCountPull))
	return r
}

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

func (l *forwardCountLive) returns(r *ownerStepsRig, role claim.Role, reason string) {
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
	type comment struct {
		Body string `json:"body"`
	}
	want := fmt.Sprintf("Legion moved this issue from merging back to implementing at the %s's request: %s\n\n<!-- legion-outbox:", role, reason)
	waitRead(r.stepRecordsRig, "the backward-move reason of "+r.key, "Dispatch", 100*time.Millisecond, func() ([]comment, error) {
		var comments []comment
		err := r.personRead("/api/v1/issues/"+r.key+"/comments", &comments)
		return comments, err
	}, func(comments []comment) error {
		for _, posted := range comments {
			if strings.HasPrefix(posted.Body, want) {
				return nil
			}
		}
		return fmt.Errorf("the comments of %s hold no backward-move reason beginning %q", r.key, want)
	})
	r.waitSteps("the failed first merge attempt of "+r.key, func(read stepRecordsRead) error {
		for _, run := range read.records() {
			if run.Task == "a" && run.Kind == "merge" && run.Attempt == 1 && run.Role == string(role) &&
				run.Session == c.session && run.EndedAt != nil && run.Result == "failed" {
				return nil
			}
		}
		return fmt.Errorf("Dispatch holds no ended, failed first merge attempt of task a by %s on %s", c.session, r.key)
	})
}
