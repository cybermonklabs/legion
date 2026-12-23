// A staged release keeps both the serial steps written by the release before and the serial
// default of an issue admitted after its boot. The fixture leaves the join migrations pending:
// the whole daemon applies them at boot over the real scratch services.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// joinMigrations ends the name of each migration left out of the store the release before leaves,
// so seedOldDefaultSteps writes the shape that release wrote and st.Migrate upgrades it: the mark
// of a step that runs together and what a task keeps of the reports of such steps, and the column
// a retro's run keeps of whether its task reported its attestations. They are found by their names
// rather than their numbers, and they are left out by name, not below a number. The release before
// has no run_retros.task_attestations column (record/run_retro.go MarkRunStarted at 53aa800b writes
// no such field); 20261206214137_task_attestations adds it, defaulting an existing old run to false,
// so leaving it out lets st.Migrate add it after the seed as a real upgrade does, rather than the
// seed landing on a column that defaults a new row to true. The one-call release's two migrations
// (submitted_reviews, phase_handoff_report) sort after every other one and are left out as well: the
// release before writes phases.last_handoff, which phase_handoff_report drops, and st.Migrate
// applies both at the boot as a real upgrade does. The round counts' drop (no_round_count) is left
// out too: the release before writes phases.rounds, which it drops. The attestation block identity
// migration and the pending verdict of task_attestations (task_attestation_pending) alter
// task_attestations, and the tree fence installs triggers on task_attestations and
// submitted_reviews, so boot also applies the three after those pending tables exist, and
// shared_return_reports_fence, blocker_merge_reads, worker_events_fence and
// check_state_serials_fence, whose triggers call the fence's function, after the fence.
var joinMigrations = []string{"_plan_step_together.up.sql", "_join_reports.up.sql", "_task_attestations.up.sql",
	"_submitted_reviews.up.sql", "_phase_handoff_report.up.sql", "_no_round_count.up.sql",
	"_attestation_block_identity.up.sql", "_tree_fence.up.sql", "_shared_return_reports_fence.up.sql",
	"_blocker_merge_reads.up.sql", "_worker_events_fence.up.sql", "_check_state_serials_fence.up.sql",
	"_task_attestation_pending.up.sql"}

// oldDefaultStepsRig is the walk's rig on the store the release before leaves: the two issues
// that release left on its default steps (inFlightRig's walks, the first in testing and the second
// in implementing), and later, the issue the admission pass admits after the boot.
type oldDefaultStepsRig struct {
	*inFlightRig
	later walkIssue
}

// The two old-store runs and the post-boot admission all keep the reviewer behind the tester.
// Reading the old reviewer rows as joined must fail at testerBeforeReviewer, not during setup.
func TestAStoredSerialRunKeepsTheTesterBeforeTheReviewerOnTheStagedRelease(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the staged old-store proof")
	}
	r := newOldDefaultStepsRig(t)
	var migrated int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from schema_version where version in (20261203062644, 20261203095600)`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if migrated != 2 {
		t.Fatalf("daemon boot recorded %d join migrations, want both pending migrations applied by boot", migrated)
	}

	tested, implemented := r.walks[0], r.walks[1]
	for _, issue := range []*inFlightIssue{implemented, tested} {
		r.on(issue.key)
		if issue.stands == phase.Implementing {
			r.implement()
		}
		if err := r.testerBeforeReviewer(); err != nil {
			t.Fatalf("stored serial walk: %v", err)
		}
		r.test()
		r.review("APPROVED", phase.Accepting)
		r.accept()
		r.retro()
		r.merge()
		r.waitPhaseOf(issue.key, phase.Done)
	}

	r.on(r.later.key)
	r.plan()
	r.implement()
	if err := r.testerBeforeReviewer(); err != nil {
		t.Fatalf("post-boot serial walk: %v", err)
	}
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()
	r.waitPhaseOf(r.later.key, phase.Done)

	keys := []string{tested.key, implemented.key, r.later.key}
	var joined int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from plan_steps where issue = any($1) and together`, keys).Scan(&joined); err != nil {
		t.Fatal(err)
	}
	if joined != 0 {
		t.Fatalf("%d steps of the serial runs read as joined at done, want none", joined)
	}
}

