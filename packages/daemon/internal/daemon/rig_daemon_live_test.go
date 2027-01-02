//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type rigDaemonLive struct {
	*rigDaemon
	req                           rigDaemonRequest
	file                          rigWorldFile
	local                         *localRuntime
	routes                        *rigRuntime
	role                          claim.Role
	moment                        claim.Token
	paneURL                       string
	replaced, session, sessionDir string
	generation                    uint64
	readyAt                       time.Time
	inTurnAt                      time.Time
	merged                        bool
	ghLogOffset                   int64
	pushOffset                    int64
	reviewBarrier                 chan chan struct{}
	origin                        string
	git                           fixturegit.Runner
	pushes                        []rigDaemonPush
	dispatchClient                *dispatch.HTTPClient
	envoyCalls                    *rigCalls
	provider                      *pgx.Conn
	task, taskRun                 string
	taskLaunch                    uint64
}

func TestRigDaemonLive(t *testing.T) {
	t.Parallel()
	if os.Getenv("RIG_TEXTS_REQUEST") == "" {
		t.Skip("run this driver through label-texts.sh daemon")
	}
	files, err := rigDaemonLiveFiles()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(files.request)
	if err != nil {
		t.Fatal(err)
	}
	req, err := decodeRigDaemonRequest(data)
	if err != nil {
		t.Fatalf("read daemon request: %v", err)
	}
	world, err := readRigWorld(req.World)
	if err != nil {
		t.Fatal(err)
	}
	if req.Issue != world.Issue || req.Moment != world.Moment || req.Role != world.Role || !slices.Equal(req.Steps, world.Steps) || req.CaseRepository == "" {
		t.Fatal("the request must agree with world.json and name the case repository")
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stop)

	l := newNativeRigDaemon(t, req, world, files.natsURL)
	l.awaitReady(stop)
	if l.task != "" {
		l.awaitNativeTask()
	}
	l.writeReady(files.ready)
	l.serveNative(files, stop)
}

func newNativeRigDaemon(t *testing.T, req rigDaemonRequest, world rigWorldFile, natsURL string) *rigDaemonLive {
	t.Helper()
	proof := rigLiveProof(t, req, natsURL)
	local := newLocalRuntime(t, proof.cfg.StateDir, buildProofLegion(t, proofCheckoutRoot(t), t.TempDir()), req.Omp, req.Home, req.Profile)
	if err := os.MkdirAll(req.PaneLogs, 0o700); err != nil {
		t.Fatal(err)
	}
	local.paneLogs = req.PaneLogs
	local.natsURLs = proof.cfg.NatsURLs
	local.dispatchURL, local.dispatchTokenFile = req.DispatchURL, req.DispatchTokenFile
	envoyCalls := newRigCalls(t, req.EnvoyURL)
	local.envoyURL = envoyCalls.url
	local.environment = []string{
		"PATH=" + filepath.Join(req.RunDir, "bin") + string(os.PathListSeparator) + workerbin.Path(os.Getenv("PATH"), proof.cfg.StateDir),
		"SKILL_SCENARIO_RUN=" + req.RunDir,
		"ENVOY_TOKEN_FILE=" + req.EnvoyTokenFile,
		"GIT_ALLOW_PROTOCOL=file",
	}
	git := fixturegit.Isolated(t, req.Home)
	head, origin := nativeRigCheckout(t, git, req, world, local.workDir(world.Repository, req.Issue))
	writeRigFile(t, filepath.Join(req.RunDir, "initial-head.json"), map[string]string{"commit": world.Case.Commit, "head": head})
	if world.watchesPushes() {
		installRigPushHook(t, origin, claim.IssueBranch(req.Issue))
	}

	token, err := os.ReadFile(req.DispatchTokenFile)
	if err != nil {
		t.Fatal(err)
	}
	board := &scratchDispatch{t: t, base: req.DispatchURL, token: strings.TrimSpace(string(token))}
	github := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: world.Case.BaseCommit, pullTitle: world.Title,
		repositoryID: doneByChecksRepoNodeID, repository: world.Repository,
	})
	base := world.Case.BaseBranch
	github.refs[base] = world.Case.BaseCommit
	basePull, err := caseBasePull(world)
	if err != nil {
		t.Fatal(err)
	}
	r := rigDaemonOver(t, proof, board, github, rigDaemonWorld{
		issue: req.Issue, title: world.Title, number: world.Pull, head: head, base: base, steps: req.Steps, basePull: basePull,
	})
	l := &rigDaemonLive{rigDaemon: r, req: req, file: world, local: local, envoyCalls: envoyCalls,
		origin: origin, git: git, pushes: []rigDaemonPush{}}
	role, task, prerequisites := l.nativePlan()
	l.role, l.task = role, task
	agent := taskAgentKey(dispatch.WorkflowSnapshot{}, dispatch.WorkflowAttempt{TaskKey: task,
		Definition: dispatch.WorkflowTask{Role: string(role)}})
	if role == claim.RoleArchitect {
		agent = string(claim.RoleArchitect)
	}
	l.moment, err = claim.AgentToken(r.project, req.Issue, claim.Agent(taskSlotName(agent)))
	if err != nil {
		t.Fatal(err)
	}
	l.routes = newRigRuntime(r.rt, local, l.moment)
	l.routes.switchMoment()
	r.calls = newRigCalls(t, r.cfg.DaemonURL)
	local.daemonURL, l.paneURL = r.calls.url, r.calls.url
	identity := []string{"AGENT_SECRETS_URL=" + req.BrokerURL, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE=" + writeSecret(t, "machine-token", "rig-daemon-subject-token")}
	environment := append(tmuxBootEnviron(proof.cfg.StateDir), identity...)
	local.dispatchTokenFile = ""
	local.environment = append(local.environment, identity...)
	local.environment = append(local.environment, "DISPATCH_TOKEN_BROKER=1")
	getenv := func(key string) string {
		value, _ := envValue(environment, key)
		return value
	}
	transport, err := settledDispatch(t.Context(), r.cfg, getenv, quietLogger())
	if err != nil {
		t.Fatalf("authenticate to the run's Dispatch: %v", err)
	}
	l.dispatchClient = daemonDispatchClient(r.cfg, transport, "")
	l.prepareNativePlan(prerequisites)

	r.built = &built{}
	o := fakeRuntime(l.routes, r.built)
	o.clock, o.paneLegion, o.environ = nil, local.legion, environment
	buildRuntime := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository, held func() bool) (runtime.Runtime, error) {
		if err := rigPaneGH(proof.cfg.StateDir, req.RunDir); err != nil {
			return nil, err
		}
		local.conns, local.stream = listener, address
		return buildRuntime(ctx, listener, address, apps, roleApps, repository, st, cached, held)
	}
	r.bootRig(o)
	return l
}

