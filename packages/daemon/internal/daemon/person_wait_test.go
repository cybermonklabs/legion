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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	r := newPersonHandoverRig(t, 1)
	ctx := t.Context()
	mounted := &built{}
	r.bootRuntime = fake.NewRuntime()
	r.tune = func(o *overrides) {
		o.runtime = fakeRuntime(r.bootRuntime, mounted).runtime
		o.outboxSweep = 100 * time.Millisecond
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
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	acknowledged := func(event scratchEvent) uint64 {
		t.Helper()
		var sequence uint64
		testwait.Eventually(t, fmt.Sprintf("the issue stream's copy of Dispatch event %s", event.factID()), func() bool {
			m, err := stream.GetLastMsgForSubject(ctx, "notifications.dispatch.issue."+r.cfg.Project+"."+issue+"."+event.Type)
			var envelope struct {
				ID string `json:"event_id"`
			}
			if err != nil || json.Unmarshal(m.Data, &envelope) != nil || envelope.ID != event.factID() {
				return false
			}
			sequence = m.Sequence
			return true
		})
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
	noLegacyWait := func(ask dispatch.WorkflowAsk) {
		t.Helper()
		if root := r.record(issue); root.Awaiting != nil || root.DeclaredSeq != 0 {
			t.Fatalf("question %s started a wait the architect did not declare: awaiting %+v, declared_seq %d", ask.ID, root.Awaiting, root.DeclaredSeq)
		}
	}
	retireDelivery := func(deliveryID string) {
		t.Helper()
		testwait.Eventually(t, "retire the architect delivery "+deliveryID, func() bool {
			var held bool
			if err := r.pool.QueryRow(ctx, `select exists (select 1 from pending_task_deliveries where claim_token=$1 and delivery_id=$2)`,
				string(claim), deliveryID).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return !held
		})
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
	editAsk := func(ask dispatch.WorkflowAsk, question string) dispatch.WorkflowAsk {
		t.Helper()
		if status, raw := asOwner(http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{"question": question}); status != http.StatusOK {
			t.Fatalf("edit the open ask %s = %d %s", ask.ID, status, raw)
		}
		revision := r.newestEvent(issue, "ask.edited", nil).Seq
		if revision <= ask.Revision {
			t.Fatalf("edit of ask %s kept revision %d, want a revision after %d", ask.ID, revision, ask.Revision)
		}
		ask.Revision = revision
		return ask
	}
	noExtraDelivery := func(identity string, row int64) {
		t.Helper()
		var extra int64
		var pending string
		if err := r.pool.QueryRow(ctx, `select
			coalesce((select id from outbox_written where issue=$1 and id>$2 and kind='supervise'
				and payload->>'op'='start' and payload->>'role'='architect' and payload->>'task'<>''
				order by id limit 1), 0),
			coalesce((select delivery_id from pending_task_deliveries where claim_token=$3 order by delivery_id limit 1), '')`,
			issue, row, string(claim)).Scan(&extra, &pending); err != nil {
			t.Fatal(err)
		}
		if extra != 0 || pending != "" {
			t.Fatalf("unexpected extra architect delivery after %s for claim %s: outbox row %d, pending %q", identity, claim, extra, pending)
		}
	}
	noExtraPrompt := func(identity string) {
		t.Helper()
		if err := sh.conn.SetReadDeadline(time.Now().Add(min(time.Second, testwait.Remaining(t)))); err != nil {
			t.Fatalf("set the shim read deadline after %s: %v", identity, err)
		}
		for {
			line, err := sh.lines.ReadBytes('\n')
			if errors.Is(err, os.ErrDeadlineExceeded) && len(line) == 0 {
				return
			}
			if err != nil {
				t.Fatalf("read the shim after %s: %v, partial frame %q", identity, err, line)
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Fatalf("decode the shim frame after %s: %v", identity, err)
			}
			switch f := frame.(type) {
			case shimwire.NegotiateProtocol:
				sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				sh.answerState(f.ID, sh.inTurn.Load())
			case shimwire.Prompt:
				t.Fatalf("unexpected extra architect prompt after %s for claim %s: delivery %s, prompt %s, body %q",
					identity, claim, f.DeliveryID, f.ID, f.Message)
			default:
				t.Fatalf("unexpected shim frame after %s: %#v", identity, f)
			}
		}
	}
	confirm := func(w dispatch.WorkflowWait, kind string, source int64) {
		t.Helper()
		identity := fmt.Sprintf("person/%s/%d/%s/%d", w.ID, w.Declared.EventID, kind, source)
		mark := issue + "/" + identity
		if !r.processed("person-wait-reconciliation", mark) {
			t.Fatalf("missing wait resolution by reconciliation for %s (ask %s revision %d, %s %d)", w.ID, w.AskID, w.AskRevision, kind, source)
		}
		var count int
		var row int64
		var saved string
		var queuedAt *time.Time
		if err := r.pool.QueryRow(ctx, `select count(*), coalesce(max(id), 0), coalesce(max(payload->>'task'), ''), max(next_at) from outbox_written
			where issue=$1 and kind='supervise' and payload->>'role'='architect' and payload->>'waitId'=$2`,
			issue, identity).Scan(&count, &row, &saved, &queuedAt); err != nil {
			t.Fatal(err)
		}
		if count != 1 || !strings.Contains(saved, w.ID) || !strings.Contains(saved, w.Link) || !strings.Contains(saved, fmt.Sprintf("revision %d", w.AskRevision)) || !strings.Contains(saved, fmt.Sprintf("%s_event_id=%d", kind, source)) {
			t.Fatalf("saved %d architect tasks for %s: %q", count, identity, saved)
		}
		if kind == "deadline" && (queuedAt == nil || queuedAt.Before(*w.Deadline)) {
			t.Fatalf("queued the deadline wake %s at %v before %s", identity, queuedAt, *w.Deadline)
		}
		prompt := sh.prompt()
		if prompt.DeliveryID != fmt.Sprintf("%s%d", outboxDeliveryPrefix, row) || !strings.Contains(prompt.Message, saved) {
			t.Fatalf("prompt delivery %s with body %q did not deliver outbox row %d for %s with task %q",
				prompt.DeliveryID, prompt.Message, row, identity, saved)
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
		acknowledged(ack)
		retireDelivery(prompt.DeliveryID)
		testwait.Eventually(t, "finish the outbox work for "+identity, func() bool {
			var finished bool
			if err := r.pool.QueryRow(ctx, `select not exists (select 1 from outbox where id=$1
				or (issue=$2 and kind='wait_due' and payload->>'id'=$3 and payload->>'declarationEvent'=$4))`,
				row, issue, w.ID, fmt.Sprint(w.Declared.EventID)).Scan(&finished); err != nil {
				t.Fatal(err)
			}
			return finished
		})
		noExtraDelivery(identity, row)
		noExtraPrompt(identity)
		noExtraDelivery(identity, row)
		t.Logf("%s %s ask=%s revision=%d declaration=%d source=person-wait-reconciliation %s=%d delivery=%s architect=%s ack=%d body=%q", issue, w.ID, w.AskID, w.AskRevision, w.Declared.EventID, kind, source, prompt.DeliveryID, owner.session, ack.ID, saved)
	}
	first := open()
	event := answer(first)
	seq := acknowledged(event)
	noLegacyWait(first)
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
	other := r.create(asSession, "A different release", map[string]any{
		"spec": "The nightly backup moves to another region.\n",
	}).Key
	var foreign struct {
		ID string `json:"id"`
	}
	dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+other+"/asks", map[string]string{"question": "Who should release?"}, &foreign, asSession)
	closed := open()
	r.resolveAsk(closed.ID, asPerson)
	acknowledged(r.newestEvent(issue, "ask.resolved", nil))
	noLegacyWait(closed)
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
	side := open()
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
	unresolved := func(after string) {
		t.Helper()
		var marks, starts int
		if err := r.pool.QueryRow(ctx, `select (select count(*) from processed_events where source='person-wait-reconciliation' and event_id like $1),
			(select count(*) from outbox_written where issue=$2 and kind='supervise' and payload->>'waitId' like $3)`,
			issue+"/person/"+old.ID+"/%", issue, "person/"+old.ID+"/%").Scan(&marks, &starts); err != nil {
			t.Fatal(err)
		}
		if got := readWait(old.ID); marks != 0 || starts != 0 || !got.Current || got.Answered != nil || got.Acknowledged != nil {
			t.Fatalf("%s resolved wait %s: resolutions=%d architect tasks=%d wait=%+v", after, old.ID, marks, starts, got)
		}
	}
	moved := r.setStatus(other, "todo")
	sideAnswer := answer(side)
	acknowledged(sideAnswer)
	noLegacyWait(side)
	unresolved(fmt.Sprintf("the status move of %s and the answer %d to ask %s", other, sideAnswer.ID, side.ID))
	t.Logf("wait %s stayed unresolved after %s moved to %s at %d and ask %s's answer %d started no other wait", old.ID, other, moved.Status, moved.LastSeq, side.ID, sideAnswer.ID)
	standing = editAsk(standing, "Which revised release should ship?")
	rearmed := declare(standing, uuid.NewString(), deadline)
	if old = readWait(old.ID); old.Current || old.Acknowledged != nil {
		t.Fatalf("retired wait still stands: %+v", old)
	}
	acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil))
	if tag, err := r.pool.Exec(ctx, `update outbox set next_at=now() where issue=$1 and kind='wait_due' and payload->>'id' in ($2,$3)`, issue, old.ID, rearmed.ID); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("early and retired timers = %v, %v", tag, err)
	}
	deadlineWoke := func(w dispatch.WorkflowWait) bool {
		return r.processed("person-wait-reconciliation", fmt.Sprintf("%s/person/%s/%d/deadline/%d", issue, w.ID, w.Declared.EventID, w.Declared.EventID))
	}
	noPrematureWake := func(w dispatch.WorkflowWait) {
		t.Helper()
		if deadlineWoke(w) {
			t.Fatalf("unexpected deadline wake for wait %s on ask %s revision %d due %s", w.ID, w.AskID, w.AskRevision, *w.Deadline)
		}
	}
	testwait.Eventually(t, "consume retired timer "+old.ID+" and rearm early timer "+rearmed.ID+" at its declared deadline", func() bool {
		var retired, current, retried bool
		if err := r.pool.QueryRow(ctx, `with timers as (
			select payload, next_at, attempts, last_error from outbox where issue=$1 and kind='wait_due'
		)
		select not exists (select 1 from timers where payload->>'id'=$2),
			exists (select 1 from timers where payload->>'id'=$3 and payload->>'declarationEvent'=$4),
			exists (select 1 from timers where payload->>'id'=$3 and payload->>'declarationEvent'=$4
				and attempts>0 and next_at=$5 and last_error='the person wait deadline has not arrived')`,
			issue, old.ID, rearmed.ID, fmt.Sprint(rearmed.Declared.EventID), *rearmed.Deadline).Scan(&retired, &current, &retried); err != nil {
			t.Fatal(err)
		}
		if !current {
			t.Fatalf("early timer %s for ask %s revision %d disappeared before its rearm at %s was observed (retired timer %s absent: %t)",
				rearmed.ID, rearmed.AskID, rearmed.AskRevision, *rearmed.Deadline, old.ID, retired)
		}
		noPrematureWake(old)
		noPrematureWake(rearmed)
		return retired && retried
	})
	if got := readWait(rearmed.ID); !got.Current || got.AskID != standing.ID || got.AskRevision != standing.Revision {
		t.Fatalf("rearmed wait %+v does not stand on ask %s revision %d", got, standing.ID, standing.Revision)
	}
	t.Logf("retired %s revision=%d, replaced by %s revision=%d", old.ID, old.AskRevision, rearmed.ID, rearmed.AskRevision)

	standing = editAsk(standing, "Which release should ship by the deadline?")
	if got := readWait(rearmed.ID); got.Current || got.Acknowledged != nil {
		t.Fatalf("retired wait still stands: %+v", got)
	}
	next := declare(standing, uuid.NewString(), time.Now().UTC().Add(2*time.Second).Truncate(time.Microsecond))
	testwait.Eventually(t, "a wake for the exact deadline of wait "+next.ID, func() bool {
		return deadlineWoke(next)
	})
	if time.Now().Before(*next.Deadline) {
		t.Fatal("deadline woke the architect early")
	}
	confirm(next, "deadline", next.Declared.EventID)
	noPrematureWake(old)
	noPrematureWake(rearmed)
	if got := slot(); got != original || launches != r.launches(string(claim)) || r.d.state().Issues[issue].Slot == nil || len(r.asks(issue)) != opened {
		t.Fatalf("wait changed slot %s to %s, restarted the architect, or created an ask", original, got)
	}
	t.Logf("slot before and after %s, launches=%d, asks=%d", original, launches, opened)
}

