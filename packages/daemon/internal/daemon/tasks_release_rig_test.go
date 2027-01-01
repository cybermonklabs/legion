package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

const leftIssueWait = 40 * time.Second

const releaseTitle = "Task left mid-walk at the upgrade"

const releaseBeforeStartTotals = `{"generation": 0, "live": false, "fromZero": 0}`

type leftIssue struct {
	beforeUpgrade *upgradeHook

	source             string
	task               string
	steps              []string
	place              int
	held               bool
	child              bool
	failed             bool
	finishedUncounted  bool
	leftUncounted      bool
	readmitted         leftReadmission
	testerNoCommit     bool
	noPull             bool
	countedImplementer bool
}

var stepPhases = map[string]phase.Phase{"implementer": phase.Implementing, "tester": phase.Testing, "reviewer": phase.Reviewing}

var stepTypes = map[string]stepplan.Type{"implementer": stepplan.TypeImplementation, "tester": stepplan.TypeTesting, "reviewer": stepplan.TypeReview}

func (l leftIssue) role() claim.Role { return claim.Role(l.steps[l.place-1]) }

func (l leftIssue) stands() phase.Phase { return stepPhases[l.steps[l.place-1]] }

func (l leftIssue) starts(place int) int {
	if place == l.place && l.leftUncounted || place < l.place && l.finishedUncounted {
		return 0
	}
	return 1
}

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
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16), waitBound: leftIssueWait}, specs: map[string]string{}}
	r := &leftIssueRig{tasksRig: tr, left: left, sessions: map[claim.Role]string{}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": r.cfg.Project, "name": "Release before"}, http.StatusCreated, nil)
	r.person(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
	var parent createdIssue
	if left.child {
		parent, _ = r.approvedIssue("Parent of the held tester")
		r.person(http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}},
			http.StatusOK, &parent)
	}
	created, spec := r.approvedIssueIn(releaseTitle, parent.Key)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": workflow.PhaseStatus(left.stands()), "labels": []string{"legion"}},
		http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: releaseTitle})
	r.on(created.Key)
	r.specs[created.Key] = spec
	r.seedLeft(created, parent, spec)
	r.seedReadmission()
	if left.beforeUpgrade != nil {
		left.beforeUpgrade.run(r)
	}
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