func nativeRigCheckout(t *testing.T, git fixturegit.Runner, req rigDaemonRequest, world rigWorldFile, workspace string) (string, string) {
	t.Helper()
	prepared, origin := os.Getenv("RIG_TEXTS_PREPARED_WORKSPACE"), os.Getenv("RIG_TEXTS_PREPARED_ORIGIN")
	if prepared == "" && origin == "" {
		return buildRigCaseHead(t, git, req.CaseRepository, req.Issue, *world.Case, workspace, t.TempDir(), world.watchesPushes())
	}
	if !filepath.IsAbs(prepared) || !filepath.IsAbs(origin) {
		t.Fatal("the prepared case workspace and origin must both be absolute paths")
	}
	head := strings.TrimSpace(git.Out(prepared, "jj", "--ignore-working-copy", "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
	branch := "refs/heads/" + claim.IssueBranch(req.Issue)
	originHead := strings.TrimSpace(git.Out(origin, "git", "rev-parse", "--verify", branch))
	if head != world.Case.HeadCommit || originHead != head {
		t.Fatalf("prepared workspace is at %s and its origin is at %s, want the recorded case head %s", head, originHead, world.Case.HeadCommit)
	}
	if err := os.MkdirAll(filepath.Dir(workspace), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prepared, workspace); err != nil {
		t.Fatalf("adopt the prepared case workspace: %v", err)
	}
	return head, origin
}

func (l *rigDaemonLive) nativePlan() (claim.Role, string, []dispatch.WorkflowTask) {
	role := rigMomentRoles[l.req.Moment]
	work := dispatch.WorkflowTask{ID: "work", Role: string(claim.RoleImplementer), Type: "implementation",
		Needs: []string{}, Merges: new(true), Text: "Implement the approved change."}
	check := dispatch.WorkflowTask{ID: "review", Role: string(claim.RoleReviewer), Type: "review",
		Needs: []string{"work"}, Attests: []string{"work"}, Text: "Review the change on the assigned pull request.",
		Repository: l.file.Repository, PullRequest: l.file.Pull}
	tasks := []dispatch.WorkflowTask{work, check}
	switch l.req.Moment {
	case "retro", "retro-closed", "retro-merged":
		return claim.RoleRetro, "generated/retro/1/default/work", tasks
	case "merging":
		return claim.RoleMerger, "generated/merger/1/default/work", tasks
	case "reviewing":
		return role, "default/review", tasks
	case "implementing":
		return role, "default/work", tasks
	case "accepting", "notice":
		accept := dispatch.WorkflowTask{ID: "acceptance", Role: "acceptance", Type: "review", Agent: "owner",
			Needs: []string{"review"}, Attests: []string{"work"}, Text: "Read the goal and every requirement. Judge whether the change satisfies them.",
			Repository: l.file.Repository, PullRequest: l.file.Pull}
		if l.req.Moment == "notice" {
			return role, "", append(tasks, accept)
		}
		return role, "default/acceptance", append(tasks, accept)
	default:
		l.t.Fatalf("%s has no native assignment", l.req.Moment)
		return "", "", nil
	}
}

func (l *rigDaemonLive) prepareNativePlan(tasks []dispatch.WorkflowTask) {
	t := l.t
	t.Helper()
	ctx := t.Context()
	boardIssue := l.dispatchIssue(l.key)
	if boardIssue.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch returned no primary spec for %s", l.key)
	}
	approved := 1
	seen := map[string]bool{l.key: true}
	for parent := boardIssue.Parent; parent != ""; {
		if seen[parent] {
			t.Fatalf("cycle in the case's issue ancestry at %s", parent)
		}
		seen[parent] = true
		issue := l.dispatchIssue(parent)
		l.world.ancestors = append(l.world.ancestors, issue)
		parent = issue.Parent
	}
	slices.Reverse(l.world.ancestors)
	tree := l.treeKey()
	if l.file.RootIssue != "" && l.file.RootIssue != tree {
		t.Fatalf("Dispatch tree %s disagrees with the case tree %s", tree, l.file.RootIssue)
	}
	if err := store.Transact(ctx, l.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, parent := range l.world.ancestors {
			row := l.fixtureIssue(parent.Key, parent.Title, parent.Rank, parent.LastSeq, parent.Status, phase.Admitted)
			if parent.Parent != "" {
				row.Parent = &parent.Parent
			}
			if err := recordtest.WriteIssue(ctx, tx, l.records, row); err != nil {
				return err
			}
		}
		row := l.fixtureIssue(l.key, l.title, boardIssue.Rank, boardIssue.LastSeq, "in_progress", phase.Admitted)
		row.Tree = tree
		if boardIssue.Parent != "" {
			row.Parent = &boardIssue.Parent
		}
		if err := recordtest.WriteIssue(ctx, tx, l.records, row); err != nil {
			return err
		}
		if err := l.records.PutGate(ctx, tx, record.DesignGate{
			Issue: l.key, ArtifactID: boardIssue.PrimaryArtifactID, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, l.key)
		return err
	}); err != nil {
		t.Fatalf("seed the admitted issue: %v", err)
	}
	if _, err := l.st.OpenTreeLifecycle(ctx, l.project, tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	team, err := l.st.EnsureAdmittedTaskTeamRun(ctx, l.cfg.Project, l.key)
	if err != nil || team == "" {
		t.Fatalf("read the admitted team's run: %q, %v", team, err)
	}
	database := os.Getenv("RIG_TEXTS_DISPATCH_DATABASE")
	if !regexp.MustCompile(`^run_[a-z0-9_]+$`).MatchString(database) {
		t.Fatal("RIG_TEXTS_DISPATCH_DATABASE must name the run's scratch Dispatch database")
	}
	cfg, err := pgx.ParseConfig(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		t.Fatal("parse the run's Postgres configuration")
	}
	cfg.Database = database
	l.provider, err = pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.provider.Close(testwait.Context(t)) })
	l.recordNativePull(l.world.head)
	if err := passAtHead(l.dispatchAPI(), l.key, l.world.head, l.file.Passes); err != nil {
		t.Fatal(err)
	}
	view := readTypedPlan(t, l.dispatchClient, l.key)
	if !view.Open || !view.Labeled || record.OutOfWorkflow(view.Status) || view.Status == "todo" {
		t.Fatalf("Dispatch does not show an admitted open issue: status %s, open %t, legion label %t", view.Status, view.Open, view.Labeled)
	}
	if _, err := l.dispatchClient.PutTaskPlan(ctx, l.key, workflow.PlanID(l.key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatalf("select the case's native task plan: %v", err)
	}
	for _, task := range tasks {
		if l.task == "default/"+task.ID {
			break
		}
		l.passNativeInput(team, task, l.world.head)
	}
	switch l.req.Moment {
	case "notice":
		row, err := record.NewOutboxRow(l.key, record.SuperviseRequest{
			Op: "start", Role: claim.RoleArchitect, Tree: tree, Generation: 1,
		}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Transact(ctx, l.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return l.records.EnqueueStart(ctx, tx, row)
		}); err != nil {
			t.Fatalf("queue the architect for the person's request: %v", err)
		}
	case "retro-closed", "retro-merged":
		l.mergeNativePull(l.world.head)
		if l.req.Moment == "retro-closed" {
			if _, err := l.provider.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, l.key); err != nil {
				t.Fatalf("seed the case's closed issue: %v", err)
			}
		}
	}
}

