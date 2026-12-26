package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestADueWorkerBackstopUsesOnlyTheExactCurrentTaskCustody(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"current task", "different process and session", "different session", "backstop predates the current process", "unbound task", "historical worker"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			w, pool, _ := wakeRuntime(t)
			const issue, task, attempt = "LEGION-208", "authored-build", "747d183e-25bf-4752-8210-e39d433a1a1d"
			putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: issue, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Project: "LEGION", Tree: issue, Title: "A released worker", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
			token := secondAgentToken(t, issue, claim.RoleImplementer)
			now := time.Now().UTC().Truncate(time.Microsecond)
			at := now.Add(-time.Hour)
			held := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
				Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased, Session: "original-worker"}
			held.LastReady = at.Add(-time.Minute)
			if mode == "backstop predates the current process" {
				held.LastReady = at.Add(time.Minute)
			}
			if err := w.idleStore.PutClaim(ctx, held); err != nil {
				t.Fatal(err)
			}
			seedStepWorker(t, pool, issue, claim.RoleImplementer, token)
			var saved store.SavedTaskLaunch
			if mode != "historical worker" {
				take, err := w.idleStore.ReserveTaskTake(ctx, issue, task, 1)
				if err != nil {
					t.Fatal(err)
				}
				if err := w.idleStore.RecordTaskTake(ctx, take, attempt); err != nil {
					t.Fatal(err)
				}
				saved, err = w.idleStore.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, token)
				if err != nil {
					t.Fatal(err)
				}
				if mode != "unbound task" {
					if err := w.idleStore.RecordTaskSession(ctx, saved, held.Session); err != nil {
						t.Fatal(err)
					}
					if err := w.idleStore.BindTaskProcess(ctx, saved, held.Generation); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "different process and session" {
					held.Generation = 2
				}
				if mode == "different process and session" || mode == "different session" {
					held.Session = "another-worker"
					if err := w.idleStore.PutClaim(ctx, held); err != nil {
						t.Fatal(err)
					}
				}
			} else if _, err := pool.Exec(ctx, `insert into workflow_report_launches (issue, run, launch, claim, role, session, binding_id)
				values ($1, $2::uuid, 1, $3, $4, $5, '6f674680-2844-4650-a19e-04099862c6b1')`,
				issue, attempt, token, held.Role, held.Session); err != nil {
				t.Fatalf("retain the earlier worker's report launch: %v", err)
			}
			if _, _, err := w.idleStore.RecordPodRelease(ctx, store.PodRelease{Project: "legion", Issue: issue, Generation: 1,
				Roles: []string{string(held.Role)}, At: at}); err != nil {
				t.Fatal(err)
			}
			if err := w.idleStore.ArmPodBackstop(ctx, store.PodWakeBackstop{Project: "legion", Issue: issue, Claim: token, Role: held.Role,
				ArmedAt: at, DueAt: now.Add(-time.Minute)}); err != nil {
				t.Fatal(err)
			}
			rows, err := w.idleStore.DuePodBackstops(ctx, "legion", now)
			if err != nil || len(rows) != 1 || rows[0].Claim != token {
				t.Fatalf("due wake = %+v, %v, want one for %s", rows, err, token)
			}
			id := rows[0].ID
			podRecords, err := w.idleStore.PodRecordsOf("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			witness := &wakePositionalReadWitness{Store: record.NewStore()}
			records := projectRecords{Store: witness, project: "LEGION", wake: w.wakeOutbox, log: quietLogger()}
			w.handlers = []intake.Handler{workflow.New(records, workflow.Config{Project: "LEGION", Pods: podRecords, Linger: time.Hour}, quietLogger(), workflowtest.Core)}
			var proofs, applied atomic.Int32
			var authority atomic.Int32
			authority.Store(http.StatusServiceUnavailable)
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				rw.Header().Set("Content-Type", "application/json")
				switch req.URL.Path {
				case "/api/v2/issues/" + issue + "/runs/" + attempt + "/launches/1":
					proofs.Add(1)
					if req.Method != http.MethodGet || req.URL.Query().Get("task") != task ||
						req.Header.Get("X-Dispatch-Task-Session") != "original-worker" ||
						req.Header.Get("X-Dispatch-Task-Team") != saved.TeamRun || req.Header.Get("X-Dispatch-Task-Binding") != saved.BindingID {
						t.Errorf("wake supplied authority for a different launch: %s %s", req.Method, req.URL)
						rw.WriteHeader(http.StatusBadRequest)
						return
					}
					switch status := int(authority.Load()); status {
					case http.StatusServiceUnavailable:
						rw.WriteHeader(status)
						return
					case http.StatusConflict:
						rw.WriteHeader(status)
						_ = json.NewEncoder(rw).Encode(map[string]string{"code": "RUN_REPORT_CONFLICT", "error": "the run or launch is not current"})
						return
					}
					_ = json.NewEncoder(rw).Encode(map[string]bool{"eligible": true})
				case "/api/v2/issues/" + issue + "/workflow":
					_ = json.NewEncoder(rw).Encode(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 3,
						Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, TeamRun: saved.TeamRun, Current: true}}})
				default:
					t.Errorf("unexpected Dispatch wake request: %s %s", req.Method, req.URL)
					rw.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			w.dispatch, w.dispatchProject = client, "LEGION"
			w.taskIssues, err = newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
				if hint.Issue != issue || !hint.Reload || len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != attempt {
					return fmt.Errorf("wake read the wrong task workflow: %+v, %+v", hint, snapshot)
				}
				if applied.Add(1) == 1 {
					return errors.New("Dispatch's task reread could not apply")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			check := func(fired bool, starts int) {
				t.Helper()
				var got bool
				if err := pool.QueryRow(ctx, `select fired from pod_wake_backstops where id = $1`, id).Scan(&got); err != nil {
					t.Fatalf("read the original backstop: %v", err)
				}
				var count int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'wakeKind' = $2`, issue, pods.WakeBackstop).Scan(&count); err != nil {
					t.Fatalf("count legacy wake starts: %v", err)
				}
				if got != fired || count != starts {
					t.Fatalf("original backstop fired=%t with %d legacy starts, %d positional reads, %d proof calls, and %d applied task reads; want fired=%t with %d legacy starts",
						got, count, witness.reads, proofs.Load(), applied.Load(), fired, starts)
				}
			}
			w.fireDueBackstops(ctx, now)
			if mode == "historical worker" {
				check(true, 1)
				if wake := backstopWokeClaim(t, pool); wake != token || witness.reads == 0 || proofs.Load() != 0 || applied.Load() != 0 {
					t.Fatalf("historical wake = %s, positional reads %d, proof calls %d, task reads %d; want %s through its original route",
						wake, witness.reads, proofs.Load(), applied.Load(), token)
				}
				return
			}
			if mode != "current task" {
				settled := mode != "unbound task"
				check(settled, 0)
				if settled {
					rows, err := w.idleStore.DuePodBackstops(ctx, "legion", now)
					if err != nil || len(rows) != 0 {
						t.Fatalf("settled stale wake %d reappeared: %+v, %v", id, rows, err)
					}
				}
				w.fireDueBackstops(ctx, now)
				check(settled, 0)
				if proofs.Load() != 0 || applied.Load() != 0 || witness.reads != 0 {
					t.Fatalf("ineligible custody yielded %d exact proof calls, %d applied reads and %d positional reads, want zero", proofs.Load(), applied.Load(), witness.reads)
				}
				return
			}
			check(false, 0)
			if proofs.Load() != 1 || applied.Load() != 0 {
				t.Fatalf("unavailable proof got %d proof calls and %d applied reads, want one and zero", proofs.Load(), applied.Load())
			}
			authority.Store(http.StatusConflict)
			w.fireDueBackstops(ctx, now)
			check(false, 0)
			if proofs.Load() != 2 || applied.Load() != 0 {
				t.Fatalf("not-ready proof got %d proof calls and %d applied reads, want two and zero", proofs.Load(), applied.Load())
			}
			authority.Store(http.StatusOK)
			w.fireDueBackstops(ctx, now)
			check(false, 0)
			w.fireDueBackstops(ctx, now)
			check(true, 0)
			w.fireDueBackstops(ctx, now)
			if proofs.Load() != 4 || applied.Load() != 2 || witness.reads != 0 {
				t.Fatalf("task wake got %d proof calls, %d applied reads and %d positional reads, want four, two and zero", proofs.Load(), applied.Load(), witness.reads)
			}
		})
	}
}

type wakePositionalReadWitness struct {
	record.Store
	reads int
}

func (r *wakePositionalReadWitness) RunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (record.Run, bool, error) {
	r.reads++
	return r.Store.RunOfClaim(ctx, tx, issue, generation, token)
}

func (r *wakePositionalReadWitness) StepStands(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, at phase.Phase, task string) (bool, error) {
	r.reads++
	return r.Store.StepStands(ctx, tx, issue, generation, token, at, task)
}
