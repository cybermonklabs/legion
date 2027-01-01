package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type ciFailureChoiceCase struct {
	vacant, genericOnly, lost, storeFault, olderDispatch, oldPublish bool
}

func TestACIFailureChoosesTheNamedCheckerBeforeItsFirstSend(t *testing.T) {
	t.Run("vacant generic role", func(t *testing.T) { testCIFailureChoice(t, ciFailureChoiceCase{vacant: true}) })
	t.Run("occupied generic role", func(t *testing.T) { testCIFailureChoice(t, ciFailureChoiceCase{}) })
}

func TestACIFailureWithoutANamedCheckerReachesTheGenericHolder(t *testing.T) {
	t.Run("live holder", func(t *testing.T) { testCIFailureChoice(t, ciFailureChoiceCase{genericOnly: true}) })
	t.Run("holder arrives later", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{vacant: true, genericOnly: true})
	})
}

func TestACIFailureKeepsItsFirstGenericRecipientAfterALostReply(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{lost: true})
}

func TestACIFailureRollsBackItsChosenRecipientWhenPublicationCannotBeStored(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{storeFault: true})
}

func TestACIFailureChosenBeforePublicationWaitsForOlderDispatchBriefReadback(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{olderDispatch: true})
}

func TestACIFailureWithAnOldUnpinnedPublicationKeepsItsGenericRole(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{oldPublish: true})
}

