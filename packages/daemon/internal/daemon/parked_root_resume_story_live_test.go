package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type parkedStoryRoot struct {
	key        string
	parked     string
	shown      string
	ask        string
	answer     string
	architect  *stepClaimant
	token      claim.Token
	generation uint64
	launches   int
	todoSeq    int64
	asks       []parkedStoryAsk
}

type parkedStoryAsk struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

const parkedStoryQuiet = 2 * time.Second

func TestAParkedRootWaitsForItsPersonsTodoAndItsNextArchitectGetsTheKeptAnswer(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged}), 2, config.Project{})
	recordOutboxWrites(t, r.st.Pool())
	p := &provenSessionsRun{stepRecordsRig: r.stepRecordsRig}
	controller := bindParkedStoryController(t, r)
	roots := []*parkedStoryRoot{
		{key: r.issues[0].key, parked: "backlog", answer: "Ship it in the spring release."},
		{key: r.issues[1].key, parked: "icebox", answer: "Ship it in the autumn release."},
	}
	for _, root := range roots {
		root.token = r.tokenOf(root.key, claim.RoleArchitect)
		root.architect = r.workerOf(root.key, claim.RoleArchitect)
		code, body := p.provenAs(root.architect.session, http.MethodPost, "/api/v2/issues/"+root.key+"/asks",
			map[string]any{"question": "Which release should carry the change?"})
		var asked parkedStoryAsk
		if err := json.Unmarshal(body, &asked); err != nil || code != http.StatusCreated || asked.ID == "" {
			t.Fatalf("premise: the architect of %s asked its person and got %d %s (%v), want 201 with the new ask", root.key, code, body, err)
		}
		root.ask = asked.ID
	}

	for _, root := range roots {
		r.person(http.MethodPatch, "/api/v1/issues/"+root.key, map[string]any{"status": root.parked}, http.StatusOK, nil)
		root.shown = root.parked
	}
	for _, root := range roots {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the person's stop of "+root.key, func() bool {
			stopped := recordOf(t, r.st.Pool(), r.records, root.key)
			_, releases := processEnds(r.rt, root.token)
			return stopped.StoppedBy == root.key && r.d.state().Issues[root.key].Phase == phase.Done && releases > 0
		})
		root.generation = recordOf(t, r.st.Pool(), r.records, root.key).Generation
		root.launches = len(launchesOf(r.rt, root.token))
		root.asks = parkedStoryAsks(t, r, root.key)
		if i := slices.IndexFunc(root.asks, func(ask parkedStoryAsk) bool { return ask.ID == root.ask }); i < 0 || root.asks[i].State != "open" {
			t.Fatalf("premise: the asks of the stopped %s are %+v, want its architect's ask %s open", root.key, root.asks, root.ask)
		}
	}

	for _, root := range roots {
		code, body := r.dispatchRequest(http.MethodPut, "/api/v2/asks/"+root.ask+"/state",
			map[string]any{"state": "answered", "text": root.answer, "expected_edited_at": nil}, "X-Dispatch-User", "step-records")
		if code != http.StatusOK {
			t.Fatalf("premise: the person's answer of ask %s on the stopped %s = %d %s, want 200", root.ask, root.key, code, body)
		}
		parkedStoryApplied(t, r, root.key, "ask.answered")
		root.asks[slices.IndexFunc(root.asks, func(ask parkedStoryAsk) bool { return ask.ID == root.ask })].State = "answered"
	}
	parkedStoryStill(t, r, roots, "the person's answer")

	for _, root := range roots {
		r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[root.key]+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
		parkedStoryApplied(t, r, root.key, "artifact.approved")
	}
	parkedStoryStill(t, r, roots, "the person's approval of the primary spec")

	for _, root := range roots {
		before := parkedStoryIssue(t, r, root.key)
		code, body := p.provenAs(controller, http.MethodPatch, "/api/v2/issues/"+root.key, map[string]any{"status": "todo", "expected_sequence": before.LastSeq})
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil || code != http.StatusConflict || refusal.Code != "ROOT_STOPPED" {
			t.Fatalf("the controller's todo on the stopped %s = %d %s, want 409 ROOT_STOPPED", root.key, code, answerNote(body))
		}
		if after := parkedStoryIssue(t, r, root.key); after.LastSeq != before.LastSeq {
			t.Fatalf("the controller's refused todo on the stopped %s moved its Dispatch sequence from %d to %d, want no new event",
				root.key, before.LastSeq, after.LastSeq)
		}
	}
	parkedStoryStill(t, r, roots, "the controller's todo")

	kept := map[string]record.ParkedDecision{}
	for _, root := range roots {
		ref := "dispatch://" + root.key + "/ask/" + root.ask
		decisions := parkedStoryKept(t, r, root.key)
		if i := slices.IndexFunc(decisions, func(d record.ParkedDecision) bool { return d.Ref == ref && d.Decision == record.DecisionAskAnswered }); i >= 0 {
			kept[root.key] = decisions[i]
		} else {
			t.Fatalf("the daemon keeps no answer of ask %s for the stopped %s before its person's todo: kept %+v", root.ask, root.key, decisions)
		}
		root.architect.holdArchitectPrompt = func(shimwire.Prompt) bool { return true }
	}

	for _, root := range roots {
		var updated scratchIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+root.key, map[string]any{"status": "todo"}, http.StatusOK, &updated)
		root.todoSeq = updated.LastSeq
	}
	for _, root := range roots {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the launch of the architect of "+root.key+" after its person's todo", func() bool {
			return len(launchesOf(r.rt, root.token)) > root.launches
		})
		if count := len(launchesOf(r.rt, root.token)) - root.launches; count != 1 {
			t.Fatalf("the person's todo on %s launched %d architects, want one", root.key, count)
		}
		if resumed := recordOf(t, r.st.Pool(), r.records, root.key); resumed.StoppedBy != "" || resumed.Generation != root.generation+1 {
			t.Fatalf("the person's todo left %s at generation %d stopped by %q, want generation %d with no stop",
				root.key, resumed.Generation, resumed.StoppedBy, root.generation+1)
		}
		launch := lastLaunch(t, r.rt, root.token)
		root.architect.attach(launch)
		prompt := root.architect.receive()
		saved := kept[root.key]
		told := fmt.Sprintf("%s (%s by %s)", saved.Ref, saved.Decision, saved.Actor)
		if !strings.Contains(prompt.Message, told) {
			t.Fatalf("session %s, which the person's todo launched for %s, first received %q, want it to name the kept answer %q",
				root.architect.session, root.key, prompt.Message, told)
		}
		if held := r.d.claim(root.token); held.Session != root.architect.session || held.Generation != launch.Generation {
			t.Fatalf("the architect claim of %s holds session %q at generation %d, want session %q of the launch at generation %d that received the kept answer",
				root.key, held.Session, held.Generation, root.architect.session, launch.Generation)
		}
	}
	for _, root := range roots {
		parkedStoryReplayTodo(t, r, root)
	}
	for _, root := range roots {
		if count := len(launchesOf(r.rt, root.token)) - root.launches; count != 1 {
			t.Fatalf("after the replay settled, the person's todo on %s launched %d architects, want one", root.key, count)
		}
	}
}

