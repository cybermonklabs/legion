package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (s *waitOrderStory) architectPhase(t *testing.T) {
	before := recordOf(t, s.pool, record.NewStore(), s.issue).Phase
	if !t.Run("the person settles the ask an architect already waits on", func(t *testing.T) {
		p := s.architectPhaseOn(t)
		question := p.openForOrdinaryWake("Which region should the release ship to first?")
		w := p.declare(question, uuid.NewString())
		if w.Answered != nil {
			t.Fatalf("wait %s on ask %s was declared with a decision %+v before anyone settled the ask", w.ID, question.ID, *w.Answered)
		}
		p.acknowledged(p.newestEvent("workflow.wait.declared", nil))
		p.unresolved(w, "its declaration")
		dispatchCallAs(t, s.dispatchBase, http.MethodPost, "/api/v1/asks/"+question.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": "The release ships to one region first."}, nil, asPerson)
		settled := p.newestEvent("ask.resolved", func(e scratchEvent) bool { return architectPhaseAskOf(e) == question.ID })
		got := p.readWait(w.ID)
		if got.Answered == nil || got.Answered.EventID != settled.ID || got.Answered.Actor.Kind != "user" {
			t.Fatalf("Dispatch shows wait %s with decision %+v, want the settlement event %d of ask %s", w.ID, got.Answered, settled.ID, question.ID)
		}
		p.acknowledged(settled)
		row, saved := p.resolved(w, "answer", settled.ID)
		var waitWord, ordinary shimwire.Prompt
		for waitWord.DeliveryID == "" || ordinary.DeliveryID == "" {
			prompt := p.nextPrompt(s.architect.shim, fmt.Sprintf("the word of wait %s and the ordinary wake for ask %s", w.ID, question.ID))
			switch binding := p.binding(prompt.DeliveryID); {
			case prompt.DeliveryID == fmt.Sprintf("%s%d", outboxDeliveryPrefix, row):
				if waitWord.DeliveryID != "" || binding != architectPhaseIdentity(w, "answer", settled.ID) || !strings.Contains(prompt.Message, saved) {
					t.Fatalf("delivery %s of wait %s has binding %q and body %q, want %s once with %q", prompt.DeliveryID, w.ID, binding,
						prompt.Message, architectPhaseIdentity(w, "answer", settled.ID), saved)
				}
				waitWord = prompt
			case strings.HasPrefix(binding, personWaitPrefix+w.ID+"/"):
				t.Fatalf("the architect was sent delivery %s of wait %s bound to %q, want only outbox row %d", prompt.DeliveryID, w.ID, binding, row)
			case binding == "" && strings.Contains(prompt.Message, question.ID):
				if ordinary.DeliveryID != "" {
					t.Fatalf("the architect was woken twice for ask %s: deliveries %s and %s", question.ID, ordinary.DeliveryID, prompt.DeliveryID)
				}
				ordinary = prompt
			}
			p.take(s.architect.shim, prompt)
			p.retired(prompt.DeliveryID)
		}
		t.Logf("settlement %d of ask %s reached architect %s as the word of wait %s (delivery %s) and, apart, as the ordinary wake (delivery %s)",
			settled.ID, question.ID, s.architect.session, w.ID, waitWord.DeliveryID, ordinary.DeliveryID)
		p.acknowledge(w, "answer", settled.ID)
		p.finished(w, row)
		p.noExtraDelivery(w, row)
		p.noExtraPrompt(s.architect.shim, w, question.ID)
		p.resolvedOnce(w, "answer", settled.ID)
	}) {
		t.FailNow()
	}
	t.Run("the person replaces the answer after the architect process ended", func(t *testing.T) {
		p := s.architectPhaseOn(t)
		ask := p.openForOrdinaryWake("Which release branch should ship?")
		first, firstAt := p.answer(ask, "Use the release branch.", nil)
		p.takeOrdinaryWake(ask)
		p.acknowledged(first)
		w := p.declare(ask, uuid.NewString())
		if w.Answered == nil || w.Answered.EventID != first.ID || w.Answered.Sequence >= w.Declared.Sequence {
			t.Fatalf("the declaration of wait %s lost the answer %d that preceded it: %+v", w.ID, first.ID, w)
		}
		p.acknowledged(p.newestEvent("workflow.wait.declared", nil))
		row, saved := p.resolved(w, "answer", first.ID)
		for delivered := false; !delivered; {
			prompt := p.nextPrompt(s.architect.shim, "the word of wait "+w.ID+" from answer "+fmt.Sprint(first.ID))
			binding := p.binding(prompt.DeliveryID)
			switch {
			case prompt.DeliveryID == fmt.Sprintf("%s%d", outboxDeliveryPrefix, row):
				if !strings.Contains(prompt.Message, saved) || binding != architectPhaseIdentity(w, "answer", first.ID) {
					t.Fatalf("the live architect was sent delivery %s bound to %q with body %q, want %s", prompt.DeliveryID, binding, prompt.Message,
						architectPhaseIdentity(w, "answer", first.ID))
				}
				delivered = true
			case strings.HasPrefix(binding, personWaitPrefix+w.ID+"/"):
				t.Fatalf("the live architect was sent delivery %s of wait %s bound to %q, want only outbox row %d", prompt.DeliveryID, w.ID, binding, row)
			}
			p.take(s.architect.shim, prompt)
			p.retired(prompt.DeliveryID)
		}
		p.acknowledge(w, "answer", first.ID)
		p.finished(w, row)

		original := s.d.claim(s.architect.claim)
		if original.Locator == nil {
			t.Fatalf("the architect claim %s has no process to end: %+v", s.architect.claim, original)
		}
		_ = s.architect.shim.conn.Close()
		s.rt.Emit(runtime.Observation{Locator: *original.Locator, Kind: runtime.Gone, At: time.Now(), Detail: "the architect's process ended"})
		testwait.Eventually(t, "the daemon to record the end of the process of architect "+string(s.architect.claim), func() bool {
			c := s.d.claim(s.architect.claim)
			return c.LastDeathAt != nil && (original.LastDeathAt == nil || c.LastDeathAt.After(*original.LastDeathAt))
		})

		second, _ := p.answer(ask, "Use main.", &firstAt)
		if second.ID <= first.ID {
			t.Fatalf("the second answer of ask %s is event %d, want an event after the first answer %d", ask.ID, second.ID, first.ID)
		}
		absent := s.d.claim(s.architect.claim)
		if state := s.d.stored(s.architect.claim)(); !absent.ProcessGone && state != supervise.StateLaunching && state != supervise.StateQueued {
			t.Fatalf("architect %s was %s at generation %d with its process live when the person answered again, want no live process",
				s.architect.claim, state, absent.Generation)
		}
		got := p.readWait(w.ID)
		if got.Answered == nil || got.Answered.EventID != second.ID || got.AcknowledgedEventID != nil {
			t.Fatalf("Dispatch shows wait %s with decision %+v and receipt %v after the second answer %d, want that answer unacknowledged",
				w.ID, got.Answered, got.AcknowledgedEventID, second.ID)
		}
		p.acknowledged(second)
		row, saved = p.resolved(w, "answer", second.ID)
		p.resolvedOnce(w, "answer", first.ID)

		launch := testwait.Until(t, "a successor launch of architect "+string(s.architect.claim)+" after generation "+fmt.Sprint(original.Generation),
			func() (runtime.SpawnSpec, bool) {
				launch := lastLaunch(t, s.rt, s.architect.claim)
				return launch, launch.Generation > original.Generation
			})
		successor := dialShim(t, s.mounted.address, launch.BootToken)
		session, secret := registerLaunch(t, s.d, launch)
		if status, body := s.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: launch.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
		}, false); status != http.StatusNoContent {
			t.Fatalf("the ready of the successor launch %d of %s = %d; body %s", launch.Generation, s.architect.claim, status, body)
		}
		s.architect = waitOrderArchitect{claim: s.architect.claim, launch: launch, session: session, secret: secret, shim: successor}
		var delivered shimwire.Prompt
		for delivered.DeliveryID == "" {
			prompt := p.nextPrompt(successor, "the word of wait "+w.ID+" from answer "+fmt.Sprint(second.ID)+" at the successor launch")
			binding := p.binding(prompt.DeliveryID)
			switch {
			case prompt.DeliveryID == fmt.Sprintf("%s%d", outboxDeliveryPrefix, row):
				if binding != architectPhaseIdentity(w, "answer", second.ID) || !strings.Contains(prompt.Message, saved) {
					t.Fatalf("the successor launch was sent delivery %s bound to %q with body %q, want %s with %q", prompt.DeliveryID, binding,
						prompt.Message, architectPhaseIdentity(w, "answer", second.ID), saved)
				}
				delivered = prompt
			case strings.HasPrefix(binding, personWaitPrefix+w.ID+"/"):
				t.Fatalf("the successor launch was sent delivery %s of wait %s bound to %q, want only outbox row %d from answer %d",
					prompt.DeliveryID, w.ID, binding, row, second.ID)
			}
			p.take(successor, prompt)
			p.retired(prompt.DeliveryID)
		}
		t.Logf("answer %d of ask %s, given while architect %s had no live process, reached its successor launch %d (session %s) as delivery %s",
			second.ID, ask.ID, s.architect.claim, launch.Generation, session, delivered.DeliveryID)
		p.acknowledge(w, "answer", second.ID)
		p.finished(w, row)
		p.noExtraDelivery(w, row)
		p.noExtraPrompt(successor, w, ask.ID)
		p.resolvedOnce(w, "answer", second.ID)
		p.resolvedOnce(w, "answer", first.ID)
		if marks := p.resolutions(w); marks != 2 {
			t.Fatalf("wait %s has %d resolutions by reconciliation, want one from answer %d and one from answer %d", w.ID, marks, first.ID, second.ID)
		}
	})
	testwait.Eventually(t, fmt.Sprintf("%s to stop waiting on a person and stand %s again", s.issue, before), func() bool {
		root := recordOf(t, s.pool, record.NewStore(), s.issue)
		return root.Awaiting == nil && root.Phase == before
	})
}