func testCIFailureChoice(t *testing.T, tc ciFailureChoiceCase) {
	t.Helper()
	ctx := t.Context()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	issue := fmt.Sprintf("LEGION-%d", uint64(time.Now().UnixNano())%1000000000)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Check the pull request', 'testing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		t.Fatal(err)
	}
	generic, err := claim.NewToken(project, issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	named, err := claim.AgentToken(project, issue, "named-checker")
	if err != nil || named == generic {
		t.Fatalf("named checker %s, generic checker %s: %v", named, generic, err)
	}
	bus := workflowNATS(t)
	sessions := &idleWakeRig{t: t, natsURL: bus, listener: startIdleRigListener(t, bus, "checker-comparison-"+randomSuffix(t))}
	genericSession := sessions.startController("generic-checker-"+randomSuffix(t), true)
	namedSession := sessions.startController("named-checker-"+randomSuffix(t), true)
	register := func(receiver *idleRigController, token claim.Token) {
		t.Helper()
		receiver.beat(nil)
		if status, body := sessions.listener.call("/v1/roles/set", map[string]any{"session_id": receiver.session, "role": string(token)}); status != http.StatusOK {
			t.Fatalf("register role %s: %d %s", token, status, body)
		}
	}
	if !tc.vacant {
		register(genericSession, generic)
	}
	publisher := notify.New(sessions.listener.url, dispatch.DaemonSession("LEGION"))
	sender := publisher
	if tc.lost {
		target, err := url.Parse(sessions.listener.url)
		if err != nil {
			t.Fatal(err)
		}
		forward := httputil.NewSingleHostReverseProxy(target)
		accepted := make(chan int, 1)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodPost {
				forward.ServeHTTP(w, req)
				return
			}
			reply := httptest.NewRecorder()
			forward.ServeHTTP(reply, req)
			select {
			case accepted <- reply.Code:
				http.Error(w, "the listener's answer was lost", http.StatusBadGateway)
			default:
				w.WriteHeader(reply.Code)
				_, _ = w.Write(reply.Body.Bytes())
			}
		}))
		t.Cleanup(proxy.Close)
		sender = notify.NewWithTransport(proxy.URL, http.DefaultTransport, dispatch.DaemonSession("LEGION"))
		defer func() {
			if t.Failed() {
				return
			}
			if status := testwait.Receive(t, "the listener's answer before it was lost", accepted); status != http.StatusOK {
				t.Fatalf("the listener answered %d before the reply was lost, want 200", status)
			}
		}()
	}
	const task = "default/check"
	definition := dispatch.WorkflowTask{ID: "check", Role: "tester", Agent: "named-checker", Text: "Check the pull request.", Repository: liveRepo, PullRequest: reloadFailurePull}
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	board := &ciFailureCommandBoard{snapshot: dispatch.WorkflowSnapshot{Issue: issue, Open: true,
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{definition}}, PullRequests: []dispatch.WorkflowPull{pull},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: definition.ID, Key: task, Role: definition.Role}},
		Checks: []dispatch.WorkflowCheckSet{{Repository: pull.Repository, Head: pull.Head, Current: true, Serial: 1,
			Checks: []dispatch.WorkflowCheck{{ID: reloadFailureCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}},
	}}
	now := time.Now().UTC()
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), supervisor: r.sup, dispatch: board, project: r.project,
		dispatchProject: "LEGION", notices: sender, reportSender: sender.Send, log: quietLogger(), now: func() time.Time { return now }}
	var sends []notify.Message
	if tc.lost {
		runner.reportSender = func(ctx context.Context, message notify.Message) error {
			sends = append(sends, message)
			return sender.Send(ctx, message)
		}
	}
	w := &workflowRuntime{pool: st.Pool(), records: runner.records, bootStore: st, dispatch: board, outbox: runner, log: quietLogger(), now: runner.now}
	if err := w.tellTaskCheckFailures(ctx, board.snapshot); err != nil {
		t.Fatal(err)
	}
	var rowID int64
	var role, pickedAttempt string
	if err := st.Pool().QueryRow(ctx, `select id, payload->>'role', coalesce(task_check_failure->>'attempt', '') from outbox
		where issue = $1 and kind = 'role_message' and first_publish is null and task_check_failure is not null`, issue).Scan(&rowID, &role, &pickedAttempt); err != nil {
		t.Fatal(err)
	}
	if role != string(generic) || pickedAttempt != "" {
		t.Fatalf("before the take, notice picked role %q and attempt %q, want generic %q and no attempt", role, pickedAttempt, generic)
	}
	body := workflow.CheckFailureMessage(issue, pull.Repository, pull.Number, reloadFailureCheck, pull.Head)
	var legacyPayload bool
	if err := st.Pool().QueryRow(ctx, `select payload = jsonb_build_object('role', $2::text, 'body', $3::text) from outbox where id = $1`,
		rowID, string(generic), body).Scan(&legacyPayload); err != nil {
		t.Fatal(err)
	}
	if !legacyPayload {
		t.Fatal("the queued role message has fields an older daemon cannot decode")
	}
	summary, _, _ := strings.Cut(body, "\n")
	if tc.vacant || tc.lost || tc.oldPublish {
		row := claimedRow(t, runner, rowID)
		var answer error
		if tc.oldPublish {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			first := record.FirstPublish{Message: body, Payload: string(encoded), DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
			if _, err := st.Pool().Exec(ctx, `update outbox set first_publish = $2 where id = $1`, row.ID, first); err != nil {
				t.Fatal(err)
			}
			if _, err := publisher.Publish(ctx, notify.RoleTopicPrefix+string(generic), body, body, first.DedupeKey); err != nil {
				t.Fatal(err)
			}
			answer = errors.New("the older daemon lost its first publish answer")
		} else {
			answer = runner.execute(ctx, row)
		}
		if tc.vacant && !wait.OnlyRoutine(answer) {
			t.Fatalf("unheld generic role did not wait: %v", answer)
		}
		if tc.lost && (answer == nil || wait.OnlyRoutine(answer)) {
			t.Fatalf("the reply loss did not leave an unsettled send: %v", answer)
		}
		runner.settle(ctx, row, answer)
		now = now.Add(time.Hour)
	}
	var replacement *idleRigController
	if tc.lost {
		if status, body := sessions.listener.freeClaims(genericSession.session); status != http.StatusNoContent {
			t.Fatalf("free the generic role held by the first receiver: %d %s", status, body)
		}
		replacement = sessions.startController("replacement-checker-"+randomSuffix(t), true)
		register(replacement, generic)
	}
	if tc.genericOnly {
		if tc.vacant {
			var unattempted bool
			if err := st.Pool().QueryRow(ctx, `select first_publish is null from outbox where id = $1`, rowID).Scan(&unattempted); err != nil {
				t.Fatal(err)
			}
			register(genericSession, generic)
			defer func() {
				if !unattempted {
					t.Error("vacancy stored a first publish before there was any recipient")
				}
			}()
		}
		row := claimedRow(t, runner, rowID)
		runner.settle(ctx, row, runner.execute(ctx, row))
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession}, []int{1})
		if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
			t.Fatal("generic notice did not settle")
		}
		return
	}
	take, err := st.ReserveTaskTake(ctx, issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: named, Project: r.project,
		Issue: issue, Tree: issue, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(named, conn)
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: named}); err != nil {
		t.Fatal(err)
	}
	generation := m.Claim().Generation
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: named, Generation: generation, Session: namedSession.session,
			SessionFile: "/sessions/named-checker.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: named, Generation: generation, Session: namedSession.session},
	} {
		if err := m.Handle(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	register(namedSession, named)
	key := claim.TaskLaunch{Issue: issue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, named)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, generation); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, namedSession.session); err != nil {
		t.Fatal(err)
	}
	placement := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: pull.Repository, PullRequest: pull.Number, Revision: pull.Head}
	attempt := dispatch.WorkflowAttempt{ID: key.Attempt, Task: definition.ID, TaskKey: key.Task, Definition: definition, Current: true, TeamRun: take.TeamRun,
		Launches: []dispatch.WorkflowLaunch{{Number: key.Launch, Session: namedSession.session, Placement: placement}}}
	board.snapshot.Attempts, board.snapshot.Tasks[0].Attempt = []dispatch.WorkflowAttempt{attempt}, key.Attempt
	briefSnapshot := board.snapshot
	if tc.storeFault {
		briefSnapshot.Checks = nil
	}
	brief, err := renderTaskLaunchBrief(briefSnapshot, attempt, launch, report.Confirmation{Placement: placement}, taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	namedBrief := strings.Count(brief, summary)
	if tc.olderDispatch {
		r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return c.Token == named }
		saved := report.SavedTaskText{Text: brief, BoundAt: new(now), ReadAt: new(now)}
		binding := report.Binding{BindingID: launch.BindingID, TeamRun: launch.TeamRun}
		if _, err := w.bindTaskText(ctx, &ciFailureBriefBinding{text: saved}, launch, binding, board.snapshot, report.Confirmation{}, brief); err != nil {
			t.Fatal(err)
		}
		board.launch, board.proof, board.session = key, launch.TaskLaunchProof, namedSession.session
		saved.Text = ""
		board.text = saved
		down := errors.New("brief read unavailable")
		board.err = down
		row := claimedRow(t, runner, rowID)
		answer := runner.execute(ctx, row)
		if !errors.Is(answer, down) {
			t.Fatalf("the notice did not wait for the transient brief read failure: %v", answer)
		}
		runner.settle(ctx, row, answer)
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, namedSession}, []int{0, 0})
		board.err = nil
		now = now.Add(time.Hour)
	} else {
		if err := m.Handle(ctx, supervise.RequestDeliver{Claim: named, ID: launch.BindingID, Task: brief, PlanTask: task,
			TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the named checker to receive its brief", m.Wait)
		prompts := conn.Prompts()
		if len(prompts) != 1 || prompts[0].DeliveryID != launch.BindingID {
			t.Fatalf("named checker's prompt was not delivered: %+v", prompts)
		}
		if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: named, DeliveryID: launch.BindingID}); err != nil {
			t.Fatal(err)
		}
		namedBrief = strings.Count(prompts[0].Message, summary)
	}
	if tc.vacant {
		register(genericSession, generic)
	}
	if tc.storeFault {
		fault := &pinFailsOnce{Store: runner.records}
		runner.records = fault
		row := claimedRow(t, runner, rowID)
		answer := runner.execute(ctx, row)
		runner.settle(ctx, row, answer)
		var first bool
		if err := st.Pool().QueryRow(ctx, `select payload->>'role', coalesce(task_check_failure->>'attempt', ''), first_publish is not null
			from outbox where id = $1`, rowID).Scan(&role, &pickedAttempt, &first); err != nil {
			t.Fatal(err)
		}
		if !fault.failed.Load() || answer == nil || role != string(generic) || pickedAttempt != "" || first {
			t.Fatalf("recipient did not roll back: role=%q attempt=%q first=%t error=%v", role, pickedAttempt, first, answer)
		}
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, namedSession}, []int{0, 0})
		t.Log("first publication write failed: generic role retained, empty attempt, no first publication and no receipts")
		now = now.Add(time.Hour)
		runner.reportSender = func(ctx context.Context, message notify.Message) error {
			var savedTask, target, targetRole string
			if err := st.Pool().QueryRow(ctx, `select payload->>'role', task_check_failure->>'task', task_check_failure->>'attempt',
				first_publish->'task_notice_target'->>'session', first_publish->'task_notice_target'->>'role',
				payload = jsonb_build_object('role', $2::text, 'body', $3::text)
				from outbox where id = $1`, rowID, string(generic), body).Scan(&role, &savedTask, &pickedAttempt, &target, &targetRole, &legacyPayload); err != nil {
				return err
			}
			if !legacyPayload || role != string(generic) || targetRole != string(named) || savedTask != key.Task ||
				pickedAttempt != key.Attempt || target != namedSession.session || message.Target != target {
				return fmt.Errorf("at send: legacy payload=%t role=%q task=%q attempt=%q session=%q target role=%q request target=%q",
					legacyPayload, role, savedTask, pickedAttempt, target, targetRole, message.Target)
			}
			t.Log("retry kept the named role, attempt and exact launch session before send")
			return publisher.Send(ctx, message)
		}
	}
	row := claimedRow(t, runner, rowID)
	runner.settle(ctx, row, runner.execute(ctx, row))
	if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
		t.Fatal("the original role row did not settle")
	}
	receivers := []*idleRigController{genericSession, namedSession}
	want := []int{0, 0}
	wantBrief := 1
	if tc.lost {
		receivers = append(receivers, replacement)
		want = []int{1, 0, 0}
		if len(sends) != 2 || sends[0].Target != genericSession.session || sends[1].Target != sends[0].Target ||
			sends[0].IdempotencyKey == "" || sends[1].IdempotencyKey != sends[0].IdempotencyKey {
			t.Errorf("the uncertain send was retried with a different recipient or identity: %+v", sends)
		}
	}
	if tc.oldPublish {
		want[0] = 1
	}
	if tc.storeFault {
		want[1], wantBrief = 1, 0
	}
	t.Logf("named brief=%d", namedBrief)
	if namedBrief != wantBrief {
		t.Fatalf("named brief told the failure %d times, want %d", namedBrief, wantBrief)
	}
	assertCIFailureChoiceReceipts(t, publisher, summary, receivers, want)
}

func assertCIFailureChoiceReceipts(t *testing.T, publisher *notify.HTTPPublisher, summary string, receivers []*idleRigController, want []int) {
	t.Helper()
	for i, receiver := range receivers {
		marker := fmt.Sprintf("checker observation %s %s", receiver.session, time.Now())
		if err := publisher.Send(t.Context(), notify.Message{Target: receiver.session, Text: marker, IdempotencyKey: marker}); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "the checker receipt barrier", func() bool { return receiver.framesOf(marker) == 1 })
		got := receiver.framesOf(summary)
		t.Logf("%s Envoy=%d", receiver.session, got)
		if got != want[i] {
			t.Errorf("%s received %d Envoy copies, want %d", receiver.session, got, want[i])
		}
	}
}
