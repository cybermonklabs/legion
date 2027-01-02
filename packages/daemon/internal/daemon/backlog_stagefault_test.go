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

	"github.com/sjawhar/envoy/dispatchwire/report"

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

// Not parallel: the staging daemon has one active fault file.
func TestBacklogStagefaultTracesTheNativeTaskWaitDeadline(t *testing.T) {
	const consumed = "stagefault: backlog wait due consumed"
	const disposition = "stagefault: backlog wait due disposition"
	for _, tc := range []struct {
		name    string
		status  string
		edit    func(*dispatch.WorkflowSnapshot, time.Time)
		outcome string
		sent    int
	}{
		{"stopped launch", "backlog", func(s *dispatch.WorkflowSnapshot, _ time.Time) {
			s.Attempts[0].Launches[0].Retired = true
		}, "wake_suppressed", 0},
		{"stopped scope", "backlog", func(s *dispatch.WorkflowSnapshot, stopped time.Time) {
			s.Attempts[0].Launches[0].ScopeEndedAt = &stopped
		}, "wake_suppressed", 0},
		{"already ended", "backlog", func(s *dispatch.WorkflowSnapshot, ended time.Time) {
			s.People.Waits[0].TaskWait.EndedAt = &ended
		}, "already_ended", 0},
		{"eligible wake", "in_progress", func(*dispatch.WorkflowSnapshot, time.Time) {}, "wake_sent", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTaskWaitDeadlineRig(t)
			row := g.deadlineRow()
			log := &testlog.Buffer{}
			logger := slog.New(slog.NewJSONHandler(log, nil))
			g.runner.log = logger
			path := filepath.Join(t.TempDir(), "faults.json")
			if err := os.WriteFile(path, fmt.Appendf(nil, `{"backlog_freeze":{"issue":%q,"dispatch_seq":2}}`, custodyTestIssue), 0o600); err != nil {
				t.Fatal(err)
			}
			stagefault.SetActive(stagefault.New(path, logger))
			t.Cleanup(func() { stagefault.SetActive(nil) })

			stopped := g.deadline.Add(-time.Minute)
			g.client.edit(func(s *dispatch.WorkflowSnapshot) {
				s.Status, s.Revision = tc.status, 3
				s.People.Status = dispatch.WorkflowStatus{Value: tc.status, IssueRevision: 3,
					Changed: &dispatch.WorkflowPeopleSource{Sequence: 2, EventID: 1002, At: stopped}}
				tc.edit(s, stopped)
				other := report.TaskWait{ID: "2d2555f5-27a8-4a32-ae6b-b4ac454dd489", Task: "another-task",
					Attempt: "a3a42597-ab3d-4be3-b4ab-90316e1c9bf5", Launch: 4, Session: "another-session", WakeAt: g.deadline}
				s.People.Waits = append([]dispatch.WorkflowWait{{ID: other.ID, TaskWait: &other}}, s.People.Waits...)
			})
			g.now = g.deadline
			if err := g.runner.runRow(t.Context(), row); err != nil {
				t.Fatalf("execute exact WaitDue outbox row %d: %v", row.ID, err)
			}
			if count, _ := g.deadlineRows(); count != 0 || len(g.sent) != tc.sent {
				t.Fatalf("deadline row %d still has %d outbox rows and sent %d wakes, want 0 and %d", row.ID, count, len(g.sent), tc.sent)
			}

			type identity struct {
				Issue   string    `json:"issue"`
				Row     int64     `json:"outbox_row"`
				Wait    string    `json:"wait"`
				Attempt string    `json:"attempt"`
				Launch  uint64    `json:"launch"`
				Session string    `json:"session"`
				WakeAt  time.Time `json:"wake_at"`
			}
			type frame struct {
				identity
				Msg            string    `json:"msg"`
				At             time.Time `json:"time"`
				Status         string    `json:"status"`
				Revision       int64     `json:"revision"`
				StatusRevision int64     `json:"status_revision"`
				Event          int64     `json:"dispatch_event"`
				Seq            int64     `json:"dispatch_seq"`
				Source         string    `json:"source"`
				Outcome        string    `json:"outcome"`
			}
			var frames []frame
			for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
				if line == "" {
					continue
				}
				var got frame
				if err := json.Unmarshal([]byte(line), &got); err != nil {
					t.Fatal(err)
				}
				if got.Msg == consumed || got.Msg == disposition {
					frames = append(frames, got)
				}
			}
			if len(frames) != 2 {
				t.Fatalf("native WaitDue row %d has %d trace frames, want the matching consumption and disposition:\n%s", row.ID, len(frames), log.String())
			}
			if frames[0].Msg != consumed || frames[1].Msg != disposition || !frames[0].At.Before(frames[1].At) || frames[1].Outcome != tc.outcome {
				t.Fatalf("want ordered consumption and %s disposition, got %+v", tc.outcome, frames)
			}
			want := identity{custodyTestIssue, row.ID, taskWaitDeadlineID, custodyTestAttempt, 1, g.session, g.deadline}
			for _, got := range frames {
				if got.identity != want || got.Status != tc.status || got.Revision != 3 || got.StatusRevision != 3 ||
					got.Event != 1002 || got.Seq != 2 || got.Source != "task_wait_due" {
					t.Fatalf("want identity %+v and Dispatch status %s at revision 3, event 1002, sequence 2, got %+v", want, tc.status, got)
				}
			}
		})
	}
}
