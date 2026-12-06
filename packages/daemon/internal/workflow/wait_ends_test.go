package workflow

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// waitEndsAt is the moment the engine of the tests below reads as now, half an hour after every
// wait was declared (waitNow): an end the workflow writes is written at it.
var waitEndsAt = waitNow.Add(30 * time.Minute)

// The tree every end below stands on: the root and the children it runs.
const declaredWaitRoot, declaredWaitChild, waitSibling = "LEGION-208", "LEGION-209", "LEGION-210"

// declaredWaitRig is a workflow over a database of its own that applies every fact as the daemon does:
// the engine, then admission (a stub here, which writes nothing), then the wait reconciler last
// (internal/daemon's factHandlers). The engine logs to logs.
type declaredWaitRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	logs   *testlog.Buffer
}

// newDeclaredWaitRig is a rig whose deployment gates steps.
func newDeclaredWaitRig(t *testing.T, steps []record.DesignStep) *declaredWaitRig {
	t.Helper()
	r := &declaredWaitRig{t: t, pool: migratedPool(t), logs: &testlog.Buffer{}}
	r.engine = r.engineGating(steps)
	return r
}

// engineGating is an engine over the rig's database and log whose deployment gates steps, the
// engine a daemon restarted under another `gates.design` runs.
func (r *declaredWaitRig) engineGating(steps []record.DesignStep) *Engine {
	return New(record.NewStore(), Config{Project: "LEGION", Steps: steps, ReviewRoundCap: 3, Linger: time.Hour,
		ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return waitEndsAt }}, slog.New(slog.NewTextHandler(r.logs, nil)))
}

// apply applies fact as source's event id through the rig's handlers, failing the test on an
// error, and answers its result.
func (r *declaredWaitRig) apply(source, id string, fact intake.Fact) intake.Result {
	r.t.Helper()
	return r.applyWith(r.engine, source, id, fact)
}

// applyWith is apply through engine's handlers.
func (r *declaredWaitRig) applyWith(engine *Engine, source, id string, fact intake.Fact) intake.Result {
	r.t.Helper()
	result, err := intake.ApplyFact(context.Background(), r.pool, source, id, fact, engine, admissionStub{}, NewWaitReconciler(engine))
	if err != nil {
		r.t.Fatalf("apply %s/%s: %v", source, id, err)
	}
	return result
}

// tree records the root running at at, generation 1, under an open design gate, with its slot.
func (r *declaredWaitRig) tree(at phase.Phase) {
	r.t.Helper()
	r.issue(declaredWaitRoot, at)
	seedGate(r.t, r.pool, record.DesignGate{Issue: declaredWaitRoot, ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedSlot(r.t, r.pool, record.Slot{Issue: declaredWaitRoot, Index: 0, AdmittedAt: waitNow})
}

// issue records key in the root's tree at at, generation 1, with at's own status; a key other
// than the root's is a child of the root.
func (r *declaredWaitRig) issue(key string, at phase.Phase) {
	r.t.Helper()
	issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: declaredWaitRoot,
		Project: "LEGION", Title: key, Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U", HandedOver: true, LastDispatchSeq: 1}
	if key != declaredWaitRoot {
		issue.Parent = new(declaredWaitRoot)
	}
	seedIssue(r.t, r.pool, issue)
}

// waiting declares a wait of role's worker on issue as the API does (intake.WaitDeclared): its
// claim live in session ses-<role>, its phases row on entry 2 (claimed), and the declaration
// applied, failing the test on a refusal. It answers the wait recorded.
func (r *declaredWaitRig) waiting(issue string, role claim.Role) record.ClaimWait {
	r.t.Helper()
	token := r.claimed(issue, role)
	id := "wait-" + strings.ToLower(issue) + "-" + string(role)
	if result := r.apply("api", "wait-declared:"+id, intake.WaitDeclared{Token: token, Issue: issue, Role: role,
		Session: "ses-" + string(role), Generation: 1, WaitID: id, WaitingOn: "the run on the branch's head",
		WakeAt: waitNow.Add(2 * time.Hour), TakenEntry: 2, At: waitNow}); result.Refusal != nil {
		r.t.Fatalf("the declaration of %s was refused: %+v", id, *result.Refusal)
	}
	return r.wait(id)
}

// wait is the wait id as claim_waits holds it, ended or not.
func (r *declaredWaitRig) wait(id string) record.ClaimWait {
	r.t.Helper()
	wait := record.ClaimWait{ID: id}
	var ended *time.Time
	if err := r.pool.QueryRow(context.Background(), `select project, claim_token, issue, role, generation, phase,
		phase_entry, taken_entry, session, waiting_on, wake_at, declared_at, ended_at, coalesce(end_cause, ''),
		coalesce(ended_by, '') from claim_waits where id = $1`, id).Scan(&wait.Project, &wait.Token, &wait.Issue,
		&wait.Role, &wait.Generation, &wait.Phase, &wait.PhaseEntry, &wait.TakenEntry, &wait.Session, &wait.WaitingOn,
		&wait.WakeAt, &wait.DeclaredAt, &ended, &wait.EndCause, &wait.EndedBy); err != nil {
		r.t.Fatalf("read wait %s: %v", id, err)
	}
	if ended != nil {
		wait.EndedAt = *ended
	}
	return wait
}

// stands is whether wait is the wait that stands now for its claim, read from the record as every
// reader of a wait reads it (WaitStandsNow) under the steps engine gates.
func (r *declaredWaitRig) stands(engine *Engine, wait record.ClaimWait) bool {
	r.t.Helper()
	var standing record.ClaimWait
	var stands bool
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		standing, stands, err = WaitStandsNow(context.Background(), tx, record.NewStore(), engine.cfg.Steps, wait.Token)
		return err
	})
	return stands && standing.ID == wait.ID
}

