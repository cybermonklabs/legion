//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	droppedCopyWindow  = 20 * time.Second
	droppedCopyReports = "notifications.legion.LEGION.reports"
)

//nolint:paralleltest // The isolated live rig sets the process environment.
func TestABrokerDaemonsHookPromptThatEnvoyDropsIsNamedOnTheIssueLive(t *testing.T) {
	broker := sharedScratchBroker()
	var forward atomic.Pointer[httputil.ReverseProxy]
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if proxy := forward.Load(); proxy != nil {
			proxy.ServeHTTP(w, r)
			return
		}
		http.Error(w, "the listener has not started", http.StatusServiceUnavailable)
	}))
	t.Cleanup(edge.Close)
	listener, _ := rigHeadListener(t, "main.roleKeepWindowBuild="+droppedCopyWindow.String())
	r := startRig(t, rigOptions{script: "scripts/e2e/lib/live-rig.sh", project: "LEGION", model: rigModelStandin, listenerBinary: listener,
		listenerEnv: []string{"ENVOY_AGENT_SECRETS_URL=" + broker.url, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + broker.accountFile,
			"ENVOY_PUBLIC_URL=" + edge.URL}})
	upstream, err := url.Parse(r.listenerURL)
	if err != nil {
		t.Fatal(err)
	}
	forward.Store(httputil.NewSingleHostReverseProxy(upstream))
	cfg := listenerBrokerConfig(edge.URL)
	cfg.Project = r.cfg.Project
	identity := broker.withDaemonIdentity(nil)
	credentials, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}

	var ahead atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	board := dispatch.New(r.board.url, api.DaemonAPIVersion(), nil)
	hook, _, pool := hookRunner(t, credentials.listener.publisher(edge.URL))
	hook.now, hook.dispatch = now, board
	prompt := firedHook
	prompt.Prompt = "Read the thread that the broker daemon marked " + randomSuffix(t) + " before you write anything."
	stop := runDroppedCopyIntake(t, r, pool, hook)
	hookRowMadeAt(t, hook, pool, prompt, now().Add(-time.Minute))
	id := noticeRowID(t, pool)
	key := rowKey(t, pool, id)
	if err := hook.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Logf("after the listener's answer to row %d under key %s the store holds %d hook prompt rows", id, key, rowsOf(t, pool, record.OutboxKindHookPrompt))
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		for _, stored := range r.nats.storedOn("notifications.envoy.kept.role.>") {
			if bytes.Contains(stored.data, []byte(prompt.Prompt)) {
				return true
			}
		}
		return false
	}) {
		t.Fatal("UNKNOWN: the listener kept no copy of the broker daemon's hook prompt, so this run cannot test its dead letter")
	}

	var letter droppedCopyLetter
	if !testwait.Holds(12*time.Minute, time.Second, func() bool {
		letters := droppedCopyLetters(t, r, key)
		if len(letters) > 0 {
			letter = letters[0]
		}
		return len(letters) > 0
	}) {
		t.Fatalf("UNKNOWN: the listener stored no dead letter on %s for key %s in 12 minutes, so this run cannot test what the daemon does with one", droppedCopyReports, key)
	}
	t.Logf("the listener stored dead letter %s (stream sequence %d) on %s for key %s: %s",
		letter.envelope.DedupeKey, letter.seq, droppedCopyReports, key, letter.envelope.PayloadSummary)

	var fallbacks []string
	testwait.Holds(2*time.Minute, 200*time.Millisecond, func() bool {
		if err := hook.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		fallbacks = fallbacksNaming(t, pool, prompt.Prompt)
		return len(fallbacks) > 0
	})
	if len(fallbacks) != 1 {
		t.Fatalf("two minutes after the listener stored dead letter %s for the broker daemon's hook prompt, the daemon holds %d undelivered-prompt comments naming it and %d hook prompt rows, want one comment",
			letter.envelope.DedupeKey, len(fallbacks), rowsOf(t, pool, record.OutboxKindHookPrompt))
	}
	ahead.Add(int64(time.Hour + time.Minute))
	if err := hook.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	comments := boardCommentsNaming(r, "LEGION-208", prompt.Prompt)
	if len(comments) != 1 {
		t.Fatalf("the Dispatch stand-in took %d comments on LEGION-208 naming the dropped prompt, want one", len(comments))
	}
	requireSays(t, comments[0], "Legion hook prompts to the implementer of LEGION-208 ended without word of a delivery.",
		"Legion hook back-to-implementing fired at 3 moves back: reviewing to implementing.",
		"No session of the implementer received its words.", prompt.Prompt)

	stop()
	deleteConsumerOf(t, r, droppedCopyReports)
	runDroppedCopyIntake(t, r, pool, hook)
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool { return consumerAckedThrough(t, r, droppedCopyReports, letter.seq) }) {
		t.Fatalf("the reopened intake did not read the reports again through dead letter %d", letter.seq)
	}
	for range 3 {
		ahead.Add(int64(time.Hour))
		if err := hook.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if held, posted := len(fallbacksNaming(t, pool, prompt.Prompt)), len(boardCommentsNaming(r, "LEGION-208", prompt.Prompt)); held != 0 || posted != 1 {
		t.Fatalf("after the intake read dead letter %s again, the daemon holds %d comments and Dispatch took %d naming the prompt, want none held and the one posted", letter.envelope.DedupeKey, held, posted)
	}

	bearer, _, bearerPool := hookRunner(t, notify.New(edge.URL, r.listenerToken))
	bearer.now, bearer.dispatch = now, board
	overdue := firedHook
	overdue.Prompt = "Say what the bearer daemon marked " + randomSuffix(t) + " asked for last time."
	hookRowMadeAt(t, bearer, bearerPool, overdue, now().Add(-time.Hour-time.Minute))
	if err := bearer.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if held := fallbacksNaming(t, bearerPool, overdue.Prompt); len(held) != 1 ||
		!strings.Contains(held[0], "the hour after the hook fired passed and no session of the implementer took it") {
		t.Fatalf("the bearer daemon's overdue hook prompt left comments %q, want one that says its hour passed and no session took it", held)
	}
	t.Logf("row %d, key %s, dead letter %s, one comment posted on LEGION-208; the bearer daemon's overdue prompt holds its comment", id, key, letter.envelope.DedupeKey)
}

