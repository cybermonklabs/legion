package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const earlierPublishKeyMigration = 20261222235540

const noticePromptBudgetsMigration = 20261224075233

type oldStyleSend struct {
	name       string
	state      supervise.ClaimState
	delivered  bool
	markedBy   string
	confirmed  bool
	prompted   bool
	shimKnown  bool
	oldTurn    bool
	turnAcross bool
	forget     bool
}

func TestAnOldStyleSendOutstandingAtTheUpgradeIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	const id = "outbox:9801"
	for _, tc := range []oldStyleSend{
		{name: "a first send no acknowledgement reached", state: supervise.StateIdle},
		{name: "a send again after a cleared mark, no acknowledgement reached", state: supervise.StateIdle, prompted: true, shimKnown: true},
		{name: "an acknowledged send the prompt marked without a result is offered after an idle read", state: supervise.StateIdle,
			delivered: true, markedBy: id, prompted: true, shimKnown: true},
		{name: "an acknowledged send its request marked without a result is offered after an idle read", state: supervise.StateIdle,
			delivered: true, markedBy: id + ".R4Q2TBFZ6XKJ3NWM", prompted: true, shimKnown: true},
		{name: "an acknowledged send whose turn starts after the upgrade", state: supervise.StateIdle,
			delivered: true, markedBy: id + ".R4Q2TBFZ6XKJ3NWM", prompted: true, shimKnown: true, oldTurn: true},
		{name: "an acknowledged send whose turn runs across the upgrade with its start unrecorded", state: supervise.StateIdle,
			delivered: true, markedBy: id, prompted: true, shimKnown: true, turnAcross: true},
		{name: "a turn the send started before the upgrade", state: supervise.StateWorking,
			delivered: true, markedBy: id, confirmed: true, prompted: true, shimKnown: true},
		{name: "control: a publication the store forgot goes again, and the count sees it", state: supervise.StateIdle,
			prompted: true, shimKnown: true, forget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upgradeOldStyleSend(t, id, tc)
		})
	}
}

func upgradeOldStyleSend(t *testing.T, id string, tc oldStyleSend) {
	t.Helper()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	c := r.running(issue, claim.RoleImplementer, tc.state)
	secret := "capability-" + string(c.Token)
	capability := sha256.Sum256([]byte(secret))
	c.CapabilityHash = capability[:]
	r.seed(r.root(issue, phase.Implementing), c)
	task := "Implement " + issue + ": the task the release before sent as a prompt."
	seedOldStyleSend(t, r, c, id, task, tc)
	r.envoy.takeTasks(c.Token, c.Session)
	r.boot()
	assertEnvoyDeliveryMigrated(t, r)
	sh := r.dialShim(pauseRigBootToken(c.Token))

	if tc.confirmed {
		answerTurnAsk(t, sh, true)
		sh.send(workedAnswer())
		sh.send(shimwire.AgentEnd{})
		awaitOldSendSettled(t, r, c.Token, id, "the end of the turn the send started")
		r.streamHandled(c.Token)
		wantOldSendPublishes(t, r, c.Token, id, 0, "the end of the turn the send started")
		r.restart()
		r.dialShim(pauseRigBootToken(c.Token))
		r.streamHandled(c.Token)
		wantOldSendPublishes(t, r, c.Token, id, 0, "a restart after the task settled")
		return
	}
	if tc.markedBy != "" {
		workAcknowledgedOldPrompt(t, r, c, sh, id, task, secret, tc)
		return
	}

	published := sh.task(r.envoy.queueOf(c.Token))
	if published.DeliveryID != id || published.DedupeKey != id || published.Holder != c.Session || !strings.Contains(published.Message, task) {
		t.Fatalf("Envoy stored %+v, want %s under its own id for %s carrying %q", published, id, c.Session, task)
	}
	r.eventually("the publication of "+id+" recorded", func() bool {
		p := r.claim(c.Token).Pending
		return p != nil && p.ID == id && p.EventID == published.EventID && p.ConfirmedAt.IsZero()
	})
	want := 1
	if tc.forget {
		tag, err := r.pool.Exec(r.ctx, `update pending_task_deliveries set event_id = '', published_generation = 0
			where claim_token = $1 and delivery_id = $2`, string(c.Token), id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("forget the publication of %s: %v (%d rows)", id, err, tag.RowsAffected())
		}
		want = 2
	}

	r.restart()
	sh = r.dialShim(pauseRigBootToken(c.Token))
	r.streamHandled(c.Token)
	wantOldSendPublishes(t, r, c.Token, id, want, "a restart before the take")

	sh.send(envoyCard(published.EventID))
	sh.send(shimwire.AgentStart{})
	r.awaitState(c.Token, supervise.StateWorking, "the agent took the card of "+id)
	if p := r.claim(c.Token).Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("after the take of its card the claim holds %+v, want %s confirmed", p, id)
	}
	sh.send(workedAnswer())
	sh.send(shimwire.AgentEnd{})
	awaitOldSendSettled(t, r, c.Token, id, "the end of the turn that took the card")

	r.restart()
	r.dialShim(pauseRigBootToken(c.Token))
	r.streamHandled(c.Token)
	wantOldSendPublishes(t, r, c.Token, id, want, "a restart after the task settled")
}