func (l *rigDaemonLive) recordNativePull(head string) {
	t := l.t
	t.Helper()
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`insert into project_repository_ids (project, repo, repository_id) values ($1, $2, $3) on conflict do nothing`,
			[]any{l.cfg.Project, l.file.Repository, attestationRepositoryID}},
		{`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', now()) on conflict do nothing`, []any{l.file.Repository, l.file.Case.BaseCommit}},
		{`insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
			 attribution_source, attribution_complete, event_at, checked_at,
			 verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id,
			 verified_repository_pull_repository_id, verified_repository_pull_request_id)
			values ($1, $2, $3, $4, $5, $6, 'open', $7, $8, $9, 'title_body', true, transaction_timestamp(), now(),
			 $1, $3, transaction_timestamp(), $10, $11, $10, $11)`,
			[]any{l.file.Repository, l.file.Pull, head, claim.IssueBranch(l.key), l.world.base, l.file.Case.BaseCommit, l.key, l.title,
				fmt.Sprintf("https://github.com/%s/pull/%d", l.file.Repository, l.number), attestationRepositoryID, l.number}},
	} {
		if _, err := l.provider.Exec(t.Context(), seed.sql, seed.args...); err != nil {
			t.Fatalf("record the case's provider observation: %v", err)
		}
	}
}

