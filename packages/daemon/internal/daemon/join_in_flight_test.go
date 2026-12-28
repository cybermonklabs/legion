package daemon

import (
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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var joinMigrations = []string{"_plan_step_together.up.sql", "_join_reports.up.sql", "_task_attestations.up.sql",
	"_submitted_reviews.up.sql", "_phase_handoff_report.up.sql", "_no_round_count.up.sql",
	"_attestation_block_identity.up.sql"}

type oldDefaultStepsRig struct {
	*inFlightRig
}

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

	client := typedPlanDispatchClient(t, r.cfg)
	tested, implemented := r.walks[0], r.walks[1]
	for _, issue := range []*inFlightIssue{implemented, tested} {
		r.on(issue.key)
		if issue.stands == phase.Implementing {
			implementer := r.claims[r.tokenOf(issue.key, claim.RoleImplementer)]
			if implementer == nil {
				t.Fatalf("the boot resumed no stored implementer of %s", issue.key)
			}
			r.reportTask(client, implementer, report.Facts{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
			r.noTaskClaimReplaced(issue.key)
		}
		if err := r.testerBeforeReviewer(); err != nil {
			t.Fatalf("stored serial walk: %v", err)
		}
		r.reportTask(client, r.taskWorker(claim.RoleTester), report.Facts{Summary: "every criterion holds", Verdict: "pass", Commit: stepRecordsHead}, phase.Reviewing)
		r.noTaskClaimReplaced(issue.key)
		reviewer := r.taskWorker(claim.RoleReviewer)
		reviewer.take()
		if err := r.reviewerAfterTester(); err != nil {
			t.Fatalf("stored serial walk: %v", err)
		}
	}

	keys := []string{tested.key, implemented.key}
	var joined int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from retained_roles where issue = any($1) and together`, keys).Scan(&joined); err != nil {
		t.Fatal(err)
	}
	if joined != 0 {
		t.Fatalf("%d steps of the serial runs read as joined while their reviewers work, want none", joined)
	}
}

// reportTask takes the task launch's prompt on c and finishes it through the run report the task workflow
// accepts (spec R20: the stored run's agent finishes under its original attempt).
func (r *oldDefaultStepsRig) reportTask(client *dispatch.HTTPClient, c *stepClaimant, facts report.Facts, next phase.Phase) {
	t := r.t
	t.Helper()
	prompt := c.take()
	_, body, ok := strings.Cut(prompt.Message, "\n\nTask report identity: ")
	if !ok {
		t.Fatalf("%s was prompted %q, want a task launch brief that names its report identity", c.token, prompt.Message)
	}
	var identity reportTaskIdentity
	if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.Launch == 0 || identity.BindingID == "" {
		t.Fatalf("%s's task prompt names the report identity %+v (%v), want a run, a launch and a binding", c.token, identity, err)
	}
	receipt, err := client.SubmitRunReport(t.Context(), c.issue, identity.Run, report.Submission{
		Launch: identity.Launch, BindingID: identity.BindingID, Session: c.session, Facts: facts,
	})
	if err != nil || !receipt.ForLaunch(c.issue, identity.Run, identity.Launch, c.session) || receipt.Commit != facts.Commit {
		t.Fatalf("the %s's report of %s = %+v, %v; want the receipt of run %s, launch %d, session %s at %s",
			c.role, c.issue, receipt, err, identity.Run, identity.Launch, c.session, facts.Commit)
	}
	c.endTurn()
	r.waitPhaseOf(c.issue, next)
}

// taskWorker is the stored claimant of role on the current issue, or the claim the task workflow launched for it.
func (r *oldDefaultStepsRig) taskWorker(role claim.Role) *stepClaimant {
	t := r.t
	t.Helper()
	if c, ok := r.claims[r.tokenOf(r.key, role)]; ok {
		return c
	}
	var token string
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "a claim of the "+string(role)+" of "+r.key, func() bool {
		return r.st.Pool().QueryRow(context.Background(), `select token from claims where issue = $1 and role = $2
			order by generation desc limit 1`, r.key, string(role)).Scan(&token) == nil
	})
	if c, ok := r.claims[claim.Token(token)]; ok {
		return c
	}
	return r.launched(claim.Token(token), r.key, role, false)
}

// noTaskClaimReplaced fails when the task workflow gave a stored step a claim of its own in place of the
// stored agent (spec R20, R69).
func (r *oldDefaultStepsRig) noTaskClaimReplaced(issue string) {
	r.t.Helper()
	var replaced []string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(array_agg(token order by token), '{}') from claims
		where issue = $1 and role in ('implementer', 'tester') and token like '%-task-%'`, issue).Scan(&replaced); err != nil {
		r.t.Fatalf("read the task claims of %s: %v", issue, err)
	}
	if len(replaced) != 0 {
		r.t.Fatalf("the task workflow gave %s's stored steps the claims %v, want the stored implementer and tester to keep their runs", issue, replaced)
	}
}

func (r *stepRecordsRig) reviewerAfterTester() error {
	r.t.Helper()
	var reviewerStarts int64
	var tester string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(starts) filter (where place = 4), 0),
		coalesce(max(starts || ' ' || run) filter (where place = 3), '')
		from retained_runs where issue = $1 and task = 'default' and kind = 'step' and place in (3, 4)`,
		r.key).Scan(&reviewerStarts, &tester); err != nil {
		return fmt.Errorf("read the starts of %s's tester and reviewer: %w", r.key, err)
	}
	if reviewerStarts == 0 || strings.HasSuffix(tester, " "+string(record.RunOpen)) {
		return fmt.Errorf("%s's reviewer took its task while the tester's step reads %q with %d starts at place 4; want the tester's run closed and a start at place 4",
			r.key, tester, reviewerStarts)
	}
	return nil
}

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
		from retained_runs where issue = $1 and task = 'default' and kind = 'step' and place in (3, 4)`,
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

func newOldDefaultStepsRig(t *testing.T) *oldDefaultStepsRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	st, dsn := storeBefore(t, slices.Concat(joinMigrations, namesWithheldWithTheFence(t), migrationsFrom(t, "_daemon_task_writes_removed.up.sql"))...)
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
	return r
}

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
	// The release before started each step before the one the issue stands at and ended it, and kept the run
	// row of each such start, as legacy_boot_seed_test.go's seedLegacyBootIssue keeps them: the planner's, and
	// in testing the implementer's at the head its phase row hands off.
	steps := []legacyStepRun{{
		Step:  record.PlanStep{Issue: key, Generation: 1, Task: "default", Position: 1, Role: "planner", Type: "planning", Agent: "planner"},
		Claim: r.tokenOf(key, claim.RolePlanner), Starts: 1, Entry: record.RunEntry{Entry: 1},
		StartedAt: time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Microsecond), Mark: record.RunEnded,
	}}
	if place == 3 {
		steps = append(steps, legacyStepRun{
			Step:  record.PlanStep{Issue: key, Generation: 1, Task: "default", Position: 2, Role: "implementer", Type: "implementation", Agent: "implementer"},
			Claim: r.tokenOf(key, claim.RoleImplementer), Starts: 1, Entry: record.RunEntry{Entry: 1},
			StartedAt: time.Now().UTC().Add(-150 * time.Minute).Truncate(time.Microsecond), Mark: record.RunEnded, EndCommit: stepRecordsHead,
		})
	}
	version := record.PlanVersion{Issue: key, Generation: 1, Source: record.PlanSourceDefault}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, run := range steps {
			if err := putLegacyStepRun(ctx, tx, version, claim.IssueBranch(key), run); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("write the ended runs of %s in the columns of the release before: %v", key, err)
	}
	r.exec(`update phases set step_task = 'default', step_place = case role when 'implementer' then 2 else 3 end where issue = $1`, key)
	r.exec(`update claims set plugin_contract = $2 where issue = $1`, key, api.OwnerPlanContract)
	// The release before launched each stored agent on the rig's role profile, so the boot's relaunch on that
	// profile keeps the agent's run (spec R20) instead of splitting it at a profile switch.
	r.exec(`insert into claim_launches (claim, generation, role_profile) select token, 1, $2 from claims where issue = $1`,
		key, runtime.RebuiltRoleProfile)
	r.exec(`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge)
		values ($1, 1, $1, now() - interval '4 hours', true)`, key)
}