type askingArchitect struct {
	t       *testing.T
	r       *personHandoverRig
	issue   string
	owner   rigArchitect
	token   claim.Token
	mounted *built
	sh      *shim
}

func newAskingArchitect(t *testing.T, title string) *askingArchitect {
	t.Helper()
	r := newPersonHandoverRig(t, 1)
	mounted := &built{}
	r.bootRuntime = fake.NewRuntime()
	r.tune = func(o *overrides) {
		o.runtime = fakeRuntime(r.bootRuntime, mounted).runtime
		o.outboxSweep = 100 * time.Millisecond
	}
	r.boot()
	issue := r.create(asSession, title, map[string]any{"labels": []string{"legion"}}).Key
	r.admit(issue)
	a := &askingArchitect{t: t, r: r, issue: issue, owner: r.architects[issue], token: r.architectToken(issue), mounted: mounted}
	a.sh = dialShim(t, a.address(), a.owner.launch.BootToken)
	r.ready(issue)
	a.take(a.sh.prompt())
	testwait.Eventually(t, "Dispatch to recognize the architect registered with the daemon", func() bool {
		return slices.ContainsFunc(scratchRoleHolders(t, r.baseURL, r.scratch.token, issue), func(h dispatch.RoleHolder) bool {
			return h.Role == "architect" && h.Session == a.owner.session && h.Claim == string(a.token)
		})
	})
	recordOutboxWrites(t, r.pool)
	return a
}

