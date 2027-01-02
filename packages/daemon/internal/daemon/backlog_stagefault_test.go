//go:build legion_stagefault

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Not parallel: the staging daemon has one active fault file.
func TestBacklogFaultOmitsOnlyTheFirstSuccessfulReconciliation(t *testing.T) {
	const root = "LEGION-405"
	for _, source := range []string{"issue_queue", "listed_status"} {
		for _, omit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/omit=%t", source, omit), func(t *testing.T) {
				r := newStopProofRig(t, record.Issue{Key: root, Tree: root, Phase: phase.Implementing, Generation: 1,
					Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
				worker := mustClaimToken(t, root, claim.RoleImplementer)
				if _, err := r.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $2, 'implementer', 1, 'fixture', '', 'idle', 0, 0, 0, 0)`, string(worker), root); err != nil {
					t.Fatal(err)
				}
				r.event(root, "issue.created", stopProofPerson, "in_progress", "status", nil)
				r.event(root, "issue.updated", stopProofPerson, "backlog", "status", nil)
				r.queue.work.taskIssues = r.queue
				r.shows(root, "backlog", "")
				var stored struct {
					ID  int64     `json:"id"`
					Seq int64     `json:"seq"`
					At  time.Time `json:"created_at"`
				}
				if err := json.Unmarshal(r.board.log[root][1], &stored); err != nil || stored.ID == 0 || stored.Seq != 2 || stored.At.IsZero() {
					t.Fatalf("the fixture's committed stop has no source: %+v, %v", stored, err)
				}
				r.snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "backlog", IssueRevision: 2,
					Changed: &dispatch.WorkflowPeopleSource{EventID: stored.ID, Sequence: stored.Seq, At: stored.At, Actor: stopProofPerson}}}
				path := filepath.Join(t.TempDir(), "faults.json")
				if err := os.WriteFile(path, fmt.Appendf(nil, `{"backlog_freeze":{"issue":%q,"dispatch_seq":2,"omit_first_stop":%t}}`, root, omit), 0o600); err != nil {
					t.Fatal(err)
				}
				log := &testlog.Buffer{}
				stagefault.SetActive(stagefault.New(path, slog.New(slog.NewJSONHandler(log, nil))))
				t.Cleanup(func() { stagefault.SetActive(nil) })
				reconcile := func() {
					t.Helper()
					if source == "issue_queue" {
						r.deliver("read the issue from Dispatch after recovery", nativeLifecycleHint(root, 2))
					} else {
						fact := intake.DispatchIssue{Key: root, Seq: 2, Status: "backlog", Rank: "U", HandedOver: true}
						if err := r.queue.work.applyUnseenListedStatus(t.Context(), fact); err != nil {
							t.Fatal(err)
						}
					}
				}
				reconcile()
				first := readIssue(t, r.pool, root)
				stopsAtFirstRead := first.StoppedBy == root && first.StopSeq == 2
				if stopsAtFirstRead == omit {
					t.Fatalf("first read stopped=%t, omit_first_stop=%t: %+v", stopsAtFirstRead, omit, first)
				}
				if omit {
					t.Logf("the first-read stop assertion rejected the omitted stop: status=%s stop_source=%q", first.Status, first.StoppedBy)
				}
				reconcile()
				if got := readIssue(t, r.pool, root); got.StoppedBy != root || got.StopSeq != 2 {
					t.Fatalf("the next reconciliation did not stop the same issue: %+v", got)
				}
				var row int64
				if err := r.pool.QueryRow(t.Context(), `select id from outbox where issue = $1 and payload->>'op' = 'end_session' and payload->>'claim' = $2`, root, string(worker)).Scan(&row); err != nil {
					t.Fatalf("read the exact claim stop queued by reconciliation: %v", err)
				}
				stopCtx := stagefault.WithBacklogStopRow(t.Context(), root, worker, row)
				if seq, event, bound := stagefault.BacklogStopIdentity(stopCtx, root, worker); seq != stored.Seq || event != stored.ID || bound != row {
					t.Fatalf("stop row %d carries (%d, %d, %d), want (%d, %d, %d)", row, seq, event, bound, stored.Seq, stored.ID, row)
				}
				trace := log.String()
				if strings.Count(trace, `"msg":"stagefault: backlog observed"`) != 1 ||
					!strings.Contains(trace, fmt.Sprintf(`"dispatch_event":%d`, stored.ID)) || !strings.Contains(trace, `"source":"`+source+`"`) {
					t.Fatalf("want one independent trace of the original committed event from %s, got %s", source, trace)
				}
			})
		}
	}
}

// Not parallel: the staging daemon has one active fault file.
func TestBacklogHeldStartUsesTheOriginalOutboxRowAndRealLauncher(t *testing.T) {
	const root = "LEGION-405"
	for _, permit := range []bool{false, true} {
		t.Run(fmt.Sprintf("permit=%t", permit), func(t *testing.T) {
			ctx := t.Context()
			original := record.Issue{Key: root, Tree: root, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true}
			r := newStopProofRig(t, original)
			st := outboxTreeStore(t, r.pool, root)
			worker := mustClaimToken(t, root, claim.RoleImplementer)
			log := &testlog.Buffer{}
			logger := slog.New(slog.NewJSONHandler(log, nil))
			workDir := t.TempDir()
			pidFile := filepath.Join(workDir, "worker.pid")
			executable := filepath.Join(workDir, "worker")
			if err := os.WriteFile(executable, fmt.Appendf(nil, "#!/bin/sh\nprintf '%%s\\n' \"$$\" > %q\nexec /bin/sleep 90\n", pidFile), 0o700); err != nil {
				t.Fatal(err)
			}
			name := sandbox.SandboxName(worker)
			cluster := newIssueSandboxAPI(suspendedTaskSandbox(name, "fixture-sandbox", root))
			cluster.reportSuspensions()
			opts := issueSandboxOptions(t, st, logger)
			opts.Tools.Legion, opts.BootTimeout = executable, 5*time.Second
			pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts)
			if err != nil {
				t.Fatal(err)
			}
			listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) {
				return "", 0, false, false, nil
			}, stream.Options{RPCTimeout: 5 * time.Second, Log: logger})
			if err != nil {
				t.Fatal(err)
			}
			listener.SetLauncherResolver(pods.LauncherResolver())
			life, stop := context.WithCancel(ctx)
			t.Cleanup(stop)
			results := make(chan chan error, 5)
			private, git := t.TempDir(), t.TempDir()
			cluster.onPodReady = func(name, uid string, roles map[string]string) {
				if key := roles[string(claim.RoleImplementer)]; key != "" {
					done := make(chan error, 1)
					results <- done
					go func() {
						done <- launcher.Run(life, launcher.Config{Connect: listener.Addr(), Token: key, Sandbox: name,
							Role: string(claim.RoleImplementer), PodUID: uid, PrivateDir: private, StateHome: private,
							GHDir: git, StopGrace: time.Second})
					}()
				}
			}
			cluster.run(t)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			onTheClaimsStore(sup, st, false)
			sup.deps.Runtime = pods
			specs := recoveredTaskSpecs(t, "legion", ghrepo.MustParse("acme/widgets"))
			specs.backendFor = func(claim.Role) runtime.Backend { return runtime.BackendOmp }
			sup.deps.Specs = specs
			now := time.Now().UTC()
			out := &outbox{dispatchProject: "LEGION", project: "legion", pool: r.pool, records: r.records, trees: st,
				supervisor: sup, dispatch: r.board, now: func() time.Time { return now }, log: logger}
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, root, record.SuperviseRequest{
				Op: "start", Tree: root, Role: claim.RoleImplementer, Generation: original.GenerationOf("start", claim.RoleImplementer),
			}, now))
			rows, err := out.listDue(ctx, root, []record.OutboxKind{record.OutboxKindSupervise}, now)
			if err != nil || len(rows) != 1 {
				t.Fatalf("need exactly one durable pre-move start: %v %v", rows, err)
			}
			row := rows[0]
			arm := func(action string) {
				t.Helper()
				data := fmt.Appendf(nil, `{"backlog_freeze":{"issue":%q,"dispatch_seq":2,"permit_held_start":%t,"hold_start":{"outbox_row":%d,"claim":%q,"action":%q}}}`,
					root, permit, row.ID, worker, action)
				if err := os.WriteFile(filepath.Join(workDir, "faults.json"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			arm("hold")
			stagefault.SetActive(stagefault.New(filepath.Join(workDir, "faults.json"), logger))
			t.Cleanup(func() { stagefault.SetActive(nil) })
			if err := out.runRow(ctx, row); err != nil {
				t.Fatal(err)
			}
			if got, err := out.listDue(ctx, root, []record.OutboxKind{record.OutboxKindSupervise}, now); err != nil || len(got) != 0 {
				t.Fatalf("the held row is still due before its retry: %v %v", got, err)
			}
			r.event(root, "issue.created", stopProofPerson, "in_progress", "status", nil)
			r.event(root, "issue.updated", stopProofPerson, "backlog", "status", nil)
			r.shows(root, "backlog", "")
			r.snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "backlog", IssueRevision: 2,
				Changed: &dispatch.WorkflowPeopleSource{Sequence: 2, EventID: 1002, At: now, Actor: stopProofPerson}}}
			stagefault.SetActive(stagefault.New(filepath.Join(workDir, "faults.json"), logger))
			r.deliver("recover the committed stop before releasing the row", nativeLifecycleHint(root, 2))
			if !permit {
				if stopped := readIssue(t, r.pool, root); stopped.StoppedBy != root || stopped.StopSeq != 2 {
					t.Fatalf("the committed Backlog stop was not recorded before release: %+v", stopped)
				}
			}
			arm("release")
			now = now.Add(time.Second)
			ready, err := out.listDue(ctx, root, []record.OutboxKind{record.OutboxKindSupervise}, now)
			if err != nil {
				t.Fatal(err)
			}
			var released bool
			for _, next := range ready {
				if next.ID == row.ID {
					released = true
					if err := out.runRow(ctx, next); err != nil {
						t.Fatal(err)
					}
					break
				}
			}
			if !released || !strings.Contains(log.String(), `"msg":"stagefault: backlog start released"`) {
				t.Fatalf("durable held start row %d did not reach the actual executor:\n%s", row.ID, log.String())
			}
			if !permit {
				if machine, found := sup.Machine(worker); found && machine.Claim().LastStartRow == row.ID {
					t.Fatalf("held row %d reached the claim's start admission after Backlog", row.ID)
				}
				if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) || len(results) != 0 {
					t.Fatalf("a launcher or worker started after the committed Backlog stop: pid file %v, launcher count %d", err, len(results))
				}
				return
			}
			done := testwait.Receive(t, "the permitted row to start the native sandbox's launcher", results)
			t.Cleanup(func() {
				stop()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("fixture launcher: %v", err)
				}
			})
			testwait.Eventually(t, "a worker of the exact released row to run", func() bool {
				_, err := os.Stat(pidFile)
				return err == nil
			})
			machine, found := sup.Machine(worker)
			if !found || machine.Claim().LastStartRow != row.ID || machine.Claim().Generation == 0 {
				t.Fatalf("worker process exists without the claim of original queued row %d", row.ID)
			}
			t.Logf("the no-new-worker assertion rejected the real process launched by original outbox row %d", row.ID)
		})
	}
}
