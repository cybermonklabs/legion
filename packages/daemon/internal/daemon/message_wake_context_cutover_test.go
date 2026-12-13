package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestLegacyMessageWakeStartsBecomeContextWithoutConsumingWork(t *testing.T) {
	t.Parallel()
	requireMessageContextDatabase(t)
	for _, kind := range messageContextKinds {
		for _, detail := range []bool{true, false} {
			t.Run(fmt.Sprintf("ordinary/%s/detail-%t", kind, detail), func(t *testing.T) {
				rig, conn := newMessageContextInputRig(t, "phase", supervise.EndedWork{Background: true, Kinds: []string{"subagent"}, Reported: true}, false)
				before := readMessageContextInputs(t, rig)
				row := queueLegacyMessageContextStart(t, rig, kind, detail)
				for range 2 {
					if err := rig.runner.execute(context.Background(), row); err != nil {
						t.Fatalf("replay the serialized ordinary start: %v", err)
					}
					wantMessageContextInputs(t, rig, before, "after legacy replay")
					wantOneMessageContext(t, rig, row)
				}
				rig.sup.stop()
				restoreMessageContextRig(t, rig, false)
				if err := rig.runner.execute(context.Background(), readMessageContextRow(t, rig, row.ID)); err != nil {
					t.Fatalf("replay the old start after daemon restart: %v", err)
				}
				wantOneMessageContext(t, rig, row)
				wantMessageContextInputs(t, rig, before, "after legacy replay across restart")
				saveMessageContext(t, rig, row)
				if err := rig.runner.runRow(context.Background(), row); err != nil {
					t.Fatalf("finish the replayed legacy start: %v", err)
				}
				wantMessageContextStartQueued(t, rig, row.ID, false)
				if got := readMessageContexts(t, rig); len(got) != 0 {
					t.Fatalf("retry resurrected context the host already saved: %+v", got)
				}
				wantMessageContextInputs(t, rig, before, "after acknowledging and finishing legacy replay")
				if got := conn.Prompts(); len(got) != 0 {
					t.Fatalf("legacy context started an explanation prompt: %+v", got)
				}
				messageContextHello(t, rig, conn)
				takeMessageContextWork(t, rig, conn, before.claim.Pending.ID)
			})
		}
		t.Run("write-failure/"+kind, func(t *testing.T) {
			rig, conn := newMessageContextInputRig(t, "phase", supervise.EndedWork{Turn: true, TaskTurn: true, Reported: true}, false)
			before := readMessageContextInputs(t, rig)
			row := queueLegacyMessageContextStart(t, rig, kind, true)
			if _, err := rig.pool.Exec(context.Background(), `alter table wake_contexts add constraint refuse_context_for_cutover check (false) not valid`); err != nil {
				t.Fatalf("make the isolated context store refuse its next write: %v", err)
			}
			if err := rig.runner.runRow(context.Background(), row); err != nil {
				t.Fatalf("run the start whose context persistence must fail: %v", err)
			}
			wantMessageContextStartQueued(t, rig, row.ID, true)
			var lastError string
			if err := rig.pool.QueryRow(context.Background(), `select last_error from outbox where id = $1`, row.ID).Scan(&lastError); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(lastError, "refuse_context_for_cutover") {
				t.Fatalf("the unfinished start records %q, want the forced context-store refusal", lastError)
			}
			if got := readMessageContexts(t, rig); len(got) != 0 {
				t.Fatalf("the refused write produced usable context: %+v", got)
			}
			wantMessageContextInputs(t, rig, before, "after the refused context write")
			if _, err := rig.pool.Exec(context.Background(), `alter table wake_contexts drop constraint refuse_context_for_cutover`); err != nil {
				t.Fatal(err)
			}
			rig.sup.stop()
			restoreMessageContextRig(t, rig, false)
			makeMessageContextStartDue(t, rig, row.ID)
			if err := rig.runner.runRow(context.Background(), row); err != nil {
				t.Fatalf("retry persistence after restart: %v", err)
			}
			wantMessageContextStartQueued(t, rig, row.ID, false)
			wantOneMessageContext(t, rig, row)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("replay after a successful retry: %v", err)
			}
			wantOneMessageContext(t, rig, row)
			wantMessageContextInputs(t, rig, before, "after the restarted retry persisted context")
			saveMessageContext(t, rig, row)
			messageContextHello(t, rig, conn)
			takeMessageContextWork(t, rig, conn, before.claim.Pending.ID)
		})
	}
	t.Run("ack-before-start-finishes", func(t *testing.T) {
		rig, conn := newMessageContextInputRig(t, "phase", supervise.EndedWork{Reported: false}, false)
		before := readMessageContextInputs(t, rig)
		row := queueLegacyMessageContextStart(t, rig, pods.WakeRoleMessage, true)
		if _, err := rig.pool.Exec(context.Background(), fmt.Sprintf(`alter table claims add constraint refuse_context_start_finish check (last_start_row < %d) not valid`, row.ID)); err != nil {
			t.Fatalf("refuse start bookkeeping after context persistence: %v", err)
		}
		if err := rig.runner.runRow(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		wantMessageContextStartQueued(t, rig, row.ID, true)
		wantOneMessageContext(t, rig, row)
		saveMessageContext(t, rig, row)
		wantMessageContextInputs(t, rig, before, "after saving context whose start is still unfinished")
		if _, err := rig.pool.Exec(context.Background(), `alter table claims drop constraint refuse_context_start_finish`); err != nil {
			t.Fatal(err)
		}
		rig.sup.stop()
		restoreMessageContextRig(t, rig, false)
		makeMessageContextStartDue(t, rig, row.ID)
		if err := rig.runner.runRow(context.Background(), row); err != nil {
			t.Fatalf("retry the acknowledged start after restart: %v", err)
		}
		wantMessageContextStartQueued(t, rig, row.ID, false)
		if got := readMessageContexts(t, rig); len(got) != 0 {
			t.Fatalf("retry duplicated the context already journaled before start finish: %+v", got)
		}
		wantMessageContextInputs(t, rig, before, "after the acknowledged start finally finished")
		messageContextHello(t, rig, conn)
		takeMessageContextWork(t, rig, conn, before.claim.Pending.ID)
	})
	for _, kind := range messageContextKinds {
		for _, mode := range []string{"pause", "cancelled", "taken-over"} {
			for _, marked := range []bool{false, true} {
				t.Run(fmt.Sprintf("protected-retell/%s/%s/marked-%t", kind, mode, marked), func(t *testing.T) {
					testMessageContextRetell(t, kind, mode, marked)
				})
			}
		}
	}
}