// testerBeforeReviewer says whether the walk's issue, standing in testing with its tester at work,
// keeps its tester before its reviewer: its reviewer's phases row stands at no entry and the
// engine has counted no start of its reviewer's step. The engine's start of a step is its row of
// step_starts, which the implementer's pass writes for each step it starts in the transaction that
// moves the issue to testing (record.Postgres.RaiseStepStarts), so the read sees it once the issue
// stands in testing. No launch is read: the launch of a started step's agent follows that
// transaction, at a wake of its claim, so a launch read when the issue reaches testing can come
// before it whatever the engine started. The read keys on the walk's issue (step_starts has no
// generation), task default and kind step, at place 3, the tester's, and place 4, the reviewer's,
// on the release before's default steps and on this release's serial default alike. Place 3 is the
// read's own control: the tester's run stands open there at one start, where a read with wrong keys
// finds no row, as it would find none at place 4. The implementer's pass counts that start on a
// walk it moves to testing. On the walk that stood in testing at the boot, the boot opened the
// release before's run there at the count 0 (workflow.Engine.OpenUncountedRuns), and the boot's
// relaunch of its tester on another role profile ended that run and started the step again at the
// count 1 (workflow's splitAtProfile). The error names the entry, the starts of the reviewer's step
// and what the tester's step reads.
func (r *stepRecordsRig) testerBeforeReviewer() error {
	r.t.Helper()
	if got := string(r.d.state().Issues[r.key].Phase); got != string(phase.Testing) {
		return fmt.Errorf("%s stands in %s, want testing, where its tester works", r.key, got)
	}
	var entry int64
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(entry), 0) from phases where issue = $1 and role = 'reviewer'`,
		r.key).Scan(&entry); err != nil {
		return fmt.Errorf("read the entry of %s's reviewer: %w", r.key, err)
	}
	var reviewerStarts int64
	var tester string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(starts) filter (where place = 4), 0),
		coalesce(max(starts || ' ' || run) filter (where place = 3), '')
		from step_starts where issue = $1 and task = 'default' and kind = 'step' and place in (3, 4)`,
		r.key).Scan(&reviewerStarts, &tester); err != nil {
		return fmt.Errorf("read the starts of %s's tester and reviewer: %w", r.key, err)
	}
	wantTester := "1 " + string(record.RunOpen)
	if entry != 0 || reviewerStarts != 0 || tester != wantTester {
		return fmt.Errorf("%s's reviewer started at the implementer's pass, while its tester works: its phases row stands at entry %d, its step at place 4 counts %d starts, and the tester's step at place 3 reads %q; want no entry, no start at place 4, and an open run at place 3, %q",
			r.key, entry, reviewerStarts, tester, wantTester)
	}
	return nil
}

