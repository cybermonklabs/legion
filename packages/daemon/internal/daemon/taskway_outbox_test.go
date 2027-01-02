package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestUnboundWordsLeaveTheNextCommandTaskFreeToBind(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"operator delivery", "news-only row", "start row with words"} {
		t.Run(source, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse("acme/widgets")}
			r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
			life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			worker, machine, conn := readyExecutionWorker(t, r, life.Epoch, string(claim.RoleImplementer))
			registry := taskway.NewRegistry()
			registry.Ordered(worker, taskway.Run{Generation: machine.Claim().Generation, PodUID: "pod-1"})
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
			logs := &syncBuffer{}
			logger := slog.New(slog.NewJSONHandler(logs, nil))
			records := record.NewStore()
			publisher := &outboxPublisher{}
			runner := &outbox{pool: st.Pool(), records: records, supervisor: r.sup, project: r.project, now: time.Now, log: logger, notices: publisher}
			issue := record.Issue{Key: custodyTestIssue, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Project: "LEGION", Tree: custodyTestIssue, Generation: 1, Phase: phase.Implementing, Status: "in_progress", Rank: "A"}
			if tag, err := st.Pool().Exec(ctx, `update issues set repo=$2, github_repo=$2, default_branch='main' where key=$1`, issue.Key, issue.Repo); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("name the task issue's repository: rows=%d err=%v", tag.RowsAffected(), err)
			}
			if source == "news-only row" {
				putOutboxIssue(t, st.Pool(), records, issue)
			}
			before := machine.Claim()
			if source == "operator delivery" {
				handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: r.sup, Project: r.project, DispatchProject: "LEGION", OperatorToken: "operator", Pool: st.Pool(), Record: records, Trees: st, Log: logger}).Handler
				body, err := json.Marshal(api.DeliverRequest{Task: "These words must be refused, not held."})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/operator/claims/"+string(worker)+"/deliver", bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer operator")
				req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, req)
				if answer.Code < 400 || !strings.Contains(answer.Body.String(), supervise.ErrTaskByCommand.Error()) {
					t.Fatalf("operator delivery=%d %s", answer.Code, answer.Body)
				}
			} else {
				payload := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Claim: worker, Generation: 1, Task: "Words of the retained start."}
				payload.News = source == "news-only row"
				if payload.News {
					payload.Task, payload.Phase = "", phase.Implementing
				}
				row := leasedOutboxRow(t, st.Pool(), records, mustOutboxRow(t, issue.Key, payload, time.Now()))
				var words *finishedWith
				if err := runner.execute(ctx, row); err != nil && !errors.As(err, &words) {
					t.Fatal(err)
				}
				if err := runner.finish(ctx, row, words); err != nil {
					t.Fatal(err)
				}
				held := machine.Claim()
				if held.LastStartRow != row.ID || held.Generation != before.Generation {
					t.Fatalf("start row=%d of process %d, want %d and the same process %d", held.LastStartRow, held.Generation, row.ID, before.Generation)
				}
				if queued, _, held := rowUnder(t, st.Pool(), row.ID); !held || queued.Kind != record.OutboxKindAgentMessage || !strings.Contains(string(queued.Payload), payload.Task) {
					t.Fatalf("the start left %s %s under its row, want its words as one message", queued.Kind, queued.Payload)
				}
			}
			if held := machine.Claim(); held.Pending != nil {
				t.Fatalf("unbound words remain pending: %+v", held.Pending)
			}
			if got := conn.Prompts(); len(got) != 0 {
				t.Fatalf("command process received %d prompts", len(got))
			}
			if got := publisher.publishes(); len(got) != 0 {
				t.Fatalf("unbound words used a new message carrier: %+v", got)
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker); err != nil {
				t.Fatal(err)
			}
			client := &commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project, outbox: runner, agentRuns: runs, agentProgramOf: everyRoleOnClaudeCode}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true, Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
				t.Fatal(err)
			}
			launches, err := st.TaskProcessLaunches(ctx, worker, before.Generation)
			if err != nil || len(launches) != 1 || len(client.saved) != 1 {
				t.Fatalf("next task: launches=%+v saved=%d err=%v", launches, len(client.saved), err)
			}
			if held := machine.Claim(); held.Pending != nil {
				t.Fatalf("next task queued a delivery: %+v", held.Pending)
			}
		})
	}
}