func bindParkedStoryController(t *testing.T, r *ownerStepsRig) string {
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	var capability api.ControllerSecretResponse
	if status != http.StatusOK || json.Unmarshal(body, &capability) != nil {
		t.Fatalf("the controller's secret = %d %s, want 200", status, body)
	}
	controller := "ses_controller_" + randomSuffix(t)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: controller, OmpSessionFile: sessionFile(controller),
		AgentID: controller, PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("the controller's registration = %d %s, want 200", status, body)
	}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	cfg := config.Config{Project: r.cfg.Project, DispatchURL: r.dispatch.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the controller's publisher: %v", err)
	}
	binding, err := daemonDispatchClient(cfg, transport, "").PutProjectController(t.Context(), r.cfg.Project,
		dispatch.ProjectControllerPublication{StatusSession: &controller, Revision: 1})
	if err != nil || binding.StatusSession == nil || *binding.StatusSession != controller {
		t.Fatalf("publish the controller's status binding: %+v, %v", binding, err)
	}
	return controller
}

func parkedStoryIssue(t *testing.T, r *ownerStepsRig, key string) scratchIssue {
	t.Helper()
	var issue scratchIssue
	if err := r.personRead("/api/v1/issues/"+key, &issue); err != nil {
		t.Fatalf("read %s from Dispatch: %v", key, err)
	}
	return issue
}

func parkedStoryAsks(t *testing.T, r *ownerStepsRig, key string) []parkedStoryAsk {
	t.Helper()
	var asks []parkedStoryAsk
	if err := r.personRead("/api/v1/issues/"+key+"/asks?state=all", &asks); err != nil {
		t.Fatalf("read the asks of %s from Dispatch: %v", key, err)
	}
	return asks
}

