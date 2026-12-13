// Whole-daemon walks through real PostgreSQL, NATS and Dispatch, with fake GitHub and runtime.
// These tests prove claim and session identity, not real pod slots or model conversations.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func newAgentsRig(t *testing.T) *ownerStepsRig {
	t.Helper()
	return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
}

func (c *stepClaimant) takeTask() string {
	c.r.t.Helper()
	prompt := c.receive()
	c.answer()
	c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	c.waitState(supervise.StateWorking)
	return prompt.Message
}

var implementCompletion = api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}

func (r *stepRecordsRig) reviewReported(state string, next phase.Phase) {
	r.t.Helper()
	c := r.worker(claim.RoleReviewer)
	c.take()
	req := api.HandoffCompleteRequest{Summary: "reviewed", Commit: stepRecordsHead}
	req.HandoffID, req.HandoffVersion = r.writeHandoff(c.session, "review")
	if status, body := r.complete(c, req); status != http.StatusOK {
		r.t.Fatalf("reviewer's completion = %d %s, want 200", status, body)
	}
	c.endTurn()
	r.publishReview(r.number, state)
	r.waitPhase(next)
}

type stepRun struct{ step, attempt int }

func (r *stepRecordsRig) runsRecorded(runs []stepRun) []stepRecordRead {
	r.t.Helper()
	records := make([]stepRecordRead, len(runs))
	r.waitSteps("the records of the walk's runs", func(read stepRecordsRead) error {
		for i, run := range runs {
			if records[i] = read.find("step", run.step, run.attempt); records[i].EndedAt == nil {
				return fmt.Errorf("run %d of step %d has no ended record", run.attempt, run.step)
			}
		}
		return nil
	})
	return records
}

var (
	roleTwicePlan        = []string{"implementer:a", "reviewer", "implementer:a"}
	roleTwiceUnkeyedPlan = []string{"implementer:a", "reviewer", "implementer"}
	roleTwiceKeyBPlan    = []string{"implementer:a", "reviewer:b", "implementer:b"}
	roleTwiceRuns        = []stepRun{{1, 1}, {2, 1}, {1, 2}, {2, 2}, {3, 1}}
	secondAgentPlan      = []string{"implementer", "reviewer", "implementer"}
)

const secondAgent claim.Agent = "implementer-2"

// roleTwiceThirdHead is the head step 3 of the role-twice walk pushes, another than steps 1 and
// 2's stepRecordsHead, so the review of step 2 read work that step 3's implementation supersedes.
const roleTwiceThirdHead = "7c0ffee1a2b3c4d5e6f708192a3b4c5d6e7f8091"

// The failed review returns to step 1; after approval step 3 runs in the same session. Step 3
// pushes another head than the one step 2 reviewed (roleTwiceThirdHead), and the task reaches its
// merge at that head with no second run of step 2: the review of work that a later implementation
// step supersedes holds no merge (workflow's attesterCovered).
func (r *ownerStepsRig) walkRoleTwice() []stepRecordRead {
	t := r.t
	t.Helper()
	r.givePlan(ownerStepsTaskText, roleTwicePlan...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("CHANGES_REQUESTED", phase.Implementing)
	if task := implementer.takeTask(); !strings.Contains(task, " Step 1 of 3: implementer:a.") {
		t.Fatalf("task after failed review = %q, want step 1", task)
	}
	r.finish(implementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("APPROVED", phase.Implementing)
	third := implementer.takeTask()
	for _, says := range []string{" Step 3 of 3: implementer:a.", " Step 1 (implementer:a) reported: implement version 2.", " Step 2 (reviewer) reported: review version 2."} {
		if !strings.Contains(third, says) {
			t.Fatalf("step 3's task = %q, want %q", third, says)
		}
	}
	r.github.pushTo(r.number, roleTwiceThirdHead)
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: roleTwiceThirdHead}, r.lastStepInto())
	r.retro()
	r.mergeAt(roleTwiceThirdHead)
	if launches := launchesOf(r.rt, implementer.token); len(launches) != 1 {
		t.Fatalf("%s launched %d times, want once across both steps and the return", implementer.token, len(launches))
	}
	return r.runsRecorded(roleTwiceRuns)
}

