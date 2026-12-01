package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// failedOwner is the harness with the operator's server applying facts to the daemon's own
// workflow engine, and LEGION-208's architect, the owner of its task, failed: the runtime refused
// every launch of it. at seeds the issue the claim owns.
func failedOwner(t *testing.T, at func(t *testing.T, h *harness)) *harness {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: records, Releaser: h.runtime, Trees: h.store, Handlers: []intake.Handler{engine},
	}).Handler
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptSpawn(refused, refused, refused)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("spawn of an architect whose every launch the runtime refused = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	if got := h.stored(architectToken).State; got != supervise.StateFailed {
		t.Fatalf("the owner is %s, want failed", got)
	}
	at(t, h)
	return h
}

// ownerStepsOf is each owner-step notice issue's outbox holds, in row order.
func ownerStepsOf(t *testing.T, h *harness, issue string) []record.Notice {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = $2 order by id`,
		issue, string(record.OwnerStepNotice))
	if err != nil {
		t.Fatalf("read the owner-steps of %s: %v", issue, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the owner-steps of %s: %v", issue, err)
	}
	notices := make([]record.Notice, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &notices[i]); err != nil {
			t.Fatalf("decode an owner-step of %s: %v", issue, err)
		}
	}
	return notices
}

// defaultAcceptance is the place of the default steps' acceptance of an issue with no plan rows,
// `acceptance:owner`, the fifth of the default steps (config.DesignGateRootIssues).
var defaultAcceptance = record.StepPlace{Task: "default", Kind: "step", Place: 5}

// openUncountedAcceptance opens the run of key's default acceptance that no start of this release
// counted, at the count 0, as the daemon's boot opens the run an earlier release started
// (record.Store.OpenUncountedStep, workflow's OpenUncountedRuns), with the owner as its agent.
func openUncountedAcceptance(t *testing.T, h *harness, key string) {
	t.Helper()
	generation := issueGeneration(t, h, key)
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		opened, err := record.NewStore().OpenUncountedStep(ctx, tx, key, defaultAcceptance, func(starts int64) record.StepRecord {
			return record.StepRecord{Task: defaultAcceptance.Task, Kind: defaultAcceptance.Kind, Step: defaultAcceptance.Place,
				Agent: string(architectToken), Generation: generation}
		})
		if err == nil && !opened {
			err = errors.New("the store holds the run counted")
		}
		return err
	}); err != nil {
		t.Fatalf("open the uncounted run of %s's default acceptance: %v", key, err)
	}
}

// retryTaskSays is what the task of every retry of a phase says (workflow's restartPhase): the
// owner's retried step is told with it.
const retryTaskSays = "the operator retried this phase's worker"

// The operator's retry of the owner's failed claim while its issue stands at a step of its own
// relaunches the claim and tells the owner its step again, with the retry's task, and answers 202,
// as a retry that restarts a phase answers: at `tester:owner`, one more owner-step, none being
// queued before it; and at its open default acceptance `acceptance:owner` of an issue with no plan
// rows, whose run is the uncounted one the upgrade opened (run 0), exactly one owner-step of that
// run. ownersOwnPlace reads the owner's place (record.Issue.OwnersPlace), which holds at the
// default acceptance, where the issue's place role is empty.
//
// The controls: the owner's retry where its issue stands at admitted, which is no step of its own:
// the claim is relaunched through its machine alone, answered 202 once its start is written
// launching (startUnderWay), and no owner-step is queued; and ownersOwnPlace reading the place role
// alone (PlaceRole == claim.RoleArchitect), which reads no owner's place at the default acceptance,
// relaunches the claim through its machine alone and queues no owner-step there.
func TestTheOperatorsRetryOfAFailedOwnerAtItsStepTellsItTheStepAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		at         func(t *testing.T, h *harness)
		status     int
		ownerSteps int
		run        *record.NoticeStep
	}{
		{name: "at its own step tester:owner", at: func(t *testing.T, h *harness) {
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedOwnerPlan(t, h, "LEGION-208", "tester:owner", stepAt(1))
		}, status: http.StatusAccepted, ownerSteps: 1},
		{name: "at its default acceptance with no plan rows, at its uncounted run", at: func(t *testing.T, h *harness) {
			seedIssueAt(t, h, "LEGION-208", phase.Accepting)
			openUncountedAcceptance(t, h, "LEGION-208")
		}, status: http.StatusAccepted, ownerSteps: 1, run: &record.NoticeStep{Task: defaultAcceptance.Task, Kind: defaultAcceptance.Kind,
			Place: defaultAcceptance.Place, Starts: 0}},
		{name: "at admitted", at: func(t *testing.T, h *harness) {
			seedIssueAt(t, h, "LEGION-208", phase.Admitted)
		}, status: http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := failedOwner(t, tc.at)
			spawns := len(h.runtime.CallsOf("Spawn"))

			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/retry", nil)

			if recorder.Code != tc.status {
				t.Fatalf("retry of the failed owner = %d, want %d; body %s", recorder.Code, tc.status, recorder.Body)
			}
			told := ownerStepsOf(t, h, "LEGION-208")
			if len(told) != tc.ownerSteps {
				t.Fatalf("the retry queued the owner-steps %+v, want %d", told, tc.ownerSteps)
			}
			for _, notice := range told {
				if !strings.Contains(notice.Reason, retryTaskSays) {
					t.Fatalf("the retry's owner-step holds the task %q, want the retry's, which says %q", notice.Reason, retryTaskSays)
				}
				if tc.run != nil && (notice.OwnerStep == nil || *notice.OwnerStep != *tc.run) {
					t.Fatalf("the retry's owner-step tells the run %+v, want %+v", notice.OwnerStep, *tc.run)
				}
			}
			if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
				t.Fatalf("the retry made %d spawns, want one more than the %d before it: the owner is relaunched", got, spawns)
			}
		})
	}
}

// seedOwnerPlan writes the plan of key, at the generation its record is on, as its one task a whose
// steps are words (`role` or `role:key`, each one of Legion's roles of a step, with that role's
// type), with the task running at place: the store reads key's running role as the claim that
// works that place, the architect where the owner does it. Each step's agent is named as the
// daemon names it when it stores a plan (record.NameAgents), since a stored step's name is read
// from that column alone.
func seedOwnerPlan(t *testing.T, h *harness, key, words string, place record.TaskPlace) {
	t.Helper()
	named, err := plan.ParseSteps(words)
	if err != nil {
		t.Fatalf("parse the steps %q: %v", words, err)
	}
	generation := issueGeneration(t, h, key)
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, len(named))
	for i, step := range named {
		steps[i] = record.PlanStep{Issue: key, Generation: generation, Task: "a", Position: i + 1, Role: step.Role,
			Type: roles[step.Role].Type, AgentKey: step.Key}
	}
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, key, generation, "a", place, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan %q of %s at %+v: %v", words, key, place, err)
	}
}

// stepAt is the task's place of step from 1.
func stepAt(position int) record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: position}
}