func (r *leftIssueRig) seedLeft(created, parent createdIssue, spec string) {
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
	tree := cmp.Or(parent.Key, key)
	if left.child {
		exec("the parent "+tree, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, $2, 'Parent of the held tester', 'implementing', 1, 'in_progress', $3, $4, true, 'in_progress', $5, 'main', $5)`,
			tree, r.cfg.Project, parent.Rank, parent.LastSeq, liveRepo)
	}
	at, issuePhase := left.stands(), left.stands()
	var heldFrom any
	if left.held || left.failed {
		issuePhase, heldFrom = phase.Held, string(at)
	}
	status := workflow.PhaseStatus(at)
	exec("the issue "+key, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		handed_over, dispatch_status, repo, default_branch, github_repo, held_from, parent)
		values ($1, $2, $3, $4, $5, 1, $6, $7, $8, $9, $6, $10, 'main', $10, $11, nullif($12, ''))`,
		key, tree, r.cfg.Project, releaseTitle, string(issuePhase), status, created.Rank, created.LastSeq, !left.child, liveRepo, heldFrom, parent.Key)
	exec("the tree of "+key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, tree)
	exec("the design gate of "+key, `insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
		values ($1, $2, 1, 1, true, 'spec')`, key, spec)
	exec("the approved design the release before told the holders of "+key+" and the architect of "+tree, `insert into design_news_told (issue, audience, versions, told_at)
		values ($1, 'holder', jsonb_build_object('spec', 1), now() - interval '1 day'), ($2, 'architect', jsonb_build_object('spec', 1), now() - interval '1 day')`, key, tree)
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
		if !left.noPull {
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
		}
	} else {
		r.hub(left.task, http.MethodPost, "/repos/"+liveRepo+"/git/refs", map[string]string{"ref": "refs/heads/" + branch,
			"sha": r.repo.Head(t, "main")}, http.StatusCreated, nil)
	}

	started, raised := time.Now().Add(-3*time.Hour).Truncate(time.Microsecond), time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	for i, role := range left.steps[:left.place-1] {
		verdict, commit := "", head
		if role == "tester" {
			verdict = "pass"
			if left.testerNoCommit {
				commit = ""
			}
		}
		task, at := r.releaseBeforeTask(i+1), started.Add(time.Duration(i)*time.Minute)
		exec(fmt.Sprintf("the %s's row of %s", role, key), `insert into phases (issue, role, claim, handoff_commit, rounds, pass, verdict,
			summary, last_handoff, completed_at, entry, entry_task, entry_raised_at, entry_from, entry_given_task, entry_given_entry,
			entry_given_generation, step_task, step_place)
			values ($1, $2, $3, $4, 0, 0, $5, 'done before the release', $6, now() - interval '2 hours', 1, $9, $10, $11, $9, 1, 1, $7, $8)`,
			key, role, string(r.token(claim.Role(role))), commit, verdict, role+"-record-"+key, left.task, i+1, task, at, r.enteredFrom(i+1))
		if left.finishedUncounted {
			continue
		}
		if role == string(claim.RoleImplementer) && left.countedImplementer {
			run := store.LegacyTaskRun{Generation: 1, Task: left.task, Kind: "step", Place: i + 1, Starts: 1}
			exec("the counted implementation of "+key, `insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
				select issue, step_task, 'step', step_place, 1, claim, completed_at - interval '1 hour', 'ended',
					jsonb_build_object('id', $5::text, 'generation', 1, 'type', 'implementation', 'result', 'passed',
						'endCommit', handoff_commit, 'ended_at', completed_at, 'session', $6::text)
				from phases where issue = $1 and role = $2 and step_task = $3 and step_place = $4`,
				key, role, left.task, i+1, run.ID(key), "ses_"+role+"_"+strings.ToLower(key))
			continue
		}
		r.seedRun(i+1, "ended", at)
	}
	working := left.role()
	task := r.releaseBeforeTask(left.place)
	exec("the "+string(working)+"'s row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
		last_handoff, entry, entry_task, entry_raised_at, entry_from, entry_given_task, entry_given_entry, entry_given_generation,
		step_task, step_place)
		values ($1, $2, $3, '', 0, '', '', '', 1, $4, $7, $8, $4, 1, 1, $5, $6)`,
		key, string(working), string(r.token(working)), task, left.task, left.place, raised, r.enteredFrom(left.place))
	if !left.leftUncounted {
		r.seedRun(left.place, "open", raised)
	}

	contract := releaseBeforeContract(t)
	for _, role := range []claim.Role{claim.RoleArchitect, working} {
		state, failures, failure, cause, failedAt := supervise.StateLaunching, 0, "", supervise.FailureCause(""), (*time.Time)(nil)
		entry := 0
		if role == working && left.held {
			// The release before failed a claim only through supervise's fail, which keeps the cause it
			// chose and the moment beside the sentence: a launch the runtime refused until the launch
			// budget ran out is launch_refused (9c1bde88 supervise/budgets.go:99-102, machine.go:5503-5504).
			failed := time.Now().UTC().Add(-30 * time.Minute)
			state, failures, failure, cause, failedAt = supervise.StateFailed, 3, "the "+string(role)+"'s launch failed at each try",
				supervise.CauseLaunchRefused, &failed
		} else if role == working && left.failed {
			failed := time.Now().UTC().Add(-30 * time.Minute)
			state, failures, failure, cause, failedAt = supervise.StateFailed, 3, "launch failures ran out",
				supervise.CauseNeverRegistered, &failed
		} else if role == working {
			entry = 1
		}
		token := r.token(role)
		session := "ses_" + string(role) + "_" + strings.ToLower(key)
		file := sessionFile(session)
		r.sessions[role] = session
		exec("the "+string(role)+"'s claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation,
			tree_epoch, plugin_contract, failure, failure_cause, failed_at, given_entry, served_entry)
			values ($1, $2, $3, $4, $5, 1, $6, $7, $8, $9, 0, 0, 0, $10, 1, 1, $11, $12, $13, $14, $15, $15)`,
			string(token), r.project, tree, key, string(role), session, file, string(state), failures,
			supervise.HashBootToken("interrupted-"+string(token)), contract, failure, string(cause), failedAt, entry)
		writePrompt(t, r.cfg, token)
		if session != "" {
			r.keepSessionFile(key, session)
		}
	}
}

func (r *leftIssueRig) token(role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, r.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *leftIssueRig) seedRun(place int, run string, started time.Time) {
	r.t.Helper()
	left := r.left
	role := left.steps[place-1]
	agent := string(r.token(claim.Role(role)))
	if _, err := r.st.Pool().Exec(context.Background(), `insert into step_starts (issue, task, kind, place, starts, agent, started_at, run,
		record, start_totals)
		values ($1, $2, 'step', $3, 1, $4, $5, $6, jsonb_build_object('id', $7::text, 'task', $2::text, 'step', $3::integer, 'kind', 'step',
			'role', $8::text, 'type', $9::text, 'agent', $4::text, 'generation', 1, 'started_at', $5::timestamptz), $10::jsonb)`,
		r.key, left.task, place, agent, started, run,
		workflow.StepID(r.key, 1, record.StepPlace{Task: left.task, Kind: record.PlaceStep, Place: place}, 1), role, string(stepTypes[role]),
		releaseBeforeStartTotals); err != nil {
		r.t.Fatalf("write the %s run of the %s's step %d of %s in the columns of the release before: %v", run, role, place, r.key, err)
	}
}

