package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	legionController    = "legion-legion-controller"
	controllerRoleTopic = "notifications.role." + legionController
)

// TestARoleMessageToTheControllerWaitsForItsNextHolder queues a role message while no session holds
// the role it is sent to, then lets a session take the role. A message sent to the controller is a
// deliberate send, so it waits and goes out once to the next holder. The control is an implementer's
// role, whose message with no holder still finishes undelivered.
func TestARoleMessageToTheControllerWaitsForItsNextHolder(t *testing.T) {
	t.Parallel()
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	row := mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"}, clock)
	enqueueOutbox(t, pool, records, row)
	row.ID = noticeRowID(t, pool)
	key := rowKey(t, pool, row.ID)
	var logged syncBuffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	attempt := func(what string) {
		t.Helper()
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run the outbox %s: %v", what, err)
		}
	}

	attempt("while no session holds the controller role")
	if got := listener.publishedTopics(); len(got) != 0 {
		t.Fatalf("published to %v while no session holds the controller role, want nothing: the notice waits for a live holder", got)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("%d outbox rows after the attempt with no holder, want the notice's row kept", rows)
	}

	listener.answer("ses_controller", notify.StateUnresponsive)
	clock = clock.Add(fault.BackoffMost + time.Second)
	attempt("while the registered controller session holds the role unresponsive")
	if got := listener.publishedTopics(); len(got) != 0 {
		t.Fatalf("published to %v while the controller role's holder is unresponsive, want nothing", got)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("%d outbox rows after the attempt with an unresponsive holder, want the notice's row kept", rows)
	}

	listener.answer("ses_controller", notify.StateLive)
	clock = clock.Add(fault.BackoffMost + time.Second)
	attempt("once the registered controller session holds the role live")
	published := listener.publishes()
	if len(published) != 1 {
		t.Fatalf("published %+v once the registered session holds the role live, want the notice once", published)
	}
	if p := published[0]; p.Topic != controllerRoleTopic || p.Message != "held on LEGION-2" || p.DedupeKey != key ||
		p.Keep == nil || *p.Keep {
		keep := "absent"
		if p.Keep != nil {
			keep = fmt.Sprint(*p.Keep)
		}
		t.Fatalf("published %+v (keep %s), want held on LEGION-2 on %s under %s with keep false", p, keep, controllerRoleTopic, key)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d outbox rows once the notice was published, want none", rows)
	}

	text := logged.String()
	if strings.Contains(text, "level=ERROR") || strings.Contains(text, `msg="outbox row failed"`) {
		t.Fatalf("the two waits were logged as a failure:\n%s", text)
	}
	var waits []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, `msg="outbox row waits"`) && strings.Contains(line, "kind=controller_notice") {
			waits = append(waits, line)
		}
	}
	if len(waits) != 2 || !strings.Contains(waits[0], "no holder") ||
		!strings.Contains(waits[1], "ses_controller") || !strings.Contains(waits[1], notify.StateUnresponsive) {
		t.Fatalf("logged the waits %q, want two: one naming no holder, then one naming ses_controller unresponsive:\n%s", waits, text)
	}
}

func TestAControllerNoticeWhoseHolderLapsesBeforeThePublishWaits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	listener.lapseAtPublish(notify.StateUnresponsive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"}, clock))
	var logged syncBuffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if attempted := listener.attemptedTopics(); len(attempted) != 1 {
		t.Fatalf("the outbox asked the listener to publish to %v, want one publish: the holder read live, so the attempt reaches the publish", attempted)
	}
	if got := listener.publishedTopics(); len(got) != 0 {
		t.Fatalf("the listener took publishes to %v, want none: it answers every publish as an unresponsive holder", got)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("%d outbox rows, want the notice's row kept", rows)
	}
	text := logged.String()
	if strings.Contains(text, "level=ERROR") || strings.Contains(text, `msg="outbox row failed"`) {
		t.Fatalf("the unresponsive holder's answer to the publish to %v failed the attempt as an error:\n%s", listener.attemptedTopics(), text)
	}
	if !strings.Contains(text, `msg="outbox row waits"`) || !strings.Contains(text, notify.StateUnresponsive) {
		t.Fatalf("logged %q, want one wait naming the unresponsive holder", text)
	}
}

