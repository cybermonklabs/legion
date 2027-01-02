package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

type heldWork struct {
	name   string
	from   phase.Phase
	reason record.HoldReason
}

var heldWorks = []heldWork{
	{name: "a stopped task", from: phase.Testing, reason: record.HoldTaskStopped},
	{name: "an issue on today's plan in testing, as today", from: phase.Testing},
	{name: "an issue on today's plan in retro, as today", from: phase.Retro},
}

const heldBeneath = "LEGION-210"

func (h heldWork) held() bool { return h.reason != "" }

func (h heldWork) role() claim.Role { return recordtest.LineRole(h.from) }

func (h heldWork) stand(t *testing.T, pool *pgxpool.Pool, issue record.Issue) record.Issue {
	t.Helper()
	issue.Phase, issue.Hold = h.from, nil
	if !h.held() {
		seedAt(t, pool, issue, h.from)
		return issue
	}
	seedIssue(t, pool, issue)
	seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer", "tester")
	issue.Phase, issue.Hold = phase.Held, &record.Hold{From: h.from, Reason: h.reason}
	seedAt(t, pool, issue, phase.Held)
	return issue
}

func TestAnOperatorsRetryOfAStoppedTaskIsRefused(t *testing.T) {
	t.Parallel()
	stopped := intake.Refusal{Status: 409, Code: "TASK_STOPPED", Message: "task a of LEGION-208 was stopped by its owner; a later version of the plan that changes the task starts it again at its first step (register_plan), and a task that never started waits for its gate and its line first. This retry changed nothing."}
	for _, h := range heldWorks {
		if h.from != phase.Testing {
			continue
		}
		t.Run(h.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, h.from)
			parent := root.Key
			seedAt(t, pool, record.Issue{Key: heldBeneath, Repo: root.Repo, DefaultBranch: "main", GitHubRepo: root.GitHubRepo, Tree: root.Key, Parent: &parent,
				Project: "LEGION", Title: "a child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Implementing)
			h.stand(t, pool, root)

			result := applyFacts(t, pool, engine)("retry", intake.RestartPhase{Issue: root.Key, Role: h.role()})
			issue := issueOf(t, pool, engine, root.Key)
			starts, held := superviseRowsOf(t, pool, root.Key, "start"), noticesOf(t, pool, root.Key, "held")
			if h.held() {
				want := record.Hold{From: h.from, Reason: h.reason}
				if result.Refusal == nil || result.Refusal.Status != stopped.Status || result.Refusal.Code != stopped.Code || result.Refusal.Message != stopped.Message {
					t.Fatalf("the operator's retry of %s = %+v, want %+v", h.name, result.Refusal, stopped)
				}
				if issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != want || len(starts) != 0 || len(held) != 0 {
					t.Fatalf("the refused retry changed %s: %s with hold %+v, starts %+v, held notices %+v; want held %+v still, nothing started, nobody told",
						root.Key, issue.Phase, issue.Hold, starts, held, want)
				}
				return
			}
			if result.Refusal != nil {
				t.Fatalf("the operator's retry of %s was refused: %+v", h.name, result.Refusal)
			}
			if issue.Phase != h.from || issue.Hold != nil || len(starts) != 1 || starts[0].Role != h.role() {
				t.Fatalf("after the retry %s stands in %s with hold %+v and starts %+v, want %s with its %s started", root.Key, issue.Phase, issue.Hold, starts, h.from, h.role())
			}
		})
	}
}

func TestAStoppedTaskGetsNoWork(t *testing.T) {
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

				engine, logged := loggingEngine()
				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:ready", intake.ClaimReady{Issue: key, Role: h.role(), Launch: 2},
					engine, admissionStub{}); err != nil {
					t.Fatalf("apply the ready: %v", err)
				}
				if got := superviseRequests(t, pool, "start"); len(got) != 0 {
					t.Fatalf("the ready of the %s queued legacy starts %v", h.role(), got)
				}
				if got := noTaskReasons(t, logged); !slices.Equal(got, []string{ReadyNoTaskTaskSynchronized}) {
					t.Fatalf("the ready of the %s gave reasons %q, want task synchronization", h.role(), got)
				}
				h.assertStanding(t, pool, key)
			})
		}
	})

	t.Run("the boot leaves queued workers to task synchronization", func(t *testing.T) {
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

				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				rows := oneStartRowsOf(t, pool, key, engine.now())
				if len(rows) != 0 {
					t.Fatalf("the start rows of %s after the boot = %+v, want none", key, rows)
				}
				h.assertStanding(t, pool, key)
			})
		}
	})
}

func (work heldWork) assertStanding(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	issue := storedIssue(t, pool, key)
	if work.held() {
		want := record.Hold{From: work.from, Reason: work.reason}
		if issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != want {
			t.Fatalf("%s is in %s with hold %+v, want it held with %+v", key, issue.Phase, issue.Hold, want)
		}
	} else if issue.Phase != work.from || issue.Hold != nil {
		t.Fatalf("%s is in %s with hold %+v, want %s with no hold", key, issue.Phase, issue.Hold, work.from)
	}
}
