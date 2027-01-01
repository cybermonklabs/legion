package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
				if payload.News {
					if held.LastStartRow != before.LastStartRow || held.Generation != before.Generation {
						t.Fatalf("news-only row changed its start: before=%+v after=%+v", before, held)
					}
					if words != nil || !strings.Contains(logs.String(), "outbox news-only start finds nothing owed") {
						t.Fatalf("a news-only row of a tree that owes no news queued %+v: %s", words, logs.String())
					}
				} else {
					if held.LastStartRow != row.ID {
						t.Fatalf("start row=%d, want %d", held.LastStartRow, row.ID)
					}
					if queued, _, held := rowUnder(t, st.Pool(), row.ID); !held || queued.Kind != record.OutboxKindAgentMessage || !strings.Contains(string(queued.Payload), payload.Task) {
						t.Fatalf("the start left %s %s under its row, want its words as one message", queued.Kind, queued.Payload)
					}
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
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project, outbox: runner, agentRuns: runs, agentProgramRole: func(claim.Role) bool { return true }}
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
