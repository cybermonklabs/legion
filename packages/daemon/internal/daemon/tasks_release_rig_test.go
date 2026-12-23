// The rig of the whole-daemon tests of an issue of one task that the release before this slice left
// mid-walk (tasks_release_test.go): the tasks rig (tasksRig, tasks_rig_test.go) over a store that
// release wrote. The store holds every embedded migration up to and including the newest one on
// main before part P1's first (releaseBeforeMigration, below 20261202072600_task_copies), applied by
// hand (applyMigrationsByHand), and the record of one issue (leftIssue) written in that release's
// columns by plain SQL (seedLeft): its plan of one task standing at a step, the phases rows of
// the steps before it and of the step it stands at, its pull request once it is past its
// implementer, and the claims that release recorded, each with its session. The repository behind
// the rig's GitHub holds the issue's branch with the work its implementer pushed, and its open pull
// request; the pod's disk holds the session file of each claim recorded (keepSessionFile). The
// store is then migrated to this release's schema, as a deploy migrates it, and the whole daemon
// of this release boots on it, which resumes each recorded claim in its launch; the rig plays each
// launch as the tasks rig does (agentOf), a resumed one in the session the release before recorded.
//
// A trigger of the test's own keeps each row queued in the outbox after the migration, by its kind
// and issue (watchOutbox), since the outbox deletes a row once it is done.
package daemon

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const releaseBeforeMigration = "_merged_new_work.up.sql"

const releaseBeforeEntry = 20261130235917

const releaseTitle = "Task left mid-walk at the upgrade"

type leftIssue struct {
	source string
	task   string
	steps  []string
	place  int
	held   bool
}

var stepPhases = map[string]phase.Phase{"implementer": phase.Implementing, "tester": phase.Testing, "reviewer": phase.Reviewing}

var stepTypes = map[string]stepplan.Type{"implementer": stepplan.TypeImplementation, "tester": stepplan.TypeTesting, "reviewer": stepplan.TypeReview}

func (l leftIssue) role() claim.Role { return claim.Role(l.steps[l.place-1]) }

func (l leftIssue) stands() phase.Phase { return stepPhases[l.steps[l.place-1]] }

type leftIssueRig struct {
	*tasksRig
	left     leftIssue
	sessions map[claim.Role]string
}

func newLeftIssueRig(t *testing.T, left leftIssue) *leftIssueRig {
	t.Helper()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	r.boot()
	return r
}

func seedLeftIssueRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, left leftIssue) *leftIssueRig {
	t.Helper()
	st, dsn := storeOfTheReleaseBefore(t)
	proof.st, proof.cfg.PostgresDSN = st, dsn
	tr := newTasksPodRig(t, &proof, false)
	proof.cfg.Project = "TR" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 8
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	tr.ownerStepsRig = &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: dispatch,
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}, specs: map[string]string{}}
	r := &leftIssueRig{tasksRig: tr, left: left, sessions: map[claim.Role]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Release before"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	created, spec := r.approvedIssue(releaseTitle)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": workflow.PhaseStatus(left.stands()), "labels": []string{"legion"}},
		http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: releaseTitle})
	r.on(created.Key)
	r.specs[created.Key] = spec
	r.seedLeft(created, spec)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store the release before left to this release's schema: %v", err)
	}
	r.watchOutbox()
	return r
}

func storeOfTheReleaseBefore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dsn := testdb.Database(t, "legion_release_before")
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store the release before leaves: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	last := releaseBeforeSchema(t).Version
	var before []migrations.Migration
	for _, migration := range all {
		if migration.Version <= last {
			before = append(before, migration)
		}
	}
	slices.SortFunc(before, func(x, y migrations.Migration) int { return cmp.Compare(x.Version, y.Version) })
	applyMigrationsByHand(t, st, before)
	return st, dsn
}

func releaseBeforeSchema(t *testing.T) migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var newest migrations.Migration
	for _, migration := range all {
		if strings.HasSuffix(migration.Name, releaseBeforeMigration) {
			newest = migration
		}
	}
	if newest.Version == 0 {
		t.Fatalf("no embedded migration ends %s, the newest on main before part P1's", releaseBeforeMigration)
	}
	return newest
}

func releaseBeforeContract(t *testing.T) int {
	t.Helper()
	for _, entry := range api.NumberedEntries() {
		if entry.ID == releaseBeforeEntry {
			return entry.Number
		}
	}
	t.Fatalf("this build registers no contract entry %d, the newest main held before part P1", releaseBeforeEntry)
	return 0
}