func (a *askingArchitect) address() string {
	a.mounted.mu.Lock()
	defer a.mounted.mu.Unlock()
	return a.mounted.address
}

func (a *askingArchitect) take(p shimwire.Prompt) {
	a.sh.send(shimwire.Response{ID: p.ID, Command: shimwire.TypePrompt, Success: true})
	a.sh.send(shimwire.AgentStart{DeliveryID: p.DeliveryID})
	a.sh.send(shimwire.AgentEnd{})
	a.sh.send(shimwire.PromptResult{ID: p.ID, AgentInvoked: true})
}

func (a *askingArchitect) as(session string) func(method, path string, input any) (int, []byte) {
	t := a.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, a.r.cfg.Project, false, keyThumbprint(t, key))
	writer := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return func(method, path string, input any) (int, []byte) {
		return dispatchAnswerWithClient(t, writer, a.r.baseURL, method, path, input, func(req *http.Request) {
			req.Header.Set("Authorization", "DPoP "+token)
		})
	}
}

func (a *askingArchitect) open(call func(method, path string, input any) (int, []byte), question string) dispatch.WorkflowAsk {
	t := a.t
	t.Helper()
	status, raw := call(http.MethodPost, "/api/v2/issues/"+a.issue+"/asks", map[string]any{"question": question})
	var got struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &got) != nil || got.ID == "" {
		t.Fatalf("open ask = %d %s", status, raw)
	}
	for _, ask := range a.r.basisWorkflow(a.issue).People.Asks {
		if ask.ID == got.ID && ask.State == "open" && ask.Revision > 0 {
			return ask
		}
	}
	t.Fatalf("missing open ask %s", got.ID)
	return dispatch.WorkflowAsk{}
}

