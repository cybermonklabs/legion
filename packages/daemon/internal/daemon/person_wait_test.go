package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	acknowledged := func(event scratchEvent, wantCopies int) uint64 {
		t.Helper()
		var sequence uint64
		testwait.Eventually(t, fmt.Sprintf("%d issue stream copies of Dispatch event %s", wantCopies, event.factID()), func() bool {
			var latest uint64
			copies := 0
			for _, prefix := range []string{r.cfg.Project + ".", ""} {
				m, err := stream.GetLastMsgForSubject(ctx, "notifications.dispatch.issue."+prefix+issue+"."+event.Type)
				var envelope struct {
					ID string `json:"event_id"`
				}
				if err == nil && json.Unmarshal(m.Data, &envelope) == nil && envelope.ID == event.factID() {
					latest = max(latest, m.Sequence)
					copies++
				}
			}
			sequence = latest
			return copies >= wantCopies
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
	openForOrdinaryWake := func() dispatch.WorkflowAsk {
		t.Helper()
		ask := open()
		testwait.Eventually(t, "the ordinary wait for ask "+ask.ID, func() bool {
			root := r.record(issue)
			return root.AwaitingPerson() && root.Awaiting.Ask == ask.ID && root.Awaiting.AnsweredAt == nil
		})
		return ask
	}
	takeOrdinaryWake := func(ask dispatch.WorkflowAsk) {
		t.Helper()
		prompt := sh.prompt()
		if prompt.DeliveryID == "" || !strings.Contains(prompt.Message, ask.ID) {
			t.Fatalf("prompt %q did not deliver the ordinary wake for ask %s", prompt.Message, ask.ID)
		}
		var waitID string
		if err := r.pool.QueryRow(ctx, `select wait_id from pending_task_deliveries where claim_token=$1 and delivery_id=$2`,
			string(claim), prompt.DeliveryID).Scan(&waitID); err != nil || waitID != "" {
			t.Fatalf("ordinary wake delivery %s for ask %s has wait binding %q, error %v", prompt.DeliveryID, ask.ID, waitID, err)
		}
		take(prompt)
		testwait.Eventually(t, "retire the ordinary wake delivery "+prompt.DeliveryID, func() bool {
			var held bool
			if err := r.pool.QueryRow(ctx, `select exists (select 1 from pending_task_deliveries where claim_token=$1 and delivery_id=$2)`,
				string(claim), prompt.DeliveryID).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return !held
		})
		t.Logf("ordinary wake for ask %s reached architect %s as delivery %s", ask.ID, owner.session, prompt.DeliveryID)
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
	first := openForOrdinaryWake()
	event := answer(first)
	takeOrdinaryWake(first)
	seq := acknowledged(event, 2)
	t.Logf("answer %d on %s acknowledged at stream sequence %d before registration", event.ID, first.ID, seq)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	w := declare(first, uuid.NewString(), deadline)
	if w.Answered == nil || w.Answered.EventID != event.ID || w.Answered.Sequence >= w.Declared.Sequence {
		t.Fatalf("registration lost the preceding answer: %+v", w)
	}
	acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil), 1)
	assertPersonWaitWithoutClaim(t, r.basisWorkflow(issue), fmt.Sprintf("person/%s/%d/answer/%d", w.ID, w.Declared.EventID, event.ID))
	confirm(w, "answer", event.ID)
	if after := acknowledged(event, 2); after != seq {
		t.Fatalf("a live copy of the answer arrived after registration at %d, before %d", after, seq)
	}
	other := r.create(asSession, "A different release", map[string]any{
		"spec": "The nightly backup moves to another region.\n",
	}).Key
	var foreign struct {
		ID string `json:"id"`
	}
	dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+other+"/asks", map[string]string{"question": "Who should release?"}, &foreign, asSession)
	closed := openForOrdinaryWake()
	r.resolveAsk(closed.ID, asPerson)
	takeOrdinaryWake(closed)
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
	side := openForOrdinaryWake()
	standing := open()
	old := declare(standing, uuid.NewString(), deadline)
	acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil), 1)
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
	acknowledged(sideAnswer, 2)
	unresolved(fmt.Sprintf("the status move of %s and the answer %d to ask %s", other, sideAnswer.ID, side.ID))
	takeOrdinaryWake(side)
	unresolved("the ordinary wake for ask " + side.ID)
	t.Logf("wait %s stayed unresolved after %s moved to %s at %d and ask %s's answer %d woke architect %s", old.ID, other, moved.Status, moved.LastSeq, side.ID, sideAnswer.ID, owner.session)
	if status, raw := asOwner(http.MethodPatch, "/api/v1/asks/"+standing.ID, map[string]any{"question": "Which revised release should ship?"}); status != http.StatusOK {
		t.Fatalf("edit the open ask = %d %s", status, raw)
	}
	standing.Revision = r.newestEvent(issue, "ask.edited", nil).Seq
	next := declare(standing, uuid.NewString(), time.Now().UTC().Add(2*time.Second).Truncate(time.Microsecond))
	if old = readWait(old.ID); old.Current || old.Acknowledged != nil {
		t.Fatalf("retired wait still stands: %+v", old)
	}
	acknowledged(r.newestEvent(issue, "workflow.wait.declared", nil), 1)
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
	if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), claim.RoleImplementer, "the next task has another role"); err != nil {
		t.Fatalf("end the architect's session for its implementer task: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	if err := m.StartTaskProcess(r.ctx, "", nil); err != nil {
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