func seedOldStyleSend(t *testing.T, r *pauseDaemonRig, c supervise.Claim, id, task string, tc oldStyleSend) {
	t.Helper()
	for _, version := range []int{claimPromptCountsRemovedMigration, noticePromptBudgetsMigration, earlierPublishKeyMigration, envoyEventMigration} {
		if _, err := r.pool.Exec(r.ctx, headerWayBack(t, version), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back of migration %d to stand the record where the release before left it: %v", version, err)
		}
	}
	queued := r.clock.Now().UTC().Add(-time.Minute)
	var delivered, confirmed *time.Time
	if tc.delivered {
		at := queued.Add(10 * time.Second)
		delivered = &at
	}
	if tc.confirmed {
		at := queued.Add(20 * time.Second)
		confirmed = &at
	}
	var shimRecord *string
	if tc.shimKnown {
		column := fmt.Sprintf(`{"delivery":%q,"generation":%d,"known":true}`, id, c.Generation)
		shimRecord = &column
	}
	if _, err := r.pool.Exec(r.ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation,
		queued_at, delivered_at, marked_by, confirmed_at, prompted, shim_record)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb)`,
		string(c.Token), id, task, string(phase.Implementing), int64(c.Generation),
		queued, delivered, tc.markedBy, confirmed, tc.prompted, shimRecord); err != nil {
		t.Fatalf("write %s as the release before wrote it: %v", id, err)
	}
}

func assertEnvoyDeliveryMigrated(t *testing.T, r *pauseDaemonRig) {
	t.Helper()
	versions := []int64{envoyEventMigration, earlierPublishKeyMigration, noticePromptBudgetsMigration, claimPromptCountsRemovedMigration}
	if n := r.count(`select count(*) from schema_version where version = any($1)`, versions); n != len(versions) {
		t.Fatalf("the boot recorded %d of the migrations %v, want all of them", n, versions)
	}
}

func workAcknowledgedOldPrompt(t *testing.T, r *pauseDaemonRig, c supervise.Claim, sh *shim, id, task, secret string, tc oldStyleSend) {
	t.Helper()
	r.drainStream(c.Token)
	wantPublishes := 0
	if tc.oldTurn || tc.turnAcross {
		if tc.oldTurn {
			sh.send(shimwire.AgentStart{})
			r.awaitState(c.Token, supervise.StateWorking, "the turn the old prompt started")
		}
		answerTurnAsk(t, sh, true)
		sh.send(workedAnswer())
		sh.send(shimwire.AgentEnd{})
		sh.send(shimwire.Raw{Type: "prompt_result", JSON: []byte(`{"type":"prompt_result","id":"outbox:other.SEND","agentInvoked":true,"status":"completed"}`)})
		r.drainStream(c.Token)
		if pending := r.claim(c.Token).Pending; pending == nil || pending.ID != id || !pending.ConfirmedAt.IsZero() {
			t.Fatalf("the turn end and another prompt's result left %+v, want the old prompt still owed", pending)
		}
		sendID := tc.markedBy
		if sendID == id {
			sendID = id + ".LEGACY"
		}
		sh.send(shimwire.Raw{Type: "prompt_result", JSON: fmt.Appendf(nil,
			`{"type":"prompt_result","id":%q,"agentInvoked":true,"status":"completed"}`, sendID)})
	} else {
		if asked := askClaimTask(t, r, c, secret, ""); asked.DeliveryID != "" || asked.Task != "" {
			t.Fatalf("the claim answered its ask before reading the old worker's state: %+v", asked)
		}
		published := sh.task(r.envoy.queueOf(c.Token))
		if published.DeliveryID != id || published.Holder != c.Session || !strings.Contains(published.Message, task) {
			t.Fatalf("the idle old worker received %+v, want %s in %s with the original task", published, id, c.Session)
		}
		sh.send(envoyCard(published.EventID))
		sh.send(shimwire.AgentStart{})
		r.awaitState(c.Token, supervise.StateWorking, "the card's turn started")
		sh.send(workedAnswer())
		sh.send(shimwire.AgentEnd{})
		wantPublishes = 1
	}
	awaitOldSendSettled(t, r, c.Token, id, "the keyed result or card's turn has settled it")
	wantOldSendPublishes(t, r, c.Token, id, wantPublishes, "after the task settled")
	r.restart()
	r.dialShim(pauseRigBootToken(c.Token))
	r.streamHandled(c.Token)
	wantOldSendPublishes(t, r, c.Token, id, wantPublishes, "a restart after the task settled")
}

func askClaimTask(t *testing.T, r *pauseDaemonRig, c supervise.Claim, secret, carried string) api.ClaimTaskResponse {
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/task",
		api.ClaimTaskRequest{ClaimToken: c.Token, SessionID: c.Session, Secret: secret, Carried: carried}, false)
	if status != http.StatusOK {
		t.Fatalf("the plugin's ask for the task of %s = %d; body %s", c.Token, status, body)
	}
	var answer api.ClaimTaskResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer %s to the plugin's ask: %v", body, err)
	}
	return answer
}

func answerTurnAsk(t *testing.T, sh *shim, streaming bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		frame, ok := sh.poll(20 * time.Millisecond)
		if !ok {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, streaming)
			return
		default:
			t.Fatalf("the daemon sent %#v to the agent whose turn it found, want the question whether that turn runs", f)
		}
	}
	t.Fatal("the daemon never asked the agent whose turn it found whether that turn runs")
}

func awaitOldSendSettled(t *testing.T, r *pauseDaemonRig, token claim.Token, id, after string) {
	t.Helper()
	r.eventually(id+" settled by "+after, func() bool {
		p := r.claim(token).Pending
		return (p == nil || p.ID != id) &&
			r.count(`select count(*) from pending_task_deliveries where claim_token = $1 and delivery_id = $2`, string(token), id) == 0
	})
}

func wantOldSendPublishes(t *testing.T, r *pauseDaemonRig, token claim.Token, id string, want int, after string) {
	t.Helper()
	var of []rigTask
	for _, task := range r.envoy.tasksTo(token) {
		if task.DeliveryID == id {
			of = append(of, task)
		}
	}
	if len(of) != want {
		t.Fatalf("after %s Envoy was asked to store %s %d times (%+v), want %d", after, id, len(of), of, want)
	}
}

func (r *pauseDaemonRig) drainStream(token claim.Token) {
	r.t.Helper()
	listener, ok := r.supervisor().deps.Conns.(*stream.Listener)
	if !ok {
		r.t.Fatalf("the daemon's connection directory is %T, want the worker stream listener", r.supervisor().deps.Conns)
	}
	testwait.Receive(r.t, "the frames the stream read for "+string(token)+" handled by its machine", listener.Drain(token))
}

func (r *pauseDaemonRig) streamHandled(token claim.Token) {
	r.t.Helper()
	r.drainStream(token)
	m := r.machine(token)
	waited := make(chan struct{})
	go func() {
		m.Wait()
		close(waited)
	}()
	testwait.Receive(r.t, "the work of "+string(token)+"'s machine ended", waited)
}