// assertEnded asserts wait ended with cause, ended by endedBy at the engine's now, and the one
// `wait: ended` line of it names the claim, the issue, the role, the wait, the cause and endedBy.
// Once ended, the wait no longer stands, so every reader of it acts on the claim as before it was
// declared.
func (r *declaredWaitRig) assertEnded(wait record.ClaimWait, cause, endedBy string) {
	r.t.Helper()
	ended := r.wait(wait.ID)
	if ended.EndCause != cause || ended.EndedBy != endedBy || !ended.EndedAt.Equal(waitEndsAt) {
		r.t.Fatalf("wait %s ended with cause %q by %q at %s, want cause %q by %q at %s", wait.ID, ended.EndCause,
			ended.EndedBy, ended.EndedAt, cause, endedBy, waitEndsAt)
	}
	line := r.endedLine(wait.ID)
	for _, field := range [][2]string{{"claim", string(wait.Token)}, {"issue", wait.Issue}, {"role", string(wait.Role)},
		{"wait", wait.ID}, {"cause", cause}, {"ended_by", endedBy}} {
		if want := loggedField(field[0], field[1]); !carries(line, want) {
			r.t.Fatalf("the line %q does not carry %s", line, want)
		}
	}
	if r.stands(r.engine, wait) {
		r.t.Fatalf("wait %s still stands after its end", wait.ID)
	}
}

// assertStanding asserts wait has no end, no end of it was logged, and it stands.
func (r *declaredWaitRig) assertStanding(engine *Engine, wait record.ClaimWait) {
	r.t.Helper()
	if ended := r.wait(wait.ID); !ended.EndedAt.IsZero() || ended.EndCause != "" {
		r.t.Fatalf("wait %s ended with cause %q by %q, want it standing", wait.ID, ended.EndCause, ended.EndedBy)
	}
	if line := r.endedLineOrNone(wait.ID); line != "" {
		r.t.Fatalf("an end of wait %s was logged: %s", wait.ID, line)
	}
	if !r.stands(engine, wait) {
		r.t.Fatalf("wait %s does not stand", wait.ID)
	}
}

// endedLine is the one `wait: ended` line of wait id, failing the test when there is none.
func (r *declaredWaitRig) endedLine(id string) string {
	r.t.Helper()
	line := r.endedLineOrNone(id)
	if line == "" {
		r.t.Fatalf("no end of wait %s was logged; the log is:\n%s", id, r.logs.String())
	}
	return line
}

