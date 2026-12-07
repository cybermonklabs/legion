// Whole-daemon proofs of one key across roles, over real PostgreSQL, NATS and Dispatch.
// GitHub and the runtime are fakes. The driver plays the panes, so these tests prove the launch's
// claim, role and resume identity, not that a real agent preserves its conversation context.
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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func newAgentsRig(t *testing.T) *ownerStepsRig {
	t.Helper()
	return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
}

// launchSpecsOf keeps every spawn and resume of the original claim, in launch order.
func launchSpecsOf(rt *fake.Runtime, token claim.Token) []runtime.SpawnSpec {
	var specs []runtime.SpawnSpec
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			specs = append(specs, call.Spec)
		}
	}
	return specs
}

// relaunchedAs asserts the launch before the pane registers again. Records alone cannot catch a
// relaunch on the same claim with a different session file or ResumeSessionID.
func (r *ownerStepsRig) relaunchedAs(c *stepClaimant, before int, role claim.Role) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the relaunch of "+string(c.token)+" as "+string(role), func() bool {
		return len(launchSpecsOf(r.rt, c.token)) > before
	})
	launch := lastLaunch(r.t, r.rt, c.token)
	if launch.Claim != c.token || launch.Role != role || launch.ResumeSessionFile != sessionFile(c.session) || launch.ResumeSessionID != c.session {
		r.t.Fatalf("relaunched %+v, want original claim %s as %s resuming file %s and session id %s", launch, c.token, role, sessionFile(c.session), c.session)
	}
	c.mu.Lock()
	c.role = role
	c.mu.Unlock()
	c.attach(launch)
}

var (
	implementCompletion = api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}
	oneKeyPlan          = []string{"implementer:a", "tester:a", "reviewer"}
	oneKeyControlPlan   = []string{"implementer:a", "tester", "reviewer"}
)

// The keyed case resumes the implementer's claim as tester. Removing step 2's key must instead
// launch a tester claim in another session, with the implementer launched once up to that step.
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

// walkOneKey walks the current line, with the retro beside the merge. The same launch assertions
// cover the return to the implementer's role for that retro.
func (r *ownerStepsRig) walkOneKey(steps []string, keyed bool) [3]stepRecordRead {
	r.t.Helper()
	r.givePlan(steps...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	implementer := r.worker(claim.RoleImplementer)
	launched := len(launchSpecsOf(r.rt, implementer.token))
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Testing)
	tester := implementer
	if keyed {
		r.relaunchedAs(implementer, launched, claim.RoleTester)
		launched++
	} else {
		tester = r.worker(claim.RoleTester)
		if launches := launchSpecsOf(r.rt, implementer.token); len(launches) != launched || launched != 1 {
			r.t.Fatalf("%s launched %d times, want once: step 2 is another agent's", implementer.token, len(launches))
		}
	}
	if task := tester.take().Message; !strings.Contains(task, "Step 1 ("+steps[0]+") reported:") {
		r.t.Fatalf("tester's task %q does not name step 1 (%s)'s report", task, steps[0])
	}
	r.finish(tester, "test", testCompletion, phase.Reviewing)
	r.review("APPROVED", r.lastStepInto())
	if keyed {
		r.relaunchedAs(implementer, launched, claim.RoleImplementer)
	}
	r.retro()
	r.merge()
	var records [3]stepRecordRead
	r.waitSteps("the three ended step records", func(read stepRecordsRead) error {
		for place := range records {
			records[place] = read.find("step", place+1, 1)
			if records[place].EndedAt == nil {
				return fmt.Errorf("step %d has no ended record", place+1)
			}
		}
		return nil
	})
	return records
}

func oneKeyHolds(r *ownerStepsRig, steps [3]stepRecordRead, keyed bool) error {
	implementer, tester, reviewer := r.token(claim.RoleImplementer), r.token(claim.RoleTester), r.token(claim.RoleReviewer)
	if steps[0].Agent != string(implementer) || steps[0].Session == "" {
		return fmt.Errorf("step 1 names agent %q and session %q, want %s with its session", steps[0].Agent, steps[0].Session, implementer)
	}
	if steps[2].Agent != string(reviewer) || steps[2].Session == "" || steps[2].Session == steps[0].Session {
		return fmt.Errorf("step 3 names agent %q and session %q, want %s in another session than %q", steps[2].Agent, steps[2].Session, reviewer, steps[0].Session)
	}
	sameAgent, sameSession := steps[1].Agent == steps[0].Agent, steps[1].Session == steps[0].Session
	if keyed && (!sameAgent || !sameSession) {
		return fmt.Errorf("steps 1 and 2 name agents %q and %q, sessions %q and %q; want one of each", steps[0].Agent, steps[1].Agent, steps[0].Session, steps[1].Session)
	}
	if !keyed && (steps[1].Agent != string(tester) || sameSession || steps[1].Session == "") {
		return fmt.Errorf("step 2 names agent %q and session %q, want %s in another session than %q", steps[1].Agent, steps[1].Session, tester, steps[0].Session)
	}
	return nil
}