func (a *askingArchitect) answer(ask dispatch.WorkflowAsk) scratchEvent {
	t := a.t
	t.Helper()
	dispatchCallAs(t, a.r.baseURL, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "text": "Use the release branch.", "expected_edited_at": nil,
	}, nil, asPerson)
	return a.r.newestEvent(a.issue, "ask.answered", nil)
}

func (a *askingArchitect) waitless() {
	t := a.t
	t.Helper()
	if root := a.r.record(a.issue); root.Awaiting != nil || root.DeclaredSeq != 0 {
		t.Fatalf("%s holds a wait the architect did not declare: awaiting %+v, declared_seq %d", a.issue, root.Awaiting, root.DeclaredSeq)
	}
}

func (a *askingArchitect) handled(event scratchEvent) {
	t := a.t
	t.Helper()
	ctx := testwait.Context(t)
	js := workflowJetStream(t, a.r.scratch.natsURL)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	subject := dispatchSubject(a.r.cfg.Project+"."+a.issue, event.Type)
	var newest uint64
	testwait.Eventually(t, fmt.Sprintf("Dispatch event %s to be the newest on %s", event.factID(), subject), func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != event.factID() {
			return false
		}
		newest = message.Sequence
		return true
	})
	dispatchHandled(t, js, a.r.cfg.Project, newest)
}