type architectPhaseRun struct {
	t      *testing.T
	ctx    context.Context
	s      *waitOrderStory
	js     jetstream.JetStream
	stream jetstream.Stream
	writer *http.Client
	key    *ecdsa.PrivateKey
	minted map[string]string
}

func (s *waitOrderStory) architectPhaseOn(t *testing.T) *architectPhaseRun {
	t.Helper()
	p := &architectPhaseRun{t: t, ctx: t.Context(), s: s, minted: make(map[string]string)}
	p.js = workflowJetStream(t, s.natsURL)
	stream, err := p.js.Stream(p.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	p.stream = stream
	if p.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	p.writer = &http.Client{Transport: cipherclient.NewDPoPTransport(p.key, http.DefaultTransport)}
	return p
}

func architectPhaseIdentity(w dispatch.WorkflowWait, kind string, source int64) string {
	return fmt.Sprintf("%s%s/%d/%s/%d", personWaitPrefix, w.ID, w.Declared.EventID, kind, source)
}

func architectPhaseAskOf(e scratchEvent) string {
	var payload struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	return payload.ID
}

func (p *architectPhaseRun) asArchitect(method, path string, input any) (int, []byte) {
	p.t.Helper()
	session := p.s.architect.session
	token, found := p.minted[session]
	if !found {
		token = sharedScratchBroker().mint(session, p.s.cfg.Project, false, keyThumbprint(p.t, p.key))
		p.minted[session] = token
	}
	return dispatchAnswerWithClient(p.t, p.writer, p.s.dispatchBase, method, path, input, func(req *http.Request) {
		req.Header.Set("Authorization", "DPoP "+token)
	})
}

func (p *architectPhaseRun) newestEvent(kind string, want func(scratchEvent) bool) scratchEvent {
	p.t.Helper()
	events := scratchEventsOf(p.t, p.s.dispatchBase, p.s.issue)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == kind && (want == nil || want(events[i])) {
			return events[i]
		}
	}
	p.t.Fatalf("the event log of %s holds no %s event the phase looks for", p.s.issue, kind)
	return scratchEvent{}
}

