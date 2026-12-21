package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	wakeItemHolder = "ses_wake_item_holder"
	wakeGoalHolder = "ses_wake_goal_holder"
	wakeFollower   = "ses_wake_follower"
	wakeArchitect  = "ses_wake_architect"
	wakeNextArch   = "ses_wake_next_architect"
)

func TestPlanWakesReachOnlyTheIntendedLiveEnvoySession(t *testing.T) {
	t.Parallel()
	binary := os.Getenv("LEGION_TEST_GOAL_WAKE_LISTENER")
	if binary == "" {
		t.Skip("set LEGION_TEST_GOAL_WAKE_LISTENER to the branch-head cmd/listener binary")
	}
	if !filepath.IsAbs(binary) {
		if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" {
			binary = filepath.Join(runfiles, os.Getenv("TEST_WORKSPACE"), binary)
		} else {
			t.Fatal("LEGION_TEST_GOAL_WAKE_LISTENER must be an absolute path")
		}
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" && os.Getenv(os.Getenv(storetest.DatabaseURLFromEnv)) == "" {
		t.Fatalf("set %s to an isolated PostgreSQL test server", storetest.DatabaseURLEnv)
	}
	control := os.Getenv("LEGION_TEST_GOAL_WAKE_CONTROL")
	switch control {
	case "", "wrong-recipient", "disabled-repeat":
	default:
		t.Fatalf("unknown wake control %q", control)
	}
	for _, scenario := range []string{"item-holder", "gone-holder", "transferred-architect"} {
		t.Run(scenario, func(t *testing.T) {
			if control != "" && scenario != "item-holder" {
				t.Skip("the control perturbs the item-holder case")
			}
			proveLivePlanWakes(t, binary, scenario, control)
		})
	}
}

type livePlanWakeWait struct {
	block, kind, ref, reason string
}