func parkedStoryNewest(t *testing.T, r *ownerStepsRig, key, kind string) scratchEvent {
	t.Helper()
	var events []scratchEvent
	if err := r.personRead("/api/v1/issues/"+key+"/events", &events); err != nil {
		t.Fatalf("read the events of %s from Dispatch: %v", key, err)
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == kind {
			return events[i]
		}
	}
	t.Fatalf("the events of %s hold no %s: %+v", key, kind, events)
	return scratchEvent{}
}

func parkedStoryApplied(t *testing.T, r *ownerStepsRig, key, kind string) {
	t.Helper()
	id := parkedStoryNewest(t, r, key, kind).factID()
	testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, fmt.Sprintf("the daemon to apply %s %s of %s", kind, id, key), func() bool {
		var marked bool
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			marked, err = r.records.Processed(ctx, tx, "dispatch", id)
			return err
		}); err != nil {
			t.Fatalf("read the processed mark of %s: %v", id, err)
		}
		return marked
	})
}

func parkedStoryReplayTodo(t *testing.T, r *ownerStepsRig, root *parkedStoryRoot) {
	t.Helper()
	var events []json.RawMessage
	if err := r.personRead("/api/v1/issues/"+root.key+"/events", &events); err != nil {
		t.Fatal(err)
	}
	for _, raw := range events {
		var event scratchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Seq != root.todoSeq || event.Type != "issue.updated" || event.status() != "todo" {
			continue
		}
		topic := "notifications.dispatch.issue." + r.cfg.Project + "." + root.key + "." + event.Type
		r.publishEnvelope(topic, "dispatch", event.factID(), string(raw))
		stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatal(err)
		}
		replayed, err := stream.GetLastMsgForSubject(t.Context(), topic)
		if err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon to settle the replayed Todo of "+root.key, func() bool {
			consumer, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-dispatch")
			return err == nil && consumer.CachedInfo().AckFloor.Stream >= replayed.Sequence
		})
		return
	}
	t.Fatalf("Dispatch holds no Todo event for %s at sequence %d", root.key, root.todoSeq)
}

func parkedStoryKept(t *testing.T, r *ownerStepsRig, key string) []record.ParkedDecision {
	t.Helper()
	var kept []record.ParkedDecision
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		kept, err = r.records.ParkedDecisions(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read the decisions kept for %s: %v", key, err)
	}
	return kept
}

func parkedStoryTodos(t *testing.T, r *ownerStepsRig, key string) int {
	t.Helper()
	var todos int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox_written where issue = $1 and kind = $2 and payload->>'status' = 'todo'`,
		key, string(record.OutboxKindDispatchStatus)).Scan(&todos); err != nil {
		t.Fatalf("count the todo writes queued for %s: %v", key, err)
	}
	return todos
}

func parkedStoryStill(t *testing.T, r *ownerStepsRig, roots []*parkedStoryRoot, step string) {
	t.Helper()
	for _, root := range roots {
		if todos := parkedStoryTodos(t, r, root.key); todos != 0 {
			t.Fatalf("%s queued todo writes of the stopped %s: %d, want none", step, root.key, todos)
		}
	}
	deadline := time.Now().Add(parkedStoryQuiet)
	for {
		for _, root := range roots {
			if shown := parkedStoryIssue(t, r, root.key).Status; shown != root.shown {
				t.Fatalf("after %s Dispatch shows the stopped %s at %s, want it still at %s", step, root.key, shown, root.shown)
			}
			if held := recordOf(t, r.st.Pool(), r.records, root.key); held.StoppedBy != root.key || held.Generation != root.generation {
				t.Fatalf("after %s the daemon holds %s at generation %d stopped by %q, want generation %d stopped by itself",
					step, root.key, held.Generation, held.StoppedBy, root.generation)
			}
			if got := r.d.state().Issues[root.key]; got.Slot != nil || got.Phase != phase.Done {
				t.Fatalf("after %s the daemon shows %s in %s with slot %+v, want it done with no slot", step, root.key, got.Phase, got.Slot)
			}
			if launched := launchesOf(r.rt, root.token); len(launched) != root.launches {
				t.Fatalf("after %s the architect of the stopped %s has %d launches, want the %d it had at its stop: %+v",
					step, root.key, len(launched), root.launches, launched[root.launches:])
			}
			if asks := parkedStoryAsks(t, r, root.key); !slices.Equal(asks, root.asks) {
				t.Fatalf("after %s Dispatch holds the asks %+v on the stopped %s, want %+v", step, asks, root.key, root.asks)
			}
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
