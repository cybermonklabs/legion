// An issue that the release before this one left mid-walk goes on under this release, and the
// helpers the whole-daemon walks of a plan's roles share (plan_roles_test.go): the plan.md an owner
// gives, the step records a walk waits for, and the store of an earlier release.
//
// Each test boots the whole daemon (startDaemonWithin) over the package's broker, the real store,
// the real outbox and the real Dispatch of this package's tests (startScratchDispatchOn), and walks
// each issue through the transports production has, as the step records' walks do (stepRecordsRig,
// step_records_test.go). What is stood in for lies outside the walk: GitHub's REST API
// (stepRecordsGitHub), and the panes, which the fake runtime launches and the test plays, each
// answering with the model its launch's spec named (stepClaimant.answer).
package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	deploymentTaskText = "Make the change the issue asks for, and leave it ready for its checks."
	deploymentRating   = 4
	deploymentReason   = "The plan fit the work."
)

// An issue that the release before a deployment could define a role left at testing goes on under
// this release. The store holds every migration below this release's deployment_roles, applied by
// hand (storeBelow), and the record of one issue at testing, written with plain SQL in that
// release's columns: its task a at step 2 of the owner's plan `implementer tester reviewer`, the
// implementer's step done and the tester's claim a launch the earlier daemon began
// (seedEarlierReleaseIssue). This release's migrations then run on it, as a deploy runs them, and the
// whole daemon boots on it. The earlier release's launch ran the legacy roles, so the tester's
// relaunch under this release's catalog ends the earlier run stopped and opens a second attempt of
// the same step (the engine's splitAtProfile). The tester's pass in that attempt moves the task to
// step 3 at reviewing, the issue goes on to its merge, its retro rates the plan 4 with its reason,
// and the read of its steps names the retro with that rating and that reason. The merge moves the
// issue to verifying, and the read of its checks the merge queues closes it, since its close waits
// for nothing; the test waits for done there, since the way back of the deployment's roles, the
// transaction in the header of the deployment_roles migration as an operator copies it out, writes
// the phase check of the release before, which holds no verifying. The way back then succeeds on
// that store with the daemon stopped.
//
// The fault: this release's walk keys its rows by place (Walk.row matches row.FromPlace against
// Walk.placeIn), so an issue whose stored step position is lost stops at its next report. The
// control drops plan_tasks.position in readWalk (Place: record.TaskPlace{Kind: task.Place.Kind}),
// leaving placeIn unable to match the task's place; the tester's pass then moves nothing and the
// walk fails waiting for reviewing.
func TestAnIssueOfTheEarlierReleaseGoesOnUnderThisRelease(t *testing.T) {
	t.Parallel()
	r := newEarlierReleaseRig(t, deploymentRolesMigration)
	r.work(claim.RoleTester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	if kind, position := r.taskPlace(); kind != "step" || position != 3 {
		t.Fatalf("after the tester's pass %s's task a stands at %s %d, want step 3", r.key, kind, position)
	}
	r.review("APPROVED", phase.Retro)
	r.retro()
	r.merge()
	r.waitPhase(phase.Done)
	waitDeploymentSteps(r.stepRecordsRig, "a", false, []deploymentStepWant{
		{kind: "step", step: 2, role: "tester", typ: "testing", result: "stopped"},
		{kind: "step", step: 2, attempt: 2, role: "tester", typ: "testing", model: stepRecordsModel},
		{kind: "step", step: 3, role: "reviewer", typ: "review", model: stepRecordsModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})

	r.d.stop()
	if _, err := r.st.Pool().Exec(context.Background(), wayBackOf(t, deploymentRolesMigration), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("the way back of the deployment's roles on the store whose issue of the release before ran to done: %v", err)
	}
	var recorded int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from schema_version where version = $1`,
		r.migrationVersion).Scan(&recorded); err != nil {
		t.Fatalf("read the version row of the deployment's roles after the way back: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("after the way back the store records the version %d %d times, want none", r.migrationVersion, recorded)
	}
}

func deploymentPlanOf(steps ...string) string {
	return ":::plan_task{#a steps=\"" + strings.Join(steps, " ") + "\"}\n" + deploymentTaskText + "\n:::\n"
}

func takeTask(c *stepClaimant) string {
	c.r.t.Helper()
	var prompt shimwire.Prompt
	select {
	case prompt = <-c.prompts:
	case <-time.After(stepRecordsWait):
		c.r.t.Fatalf("%s was prompted with no task within %s", c.token, stepRecordsWait)
	}
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	c.waitState(supervise.StateWorking)
	return prompt.Message
}

type deploymentStepWant struct {
	kind             string
	step, attempt    int
	role, typ, model string
	result           string
}

type deploymentStepsRead struct {
	Tasks []struct {
		Task  string               `json:"task"`
		Steps []deploymentStepRead `json:"steps"`
	} `json:"tasks"`
}

type deploymentStepRead struct {
	stepRecordRead
	Rating       *int    `json:"rating"`
	RatingReason *string `json:"rating_reason"`
}

func waitDeploymentSteps(r *stepRecordsRig, task string, exact bool, want []deploymentStepWant) {
	r.t.Helper()
	var last error
	if !testwait.Holds(stepRecordsWait, time.Second, func() bool {
		var read deploymentStepsRead
		if last = r.personRead("/api/v1/issues/"+r.key+"/steps", &read); last != nil {
			return false
		}
		last = deploymentStepsHold(read, task, want, exact)
		return last == nil
	}) {
		r.t.Fatalf("the steps of %s never held task %s's walk: %v", r.key, task, last)
	}
}

func deploymentStepsHold(read deploymentStepsRead, task string, want []deploymentStepWant, exact bool) error {
	var records []deploymentStepRead
	for _, listed := range read.Tasks {
		records = append(records, listed.Steps...)
	}
	for _, w := range want {
		attempt, result := max(w.attempt, 1), cmp.Or(w.result, "passed")
		name := fmt.Sprintf("%s %d %s attempt %d", w.kind, w.step, w.role, attempt)
		at := slices.IndexFunc(records, func(got deploymentStepRead) bool {
			return got.Kind == w.kind && got.Step == w.step && got.Attempt == attempt
		})
		if at < 0 {
			return fmt.Errorf("the read holds no record of %s", name)
		}
		got := records[at]
		switch {
		case got.Task != task || got.Role != w.role || got.Type != w.typ || got.Agent == "":
			return fmt.Errorf("%s is task %q, role %q, type %q, agent %q; want task %s, role %s, type %q and an agent", name, got.Task, got.Role, got.Type, got.Agent, task, w.role, w.typ)
		case got.StartedAt == nil || got.EndedAt == nil || got.Result != result:
			return fmt.Errorf("%s started %v, ended %v with result %q; want a start, an end and %s", name, got.StartedAt, got.EndedAt, got.Result, result)
		case w.kind == "step" && w.model != "" && (got.Session == "" || got.Model != w.model):
			return fmt.Errorf("%s names session %q and model %q, want its agent's session and the model %s", name, got.Session, got.Model, w.model)
		case w.kind == "retro" && (got.Rating == nil || *got.Rating != deploymentRating || got.RatingReason == nil || *got.RatingReason != deploymentReason):
			return fmt.Errorf("the retro names the rating %v and the reason %v, want %d and %q", deref(got.Rating), deref(got.RatingReason), deploymentRating, deploymentReason)
		}
	}
	if exact && len(records) != len(want) {
		return fmt.Errorf("the read holds %d records, want %d", len(records), len(want))
	}
	return nil
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

const deploymentRolesMigration = "_deployment_roles.up.sql"

type earlierReleaseRig struct {
	*stepRecordsRig
	migrationVersion int
}

func newEarlierReleaseRig(t *testing.T, below string) *earlierReleaseRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	st, dsn, version := storeBelow(t, below)
	proof.st, proof.cfg.PostgresDSN = st, dsn
	proof.cfg.Project = "ER" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 4
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &earlierReleaseRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: startScratchDispatchOn(t, scratchDispatchOptions{}),
		github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, migrationVersion: version}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Earlier release"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	const title = "An issue of the release before goes on"
	created, spec := r.approvedIssue(title)
	status := workflow.PhaseStatus(phase.Testing)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, number: int(number), retroBefore: true})
	r.on(created.Key)
	r.github.open("legion/"+r.key, r.number)
	sessions := r.seedEarlierReleaseIssue(title, status, created.Rank, created.LastSeq, spec)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store the earlier release left to this release's schema: %v", err)
	}
	r.boot()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester} {
		r.resume(role, sessions[role])
	}
	return r
}

func storeBelow(t *testing.T, below string) (*store.Store, string, int) {
	t.Helper()
	dsn := testdb.Database(t, "legion_earlier_release")
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store the earlier release leaves: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	first := 0
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, below) {
			first = migration.Version
		}
	}
	if first == 0 {
		t.Fatalf("no embedded migration ends %s", below)
	}
	var before []migrations.Migration
	for _, migration := range all {
		if migration.Version < first {
			before = append(before, migration)
		}
	}
	applyMigrationsByHand(t, st, before)
	return st, dsn, first
}

type earlierReleaseSession struct {
	id, file string
}

func (r *earlierReleaseRig) seedEarlierReleaseIssue(title, status, rank string, seq int64, spec string) map[claim.Role]earlierReleaseSession {
	t := r.t
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in the earlier release's columns: %v", what, err)
		}
	}
	key := r.key
	implementer, tester := string(r.token(claim.RoleImplementer)), string(r.token(claim.RoleTester))
	exec("the root "+key, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $1, $2, $3, 'testing', 1, $4, $5, $6, true, $4, $7, 'main', $7)`,
		key, r.cfg.Project, title, status, rank, seq, liveRepo)
	exec("the tree of "+key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, key)
	exec("the design gate of "+key, `insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
		values ($1, $2, 1, 1, true, 'spec')`, key, spec)
	exec("the slot of "+key, `insert into slots (issue, index, admitted_at) values ($1, 1, now() - interval '1 day')`, key)
	exec("the pull request of "+key, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ($1, $2, $3, $4, $5, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
		key, liveRepo, r.number, claim.IssueBranch(key), stepRecordsHead)
	exec("the plan of "+key, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', $2, $3, now() - interval '5 hours')`, key, "plan-"+key, string(r.token(claim.RoleArchitect)))
	exec("the task a of "+key, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
		values ($1, 1, 'a', 1, $2, 'running', 'step', 2)`, key, deploymentTaskText)
	exec("the steps of task a of "+key, `insert into plan_steps (issue, generation, task, position, role, type)
		values ($1, 1, 'a', 1, 'implementer', 'implementation'), ($1, 1, 'a', 2, 'tester', 'testing'), ($1, 1, 'a', 3, 'reviewer', 'review')`, key)
	exec("the implementer's row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, pass, verdict, summary,
		last_handoff, completed_at, step_task, step_place) values ($1, 'implementer', $2, $3, 0, 0, '', 'implemented', $4,
		now() - interval '2 hours', 'a', 1)`, key, implementer, stepRecordsHead, "implement-record-"+key)
	testerTask := fmt.Sprintf("Continue %s. Issue: %s. Phase: %s. Working copy: branch %s. Resume the existing phase work.",
		title, key, phase.Testing, claim.IssueBranch(key))
	exec("the tester's row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
		last_handoff, entry, entry_task, entry_raised_at, step_task, step_place) values ($1, 'tester', $2, '', 0, '', '', '', 1, $3,
		now() - interval '1 hour', 'a', 2)`, key, tester, testerTask)
	sessions := map[claim.Role]earlierReleaseSession{}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester} {
		token := r.token(role)
		kept := earlierReleaseSession{id: "ses_" + string(role) + "_" + strings.ToLower(key), file: filepath.Join(r.cfg.StateDir, key+"-"+string(role)+".jsonl")}
		sessions[role] = kept
		exec("the "+string(role)+"'s claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation,
			tree_epoch, plugin_contract) values ($1, $2, $3, $3, $4, 1, $5, $6, 'launching', 0, 0, 0, 0, $7, 1, 1, $8)`,
			string(token), r.project, key, string(role), kept.id, kept.file, supervise.HashBootToken("interrupted-"+string(token)),
			api.OwnerPlanContract)
		writePrompt(t, r.cfg, token)
	}
	return sessions
}

func (r *earlierReleaseRig) resume(role claim.Role, kept earlierReleaseSession) {
	t := r.t
	t.Helper()
	token := r.token(role)
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	if launch.ResumeSessionFile != kept.file {
		t.Fatalf("the boot launched %s with the session file %q, want a resume of %s, the one the earlier daemon recorded", token, launch.ResumeSessionFile, kept.file)
	}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r.stepRecordsRig, token: token, issue: r.key, tree: r.key, role: role, session: kept.id, model: stepRecordsModel,
		setModel: stepRecordsModel, bootToken: launch.BootToken, sh: dialShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: kept.id, OmpSessionFile: kept.file, AgentID: kept.id, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s in its session %s = %d %s, want 200", token, kept.id, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	c.secret = registered.Secret
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: kept.id, Secret: c.secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	r.claims[token] = c
}

func (r *earlierReleaseRig) taskPlace() (string, int) {
	r.t.Helper()
	var kind string
	var position int
	if err := r.st.Pool().QueryRow(context.Background(), `select running_kind, position from plan_tasks
		where issue = $1 and generation = 1 and task = 'a'`, r.key).Scan(&kind, &position); err != nil {
		r.t.Fatalf("read where %s's task a stands: %v", r.key, err)
	}
	return kind, position
}

func wayBackOf(t *testing.T, suffix string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if !strings.HasSuffix(migration.Name, suffix) {
			continue
		}
		block, err := migrations.WayBack(migration.Version)
		if err != nil {
			t.Fatalf("read the way back of %s: %v", migration.Name, err)
		}
		return block
	}
	t.Fatalf("no embedded migration ends %s", suffix)
	return ""
}
