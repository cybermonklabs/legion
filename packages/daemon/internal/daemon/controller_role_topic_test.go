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
	}
}

func TestLegacyAutomaticNoticeFinishesEvenWhenTheControllerHasNoHolder(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	listener.answer("", "")
	row := mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held"}, time.Now())
	enqueueOutbox(t, runner.pool, runner.records, row)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("published to %v, want no publication", got)
	}
	if rows := outboxRows(t, runner.pool); rows != 0 {
		t.Fatalf("outbox holds %d rows, want the legacy notice consumed even without a holder", rows)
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