func (r *leftIssueRig) enteredFrom(place int) string {
	if place == 1 {
		return string(phase.Admitted)
	}
	return string(stepPhases[r.left.steps[place-2]])
}

func (r *leftIssueRig) releaseBeforeTask(place int) string {
	r.t.Helper()
	left := r.left
	role, at := claim.Role(left.steps[place-1]), stepPhases[left.steps[place-1]]
	dir := r.issueDir()
	if role == claim.RoleReviewer {
		var err error
		if dir, err = workspace.ReviewLocation(sandbox.TreeRoot, r.issueRepo(), r.key); err != nil {
			r.t.Fatal(err)
		}
	}
	steps := make([]string, len(left.steps))
	for i, name := range left.steps {
		steps[i] = strconv.Itoa(i+1) + " " + name
	}
	return fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: %s. Task: %s. Step %d of %d: %s. Steps: %s then Legion's retro and merge. Resume the existing phase work.",
		claim.IssueBranch(r.key), dir, releaseTitle, r.key, at, left.task, place, len(left.steps), role, strings.Join(steps, ", "))
}

// nextStep takes the imported task brief the daemon sent to the resumed agent.
// A positional brief from the predecessor carries no Dispatch attempt or launch identity.
func (r *leftIssueRig) nextStep(what string) (*stepClaimant, taskStep) {
	r.t.Helper()
	bound := testwait.Bounded(r.t, r.stepWait(), testwait.Margin())
	end := time.Now().Add(bound)
	for {
		left := time.Until(end)
		if left <= 0 {
			r.t.Fatalf("no agent of %s was given %s within %s; the prompts before it: %v", r.key, what, bound, r.prompts)
		}
		c, prompt := r.nextPromptWithin(what, left)
		if _, ok := taskStepOf(prompt); ok {
			// The import carried the issue's running step over to Dispatch; the task engine briefs it.
			r.t.Fatalf("the resumed agent of %s took the release before's positional brief, want the task engine's: %q", r.key, prompt.Message)
		}
		step, ok := r.importedStepOf(prompt)
		if !ok {
			r.passOver(c, prompt)
			continue
		}
		r.take(c, prompt, step)
		return c, step
	}
}