func (p *architectPhaseRun) processed(id string) bool {
	p.t.Helper()
	var marked bool
	if err := store.Transact(p.ctx, p.s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		marked, err = record.NewStore().Processed(ctx, tx, personWaitWritten, id)
		return err
	}); err != nil {
		p.t.Fatalf("read the processed mark %s: %v", id, err)
	}
	return marked
}

func (p *architectPhaseRun) take(sh *shim, prompt shimwire.Prompt) {
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
}

func (p *architectPhaseRun) acknowledged(event scratchEvent) {
	t := p.t
	t.Helper()
	var sequence uint64
	testwait.Eventually(t, fmt.Sprintf("the issue stream's copy of Dispatch event %s", event.factID()), func() bool {
		m, err := p.stream.GetLastMsgForSubject(p.ctx, "notifications.dispatch.issue."+p.s.cfg.Project+"."+p.s.issue+"."+event.Type)
		var envelope struct {
			ID string `json:"event_id"`
		}
		if err != nil || json.Unmarshal(m.Data, &envelope) != nil || envelope.ID != event.factID() {
			return false
		}
		sequence = m.Sequence
		return true
	})
	dispatchHandled(t, p.js, p.s.cfg.Project, sequence)
}

func (p *architectPhaseRun) workflow() dispatch.WorkflowSnapshot {
	p.t.Helper()
	var snapshot dispatch.WorkflowSnapshot
	dispatchCallAs(p.t, p.s.dispatchBase, http.MethodGet, "/api/v2/issues/"+p.s.issue+"/workflow", nil, &snapshot, asPerson)
	return snapshot
}

