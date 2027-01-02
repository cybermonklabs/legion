//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

//nolint:paralleltest // The isolated live rig sets the process environment.
func TestTheListenerReceiptsOneDaemonNoticeAfterItsPublishReplyIsLostLive(t *testing.T) {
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
	r := startRig(t, rigOptions{script: "scripts/e2e/lib/live-rig.sh", project: "LEGION", model: rigModelStandin, headListener: true,
		listenerEnv: []string{"ENVOY_AGENT_SECRETS_URL=" + broker.url, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + broker.accountFile,
			"ENVOY_PUBLIC_URL=" + edge.URL}})
	upstream, err := url.Parse(r.listenerURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	marker := "NOTICE-ORIGIN-" + randomSuffix(t)
	published := &noticeOriginPublishes{marker: marker, next: http.DefaultTransport}
	proxy.Transport = published
	forward.Store(proxy)

	const issue = "LEGION-1"
	implementer, controller := r.token(issue, claim.RoleImplementer), claim.ControllerToken(r.project)
	r.seed(rigSeed{issue: issue, role: claim.RoleImplementer, phase: phase.Implementing, task: rigSmokeTask})
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.boot()
	worker := r.registered("implementer", implementer)
	controllerSession := r.registered("controller", controller)
	if worker == controllerSession {
		t.Fatal("the implementer and controller registered the same session")
	}
	r.await("the listener to list the registered implementer as its live role holder", 3*time.Minute, func() bool {
		holder, state, err := r.roleHolder(implementer)
		if err != nil {
			t.Fatalf("read the implementer's role holder: %v", err)
		}
		return holder == worker && state == "live"
	})
	held := r.claim(implementer)
	if held.Session != worker || held.SessionFile == "" {
		t.Fatalf("the original implementer has no transcript: %+v", held)
	}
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
	const reports = "notifications.legion.LEGION.reports"
	for _, tc := range []struct {
		name, source string
		bearer       bool
	}{
		{"ordinary bearer", "", true},
		{"unreserved daemon key", "", false},
		{"another session", "legion-daemon:OTHER", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := notify.NewWithTransport(edge.URL, credentials.listener.transport, "")
			if tc.bearer {
				client = notify.New(edge.URL, r.listenerToken)
			}
			key := "origin-control-" + randomSuffix(t)
			topic := notify.RoleTopicPrefix + string(implementer)
			if tc.source != "" {
				body, err := json.Marshal(listenerwire.PublishRequest{
					MessageBody: listenerwire.MessageBody{SourceSession: tc.source, DedupeKey: "legion-outbox:" + key, Message: key, Handoff: new(false)},
					Topic:       topic, Keep: new(true),
				})
				if err != nil {
					t.Fatal(err)
				}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, edge.URL+"/v1/messages/publish", bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				resp, err := (&http.Client{Transport: credentials.listener.transport}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				answer, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != http.StatusForbidden || !bytes.Contains(answer, []byte("legion-daemon:OTHER")) {
					t.Fatalf("the mismatched daemon origin was not refused: status %d, body %s, error %v", resp.StatusCode, answer, err)
				}
				if got := len(rigCards(held.SessionFile, key)); got != 0 {
					t.Fatalf("the refused message reached the implementer %d times", got)
				}
				return
			}
			if _, err := client.PublishKept(t.Context(), topic, key, nil, key); err != nil {
				t.Fatal(err)
			}
			if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool { return len(rigCards(held.SessionFile, key)) == 1 }) {
				t.Fatal("the control never reached the original implementer")
			}
			if got := matchingNoticeReceipts(t, r, reports, key); len(got) != 0 {
				t.Fatalf("a publish outside the proved outbox path obtained daemon receipts: %+v", got)
			}
		})
	}

	pool, records := isolatedOutboxPool(t), record.NewStore()
	noticeTree(t, pool, records, false)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", controllerSession)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: implementer, Project: "legion", Issue: issue, Tree: issue, Role: claim.RoleImplementer,
		State: supervise.StateWorking, Session: worker,
	}); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup,
		notices: credentials.listener.publisher(edge.URL), log: quietLogger(), now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	row := record.CapPrompt{Role: claim.RoleImplementer, Claim: implementer, Body: marker}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, row, clock))
	id := noticeRowID(t, pool)
	key := rowKey(t, pool, id)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if seen, statuses := published.snapshot(); len(seen) != 1 || len(statuses) != 1 || statuses[0] != http.StatusOK || outboxRows(t, pool) != 1 {
		t.Fatalf("the first real publish did not commit then lose its reply: requests=%d listener answers=%v pending=%d", len(seen), statuses, outboxRows(t, pool))
	}
	var keptKey string
	if err := pool.QueryRow(t.Context(), `select first_publish->>'dedupe_key' from outbox where id=$1`, id).Scan(&keptKey); err != nil || keptKey != key {
		t.Fatalf("the outbox lost its first publish before the retry: key %q, error %v, want %q", keptKey, err, key)
	}
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool { return len(rigCards(held.SessionFile, marker)) == 1 }) {
		t.Fatal("the original implementer did not take the first publish")
	}
	var receipts []listenerwire.Envelope
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		receipts = matchingNoticeReceipts(t, r, reports, key)
		return len(receipts) > 0
	}) {
		t.Fatalf("the listener emitted no receipt to %s for %s after the implementer took it", reports, key)
	}
	clock = clock.Add(time.Minute)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	requests, statuses := published.snapshot()
	if len(requests) != 2 || !bytes.Equal(requests[0], requests[1]) || len(statuses) != 2 || statuses[1] != http.StatusOK || outboxRows(t, pool) != 0 {
		t.Fatalf("the retry did not settle under its first request: requests=%d listener answers=%v pending=%d", len(requests), statuses, outboxRows(t, pool))
	}
	if stood := matchingNoticeReceipts(t, r, reports, key); len(stood) != 1 || len(receipts) != 1 || stood[0].Source != "envoy" ||
		stood[0].EventID != receipts[0].EventID || stood[0].Topic != reports || !strings.Contains(stood[0].PayloadSummary, "Session "+worker+" took your message to role "+string(implementer)) {
		t.Fatalf("the listener receipt changed or named another session: before=%+v after=%+v", receipts, stood)
	}
	daemonSession := dispatch.DaemonSession(cfg.Project)
	takes := 0
	for _, n := range r.storedFor(worker) {
		var frame listenerwire.Envelope
		if bytes.Contains(n.data, []byte(marker)) {
			if json.Unmarshal(n.data, &frame) != nil || frame.EventID != receipts[0].SourceEventID || frame.SourceSession != daemonSession || frame.Source != "agent" {
				t.Fatalf("the receipt did not identify the implementer's exact forwarded frame: %+v vs %+v", frame, receipts[0])
			}
			takes++
		}
	}
	cards := rigCards(held.SessionFile, marker)
	if takes != 1 || len(cards) != 1 || !cardFrom(cards[0], daemonSession) || strings.Contains(cards[0], "reply_with:") {
		t.Fatalf("retry left %d stored frames and transcript cards %q, want one original non-reply card from %s", takes, cards, daemonSession)
	}
	const absent = "LEGION-10"
	putOutboxIssue(t, pool, records, record.Issue{
		Key: absent, Tree: "LEGION-9", Project: "LEGION", Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Title: "The architect of this tree has no claim", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
	})
	withoutArchitect := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: marker + "-without-an-architect"}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, absent, withoutArchitect, clock))
	absentKey := rowKey(t, pool, noticeRowID(t, pool))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if accepted, _ := published.snapshot(); len(accepted) != 2 ||
		len(matchingNoticeReceipts(t, r, reports, absentKey)) != 0 {
		t.Fatalf("the notice without an intended architect published or acquired a receipt: key=%s requests=%d", absentKey, len(accepted))
	}
	if n := len(rigCards(r.claim(controller).SessionFile, marker)); n != 0 {
		t.Fatalf("the controller received %d copies of the implementer's notice", n)
	}
	var controllerCopies int
	for _, msg := range r.storedFor(controllerSession) {
		if bytes.Contains(msg.data, []byte(marker)) {
			controllerCopies++
		}
	}
	if controllerCopies != 0 {
		t.Fatalf("the listener stored %d controller copies of the implementer's notice", controllerCopies)
	}
	vacant := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	hookPublisher := notify.New(edge.URL, r.listenerToken)
	hook, _, hookPool := hookRunner(t, hookPublisher)
	hookClock := clock
	hook.now = func() time.Time { return hookClock }
	hookRowMadeAt(t, hook, hookPool, firedHook, hookClock.Add(-time.Minute))
	if err := hook.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rowsOf(t, hookPool, record.OutboxKindHookPrompt) != 1 {
		t.Fatal("the vacant role let the listener take custody of the daemon's hook outbox row")
	}
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		for _, wake := range r.nats.storedOn("notifications.legion.legion.wake") {
			if bytes.Contains(wake.data, []byte(vacant)) {
				return true
			}
		}
		return false
	}) {
		t.Fatal("the vacant role's original wake was not stored")
	}
	hookClock = hookClock.Add(time.Hour + time.Minute)
	if err := hook.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	var fallback string
	if err := hookPool.QueryRow(t.Context(), `select payload::text from outbox
		where issue='LEGION-208' and kind=$1 and payload->'hook_prompts'->>'role'='implementer'`,
		string(record.OutboxKindDispatchMessage)).Scan(&fallback); err != nil || !strings.Contains(fallback, "prompt for that round was not delivered") {
		t.Fatalf("the daemon did not record the vacant role's original undelivered fallback: %v", err)
	}
	if rowsOf(t, hookPool, record.OutboxKindHookPrompt) != 0 {
		t.Fatal("the original expired hook prompt stayed queued after the fallback")
	}
	t.Logf("row %d, retry key %s, broker daemon %s, implementer %s, event %s, receipt %s on %s; 1 holder frame and 0 controller copies",
		id, key, daemonSession, worker, receipts[0].SourceEventID, receipts[0].EventID, reports)
}