func TestATickAndAHeldNoticeGoToTheControllersRoleTopic(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	var keys []string
	for _, row := range []record.OutboxRow{
		mustOutboxRow(t, "LEGION", record.ControllerNotice{Kind: record.TickNotice}, clock),
		mustOutboxRow(t, "LEGION-1", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"}, clock),
	} {
		enqueueOutbox(t, pool, records, row)
		var id int64
		if err := pool.QueryRow(context.Background(), "select id from outbox where issue = $1", row.Issue).Scan(&id); err != nil {
			t.Fatalf("read the id of %s's row: %v", row.Issue, err)
		}
		keys = append(keys, row.Issue+" "+rowKey(t, pool, id))
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	var messages, published []string
	for _, p := range listener.publishes() {
		if p.Topic != controllerRoleTopic {
			t.Fatalf("published %q to %s, want every controller notice on %s", p.Message, p.Topic, controllerRoleTopic)
		}
		messages = append(messages, p.Message)
		_, issue, _ := strings.Cut(p.Message, " on ")
		published = append(published, issue+" "+p.DedupeKey)
	}
	slices.Sort(messages)
	if want := []string{"held on LEGION-1", "tick on LEGION"}; !slices.Equal(messages, want) {
		t.Fatalf("published %v, want %v on %s", messages, want, controllerRoleTopic)
	}
	slices.Sort(published)
	if slices.Sort(keys); !slices.Equal(published, keys) {
		t.Fatalf("published under the keys %v, want each notice under its own row's key, %v", published, keys)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d outbox rows once both were published, want none", rows)
=======
	for _, tc := range []struct {
		name, role string
		waits      bool
	}{
		{name: "the controller", role: "legion-legion-controller", waits: true},
		{name: "control: an implementer", role: "legion-legion-legion-208-implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			clock := time.Now().UTC()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			publisher := &holderPublisher{}
			publisher.setAbsent("notifications.role." + tc.role)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			const body = "LEGION-208 asks for its rank"
			enqueueOutbox(t, pool, records, datedOutboxRow(t, "LEGION-208", record.RoleMessage{Role: tc.role, Body: body}, clock))
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the outbox while no session holds %s: %v", tc.role, err)
			}
			if rows := outboxRows(t, pool); rows != map[bool]int{true: 1}[tc.waits] {
				t.Fatalf("the outbox holds %d rows after a send to %s, which no session holds; want the message waiting: %t", rows, tc.role, tc.waits)
			}

			publisher.setAbsent()
			clock = clock.Add(time.Minute)
			if _, err := pool.Exec(ctx, `update outbox set next_at = $1`, clock); err != nil {
				t.Fatal(err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the outbox once a session holds %s: %v", tc.role, err)
			}
			_, delivered := publisher.snapshot()
			var reached int
			for _, published := range delivered {
				if published.topic == "notifications.role."+tc.role && published.message == body {
					reached++
				}
			}
			if reached != map[bool]int{true: 1}[tc.waits] || len(delivered) != reached || outboxRows(t, pool) != 0 {
				t.Fatalf("the message reached %s %d times of %d publishes, and %d rows are left; want it once: %t, and no row",
					tc.role, reached, len(delivered), outboxRows(t, pool), tc.waits)
			}
		})
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
}

func TestLegacyAutomaticNoticeFinishesEvenWhenTheControllerHasNoHolder(t *testing.T) {
	t.Parallel()
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_other", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"}, clock))
	var logged syncBuffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
=======
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	listener.answer("", "")
	row := mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held"}, time.Now())
	enqueueOutbox(t, runner.pool, runner.records, row)
	if err := runner.RunOnce(t.Context()); err != nil {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		t.Fatalf("run the outbox: %v", err)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("published to %v, want no publication", got)
	}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("%d outbox rows, want the notice's row kept", rows)
	}
	text := logged.String()
	if strings.Contains(text, "level=ERROR") || !strings.Contains(text, `msg="outbox row waits"`) ||
		!strings.Contains(text, "ses_controller") || !strings.Contains(text, "ses_other") {
		t.Fatalf("logged %q, want one wait naming the registered session ses_controller and the holder ses_other, and no error", text)
	}
}