func roleTwiceHolds(r *ownerStepsRig, records []stepRecordRead) error {
	implementer, reviewer := r.token(claim.RoleImplementer), r.token(claim.RoleReviewer)
	session := records[0].Session
	for i, run := range roleTwiceRuns {
		got := records[i]
		switch {
		case run.step != 2 && (got.Agent != string(implementer) || got.Session != session):
			return fmt.Errorf("run %d of step %d names %q in %q, want %s in %q", run.attempt, run.step, got.Agent, got.Session, implementer, session)
		case run.step == 2 && (got.Agent != string(reviewer) || got.Session == session):
			return fmt.Errorf("run %d of step 2 names %q in %q, want %s in another session than %q", run.attempt, got.Agent, got.Session, reviewer, session)
		}
	}
	return nil
}

func TestARoleTwoTimesInATask(t *testing.T) {
	t.Parallel()
	t.Run("one key at steps 1 and 3, through a failed review", func(t *testing.T) {
		r := newAgentsRig(t)
		if err := roleTwiceHolds(r, r.walkRoleTwice()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("control: the key taken off step 3", func(t *testing.T) {
		r := newAgentsRig(t)
		if err := secondAgentHolds(r, r.walkSecondAgent(roleTwiceUnkeyedPlan)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("control: key b across the reviewer's and the implementer's steps", func(t *testing.T) {
		r := newAgentsRig(t)
		if err := keyBHolds(r, r.walkKeyB()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestASecondAgentOfOneRoleRunsInASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	if err := secondAgentHolds(r, r.walkSecondAgent(secondAgentPlan)); err != nil {
		t.Fatal(err)
	}
}

func (r *ownerStepsRig) walkSecondAgent(steps []string) []stepRecordRead {
	t := r.t
	t.Helper()
	r.givePlan(ownerStepsTaskText, steps...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.reviewReported("APPROVED", phase.Implementing)
	second := r.claimantOf(r.key, secondAgent, claim.RoleImplementer)
	launches := launchesOf(r.rt, second.token)
	if len(launches) != 1 {
		t.Fatalf("%s launched %d times, want once", second.token, len(launches))
	}
	if spec := launches[0].Spec; spec.Role != claim.RoleImplementer || spec.ResumeSessionFile != "" {
		t.Fatalf("%s launched as %s resuming %q, want implementer resuming none", second.token, spec.Role, spec.ResumeSessionFile)
	}
	third := second.takeTask()
	for _, says := range []string{" Step 3 of 3: " + steps[2] + ".", " Step 1 (" + steps[0] + ") reported: implement version 1.", " Step 2 (" + steps[1] + ") reported: review version 1."} {
		if !strings.Contains(third, says) {
			t.Fatalf("step 3 task = %q, want %q", third, says)
		}
	}
	r.finish(second, "implement", implementCompletion, r.lastStepInto())
	second.take()
	rating := stepRecordsRating
	r.finish(second, "", r.retroCompletion(&rating), phase.Merging)
	r.merge()
	for _, c := range []*stepClaimant{implementer, second} {
		if launches := launchesOf(r.rt, c.token); len(launches) != 1 {
			t.Fatalf("%s launched %d times, want once", c.token, len(launches))
		}
	}
	return r.runsRecorded([]stepRun{{1, 1}, {2, 1}, {3, 1}})
}

func secondAgentHolds(r *ownerStepsRig, records []stepRecordRead) error {
	second, err := claim.AgentToken(r.project, r.key, secondAgent)
	if err != nil {
		return err
	}
	want := []claim.Token{r.token(claim.RoleImplementer), r.token(claim.RoleReviewer), second}
	for place, got := range records {
		if got.Agent != string(want[place]) {
			return fmt.Errorf("step %d names %q, want %s", place+1, got.Agent, want[place])
		}
		for earlier := range place {
			if got.Session == records[earlier].Session {
				return fmt.Errorf("steps %d and %d name one session %q", earlier+1, place+1, got.Session)
			}
		}
	}
	return nil
}

var (
	oneKeyPlan        = []string{"implementer:a", "tester:a", "reviewer"}
	oneKeyControlPlan = []string{"implementer:a", "tester", "reviewer"}
)

// Assert the actual relaunch, not just the stored records. The pane then registers on that
// same session as the real plugin would; no real model conversation runs in this proof.
func (r *ownerStepsRig) relaunchedAs(c *stepClaimant, before int, role claim.Role) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the relaunch of "+string(c.token)+" as "+string(role), func() bool {
		return launchesOfToken(r.rt, c.token) > before
	})
	launch := lastLaunch(r.t, r.rt, c.token)
	if launch.Claim != c.token || launch.Role != role || launch.ResumeSessionFile != sessionFile(c.session) || launch.ResumeSessionID != c.session {
		r.t.Fatalf("relaunched %+v, want %s as %s resuming %s at %s", launch, c.token, role, c.session, sessionFile(c.session))
	}
	c.mu.Lock()
	c.role = role
	c.mu.Unlock()
	c.attach(launch)
}

func TestOneKeyIsOneSessionAcrossTwoRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		keyed bool
	}{
		{"one key across the implementer's and the tester's steps", oneKeyPlan, true},
		{"control: the key taken off step 2", oneKeyControlPlan, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAgentsRig(t)
			if err := oneKeyHolds(r, r.walkOneKey(tc.steps, tc.keyed), tc.keyed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (r *ownerStepsRig) walkOneKey(steps []string, keyed bool) []stepRecordRead {
	r.t.Helper()
	r.givePlan(ownerStepsTaskText, steps...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	launched := launchesOfToken(r.rt, implementer.token)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Testing)
	tester := implementer
	if keyed {
		r.relaunchedAs(implementer, launched, claim.RoleTester)
		launched++
	} else {
		tester = r.worker(claim.RoleTester)
		if got := launchesOfToken(r.rt, implementer.token); got != 1 || got != launched {
			r.t.Fatalf("the implementer launched %d times, want once: step 2 is another agent's", got)
		}
	}
	if task := tester.takeTask(); !strings.Contains(task, "Step 1 ("+steps[0]+") reported:") {
		r.t.Fatalf("tester's task %q does not name step 1 (%s)'s report", task, steps[0])
	}
	r.finish(tester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.review("APPROVED", r.lastStepInto())
	if keyed {
		r.relaunchedAs(implementer, launched, claim.RoleImplementer)
	}
	r.retro()
	r.merge()
	return r.runsRecorded([]stepRun{{1, 1}, {2, 1}, {3, 1}})
}

func oneKeyHolds(r *ownerStepsRig, steps []stepRecordRead, keyed bool) error {
	implementer, tester, reviewer := r.token(claim.RoleImplementer), r.token(claim.RoleTester), r.token(claim.RoleReviewer)
	if steps[0].Agent != string(implementer) || steps[0].Session == "" {
		return fmt.Errorf("step 1 names %q in %q, want %s with its session", steps[0].Agent, steps[0].Session, implementer)
	}
	if steps[2].Agent != string(reviewer) || steps[2].Session == "" || steps[2].Session == steps[0].Session {
		return fmt.Errorf("step 3 names %q in %q, want %s in another session", steps[2].Agent, steps[2].Session, reviewer)
	}
	sameAgent, sameSession := steps[1].Agent == steps[0].Agent, steps[1].Session == steps[0].Session
	if keyed && (!sameAgent || !sameSession) {
		return fmt.Errorf("steps 1 and 2 name %q/%q in %q/%q, want one claim and session", steps[0].Agent, steps[1].Agent, steps[0].Session, steps[1].Session)
	}
	if !keyed && (steps[1].Agent != string(tester) || sameSession || steps[1].Session == "") {
		return fmt.Errorf("step 2 names %q in %q, want %s in another session", steps[1].Agent, steps[1].Session, tester)
	}
	return nil
}

func (r *ownerStepsRig) walkKeyB() []stepRecordRead {
	r.t.Helper()
	r.givePlan(ownerStepsTaskText, roleTwiceKeyBPlan...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	reviewer := r.worker(claim.RoleReviewer)
	launched := launchesOfToken(r.rt, reviewer.token)
	r.reviewReported("APPROVED", phase.Implementing)
	r.relaunchedAs(reviewer, launched, claim.RoleImplementer)
	third := reviewer.takeTask()
	for _, says := range []string{" Step 3 of 3: implementer:b.", " Step 1 (implementer:a) reported: implement version 1.",
		" Step 2 (reviewer:b) reported: review version 1."} {
		if !strings.Contains(third, says) {
			r.t.Fatalf("step 3's task = %q, want %q", third, says)
		}
	}
	// Like walkRoleTwice, the later implementation supersedes the head step 2 reviewed.
	r.github.pushTo(r.number, roleTwiceThirdHead)
	r.finish(reviewer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: roleTwiceThirdHead}, r.lastStepInto())
	reviewer.take()
	rating := stepRecordsRating
	r.finish(reviewer, "", r.retroCompletion(&rating), phase.Merging)
	r.mergeAt(roleTwiceThirdHead)
	if got := launchesOfToken(r.rt, implementer.token); got != 1 {
		r.t.Fatalf("step 1's implementer launched %d times, want once: step 3 is key b's", got)
	}
	return r.runsRecorded([]stepRun{{1, 1}, {2, 1}, {3, 1}})
}

func keyBHolds(r *ownerStepsRig, records []stepRecordRead) error {
	implementer, reviewer := r.token(claim.RoleImplementer), r.token(claim.RoleReviewer)
	switch {
	case records[0].Agent != string(implementer) || records[0].Session == "":
		return fmt.Errorf("step 1 names %q in %q, want %s with its session", records[0].Agent, records[0].Session, implementer)
	case records[1].Agent != string(reviewer) || records[1].Session == "" || records[1].Session == records[0].Session:
		return fmt.Errorf("step 2 names %q in %q, want %s in another session", records[1].Agent, records[1].Session, reviewer)
	case records[2].Agent != records[1].Agent || records[2].Session != records[1].Session:
		return fmt.Errorf("step 3 names %q in %q, want step 2's %q in %q", records[2].Agent, records[2].Session, records[1].Agent, records[1].Session)
	}
	return nil
}

// A return raises that role's entry, not a counter shared between roles. The run's stored claim
// and the launch's resumed session remain the key's across each change of role.
func TestAKeyedAgentReturnsToItsFirstStepInItsSession(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	r.givePlan(ownerStepsTaskText, oneKeyPlan...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	agent := r.worker(claim.RoleImplementer)
	first := r.latestStepRun(1)
	launched := launchesOfToken(r.rt, agent.token)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	launched++
	agent.take()
	tested := r.latestStepRun(2)
	if tested.Claim != agent.token {
		t.Fatalf("tester's run = %+v, want %s", tested, agent.token)
	}
	r.finish(agent, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	reviewer := r.worker(claim.RoleReviewer)
	r.review("CHANGES_REQUESTED", phase.Implementing)
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	launched++
	agent.take()
	if now := r.latestStepRun(1); now.Claim != agent.token || now.Entry.Entry <= first.Entry.Entry || now.Ref == first.Ref {
		t.Fatalf("returned run = %+v, want the same claim and a newer implementer entry than %+v", now, first)
	}
	if now := r.latestStepRun(3); now.Claim != reviewer.token {
		t.Fatalf("reviewer's run names %s, want %s", now.Claim, reviewer.token)
	}
	r.finish(agent, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	launched++
	agent.take()
	if now := r.latestStepRun(2); now.Claim != agent.token || now.Entry.Entry <= tested.Entry.Entry || now.Ref == tested.Ref {
		t.Fatalf("returned tester run = %+v, want a newer tester entry than %+v on the same claim", now, tested)
	}
	r.finish(agent, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.review("APPROVED", r.lastStepInto())
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	r.retro()
	r.merge()
}

func (r *stepRecordsRig) latestStepRun(position int) record.Run {
	r.t.Helper()
	var run record.Run
	err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.records.LatestRun(ctx, tx, r.key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: position})
		if err == nil && !found {
			return fmt.Errorf("step %d has no stored run", position)
		}
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return run
}

func TestAnIssueThatRanUnderTheReleaseBeforeKeepsItsClaims(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	r.givePlan(ownerStepsTaskText, "implementer", "reviewer")
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.worker(claim.RoleReviewer)
	r.restartWith(func() {
		r.exec(wayBackOf(t, "_claim_role_change.up.sql"))
		var present bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from information_schema.columns where table_name = 'claims' and column_name = 'role_change')`).Scan(&present); err != nil || present {
			t.Fatalf("claims.role_change after the way back = %t, %v; want absent", present, err)
		}
	})
	r.review("APPROVED", r.lastStepInto())
	r.retro()
	r.merge()
	r.holdsClaimsOf(claim.RoleArchitect, claim.RoleImplementer, claim.RoleMerger, claim.RoleReviewer)
}

// The newer ways back restore the phases rows the release before held. The session-agent and
// phases-key rollbacks preserve every one of those rows, and the upgrade recreates the runs on
// their original claims. A return creates a new run on the key's same claim.
func TestAnIssueThatRanBeforeTheStepKeyKeepsItsRows(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	r.givePlan(ownerStepsTaskText, oneKeyPlan...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	agent := r.worker(claim.RoleImplementer)
	launched := launchesOfToken(r.rt, agent.token)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	agent.takeTask()
	r.finish(agent, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.worker(claim.RoleReviewer)
	kept := r.latestStepRun(1)
	var left []string
	if row := r.phaseOf(claim.RoleImplementer); row.LastHandoff == "" {
		t.Fatal("the implementer's row names no handoff record before the rollback")
	}
	r.restartWith(func() {
		r.rollBackBeforeClaimSessionAgent()
		left = r.stepRowsNow()
		r.rollBackClaimSessionAgent()
		r.rollBackStepKey()
		if key := r.phasesKey(); key != "issue, role" {
			t.Fatalf("phases key after rollback = (%s), want (issue, role)", key)
		}
		if rows := r.stepRowsNow(); !slices.Equal(rows, left) {
			t.Fatalf("rollback changed the role rows from %q to %q", left, rows)
		}
	})
	if key := r.phasesKey(); key != "issue, role, step_task, step_place" {
		t.Fatalf("phases key after upgrade = (%s), want the step key", key)
	}
	if rows := r.stepRowsNow(); !slices.Equal(rows, left) {
		t.Fatalf("upgrade changed the role rows from %q to %q", left, rows)
	}
	if run := r.latestStepRun(1); run.Ref != kept.Ref || run.Claim != kept.Claim || run.Entry.Entry != kept.Entry.Entry {
		t.Fatalf("upgrade changed the implementer's stored run from %+v to %+v", kept, run)
	}
	launched = launchesOfToken(r.rt, agent.token)
	r.review("CHANGES_REQUESTED", phase.Implementing)
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	launched++
	agent.takeTask()
	if run := r.latestStepRun(1); run.Claim != kept.Claim || run.Entry.Entry <= kept.Entry.Entry || run.Ref == kept.Ref {
		t.Fatalf("returned run = %+v, want a new entry on the original claim from %+v", run, kept)
	}
	r.finish(agent, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	launched++
	if task := agent.takeTask(); !strings.Contains(task, " Step 1 (implementer:a) reported: implement version 2.") {
		t.Fatalf("tester's returned task = %q, want step 1's new report", task)
	}
	r.finish(agent, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.review("APPROVED", r.lastStepInto())
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	r.retro()
	r.merge()
	r.holdsClaimsOf(claim.RoleArchitect, claim.RoleImplementer, claim.RoleMerger, claim.RoleReviewer)
}

func (r *stepRecordsRig) stepRowsNow() []string {
	r.t.Helper()
	return r.storeRows(fmt.Sprintf(`select to_jsonb(p)::text from phases p where issue = '%s' order by role, step_task, step_place`, r.key))
}

func (r *stepRecordsRig) phasesKey() string {
	r.t.Helper()
	var key string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(string_agg(a.attname, ', ' order by k.n), '') from pg_index i
		cross join lateral unnest(i.indkey) with ordinality k(attnum, n)
		join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
		where i.indrelid = 'phases'::regclass and i.indisprimary`).Scan(&key); err != nil {
		r.t.Fatal(err)
	}
	return key
}

func (r *stepRecordsRig) holdsClaimsOf(roles ...claim.Role) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), "select token from claims where issue = $1 order by token", r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	var want []string
	for _, role := range roles {
		want = append(want, string(r.token(role)))
	}
	slices.Sort(want)
	if !slices.Equal(tokens, want) {
		r.t.Fatalf("claims = %v, want %v", tokens, want)
	}
}

type launcherWaitRuntime struct {
	*fake.Runtime
	launcherWaits *atomic.Bool
}

const launcherPod = "pod-1"

func (launcherWaitRuntime) PodLacks(string, claim.Agent, claim.Role) (string, runtime.PodLack) {
	return "", runtime.PodLack{}
}

func (r launcherWaitRuntime) SlotWaitsForCredential(string, claim.Agent) (string, bool, error) {
	if r.launcherWaits.Load() {
		return "", true, nil
	}
	return launcherPod, false, nil
}

var _ runtime.IssuePodRoles = launcherWaitRuntime{}

func newCredentialAgentsRig(t *testing.T, project config.Project) (*ownerStepsRig, *atomic.Bool) {
	t.Helper()
	waits := &atomic.Bool{}
	waits.Store(true)
	r := seededOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, project, newStepRecordsGitHub(t))
	r.wrapRuntime = func(rt *fake.Runtime) runtime.Runtime {
		return launcherWaitRuntime{Runtime: rt, launcherWaits: waits}
	}
	r.boot()
	r.registerArchitects()
	return r, waits
}

func (r *ownerStepsRig) walkThreeRoles() (*stepClaimant, int) {
	r.t.Helper()
	r.givePlan(ownerStepsTaskText, "implementer:a", "tester:a", "reviewer:a")
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	agent := r.worker(claim.RoleImplementer)
	launched := launchesOfToken(r.rt, agent.token)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	launched++
	agent.take()
	r.finish(agent, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.relaunchedAs(agent, launched, claim.RoleReviewer)
	agent.take()
	agent.endTurn()
	return agent, launched + 1
}

func TestAKeyedAgentTakesTheChecksRoleForItsLook(t *testing.T) {
	t.Parallel()
	r, waits := newCredentialAgentsRig(t, config.Project{ProductionCheck: claim.RoleTester})
	agent, launched := r.walkThreeRoles()
	r.approve(agent, r.number)
	r.waitPhase(r.lastStepInto())
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	launched++
	r.retro()
	waits.Store(false)
	r.merge()
	r.credentialStartWaits(agent, launched, claim.RoleImplementer, claim.RoleTester, "payload->>'checkLook' = '1'")
	waits.Store(true)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	opened, lookID := r.lookOpens(agent)
	if owed := r.owed(agent); !owed.Owes || owed.Work != "the production check of "+r.key {
		t.Fatalf("owed at the look = %+v", owed)
	}
	r.reportLook(agent, opened, lookID)
}

func TestAKeyedAgentTakesTheRetrosRoleForTheRetroAfterTheClose(t *testing.T) {
	t.Parallel()
	r, waits := newCredentialAgentsRig(t, config.Project{})
	agent, launched := r.walkThreeRoles()
	var started bool
	if err := r.st.Pool().QueryRow(context.Background(), "select retro_started_at is not null from run_retros where issue = $1 order by generation desc limit 1", r.key).Scan(&started); err != nil || started {
		t.Fatalf("retro started before close = %t, %v", started, err)
	}
	waits.Store(false)
	r.personMoves("done", "issue.closed")
	r.credentialStartWaits(agent, launched, claim.RoleReviewer, claim.RoleImplementer, "payload ? 'retroRun'")
	waits.Store(true)
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	if task := agent.takeTask(); !strings.Contains(task, "This issue is closed: the retro moves it nowhere") {
		t.Fatalf("retro task after close = %q", task)
	}
	if owed := r.owed(agent); !owed.Owes || owed.Work != "the retro after the close of "+r.key {
		t.Fatalf("owed after close = %+v", owed)
	}
	score, reason := 4, "The plan fit the work."
	if status, body := r.complete(agent, api.HandoffCompleteRequest{Summary: "retro written", PlanRating: &score, PlanReason: &reason}); status != http.StatusOK {
		t.Fatalf("report retro = %d %s", status, body)
	}
	agent.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the ended retro after close", func() bool {
		var outcome, endedBy string
		if err := r.st.Pool().QueryRow(context.Background(), "select outcome, ended_by from run_retros where issue = $1 and opened_at is not null order by generation desc limit 1", r.key).Scan(&outcome, &endedBy); err != nil {
			t.Fatal(err)
		}
		return outcome == "passed" && endedBy == "report"
	})
}

func (r *ownerStepsRig) credentialStartWaits(c *stepClaimant, launched int, held, next claim.Role, predicate string) {
	r.t.Helper()
	want := string(next) + " of " + r.key + ", in the pod " + launcherPod + " built before " + launchersWaitedForCredential
	var last string
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the start to wait for its credential", func() bool {
		if got := launchesOfToken(r.rt, c.token); got > launched {
			r.t.Fatalf("%s launched before its credential wait; last error %q", c.token, last)
		}
		if err := r.st.Pool().QueryRow(context.Background(), `select coalesce((select last_error from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and `+predicate+` limit 1), '')`, r.key).Scan(&last); err != nil {
			r.t.Fatal(err)
		}
		return strings.HasPrefix(last, pods.StartWaitsForPodPrefix) && strings.Contains(last, want)
	})
	if got := r.d.claim(c.token).Role; got != held {
		r.t.Fatalf("claim role while start waits = %s, want %s", got, held)
	}
}

func (r *ownerStepsRig) owed(c *stepClaimant) api.OwedResponse {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret}, false)
	if status != http.StatusOK {
		r.t.Fatalf("read owed = %d %s", status, body)
	}
	var owed api.OwedResponse
	if err := json.Unmarshal(body, &owed); err != nil {
		r.t.Fatal(err)
	}
	return owed
}
