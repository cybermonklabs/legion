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