func (r *leftIssueRig) seedLeft(created createdIssue, spec string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in the columns of the release before: %v", what, err)
		}
	}
	if _, err := r.st.Pool().Exec(ctx, "select branch from plan_tasks"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a read of plan_tasks.branch before the migration = %v, want the column unknown: the store is not the release before's", err)
	}
	left, key := r.left, r.key
	at, issuePhase := left.stands(), left.stands()
	var heldFrom any
	if left.held {
		issuePhase, heldFrom = phase.Held, string(at)
	}
	status := workflow.PhaseStatus(at)
	exec("the root "+key, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		handed_over, dispatch_status, repo, default_branch, github_repo, held_from)
		values ($1, $1, $2, $3, $4, 1, $5, $6, $7, true, $5, $8, 'main', $8, $9)`,
		key, r.cfg.Project, releaseTitle, string(issuePhase), status, created.Rank, created.LastSeq, liveRepo, heldFrom)
	exec("the tree of "+key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, key)
	exec("the design gate of "+key, `insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
		values ($1, $2, 1, 1, true, 'spec')`, key, spec)
	if record.MainRule.PhaseKeepsSlot(at) {
		exec("the slot of "+key, `insert into slots (issue, index, admitted_at) values ($1, 1, now() - interval '1 day')`, key)
	}

	version, artifact, givenBy, text := 0, "", "", ""
	if left.source == record.PlanSourceOwner {
		text = "Make the change the issue asks for."
		version, givenBy = 1, string(r.token(claim.RoleArchitect))
		artifact = r.document("plan.md", fmt.Sprintf(":::plan_task{#%s steps=%q}\n%s\n:::\n", left.task, strings.Join(left.steps, " "), text))
	}
	exec("the plan of "+key, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, $2, $3, $4, $5, now() - interval '1 day')`, key, version, left.source, artifact, givenBy)
	exec("task "+left.task+" of "+key, `insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default,
		state, running_kind, position) values ($1, 1, $2, $3, $4, $5, 'running', 'step', $6)`,
		key, left.task, version, text, left.source == record.PlanSourceDefault, left.place)
	for i, role := range left.steps {
		exec(fmt.Sprintf("step %d of %s", i+1, key), `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, $2, $3, $4, $5, '', $4)`, key, left.task, i+1, role, string(stepTypes[role]))
	}

	branch, head := claim.IssueBranch(key), ""
	if left.place > 1 {
		head = r.repo.Commit(t, branch, map[string]string{key + "-" + left.task + ".txt": "the work of task " + left.task + " of " + key + "\n"},
			key+": the work of task "+left.task+" before the release")
		var opened struct {
			Number int `json:"number"`
		}
		r.hub(left.task, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"title": key + ": " + left.task,
			"head": branch, "base": "main", "body": "Dispatch: " + key}, http.StatusCreated, &opened)
		r.number = opened.Number
		r.issues[len(r.issues)-1].number = opened.Number
		exec("the pull request of "+key, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
			values ($1, $2, $3, $4, $5, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
			key, liveRepo, opened.Number, branch, head)
	} else {
		r.hub(left.task, http.MethodPost, "/repos/"+liveRepo+"/git/refs", map[string]string{"ref": "refs/heads/" + branch,
			"sha": r.repo.Head(t, "main")}, http.StatusCreated, nil)
	}

	for i, role := range left.steps[:left.place-1] {
		verdict := ""
		if role == "tester" {
			verdict = "pass"
		}
		exec(fmt.Sprintf("the %s's row of %s", role, key), `insert into phases (issue, role, claim, handoff_commit, rounds, pass, verdict,
			summary, last_handoff, completed_at, step_task, step_place)
			values ($1, $2, $3, $4, 0, 0, $5, 'done before the release', $6, now() - interval '2 hours', $7, $8)`,
			key, role, string(r.token(claim.Role(role))), head, verdict, role+"-record-"+key, left.task, i+1)
	}
	working := left.role()
	exec("the "+string(working)+"'s row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
		last_handoff, entry, entry_task, entry_raised_at, step_task, step_place)
		values ($1, $2, $3, '', 0, '', '', '', 1, $4, now() - interval '1 hour', $5, $6)`,
		key, string(working), string(r.token(working)), r.releaseBeforeTask(), left.task, left.place)

	contract := releaseBeforeContract(t)
	for _, role := range []claim.Role{claim.RoleArchitect, working} {
		state, failures, failure := supervise.StateLaunching, 0, ""
		if role == working && left.held {
			state, failures, failure = supervise.StateFailed, 3, "the "+string(role)+"'s launch failed at each try"
		}
		token := r.token(role)
		session := "ses_" + string(role) + "_" + strings.ToLower(key)
		r.sessions[role] = session
		exec("the "+string(role)+"'s claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation,
			tree_epoch, plugin_contract, failure) values ($1, $2, $3, $3, $4, 1, $5, $6, $7, $8, 0, 0, 0, $9, 1, 1, $10, $11)`,
			string(token), r.project, key, string(role), session, sessionFile(session), string(state), failures,
			supervise.HashBootToken("interrupted-"+string(token)), contract, failure)
		writePrompt(t, r.cfg, token)
		r.keepSessionFile(key, session)
	}
}

