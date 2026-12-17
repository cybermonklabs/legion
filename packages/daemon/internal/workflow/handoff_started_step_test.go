package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestOnlyAStartedStepOfThisRunCanReportALeftPhase(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"no entry", "entry without task", "started", "empty token", "missing record", "cleared issue", "cleared tree"} {
		t.Run(which, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}
			seedAt(t, pool, issue, issue.Phase)
			token := seedPhaseWorker(t, pool, issue.Key, claim.RoleTester, "")
			// The tester's run of its step raised entry 1 with its task, the durable start
			// (ranUnreported), but where the case names no entry or no task.
			seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: token})
			switch which {
			case "no entry":
			case "entry without task":
				seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: 1}, stepClock)
			default:
				seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: 1, Task: "test this change"}, stepClock)
			}
			if which == "cleared issue" || which == "cleared tree" {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					if which == "cleared tree" {
						return engine.ClearTreeGeneration(t.Context(), tx, issue.Tree, issue.Generation, time.Now())
					}
					return engine.ClearGeneration(t.Context(), tx, issue, time.Now())
				})
				issue.Generation++
				seedAt(t, pool, issue, issue.Phase)
				if _, err := pool.Exec(t.Context(), "update claims set serving_generation = $2 where token = $1", string(token), issue.Generation); err != nil {
					t.Fatal(err)
				}
			}
			fact := intake.HandoffComplete{Generation: issue.Generation, Issue: issue.Key, Role: claim.RoleTester, Claim: token, Summary: "tests pass", Commit: "c0ffee", HandoffRecord: "test-late-1", HandoffVersion: 1, StatesSerial: new(int64(0))}
			if which == "empty token" {
				fact.Claim = ""
			}
			if which == "missing record" {
				fact.HandoffRecord, fact.HandoffVersion = "", 0
			}
			before := reportedOf(t, pool, engine, issue.Key, claim.RoleTester, false)
			apply := applyFacts(t, pool, engine)
			result := apply("first", fact)
			want := "HANDOFF_NOT_CURRENT_PHASE"
			if which == "started" {
				want = ""
			}
			if which == "missing record" {
				want = "HANDOFF_RECORD_REQUIRED"
			}
			if want != "" {
				if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != want {
					t.Fatalf("result = %+v, want 409 %s", result.Refusal, want)
				}
				if after := reportedOf(t, pool, engine, issue.Key, claim.RoleTester, false); !reflect.DeepEqual(after, before) {
					t.Fatalf("refused report changed records:\nbefore %+v\nafter %+v", before, after)
				}
			} else {
				if result.Refusal != nil {
					t.Fatalf("started step refused: %+v", result.Refusal)
				}
				after := reportedOf(t, pool, engine, issue.Key, claim.RoleTester, false)
				if after.issue.Phase != phase.Reviewing || !after.row.Completed() || after.row.HandoffRecord != "test-late-1" || after.row.HandoffVersion != 1 {
					t.Fatalf("late report = %+v", after)
				}
				fact.HandoffRecord = "test-late-2"
				if again := apply("second", fact); again.Refusal == nil || again.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
					t.Fatalf("second report = %+v, want refused", again.Refusal)
				}
			}
			if which == "cleared issue" || which == "cleared tree" {
				// The new generation's start of the tester's step raises its entry, with the task of
				// the new run, on the run it starts.
				raised := entryOf(t, pool, issue.Key, claim.RoleTester).Entry.Entry + 1
				seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: raised, Task: "test the new run"}, stepClock)
				if next := apply("new-start", fact); next.Refusal != nil {
					t.Fatalf("new generation's started step refused: %+v", next.Refusal)
				}
			}
		})
	}
}

func TestAStoppedStepsLateReportNeedsItsStartedRun(t *testing.T) {
	t.Parallel()
	for _, started := range []bool{true, false} {
		name := "started"
		if !started {
			name = "no task"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stoppedAtTesting(t, pool, engine)
			token := seedPhaseWorker(t, pool, root.Key, claim.RoleTester, "")
			if !started {
				// The run of the tester's entry holds no task of it: no step of it was started.
				if _, err := pool.Exec(t.Context(), `update step_starts set entry_task = '' where issue = $1 and role = $2 and entry > 0`,
					root.Key, string(claim.RoleTester)); err != nil {
					t.Fatalf("empty the task of the tester's entry: %v", err)
				}
			}
			before := reportedOf(t, pool, engine, root.Key, claim.RoleTester, true)
			result := applyFacts(t, pool, engine)("late", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester, Claim: token, Summary: "tests pass", Commit: "c0ffee", HandoffRecord: "test-late-1", HandoffVersion: 1, StatesSerial: new(int64(0))})
			want := "HANDOFF_NOT_CURRENT_PHASE"
			if started {
				want = "TASK_STOPPED"
				before.row.LastHandoff = "test-late-1"
			}
			if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != want {
				t.Fatalf("result = %+v, want 409 %s", result.Refusal, want)
			}
			if after := reportedOf(t, pool, engine, root.Key, claim.RoleTester, true); !reflect.DeepEqual(after, before) {
				t.Fatalf("late refusal changed records:\nwant %+v\ngot %+v", before, after)
			}
		})
	}
}