func proveLivePlanWakes(t *testing.T, binary, scenario, control string) {
	t.Helper()
	r := newLivePlanWakeRig(t, binary)
	person := func(method, path string, body any, status int) {
		t.Helper()
		requireTaken(t, method+" "+path, r.asPerson(t, method, path, body), status)
	}
	makeIssue := func(title string) string {
		t.Helper()
		result := r.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": brokerTestProject, "title": title})
		requireTaken(t, "create the issue to wait for", result, http.StatusCreated)
		return decodeBody[model.Issue](t, result).Key
	}
	other := makeIssue("Wait for this issue to close")
	base := "/api/v2/issues/" + r.issue
	issuePath := "/api/v1/issues/" + r.issue
	answerAsk := openAskAs(t, r.handler, r.issue, wakeItemHolder, "What is the answer?")
	resolveAsk := openAskAs(t, r.handler, r.issue, wakeItemHolder, "Can this question be retracted?")

	// The scheduler's pull request input is the head intake's durable row, not a GitHub message.
	seedExec(t, r.database, "open heads in the durable intake", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete)
		values ('Acme/Widget', 41, repeat('a', 40), 'topic-one', 'main', 'open', $1, true),
		       ('Acme/Widget', 42, repeat('b', 40), 'topic-two', 'main', 'open', $1, true)`, r.issue)
	waits := []livePlanWakeWait{
		{"answer", "ask", answerAsk, "ask_answered"},
		{"resolve", "ask", resolveAsk, "ask_resolved"},
		{"issue", "issue", other, "issue_done"},
		{"merge", "pull_request", "https://github.com/Acme/Widget/pull/41", "pr_merged"},
		{"close", "pull_request", "acme/widget#42", "pr_closed"},
		{"time", "time", "", ""},
	}
	var plan strings.Builder
	for _, wait := range waits {
		fmt.Fprintf(&plan, ":::plan_task{#%s}\nWait for %s.\n:::\n\n", wait.block, wait.block)
	}
	createIssueDocument(t, r.handler, r.issue, "plan.md", plan.String())

	caller := newBrokerCaller(t)
	holder := liveNamedToken(caller.jkt)
	holder.Session = wakeItemHolder
	r.broker.Says("wake-holder", holder)
	actor := wakeItemHolder
	var start *string
	var transfer func()
	if scenario == "transferred-architect" {
		person(http.MethodPatch, issuePath, map[string]any{"labels": []string{"legion"}}, http.StatusOK)
		daemon := liveDaemonToken(caller.jkt)
		r.broker.Says("wake-daemon", daemon)
		role := legionclaim.RoleToken(strings.ToLower(brokerTestProject), r.issue, "architect")
		claim := func(session string) {
			t.Helper()
			r.listenerCall(t, http.MethodPost, "/v1/roles/set", map[string]string{"role": role, "session_id": session})
			resolved, err := r.deps.Envoy.Role(t.Context(), role)
			if err != nil || resolved.SessionID != session {
				t.Fatalf("Envoy reads architect %q, want %q: %v", resolved.SessionID, session, err)
			}
			r.requireWakeRegistration(t, session, role)
			req := caller.presenting(t, http.MethodPut, base+"/role-holder-session-set", "wake-daemon", map[string]any{
				"actor":   model.Actor{Kind: "session", ID: daemon.Session},
				"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: session, WorksStep: true, Claim: role}},
			})
			requireTaken(t, "publish the architect in Dispatch", r.serve(req), http.StatusOK)
		}
		r.subscribe(t, wakeArchitect, false)
		r.subscribe(t, wakeNextArch, false)
		claim(wakeArchitect)
		actor = wakeArchitect
		transfer = func() { claim(wakeNextArch) }
	} else {
		start = new(wakeGoalHolder)
		if scenario == "gone-holder" {
			actor = wakeGoalHolder
		}
	}
	var startBody any
	if start != nil {
		startBody = map[string]string{"session_id": *start}
	}
	goal := checkGoalResponse(t, r.asPerson(t, http.MethodPut, base+"/goal", startBody), http.StatusOK).Goal
	if goal == nil || goal.ID == "" || goal.Issue != r.issue {
		t.Fatalf("start did not return an active goal for %s: %+v", r.issue, goal)
	}

	readItems := func() map[string]checkedPlanItem {
		t.Helper()
		res := r.asPerson(t, http.MethodGet, base+"/items", nil)
		requireTaken(t, "read the plan items", res, http.StatusOK)
		body := decodeBody[struct {
			Items []checkedPlanItem `json:"items"`
		}](t, res)
		items := make(map[string]checkedPlanItem, len(body.Items))
		for _, item := range body.Items {
			items[item.Block] = item
		}
		if len(items) != len(waits) {
			t.Fatalf("plan items: got %+v, want six owner items", items)
		}
		return items
	}
	checkIn := func(key string, changes []planItemChange) {
		t.Helper()
		req := caller.presenting(t, http.MethodPost, base+"/plan-updates", "wake-holder", map[string]any{"note": key, "changes": changes})
		req.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		requireTaken(t, key, r.serve(req), http.StatusOK)
	}
	opened := readItems()
	checkAt := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	changes := make([]planItemChange, 0, len(waits))
	for _, wait := range waits {
		item := opened[wait.block]
		if item.ID == "" || item.Kind != "owner" || item.State != "open" {
			t.Fatalf("open owner item %s: %+v", wait.block, item)
		}
		changes = append(changes, planItemChange{ItemID: item.ID, Revision: item.Version, State: new(docs.OwnerItemWaiting),
			HolderSession: new(wakeItemHolder), WaitsOn: &docs.OwnerItemWait{Kind: docs.OwnerItemWaitKind(wait.kind), Ref: wait.ref}, CheckAt: &checkAt})
	}
	checkIn("set six waits", changes)
	waiting := readItems()
	wantChecks := make(map[string]string, len(waits))
	wantTerminals := make(map[string]string, len(waits)-1)
	for _, wait := range waits {
		item := waiting[wait.block]
		if item.ID != opened[wait.block].ID || item.Version != opened[wait.block].Version+1 || item.State != "waiting" || item.Holder != wakeItemHolder {
			t.Fatalf("waiting item %s: %+v, opened at %+v", wait.block, item, opened[wait.block])
		}
		wantChecks[item.ID] = "check_due"
		if wait.reason != "" {
			wantTerminals[item.ID] = wait.reason
		}
	}
	r.goal = goal.ID
	r.items = make(map[string]checkedPlanItem, len(waiting))
	for _, item := range waiting {
		r.items[item.ID] = item
		t.Logf("%s: item %s is waiting at revision %d", item.Block, item.ID, item.Version)
	}

	r.subscribe(t, wakeGoalHolder, false)
	r.subscribe(t, wakeFollower, false, contracts.LegacyDispatchIssueSubject(r.issue, ">"), contracts.DispatchIssueSubject(brokerTestProject, r.issue, ">"))
	r.subscribe(t, wakeItemHolder, control == "" && scenario == "item-holder")
	r.publicControl(t)
	if scenario == "gone-holder" {
		r.listenerCall(t, http.MethodDelete, "/v1/sessions/"+wakeItemHolder, nil)
		delete(r.peers, wakeItemHolder)
		if _, err := r.deps.Envoy.Session(t.Context(), wakeItemHolder); !errors.Is(err, dispatchenvoy.ErrNotFound) {
			t.Fatalf("Envoy did not report the deregistered item holder absent: %v", err)
		}
	}

	boot := time.Now().UTC().Truncate(time.Microsecond).Add(time.Minute)
	r.startScheduler(t, boot)
	if control != "wrong-recipient" {
		r.startOutbox(t)
	}
	r.clock.AwaitArmedAt(t, "initial probes of the still-open targets completed", checkAt)

	person(http.MethodPost, "/api/v1/asks/"+answerAsk+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": "The answer.", "expected_edited_at": nil,
	}, http.StatusOK)
	first := waiting["answer"].ID
	r.passAt(t, "ask answer", boot.Add(2*time.Second))
	if control == "wrong-recipient" {
		seedExec(t, r.database, "send the issued wake to the wrong live session", `
			update plan_goal_wakes set delivery_session = $1 where issue_key = $2 and event_id is not null`, wakeFollower, r.issue)
		r.startOutbox(t)
	}
	r.wave(t, "ask answer", actor, map[string]string{first: "ask_answered"}, control == "" && scenario == "item-holder")
	delete(wantTerminals, first)

	resolved := sessionRequest(t, r.handler, http.MethodPost, "/api/v1/asks/"+resolveAsk+"/resolve", map[string]any{
		"kind": "retracted", "reason": "No decision needed.", "actor": claimActorBody(wakeItemHolder, "Item holder"),
	})
	requireTaken(t, "resolve the open ask", resolved, http.StatusOK)
	person(http.MethodPatch, "/api/v1/issues/"+other, map[string]string{"status": "done"}, http.StatusOK)
	seedExec(t, r.database, "merge one head and close the other unmerged", `
		update pull_request_heads set state = 'merged', merged_at = clock_timestamp() where repo = 'Acme/Widget' and number = 41;
		update pull_request_heads set state = 'closed' where repo = 'Acme/Widget' and number = 42`)
	r.passAt(t, "ask resolution, issue completion and pull request ends", boot.Add(3*time.Second))
	r.wave(t, "remaining terminal transitions", actor, wantTerminals, false)

	r.passAt(t, "first check deadline", checkAt)
	r.wave(t, "first check of all six items", actor, wantChecks, false)
	if control == "disabled-repeat" {
		seedExec(t, r.database, "suppress the scheduler's pending hourly repeats", `
			delete from plan_goal_wakes where issue_key = $1 and event_id is null and reason = 'check_repeat'`, r.issue)
		r.notifyScheduler(t)
	}
	if transfer != nil {
		transfer()
		actor = wakeNextArch
	}
	for item := range wantChecks {
		wantChecks[item] = "check_repeat"
	}
	for hour := 1; hour <= 2; hour++ {
		phase := fmt.Sprintf("hourly repeat %d for all six items", hour)
		r.passAt(t, phase, checkAt.Add(time.Duration(hour)*time.Hour))
		r.wave(t, phase, actor, wantChecks, false)
	}

	stopAt := checkAt.Add(3 * time.Hour)
	changes = changes[:0]
	for _, item := range waiting {
		change := planItemChange{ItemID: item.ID, Revision: item.Version, State: new(docs.OwnerItemOpen)}
		if item.Block == "time" || item.Block == "answer" {
			change.State = nil
			change.RequestedBy = &docs.OwnerItemRequest{Person: "alice", Link: "https://example.com/requests/1"}
		}
		changes = append(changes, change)
	}
	checkIn("holder checks in after the second repeat", changes)
	for block, item := range readItems() {
		wantState := "open"
		if block == "time" || block == "answer" {
			wantState = "waiting"
		}
		if item.State != wantState || item.Version != waiting[block].Version+1 {
			t.Fatalf("holder did not write %s: %+v, want state %s and the next revision", block, item, wantState)
		}
	}
	r.notifyScheduler(t)
	r.passAt(t, "old third hourly deadline after the holder's writes", stopAt)
	r.wave(t, "unchanged waits do not repeat or send a second terminal wake", actor, nil, false)

	answer := readItems()["answer"]
	checkIn("set a new check time for the answered ask", []planItemChange{
		{ItemID: answer.ID, Revision: answer.Version, CheckAt: new(stopAt.Add(time.Hour))},
	})
	r.items[answer.ID] = readItems()["answer"]
	r.notifyScheduler(t)
	r.passAt(t, "probe the newly set wait on the answered ask", stopAt.Add(time.Second))
	r.wave(t, "new check time starts a new wait", actor, map[string]string{answer.ID: "ask_answered"}, false)
}

type livePlanWakeRig struct {
	*brokerTokenRig
	clock     *clocktest.Fake
	gate      *storetest.StatementGate
	publisher *bus.Client
	holders   *roles.Buckets
	conn      *natsgo.Conn
	js        natsgo.JetStreamContext
	listener  string
	bearer    string
	issue     string
	goal      string
	items     map[string]checkedPlanItem
	peers     map[string]<-chan livePlanWakeFrame
	seen      map[string]int64
	lastEvent int64
}

func newLivePlanWakeRig(t *testing.T, binary string) *livePlanWakeRig {
	t.Helper()
	database := storetest.Open(t)
	uri := testnats.URL(t)
	bustest.ProvisionURL(t, uri, 1)
	held := cmdtest.HoldPort(t)
	origin := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	account, err := os.ReadFile(testEnvoyAccountTokenFile(t, origin))
	if err != nil {
		t.Fatal(err)
	}
	bearer := strings.TrimSpace(string(account))
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=goal-wake-live",
		"NATS_URLS=" + uri, "ENVOY_API_TOKEN=" + bearer,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := cmdtest.Start(t, "the real wake listener", cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Envoy listener output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, "envoy-listener ready (NATS connected)")
	gate, fake := storetest.NewStatementGate(), clocktest.New(time.Now())
	api := newBrokerTokenRigOn(t, testServerOptions{store: database, tracer: gate, documentClock: fake, envoyURL: origin, outboxPublishes: true})
	issue := createPlainIssue(t, api.handler, brokerTestProject)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	publisher := bustest.Client(t, uri, bus.WithEnvironment(testnats.SeedOnly("")))
	return &livePlanWakeRig{brokerTokenRig: api, clock: fake, gate: gate, publisher: publisher, conn: conn, js: js, listener: origin, bearer: bearer,
		holders: roles.NewBuckets(publisher, roles.Windows{}),
		issue:   issue, peers: make(map[string]<-chan livePlanWakeFrame), seen: make(map[string]int64)}
}

func (r *livePlanWakeRig) listenerCall(t *testing.T, method, path string, body any) []byte {
	t.Helper()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(testwait.Context(t), method, r.listener+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.bearer)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("listener %s %s: %s, %s (%v)", method, path, resp.Status, data, err)
	}
	return data
}

func (r *livePlanWakeRig) startScheduler(t *testing.T, at time.Time) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "C7 live test", Dial: r.database.Pool.Listener}
	wake := hub.Wake(docs.GoalWakesChannel)
	ready := make(chan struct{}, 1)
	hub.OnConnected(func() {
		select {
		case ready <- struct{}{}:
		default:
		}
	})
	r.run(t, "the PostgreSQL notification hub", hub.Run)
	testwait.Receive(t, "LISTEN for committed wait inputs", ready)
	r.clock.Set(at)
	r.run(t, "the goal wake scheduler", func(ctx context.Context) {
		r.deps.Docs.(*docs.Service).RunGoalWakes(ctx, wake)
	})
	// The connection itself wakes the loop once after its boot pass.
	r.clock.AwaitArmedAt(t, "the post-connect scheduler pass", at.Add(time.Second))
	r.passAt(t, "the post-connect scheduler pass", at.Add(time.Second))
}

func (r *livePlanWakeRig) run(t *testing.T, name string, start func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		start(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, name+" to stop", done)
	})
}

func (r *livePlanWakeRig) notifyScheduler(t *testing.T) {
	t.Helper()
	// Removing due rows may leave no timer to fire. Wake the loop over its real notification
	// channel to observe the next pass rather than infer idleness from silence.
	seedExec(t, r.database, "notify the scheduler after removing due rows", `select pg_notify($1, '')`, docs.GoalWakesChannel)
}

func (r *livePlanWakeRig) passAt(t *testing.T, phase string, at time.Time) {
	t.Helper()
	finished := make(chan struct{})
	// This read is after the pass has committed every due wake. It also bounds a pass with
	// no wakes, for which there is neither a published event nor another timer to wait for.
	r.gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if !strings.HasPrefix(query.SQL, "select case when exists (select 1 from plan_goal_wait_inputs)") {
			return false
		}
		passTime, ok := query.Args[0].(time.Time)
		return ok && at.Equal(passTime)
	}, func(context.Context, *pgx.Conn) { close(finished) })
	r.clock.Set(at)
	testwait.Receive(t, phase+": scheduler reached its next-deadline read", finished)
}

func (r *livePlanWakeRig) startOutbox(t *testing.T) {
	t.Helper()
	pool, err := r.database.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	box := outbox.New(outbox.Deps{
		Store: &store.Store{Pool: pool}, Publisher: r.publisher, Broker: r.deps.Events, Listen: r.database.Pool.Listener,
		RoleClaims: r.holders, Sessions: r.holders, KeptLanes: r.publisher,
		WakeSessionGone: r.deps.Envoy.SessionGone, WakeRecipient: r.holders.WakeRecipient,
		ResolveWakeViewer: access.Resolve,
	})
	r.run(t, "the Dispatch outbox", box.Run)
}

type livePlanWakeFrame struct {
	envelope contracts.Envelope
	typeName string
	payload  map[string]json.RawMessage
	subject  string
	sequence string
	nacked   bool
}

func (r *livePlanWakeRig) subscribe(t *testing.T, session string, replay bool, topics ...string) {
	t.Helper()
	frames := make(chan livePlanWakeFrame, 256)
	subject := bus.DeliverSubject(session)
	sub, err := r.conn.Subscribe(subject, func(msg *natsgo.Msg) {
		answer := func(word string) {
			if err := msg.Respond([]byte(word)); err != nil {
				t.Errorf("%s: respond %s to Envoy: %v", session, word, err)
			}
		}
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			answer("done")
			return
		}
		frame := livePlanWakeFrame{subject: msg.Header.Get("Envoy-Subject"), sequence: msg.Header.Get("Envoy-Stream-Seq")}
		if err := json.Unmarshal(msg.Data, &frame.envelope); err != nil || frame.subject == "" || frame.sequence == "" {
			t.Errorf("%s: invalid relay frame %q, headers %v: %v", session, msg.Data, msg.Header, err)
			return
		}
		if frame.envelope.Source == "dispatch" {
			var event struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal([]byte(frame.envelope.Payload), &event); err != nil {
				t.Errorf("%s: decode Dispatch delivery %s: %v", session, frame.envelope.EventID, err)
				return
			}
			frame.typeName = event.Type
			if frame.typeName == "goal.wake" {
				if err := json.Unmarshal(event.Payload, &frame.payload); err != nil {
					t.Errorf("%s: decode goal wake %s: %v", session, frame.envelope.EventID, err)
					return
				}
			}
		}
		answer("received")
		if frame.typeName == "goal.wake" && replay {
			frame.nacked, replay = true, false
			answer("nak")
		} else {
			answer("done")
		}
		frames <- frame
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := r.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	data := r.listenerCall(t, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: session, Dir: "/work/goal-wake-live", Topics: append([]string{}, topics...), SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "wake-proof"},
	})
	var registered listenerwire.SubscribeResponse
	if err := json.Unmarshal(data, &registered); err != nil || registered.Delivery == nil || registered.Delivery.Mode != "consumer" || registered.Delivery.Subject != subject {
		t.Fatalf("Envoy did not register %s's relay %s: %s (%v)", session, subject, data, err)
	}
	r.requireWakeRegistration(t, session, "")
	r.peers[session] = frames
}

func (r *livePlanWakeRig) requireWakeRegistration(t *testing.T, session, role string) {
	t.Helper()
	entry, found, err := r.holders.WakeRecipient(t.Context(), session, role)
	if err != nil || !found || entry.SessionID != session || !entry.SelfSubscribed {
		t.Fatalf("Envoy's stored registration for %s (role %q): %+v, found=%t, error=%v", session, role, entry, found, err)
	}
}

func (r *livePlanWakeRig) mark(t *testing.T, subject string) string {
	t.Helper()
	id := uuid.NewString()
	if err := r.publisher.PublishWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, SourceEventID: id, DedupeKey: id, Source: "agent", Topic: subject,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: "live wake observation marker", TraceID: id,
	}); err != nil {
		t.Fatalf("publish marker on %s: %v", subject, err)
	}
	return id
}

func (r *livePlanWakeRig) publicControl(t *testing.T) {
	t.Helper()
	for _, subject := range []string{contracts.LegacyDispatchIssueSubject(r.issue, "comment.created"), contracts.DispatchIssueSubject(brokerTestProject, r.issue, "comment.created")} {
		marker := r.mark(t, subject)
		stored, err := r.js.GetLastMsg(bus.Stream, subject, natsgo.Context(testwait.Context(t)))
		if err != nil || stored.Subject != subject {
			t.Fatalf("public control did not reach JetStream on %s: %v", subject, err)
		}
		got := testwait.Receive(t, "the follower's public control on "+subject, r.peers[wakeFollower])
		if got.envelope.EventID != marker || got.subject != subject {
			t.Fatalf("follower read %s on %s, want public control %s on %s", got.envelope.EventID, got.subject, marker, subject)
		}
	}
}

func (r *livePlanWakeRig) wave(t *testing.T, phase, recipient string, want map[string]string, replay bool) {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := r.database.Pool.Query(ctx, `
		select e.id, coalesce(w.wake_id::text, ''), coalesce(w.item_id::text, ''), coalesce(w.reason, '')
		from events e left join plan_goal_wakes w on w.event_id = e.id and w.issue_key = e.issue_key
		where e.issue_key = $1 and e.type = 'goal.wake' and e.id > $2 order by e.id`, r.issue, r.lastEvent)
	if err != nil {
		t.Fatal(err)
	}
	type issued struct {
		Event            int64
		ID, Item, Reason string
	}
	wakes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[issued])
	if err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]model.GoalWake, len(wakes))
	seenItems := make(map[string]bool, len(wakes))
	for _, wake := range wakes {
		if _, err := uuid.Parse(wake.ID); err != nil || r.seen[wake.ID] != 0 || seenItems[wake.Item] || want[wake.Item] != wake.Reason || wake.Reason == "" {
			t.Fatalf("%s: unexpected or reused wake %+v, want one new ID per item and reason %v", phase, wake, want)
		}
		r.seen[wake.ID] = wake.Event
		seenItems[wake.Item] = true
		expected[strconv.FormatInt(wake.Event, 10)] = model.GoalWake{
			Issue: r.issue, GoalID: r.goal, ItemID: wake.Item, Revision: r.items[wake.Item].Version, WakeID: wake.ID, Reason: want[wake.Item],
		}
	}
	if len(wakes) != 0 {
		after := r.lastEvent
		r.lastEvent = wakes[len(wakes)-1].Event
		testwait.Until(t, "outbox settlement for "+phase, func() (string, bool) {
			var pending int
			var failure string
			err := r.database.Pool.QueryRow(ctx, `
				select count(*), coalesce(max(publish_error), '') from events
				where issue_key = $1 and type = 'goal.wake' and id > $2 and id <= $3 and published_at is null`, r.issue, after, r.lastEvent).Scan(&pending, &failure)
			return fmt.Sprintf("%d unsettled wakes; last publish error: %s; read error: %v", pending, failure, err), err == nil && pending == 0
		})
	}

	seen := make(map[string]bool, len(wakes))
	check := func(session string, frame livePlanWakeFrame) {
		t.Helper()
		if session != recipient {
			t.Fatalf("%s: wrong recipient %s received goal wake %s, want only %s", phase, session, frame.envelope.EventID, recipient)
		}
		event := frame.envelope.SourceEventID
		wake, expectedEvent := expected[event]
		if !expectedEvent || seen[event] || frame.envelope.EventID != "dispatch-"+event || frame.subject != contracts.LegacyAgentSubject(recipient) {
			t.Fatalf("%s: unexpected wake %s from %s to %s (stored event %q)", phase, frame.envelope.EventID, frame.subject, session, event)
		}
		wantFields := map[string]any{"goal_id": wake.GoalID, "issue": wake.Issue, "item_id": wake.ItemID,
			"revision": wake.Revision, "wake_id": wake.WakeID, "reason": wake.Reason}
		if len(frame.payload) != len(wantFields) {
			t.Fatalf("%s: payload has %d keys, want the six C7 keys: %s", phase, len(frame.payload), frame.envelope.Payload)
		}
		for key, value := range wantFields {
			wantJSON, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(frame.payload[key], wantJSON) {
				t.Fatalf("%s: %s payload %s = %s, want %s", phase, frame.envelope.EventID, key, frame.payload[key], wantJSON)
			}
		}
		seen[event] = true
	}
	if replay {
		nextWake := func() livePlanWakeFrame {
			for {
				frame := testwait.Receive(t, "Envoy offering the ask-answer wake", r.peers[recipient])
				if frame.typeName == "goal.wake" {
					return frame
				}
			}
		}
		first, again := nextWake(), nextWake()
		if !first.nacked || again.nacked || first.sequence != again.sequence ||
			first.envelope.EventID != again.envelope.EventID || first.envelope.DedupeKey != again.envelope.DedupeKey ||
			first.envelope.Payload != again.envelope.Payload {
			t.Fatalf("relay did not repeat the same wake at the same stream position: first %+v, again %+v", first, again)
		}
		check(recipient, again)
		t.Logf("Envoy reoffered Dispatch event %s at stream sequence %s without changing its wake payload", again.envelope.EventID, again.sequence)
	}
	// Each marker is stored after the outbox's acknowledgement; the listener relays in stream
	// order through it. A missing subscription or unread backlog cannot prove absence.
	for session, frames := range r.peers {
		marker := r.mark(t, contracts.LegacyAgentSubject(session))
		for {
			frame := testwait.Receive(t, phase+": relay marker for "+session, frames)
			if frame.envelope.EventID == marker {
				break
			}
			if frame.typeName == "goal.wake" {
				check(session, frame)
			}
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("%s: %s received %d wakes, want %d; scheduler issued %d (%v)", phase, recipient, len(seen), len(want), len(wakes), wakes)
	}
	for _, subject := range []string{contracts.LegacyDispatchIssueSubject(r.issue, "goal.wake"), contracts.DispatchIssueSubject(brokerTestProject, r.issue, "goal.wake")} {
		if msg, err := r.js.GetLastMsg(bus.Stream, subject, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("%s: public issue subject %s: got %+v (%v), want no stored wake", phase, subject, msg, err)
		}
	}
	if _, live := r.peers[wakeItemHolder]; !live {
		r.noStoredGoalWake(t, contracts.LegacyAgentSubject(wakeItemHolder))
	}
	t.Logf("%s: %d wakes to %s (%v); the subscribed issue follower received no wakes", phase, len(seen), recipient, want)
}

func (r *livePlanWakeRig) noStoredGoalWake(t *testing.T, subject string) {
	t.Helper()
	ctx := testwait.Context(t)
	for seq := uint64(1); ; {
		msg, err := r.publisher.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return
		}
		if err != nil || msg.Subject != subject || msg.Sequence < seq {
			t.Fatalf("cannot inspect stream subject %s from %d: %+v (%v)", subject, seq, msg, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatalf("decode stored envelope on %s: %v", subject, err)
		}
		if envelope.Source == "dispatch" {
			var event struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
				t.Fatalf("decode Dispatch event on %s: %v", subject, err)
			}
			if event.Type == "goal.wake" {
				t.Fatalf("wake %s was stored for the gone holder on %s", envelope.EventID, subject)
			}
		}
		seq = msg.Sequence + 1
	}
}