func (p *architectPhaseRun) openForOrdinaryWake(question string) dispatch.WorkflowAsk {
	t := p.t
	t.Helper()
	status, raw := p.asArchitect(http.MethodPost, "/api/v2/issues/"+p.s.issue+"/asks", map[string]any{"question": question})
	var created struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &created) != nil || created.ID == "" {
		t.Fatalf("the architect's ask on %s = %d %s", p.s.issue, status, raw)
	}
	var ask dispatch.WorkflowAsk
	for _, open := range p.workflow().People.Asks {
		if open.ID == created.ID && open.State == "open" && open.Revision > 0 {
			ask = open
		}
	}
	if ask.ID == "" {
		t.Fatalf("Dispatch shows no open ask %s on %s", created.ID, p.s.issue)
	}
	testwait.Eventually(t, "the ordinary wait of "+p.s.issue+" for ask "+ask.ID, func() bool {
		root := recordOf(t, p.s.pool, record.NewStore(), p.s.issue)
		return root.AwaitingPerson() && root.Awaiting.Ask == ask.ID && root.Awaiting.AnsweredAt == nil
	})
	return ask
}

func (p *architectPhaseRun) answer(ask dispatch.WorkflowAsk, text string, replaces *time.Time) (scratchEvent, time.Time) {
	t := p.t
	t.Helper()
	body := map[string]any{"state": "answered", "text": text, "expected_edited_at": nil}
	if replaces != nil {
		body["expected_answer_at"] = replaces.Format(time.RFC3339Nano)
	}
	var answered struct {
		Answer *struct {
			At time.Time `json:"at"`
		} `json:"answer"`
	}
	dispatchCallAs(t, p.s.dispatchBase, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", body, &answered, asPerson)
	if answered.Answer == nil || answered.Answer.At.IsZero() {
		t.Fatalf("the person's answer %q to ask %s recorded no answer time", text, ask.ID)
	}
	event := p.newestEvent("ask.answered", func(e scratchEvent) bool { return architectPhaseAskOf(e) == ask.ID })
	return event, answered.Answer.At
}

func (p *architectPhaseRun) binding(deliveryID string) string {
	p.t.Helper()
	var waitID string
	if err := p.s.pool.QueryRow(p.ctx, `select coalesce((select wait_id from pending_task_deliveries where claim_token=$1 and delivery_id=$2), '')`,
		string(p.s.architect.claim), deliveryID).Scan(&waitID); err != nil {
		p.t.Fatal(err)
	}
	return waitID
}

func (p *architectPhaseRun) retired(deliveryID string) {
	p.t.Helper()
	testwait.Eventually(p.t, "retire the architect delivery "+deliveryID, func() bool {
		var held bool
		if err := p.s.pool.QueryRow(p.ctx, `select exists (select 1 from pending_task_deliveries where claim_token=$1 and delivery_id=$2)`,
			string(p.s.architect.claim), deliveryID).Scan(&held); err != nil {
			p.t.Fatal(err)
		}
		return !held
	})
}

func (p *architectPhaseRun) takeOrdinaryWake(ask dispatch.WorkflowAsk) {
	p.t.Helper()
	for {
		prompt := p.nextPrompt(p.s.architect.shim, "the ordinary wake for ask "+ask.ID)
		binding := p.binding(prompt.DeliveryID)
		p.take(p.s.architect.shim, prompt)
		p.retired(prompt.DeliveryID)
		if binding == "" && strings.Contains(prompt.Message, ask.ID) {
			return
		}
	}
}

func (p *architectPhaseRun) readWait(id string) dispatch.WorkflowWait {
	p.t.Helper()
	for _, row := range p.workflow().People.Waits {
		if row.ID == id {
			return row
		}
	}
	p.t.Fatalf("Dispatch lost the declaration %s", id)
	return dispatch.WorkflowWait{}
}

func (p *architectPhaseRun) declare(ask dispatch.WorkflowAsk, id string) dispatch.WorkflowWait {
	t := p.t
	t.Helper()
	status, raw := p.asArchitect(http.MethodPut, "/api/v2/issues/"+p.s.issue+"/workflow/waits/"+id,
		map[string]any{"ask_id": ask.ID, "ask_revision": ask.Revision})
	if status != http.StatusOK {
		t.Fatalf("declare wait %s = %d %s", id, status, raw)
	}
	w := p.readWait(id)
	if !w.Current || w.Declared == nil || w.Declared.Actor.ID != p.s.architect.session || w.AskID != ask.ID || w.AskRevision != ask.Revision ||
		w.Deadline != nil {
		t.Fatalf("declared wait %+v does not match ask %s revision %d with no deadline", w, ask.ID, ask.Revision)
	}
	return w
}

func (p *architectPhaseRun) acknowledge(w dispatch.WorkflowWait, kind string, source int64) {
	t := p.t
	t.Helper()
	status, raw := p.asArchitect(http.MethodPut, "/api/v2/issues/"+p.s.issue+"/workflow/waits/"+w.ID+"/acknowledgement",
		map[string]any{kind + "_event_id": source, "disposition": "received"})
	if status != http.StatusOK {
		t.Fatalf("acknowledge %s from %s %d = %d %s", w.ID, kind, source, status, raw)
	}
	got := p.readWait(w.ID)
	if got.Acknowledged == nil || got.Acknowledged.Actor.ID != p.s.architect.session || got.AcknowledgedEventID == nil ||
		*got.AcknowledgedEventID != got.Acknowledged.EventID || got.Disposition != "received" || got.Answered == nil || got.Answered.EventID != source {
		t.Fatalf("wait %s has no receipt of %s %d: %+v", w.ID, kind, source, got)
	}
	p.acknowledged(p.newestEvent("workflow.wait.acknowledged", nil))
}

func (p *architectPhaseRun) resolutions(w dispatch.WorkflowWait) int {
	p.t.Helper()
	var marks int
	if err := p.s.pool.QueryRow(p.ctx, `select count(*) from processed_events where source=$1 and event_id like $2`,
		personWaitWritten, p.s.issue+"/"+personWaitPrefix+w.ID+"/%").Scan(&marks); err != nil {
		p.t.Fatal(err)
	}
	return marks
}

func (p *architectPhaseRun) unresolved(w dispatch.WorkflowWait, after string) {
	t := p.t
	t.Helper()
	var starts int
	if err := p.s.pool.QueryRow(p.ctx, `select count(*) from outbox_written where issue=$1 and kind='supervise' and payload->>'waitId' like $2`,
		p.s.issue, personWaitPrefix+w.ID+"/%").Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if marks := p.resolutions(w); marks != 0 || starts != 0 {
		t.Fatalf("%s resolved wait %s: resolutions=%d architect tasks=%d", after, w.ID, marks, starts)
	}
}

func (p *architectPhaseRun) resolved(w dispatch.WorkflowWait, kind string, source int64) (int64, string) {
	t := p.t
	t.Helper()
	identity := architectPhaseIdentity(w, kind, source)
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool { return p.processed(p.s.issue + "/" + identity) }) {
		t.Fatalf("missing wait resolution by reconciliation for %s (ask %s revision %d, %s %d)", w.ID, w.AskID, w.AskRevision, kind, source)
	}
	row, saved := p.resolvedOnce(w, kind, source)
	if !strings.Contains(saved, w.ID) || !strings.Contains(saved, w.Link) || !strings.Contains(saved, fmt.Sprintf("revision %d", w.AskRevision)) ||
		!strings.Contains(saved, fmt.Sprintf("%s_event_id=%d", kind, source)) {
		t.Fatalf("the architect task for %s is %q, want the wait, its ask and the %s event %d", identity, saved, kind, source)
	}
	return row, saved
}

