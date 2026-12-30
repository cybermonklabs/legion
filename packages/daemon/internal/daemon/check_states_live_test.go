//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const statesCasesEnv = "CHECK_STATES_E2E_CASES"

const statesDispatchBinEnv = "CHECK_STATES_DISPATCH_BIN"

const statesRecordLifetime = 3 * time.Minute

const statesReconcileInterval = 5 * time.Second

const statesBackfillReading = "acme=0"

type statesIssueSpec struct {
	row, title   string
	verification func(*statesIssue) string
}

type statesIssue struct {
	key, title, row string
	number          int
	branch          string
	links           []string
	opened          statesPull
	checks          string
	tester          bool
}

func (i *statesIssue) head(word string) string {
	return headCommit(i.key, word)
}

func (i *statesIssue) pullAt(head string, updated time.Time) statesPull {
	return statesPull{number: i.number, head: head, branch: i.branch, title: i.key + ": " + i.title, updatedAt: updated}
}

type statesProof struct {
	liveProof
	dispatch    *handoffDispatch
	dispatchDB  *pgxpool.Pool
	listener    *statesListener
	github      *statesGitHub
	bus         *statesBus
	ciRecords   nats.KeyValue
	daemonLog   *recordingLog
	cases       []statesCase
	issues      map[string][]*statesIssue
	dispatchEnv []string
	windows     map[string]*rankWindow
	land        *statesLandGitHub
	pane        *statesTesterPane
	front       *statesPublishedFront
	runtime     *fake.Runtime
	current     string
	failed      []string
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live), and makes the CI record's bucket envoy_ci_state on the one NATS server LEGION_E2E_NATS_URL names, which a proof beside it would share.
func TestCheckStatesLive(t *testing.T) {
	fixtureenv.Live(t)
	if !t.Run("case-registry", checkStatesRegistry) {
		return
	}
	if !t.Run("github-scoped-token", checkStatesGitHubScopesTokensByRepository) {
		return
	}
	cases := statesSelected(t)
	r := newStatesProof(t, cases)
	for _, c := range cases {
		c.Run(r)
	}
	if len(r.failed) > 0 {
		t.Errorf("rows that failed: %s", strings.Join(r.failed, ", "))
	}
}

func statesSelected(t *testing.T) []statesCase {
	t.Helper()
	cases, err := selectStatesCases(statesCaseOrder, os.Getenv(statesCasesEnv))
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

func newStatesProof(t *testing.T, cases []statesCase) *statesProof {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/check-states.sh")
	proof.cfg.Project = "CS" + randomSuffix(t)[:6]
	named := ""
	for _, c := range cases {
		if c.Project != "" && named != "" && c.Project != named {
			t.Fatalf("the selected cases need the projects %s and %s; a run has one", named, c.Project)
		}
		if c.Project != "" {
			named = c.Project
		}
	}
	if named != "" {
		proof.cfg.Project = named
	}
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 16
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r := &statesProof{liveProof: proof, cases: cases, issues: map[string][]*statesIssue{}}
	var names []string
	for _, c := range cases {
		names = append(names, c.Name)
	}
	r.note("cases %s; project %s", strings.Join(names, ", "), r.cfg.Project)

	root := proofCheckoutRoot(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	evidence := ""
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Dir(daemonLog)
	}
	r.github = startStatesGitHub(t)
	r.bus = watchStatesBus(t, natsURL)
	r.ciRecords = r.bus.makeCIBucket(t, statesRecordLifetime)
	r.listener = startStatesListener(t, natsURL, evidence)
	r.startStack(cases)
	r.dispatch = startStatesDispatch(t, root, natsURL, r.github.url, evidence, r.dispatchEnv)
	activateCILaneLongAgo(t, r.dispatch.database)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	if r.front != nil {
		if err := r.front.forward(r.dispatch.base); err != nil {
			t.Fatal(err)
		}
		r.cfg.DispatchURL = r.front.url
	}
	if r.dispatchDB, err = pgxpool.New(context.Background(), r.dispatch.database); err != nil {
		t.Fatalf("open Dispatch's database: %v", err)
	}
	t.Cleanup(r.dispatchDB.Close)
	stream, err := r.bus.js.StreamInfo(statesNotificationStream)
	if err != nil {
		t.Fatalf("read the notification stream's epoch: %v", err)
	}
	tag, err := r.dispatchDB.Exec(t.Context(), `update ci_lane_controls set stream_epoch = $1 where id = 'daemon-live-long-ago'`, stream.Created.UnixMicro())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the fixture activation to the intake's stream epoch: %v (%d rows)", err, tag.RowsAffected())
	}
	r.setUpDispatch()
	if r.pane != nil {
		r.prepareStatesTesterPane(r.paneTarget())
	}
	r.seed()

	r.daemonLog = newRecordingLog(r.log())
	r.startDaemon()
	if r.pane != nil {
		r.awaitStatesTesterPane()
	}
	r.github.awaitReconcileToken(time.Time{}, statesWait)
	r.note("the stand-in of GitHub was sent the CI-results repair's listing of the CI-results runs")
	r.note("listener %s (GitHub webhook route, CI record in %s with an age limit of %s); Dispatch %s (database of its own, events on %s, delivery reconcile pass every %s, GitHub App at the stand-in %s); daemon booted at dispatch_url %s",
		r.listener.base, statesCIBucket, statesRecordLifetime, r.dispatch.base, natsURL, statesReconcileInterval, r.github.url, r.cfg.DispatchURL)
	return r
}