func (a *askingArchitect) delivered(source, identity string) string {
	t := a.t
	t.Helper()
	r := a.r
	testwait.Eventually(t, "the architect's task "+identity, func() bool {
		return r.processed(source, a.issue+"/"+identity)
	})
	var count int
	var saved string
	if err := r.pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload->>'task'), '') from outbox_written
		where issue=$1 and kind='supervise' and payload->>'role'='architect' and payload->>'waitId'=$2`, a.issue, identity).Scan(&count, &saved); err != nil {
		t.Fatal(err)
	}
	if count != 1 || saved == "" {
		t.Fatalf("saved %d architect tasks for %s: %q", count, identity, saved)
	}
	prompt := a.sh.prompt()
	if prompt.DeliveryID == "" || !strings.Contains(prompt.Message, saved) {
		t.Fatalf("prompt %q did not deliver the saved task %q", prompt.Message, saved)
	}
	var body, binding string
	if err := r.pool.QueryRow(t.Context(), `select task, wait_id from pending_task_deliveries where claim_token=$1 and delivery_id=$2`,
		string(a.token), prompt.DeliveryID).Scan(&body, &binding); err != nil || binding != identity || body != saved {
		t.Fatalf("saved delivery %s of %s = %q, %q, %v", prompt.DeliveryID, a.token, binding, body, err)
	}
	a.take(prompt)
	return saved
}

func TestAnAnswerToTheReplacedArchitectSessionsQuestionReachesTheArchitect(t *testing.T) {
	a := newAskingArchitect(t, "Ask before a fresh session takes the role")
	r, ctx := a.r, t.Context()
	earlier := uuid.NewString()
	tag, err := r.pool.Exec(ctx, `insert into claim_sessions (project, kind, name, claim, recorded_at)
		select c.project, 'session', $2, c.token, held.recorded_at - interval '1 hour' from claims c
		join claim_sessions held on held.project = c.project and held.kind = 'session' and held.name = c.session and held.claim = c.token
		where c.token = $1 and c.session = $3`, string(a.token), earlier, a.owner.session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the earlier session %s of %s = %v, %v", earlier, a.token, tag, err)
	}
	asked := a.open(a.as(earlier), "Which region should the nightly backup move to?")
	if asked.Author.Kind != "session" || asked.Author.ID != earlier {
		t.Fatalf("ask %s was opened by %+v, want session %s", asked.ID, asked.Author, earlier)
	}
	r.applied(r.newestEvent(a.issue, "ask.opened", nil))
	a.waitless()
	event := a.answer(asked)
	identity := fmt.Sprintf("person/ask/%s/answer/%d", asked.ID, event.ID)
	saved := a.delivered(personWaitWritten, identity)
	if !strings.Contains(saved, asked.Link) || !strings.Contains(saved, earlier) {
		t.Fatalf("task %q does not name ask %s or the session %s that asked it", saved, asked.Link, earlier)
	}
	r.applied(event)
	a.waitless()
	t.Logf("%s ask=%s asked by %s, answered by event %d, told architect %s once as %s: %q", a.issue, asked.ID, earlier, event.ID, a.owner.session, identity, saved)
}

func TestAQuestionOpenedBeforeARestartAndAnsweredAfterItQueuesOneTask(t *testing.T) {
	a := newAskingArchitect(t, "Wait across a restart")
	r, ctx := a.r, t.Context()
	call := a.as(a.owner.session)
	asked := a.open(call, "Which release should ship after the restart?")
	opened := r.newestEvent(a.issue, "ask.opened", nil)
	a.handled(opened)
	a.waitless()
	id := uuid.NewString()
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if status, raw := call(http.MethodPut, "/api/v2/issues/"+a.issue+"/workflow/waits/"+id, map[string]any{
		"ask_id": asked.ID, "ask_revision": asked.Revision, "deadline": deadline,
	}); status != http.StatusOK {
		t.Fatalf("declare wait %s = %d %s", id, status, raw)
	}
	declared := r.newestEvent(a.issue, "workflow.wait.declared", nil)
	r.restart()
	a.sh = dialShimUntilAcked(t, a.address(), a.owner.launch.BootToken)
	testwait.Eventually(t, "the boot catch-up of "+a.issue+" through the declaration", func() bool {
		var through int64
		if err := r.pool.QueryRow(ctx, `select coalesce(caught_up_seq, 0) from issues where key=$1`, a.issue).Scan(&through); err != nil {
			t.Fatal(err)
		}
		return through >= declared.Seq
	})
	replayed := fmt.Sprintf("awaiting-catch-up:event:%s:%d:%d", a.issue, r.record(a.issue).Generation, opened.Seq)
	if !r.processed(catchUpSource, replayed) {
		t.Fatalf("the boot catch-up did not apply the question's opening %s", replayed)
	}
	a.waitless()
	event := a.answer(asked)
	var w dispatch.WorkflowWait
	for _, row := range r.basisWorkflow(a.issue).People.Waits {
		if row.ID == id {
			w = row
		}
	}
	if !w.Current || w.Declared == nil || w.Answered == nil || w.Answered.EventID != event.ID {
		t.Fatalf("wait %s does not hold the answer %d: %+v", id, event.ID, w)
	}
	identity := fmt.Sprintf("person/%s/%d/answer/%d", w.ID, w.Declared.EventID, event.ID)
	saved := a.delivered("person-wait-reconciliation", identity)
	r.applied(event)
	a.waitless()
	var resumes int
	if err := r.pool.QueryRow(ctx, `select count(*) from outbox_written where issue=$1 and kind='supervise' and payload->>'role'='architect'
		and payload ? 'awaiting'`, a.issue).Scan(&resumes); err != nil || resumes != 0 {
		t.Fatalf("the answer also queued %d resumes of a wait the architect did not declare, error %v", resumes, err)
	}
	t.Logf("%s ask=%s opened at %d before the restart, replayed as %s, answered by event %d: one task %s %q", a.issue, asked.ID, opened.Seq, replayed, event.ID, identity, saved)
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

func TestAPersonsAnswerReachesAnArchitectThatWorksAnotherRolesTask(t *testing.T) {
	t.Parallel()
	r := newHeldTaskRig(t, func(rig *heldTaskRig) {
		rig.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
			return (&workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, dispatch: rig.runner.dispatch}).waitTaskCurrent(ctx, c, id)
		}
	})
	m, found := r.sup.Machine(r.token)
	if !found {
		t.Fatal("the architect has no claim")
	}
	if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), supervise.EndsWithIssue, claim.RoleImplementer, "the next task has another role"); err != nil {
		t.Fatalf("end the architect's session for its implementer task: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	if err := m.StartTaskProcess(r.ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
		t.Fatalf("start the process of the implementer's task: %v", err)
	}
	answerLaunch(t, r.ctx, m, r.token, "ses-implementer")
	if c := m.Claim(); c.Role != claim.RoleImplementer || !supervise.SaidReady(c.State) {
		t.Fatalf("the architect's claim is %s as %s; want it ready as the implementer", c.State, c.Role)
	}
	r.runner.dispatch = answeredWaitBoard{snapshot: answeredWait(r.root.Key)}
	waits := personWaits(answeredWait(r.root.Key), time.Now())
	if len(waits) != 1 {
		t.Fatalf("the board shows %d ended waits, want one", len(waits))
	}
	id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, r.root.Key, record.SuperviseRequest{Op: "start", Tree: r.root.Tree, Role: claim.RoleArchitect,
		Generation: r.root.Generation, WaitID: waits[0].deliveryID(), Task: "Your wait ended by answer."}, time.Now()))
	runLeased(t, r.runner, id)
	testwait.Eventually(t, "the person's answer to reach the architect", func() bool {
		return slices.ContainsFunc(r.conn.Prompts(), func(p fake.Prompt) bool { return p.DeliveryID == fmt.Sprintf("outbox:%d", id) })
	})
}

func TestAPersonsAnswerIsOnlyForTheArchitectThatWaited(t *testing.T) {
	t.Parallel()
	r := newHeldTaskRig(t)
	issue := r.root.Key
	board := answeredWait(issue)
	w := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatch: answeredWaitBoard{snapshot: board}}
	id := personWaits(board, time.Now())[0].deliveryID()
	for _, tc := range []struct {
		issue  string
		waiter claim.Role
		works  claim.Role
		want   bool
	}{
		{issue, claim.RoleArchitect, claim.RoleArchitect, true},
		{issue, claim.RoleArchitect, claim.RoleImplementer, true},
		{issue, claim.RoleImplementer, claim.RoleImplementer, false},
		{issue, claim.RoleReviewer, claim.RoleImplementer, false},
		{r.child.Key, claim.RoleArchitect, claim.RoleImplementer, false},
	} {
		token, err := claim.NewToken("legion", tc.issue, tc.waiter)
		if err != nil {
			t.Fatal(err)
		}
		got, err := w.waitTaskCurrent(t.Context(), supervise.Claim{Project: "legion", Issue: tc.issue, Role: tc.works, Token: token}, id)
		if err != nil || got != tc.want {
			t.Errorf("the answer for the architect of %s is current for the %s of %s that works as %s: %t (%v), want %t",
				issue, tc.waiter, tc.issue, tc.works, got, err, tc.want)
		}
	}
}

var (
	askerRegistered = time.Date(2026, 10, 23, 16, 0, 0, 0, time.UTC)
	askerLeft       = askerRegistered.Add(time.Hour)
	gapAnswer       = askerLeft.Add(30 * time.Minute)
	nextRegistered  = askerLeft.Add(time.Hour)
)

func answeredBefore(answered time.Time) dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{Issue: "CAPTURE-100", Project: "CAPTURE", Open: true, Status: "in_progress", People: &dispatch.WorkflowPeople{
		Asks: []dispatch.WorkflowAsk{{ID: "ask-q", Link: "dispatch://CAPTURE-100/ask/ask-q", Kind: record.AskQuestion, State: "answered", Revision: 9,
			Author:   dispatch.Actor{Kind: "session", ID: "session-asker"},
			Answered: &dispatch.WorkflowPeopleSource{EventID: 1012, Sequence: 12, At: answered, Actor: alice}}},
	}}
}

const gapAnswerID = "person/ask/ask-q/answer/1012"

func handoffClaim(t *testing.T, current string, abandoned bool, sessions map[string]time.Time) (*store.Pool, *workflowRuntime, *declaringDispatch) {
	t.Helper()
	client := &declaringDispatch{awaitingDispatch: &awaitingDispatch{}}
	pool, w := catchUpRig(t, client, 0)
	slottedCapture(t, pool, nil, nil)
	var left *string
	if abandoned {
		encoded, err := json.Marshal(supervise.AbandonedSession{Session: "session-asker", Why: "a fresh session was asked for", At: askerLeft})
		if err != nil {
			t.Fatal(err)
		}
		left = new(string(encoded))
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if _, err := tx.Exec(ctx, `update claims set session = $2, abandoned_session = $3::text::jsonb where token = $1`,
			"legion-capture-capture-100-architect", current, left); err != nil {
			return err
		}
		for name, at := range sessions {
			if _, err := tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim, recorded_at)
				values ('CAPTURE', 'session', $1, 'legion-capture-capture-100-architect', $2)`, name, at); err != nil {
				return err
			}
		}
		return nil
	})
	w.now = func() time.Time { return nextRegistered.Add(time.Hour) }
	return pool, w, client
}