func TestAControllerNoticeWithNoControllerRegisteredWaitsAtDebug(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"}, clock))
	if _, err := pool.Exec(context.Background(), "update outbox set attempts = $1", waitWarnAttempts); err != nil {
		t.Fatalf("age the row to attempt %d: %v", waitWarnAttempts, err)
	}
	var logged syncBuffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})), pool: pool,
		dispatchProject: "LEGION", records: records, notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if got := listener.publishedTopics(); len(got) != 0 {
		t.Fatalf("published to %v with no controller registered, want nothing", got)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("%d outbox rows, want the notice's row kept", rows)
	}
	var waits []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, `msg="outbox row waits"`) {
			waits = append(waits, line)
		}
	}
	if len(waits) != 1 || !strings.Contains(waits[0], "level=DEBUG") || !strings.Contains(waits[0], "waits for a controller to register") {
		t.Fatalf("logged the waits %q, want one at DEBUG naming the missing registration at attempt %d", waits, waitWarnAttempts)
=======
	if rows := outboxRows(t, runner.pool); rows != 0 {
		t.Fatalf("outbox holds %d rows, want the legacy notice consumed even without a holder", rows)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
}

type controllerRoleListener struct {
	mu        sync.Mutex
	holder    string
	state     string
	attempted []string
	published []controllerRolePublish
}

type controllerRolePublish struct {
	Topic     string  `json:"topic"`
	Message   string  `json:"message"`
	Payload   *string `json:"payload"`
	DedupeKey string  `json:"dedupe_key"`
	Keep      *bool   `json:"keep"`
}

func newControllerRoleListener() *controllerRoleListener { return &controllerRoleListener{} }

func (l *controllerRoleListener) answer(holder, state string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holder, l.state = holder, state
}

func (l *controllerRoleListener) attemptedTopics() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.attempted)
}

func (l *controllerRoleListener) publishes() []controllerRolePublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.published)
}

func (l *controllerRoleListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		l.writeHolder(w, role)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
		return
	}
	body, err := io.ReadAll(r.Body)
	var published controllerRolePublish
	if err != nil || json.Unmarshal(body, &published) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	l.attempted = append(l.attempted, published.Topic)
	if role, ok := strings.CutPrefix(published.Topic, notify.RoleTopicPrefix); ok && (l.holder == "" || l.state != notify.StateLive) {
		l.writeHolder(w, role)
		return
	}
	l.published = append(l.published, published)
	_, _ = io.WriteString(w, `{}`)
}

func (l *controllerRoleListener) writeHolder(w http.ResponseWriter, role string) {
	switch {
	case l.holder == "":
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":"role %s is unclaimed","reason":"unclaimed"}`, role)
	case l.state == notify.StateLive:
		var body bytes.Buffer
		_ = json.NewEncoder(&body).Encode(map[string]any{"role": role, "holder": l.holder, "last_seen": time.Now().UnixMilli(),
			"holder_state": "live", "capabilities": []string{}})
		_, _ = w.Write(body.Bytes())
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":"role %s holder %s lapsed; claim retained","reason":"holder_lapsed","holder":%q,"holder_state":%q,"last_seen":1,"claim_released":false}`,
			role, l.holder, l.holder, l.state)
	}
}