// importedStepOf reads a task brief of the issue's resumed agent. A task brief names its task by the
// key Dispatch selected and its role (renderTaskLaunchBrief), and ends with the run's report identity.
// The run must be the attempt the release before named for the step it left running, the StepID of
// its issue, generation, task, place and start (releaseBeforeStepID): start 1, the counted open run
// the release before wrote at the step's start (227f7d0e record/step_starts.go:66-81), or start 0 for
// a case that seeds no run there (leftUncounted). The launch must be an unretired launch the
// import wrote for that step's claim in its kept session (spec R20: "Running agents finish under their
// original attempts"). Dispatch must hold that attempt under the brief's key and no attempt the import
// did not carry over ("Migration does not rerun or readmit work"). A review left at its step takes
// the walked implementation, at the head it handed off, as its attested input. Its brief names the
// pull request the upgrade gave its run, the open pull request of its branch, if any
// (20261207052831_step_runs.up.sql:539; namesTheRunsPull). The step is the one the
// carried attempt names as the release before's.
func (r *leftIssueRig) importedStepOf(prompt shimwire.Prompt) (taskStep, bool) {
	r.t.Helper()
	first, _, _ := strings.Cut(prompt.Message, "\n")
	if !strings.HasPrefix(first, "Work on task ") {
		return taskStep{}, false
	}
	key, role, named := strings.Cut(strings.TrimPrefix(first, "Work on task "), " of "+r.key+" as ")
	role, ended := strings.CutSuffix(role, ".")
	at := strings.LastIndex(prompt.Message, "\n\nTask report identity: ")
	if !named || !ended || key == "" || at < 0 {
		r.t.Fatalf("the task brief of %s names no task, role and report identity: %q", r.key, prompt.Message)
	}
	var identity reportTaskIdentity
	if err := json.NewDecoder(strings.NewReader(prompt.Message[at+len("\n\nTask report identity: "):])).Decode(&identity); err != nil ||
		identity.Run == "" || identity.Phase == "" || identity.Launch == 0 || identity.BindingID == "" {
		r.t.Fatalf("the task brief of %s names no run, launch, binding and phase: %+v, %v: %q", r.key, identity, err, prompt.Message)
	}
	if want := releaseBeforeStepID(r.key, 1, r.left.task, "step", r.left.place, r.left.starts(r.left.place)); identity.Run != want {
		r.t.Fatalf("the task brief of %s runs attempt %s, want %s, the run the release before left at step %d of task %s",
			r.key, identity.Run, want, r.left.place, r.left.task)
	}
	stage, err := store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
	if err != nil || stage.ID == "" {
		r.t.Fatalf("read the staged import of %s: %+v, %v", r.key, stage, err)
	}
	var payload struct {
		Attempts []dispatch.TaskImportAttempt `json:"attempts"`
	}
	if err := json.Unmarshal(stage.Payload, &payload); err != nil {
		r.t.Fatalf("decode the imported attempts of %s: %v", r.key, err)
	}
	carried := map[string]bool{}
	var original *dispatch.TaskImportAttempt
	for i := range payload.Attempts {
		carried[payload.Attempts[i].ID] = true
		if payload.Attempts[i].ID == identity.Run {
			original = &payload.Attempts[i]
		}
	}
	if original == nil || original.Role != role || !slices.ContainsFunc(original.Launches, func(l dispatch.TaskImportLaunch) bool {
		return l.Number == identity.Launch && l.BindingID == identity.BindingID && !l.Retired &&
			l.Session == r.sessions[claim.Role(role)] && l.Agent == string(r.token(claim.Role(role)))
	}) {
		r.t.Fatalf("the task brief of %s runs task %s as %s in attempt %s, launch %d, binding %s: want an attempt of that role and a launch the import carried over from the release before: %+v",
			r.key, key, role, identity.Run, identity.Launch, identity.BindingID, payload.Attempts)
	}
	view := readTypedPlan(r.t, typedPlanDispatchClient(r.t, r.cfg), r.key)
	held := false
	for _, attempt := range view.Attempts {
		if attempt.ID == identity.Run && (attempt.TaskKey != key || attempt.Task != original.Task) {
			r.t.Fatalf("Dispatch holds attempt %s of %s as task %s (key %s), want task %s, the import's, under the brief's key %s",
				attempt.ID, r.key, attempt.Task, attempt.TaskKey, original.Task, key)
		}
		if !carried[attempt.ID] {
			r.t.Fatalf("Dispatch holds attempt %s of task %s of %s, which the import did not carry over: the upgrade admitted the step again",
				attempt.ID, attempt.TaskKey, r.key)
		}
		if attempt.ID == identity.Run && r.left.role() == claim.RoleReviewer {
			implemented := releaseBeforeStepID(r.key, 1, r.left.task, "step", 1, r.left.starts(1))
			if want := []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}; !slices.Equal(attempt.Inputs, want) {
				r.t.Fatalf("Dispatch holds the review %s of %s with the inputs %+v, want %+v, the walked implementation it attests", attempt.ID, r.key, attempt.Inputs, want)
			}
			source, _ := taskAttemptOf(view, implemented)
			head := r.repo.Head(r.t, "legion/"+r.key)
			if part := fmt.Sprintf("\n\nInput %s at %s:", source.TaskKey, head); source.TaskKey == "" || !strings.Contains(prompt.Message, part) {
				r.t.Fatalf("the review brief of %s lacks %q: %q", r.key, part, prompt.Message)
			}
		}
		if attempt.TaskKey != key {
			continue
		}
		held = held || attempt.ID == identity.Run
	}
	if !held {
		r.t.Fatalf("Dispatch holds no attempt %s of task %s of %s: %+v", identity.Run, key, r.key, view.Attempts)
	}
	if original.LegacyTask == "" || original.LegacyPlace == 0 {
		r.t.Fatalf("the carried attempt %s of %s names no step of the release before: %+v", original.ID, r.key, *original)
	}
	return taskStep{text: prompt.Message, task: original.LegacyTask, phase: string(identity.Phase), place: original.LegacyPlace}, true
}

func (r *leftIssueRig) watchOutbox() {
	r.t.Helper()
	for _, statement := range []string{
		`create table release_queued (id bigserial primary key, kind text not null, issue text, payload jsonb)`,
		`create function release_queued_row() returns trigger language plpgsql as $$
			begin insert into release_queued (kind, issue, payload) values (new.kind, new.issue, new.payload); return new; end $$`,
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
	bound := testwait.Bounded(r.t, r.stepWait(), testwait.Margin())
	if !testwait.Holds(bound, 50*time.Millisecond, func() bool {
		r.attach()
		return r.claims[token] != nil
	}) {
		r.t.Fatalf("the rig met no pane of %s's launch within %s", token, bound.Round(time.Millisecond))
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

// releaseBeforeStepID is the run identity the release before gave a step (its workflow.StepID at
// 6ca8f1c4, workflow/steps.go:175-180): the SHA-1 UUID, in the namespace of the OID name
// "legion-step-record", of issue/generation/task/kind/place/starts.
func releaseBeforeStepID(issue string, generation int, task, kind string, place, starts int) string {
	namespace := uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))
	return uuid.NewSHA1(namespace, []byte(fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, generation, task, kind, place, starts))).String()
}