func queuedAnswerTask(t *testing.T, pool *store.Pool) (int, string) {
	t.Helper()
	return queuedPersonTask(t, pool, gapAnswerID)
}

func queuedPersonTask(t *testing.T, pool *store.Pool, identity string) (int, string) {
	t.Helper()
	var count int
	var task string
	if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload->>'task'), '') from outbox
		where issue = 'CAPTURE-100' and kind = 'supervise' and payload->>'role' = 'architect' and payload->>'waitId' = $1`, identity).Scan(&count, &task); err != nil {
		t.Fatal(err)
	}
	return count, task
}

func TestAPersonsActNoDeclaredWaitTookReachesTheNextArchitect(t *testing.T) {
	t.Parallel()
	const link = "dispatch://CAPTURE-100/ask/ask-q"
	asker := dispatch.Actor{Kind: "session", ID: "session-asker"}
	for _, tc := range []struct {
		name     string
		snapshot func() dispatch.WorkflowSnapshot
		events   []json.RawMessage
		identity string
		told     bool
	}{
		{name: "an answer to the question's revision after the one its wait was declared on", identity: gapAnswerID, told: true,
			snapshot: func() dispatch.WorkflowSnapshot {
				s := answeredBefore(gapAnswer)
				s.People.Waits = []dispatch.WorkflowWait{{ID: "wait-1", AskID: "ask-q", AskRevision: 7, Link: link,
					Declared: &dispatch.WorkflowPeopleSource{EventID: 1007, Sequence: 7, At: askerRegistered, Actor: asker}}}
				return s
			}},
		{name: "a person's reply that hands the question back to the agent", identity: "person/ask/ask-q/reply/1012", told: true,
			snapshot: func() dispatch.WorkflowSnapshot {
				s := answeredBefore(gapAnswer)
				s.People.Asks[0].State, s.People.Asks[0].WaitingOn, s.People.Asks[0].Answered = "open", "agent", nil
				s.People.Asks[0].Opened = &dispatch.WorkflowPeopleSource{EventID: 1005, Sequence: 5, At: askerRegistered, Actor: asker}
				return s
			},
			events: []json.RawMessage{
				askEvent(4, "comment.created", alice, map[string]any{"id": "comment-0", "ask_id": "ask-q", "ask_state": "open", "ask_waiting_on": "agent"}),
				askEvent(12, "comment.created", alice, map[string]any{"id": "comment-1", "ask_id": "ask-q", "ask_state": "open", "ask_waiting_on": "agent"}),
			}},
		{name: "an answer a declared wait took, though the wait was acknowledged", identity: gapAnswerID,
			snapshot: func() dispatch.WorkflowSnapshot {
				s := answeredBefore(gapAnswer)
				s.People.Waits = []dispatch.WorkflowWait{{ID: "wait-1", AskID: "ask-q", AskRevision: 9, Link: link, Current: true,
					Declared:            &dispatch.WorkflowPeopleSource{EventID: 1009, Sequence: 9, At: askerRegistered, Actor: asker},
					Answered:            s.People.Asks[0].Answered,
					AcknowledgedEventID: new(int64(1013))}}
				return s
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, w, client := handoffClaim(t, "session-next", true,
				map[string]time.Time{"session-asker": askerRegistered, "session-next": nextRegistered})
			client.events = tc.events
			client.snapshot = tc.snapshot()
			for range 2 {
				if err := w.reconcilePersonWaits(t.Context(), client.snapshot); err != nil {
					t.Fatal(err)
				}
			}
			count, task := queuedPersonTask(t, pool, tc.identity)
			if !tc.told {
				if count != 0 {
					t.Fatalf("queued %d architect tasks %q, want none: the declared wait took that act", count, task)
				}
				return
			}
			if count != 1 || !strings.Contains(task, link) || !strings.Contains(task, "session-asker") || !strings.Contains(task, "alice") {
				t.Fatalf("queued %d architect tasks %q under %s, want one that names the ask, the person and the asking session", count, task, tc.identity)
			}
			current, err := currentPersonDelivery(t.Context(), client, "CAPTURE-100", tc.identity, w.clockNow())
			if err != nil || !current {
				t.Fatalf("the delivery %s is current %t, error %v; want it current", tc.identity, current, err)
			}
			t.Logf("one task %q", task)
		})
	}
}

func TestAStopThatEndsAPersonsTaskBeforeTheArchitectGetsItQueuesItAgainOnceLifted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, w, client := handoffClaim(t, "session-next", true,
		map[string]time.Time{"session-asker": askerRegistered, "session-next": nextRegistered})
	client.snapshot = answeredBefore(gapAnswer)
	if err := w.reconcilePersonWaits(ctx, client.snapshot); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = 'CAPTURE-100' and payload->>'waitId' = $1`, gapAnswerID).Scan(&id); err != nil {
		t.Fatalf("find the queued answer task: %v", err)
	}
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, "CAPTURE-100", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	stop := func(row int64) {
		t.Helper()
		if tag, err := pool.Exec(ctx, `update claims set stopped_start_row = $2 where token = $1`, string(architect), row); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set the stop row of %s to %d: %v", architect, row, err)
		}
	}
	stop(id)
	var row record.OutboxRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		row, found, err = record.NewStore().ClaimRow(ctx, tx, id, time.Now(), time.Minute)
		if err == nil && !found {
			err = errors.New("the row is not due")
		}
		return err
	}); err != nil {
		t.Fatalf("lease the answer task: %v", err)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	var ends *finishedWith
	if start, ok := payload.(record.SuperviseRequest); !ok || !errors.As(endsStopped(start, architect), &ends) {
		t.Fatalf("the answer task %#v does not end as a stopped architect start", payload)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "CAPTURE", records: record.NewStore(), project: project, now: time.Now}
	if err := runner.finish(ctx, row, ends); err != nil {
		t.Fatalf("finish the start that the stop cut short: %v", err)
	}
	if count, _ := queuedAnswerTask(t, pool); count != 0 {
		t.Fatalf("%d answer tasks stay queued after the stop ended the start, want none", count)
	}
	if err := w.reconcilePersonWaits(ctx, client.snapshot); err != nil {
		t.Fatal(err)
	}
	if count, _ := queuedAnswerTask(t, pool); count != 0 {
		t.Fatalf("queued %d answer tasks while the stop holds, want none", count)
	}
	stop(0)
	if err := w.reconcilePersonWaits(ctx, client.snapshot); err != nil {
		t.Fatal(err)
	}
	if count, _ := queuedAnswerTask(t, pool); count != 1 {
		t.Fatalf("queued %d answer tasks once the stop was lifted, want one: the receipt of the task the architect never got was kept", count)
	}
}