func TestAStartWithWordsStillStartsItsProcessWithoutACommandDelivery(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy control", true: "command process"}[byCommand], func(t *testing.T) {
			r := newNewsReconcileRig(t)
			issue := r.member(reconcileRoot, "", phase.Implementing)
			r.holder(reconcileRoot, claim.RoleImplementer, supervise.StateQueued, 1)
			r.sup.deps.TaskByCommand = func(supervise.Claim) bool { return byCommand }
			machine := r.machine(reconcileRoot, claim.RoleImplementer, supervise.StateQueued, 1)
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Task: "Implement the selected task."}, time.Now()))
			var words *finishedWith
			if err := r.runner.execute(r.ctx, row); err != nil && !errors.As(err, &words) {
				t.Fatal(err)
			}
			if c := machine.Claim(); c.LastStartRow != row.ID || (c.Pending == nil) != byCommand {
				t.Fatalf("start: pending=%+v lastStartRow=%d", c.Pending, c.LastStartRow)
			}
			testwait.Eventually(t, "the start launches its process", func() bool {
				return len(r.rt.CallsOf("Spawn"))+len(r.rt.CallsOf("Resume")) == 1
			})
			if (words != nil) != byCommand || byCommand && !strings.Contains(string(words.successor.Payload), "Implement the selected task.") {
				t.Fatalf("the start left the message %+v, want one with its words for a command process alone", words)
			}
		})
	}
}