func (r *leftIssueRig) releaseBeforeTask() string {
	r.t.Helper()
	left := r.left
	dir := r.issueDir()
	if left.role() == claim.RoleReviewer {
		var err error
		if dir, err = workspace.ReviewLocation(sandbox.TreeRoot, r.issueRepo(), r.key); err != nil {
			r.t.Fatal(err)
		}
	}
	steps := make([]string, len(left.steps))
	for i, role := range left.steps {
		steps[i] = strconv.Itoa(i+1) + " " + role
	}
	return fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: %s. Task: %s. Step %d of %d: %s. Steps: %s then Legion's retro and merge. Resume the existing phase work.",
		claim.IssueBranch(r.key), dir, releaseTitle, r.key, left.stands(), left.task, left.place, len(left.steps), left.role(), strings.Join(steps, ", "))
}

func (r *leftIssueRig) watchOutbox() {
	r.t.Helper()
	for _, statement := range []string{
		`create table release_queued (id bigserial primary key, kind text not null, issue text)`,
		`create function release_queued_row() returns trigger language plpgsql as $$
			begin insert into release_queued (kind, issue) values (new.kind, new.issue); return new; end $$`,
		`create trigger release_queued_row after insert on outbox for each row execute function release_queued_row()`,
	} {
		if _, err := r.st.Pool().Exec(context.Background(), statement); err != nil {
			r.t.Fatalf("watch the outbox's inserts: %v", err)
		}
	}
}

func (r *leftIssueRig) queued() []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select kind from release_queued where issue = $1 order by id`, r.key)
	if err != nil {
		r.t.Fatalf("read the rows queued for %s: %v", r.key, err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			r.t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return kinds
}

func (r *leftIssueRig) meet(role claim.Role) *stepClaimant {
	r.t.Helper()
	token := r.token(role)
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		r.attach()
		return r.claims[token] != nil
	}) {
		r.t.Fatalf("the rig met no pane of %s's launch within %s", token, stepRecordsWait)
	}
	return r.claims[token]
}

func (r *leftIssueRig) resumedInItsSession(role claim.Role) {
	r.t.Helper()
	token := r.token(role)
	recorded := r.sessions[role]
	var first string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			first = call.Method + " of " + call.Spec.ResumeSessionFile
			if call.Method != "Resume" || call.Spec.ResumeSessionFile != sessionFile(recorded) {
				r.t.Fatalf("the boot's first launch of %s, which the release before recorded in the session %s, is a %s, want a Resume of %s",
					token, recorded, first, sessionFile(recorded))
			}
			break
		}
	}
	if first == "" {
		r.t.Fatalf("the daemon made no launch of %s, which the release before recorded in the session %s", token, recorded)
	}
	if held := r.d.claim(token); held.Session != recorded {
		r.t.Fatalf("the daemon holds %s in the session %q, want %q, the one the release before recorded", token, held.Session, recorded)
	}
}

func (r *leftIssueRig) onTheIssuesCopy() {
	r.t.Helper()
	want := r.issuesCopy()
	for _, step := range r.walked {
		if step.copy() != want {
			r.t.Fatalf("the %s step %d of task %s (%s) was told the working copy %s in %s, want the issue's %+v",
				step.phase, step.place, step.task, step.token, step.branch, step.dir, want)
		}
	}
	r.pod.mu.Lock()
	copies := len(r.pod.copies)
	r.pod.mu.Unlock()
	if copies != 0 {
		r.t.Fatalf("the roles' `legion working-copy` made %d working copies of a task's branch: want none beside the issue's", copies)
	}
}

func (r *leftIssueRig) issuesCopy() toldCopy {
	r.t.Helper()
	return r.copyFor(claim.IssueBranch(r.key))
}