func TestAnAnswerAfterTheAskingSessionLeftReachesTheNextArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		current   string
		abandoned bool
		sessions  map[string]time.Time
		answered  time.Time
		told      bool
	}{
		{name: "while no session holds the role", abandoned: true, sessions: map[string]time.Time{"session-asker": askerRegistered},
			answered: gapAnswer, told: true},
		{name: "before the next session registered", current: "session-next", abandoned: true,
			sessions: map[string]time.Time{"session-asker": askerRegistered, "session-next": nextRegistered}, answered: gapAnswer, told: true},
		{name: "before the asking session left", current: "session-next", abandoned: true,
			sessions: map[string]time.Time{"session-asker": askerRegistered, "session-next": nextRegistered}, answered: askerLeft.Add(-time.Minute)},
		{name: "to the session that still holds the role", current: "session-asker",
			sessions: map[string]time.Time{"session-asker": askerRegistered}, answered: gapAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, w, _ := handoffClaim(t, tc.current, tc.abandoned, tc.sessions)
			for range 2 {
				if err := w.reconcilePersonWaits(t.Context(), answeredBefore(tc.answered)); err != nil {
					t.Fatal(err)
				}
			}
			count, task := queuedAnswerTask(t, pool)
			if !tc.told {
				if count != 0 {
					t.Fatalf("queued %d architect tasks for the answer, want none: the asking session had it, or holds the role", count)
				}
				return
			}
			at := tc.answered.UTC().Format(time.RFC3339)
			if count != 1 || !strings.Contains(task, "dispatch://CAPTURE-100/ask/ask-q") || !strings.Contains(task, at) ||
				!strings.Contains(task, "session-asker") || !strings.Contains(task, "alice") {
				t.Fatalf("queued %d architect tasks %q, want one that names the ask, the answer time %s, the person and the asking session", count, task, at)
			}
			t.Logf("current=%q abandoned=%t answered=%s: one task %q", tc.current, tc.abandoned, at, task)
		})
	}
}