func matchingNoticeReceipts(t *testing.T, r *rig, topic, key string) []listenerwire.Envelope {
	t.Helper()
	var receipts []listenerwire.Envelope
	for _, stored := range r.nats.storedOn(topic) {
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(stored.data, &envelope); err != nil {
			t.Fatalf("read %s: %v", topic, err)
		}
		if envelope.SourceDedupeKey == key {
			receipts = append(receipts, envelope)
		}
	}
	return receipts
}

func cardFrom(card, session string) bool {
	for line := range strings.Lines(card) {
		from, ok := strings.CutPrefix(strings.TrimSpace(line), "from: ")
		if !ok {
			continue
		}
		if unquoted, err := strconv.Unquote(from); err == nil {
			from = unquoted
		}
		return from == session || strings.HasPrefix(from, session+" (")
	}
	return false
}

type noticeOriginPublishes struct {
	marker string
	next   http.RoundTripper
	mu     sync.Mutex
	bodies [][]byte
	codes  []int
}

func (p *noticeOriginPublishes) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || request.URL.Path != "/v1/messages/publish" || request.Body == nil {
		return p.next.RoundTrip(request)
	}
	body, err := io.ReadAll(request.Body)
	request.Body.Close()
	if err != nil {
		return nil, err
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	response, err := p.next.RoundTrip(request)
	if err != nil || !bytes.Contains(body, []byte(p.marker)) {
		return response, err
	}
	p.mu.Lock()
	first := len(p.bodies) == 0
	p.bodies, p.codes = append(p.bodies, body), append(p.codes, response.StatusCode)
	p.mu.Unlock()
	if first && response.StatusCode == http.StatusOK {
		response.Body.Close()
		panic(http.ErrAbortHandler)
	}
	return response, nil
}

func (p *noticeOriginPublishes) snapshot() ([][]byte, []int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]byte(nil), p.bodies...), append([]int(nil), p.codes...)
}