func (r *statesProof) startDaemon() {
	r.t.Helper()
	var o overrides
	if r.pane == nil {
		if r.runtime == nil {
			r.runtime = fake.NewRuntime()
			r.runtime.InPod = true
		}
		o = fakeRuntime(r.runtime, &built{})
	} else {
		o = r.pane.runtime.daemonOverrides(r.pane.runtime)
	}
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.d = startDaemonLogging(r.t, r.cfg, o, slog.New(r.daemonLog))
}

func startStatesDispatch(t *testing.T, root, natsURL, github, evidence string, env []string) *handoffDispatch {
	t.Helper()
	if natsURL == "" {
		t.Fatalf("%s names no broker for Dispatch to publish its events on", liveNATSURLEnv)
	}
	options := scratchDispatchOptions{root: root, natsURL: natsURL, github: github, binary: os.Getenv(statesDispatchBinEnv), env: []string{
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=" + statesReconcileInterval.String(),
		"DISPATCH_TEST_RECONCILE_AT_START=1",
	}}
	options.env = append(options.env, env...)
	if evidence != "" {
		options.log = evidenceFile(t, filepath.Join(evidence, "dispatch.log"))
	}
	return &handoffDispatch{scratchDispatch: startScratchDispatchOn(t, options), client: &http.Client{Timeout: 30 * time.Second}}
}

func (r *statesProof) backfill(assertion string) string {
	r.t.Helper()
	d := r.dispatch.scratchDispatch
	ctx, cancel := context.WithTimeout(r.t.Context(), 2*statesWait)
	defer cancel()
	command := exec.CommandContext(ctx, d.binary, "ci-backfill", "--steady-hour", statesBackfillReading)
	command.Dir = d.dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DISPATCH_") && !strings.HasPrefix(entry, "ENVOY_") && !strings.HasPrefix(entry, "NATS_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "XDG_CONFIG_HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "DATABASE_URL="+d.database, "NATS_URLS="+d.natsURL, "HOME="+d.home)
	command.Env = append(command.Env, d.env...)
	output, err := command.CombinedOutput()
	if err != nil {
		r.fail(assertion, "envoy-dispatch ci-backfill --steady-hour %s ended %v:\n%s", statesBackfillReading, err, output)
	}
	return string(output)
}

