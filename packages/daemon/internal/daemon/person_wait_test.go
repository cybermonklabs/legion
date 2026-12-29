package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOnlyThisIssuesOpenAskDefersTheArchitect(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-9"
	const link = "dispatch://LEGION-9/ask/589d187d-0ca1-4110-a04e-4312c0d204aa"
	ask := dispatch.WorkflowAsk{ID: "589d187d-0ca1-4110-a04e-4312c0d204aa", Link: link, State: "open", WaitingOn: "human", Revision: 5}
	declared := dispatch.WorkflowPeopleSource{EventID: 18, Sequence: 6, Actor: dispatch.Actor{Kind: "session", ID: "architect"}}
	now := time.Now().UTC()
	wait := dispatch.WorkflowWait{ID: uuid.NewString(), Current: true, AskID: ask.ID, AskRevision: ask.Revision,
		Declared: &declared, Link: link, Deadline: new(now.Add(time.Hour))}
	for _, tc := range []struct {
		name string
		edit func(*dispatch.WorkflowPeople)
		want bool
	}{
		{"matching", func(*dispatch.WorkflowPeople) {}, true},
		{"missing", func(p *dispatch.WorkflowPeople) { p.Asks = nil }, false},
		{"without declaration", func(p *dispatch.WorkflowPeople) { p.Waits = nil }, false},
		{"unproven", func(p *dispatch.WorkflowPeople) { p.Waits[0].Declared = nil }, false},
		{"other issue", func(p *dispatch.WorkflowPeople) { p.Asks[0].Link = strings.Replace(link, issue, "LEGION-8", 1) }, false},
		{"other revision", func(p *dispatch.WorkflowPeople) { p.Asks[0].Revision++ }, false},
		{"other id", func(p *dispatch.WorkflowPeople) { p.Asks[0].ID = uuid.NewString() }, false},
		{"closed", func(p *dispatch.WorkflowPeople) { p.Asks[0].State = "resolved" }, false},
		{"answered", func(p *dispatch.WorkflowPeople) { p.Asks[0].State = "answered" }, false},
		{"agent turn", func(p *dispatch.WorkflowPeople) { p.Asks[0].WaitingOn = "agent" }, false},
		{"deadline", func(p *dispatch.WorkflowPeople) { p.Waits[0].Deadline = &now }, false},
		{"retired", func(p *dispatch.WorkflowPeople) { p.Waits[0].Current = false }, false},
		{"task", func(p *dispatch.WorkflowPeople) { p.Waits[0].Attempt = new("attempt") }, false},
	} {
		p := &dispatch.WorkflowPeople{Asks: []dispatch.WorkflowAsk{ask}, Waits: []dispatch.WorkflowWait{wait}}
		tc.edit(p)
		if got := awaitingIssueAnswer(dispatch.WorkflowSnapshot{Issue: issue, People: p}, now); got != tc.want {
			t.Errorf("%s deferred the architect = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestArchitectPersonWait(t *testing.T) {
	testArchitectPersonWait(t, false)
}

// Not parallel: the observer is installed on the process's default HTTP transport.
func TestALiveEventTheCatchUpAppliedIsADuplicateWithNoRead(t *testing.T) {
	testArchitectPersonWait(t, true)
}

func testArchitectPersonWait(t *testing.T, recoverAnswer bool) {
	t.Helper()
	r := newPersonHandoverRig(t, 1)
	ctx := t.Context()
	mounted := &built{}
	var intakeConnection *testnats.CutProxy
	var holdPersonWake atomic.Bool
	var watchedAnswer atomic.Int64
	var answerEventReads *requestLog
	if recoverAnswer {
		brokerURL, err := url.Parse(r.scratch.natsURL)
		if err != nil {
			t.Fatal(err)
		}
		intakeConnection = testnats.NewCutProxy(t, brokerURL.Host)
		r.cfg.NatsURLs = []string{"nats://" + intakeConnection.Addr}
		dispatchURL, err := url.Parse(r.baseURL)
		if err != nil {
			t.Fatal(err)
		}
		base := http.DefaultTransport
		answerEventReads = &requestLog{base: base}
		http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if id := watchedAnswer.Load(); id > 0 && req.URL.Host == dispatchURL.Host &&
				req.Method == http.MethodGet && req.Header.Get(dispatch.DaemonContractHeader) != "" &&
				strings.HasPrefix(req.URL.Path, "/api/v1/issues/") && strings.HasSuffix(req.URL.Path, "/events") &&
				slices.Contains(strings.Split(req.URL.Query().Get("ids"), ","), fmt.Sprint(id)) {
				return answerEventReads.RoundTrip(req)
			}
			return base.RoundTrip(req)
		})
		t.Cleanup(func() { http.DefaultTransport = base })
	}
	r.bootRuntime = fake.NewRuntime()
	r.tune = func(o *overrides) {
		o.runtime = fakeRuntime(r.bootRuntime, mounted).runtime
		o.outboxSweep = 100 * time.Millisecond
		if recoverAnswer {
			o.holdOutbox = func(row record.OutboxRow) bool {
				if !holdPersonWake.Load() || row.Kind != record.OutboxKindSupervise {
					return false
				}
				payload, _ := record.DecodeOutboxPayload(row)
				start, ok := payload.(record.SuperviseRequest)
				return ok && strings.HasPrefix(start.WaitID, personWaitPrefix)
			}
		}
	}
	r.boot()
	issue := r.create(asSession, "Wait for a release decision", map[string]any{"labels": []string{"legion"}}).Key
	r.admit(issue)
	owner := r.architects[issue]
	claim := r.architectToken(issue)
	sh := dialShim(t, mounted.address, owner.launch.BootToken)
	r.ready(issue)
	take := func(p shimwire.Prompt) {
		sh.send(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: p.DeliveryID})
		sh.send(shimwire.AgentEnd{})
		sh.send(shimwire.PromptResult{ID: p.ID, AgentInvoked: true})
	}
	take(sh.prompt())
	testwait.Eventually(t, "Dispatch to recognize the architect registered with the daemon", func() bool {
		return slices.ContainsFunc(scratchRoleHolders(t, r.baseURL, r.scratch.token, issue), func(h dispatch.RoleHolder) bool {
			return h.Role == "architect" && h.Session == owner.session && h.Claim == string(claim)
		})
	})
	slot := func() string {
		var row string
		if err := r.pool.QueryRow(ctx, `select row(index, admitted_at, xmin::text)::text from slots where issue=$1`, issue).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	original, launches := slot(), r.launches(string(claim))
	recordOutboxWrites(t, r.pool)
	js := workflowJetStream(t, r.scratch.natsURL)
	const notifications = "ENVOY_NOTIFICATIONS"
	stream, err := js.Stream(ctx, notifications)
	if err != nil {
		t.Fatal(err)
	}
	published := func(event scratchEvent) (first, last uint64) {
		t.Helper()
		sequenceOn := func(prefix string) uint64 {
			m, err := stream.GetLastMsgForSubject(ctx, "notifications.dispatch.issue."+prefix+issue+"."+event.Type)
			var envelope struct {
				ID string `json:"event_id"`
			}
			if err != nil || json.Unmarshal(m.Data, &envelope) != nil || envelope.ID != event.factID() {
				return 0
			}
			return m.Sequence
		}
		testwait.Eventually(t, "the exact Dispatch event "+event.factID()+" on the issue stream", func() bool {
			project := sequenceOn(r.cfg.Project + ".")
			if !recoverAnswer && project != 0 {
				first, last = project, project
				return true
			}
			legacy := sequenceOn("")
			if !recoverAnswer {
				first, last = legacy, legacy
				return legacy != 0
			}
			first, last = min(project, legacy), max(project, legacy)
			return first != 0
		})
		return first, last
	}
	acknowledged := func(event scratchEvent) uint64 {
		t.Helper()
		_, sequence := published(event)
		dispatchHandled(t, js, r.cfg.Project, sequence)
		return sequence
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(owner.session, r.cfg.Project, false, keyThumbprint(t, key))
	writer := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	asOwner := func(method, path string, input any) (int, []byte) {
		return dispatchAnswerWithClient(t, writer, r.baseURL, method, path, input, func(req *http.Request) {
			req.Header.Set("Authorization", "DPoP "+token)
		})
	}
	command := func(id, suffix string, body map[string]any) (int, []byte) {
		return asOwner(http.MethodPut, "/api/v2/issues/"+issue+"/workflow/waits/"+id+suffix, body)
	}
	opened := 0
	open := func() dispatch.WorkflowAsk {
		t.Helper()
		opened++
		status, raw := asOwner(http.MethodPost, "/api/v2/issues/"+issue+"/asks", map[string]any{"question": fmt.Sprintf("Which release should ship in region %d?", opened)})
		var got struct {
			ID string `json:"id"`
		}
		if status != http.StatusCreated || json.Unmarshal(raw, &got) != nil || got.ID == "" {
			t.Fatalf("open ask = %d %s", status, raw)
		}
		for _, ask := range r.basisWorkflow(issue).People.Asks {
			if ask.ID == got.ID && ask.State == "open" && ask.Revision > 0 {
				return ask
			}
		}
		t.Fatalf("missing open ask %s", got.ID)
		return dispatch.WorkflowAsk{}
	}
	answer := func(ask dispatch.WorkflowAsk) scratchEvent {
		t.Helper()
		dispatchCallAs(t, r.baseURL, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
			"state": "answered", "text": "Use the release branch.", "expected_edited_at": nil,
		}, nil, asPerson)
		return r.newestEvent(issue, "ask.answered", nil)
	}
	readWait := func(id string) dispatch.WorkflowWait {
		t.Helper()
		for _, row := range r.basisWorkflow(issue).People.Waits {
			if row.ID == id {
				return row
			}
		}
		t.Fatalf("Dispatch lost the declaration %s", id)
		return dispatch.WorkflowWait{}
	}
	declare := func(ask dispatch.WorkflowAsk, id string, deadline time.Time) dispatch.WorkflowWait {
		t.Helper()
		status, raw := command(id, "", map[string]any{"ask_id": ask.ID, "ask_revision": ask.Revision, "deadline": deadline})
		if status != http.StatusOK {
			t.Fatalf("declare wait %s = %d %s", id, status, raw)
		}
		w := readWait(id)
		if !w.Current || w.Declared == nil || w.Declared.Actor.ID != owner.session || w.AskID != ask.ID || w.AskRevision != ask.Revision || w.Deadline == nil || !w.Deadline.Equal(deadline) {
			t.Fatalf("declared wait %+v does not match ask %s revision %d due %s", w, ask.ID, ask.Revision, deadline)
		}
		return w
	}
	confirm := func(w dispatch.WorkflowWait, kind string, source int64) {
		t.Helper()
		identity := fmt.Sprintf("person/%s/%d/%s/%d", w.ID, w.Declared.EventID, kind, source)
		mark := issue + "/" + identity
		if !r.processed("person-wait-reconciliation", mark) {
			t.Fatalf("missing wait resolution by reconciliation for %s (ask %s revision %d, %s %d)", w.ID, w.AskID, w.AskRevision, kind, source)
		}
		var count int
		var saved string
		if err := r.pool.QueryRow(ctx, `select count(*), coalesce(max(payload->>'task'), '') from outbox_written
			where issue=$1 and kind='supervise' and payload->>'role'='architect' and payload->>'waitId'=$2`, issue, identity).Scan(&count, &saved); err != nil {
			t.Fatal(err)
		}
		if count != 1 || !strings.Contains(saved, w.ID) || !strings.Contains(saved, w.Link) || !strings.Contains(saved, fmt.Sprintf("revision %d", w.AskRevision)) || !strings.Contains(saved, fmt.Sprintf("%s_event_id=%d", kind, source)) {
			t.Fatalf("saved %d architect tasks for %s: %q", count, identity, saved)
		}
		prompt := sh.prompt()
		if prompt.DeliveryID == "" || !strings.Contains(prompt.Message, saved) {
			t.Fatalf("prompt %q did not deliver the saved task %q", prompt.Message, saved)
		}
		var body, binding string
		if err := r.pool.QueryRow(ctx, `select task, wait_id from pending_task_deliveries where claim_token=$1 and delivery_id=$2`,
			string(claim), prompt.DeliveryID).Scan(&body, &binding); err != nil || binding != identity || body != saved {
			t.Fatalf("saved delivery %s of %s = %q, %q, %v", prompt.DeliveryID, claim, binding, body, err)
		}
		take(prompt)
		status, raw := command(w.ID, "/acknowledgement", map[string]any{kind + "_event_id": source, "disposition": "received"})
		if status != http.StatusOK {
			t.Fatalf("acknowledge %s = %d %s", w.ID, status, raw)
		}
		got := readWait(w.ID)
		if got.Acknowledged == nil || got.Acknowledged.Actor.ID != owner.session || got.AcknowledgedEventID == nil || *got.AcknowledgedEventID != got.Acknowledged.EventID || got.Disposition != "received" || got.Declared.EventID != w.Declared.EventID {
			t.Fatalf("wait %s has no matching receipt: %+v", w.ID, got)
		}
		ack := r.newestEvent(issue, "workflow.wait.acknowledged", nil)
		var fields map[string]any
		if ack.ID != *got.AcknowledgedEventID || json.Unmarshal(ack.Payload, &fields) != nil || fields["wait_id"] != w.ID || fields[kind+"_event_id"] != float64(source) {
			t.Fatalf("acknowledgement does not name %s: %s", identity, ack.Payload)
		}
		t.Logf("%s %s ask=%s revision=%d declaration=%d source=person-wait-reconciliation %s=%d delivery=%s architect=%s ack=%d body=%q", issue, w.ID, w.AskID, w.AskRevision, w.Declared.EventID, kind, source, prompt.DeliveryID, owner.session, ack.ID, saved)
	}
	if recoverAnswer {
		deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
		first := open()
		w := declare(first, uuid.NewString(), deadline)
		acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil))
		if w.Answered != nil || !awaitingIssueAnswer(r.basisWorkflow(issue), time.Now()) {
			t.Fatalf("wait %s was not standing before the disconnect: %+v", w.ID, w)
		}
		durable := "legion-go-" + r.cfg.Project + "-dispatch"
		if _, err := js.PauseConsumer(ctx, notifications, durable, deadline); err != nil {
			t.Fatalf("hold the live Dispatch envelopes: %v", err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, _ = js.ResumeConsumer(cleanup, notifications, durable)
		}()
		const disconnected = `"msg":"NATS connection lost"`
		lost := strings.Count(r.logs.String(), disconnected)
		intakeConnection.Cut()
		defer intakeConnection.Restore()
		testwait.Eventually(t, "the daemon's broker connection to drop", func() bool {
			return strings.Count(r.logs.String(), disconnected) > lost
		})
		holdPersonWake.Store(true)
		event := answer(first)
		firstSeq, lastSeq := published(event)
		identity := fmt.Sprintf("person/%s/%d/answer/%d", w.ID, w.Declared.EventID, event.ID)
		standing := readWait(w.ID)
		if standing.Answered == nil || standing.Answered.EventID != event.ID || standing.Acknowledged != nil {
			t.Fatalf("Dispatch did not retain answer %d for its unacknowledged wait %s: %+v", event.ID, w.ID, standing)
		}
		wakes := func() (pending, written int) {
			t.Helper()
			if err := r.pool.QueryRow(ctx, `select
				(select count(*) from outbox where issue=$1 and kind='supervise' and payload->>'waitId'=$2),
				(select count(*) from outbox_written where issue=$1 and kind='supervise' and payload->>'waitId' like $3)`,
				issue, identity, "person/"+w.ID+"/%").Scan(&pending, &written); err != nil {
				t.Fatal(err)
			}
			return pending, written
		}
		if pending, written := wakes(); pending != 0 || written != 0 {
			t.Fatalf("before reconnect, wait %s already has %d pending wakes and %d writes", w.ID, pending, written)
		}
		intakeConnection.Restore()
		testwait.Eventually(t, "reconnect to queue the answer's durable wake", func() bool {
			pending, _ := wakes()
			return pending > 0
		})
		if pending, written := wakes(); pending != 1 || written != 1 {
			t.Fatalf("before live delivery, recovered answer %d has %d pending wakes and %d writes, want one of each", event.ID, pending, written)
		}
		consumer, err := stream.Consumer(ctx, durable)
		if err != nil {
			t.Fatal(err)
		}
		before := consumer.CachedInfo()
		if !before.Paused || before.Delivered.Stream >= firstSeq || before.AckFloor.Stream >= firstSeq {
			t.Fatalf("answer %d at stream sequence %d reached the consumer before release: paused=%t delivered=%d acknowledged=%d",
				event.ID, firstSeq, before.Paused, before.Delivered.Stream, before.AckFloor.Stream)
		}
		was := r.record(issue)
		watchedAnswer.Store(event.ID)
		if _, err := js.ResumeConsumer(ctx, notifications, durable); err != nil {
			t.Fatalf("release the original answer envelopes at sequences %d and %d: %v", firstSeq, lastSeq, err)
		}
		dispatchHandled(t, js, r.cfg.Project, lastSeq)
		t.Logf("recovered answer %d was held at consumer acknowledgement %d, then acknowledged through stream sequence %d", event.ID, before.AckFloor.Stream, lastSeq)
		if pending, written := wakes(); pending != 1 || written != 1 {
			t.Fatalf("live copy of recovered answer %d left %d pending wakes and %d writes, want one of each", event.ID, pending, written)
		}
		if reads := len(answerEventReads.all()); reads != 0 {
			t.Fatalf("live copy of recovered answer %d repeated %d by-ID event reads", event.ID, reads)
		}
		if got := r.record(issue); got.Status != was.Status || got.Phase != was.Phase || got.Generation != was.Generation {
			t.Fatalf("live copy of recovered answer %d changed issue %s from %s/%s generation %d to %s/%s generation %d",
				event.ID, issue, was.Status, was.Phase, was.Generation, got.Status, got.Phase, got.Generation)
		}
		holdPersonWake.Store(false)
		confirm(w, "answer", event.ID)
		later := open()
		next := declare(later, uuid.NewString(), deadline)
		acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil))
		fresh := answer(later)
		if fresh.ID <= event.ID || fresh.Seq <= event.Seq {
			t.Fatalf("second wait %s did not get a distinct later answer: first=%+v second=%+v", next.ID, event, fresh)
		}
		acknowledged(fresh)
		confirm(next, "answer", fresh.ID)
		testwait.Eventually(t, "the two delivered person wakes to leave the outbox", func() bool {
			var pending int
			if err := r.pool.QueryRow(ctx, `select count(*) from outbox where issue=$1 and kind='supervise'
				and (payload->>'waitId' like $2 or payload->>'waitId' like $3)`,
				issue, "person/"+w.ID+"/%", "person/"+next.ID+"/%").Scan(&pending); err != nil {
				t.Fatal(err)
			}
			return pending == 0
		})
		if _, written := wakes(); written != 1 || len(answerEventReads.all()) != 0 {
			t.Fatalf("after a later answer, recovered answer %d has %d wake writes and %d by-ID reads, want one wake and no reads",
				event.ID, written, len(answerEventReads.all()))
		}
		if got := slot(); got != original || launches != r.launches(string(claim)) || len(r.asks(issue)) != opened {
			t.Fatalf("wait changed slot %s to %s, restarted the architect, or created an ask", original, got)
		}
		return
	}
	first := open()
	event := answer(first)
	seq := acknowledged(event)
	t.Logf("answer %d on %s acknowledged at stream sequence %d before registration", event.ID, first.ID, seq)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	w := declare(first, uuid.NewString(), deadline)
	if w.Answered == nil || w.Answered.EventID != event.ID || w.Answered.Sequence >= w.Declared.Sequence {
		t.Fatalf("registration lost the preceding answer: %+v", w)
	}
	acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil))
	assertPersonWaitWithoutClaim(t, r.basisWorkflow(issue), fmt.Sprintf("person/%s/%d/answer/%d", w.ID, w.Declared.EventID, event.ID))
	confirm(w, "answer", event.ID)
	if after := acknowledged(event); after != seq {
		t.Fatalf("a live copy of the answer arrived after registration at %d, before %d", after, seq)
	}
	other := r.create(asSession, "A different release", nil).Key
	var foreign struct {
		ID string `json:"id"`
	}
	dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+other+"/asks", map[string]string{"question": "Who should release?"}, &foreign, asSession)
	closed := open()
	r.resolveAsk(closed.ID, asPerson)
	for _, invalid := range []dispatch.WorkflowAsk{
		{ID: uuid.NewString(), Revision: 1}, {ID: foreign.ID, Revision: r.newestEvent(other, "ask.opened", nil).Seq}, closed,
	} {
		id := uuid.NewString()
		status, raw := command(id, "", map[string]any{"ask_id": invalid.ID, "ask_revision": invalid.Revision, "deadline": deadline})
		if status != http.StatusNotFound && status != http.StatusConflict && status != http.StatusBadRequest {
			t.Fatalf("invalid ask %s = %d %s", invalid.ID, status, raw)
		}
		if slices.ContainsFunc(r.basisWorkflow(issue).People.Waits, func(row dispatch.WorkflowWait) bool { return row.ID == id }) {
			t.Fatalf("invalid declaration %s suppressed work", id)
		}
		t.Logf("refused wait %s ask=%s revision=%d status=%d", id, invalid.ID, invalid.Revision, status)
	}
	standing := open()
	old := declare(standing, uuid.NewString(), deadline)
	acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil))
	if !awaitingIssueAnswer(r.basisWorkflow(issue), time.Now()) {
		t.Fatal("an open declaration did not defer the first start")
	}
	status, raw := command(old.ID, "/acknowledgement", map[string]any{"deadline_event_id": old.Declared.EventID, "disposition": "received"})
	if status != http.StatusConflict {
		t.Fatalf("premature acknowledgement = %d %s", status, raw)
	}
	if status, raw := asOwner(http.MethodPatch, "/api/v1/asks/"+standing.ID, map[string]any{"question": "Which revised release should ship?"}); status != http.StatusOK {
		t.Fatalf("edit the open ask = %d %s", status, raw)
	}
	standing.Revision = r.newestEvent(issue, "ask.edited", nil).Seq
	next := declare(standing, uuid.NewString(), time.Now().UTC().Add(2*time.Second).Truncate(time.Microsecond))
	if old = readWait(old.ID); old.Current || old.Acknowledged != nil {
		t.Fatalf("retired wait still stands: %+v", old)
	}
	acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil))
	if tag, err := r.pool.Exec(ctx, `update outbox set next_at=now() where issue=$1 and kind='wait_due' and payload->>'id' in ($2,$3)`, issue, old.ID, next.ID); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("early and retired timers = %v, %v", tag, err)
	}
	testwait.Eventually(t, "consume the retired timer and return the early timer to its deadline", func() bool {
		var ok bool
		if err := r.pool.QueryRow(ctx, `select not exists(select 1 from outbox where issue=$1 and kind='wait_due' and payload->>'id'=$2)
			and exists(select 1 from outbox where issue=$1 and kind='wait_due' and payload->>'id'=$3 and next_at >= $4)`, issue, old.ID, next.ID, next.Deadline).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	})
	t.Logf("retired %s revision=%d, replaced by %s revision=%d", old.ID, old.AskRevision, next.ID, next.AskRevision)
	testwait.Eventually(t, "a wake for the exact deadline", func() bool {
		return r.processed("person-wait-reconciliation", fmt.Sprintf("%s/person/%s/%d/deadline/%d", issue, next.ID, next.Declared.EventID, next.Declared.EventID))
	})
	if time.Now().Before(*next.Deadline) {
		t.Fatal("deadline woke the architect early")
	}
	confirm(next, "deadline", next.Declared.EventID)
	if got := slot(); got != original || launches != r.launches(string(claim)) || r.d.state().Issues[issue].Slot == nil || len(r.asks(issue)) != opened {
		t.Fatalf("wait changed slot %s to %s, restarted the architect, or created an ask", original, got)
	}
	t.Logf("slot before and after %s, launches=%d, asks=%d", original, launches, opened)
}

