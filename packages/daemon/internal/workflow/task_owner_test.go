package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Each task notice producer addresses a part's owner from the task it acts for, not the issue's
// architect or another task of the plan. Siblings share their parent's sub-owner; a nested part
// reaches its immediate parent's sub-owner, on this issue rather than its tree root. Default and
// top-level notices leave To empty for the delivery-time owner walk. The controller receives no
// copy. The control is the producers calling notice directly: every part's To is empty,
// including the worker-died beside a failed claim's held notice.
func TestEachNoticeAboutAPartGoesToItsTasksSubOwner(t *testing.T) {
	t.Parallel()
	for _, recipient := range []struct {
		name, task, parent string
		owner              claim.Agent
		noPlan             bool
	}{
		{name: "first sibling", task: "f1", parent: "f", owner: "sub-owner-f"},
		{name: "second sibling", task: "f2", parent: "f", owner: "sub-owner-f"},
		{name: "nested part", task: "f1a", parent: "f1", owner: "sub-owner-f1"},
		{name: "another parents part", task: "g1", parent: "g", owner: "sub-owner-g"},
		{name: "top-level task", task: "top"},
		{name: "default without plan rows", task: defaultTask, noPlan: true},
	} {
		t.Run(recipient.name, func(t *testing.T) {
			for _, producer := range []string{"review cap", "failed claim", "lost session", "forgotten session"} {
				t.Run(producer, func(t *testing.T) {
					pool := migratedPool(t)
					engine := definingAgents(stepEngine(nil))
					stepRoot(t, pool, phase.Implementing)
					issue := stepChild(t, pool, "LEGION-209", phase.Reviewing, nil)
					agent := claim.Agent("reviewer")
					var to claim.Token
					if recipient.owner != "" {
						to = agentClaim(t, issue.Key, recipient.owner)
					}
					if !recipient.noPlan {
						// A part's owner comes from stored PartOf independently of its parent's place.
						tasks := []planTask{
							{id: "f", owner: "architect", state: record.TaskWaiting},
							{id: "g", owner: "planner", state: record.TaskWaiting},
							{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
						}
						for _, sibling := range []string{"f1", "f2"} {
							if sibling == recipient.task {
								continue
							}
							parent := planTask{id: sibling, partOf: "f", state: record.TaskWaiting}
							if sibling == recipient.parent {
								parent.owner = "architect"
							}
							tasks = append(tasks, parent)
						}
						agent = "reviewer-2"
						tasks = append(tasks, planTask{id: recipient.task, partOf: recipient.parent,
							steps: []string{"implementer:work", "reviewer:review"}, agents: []claim.Agent{"implementer-2", agent},
							state: record.TaskRunning, place: stepPlace(2)})
						seedTasks(t, pool, issue.Key, issue.Generation, tasks...)
						// The role row belongs to a different running task. A claim's producer must
						// use scopeOfAgent's task, not the first task or the role row's task.
						seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer,
							Claim: agentClaim(t, issue.Key, "reviewer"), StepTask: "a", StepPlace: 2})
					} else {
						seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer,
							Claim: agentClaim(t, issue.Key, agent)})
					}

					var wantNotices []record.Notice
					switch producer {
					case "review cap":
						onTask(t, pool, engine, issue.Key, recipient.task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							for range 3 {
								if err := engine.recordRound(ctx, tx, s.issue, s.walk, nil, nil); err != nil {
									return err
								}
							}
							return nil
						})
						wantNotices = []record.Notice{{Kind: "pr-blocked", Role: claim.RoleArchitect, To: to}}
					case "failed claim":
						fact := failedClaimOf(t, issue.Key, claim.RoleReviewer, agent)
						applyRefusingNothing(t, pool, engine, fact)
						if !recipient.noPlan {
							tasks := tasksOf(t, pool, engine, issue.Key)
							assertHeld(t, tasks, recipient.task, stepPlace(2), "")
							assertRuns(t, tasks, "a", stepPlace(2))
						}
						wantNotices = []record.Notice{
							{Kind: "held", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to},
							{Kind: "worker-died", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to},
						}
					case "lost session", "forgotten session":
						fact := intake.SessionLost{Issue: issue.Key, Role: claim.RoleReviewer, Claim: agentClaim(t, issue.Key, agent),
							Session: "earlier-session", Detail: "the recorded session is unavailable"}
						kind := record.NoticeKind("session-lost")
						if producer == "forgotten session" {
							fact.Cause, kind = supervise.SessionLossNotResumedByID, "session-forgotten"
						}
						applyRefusingNothing(t, pool, engine, fact)
						wantNotices = []record.Notice{{Kind: kind, Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					}

					var gotNotices []record.Notice
					for _, row := range issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindNotice)) {
						payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Issue: issue.Key, Kind: record.OutboxKindNotice, Payload: row.payload})
						if err != nil {
							t.Fatal(err)
						}
						gotNotices = append(gotNotices, payload.(record.Notice))
					}
					if len(gotNotices) != len(wantNotices) {
						t.Errorf("queued %d notices, want %d", len(gotNotices), len(wantNotices))
					}
					for i, want := range wantNotices {
						if i >= len(gotNotices) {
							break
						}
						got := gotNotices[i]
						if got.Kind != want.Kind || got.Role != want.Role || got.Phase != want.Phase || got.To != want.To {
							t.Errorf("notice %d routes kind=%s role=%s phase=%s To=%q, want kind=%s role=%s phase=%s To=%q for task %s",
								i, got.Kind, got.Role, got.Phase, got.To, want.Kind, want.Role, want.Phase, want.To, recipient.task)
						}
					}
					if got := controllerNoticesOn(t, pool, issue.Key); len(got) != 0 {
						t.Errorf("the controller received %v, want no copy of these task notices", got)
					}
				})
			}
		})
	}

	t.Run("owner read errors propagate", func(t *testing.T) {
		readErr := errors.New("cannot read the task owner plan")
		for _, missing := range []bool{false, true} {
			t.Run(fmt.Sprintf("missing task %t", missing), func(t *testing.T) {
				pool := migratedPool(t)
				engine := stepEngine(nil)
				issue := stepRoot(t, pool, phase.Reviewing)
				seedTasks(t, pool, issue.Key, issue.Generation,
					planTask{id: "f1", partOf: "f", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
						state: record.TaskRunning, place: stepPlace(2)})
				var scope TaskScope
				onTask(t, pool, engine, issue.Key, "f1", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
					scope = s
					return nil
				})
				failed := &noticeOwnerPlanStore{Store: engine.store, err: readErr}
				if missing {
					failed.err = nil
					failed.plan = &record.StoredPlan{Version: record.PlanVersion{Issue: issue.Key, Generation: issue.Generation}, Tasks: []record.PlanTask{{Task: "another"}}}
				}
				engine.store, engine.cfg.ReviewRoundCap = failed, 1
				err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
					return engine.recordRound(ctx, tx, scope.issue, scope.walk, nil, nil)
				})
				if missing {
					if err == nil || !strings.Contains(err.Error(), "task f1") || !strings.Contains(err.Error(), "no such task") {
						t.Errorf("the cap with a missing task returned %v, want the missing-task error", err)
					}
				} else if !errors.Is(err, readErr) {
					t.Errorf("the cap returned %v, want the plan-read error %v", err, readErr)
				}
				if got := issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindNotice)); len(got) != 0 {
					t.Errorf("the failed owner read queued %d notices, want the whole transaction rolled back", len(got))
				}
				if got := messageBodies(t, pool); len(got) != 0 {
					t.Errorf("the failed owner read posted %q, want no issue message", got)
				}
			})
		}
	})
}

// noticeOwnerPlanStore fails only the owner lookup of a producer whose scope was already read.
// Counts and outbox writes still use PostgreSQL, so a returned error must roll them back together.
type noticeOwnerPlanStore struct {
	record.Store
	plan *record.StoredPlan
	err  error
}

func (s *noticeOwnerPlanStore) Plan(context.Context, pgx.Tx, string, uint64) (*record.StoredPlan, error) {
	return s.plan, s.err
}