func TestAnAnswerOwedAcrossASecondReplacementReachesTheNextArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, w, _ := handoffClaim(t, "session-asker", false, map[string]time.Time{"session-asker": askerRegistered})
	st := openOutboxStore(t, pool)
	const token = claim.Token("legion-capture-capture-100-architect")
	hold := func(session string, left supervise.AbandonedSession, registered time.Time) {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read the architect's claim: found %t, %v", found, err)
		}
		if left.Session != "" {
			c.Abandoned = left
		}
		c.Session = session
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("write the architect's claim in session %q: %v", session, err)
		}
		if session == "" {
			return
		}
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
			_, err := tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim, recorded_at)
				values ('CAPTURE', 'session', $1, $2, $3)`, session, string(token), registered)
			return err
		})
	}
	secondLeft := nextRegistered.Add(30 * time.Minute)
	hold("", supervise.AbandonedSession{Session: "session-asker", Why: "a fresh session was asked for", At: askerLeft}, time.Time{})
	hold("session-next", supervise.AbandonedSession{}, nextRegistered)
	hold("", supervise.AbandonedSession{Session: "session-next", Why: "a fresh session was asked for", At: secondLeft}, time.Time{})
	hold("session-third", supervise.AbandonedSession{}, secondLeft.Add(15*time.Minute))
	for range 2 {
		if err := w.reconcilePersonWaits(ctx, answeredBefore(gapAnswer)); err != nil {
			t.Fatal(err)
		}
	}
	count, task := queuedAnswerTask(t, pool)
	at := gapAnswer.UTC().Format(time.RFC3339)
	if count != 1 || !strings.Contains(task, "dispatch://CAPTURE-100/ask/ask-q") || !strings.Contains(task, at) ||
		!strings.Contains(task, "session-asker") || !strings.Contains(task, "alice") {
		t.Fatalf("queued %d architect tasks %s %q, want one that names the ask, the answer time %s, the person and the asking session: "+
			"the person answered after the asking session left, and a second session took the role and left before the answer was read",
			count, gapAnswerID, task, at)
	}
}

func TestADroppedPersonTaskIsQueuedAgainOnceItIsCurrent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		drop func(t *testing.T, pool *store.Pool, w *workflowRuntime, client *declaringDispatch)
	}{
		{name: "the outbox ends the start before the architect is given it", drop: func(t *testing.T, pool *store.Pool, _ *workflowRuntime, _ *declaringDispatch) {
			project, err := claim.ProjectToken("CAPTURE")
			if err != nil {
				t.Fatal(err)
			}
			row, err := record.NewOutboxRow("CAPTURE-100", record.SuperviseRequest{Op: "start", Tree: "CAPTURE-100", Role: claim.RoleArchitect, WaitID: gapAnswerID}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return forgetUnsaidWait(ctx, tx, project, row)
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the claim drops the delivery of a parked issue", drop: func(t *testing.T, _ *store.Pool, w *workflowRuntime, client *declaringDispatch) {
			client.snapshot.Status = "backlog"
			project, err := claim.ProjectToken("CAPTURE")
			if err != nil {
				t.Fatal(err)
			}
			architect, err := claim.NewToken(project, "CAPTURE-100", claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			current, err := w.waitTaskCurrent(t.Context(), supervise.Claim{Project: project, Token: architect, Role: claim.RoleArchitect, Issue: "CAPTURE-100"}, gapAnswerID)
			if err != nil || current {
				t.Fatalf("the delivery of a parked issue is current %t, error %v; want it dropped", current, err)
			}
			client.snapshot.Status = "in_progress"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, w, client := handoffClaim(t, "session-next", true,
				map[string]time.Time{"session-asker": askerRegistered, "session-next": nextRegistered})
			client.snapshot = answeredBefore(gapAnswer)
			if err := w.reconcilePersonWaits(t.Context(), client.snapshot); err != nil {
				t.Fatal(err)
			}
			if count, _ := queuedAnswerTask(t, pool); count != 1 {
				t.Fatalf("queued %d architect tasks before the drop, want one", count)
			}
			if _, err := pool.Exec(t.Context(), `delete from outbox where issue = 'CAPTURE-100' and payload->>'waitId' = $1`, gapAnswerID); err != nil {
				t.Fatal(err)
			}
			tc.drop(t, pool, w, client)
			if err := w.reconcilePersonWaits(t.Context(), client.snapshot); err != nil {
				t.Fatal(err)
			}
			if count, _ := queuedAnswerTask(t, pool); count != 1 {
				t.Fatalf("queued %d architect tasks once the dropped task was current again, want it queued again", count)
			}
		})
	}
}