func (p *architectPhaseRun) resolvedOnce(w dispatch.WorkflowWait, kind string, source int64) (int64, string) {
	t := p.t
	t.Helper()
	identity := architectPhaseIdentity(w, kind, source)
	if !p.processed(p.s.issue + "/" + identity) {
		t.Fatalf("missing wait resolution by reconciliation for %s (ask %s revision %d, %s %d)", w.ID, w.AskID, w.AskRevision, kind, source)
	}
	var count int
	var row int64
	var saved string
	if err := p.s.pool.QueryRow(p.ctx, `select count(*), coalesce(max(id), 0), coalesce(max(payload->>'task'), '') from outbox_written
		where issue=$1 and kind='supervise' and payload->>'op'='start' and payload->>'role'='architect' and payload->>'waitId'=$2`,
		p.s.issue, identity).Scan(&count, &row, &saved); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("saved %d architect tasks for %s, want one: %q", count, identity, saved)
	}
	return row, saved
}

func (p *architectPhaseRun) finished(w dispatch.WorkflowWait, row int64) {
	p.t.Helper()
	testwait.Eventually(p.t, fmt.Sprintf("finish outbox row %d of wait %s", row, w.ID), func() bool {
		var finished bool
		if err := p.s.pool.QueryRow(p.ctx, `select not exists (select 1 from outbox where id=$1)`, row).Scan(&finished); err != nil {
			p.t.Fatal(err)
		}
		return finished
	})
}