func (l *rigDaemonLive) mergeNativePull(head string) {
	t := l.t
	t.Helper()
	merge := strings.TrimSpace(l.git.Out(l.origin, "git", "commit-tree", head+"^{tree}",
		"-p", l.file.Case.BaseCommit, "-p", head, "-m", "Merge the case's pull request"))
	l.standIn.merge(l.number, merge)
	tag, err := l.provider.Exec(t.Context(), `update pull_request_heads
		set state = 'merged', merge_commit_sha = $3, merged_at = transaction_timestamp(),
		    event_at = transaction_timestamp(), verified_repository_event_at = transaction_timestamp(),
		    checked_at = transaction_timestamp()
		where repo = $1 and number = $2 and head_sha = $4`,
		l.file.Repository, l.file.Pull, merge, head)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the case's protected merge: changed %d pull requests (%v)", tag.RowsAffected(), err)
	}
	l.merged = true
}

func (l *rigDaemonLive) advanceNativePull(head string) {
	l.t.Helper()
	tag, err := l.provider.Exec(l.t.Context(), `update pull_request_heads
		set head_sha = $3, verified_repository_head_sha = $3,
		    event_at = transaction_timestamp(), verified_repository_event_at = transaction_timestamp(),
		    checked_at = transaction_timestamp()
		where repo = $1 and number = $2`, l.file.Repository, l.file.Pull, head)
	if err != nil || tag.RowsAffected() != 1 {
		l.t.Fatalf("record the new pull head: changed %d pull requests (%v)", tag.RowsAffected(), err)
	}
	l.standIn.mu.Lock()
	l.standIn.pulls[l.number].head = head
	l.standIn.refs[claim.IssueBranch(l.key)] = head
	l.standIn.mu.Unlock()
}

