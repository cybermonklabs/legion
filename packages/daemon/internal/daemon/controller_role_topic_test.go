package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	legionController    = "legion-legion-controller"
	controllerRoleTopic = "notifications.role." + legionController
)

func TestAControllerRoleMessageKeepsItsAddressAndKey(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	row := mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock)
	enqueueOutbox(t, pool, records, row)
	row.ID = noticeRowID(t, pool)
	key := rowKey(t, pool, row.ID)
	var logged syncBuffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	published := listener.publishes()
	if len(published) != 1 {
		t.Fatalf("published %+v with a live holder; want the notice once", published)
	}
	if p := published[0]; p.Topic != controllerRoleTopic || p.Message != "held on LEGION-2" || p.DedupeKey != key ||
		p.Keep == nil || !*p.Keep {
		keep := "absent"
		if p.Keep != nil {
			keep = fmt.Sprint(*p.Keep)
		}
		t.Fatalf("published %+v (keep %s), want held on LEGION-2 on %s under %s with keep true", p, keep, controllerRoleTopic, key)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d outbox rows once the notice was published, want none", rows)
	}

}

func TestAVacantControllerRoleKeepsTheMessageInEnvoyRatherThanInTheDaemon(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
	var logged syncBuffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	got := listener.publishes()
	if len(got) != 1 || got[0].Topic != controllerRoleTopic || got[0].Keep == nil || !*got[0].Keep {
		t.Fatalf("publishes = %+v; want one retained publish to the vacant controller role", got)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox still holds %d rows after Envoy accepted the notice; want none", rows)
	}
}

func TestATopicPublishKeepsEachControllerNoticesOwnKey(t *testing.T) {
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
		mustOutboxRow(t, "LEGION-1", historicalControllerQuestion("LEGION-1"), clock),
		mustOutboxRow(t, "LEGION-2", historicalControllerQuestion("LEGION-2"), clock),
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
	if want := []string{"agent-question on LEGION-1", "agent-question on LEGION-2"}; !slices.Equal(messages, want) {
		t.Fatalf("published %v, want %v on %s", messages, want, controllerRoleTopic)
	}
	slices.Sort(published)
	if slices.Sort(keys); !slices.Equal(published, keys) {
		t.Fatalf("published under the keys %v, want each notice under its own row's key, %v", published, keys)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox still holds %d rows after both publishes; want none", rows)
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

func (l *controllerRoleListener) publishedTopics() []string {
	var topics []string
	for _, p := range l.publishes() {
		topics = append(topics, p.Topic)
	}
	return topics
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
		if published.Keep != nil && *published.Keep {
			l.published = append(l.published, published)
			_, _ = io.WriteString(w, `{"kept":true}`)
			return
		}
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