func assertPersonWaitWithoutClaim(t *testing.T, snapshot dispatch.WorkflowSnapshot, identity string) {
	t.Helper()
	ctx := t.Context()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	for _, sql := range []string{
		`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		 values ($1, split_part($1,'-',1), $1, 'Waiting for a decision', 'admitted', 1, 'in_progress', 'A', 1)`,
		`insert into slots (issue, index, admitted_at) values ($1, 0, now())`,
	} {
		if _, err := st.Pool().Exec(ctx, sql, snapshot.Issue); err != nil {
			t.Fatal(err)
		}
	}
	work := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), dispatchProject: snapshot.Project}
	for range 2 {
		if err := work.reconcilePersonWaits(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	var claims, starts int
	if err := st.Pool().QueryRow(ctx, `select (select count(*) from claims), count(*) from outbox
		where issue=$1 and kind='supervise' and payload->>'op'='start' and payload->>'role'='architect' and payload->>'waitId'=$2`,
		snapshot.Issue, identity).Scan(&claims, &starts); err != nil || claims != 0 || starts != 1 {
		t.Fatalf("replay with no architect: claims=%d starts=%d error=%v", claims, starts, err)
	}
	t.Logf("without a live architect claims=%d durable starts=%d identity=%s", claims, starts, identity)
}