// newOldDefaultStepsRig is the store the release before leaves (storeBefore, every embedded
// migration but joinMigrations),
// seeded with an issue in testing and an issue in implementing, each on that release's default
// steps (seedInFlight, seedOldDefaultSteps), with this release's two migrations still pending.
func newOldDefaultStepsRig(t *testing.T) *oldDefaultStepsRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	st, dsn := storeBefore(t, joinMigrations...)
	proof.st, proof.cfg.PostgresDSN = st, dsn
	proof.cfg.Project = "OD" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 16
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &oldDefaultStepsRig{inFlightRig: &inFlightRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: startScratchDispatchOn(t, scratchDispatchOptions{}),
		github: newStepRecordsGitHub(t), claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}}}
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Old default steps"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	// Two titles of the in-flight run, each the title of the issue that run leaves in that phase,
	// which seedInFlight reads the issue's slot from.
	for place, stood := range []phase.Phase{phase.Testing, phase.Implementing} {
		title := inFlightTitles[slices.Index(phase.Order, stood)]
		status := workflow.PhaseStatus(stood)
		created, spec := r.approvedIssue(title)
		r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
		issue := &inFlightIssue{walkIssue: walkIssue{key: created.Key, title: title, number: int(number) + 1 + place},
			stands: stood, sessions: map[claim.Role]inFlightSession{}}
		r.issues = append(r.issues, issue.walkIssue)
		r.github.open("legion/"+issue.key, issue.number)
		r.seedInFlight(issue, stood, status, created, spec)
		r.seedOldDefaultSteps(issue)
		r.walks = append(r.walks, issue)
	}
	var migrated int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from schema_version where version in (20261203062644, 20261203095600)`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if migrated != 0 {
		t.Fatalf("fixture applied %d join migrations before daemon boot, want both pending", migrated)
	}
	r.boot()
	for _, issue := range r.walks {
		r.on(issue.key)
		for role := range issue.sessions {
			r.resume(issue, role)
		}
	}
	created, spec := r.approvedIssue("Later issue keeps serial steps")
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	r.later = walkIssue{key: created.Key, title: "Later issue keeps serial steps", number: int(number) + 3}
	r.issues = append(r.issues, r.later)
	r.on(r.later.key)
	r.github.open("legion/"+r.key, r.number)
	r.todoAgain()
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "artifactId": spec, "version": 1}, false)
	if status != http.StatusOK {
		t.Fatalf("register_gate of %s = %d %s, want 200", r.key, status, body)
	}
	r.waitPhase(phase.Planning)
	return r
}

// seedOldDefaultSteps writes, with plain SQL in the columns of the release before, what that
// release's first step stored for an issue seedInFlight left in implementing or in testing whose
// owner gave no plan: version 0 of the source default, its one task default running at the place
// of the step the issue stands in, on the issue's own branch, with that release's default steps,
// planner, implementer, tester, reviewer and acceptance:owner, each with the type of its role and
// its agent's name, none of them joined, since that release has no such mark; the step each phases
// row ran; the claims' plugin contract, the owner's plan's; and the run's row of run_retros, which
// that release's start of the run writes (record.Postgres.MarkRunStarted), on the line of the retro
// beside the merge (retro_beside_merge true), so the owner's sign-off starts the merger and the retro
// together (stepRecordsRig.accept).
func (r *inFlightRig) seedOldDefaultSteps(issue *inFlightIssue) {
	r.t.Helper()
	key := issue.key
	place := map[phase.Phase]int{phase.Implementing: 2, phase.Testing: 3}[issue.stands]
	if place == 0 {
		r.t.Fatalf("%s stands in %s, and the release before's default steps are seeded for an issue in implementing or in testing", key, issue.stands)
	}
	r.exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 0, 'default', '', '', now() - interval '4 hours')`, key)
	r.exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state, running_kind, position, pass, branch)
		values ($1, 1, 'default', 0, 'The project''s default steps.', true, 'running', 'step', $2, 0, $3)`, key, place, claim.IssueBranch(key))
	r.exec(`insert into plan_branches (issue, generation, branch, one_task) values ($1, 1, $2, true)`, key, claim.IssueBranch(key))
	r.exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
		($1, 1, 'default', 1, 'planner', 'planning', '', 'planner'),
		($1, 1, 'default', 2, 'implementer', 'implementation', '', 'implementer'),
		($1, 1, 'default', 3, 'tester', 'testing', '', 'tester'),
		($1, 1, 'default', 4, 'reviewer', 'review', '', 'reviewer'),
		($1, 1, 'default', 5, 'acceptance', 'review', 'owner', '')`, key)
	r.exec(`update phases set step_task = 'default', step_place = case role when 'implementer' then 2 else 3 end where issue = $1`, key)
	r.exec(`update claims set plugin_contract = $2 where issue = $1`, key, api.OwnerPlanContract)
	r.exec(`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge)
		values ($1, 1, $1, now() - interval '4 hours', true)`, key)
}