// A failed review returns to step 1 on the original claim and session, then repeats the two-role
// walk. Entries must rise across roles; restoring the role must not restore an older entry.
func TestAKeyedAgentReturnsToItsFirstStepInItsSession(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	r.givePlan(oneKeyPlan...)
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	agent := r.worker(claim.RoleImplementer)
	launched := len(launchSpecsOf(r.rt, agent.token))
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	launched++
	agent.take()
	r.entryRose(agent, claim.RoleTester, claim.RoleImplementer)
	r.finish(agent, "test", testCompletion, phase.Reviewing)
	reviewer := r.worker(claim.RoleReviewer)
	r.review("CHANGES_REQUESTED", phase.Implementing)
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	launched++
	agent.take()
	if rows := r.phaseRowsNow(); rows[claim.RoleReviewer].claim != string(reviewer.token) {
		t.Fatalf("reviewer's row names %q, want %s", rows[claim.RoleReviewer].claim, reviewer.token)
	}
	r.entryRose(agent, claim.RoleImplementer, claim.RoleTester)
	r.finish(agent, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	launched++
	agent.take()
	r.finish(agent, "test", testCompletion, phase.Reviewing)
	r.review("APPROVED", r.lastStepInto())
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	r.retro()
	r.merge()
}

type phaseRowNow struct {
	claim string
	entry int64
}

// These walks name each role once, so each role selects just one step row.
func (r *ownerStepsRig) phaseRowsNow() map[claim.Role]phaseRowNow {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), "select role, claim, entry from phases where issue = $1", r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	out := map[claim.Role]phaseRowNow{}
	for rows.Next() {
		var role claim.Role
		var row phaseRowNow
		if err := rows.Scan(&role, &row.claim, &row.entry); err != nil {
			r.t.Fatal(err)
		}
		out[role] = row
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *ownerStepsRig) entryRose(c *stepClaimant, entered, before claim.Role) {
	r.t.Helper()
	rows := r.phaseRowsNow()
	if rows[entered].claim != string(c.token) || rows[before].claim != string(c.token) || rows[entered].entry <= rows[before].entry {
		r.t.Fatalf("entries of %s and %s = %+v and %+v, want both on %s and the new entry above the old", entered, before, rows[entered], rows[before], c.token)
	}
}

// An issue that ran under the release before keeps its claims (R6). The one migration this change
// adds over the release before is the record of a claim's role change
// (20261204094504_claim_role_change). The plan `implementer reviewer` reaches reviewing on this
// release; the daemon stops, and that migration's way back takes the store to the schema the release
// before leaves, with no role_change column and no `refusedPod` on a queued start. This release then
// boots, migrates the column again, and the issue reaches done with the claims of its steps, each
// named by its role, and no other.
func TestAnIssueThatRanUnderTheReleaseBeforeKeepsItsClaims(t *testing.T) {
	t.Parallel()
	r := newAgentsRig(t)
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Reviewing)
	r.worker(claim.RoleReviewer)
	r.restartWith(func() {
		r.exec(r.wayBackEnding("_claim_role_change.up.sql"))
		var present bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from information_schema.columns where table_name = 'claims' and column_name = 'role_change')`).Scan(&present); err != nil || present {
			t.Fatalf("claims.role_change after the way back = %t, %v; want absent, as the release before leaves it", present, err)
		}
	})
	r.review("APPROVED", r.lastStepInto())
	r.retro()
	r.merge()
	rows, err := r.st.Pool().Query(context.Background(), "select token from claims where issue = $1 order by token", r.key)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{string(r.token(claim.RoleArchitect)), string(r.token(claim.RoleImplementer)), string(r.token(claim.RoleMerger)), string(r.token(claim.RoleReviewer))}
	slices.Sort(want)
	if !slices.Equal(tokens, want) {
		t.Fatalf("claims = %v, want %v", tokens, want)
	}
}

// The wrapper tests the same credential-wait gate as a kept issue pod. It changes no launch.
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
	launcherWaits := &atomic.Bool{}
	launcherWaits.Store(true)
	r := seededOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, project, newStepRecordsGitHub(t))
	r.wrapRuntime = func(rt *fake.Runtime) runtime.Runtime {
		return launcherWaitRuntime{Runtime: rt, launcherWaits: launcherWaits}
	}
	r.boot()
	r.registerArchitects()
	return r, launcherWaits
}

// walkThreeRoles leaves key a's claim in the reviewer role, after its tester completion.
func (r *ownerStepsRig) walkThreeRoles() (*stepClaimant, int) {
	r.t.Helper()
	r.givePlan("implementer:a", "tester:a", "reviewer:a")
	r.openGate(phase.Implementing)
	r.github.open("legion/"+r.key, r.number)
	agent := r.worker(claim.RoleImplementer)
	launched := len(launchSpecsOf(r.rt, agent.token))
	r.work(claim.RoleImplementer, "implement", implementCompletion, phase.Testing)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	launched++
	agent.take()
	r.finish(agent, "test", testCompletion, phase.Reviewing)
	r.relaunchedAs(agent, launched, claim.RoleReviewer)
	agent.take()
	agent.endTurn()
	return agent, launched + 1
}

// A look uses its check role, not the role the claim held for its retro. Until its slot's launcher
// supports the new credential the start waits, then relaunches the original session as tester.
func TestAKeyedAgentTakesTheChecksRoleForItsLook(t *testing.T) {
	t.Parallel()
	r, launcherWaits := newCredentialAgentsRig(t, config.Project{ProductionCheck: claim.RoleTester})
	agent, launched := r.walkThreeRoles()
	r.approve(agent, r.number)
	r.waitPhase(r.lastStepInto())
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	launched++
	r.retro()
	launcherWaits.Store(false)
	r.merge()
	r.credentialStartWaits(agent, launched, claim.RoleImplementer, claim.RoleTester, "payload->>'checkLook' = '1'")
	launcherWaits.Store(true)
	r.relaunchedAs(agent, launched, claim.RoleTester)
	opened, lookID := r.lookOpens(agent)
	if owed := r.owed(agent); !owed.Owes || owed.Work != "the production check of "+r.key {
		t.Fatalf("owed at the look = %+v", owed)
	}
	r.reportLook(agent, opened, lookID)
}

// A close before the retro starts owes it to the task's implementation agent, even while that
// claim holds reviewer. It waits for the implementer credential, resumes that session and reports.
func TestAKeyedAgentTakesTheRetrosRoleForTheRetroAfterTheClose(t *testing.T) {
	t.Parallel()
	r, launcherWaits := newCredentialAgentsRig(t, config.Project{})
	agent, launched := r.walkThreeRoles()
	var started bool
	if err := r.st.Pool().QueryRow(context.Background(), "select retro_started_at is not null from run_retros where issue = $1 order by generation desc limit 1", r.key).Scan(&started); err != nil || started {
		t.Fatalf("retro started before the close = %t, %v", started, err)
	}
	launcherWaits.Store(false)
	r.personMoves("done", "issue.updated")
	r.credentialStartWaits(agent, launched, claim.RoleReviewer, claim.RoleImplementer, "payload ? 'retroRun'")
	launcherWaits.Store(true)
	r.relaunchedAs(agent, launched, claim.RoleImplementer)
	if task := agent.take().Message; !strings.Contains(task, "This issue is closed: the retro moves it nowhere") {
		t.Fatalf("the retro task after the close = %q", task)
	}
	if owed := r.owed(agent); !owed.Owes || owed.Work != "the retro after the close of "+r.key {
		t.Fatalf("owed after the close = %+v", owed)
	}
	score, reason := 4, "The plan fit the work."
	if status, body := r.complete(agent, api.HandoffCompleteRequest{Summary: "retro written", PlanRating: &score, PlanReason: &reason}); status != http.StatusOK {
		t.Fatalf("report the retro = %d %s", status, body)
	}
	agent.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the ended retro after the close", func() bool {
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
		if launches := launchSpecsOf(r.rt, c.token); len(launches) > launched {
			r.t.Fatalf("start launched %s as %s before its credential wait; last error %q", c.token, launches[len(launches)-1].Role, last)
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
