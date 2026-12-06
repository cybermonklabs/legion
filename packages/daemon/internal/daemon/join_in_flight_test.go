// A run on the default steps of the release before keeps the tester before the reviewer. The
// store is the one that release leaves: every embedded migration but this release's two
// (joinMigrations), applied by hand, and two issues written in that schema's columns with plain
// SQL, each on that release's default steps `planner implementer tester reviewer
// acceptance:owner`. This release's two migrations then run on it, as a deploy runs them, and the
// whole daemon boots on it (stepRecordsRig's boot) over the real Dispatch of this package's tests.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// joinMigrations ends the name of each migration of the release that runs the tester and the
// reviewer together: the mark of a step that runs together and what a task keeps of the reports of
// such steps. They are found by their names rather than their numbers, and they are left out by
// name, not below a number: each stands below migrations the release before holds
// (20261204085751_cap_prompt among them), so the store of the release before is every other
// embedded migration (storeBefore).
var joinMigrations = []string{"_plan_step_together.up.sql", "_join_reports.up.sql"}

// oldDefaultStepsRig is the walk's rig on the store the release before leaves: the two issues
// that release left on its default steps (inFlightRig's walks, the first in testing and the second
// in implementing), and later, the issue the admission pass admits after the boot.
type oldDefaultStepsRig struct {
	*inFlightRig
	later walkIssue
}

// Each of two issues that the release before left on its default steps, one in testing and one in
// implementing, walks the tester, then the reviewer, then the owner's acceptance, as on that
// release, and reaches done: while its tester works, its reviewer has not started, and the
// tester's pass moves it to reviewing, where its reviewer starts. An issue the admission pass
// admits after the boot takes this release's default steps at its first step and runs the tester
// and the reviewer together: the implementer's pass starts both, and the issue stands in testing
// while both work. The control, every run, is that later issue under the check the two old runs
// pass: it must say the reviewer started at the implementer's pass.
//
// The fault it catches is a run of the release before walked on this release's default steps (its
// control: the stored steps of the two issues read as this release's default steps, under which
// the reviewer of the issue left in implementing starts at its implementer's pass).
func TestARunOnTheOldDefaultStepsKeepsTheTesterBeforeTheReviewer(t *testing.T) {
	t.Parallel()
	r := newOldDefaultStepsRig(t)
	tested, implemented := r.walks[0], r.walks[1]

	// The issue left in implementing: its implementer's pass starts its tester alone.
	r.on(implemented.key)
	r.implement()
	if err := r.testerBeforeReviewer(); err != nil {
		t.Fatal(err)
	}
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()

	// The issue left in testing: its tester goes on alone, and its pass starts its reviewer.
	r.on(tested.key)
	if err := r.testerBeforeReviewer(); err != nil {
		t.Fatal(err)
	}
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()

	// merge returns once the issue has left merging, into verifying or done, and an issue whose
	// close waits for nothing closes at the read of its checks after its merge, so each issue is
	// waited for until it stands in done, within the rig's bound (waitPhaseOf).
	keys := []string{tested.key, implemented.key}
	for _, key := range keys {
		r.waitPhaseOf(key, phase.Done)
	}
	var joined int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from plan_steps where issue = any($1) and together`, keys).Scan(&joined); err != nil {
		t.Fatal(err)
	}
	if joined != 0 {
		t.Fatalf("%d steps of the runs the release before left read as run together at done, want none: each keeps the steps it stored", joined)
	}

	// The issue admitted after the boot: its implementer's pass starts its tester and its reviewer
	// together, and the same check must say so.
	r.on(r.later.key)
	r.plan()
	r.implement()
	r.awaitLaunch(r.token(claim.RoleTester))
	r.awaitLaunch(r.token(claim.RoleReviewer))
	err := r.testerBeforeReviewer()
	if want := "started at the implementer's pass"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("control: the check of %s, admitted after the boot, says %v, want it to say its reviewer %s", r.later.key, err, want)
	}
	t.Logf("control: %v", err)
	if got := string(r.d.state().Issues[r.later.key].Phase); got != string(phase.Testing) {
		t.Fatalf("%s stands in %s while its tester and its reviewer work, want testing, the phase of the first of the two", r.later.key, got)
	}
	if tester := r.phaseOf(claim.RoleTester); tester.Completed() || tester.Entry == 0 {
		t.Fatalf("%s's tester row = entry %d, completed %v, want a tester at work while its reviewer works", r.later.key, tester.Entry, tester.Completed())
	}
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()
}

// testerBeforeReviewer says whether the walk's issue, standing in testing with its tester at work,
// keeps its tester before its reviewer: its reviewer's phases row stands at no entry and the
// daemon has launched no reviewer for it. The error names the entry and the launch of a reviewer
// that started at the implementer's pass.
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
	launched := ""
	for _, launch := range r.launchesOf(r.key) {
		if launch.Spec.Role == claim.RoleReviewer {
			launched = launch.Method
			break
		}
	}
	if entry != 0 || launched != "" {
		return fmt.Errorf("%s's reviewer started at the implementer's pass, while its tester works: its phases row stands at entry %d and the daemon's launch of it is %q; want no entry and no launch before the tester's pass",
			r.key, entry, launched)
	}
	return nil
}

// newOldDefaultStepsRig is the store the release before leaves (storeBefore, every embedded
// migration but joinMigrations),
// seeded with an issue in testing and an issue in implementing, each on that release's default
// steps (seedInFlight, seedOldDefaultSteps), migrated to this release's schema, and then seeded
// with a third issue at admitted with no plan rows, which the admission pass admits after the boot
// (stepRecordsRig.seed). The daemon is booted on it at the real Dispatch of this package's tests,
// the recorded claims of the two issues are resumed in their sessions, and the third issue's
// architect is met at the boot's relaunch.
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
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store the release before left to this release's schema: %v", err)
	}
	created, spec := r.approvedIssue("Later issue joins steps")
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &created)
	r.later = walkIssue{key: created.Key, title: "Later issue joins steps", number: int(number) + 3}
	r.issues = append(r.issues, r.later)
	r.on(r.later.key)
	r.github.open("legion/"+r.key, r.number)
	r.seed(created.Rank, created.LastSeq, spec)
	r.boot()
	for _, issue := range r.walks {
		r.on(issue.key)
		for role := range issue.sessions {
			r.resume(issue, role)
		}
	}
	r.on(r.later.key)
	r.worker(claim.RoleArchitect)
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