func (r *statesProof) setUpDispatch() {
	t := r.t
	t.Helper()
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Check states live proof"}, http.StatusCreated, nil)
	// Dispatch reads a repository's GitHub id when a project names it as its default; any other waits minutes for a later pass.
	for _, c := range slices.Backward(r.cases) {
		r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": c.Repo}, http.StatusOK, nil)
	}
	base, err := strconv.ParseInt(randomSuffix(t)[:5], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.cases {
		for _, spec := range c.Issues {
			var created struct {
				Key string `json:"key"`
			}
			input := map[string]any{"project": r.cfg.Project, "title": spec.title, "force": true, "repo": c.Repo}
			r.dispatch.user(http.MethodPost, "/api/v1/issues", input, http.StatusCreated, &created)
			if created.Key == "" {
				t.Fatalf("Dispatch created the issue %q with no key", spec.title)
			}
			base++
			issue := &statesIssue{key: created.Key, title: spec.title, row: spec.row, number: int(base), branch: claim.IssueBranch(created.Key)}
			issue.opened = statesPull{repo: liveRepo, number: issue.number, branch: issue.branch, head: issue.head("opened")}
			verification := statesCIVerification
			if spec.verification != nil {
				verification = spec.verification(issue)
			}
			r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
			issue.checks = r.writeChecks(created.Key, verification)
			r.issues[spec.row] = append(r.issues[spec.row], issue)
			r.note("%s filed %s %q; its seeded pull request is #%d on %s",
				spec.row, issue.key, issue.title, issue.number, issue.branch)
		}
	}
}

// fileIssue files an issue without the label legion, so the daemon leaves its tasks to the fixture's team.
func (r *statesProof) fileIssue(title, repo string) string {
	var created struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": title, "repo": repo, "force": true}, http.StatusCreated, &created)
	if created.Key == "" {
		r.t.Fatalf("Dispatch created the issue %q with no key", title)
	}
	return created.Key
}

func (r *statesProof) startIssue(key, checks string) {
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}, http.StatusOK, nil)
	r.approveDocuments(key, r.writeChecks(key, checks))
}

func (r *statesProof) writeChecks(key, checks string) (document string) {
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]any{"name": "verification.md", "content": checks}, http.StatusCreated, &verification)
	return verification.Artifact.ID
}

func (r *statesProof) approveDocuments(key, checks string) {
	for _, document := range []string{r.dispatch.issue(key).PrimaryArtifactID, checks} {
		r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	}
}

func (r *statesProof) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	var all []*statesIssue
	for _, c := range r.cases {
		for _, spec := range c.Issues {
			for _, issue := range r.issues[spec.row] {
				if !slices.Contains(all, issue) {
					all = append(all, issue)
				}
			}
		}
	}
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range all {
			listed := r.dispatch.issue(issue.key)
			pull := issue.opened
			at := phase.Testing
			if issue.tester {
				at = phase.Admitted
			}
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: issue.key, Repo: pull.repo, DefaultBranch: "main", GitHubRepo: pull.repo, Tree: issue.key, Project: r.cfg.Project,
				Title: listed.Title, Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: listed.Rank, LastDispatchSeq: listed.LastSeq, HandedOver: issue.tester,
			}, at); err != nil {
				return err
			}
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: issue.key, Repo: pull.repo, Number: pull.number, Branch: pull.branch,
				HeadSHA: pull.head, Base: "main", Failing: []string{},
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			}); err != nil {
				return err
			}
			approved := 1
			if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: issue.key, Step: record.DesignStepSpec,
				ArtifactID: listed.PrimaryArtifactID, LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
				return err
			}
			if err := r.admit(ctx, tx, issue.key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, issue := range all {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", issue.key, err)
		}
		for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer, claim.RoleReviewer} {
			token, err := claim.NewToken(r.project, issue.key, role)
			if err != nil {
				t.Fatal(err)
			}
			writePrompt(t, r.cfg, token)
		}
	}
	r.note("seeded the daemon's record of %d issues", len(all))
}

type statesRowFailed struct{}

func (r *statesProof) row(name string, body func()) (passed bool) {
	r.t.Helper()
	r.current = name
	started := time.Now()
	fmt.Printf("== %s\n", name)
	defer func() {
		if failure := recover(); failure != nil {
			if _, ended := failure.(statesRowFailed); !ended {
				panic(failure)
			}
			passed = false
		}
	}()
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	return true
}

func (r *statesProof) fail(assertion, format string, args ...any) {
	fmt.Printf("FAIL %s at %s: %s\n", r.current, assertion, fmt.Sprintf(format, args...))
	r.failed = append(r.failed, r.current)
	panic(statesRowFailed{})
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
