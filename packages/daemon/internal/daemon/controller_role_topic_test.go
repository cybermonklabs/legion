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
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	legionController    = "legion-legion-controller"
	controllerRoleTopic = "notifications.role." + legionController
)

func TestAControllerNoticeWaitsForALiveHolderOfTheControllerRoleThenGoesToItsRoleTopicOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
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
	outputs := captureNoticeOutputs(t, runner)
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
		p.Keep == nil || !*p.Keep {
		t.Fatalf("published %+v, want held on LEGION-2 on %s under %s with keep enabled", p, controllerRoleTopic, key)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("%d outbox rows after storage, want the notice still waiting for a take", rows)
	}
	takePublishedNotice(t, runner, outboxPublish{topic: published[0].Topic, key: published[0].DedupeKey}, clock)
	attempt("after the controller takes the notice")
	if rows := outboxRows(t, pool); rows != 0 || len(listener.publishes()) != 1 {
		t.Fatalf("after the controller's take: %d rows and %d publishes, want zero rows and the original publish alone", rows, len(listener.publishes()))
	}
	outputs.requireCount(t, row.Issue, 0)

	text := logged.String()
	if strings.Contains(text, "level=ERROR") || strings.Contains(text, `msg="outbox row failed"`) {
		t.Fatalf("the two waits were logged as a failure:\n%s", text)
	}
	waits := textLines(text, `msg="outbox controller report has no live registered holder"`)
	if len(waits) != 2 || !strings.Contains(waits[0], "no holder") ||
		!strings.Contains(waits[1], "ses_controller") || !strings.Contains(waits[1], notify.StateUnresponsive) {
		t.Fatalf("logged the holder refusals %q, want one naming no holder and one naming ses_controller unresponsive:\n%s", waits, text)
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
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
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

func TestATickAndATreeStalledNoticeGoToTheControllersRoleTopic(t *testing.T) {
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
		mustOutboxRow(t, "LEGION-1", record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree of LEGION-1 has not moved"}, clock),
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
	if want := []string{"tick on LEGION", "tree-stalled on LEGION-1"}; !slices.Equal(messages, want) {
		t.Fatalf("published %v, want %v on %s", messages, want, controllerRoleTopic)
	}
	slices.Sort(published)
	if slices.Sort(keys); !slices.Equal(published, keys) {
		t.Fatalf("published under the keys %v, want each notice under its own row's key, %v", published, keys)
	}
	if rows := outboxRows(t, pool); rows != 2 {
		t.Fatalf("%d outbox rows once both were published, want both waiting for a take", rows)
	}
	for _, p := range listener.publishes() {
		takePublishedNotice(t, runner, outboxPublish{topic: p.Topic, key: p.DedupeKey}, clock)
	}
	runNoticeRuntime(t, runner)
	if rows := outboxRows(t, pool); rows != 0 || len(listener.publishes()) != 2 {
		t.Fatalf("after both takes: %d rows and %d publishes, want no rows and only the two original publications", rows, len(listener.publishes()))
	}
}

func TestAControllerNoticeWaitsWhileTheRolesLiveHolderIsNotTheRegisteredSession(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_other", notify.StateLive)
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
	if got := listener.publishedTopics(); len(got) != 0 {
		t.Fatalf("published to %v while the role's live holder is ses_other and the registered controller ses_controller, want nothing", got)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("%d outbox rows, want the notice's row kept", rows)
	}
	text := logged.String()
	if strings.Contains(text, "level=ERROR") || !strings.Contains(text, `msg="outbox row waits"`) ||
		!strings.Contains(text, "ses_controller") || !strings.Contains(text, "ses_other") {
		t.Fatalf("logged %q, want one wait naming the registered session ses_controller and the holder ses_other, and no error", text)
	}
}

func TestAControllerNoticeWaitsForTheControllerToRegister(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	const issue = "LEGION-2"
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
	var logged syncBuffer
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: notify.New(server.URL, ""), project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	outputs := captureNoticeOutputs(t, runner)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("attempted to publish to %v with no controller registered, want nothing", got)
	}
	outputs.requireCount(t, issue, 0)
	if left := outboxRows(t, pool); left != 1 {
		t.Fatalf("no registered controller: %d rows left, want the original notice to wait", left)
	}
	if !strings.Contains(logged.String(), "waits for the project's controller to become eligible") {
		t.Fatalf("no registered controller: expected a wait for an eligible controller, got:\n%s", logged.String())
	}
}

type controllerRoleListener struct {
	mu                    sync.Mutex
	holder                string
	state                 string
	lapse                 string
	holderReadUnavailable bool
	attempted             []string
	published             []controllerRolePublish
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

func (l *controllerRoleListener) setHolderReadUnavailable(unavailable bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holderReadUnavailable = unavailable
}

func (l *controllerRoleListener) lapseAtPublish(state string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lapse = state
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
		if l.holderReadUnavailable {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"holder lookup is unavailable"}`)
			return
		}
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
	if l.lapse != "" {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":"holder %s lapsed; claim retained","reason":"holder_lapsed","holder":%q,"holder_state":%q,"last_seen":1,"claim_released":false}`,
			l.holder, l.holder, l.lapse)
		return
	}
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