func queueLegacyMessageContextStart(t *testing.T, rig *idleRig, kind string, detail bool) record.OutboxRow {
	t.Helper()
	payload := map[string]any{"op": "start", "tree": rig.issue.Tree, "role": rig.machine.Claim().Role, "generation": 1,
		"wakeKind": kind, "task": workflow.WakeTask(kind, "the-independent-event", workflow.StoppedByRelease)}
	if detail {
		payload["wakeDetail"] = "the-independent-event"
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	row := record.OutboxRow{Kind: record.OutboxKindSupervise, Issue: rig.issue.Key, Payload: raw}
	if err := rig.pool.QueryRow(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, $2, 0, now(), '') returning id, created_at`, row.Issue, string(raw)).Scan(&row.ID, &row.CreatedAt); err != nil {
		t.Fatalf("seed a pre-marker serialized supervise start: %v", err)
	}
	if bytes.Contains(raw, []byte(`"wakeContext"`)) {
		t.Fatal("legacy fixture unexpectedly contains typed context provenance")
	}
	return row
}

func readMessageContextRow(t *testing.T, rig *idleRig, id int64) record.OutboxRow {
	t.Helper()
	var row record.OutboxRow
	if err := rig.pool.QueryRow(context.Background(), `select id, kind, issue, payload, created_at from outbox where id = $1`, id).
		Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
		t.Fatalf("read the still-queued serialized start: %v", err)
	}
	return row
}

func wantOneMessageContext(t *testing.T, rig *idleRig, row record.OutboxRow) {
	t.Helper()
	contexts := readMessageContexts(t, rig)
	value, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	start := value.(record.SuperviseRequest)
	if len(contexts) != 1 || contexts[0].ID != row.ID || contexts[0].Content != start.Task || contexts[0].Claim != rig.token || contexts[0].WakeKind != start.WakeKind {
		t.Fatalf("legacy replay persisted %+v, want one usable copy of start %d's content for %s", contexts, row.ID, rig.token)
	}
}

func wantMessageContextStartQueued(t *testing.T, rig *idleRig, id int64, want bool) {
	t.Helper()
	var queued bool
	if err := rig.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, id).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != want {
		t.Fatalf("context start %d unfinished = %t, want %t; a start may finish only after durable context persistence", id, queued, want)
	}
}

func makeMessageContextStartDue(t *testing.T, rig *idleRig, id int64) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `update outbox set next_at = now(), lease_token = '', lease_until = null where id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

func testMessageContextRetell(t *testing.T, kind, mode string, marked bool) {
	t.Helper()
	ctx := context.Background()
	rig := newIdleRig(t)
	if mode == "cancelled" {
		rig.runner.trees = &releaseRecordRefused{outboxTrees: rig.st, err: errors.New("the stop committed without recording its role on the release")}
	}
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	holdTeardownBack(t, rig)
	rig.drain(t)
	if !rig.machine.Claim().Released() || !rig.marked(t) {
		t.Fatalf("retell fixture did not stop its role under an unfinished release: %+v", rig.machine.Claim())
	}
	if taken, err := rig.st.TakePodWake(ctx, "legion", rig.issue.Key, rig.token, claim.RoleImplementer, kind, time.Now().UTC(), 0); err != nil || !taken {
		t.Fatalf("take the wake under the unfinished release: %t, %v", taken, err)
	}
	row := queueMessageContextStart(t, rig, kind, marked)
	if mode == "pause" {
		openLegionPause(t, rig.pool, time.Now().UTC())
	}
	if mode == "taken-over" {
		held := rig.machine.Claim()
		held.SuspendedBy = supervise.SuspendedByOperator
		if err := rig.st.PutClaim(ctx, held); err != nil {
			t.Fatalf("record the operator's takeover: %v", err)
		}
	}
	rig.runner.trees = rig.st
	cancelled, err := rig.st.CancelIssueRelease(ctx, "legion", rig.issue.Key, rig.runner.releaseResume(rig.issue.Key, rig.issue.Tree), record.OutOfWorkflow, rig.runner.pausedCancel())
	if err != nil {
		t.Fatalf("run the production release cancel and retellStarts: %v", err)
	}
	retold := readMessageContextRow(t, rig, row.ID)
	value, err := record.DecodeOutboxPayload(retold)
	if err != nil {
		t.Fatal(err)
	}
	start := value.(record.SuperviseRequest)
	if bytes.Equal(row.Payload, retold.Payload) || start.Task == "" || start.WakeContext != nil {
		t.Fatalf("the production %s retell failed to replace ordinary context provenance with active work: %+v", mode, start)
	}
	if mode == "pause" {
		if cancelled.Pause == 0 {
			t.Fatal("the paused cancel recorded no pause holding the wake")
		}
		endLegionPause(t, rig.pool, cancelled.Pause, time.Now().UTC())
	}
	rig.sup.stop()
	held, found, err := rig.st.ReadClaim(ctx, rig.token)
	if err != nil || !found || held.Pending == nil {
		t.Fatalf("the cancel consumed the independent phase task: %+v, %t, %v", held.Pending, found, err)
	}
	if mode == "taken-over" {
		held.SuspendedBy = supervise.SuspendedByReleased
		if err := rig.st.PutClaim(ctx, held); err != nil {
			t.Fatal(err)
		}
	}
	restoreMessageContextRig(t, rig, false)
	conn := fake.NewConn()
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, conn)
	handleAll(t, rig.machine, supervise.RequestRuleResume{Claim: rig.token, Reason: "resume the independent phase task before replaying the protected retell"})
	messageContextBoot(t, rig)
	original := rig.machine.Claim().Pending
	if original == nil || original.ID != held.Pending.ID || len(conn.Prompts()) != 1 || conn.Prompts()[0].DeliveryID != original.ID {
		t.Fatalf("the original phase task did not survive the protected retell: %+v, prompts %+v", original, conn.Prompts())
	}
	finishMessageContextActiveTask(t, rig.machine, rig.token, original.ID)
	base := len(conn.Prompts())
	if err := rig.runner.execute(ctx, retold); err != nil {
		t.Fatalf("execute the protected retell before restart: %v", err)
	}
	rig.machine.Wait()
	active := rig.machine.Claim().Pending
	if active == nil || active.ID != fmt.Sprintf("outbox:%d", row.ID) || len(conn.Prompts()[base:]) != 1 {
		t.Fatalf("the protected %s retell was not active before restart: %+v, prompts %+v", mode, active, conn.Prompts()[base:])
	}
	if got := readMessageContexts(t, rig); len(got) != 0 {
		t.Fatalf("the protected %s retell became context before restart: %+v", mode, got)
	}
	rig.sup.stop()
	restoreMessageContextRig(t, rig, false)
	conn = fake.NewConn()
	if err := rig.runner.execute(ctx, readMessageContextRow(t, rig, row.ID)); err != nil {
		t.Fatalf("execute the protected retell after restart: %v", err)
	}
	messageContextHello(t, rig, conn)
	if p := rig.machine.Claim().Pending; p == nil || p.ID != active.ID || len(conn.Prompts()) != 1 || conn.Prompts()[0].DeliveryID != active.ID {
		t.Fatalf("the protected %s retell was lost at restart: %+v, prompts %+v", mode, p, conn.Prompts())
	}
	if got := readMessageContexts(t, rig); len(got) != 0 {
		t.Fatalf("the protected %s retell became context after restart: %+v", mode, got)
	}
	finishMessageContextActiveTask(t, rig.machine, rig.token, active.ID)
}

func messageContextBoot(t *testing.T, rig *idleRig) {
	t.Helper()
	held := rig.machine.Claim()
	handleAll(t, rig.machine,
		supervise.StreamHello{Claim: rig.token, Generation: held.Generation},
		supervise.RequestRegister{Claim: rig.token, Generation: held.Generation, Session: held.Session, SessionFile: held.SessionFile,
			PluginContract: api.DaemonAPIVersion(), CapabilityHash: []byte("wake-context-test-capability")},
		supervise.RequestReady{Claim: rig.token, Generation: held.Generation, Session: held.Session})
}

func finishMessageContextActiveTask(t *testing.T, machine *supervise.Machine, token claim.Token, id string) {
	t.Helper()
	handleAll(t, machine, supervise.StreamTurnStart{Claim: token, DeliveryID: id})
	if p := machine.Claim().Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("the independent active task %s did not confirm on its turn: %+v", id, p)
	}
	handleAll(t, machine, supervise.StreamTurnEnd{Claim: token}, supervise.StreamPromptResult{Claim: token, DeliveryID: id, AgentInvoked: true})
	if p := machine.Claim().Pending; p != nil {
		t.Fatalf("the independent active task %s did not retire after its turn: %+v", id, p)
	}
}
