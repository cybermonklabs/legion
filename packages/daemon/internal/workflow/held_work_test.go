package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// heldWork is one issue a path that resumes work is read against: a task its owner stopped at
// testing, which stands there held by nothing, a parent whose plan has no acceptance step, held
// for the open issue beneath it in place of its retro (record.HoldForChildren), and the twin of
// each, an issue on today's plan (seedAt) standing in the phase that task stands at, which each
// path resumes as today. The twins are the control: a path that gave no issue work would pass the
// stopped and held ones too.
type heldWork struct {
	name    string
	from    phase.Phase
	reason  record.HoldReason
	stopped bool
}

var heldWorks = []heldWork{
	{name: "a stopped task", from: phase.Testing, stopped: true},
	{name: "a parent held for its children", from: phase.Retro, reason: record.HoldForChildren},
	{name: "an issue on today's plan in testing, as today", from: phase.Testing},
	{name: "an issue on today's plan in retro, as today", from: phase.Retro},
}

// heldBeneath is the open issue beneath a parent held for its children: the transition writes
// that hold only while a hold on the parent's acceptance holds it (retroHeld), here an issue
// beneath it in the workflow, and the last one's leave starts the retro.
const heldBeneath = "LEGION-210"

// held says whether h's work is kept from its issue: its task stopped or held for its children.
func (h heldWork) held() bool { return h.stopped || h.reason != "" }

// role is the role whose work the hold keeps from the issue, the role of its phase on today's line
// for a twin (recordtest.LineRole).
func (h heldWork) role() claim.Role { return recordtest.LineRole(h.from) }