// endedLineOrNone is the one `wait: ended` line of wait id, "" for none, failing the test on two.
func (r *declaredWaitRig) endedLineOrNone(id string) string {
	r.t.Helper()
	var found []string
	for line := range strings.SplitSeq(r.logs.String(), "\n") {
		if strings.Contains(line, `msg="wait: ended"`) && carries(line, loggedField("wait", id)) {
			found = append(found, line)
		}
	}
	if len(found) > 1 {
		r.t.Fatalf("the end of wait %s was logged %d times: %q", id, len(found), found)
	}
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

// loggedField is key=value as the text handler writes it: a value with a space, an equals sign or
// a quote is quoted.
func loggedField(key, value string) string {
	if value == "" || strings.ContainsAny(value, " =\"") {
		value = strconv.Quote(value)
	}
	return key + "=" + value
}

// carries says whether line holds field whole: the text handler writes a space before every field
// and none after the last.
func carries(line, field string) bool { return strings.Contains(line+" ", " "+field+" ") }

// waitToken is the claim token of issue's role.
func waitToken(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("claim token of %s's %s: %v", issue, role, err)
	}
	return token
}

// A wait ends in the transaction of the fact that stops its claim working its issue's open phase,
// or that finds the claim running a fresh session (dispatch://INFRA-2040 R3, its fourth and fifth
// ends): the reconciler, last among the fact's handlers, reads what the fact wrote and ends the
// wait with the cause of the first term that fails (WaitEndCause), ended by the fact's source and
// event id at the engine's now, and logs the end. Each fact below is the one way to each end:
//   - a completion that moves the issue, and one that leaves it in its phase, as a reviewer's
//     completion does while its round waits on a review: the completion is the cause either way;
//   - a backward move, a change of phase (GitHub merging the merger's pull request), and a move to
//     held (Engine.claimFailed), each named by the phase it moved to;
//   - the issue leaving the workflow, which a person's backlog does by moving a child to done;
//   - the tree's linger, a person's close of the root, which holds the child where it stands;
//   - a fresh session of the claim, which the claim's relaunch writes outside any fact, and which
//     the project's next fact (the new session taking its task) finds and ends.
//
// Once ended the wait no longer stands, so the silence sweep and the backstop read the claim as
// they did before it declared one.
func TestAWaitEndsInTheFactThatStopsItsClaimWorkingItsPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// seed records the tree, declares the wait the fact ends, and answers it.
		seed func(r *declaredWaitRig) record.ClaimWait
		// outside is what is written of the claim outside any fact before the fact applies; nil
		// for nothing.
		outside    func(r *declaredWaitRig, wait record.ClaimWait)
		source, id string
		fact       func(t *testing.T) intake.Fact
		cause      string
		// phase is where the wait's issue stands after the fact.
		phase phase.Phase
	}{
		{
			name: "a completion that moves the issue",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Testing)
				return r.waiting(declaredWaitRoot, claim.RoleTester)
			},
			source: "api", id: "handoff:tester-pass",
			fact: func(t *testing.T) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: declaredWaitRoot, Role: claim.RoleTester, Claim: waitToken(t, declaredWaitRoot, claim.RoleTester),
					Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1}
			},
			cause: WaitEndCompleted, phase: phase.Reviewing,
		},
		{
			name: "a completion that leaves the issue in its phase",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Reviewing)
				seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: declaredWaitRoot, Repo: "sjawhar/legion", Number: 42,
					Branch: "legion/LEGION-208", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
				return r.waiting(declaredWaitRoot, claim.RoleReviewer)
			},
			source: "api", id: "handoff:reviewer-round",
			fact: func(t *testing.T) intake.Fact {
				return intake.HandoffComplete{Generation: 1, Issue: declaredWaitRoot, Role: claim.RoleReviewer, Claim: waitToken(t, declaredWaitRoot, claim.RoleReviewer),
					Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}
			},
			cause: WaitEndCompleted, phase: phase.Reviewing,
		},
		{
			name: "a backward move",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Testing)
				return r.waiting(declaredWaitRoot, claim.RoleTester)
			},
			source: "api", id: "backward:testing-implementing",
			fact: func(*testing.T) intake.Fact {
				return intake.BackwardMove{Issue: declaredWaitRoot, Requester: claim.RoleTester, To: phase.Implementing,
					Reason: "the branch fails the test it adds"}
			},
			cause: WaitEndPhaseMoved(phase.Implementing), phase: phase.Implementing,
		},
		{
			name: "a change of phase",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Merging)
				seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: declaredWaitRoot, Repo: "sjawhar/legion", Number: 42,
					Branch: "legion/LEGION-208", HeadSHA: headOne, Failing: []string{}})
				return r.waiting(declaredWaitRoot, claim.RoleMerger)
			},
			source: "github", id: "merged-42",
			fact: func(*testing.T) intake.Fact {
				return intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}
			},
			cause: WaitEndPhaseMoved(phase.Verifying), phase: phase.Verifying,
		},
		{
			name: "a move to held",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Testing)
				return r.waiting(declaredWaitRoot, claim.RoleTester)
			},
			source: "supervise", id: "claim-failed:tester",
			fact: func(*testing.T) intake.Fact {
				return intake.ClaimFailed{Issue: declaredWaitRoot, Role: claim.RoleTester, Reason: "the prompt budget ran out"}
			},
			cause: WaitEndPhaseMoved(phase.Held), phase: phase.Held,
		},
		{
			name: "the issue leaving the workflow",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Planning)
				r.issue(declaredWaitChild, phase.Testing)
				return r.waiting(declaredWaitChild, claim.RoleTester)
			},
			source: "dispatch", id: "child-backlog",
			fact: func(*testing.T) intake.Fact {
				return intake.DispatchIssue{Key: declaredWaitChild, Seq: 2, Type: "issue.updated", Status: "backlog", Title: declaredWaitChild,
					Parent: declaredWaitRoot, Rank: "U", HandedOver: true}
			},
			cause: WaitEndPhaseMoved(phase.Done), phase: phase.Done,
		},
		{
			name: "the tree's linger",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Planning)
				r.issue(declaredWaitChild, phase.Testing)
				return r.waiting(declaredWaitChild, claim.RoleTester)
			},
			source: "dispatch", id: "root-done",
			fact: func(*testing.T) intake.Fact {
				return intake.DispatchIssue{Key: declaredWaitRoot, Seq: 2, Type: "issue.updated", Status: "done", Title: declaredWaitRoot,
					Rank: "U", HandedOver: true}
			},
			cause: WaitEndTreeLingers, phase: phase.Testing,
		},
		{
			name: "a fresh session of the claim",
			seed: func(r *declaredWaitRig) record.ClaimWait {
				r.tree(phase.Testing)
				return r.waiting(declaredWaitRoot, claim.RoleTester)
			},
			// The claim's relaunch in a new session writes the session it runs outside any fact
			// (store's putClaim); the new session taking its task is the next fact.
			outside: func(r *declaredWaitRig, wait record.ClaimWait) {
				if _, err := r.pool.Exec(context.Background(), `update claims set session = 'ses-tester-fresh' where token = $1`,
					string(wait.Token)); err != nil {
					r.t.Fatalf("relaunch the tester in a fresh session: %v", err)
				}
			},
			source: "supervise", id: "task-confirmed:tester:d-2",
			fact: func(*testing.T) intake.Fact {
				return intake.TaskConfirmed{Issue: declaredWaitRoot, Role: claim.RoleTester, Generation: 1}
			},
			cause: WaitEndFreshSession, phase: phase.Testing,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeclaredWaitRig(t, config.DesignGateRootIssues.Steps())
			wait := tc.seed(r)
			r.assertStanding(r.engine, wait)
			if tc.outside != nil {
				// A write outside a fact ends nothing, though the wait stops standing the moment it
				// commits (WaitStands): its end is the next fact's to write.
				tc.outside(r, wait)
				if ended := r.wait(wait.ID); !ended.EndedAt.IsZero() {
					t.Fatalf("wait %s ended with cause %q before any fact applied", wait.ID, ended.EndCause)
				}
				if r.stands(r.engine, wait) {
					t.Fatalf("wait %s still stands after what was written of its claim outside a fact", wait.ID)
				}
			}

			if result := r.apply(tc.source, tc.id, tc.fact(t)); result.Refusal != nil {
				t.Fatalf("the fact was refused: %+v", *result.Refusal)
			}
			if got := issueRecord(t, r.pool, wait.Issue).Phase; got != tc.phase {
				t.Fatalf("%s stands in %s after the fact, want %s", wait.Issue, got, tc.phase)
			}
			r.assertEnded(wait, tc.cause, tc.source+"/"+tc.id)
		})
	}
}