type droppedCopyLetter struct {
	envelope listenerwire.Envelope
	seq      uint64
}

func droppedCopyLetters(t *testing.T, r *rig, key string) []droppedCopyLetter {
	t.Helper()
	var letters []droppedCopyLetter
	for _, stored := range r.nats.storedOn(droppedCopyReports) {
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(stored.data, &envelope); err != nil {
			t.Fatalf("read %s: %v", droppedCopyReports, err)
		}
		if envelope.SourceDedupeKey == key && strings.HasPrefix(envelope.DedupeKey, "envoy.dead-letter.") {
			letters = append(letters, droppedCopyLetter{envelope: envelope, seq: stored.seq})
		}
	}
	return letters
}

func runDroppedCopyIntake(t *testing.T, r *rig, pool *store.Pool, runner *outbox) func() {
	t.Helper()
	seed, err := os.ReadFile(r.nats.daemonSeedFile)
	if err != nil {
		t.Fatalf("read the daemon's NATS seed: %v", err)
	}
	conn, err := natsauth.Connect([]string{r.nats.url}, strings.TrimSpace(string(seed)), t.Name())
	if err != nil {
		t.Fatalf("connect as the daemon: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the daemon's JetStream: %v", err)
	}
	consumers, err := intake.OpenConsumers(t.Context(), js, pool, intake.ConsumerSpec{Project: r.cfg.Project, AckWait: 30 * time.Second,
		NakDelay: 25 * time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the dropped copy's daemon"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the dropped copy's daemon")})
	if err != nil {
		t.Fatalf("open the daemon's consumers: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- consumers.Run(ctx, storedNotices{w: &workflowRuntime{outbox: runner}}) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-ended; err != nil && ctx.Err() == nil {
				t.Errorf("the daemon's intake ended: %v", err)
			}
			conn.Close()
		})
	}
	t.Cleanup(stop)
	return stop
}

func fallbacksNaming(t *testing.T, pool *store.Pool, words string) []string {
	t.Helper()
	var held []string
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select payload::text from outbox where issue = 'LEGION-208' and kind = $1
			and payload->'hook_prompts'->>'role' = 'implementer' order by id`, string(record.OutboxKindDispatchMessage))
		if err != nil {
			return err
		}
		all, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, payload := range all {
			if strings.Contains(payload, words) {
				held = append(held, payload)
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the held comments of LEGION-208: %v", err)
	}
	return held
}

func boardCommentsNaming(r *rig, issue, words string) []string {
	var bodies []string
	for _, write := range r.board.writes() {
		if write.Issue == issue && strings.Contains(write.Body, words) {
			bodies = append(bodies, write.Body)
		}
	}
	return bodies
}

func reportConsumers(t *testing.T, r *rig, subject string) []*jetstream.ConsumerInfo {
	t.Helper()
	stream, err := r.nats.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	var found []*jetstream.ConsumerInfo
	listed := stream.ListConsumers(t.Context())
	for info := range listed.Info() {
		if info.Config.Durable == "" {
			continue
		}
		if info.Config.FilterSubject == subject || len(info.Config.FilterSubjects) == 1 && info.Config.FilterSubjects[0] == subject {
			found = append(found, info)
		}
	}
	if err := listed.Err(); err != nil {
		t.Fatalf("list the stream's consumers: %v", err)
	}
	return found
}

func deleteConsumerOf(t *testing.T, r *rig, subject string) {
	t.Helper()
	found := reportConsumers(t, r, subject)
	if len(found) != 1 {
		t.Fatalf("the stream has %d consumers of %s, want the daemon's one", len(found), subject)
	}
	stream, err := r.nats.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	if err := stream.DeleteConsumer(t.Context(), found[0].Name); err != nil {
		t.Fatalf("delete %s: %v", found[0].Name, err)
	}
}

func consumerAckedThrough(t *testing.T, r *rig, subject string, seq uint64) bool {
	t.Helper()
	for _, info := range reportConsumers(t, r, subject) {
		if info.AckFloor.Stream >= seq {
			return true
		}
	}
	return false
}