// stand writes issue as h stands: a twin in h.from on today's plan (seedAt); otherwise with the
// plan `implementer tester` of task a, its task stopped at step 2 by its owner (seedStopped), or
// held for its children at its retro, which the hold stands in place of, with heldBeneath in
// implementing beneath it (seedAt over that plan).
func (h heldWork) stand(t *testing.T, pool *pgxpool.Pool, issue record.Issue) record.Issue {
	t.Helper()
	issue.Phase, issue.Hold = h.from, nil
	if !h.held() {
		seedAt(t, pool, issue, h.from)
		return issue
	}
	seedIssue(t, pool, issue)
	if h.reason == record.HoldForChildren {
		parent := issue.Key
		seedAt(t, pool, record.Issue{Key: heldBeneath, Repo: issue.Repo, DefaultBranch: "main", GitHubRepo: issue.GitHubRepo, Tree: issue.Tree, Parent: &parent,
			Project: "LEGION", Title: "a child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Implementing)
	}
	seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer", "tester")
	if h.stopped {
		seedStopped(t, pool, issue, h.from)
		return issue
	}
	issue.Phase, issue.Hold = phase.Held, &record.Hold{From: h.from, Reason: h.reason}
	seedAt(t, pool, issue, phase.Held)
	return issue
}

// A stopped task wants no agent, and a parent held for its children stands in held, so no path
// that brings an issue back to work gives either one work: the ready of a claim (readyWorkerTask),
// the boot's resume by rule (booted, through suspendedPhaseOwners), the silence repair
// (workerSilent, through phaseWorkerRecord), and the CI settlement's wake of a released pod
// (wakeOnSettlement). The fifth path, a re-admission's promotion, is admission's (admit's
// TestAStoppedTaskAndAHeldParentGetNoWorkFromAPromotion). Each path's twins, issues on today's
// plan in the same phases, are resumed as today.
func TestAStoppedTaskAndAHeldParentGetNoWork(t *testing.T) {
	t.Parallel()
	t.Run("the ready of a claim", func(t *testing.T) {
		for _, h := range heldWorks {
			t.Run(h.name, func(t *testing.T) {
				pool := migratedPool(t)
				const key = "LEGION-209"
				h.stand(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: key, Project: "LEGION", Title: "a root", Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
				seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
				seedPhaseWorker(t, pool, key, h.role(), "")

				if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:ready", intake.ClaimReady{Issue: key, Role: h.role(), Launch: 2},
					testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
					t.Fatalf("apply the ready: %v", err)
				}
				want := map[string]int{key + "/" + string(h.role()): 1}
				if h.held() {
					want = map[string]int{}
				}
				if got := superviseRequests(t, pool, "start"); !sameCounts(got, want) || !sameCounts(want, got) {
					t.Fatalf("the ready of the %s queued starts %v, want %v", h.role(), got, want)
				}
			})
		}
	})

	t.Run("the boot's resume by rule", func(t *testing.T) {
		for _, h := range heldWorks {
			t.Run(h.name, func(t *testing.T) {
				pool := migratedPool(t)
				project, err := claim.ProjectToken("LEGION")
				if err != nil {
					t.Fatal(err)
				}
				const key = "LEGION-212"
				h.stand(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: key, Project: "LEGION", Title: "a root", Generation: 1, Status: "in_progress", Rank: "U"})
				seedTreeLifecycle(t, pool, key)
				seedRuleSuspendedOwner(t, pool, project, key, h.role())
				engine := testEngine(config.DesignGateRootIssues, nil)

				if _, err := intake.ApplyFact(t.Context(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				rows := oneStartRowsOf(t, pool, key, engine.now())
				if h.held() && len(rows) != 0 {
					t.Fatalf("the start rows of %s after the boot = %+v, want none", key, rows)
				}
				if !h.held() && (len(rows) != 1 || rows[0].role != h.role() || rows[0].task == "") {
					t.Fatalf("the start rows of %s after the boot = %+v, want the one resume of its %s carrying its task", key, rows, h.role())
				}
			})
		}
	})

	t.Run("the silence repair", func(t *testing.T) {
		for _, h := range heldWorks {
			t.Run(h.name, func(t *testing.T) {
				pool := migratedPool(t)
				issue := h.stand(t, pool, record.Issue{Key: silenceIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: silenceIssue, Project: "LEGION", Title: "a worker that stopped taking turns", Generation: 1, Status: "in_progress", Rank: "U"})
				seedSilentWorker(t, pool, issue, h.role())

				if err := applySilence(t, pool, testEngine(config.DesignGateRootIssues, nil), aSilenceOf(h.role(), 1)); err != nil {
					t.Fatalf("apply the silence: %v", err)
				}
				rows, notices := silenceSuperviseRows(t, pool), noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
				if h.held() && (len(rows) != 0 || len(notices) != 0) {
					t.Fatalf("after the silence of its %s, %s has supervise rows %+v and %d %s notices, want none", h.role(), silenceIssue, rows, len(notices), workerSilentNotice)
				}
				if !h.held() && (len(rows) != 1 || rows[0].op != "start" || rows[0].role != h.role() || rows[0].task == "" || len(notices) != 1) {
					t.Fatalf("after the silence of its %s, %s has supervise rows %+v and %d %s notices, want its one start carrying its task and the one notice",
						h.role(), silenceIssue, rows, len(notices), workerSilentNotice)
				}
			})
		}
	})

	t.Run("the CI settlement's wake of a released pod", func(t *testing.T) {
		for _, h := range heldWorks {
			t.Run(h.name, func(t *testing.T) {
				rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
					h.stand(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
						Tree: "LEGION-208", Project: "LEGION", Title: "root", Generation: wakeIssueGeneration, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
				})
				if h.role() != claim.RoleImplementer {
					seedReleasedClaim(t, rig.pool, h.role(), "session-"+string(h.role()))
				}

				rig.apply("settled", settlement("head1", "build"))
				if !h.held() {
					oneWake(t, rig.pool, h.role(), pods.WakeChecks, "head1", "build")
					return
				}
				if starts, resumes := wakeStarts(t, rig.pool), wakeResumes(t, rig.pool); len(starts) != 0 || len(resumes) != 0 {
					t.Fatalf("the settlement wrote starts %+v and resumes %v, want no wake", starts, resumes)
				}
			})
		}
	})
}

// No release of a hold resumes a hold of an owner's plan, and a stopped task stands in no hold to
// release. The architect's retry_or_escalate, both of its decisions, and the operator's restart of
// the role (restartPhase; `legion claims retry` sends a held issue's retry as the architect's,
// api's retryClaim) refuse a parent held for its children 409 HELD_FOR_CHILDREN, naming why and
// what starts the work again, and change nothing: the hold stays with its reason, no role starts
// and no notice is written. An escalation is refused the same way, since it would overwrite the
// reason. Of a stopped task, which nothing holds, the retry and the escalation change nothing, and
// the restart is refused 409 PHASE_NOT_RESTARTED: only its owner's later version of the plan starts
// it again. The twin of each is a hold of an issue on today's plan (seedAt), a failed claim's
// (reason none), which each release resumes as today: the retry and the restart give back the
// phase and start its role, and the escalation records `escalated` and tells the controller.
func TestARetryOfAHeldParentIsRefusedAndAStoppedTaskHasNoHoldToRelease(t *testing.T) {
	t.Parallel()
	const beneath = heldBeneath
	stopped := intake.Refusal{Status: 409, Code: "PHASE_NOT_RESTARTED", Message: "task a of LEGION-208 is stopped, so nothing restarted the tester: its owner's later version of the plan that changes it starts it again"}
	waiting := intake.Refusal{Status: 409, Code: "HELD_FOR_CHILDREN", Message: "LEGION-208 waits before its retro while these issues beneath it are still in the workflow: " + beneath + ". " +
		retroHeldStarts + " This retry changed nothing."}
	for _, h := range heldWorks {
		for _, release := range []struct {
			name string
			fact func(claim.Role) intake.Fact
		}{
			{"retry", func(claim.Role) intake.Fact {
				return intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision, Reason: "try again"}
			}},
			{"escalate", func(claim.Role) intake.Fact {
				return intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.EscalateDecision, Reason: "a person must look"}
			}},
			{"restart", func(role claim.Role) intake.Fact { return intake.RestartPhase{Issue: "LEGION-208", Role: role} }},
		} {
			t.Run(h.name+"/"+release.name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				root := stepRoot(t, pool, h.from)
				parent := root.Key
				seedAt(t, pool, record.Issue{Key: beneath, Repo: root.Repo, DefaultBranch: "main", GitHubRepo: root.GitHubRepo, Tree: root.Key, Parent: &parent,
					Project: "LEGION", Title: "a child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Implementing)
				want := record.Hold{From: h.from}
				if h.held() {
					h.stand(t, pool, root)
					want.Reason = h.reason
				} else {
					root.Phase, root.Hold = phase.Held, &want
					seedAt(t, pool, root, phase.Held)
				}
				before := taskOf(t, pool, engine, root.Key)

				result := applyFacts(t, pool, engine)(release.name, release.fact(h.role()))
				issue := issueOf(t, pool, engine, root.Key)
				starts, held := superviseRowsOf(t, pool, root.Key, "start"), noticesOf(t, pool, root.Key, "held")
				if h.stopped {
					var refusal *intake.Refusal
					if release.name == "restart" {
						refusal = &stopped
					}
					if (result.Refusal == nil) != (refusal == nil) || refusal != nil && (result.Refusal.Code != refusal.Code || result.Refusal.Message != refusal.Message) {
						t.Fatalf("the %s of %s = %+v, want %+v", release.name, h.name, result.Refusal, refusal)
					}
					if after := taskOf(t, pool, engine, root.Key); issue.Phase != h.from || issue.Hold != nil || !reflect.DeepEqual(after, before) || len(starts) != 0 || len(held) != 0 {
						t.Fatalf("the %s changed %s: %s with hold %+v, task %+v, starts %+v, held notices %+v; want %s with no hold, its task as it stood, nothing started, nobody told",
							release.name, root.Key, issue.Phase, issue.Hold, after, starts, held, h.from)
					}
					return
				}
				if h.held() {
					if result.Refusal == nil || result.Refusal.Status != waiting.Status || result.Refusal.Code != waiting.Code || result.Refusal.Message != waiting.Message {
						t.Fatalf("the %s of %s = %+v, want %+v", release.name, h.name, result.Refusal, waiting)
					}
					if issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != want || len(starts) != 0 || len(held) != 0 {
						t.Fatalf("the refused %s changed %s: %s with hold %+v, starts %+v, held notices %+v; want held %+v still, nothing started, nobody told",
							release.name, root.Key, issue.Phase, issue.Hold, starts, held, want)
					}
					return
				}
				if result.Refusal != nil {
					t.Fatalf("the %s of a failed claim's hold was refused: %+v", release.name, result.Refusal)
				}
				if release.name == "escalate" {
					if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != record.HoldEscalated || len(held) != 1 {
						t.Fatalf("after the escalation %s stands in %s with hold %+v and %d held notices, want escalated and told once", root.Key, issue.Phase, issue.Hold, len(held))
					}
					return
				}
				if issue.Phase != h.from || issue.Hold != nil || len(starts) != 1 || starts[0].Role != h.role() {
					t.Fatalf("after the %s %s stands in %s with hold %+v and starts %+v, want %s again with its %s started", release.name, root.Key, issue.Phase, issue.Hold, starts, h.from, h.role())
				}
			})
		}
	}
}

// seedSilentWorker records role's claim of issue as the silence repair finds a worker it would
// prompt (aSilentTester, for any role): the admission slot the issue's phase keeps, or its open
// tree, the role's phase row, the run of its step naming the entry the claim was last given
// (seedEntry), and the claim up and between turns, holding no task, its agent's last step two
// hours before the clock.
func seedSilentWorker(t *testing.T, pool *pgxpool.Pool, issue record.Issue, role claim.Role) {
	t.Helper()
	if record.KeepsSlot(issue) {
		seedSlot(t, pool, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: silenceClock()})
	} else {
		seedTreeLifecycle(t, pool, issue.Key)
	}
	token := silenceToken(t, role)
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: role, Claim: token})
	seedEntry(t, pool, issue.Key, role, record.RunEntry{Entry: silenceEntry, Task: silenceEntryTask}, silenceStep())
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, update_round, step_at, activity_background, given_entry, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, $4, 'ses', '/sessions/ses.jsonl', 'ready', '', $5, false, $6, 0, 0, 0, 0)`,
		string(token), issue.Key, string(role), int64(issue.Generation), silenceStep(), int64(silenceEntry)); err != nil {
		t.Fatalf("seed the %s's claim of %s: %v", role, issue.Key, err)
	}
}