// A fact that changes nothing a wait's terms read — the controller's tick, a person's rename of the
// issue, the claim's own session taking a task — ends nothing: the reconciler's read keeps no row
// whose record has not moved under it, so the wait stands, and no end of it is written or logged.
func TestAFactThatChangesNothingOfAWaitLeavesItStanding(t *testing.T) {
	t.Parallel()
	r := newDeclaredWaitRig(t, config.DesignGateRootIssues.Steps())
	r.tree(phase.Testing)
	wait := r.waiting(declaredWaitRoot, claim.RoleTester)

	r.apply("controller", "tick-1", intake.ControllerTick{})
	r.apply("dispatch", "renamed", intake.DispatchIssue{Key: declaredWaitRoot, Seq: 2, Type: "issue.updated", Status: PhaseStatus(phase.Testing),
		Title: "a clearer title", Rank: "U", HandedOver: true})
	r.apply("supervise", "task-confirmed:tester:d-1", intake.TaskConfirmed{Issue: declaredWaitRoot, Role: claim.RoleTester, Generation: 1})

	r.assertStanding(r.engine, wait)
}

// The design gate's closing ends the wait of every merger of the tree it now holds, in the
// closing fact's own transaction, with the cause that the design gate closed (R3's seventh end),
// ended by that fact at the engine's now, each end logged. A tree holds a merger for each member
// in merging, and both mergers' waits end; the tester of a third member, which the gate holds
// not, still waits.
func TestTheDesignGatesClosingEndsTheWaitOfEveryMergerItHolds(t *testing.T) {
	t.Parallel()
	r := newDeclaredWaitRig(t, config.DesignGateRootIssues.Steps())
	r.tree(phase.Planning)
	r.issue(declaredWaitChild, phase.Merging)
	r.issue(waitSibling, phase.Merging)
	r.issue("LEGION-211", phase.Testing)
	mergers := []record.ClaimWait{r.waiting(declaredWaitChild, claim.RoleMerger), r.waiting(waitSibling, claim.RoleMerger)}
	tester := r.waiting("LEGION-211", claim.RoleTester)

	r.apply("dispatch", "spec-4", intake.DispatchArtifact{Key: declaredWaitRoot, ArtifactID: "artifact-208",
		Kind: intake.DispatchArtifactVersion, Version: 4})

	if gate := gateState(t, r.pool, declaredWaitRoot); gate.LatestVersion != 4 || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 3 {
		t.Fatalf("the spec's gate = %+v after its version 4, want it closed at 4 with 3 approved", gate)
	}
	for _, merger := range mergers {
		r.assertEnded(merger, WaitEndDesignGateClosed, "dispatch/spec-4")
	}
	r.assertStanding(r.engine, tester)
}