func TestARepeatedWakeStartsOneProcessAndOneTurn(t *testing.T) {
	if len(os.Args) > 2 && os.Args[len(os.Args)-2] == "wake-model-worker" {
		runWakeModelWorker(t, os.Args[len(os.Args)-1])
		return
	}
	t.Parallel()
	ctx := t.Context()
	r := newNewsReconcileRig(t)
	st := openOutboxStore(t, r.pool)
	onTheClaimsStore(r.sup, st, false)
	issue := r.member(reconcileRoot, "", phase.Implementing)
	issue.Generation = 2
	putOutboxIssue(t, r.pool, r.records, issue)
	worker := r.holder(issue.Key, claim.RoleImplementer, supervise.StateQueued, 1)
	m := r.machine(issue.Key, claim.RoleImplementer, supervise.StateQueued, 1)

	const task = "Implement the current task."
	var requests atomic.Int64
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		var prompt string
		if err := json.NewDecoder(req.Body).Decode(&prompt); err != nil || req.Method != http.MethodPost ||
			req.URL.Path != "/v1/messages" || !strings.Contains(prompt, task) {
			t.Errorf("unexpected model request %s %s for %q: %v", req.Method, req.URL.Path, prompt, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(model.Close)

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var processes atomic.Int64
	start := func(context.Context) error {
		cmd := exec.Command(self, "-test.run=^TestARepeatedWakeStartsOneProcessAndOneTurn$", "--", "wake-model-worker", model.URL)
		cmd.Env = []string{"HOME=" + t.TempDir()}
		cmd.Stderr = os.Stderr
		in, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			_ = in.Close()
			return err
		}
		if err := cmd.Start(); err != nil {
			_ = in.Close()
			return err
		}
		processes.Add(1)
		t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
		write, read := json.NewEncoder(in), json.NewDecoder(out)
		r.sup.deps.Conns.(*fake.Conns).Register(worker, &wakeModelConn{Conn: fake.NewConn(), prompt: func(send runtime.Send, words string) error {
			if err := write.Encode(words); err != nil {
				return err
			}
			var turn uint64
			if err := read.Decode(&turn); err != nil {
				return err
			}
			generation := m.View().Claim.Generation
			for _, event := range []supervise.Event{
				supervise.StreamTurnStart{Claim: worker, DeliveryID: send.Delivery},
				supervise.RequestTurnOutcome{Claim: worker, Generation: generation, Sequence: turn},
				supervise.StreamTurnEnd{Claim: worker, Generation: generation},
				supervise.StreamPromptResult{Claim: worker, Generation: generation, DeliveryID: send.Delivery, AgentInvoked: true, Status: "completed"},
			} {
				if !r.sup.post(worker, event) {
					return fmt.Errorf("the daemon declined %T of turn %d", event, turn)
				}
			}
			return nil
		}})
		return nil
	}
	r.rt.OnSpawn, r.rt.OnResume = start, start

	wake := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Claim: worker,
		Generation: issue.Generation, WakeKind: pods.WakeRoleMessage, Task: task}
	old := wake
	old.Generation, old.Task = issue.Generation-1, "Work the previous generation."
	due := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, issue.Key, wake, time.Now()))
	stale := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, issue.Key, old, time.Now()))
	if due.ID <= 0 || stale.ID <= 0 || due.ID == stale.ID {
		t.Fatalf("fresh and stale wakes must have different persisted rows, got %d and %d", due.ID, stale.ID)
	}
	deliver := func(row record.OutboxRow) {
		t.Helper()
		if err := r.runner.execute(ctx, row); err != nil {
			t.Fatalf("deliver wake %d: %v", row.ID, err)
		}
		testwait.Returns(t, "the daemon to finish deciding the wake", m.Wait)
	}
	check := func(after string, want int64) {
		t.Helper()
		if got := processes.Load(); got != want {
			t.Errorf("after %s, worker processes started = %d, want %d", after, got, want)
		}
		c, found, err := st.ReadClaim(ctx, worker)
		if err != nil || !found {
			t.Fatalf("read the worker's durable turn outcomes: found=%t err=%v", found, err)
		}
		if got := int64(len(c.TurnOutcomes)); got != want {
			t.Errorf("after %s, durable turns = %d, want %d", after, got, want)
		}
		if got := requests.Load(); got != want {
			t.Errorf("after %s, first model requests = %d, want %d", after, got, want)
		}
	}
	deliver(stale)
	check("the stale wake before start", 0)
	deliver(due)
	c := m.View().Claim
	for _, event := range []supervise.Event{
		supervise.StreamHello{Claim: worker, Generation: c.Generation},
		supervise.RequestRegister{Claim: worker, Generation: c.Generation, Session: c.Session, SessionFile: "/fixture/wake.jsonl"},
		supervise.RequestReady{Claim: worker, Generation: c.Generation, Session: c.Session},
	} {
		if err := m.Handle(ctx, event); err != nil {
			t.Fatalf("register the started worker with %T: %v", event, err)
		}
	}
	testwait.Eventually(t, "the worker's first turn to be durable", func() bool {
		saved, found, err := st.ReadClaim(ctx, worker)
		return err == nil && found && len(saved.TurnOutcomes) > 0 && saved.Pending == nil
	})
	check("the first wake", 1)
	deliver(due)
	check("replaying the same wake row", 1)
	deliver(stale)
	check("the stale wake after the first turn", 1)
}

type wakeModelConn struct {
	*fake.Conn
	prompt func(runtime.Send, string) error
}

func (c *wakeModelConn) Prompt(_ context.Context, send runtime.Send, message string) error {
	return c.prompt(send, message)
}

func runWakeModelWorker(t *testing.T, model string) {
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	client := &http.Client{Timeout: 5 * time.Second}
	for turn := uint64(1); ; turn++ {
		var prompt json.RawMessage
		if err := in.Decode(&prompt); errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Post(model+"/v1/messages", "application/json", bytes.NewReader(prompt))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("model request returned %s", resp.Status)
		}
		if err := out.Encode(turn); err != nil {
			t.Fatal(err)
		}
	}
}