func (p *architectPhaseRun) noExtraDelivery(w dispatch.WorkflowWait, row int64) {
	t := p.t
	t.Helper()
	var extra int64
	var pending string
	if err := p.s.pool.QueryRow(p.ctx, `select
		coalesce((select id from outbox_written where issue=$1 and id>$2 and kind='supervise' and payload->>'waitId' like $3
			order by id limit 1), 0),
		coalesce((select delivery_id from pending_task_deliveries where claim_token=$4 and wait_id like $3 order by delivery_id limit 1), '')`,
		p.s.issue, row, personWaitPrefix+w.ID+"/%", string(p.s.architect.claim)).Scan(&extra, &pending); err != nil {
		t.Fatal(err)
	}
	if extra != 0 || pending != "" {
		t.Fatalf("unexpected architect delivery of wait %s after outbox row %d: outbox row %d, pending %q", w.ID, row, extra, pending)
	}
}

func (p *architectPhaseRun) nextPrompt(sh *shim, what string) shimwire.Prompt {
	t := p.t
	t.Helper()
	until := time.Now().Add(min(30*time.Second, testwait.Remaining(t)))
	for {
		if err := sh.conn.SetReadDeadline(until); err != nil {
			t.Fatalf("set the shim read deadline for %s: %v", what, err)
		}
		line, err := sh.lines.ReadBytes('\n')
		if err != nil {
			t.Fatalf("no prompt came for %s: %v, partial frame %q", what, err, line)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode the shim frame while waiting for %s: %v", what, err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, sh.inTurn.Load())
		case shimwire.Prompt:
			return f
		default:
			t.Fatalf("the daemon sent %#v while the phase waited for %s", f, what)
		}
	}
}

func (p *architectPhaseRun) noExtraPrompt(sh *shim, w dispatch.WorkflowWait, ask string) {
	t := p.t
	t.Helper()
	if err := sh.conn.SetReadDeadline(time.Now().Add(min(time.Second, testwait.Remaining(t)))); err != nil {
		t.Fatalf("set the shim read deadline after wait %s: %v", w.ID, err)
	}
	for {
		line, err := sh.lines.ReadBytes('\n')
		if errors.Is(err, os.ErrDeadlineExceeded) && len(line) == 0 {
			return
		}
		if err != nil {
			t.Fatalf("read the shim after wait %s: %v, partial frame %q", w.ID, err, line)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode the shim frame after wait %s: %v", w.ID, err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, sh.inTurn.Load())
		case shimwire.Prompt:
			if binding := p.binding(f.DeliveryID); strings.HasPrefix(binding, personWaitPrefix+w.ID+"/") || strings.Contains(f.Message, ask) {
				t.Fatalf("unexpected architect prompt after wait %s: delivery %s bound to %q, body %q", w.ID, f.DeliveryID, binding, f.Message)
			}
			p.take(sh, f)
		default:
			t.Fatalf("unexpected shim frame after wait %s: %#v", w.ID, f)
		}
	}
}