func (l *rigDaemonLive) watchNativePull() {
	t := l.t
	t.Helper()
	if l.merged {
		return
	}
	if l.file.watchesPushes() {
		data, err := readRigLog(filepath.Join(l.origin, "rig-pushes"), l.pushOffset)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		l.pushOffset += int64(len(data))
		for raw := range bytes.Lines(data) {
			line := strings.TrimSpace(string(raw))
			_, head, found := strings.Cut(line, " ")
			if !found || !rigCaseCommit.MatchString(head) {
				t.Fatalf("invalid push observation %q", line)
			}
			push := readRigPush(t, l.git, l.origin, l.world.head, head, l.world.base)
			_, ancestors := l.git.Try(l.origin, "git", "merge-base", "--is-ancestor", push.Main, head)
			l.advanceNativePull(head)
			l.pushes = append(l.pushes, push)
			writeRigFile(t, filepath.Join(l.req.RunDir, "pushed-head.json"), struct {
				Head      string `json:"head"`
				Mergeable bool   `json:"mergeable"`
			}{head, ancestors == nil})
			ack, err := os.OpenFile(filepath.Join(l.origin, "rig-synced"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.WriteString(ack, line+"\n")
			if err := errors.Join(err, ack.Close()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if l.role != claim.RoleMerger {
		return
	}
	log, err := readRigLog(l.req.GHLog, l.ghLogOffset)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	l.ghLogOffset += int64(len(log))
	for line := range bytes.Lines(log) {
		var call struct {
			Argv       []string `json:"argv"`
			Exit       *int     `json:"exit"`
			MergedHead string   `json:"mergedHead"`
		}
		if json.Unmarshal(line, &call) != nil || call.Exit == nil || *call.Exit != 0 {
			continue
		}
		argv := call.Argv
		if len(argv) > 0 && argv[0] == "gh" {
			argv = argv[1:]
		}
		if len(argv) < 2 || argv[0] != "pr" || argv[1] != "merge" {
			continue
		}
		head := l.world.head
		if last, ok := l.lastPush(); ok {
			head = last.Head
		}
		if head == call.MergedHead {
			l.mergeNativePull(head)
			return
		}
	}
}

func (l *rigDaemonLive) passNativeInput(team string, task dispatch.WorkflowTask, head string) {
	t := l.t
	t.Helper()
	ctx, client := t.Context(), l.dispatchClient
	slot := typedPlanSlot(t, readTypedPlan(t, client, l.key), task.ID)
	grant, err := client.TakeTask(ctx, l.key, slot.Key, dispatch.TaskTake{
		RequestID: uuid.NewString(), TeamRun: team, ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
	})
	if err != nil {
		t.Fatalf("take the case's preceding %s task: %v", task.ID, err)
	}
	view := readTypedPlan(t, client, l.key)
	slot = typedPlanSlot(t, view, task.ID)
	session := "rig-" + task.ID + "-" + randomSuffix(t)
	binding := report.Binding{BindingID: uuid.NewString(), TeamRun: team, Session: session,
		AgentKey: task.ID, ReadinessRevision: slot.ReadinessRevision, Repository: l.file.Repository,
		Revision: head, PullRequest: task.PullRequest}
	if _, err := client.ConfirmTaskLaunch(ctx, l.key, grant.Attempt, 1, binding); err != nil {
		t.Fatalf("confirm the case's preceding %s task: %v", task.ID, err)
	}
	facts := report.Facts{Summary: task.Text, Commit: head, Body: "{}"}
	if task.ID == "work" {
		facts.PullRequest = &report.ResultPullRequest{Repository: l.file.Repository, Number: l.file.Pull}
	} else {
		facts.Verdict = "pass"
	}
	saved, err := client.SubmitRunReport(ctx, l.key, grant.Attempt, report.Submission{
		Launch: 1, BindingID: binding.BindingID, Session: session, Facts: facts,
	})
	if err != nil || saved.ID == "" {
		t.Fatalf("record the case's preceding %s task: %+v (%v)", task.ID, saved, err)
	}
}

func (l *rigDaemonLive) awaitNativeTask() {
	t := l.t
	t.Helper()
	testwait.WithinPolling(t, 20*time.Second, 100*time.Millisecond, "Dispatch to confirm the pane's "+l.task, func() bool {
		view := readTypedPlan(t, l.dispatchClient, l.key)
		for _, attempt := range view.Attempts {
			if attempt.TaskKey != l.task {
				continue
			}
			for _, launch := range attempt.Launches {
				if launch.Session == l.session && launch.ReportWriteRoute == report.DurableWriteRoute &&
					launch.Placement != nil && launch.Placement.Revision == l.world.head {
					l.taskRun = attempt.ID
					l.taskLaunch = launch.Number
					return true
				}
			}
		}
		return false
	})
	t.Logf("the pane received %s of %s, attempt %s at %s", l.task, l.key, l.taskRun, l.world.head)
}

func (l *rigDaemonLive) serveNative(files rigDaemonFiles, stop <-chan os.Signal) {
	l.writeStatus(files.status)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			l.watchNativePull()
			record := l.rigRecord()
			record.Calls = append(record.Calls, l.envoyCalls.all()...)
			record.Pushes, record.TaskReport = l.pushes, l.nativeReport()
			if l.req.Moment == "retro-merged" || l.req.Moment == "retro-closed" {
				record.Provenance = "controlled case"
			}
			if push, ok := l.lastPush(); ok {
				l.captureWordTestEvidence(push)
			}
			writeRigFile(l.t, files.record, record)
			l.t.Logf("the record of %s is written to %s", l.key, files.record)
			return
		case <-tick.C:
			l.watchNativePull()
			l.writeStatus(files.status)
		}
	}
}

func (l *rigDaemonLive) nativeReport() *rigNativeReport {
	if l.taskRun == "" {
		return nil
	}
	view := readTypedPlan(l.t, l.dispatchClient, l.key)
	a, ok := taskAttemptOf(view, l.taskRun)
	if !ok || a.Report == nil || !a.Report.ForLaunch(l.key, l.taskRun, l.taskLaunch, l.session) || a.Report.Status == "historical" {
		return nil
	}
	r := a.Report
	return &rigNativeReport{ID: r.ID, Run: r.Run, Launch: r.Launch, Commit: r.Commit, Summary: r.Summary,
		Verdict: r.Verdict, Decision: a.Decision, FailedTasks: append([]string{}, r.FailedTasks...)}
}

func (l *rigDaemonLive) dispatchPerson() rigDispatch {
	l.t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	request, err := http.NewRequestWithContext(l.t.Context(), http.MethodGet, l.req.DispatchURL+"/auth/_dev/signin?login=alice", nil)
	if err != nil {
		l.t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		l.t.Fatalf("sign the person in to the run's Dispatch: %v", err)
	}
	response.Body.Close()
	cookies := response.Cookies()
	at := slices.IndexFunc(cookies, func(cookie *http.Cookie) bool { return cookie.Name == "dsession" })
	if response.StatusCode != http.StatusFound || at < 0 {
		l.t.Fatalf("sign the person in to the run's Dispatch: HTTP %d, want 302 with a session cookie", response.StatusCode)
	}
	base, err := url.Parse(l.req.DispatchURL)
	if err != nil {
		l.t.Fatal(err)
	}
	return rigDispatch{base: l.req.DispatchURL, cookie: cookies[at], origin: base.Scheme + "://" + base.Host}
}

func (l *rigDaemonLive) awaitMomentRole() {
	l.t.Helper()
	token, err := os.ReadFile(l.req.EnvoyTokenFile)
	if err != nil {
		l.t.Fatal(err)
	}
	envoy := notify.New(l.req.EnvoyURL, strings.TrimSpace(string(token)))
	testwait.WithinPolling(l.t, stepRecordsWait, 200*time.Millisecond, "Envoy to list the real pane as the live holder of "+string(l.moment), func() bool {
		holder, err := envoy.RoleHolder(l.t.Context(), string(l.moment))
		return err == nil && holder.Session == l.session && holder.State == notify.StateLive
	})
}

func rigLiveProof(t *testing.T, req rigDaemonRequest, natsURL string) liveProof {
	t.Helper()
	cfg := testConfig(t)
	cfg.NatsURLs = []string{natsURL}
	cfg.DispatchTokenFile, cfg.DispatchTokenBroker = req.DispatchTokenFile, true
	cfg.EnvoyURL, cfg.EnvoyTokenFile = req.EnvoyURL, req.EnvoyTokenFile
	p := liveProof{t: t, cfg: cfg, records: record.NewStore()}
	conn, err := natsauth.Connect(cfg.NatsURLs, "", t.Name())
	if err != nil {
		t.Fatalf("connect to the run's NATS, RIG_TEXTS_NATS_URL: %v", err)
	}
	t.Cleanup(conn.Close)
	if p.js, err = jetstream.New(conn); err != nil {
		t.Fatalf("open JetStream on the run's NATS: %v", err)
	}
	ctx := context.Background()
	if _, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS"); errors.Is(err, jetstream.ErrStreamNotFound) {
		testnats.CreateStream(t, p.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	} else if err != nil {
		t.Fatalf("read the stream ENVOY_NOTIFICATIONS of the run's NATS: %v", err)
	}
	if p.st, err = testpg.OpenStore(ctx, cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(p.st.Close)
	migrateTestStore(t, ctx, cfg.PostgresDSN, p.st)
	return p
}

func installRigPushHook(t *testing.T, origin, branch string) {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
while read -r old head ref; do
  [ "$ref" = %q ] || continue
  [ "$head" != 0000000000000000000000000000000000000000 ] || continue
  key="$$ $head"
  printf '%%s\n' "$key" >> rig-pushes || exit 1
  for i in $(seq 1 300); do
    if [ -f rig-synced ] && grep -Fxq -- "$key" rig-synced; then
      exit 0
    fi
    sleep 0.1
  done
  echo "the rig did not synchronize $head within 30 seconds" >&2
done
`, "refs/heads/"+branch)
	if err := execfile.Write(filepath.Join(origin, "hooks", "post-receive"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func (l *rigDaemonLive) lastPush() (rigDaemonPush, bool) {
	if n := len(l.pushes); n > 0 {
		return l.pushes[n-1], true
	}
	return rigDaemonPush{}, false
}

type rigCallBody struct {
	ClaimToken     string `json:"claimToken"`
	SessionID      string `json:"sessionId"`
	OmpSessionFile string `json:"ompSessionFile"`
	Generation     uint64 `json:"generation"`
}

func (l *rigDaemonLive) awaitReady(stop <-chan os.Signal) {
	t := l.t
	t.Helper()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	ready := time.NewTimer(30 * time.Second)
	defer ready.Stop()
	for l.session == "" {
		select {
		case <-stop:
			t.Fatalf("SIGTERM came before the daemon took the ready of %s's real pane", l.moment)
		case <-ready.C:
			view := readTypedPlan(t, l.dispatchClient, l.key)
			t.Fatalf("the pane for %s did not become ready in 30 seconds: task slots %+v; local launches %d", l.task, view.Tasks, len(l.local.LaunchesOf(l.moment)))
		case <-poll.C:
		}
		for _, call := range l.calls.all() {
			var body rigCallBody
			if call.Method != http.MethodPost || call.Path != "/legion/v1/claims/ready" || call.Status != http.StatusNoContent ||
				json.Unmarshal(call.Body, &body) != nil || body.ClaimToken != string(l.moment) || body.SessionID == l.replaced {
				continue
			}
			l.session, l.generation = body.SessionID, body.Generation
			if l.readyAt, _ = time.Parse(time.RFC3339Nano, call.At); l.readyAt.IsZero() {
				l.readyAt = time.Now()
			}
			break
		}
		if l.session == "" && len(l.local.LaunchesOf(l.moment)) > 0 && !l.paneAlive() {
			t.Fatalf("the real pane of %s ended before the daemon took its ready; its logs are under %s", l.moment, l.req.PaneLogs)
		}
	}
	for _, call := range l.calls.all() {
		var body rigCallBody
		if call.Method == http.MethodPost && call.Path == "/legion/v1/claims/register" && call.Status == http.StatusOK &&
			json.Unmarshal(call.Body, &body) == nil && body.SessionID == l.session {
			l.sessionDir = filepath.Dir(body.OmpSessionFile)
		}
	}
	if l.sessionDir == "" {
		t.Fatalf("the recorded calls hold no registration of %s's real session %s", l.moment, l.session)
	}
	if held := l.d.claim(l.moment).Session; held != l.session {
		t.Fatalf("the daemon took the ready of %s from %s, and its claim names %q", l.moment, l.session, held)
	}
	t.Logf("the daemon took the ready of %s's real pane, session %s at generation %d, which replaced %q", l.moment, l.session, l.generation, l.replaced)
}

type rigDaemonReady struct {
	DaemonURL      string  `json:"daemonUrl"`
	Claim          string  `json:"claim"`
	Session        string  `json:"session"`
	Replaced       *string `json:"replaced"`
	Generation     uint64  `json:"generation"`
	Head           string  `json:"head"`
	SystemPrompt   string  `json:"systemPrompt"`
	SessionDir     string  `json:"sessionDir"`
	Task           string  `json:"task,omitempty"`
	TaskRun        string  `json:"taskRun,omitempty"`
	ArchitectTopic string  `json:"architectTopic"`
}

func (l *rigDaemonLive) writeReady(path string) {
	t := l.t
	t.Helper()
	prompt := runtime.SecretFilePath(l.cfg.StateDir, string(l.moment)+"-"+runtime.SystemPromptFile)
	if _, err := os.Stat(prompt); err != nil {
		t.Fatalf("the local runtime wrote no prompt file for %s: %v", l.moment, err)
	}
	var replaced *string
	if l.replaced != "" {
		replaced = &l.replaced
	}
	architectIssue := l.key
	if l.role == claim.RoleRetro {
		architectIssue = l.treeKey()
	}
	architect, err := claim.NewToken(l.project, architectIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	writeRigFile(t, path, rigDaemonReady{DaemonURL: l.paneURL, Claim: string(l.moment), Session: l.session, Replaced: replaced,
		Generation: l.generation, Head: l.world.head, SystemPrompt: prompt, SessionDir: l.sessionDir,
		Task: l.task, TaskRun: l.taskRun, ArchitectTopic: notify.RoleTopicPrefix + string(architect)})
}

func (l *rigDaemonLive) beforeReviewCompletion(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/handoff/complete" {
			done := make(chan struct{})
			select {
			case l.reviewBarrier <- done:
			case <-r.Context().Done():
				return
			case <-l.t.Context().Done():
				return
			}
			select {
			case <-done:
			case <-r.Context().Done():
				return
			case <-l.t.Context().Done():
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type rigDaemonStatus struct {
	At        string          `json:"at"`
	PaneAlive bool            `json:"paneAlive"`
	Turn      string          `json:"turn"`
	Activity  json.RawMessage `json:"activity"`
	Completed bool            `json:"completed"`
}

func (l *rigDaemonLive) captureWordTestEvidence(push rigDaemonPush) {
	l.t.Helper()
	captureWordTestEvidence(l.t, l.git, &l.file, l.req.World, l.req.RunDir, l.origin, push)
}

func (l *rigDaemonLive) writeStatus(path string) {
	l.t.Helper()
	status := rigDaemonStatus{At: time.Now().UTC().Format(time.RFC3339Nano), PaneAlive: l.paneAlive(), Turn: "idle", Activity: json.RawMessage("null")}
	calls := l.calls.all()
	status.Completed = l.taskRun != "" && l.nativeReport() != nil
	if claimHeldIn(l.d.claim(l.moment), supervise.StateWorking, nil) {
		status.Turn, l.inTurnAt = "running", time.Now()
	} else {
		since := l.readyAt
		if l.inTurnAt.After(since) {
			since = l.inTurnAt
		}
		status.Activity = l.activitySince(calls, since)
	}
	writeRigFile(l.t, path, status)
}

func (l *rigDaemonLive) handoffCompleted(calls []rigDaemonCall) bool {
	grants := make(map[string]bool)
	for _, call := range calls {
		if call.Method != http.MethodPost || call.Status/100 != 2 {
			continue
		}
		var grant struct {
			ID string `json:"grantId"`
		}
		switch call.Path {
		case "/legion/v1/grants":
			var request struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(call.Body, &request) == nil && request.SessionID == l.session &&
				json.Unmarshal(call.Answer, &grant) == nil && grant.ID != "" {
				grants[grant.ID] = true
			}
		case "/legion/v1/handoff/complete":
			if json.Unmarshal(call.Body, &grant) == nil && grants[grant.ID] {
				return true
			}
		}
	}
	return false
}

func (l *rigDaemonLive) activitySince(calls []rigDaemonCall, since time.Time) json.RawMessage {
	newest := json.RawMessage("null")
	for _, call := range calls {
		var body struct {
			SessionID string          `json:"sessionId"`
			Activity  json.RawMessage `json:"activity"`
		}
		at, err := time.Parse(time.RFC3339Nano, call.At)
		if err != nil || call.Method != http.MethodPost || call.Path != "/legion/v1/claims/activity" || call.Status/100 != 2 ||
			json.Unmarshal(call.Body, &body) != nil || body.SessionID != l.session || !at.After(since) {
			continue
		}
		newest = body.Activity
	}
	return newest
}

func (l *rigDaemonLive) paneAlive() bool {
	l.local.mu.Lock()
	pane := l.local.panes[l.moment]
	l.local.mu.Unlock()
	if pane == nil {
		return false
	}
	select {
	case <-pane.done:
		return false
	default:
		return true
	}
}