// A merger the design gate holds with no closing of it — the steps `gates.design` names changed
// across a restart, so a gate row that held nothing holds the merger now — no longer has a wait
// that stands, the moment the daemon reads the gate under the new steps (WaitStands). The
// reconciler does not end it under the name of the next fact, which did not close the gate: it
// judges no wait by the gate, and leaves that wait for its time, which ends it with the cause the
// rule names then, ended by the time's own fact, and writes no task (waitDue): the worker was
// waiting on nothing its time brings, and the gate holds its merge.
func TestAWaitTheGateHoldsWithNoClosingIsLeftForItsTime(t *testing.T) {
	t.Parallel()
	r := newDeclaredWaitRig(t, config.DesignGateOff.Steps())
	r.issue(declaredWaitRoot, phase.Merging)
	seedGate(r.t, r.pool, record.DesignGate{Issue: declaredWaitRoot, ArtifactID: "artifact-208", LatestVersion: 4})
	seedSlot(r.t, r.pool, record.Slot{Issue: declaredWaitRoot, Index: 0, AdmittedAt: waitNow})
	wait := r.waiting(declaredWaitRoot, claim.RoleMerger)

	gated := r.engineGating(config.DesignGateRootIssues.Steps())
	r.applyWith(gated, "supervise", "task-confirmed:merger:d-1", intake.TaskConfirmed{Issue: declaredWaitRoot, Role: claim.RoleMerger, Generation: 1})

	if ended := r.wait(wait.ID); !ended.EndedAt.IsZero() {
		t.Fatalf("wait %s ended with cause %q by %q, want no end: no fact closed the gate", wait.ID, ended.EndCause, ended.EndedBy)
	}
	if line := r.endedLineOrNone(wait.ID); line != "" {
		t.Fatalf("an end of wait %s was logged: %s", wait.ID, line)
	}
	if r.stands(gated, wait) {
		t.Fatalf("wait %s stands under a gate that holds its merger", wait.ID)
	}

	starts := len(wakeStarts(t, r.pool))
	r.applyWith(gated, "outbox", "wait-due:"+wait.ID, intake.WaitDue{Token: wait.Token, Issue: wait.Issue, WaitID: wait.ID})
	r.assertEnded(wait, WaitEndDesignGateClosed, "outbox/wait-due:"+wait.ID)
	if after := wakeStarts(t, r.pool); len(after) != starts {
		t.Fatalf("the time of a wait the gate holds wrote the starts %+v, want none: no task follows an end the gate made", after[starts:])
	}
	if lines := waitTimeLines(r.logs); len(lines) != 0 {
		t.Fatalf("the time of a wait the gate holds was logged as a time that came: %q", lines)
	}
}

