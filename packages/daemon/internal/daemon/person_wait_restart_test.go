package daemon

import (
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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
	var newest uint64
	for _, subject := range []string{dispatchSubject(a.issue, event.Type), dispatchSubject(a.r.cfg.Project+"."+a.issue, event.Type)} {
		testwait.Eventually(t, fmt.Sprintf("Dispatch event %s to be the newest on %s", event.factID(), subject), func() bool {
			message, err := stream.GetLastMsgForSubject(ctx, subject)
			var envelope struct {
				EventID string `json:"event_id"`
			}
			if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != event.factID() {
				return false
			}
			newest = max(newest, message.Sequence)
			return true
		})
	}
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
