package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type pausedNativeStart struct {
	token   claim.Token
	armed   atomic.Bool
	entered chan struct{}
	proceed chan struct{}
	checked chan error
	starts  atomic.Int32
}

func newPausedNativeStart() *pausedNativeStart {
	return &pausedNativeStart{entered: make(chan struct{}, 1), proceed: make(chan struct{}), checked: make(chan error, 1)}
}

type pauseAtTaskPreparation struct {
	*sandbox.Runtime
	start *pausedNativeStart
}

func (r pauseAtTaskPreparation) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Spawn(ctx, r.prepare(spec))
	r.countStart(spec, err)
	return loc, err
}

func (r pauseAtTaskPreparation) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Resume(ctx, prev, r.prepare(spec))
	r.countStart(spec, err)
	return loc, err
}

func (r pauseAtTaskPreparation) countStart(spec runtime.SpawnSpec, err error) {
	if spec.Claim == r.start.token && err == nil {
		r.start.starts.Add(1)
	}
}

func (r pauseAtTaskPreparation) prepare(spec runtime.SpawnSpec) runtime.SpawnSpec {
	start := r.start
	prepare := spec.PrepareTaskPodStart
	if spec.Claim == start.token && prepare != nil {
		spec.PrepareTaskPodStart = func(ctx context.Context, loc runtime.Locator) error {
			if !start.armed.CompareAndSwap(true, false) {
				return prepare(ctx, loc)
			}
			start.entered <- struct{}{}
			select {
			case <-start.proceed:
			case <-ctx.Done():
				return ctx.Err()
			}
			err := prepare(ctx, loc)
			start.checked <- err
			return err
		}
	}
	return spec
}

func TestAProjectPauseAtTaskPreparationStartsTheSameTaskOnResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{{name: "resume"}, {name: "restart during pause", restart: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const seed = "waiting"
			window := newPausedNativeStart()
			window.armed.Store(true)
			rig := newIdleRigWith(t, idleRigOptions{
				BeforeBoot: func(r *idleWakeRig) { window.token = r.token(r.issue(seed)) },
				wrapRuntime: func(rt *sandbox.Runtime) runtime.Runtime {
					return pauseAtTaskPreparation{Runtime: rt, start: window}
				},
			}, idleRigSeed{name: seed, roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
			issue := rig.issue(seed)
			testwait.Receive(t, "the actual Sandbox preparation to reach the late launch check", window.entered)
			starting := rig.api.claim(window.token)
			if starting.State != string(api.ClaimStarting) || starting.Locator != nil {
				t.Fatalf("the claim before the pause is %s with locator %v, want starting without a process", starting.State, starting.Locator)
			}
			type binding struct {
				id         string
				number     uint64
				generation uint64
				located    bool
			}
			launch := func() binding {
				t.Helper()
				var row binding
				if err := rig.pool.QueryRow(t.Context(), `select binding_id::text, launch, process_generation, process_locator is not null
					from task_agent_launches where claim_token = $1 order by launch desc limit 1`, window.token).
					Scan(&row.id, &row.number, &row.generation, &row.located); err != nil {
					t.Fatal(err)
				}
				return row
			}
			before := launch()
			if before.id == "" || before.number == 0 || before.generation != 0 || before.located {
				t.Fatalf("the launch before the pause is %+v, want a reservation without a process", before)
			}
			revision := func() int64 {
				rig.board.mu.Lock()
				defer rig.board.mu.Unlock()
				return rig.board.lastSeq(issue.key)
			}
			seq := revision()
			if status, _ := rig.operatorPost("before the launcher starts", "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "hold the start"}); status != http.StatusOK {
				t.Fatalf("project pause answered %d", status)
			}
			close(window.proceed)
			if err := testwait.Receive(t, "the held preparation to be refused", window.checked); !errors.Is(err, errTaskLaunchHeld) || !strings.Contains(err.Error(), string(taskWorkPaused)) {
				t.Fatalf("the late task check returned %v, want the project pause", err)
			}
			assertHeld := func() {
				t.Helper()
				idleRigEventually(t, "the claim queued behind the pause", func() bool {
					c := rig.api.claim(window.token)
					return c.State == string(api.ClaimQueued) && c.Locator == nil
				})
				if held, c := launch(), rig.api.claim(window.token); held != before || c.Budgets != starting.Budgets ||
					window.starts.Load() != 0 || rig.agents.role(issue.key, string(issue.role)).Registered != 0 || revision() != seq {
					t.Fatalf("held launch %+v, budget %+v, %d starts and revision %d, want %+v with budget %+v, no starts and revision %d",
						held, c.Budgets, window.starts.Load(), revision(), before, starting.Budgets, seq)
				}
			}
			assertHeld()
			if tc.restart {
				boot := awaitDaemonBootSettled(t, rig.pool, rig.cfg.Project, 0)
				rig.stopDaemon()
				rig.boot()
				awaitDaemonBootSettled(t, rig.pool, rig.cfg.Project, boot)
				assertHeld()
			}
			if status, _ := rig.operatorPost("resume the held start", "/legion/v1/operator/project/resume", nil); status != http.StatusOK {
				t.Fatalf("project resume answered %d", status)
			}
			rig.awaitResumed(issue, 1)
			idleRigEventually(t, "the resumed task to finish its first turn", func() bool {
				return rig.api.claim(window.token).LastTurnEnd != nil
			})
			after, c := launch(), rig.api.claim(window.token)
			sessionRecorded := seq + 1
			if after.id != before.id || after.number != before.number || after.generation != c.Generation || !after.located || c.Budgets != starting.Budgets ||
				window.starts.Load() != 1 || rig.agents.role(issue.key, string(issue.role)).Registered != 1 || revision() != sessionRecorded {
				t.Fatalf("after resume launch %+v, budget %+v, starts %d and revision %d, want reservation %+v started once at claim generation %d, budget %+v and revision %d",
					after, c.Budgets, window.starts.Load(), revision(), before, c.Generation, starting.Budgets, sessionRecorded)
			}
			t.Logf("launch %d binding %s started once at generation %d after resume, with unchanged budget, and its session moved the issue from revision %d to %d",
				after.number, after.id, after.generation, seq, sessionRecorded)
		})
	}
}