// What the state shows on each claim is the waits that stand now (StandingWaitsNow), read for the
// whole project at once, and never a wait row merely because it has no end: a claim whose
// relaunch put it in a fresh session, written outside any fact, keeps a row with no end until the
// next fact's reconciler ends it, and that row stands no longer the moment the session commits.
// The answer is keyed by the claim that declared each wait, and carries the wait as recorded.
func TestStandingWaitsNowAnswersOnlyTheWaitsThatStand(t *testing.T) {
	t.Parallel()
	r := newDeclaredWaitRig(t, config.DesignGateRootIssues.Steps())
	r.tree(phase.Testing)
	r.issue(declaredWaitChild, phase.Implementing)
	standing := r.waiting(declaredWaitRoot, claim.RoleTester)
	stale := r.waiting(declaredWaitChild, claim.RoleImplementer)
	read := func() map[claim.Token]record.ClaimWait {
		t.Helper()
		var waits map[claim.Token]record.ClaimWait
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			var err error
			waits, err = StandingWaitsNow(context.Background(), tx, record.NewStore(), "LEGION", r.engine.cfg.Steps)
			return err
		})
		return waits
	}
	if waits := read(); len(waits) != 2 || waits[standing.Token].ID != standing.ID || waits[stale.Token].ID != stale.ID {
		t.Fatalf("the waits that stand = %+v, want the tester's %s and the implementer's %s", waits, standing.ID, stale.ID)
	}

	if _, err := r.pool.Exec(context.Background(), `update claims set session = 'ses-implementer-fresh' where token = $1`,
		string(stale.Token)); err != nil {
		t.Fatalf("relaunch the implementer in a fresh session: %v", err)
	}
	if ended := r.wait(stale.ID); !ended.EndedAt.IsZero() {
		t.Fatalf("wait %s ended with cause %q before any fact applied, want a row with no end", stale.ID, ended.EndCause)
	}

	waits := read()
	if _, shown := waits[stale.Token]; shown || len(waits) != 1 {
		t.Fatalf("the waits that stand = %+v, want the tester's alone: the implementer runs a fresh session", waits)
	}
	got := waits[standing.Token]
	if got.ID != standing.ID || got.WaitingOn != standing.WaitingOn || !got.WakeAt.Equal(standing.WakeAt) ||
		!got.DeclaredAt.Equal(standing.DeclaredAt) || got.Issue != declaredWaitRoot || got.Role != claim.RoleTester {
		t.Fatalf("the tester's wait = %+v, want it as recorded, %+v", got, standing)
	}
}
