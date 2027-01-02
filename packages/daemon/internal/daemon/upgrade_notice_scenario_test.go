package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAPluginRefreshHeldDuringArchitectFailuresReachesItsRecoveredSession(t *testing.T) {
	t.Parallel()
	r := newArchitectFailureScenario(t)
	architect := r.token(r.root, claim.RoleArchitect)
	worker := r.token(r.root, claim.RoleImplementer)
	issueTopic := notify.RoleTopicPrefix + string(architect)
	controllerTopic := notify.RoleTopicPrefix + string(r.controller)
	const kind = "refresh-held"
	message := kind + " on " + r.root
	inboxes := &upgradeNoticeInboxes{listener: r.listener, received: make(map[string][]listenerPublish)}
	server := httptest.NewServer(inboxes)
	t.Cleanup(server.Close)
	r.cfg.EnvoyURL = server.URL
	r.holdController("ses_upgrade_controller")
	setDispatchStatus(t, r.board.base, r.root, "todo")

	noPluginSource := false
	r.boot(func(o *overrides) { o.pluginRelaunchable = &noPluginSource })
	r.connect(r.launch(architect, 1), "ses_upgrade_original", api.DaemonAPIVersion())
	awaitDispatchStatus(t, r.board.base, r.root, "in_progress")
	if status, body := r.start(claim.RoleImplementer, r.root, ""); status/100 != 2 {
		t.Fatalf("start the implementer for %s: HTTP %d %s", r.root, status, body)
	}
	launch := r.launch(worker, 1)
	oldContract := api.DaemonAPIVersion() - 1
	const workerSession = "ses_upgrade_worker"
	sh, registered := r.connect(launch, workerSession, oldContract)
	machine, ok := r.supervisor.Machine(worker)
	if !ok || machine.TakesTasksByCommand() || registered.ClaimToken != worker || registered.Issue != r.root || registered.Role != claim.RoleImplementer {
		t.Fatalf("worker registration = %+v, want the plugin-driven implementer of %s", registered, r.root)
	}
	sh.send(shimwire.AgentStart{})
	waitArchitectScenario(t, "the negotiated plugin's turn to start", func() bool {
		c := r.stored(worker)
		return c.State == supervise.StateWorking && c.Session == workerSession && c.PluginContract == oldContract
	})
	const nextTask = "Check the deployment configuration."
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/operator/claims/"+string(worker)+"/deliver", api.DeliverRequest{Task: nextTask}, true); status/100 != 2 {
		t.Fatalf("queue the worker's next task: HTTP %d %s", status, body)
	}

	r.listener.mu.Lock()
	delete(r.listener.holders, string(architect))
	r.listener.mu.Unlock()
	pluginSource := true
	beforeHold := r.clock.Now()
	r.restart(func(o *overrides) { o.pluginRelaunchable = &pluginSource })
	var row int64
	var createdAt time.Time
	var original record.Notice
	waitArchitectScenario(t, "the real root's held refresh to reach the outbox", func() bool {
		var payload []byte
		err := r.pool.QueryRow(t.Context(), `select id, created_at, payload from outbox
			where issue = $1 and kind = 'notice' and payload->>'kind' = $2`, r.root, kind).Scan(&row, &createdAt, &payload)
		if err != nil {
			return false
		}
		if err := json.Unmarshal(payload, &original); err != nil {
			t.Fatalf("decode the held notice on %s: %v", r.root, err)
		}
		return true
	})
	wantReason := fmt.Sprintf("The implementer on %s runs plugin contract %d. Its refresh to contract %d waits for the current turn to end.",
		r.root, oldContract, api.DaemonAPIVersion())
	if original.Kind != kind || original.Claim != "" || original.Role != claim.RoleImplementer || original.HeldSince == nil ||
		original.HeldSince.Before(beforeHold) || original.HeldSince.After(r.clock.Now()) || original.Reason != wantReason {
		t.Fatalf("the notice queued on %s = %+v, want the implementer's first hold in its active turn", r.root, original)
	}
	assertHeldWorker := func() {
		t.Helper()
		c := r.stored(worker)
		if c.State != supervise.StateWorking || c.Generation != launch.Generation || c.Session != workerSession || c.PluginContract != oldContract ||
			c.Pending == nil || c.Pending.Task != nextTask || !c.Pending.ConfirmedAt.IsZero() || len(r.runtime.launches(worker)) != 1 {
			t.Fatalf("held worker = %+v, want the original plugin session still working with its next task owed", c)
		}
		for _, call := range r.runtime.CallsOf("Stop") {
			if call.Locator.Claim == worker {
				t.Fatalf("the runtime stopped %s during the held refresh", worker)
			}
		}
	}
	assertHeldWorker()
	waitArchitectScenario(t, "the held notice to be offered while the architect's role is vacant", func() bool {
		for _, p := range r.listener.refusedOn(issueTopic) {
			if p.Message == message {
				return true
			}
		}
		return false
	})
	r.runtime.fail(architect, "architect pane could not start")
	r.exit(architect)

	failures := r.cfg.LaunchFailureLimit + 1
	for failed := 1; failed <= failures; failed++ {
		if len(r.runtime.launches(architect)) <= failed {
			r.retry(architect)
		}
		r.launch(architect, failed+1)
		attempt := r.runtime.launches(architect)[failed]
		if attempt.Failure == "" || attempt.Spec.Issue != r.root || attempt.Spec.Tree != r.root {
			t.Fatalf("architect failure %d = %+v, want a runtime failure on %s", failed, attempt, r.root)
		}
		waitArchitectScenario(t, fmt.Sprintf("the root to stay launchable after failure %d", failed), func() bool {
			c := r.stored(architect)
			return c.State == supervise.StateLaunching && c.Budgets.LaunchFailures >= failed && c.Locator == nil
		})
		var count int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox
			where id = $1 and issue = $2 and kind = 'notice'`, row, r.root).Scan(&count); err != nil || count != 1 {
			t.Fatalf("held notice %d on %s after architect failure %d = %d rows, error %v", row, r.root, failed, count, err)
		}
	}
	var root struct {
		Key    string `json:"key"`
		Status string `json:"status"`
	}
	dispatchCall(t, r.board.base, http.MethodGet, "/api/v1/issues/"+r.root, nil, &root)
	if root.Key != r.root || root.Status != "in_progress" {
		t.Fatalf("Dispatch root after %d failed launches = %+v, want %s still in progress", failures, root, r.root)
	}
	assertHeldWorker()

	r.runtime.fail(architect, "")
	architectMachine, ok := r.supervisor.Machine(architect)
	if !ok {
		t.Fatal("the failed architect lost its supervisor before recovery")
	}
	var replacement architectFailureAttempt
	waitArchitectScenario(t, "the next successful runtime start of the root architect", func() bool {
		for _, attempt := range r.runtime.launches(architect)[1:] {
			if attempt.Failure == "" {
				replacement = attempt
				return true
			}
		}
		if architectMachine.LaunchParkedAt(architectMachine.Published().Generation) {
			r.clock.fireNext()
		}
		return false
	})
	const recoveredSession = "ses_upgrade_recovered"
	recovery := replacement.Spec
	r.connect(recovery, recoveredSession, api.DaemonAPIVersion())
	if c := r.stored(architect); c.Generation != recovery.Generation || c.Session != recoveredSession || !supervise.HoldsCapability(c.State) {
		t.Fatalf("architect after retry = %+v, want the recovered root session in generation %d", c, recovery.Generation)
	}
	isRefresh := func(p listenerPublish) bool { return strings.HasPrefix(p.Message, kind) }
	var accepted []listenerPublish
	waitArchitectScenario(t, "the recovered architect's inbox to receive the held refresh", func() bool {
		accepted = inboxes.of(recoveredSession, isRefresh)
		if len(accepted) > 0 {
			return true
		}
		var nextAt time.Time
		if err := r.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, row).Scan(&nextAt); err == nil {
			r.clock.advanceTo(nextAt)
		}
		return false
	})
	waitArchitectScenario(t, "the settled refresh deliveries to leave the outbox", func() bool {
		var count int
		return r.pool.QueryRow(t.Context(), `select count(*) from outbox
			where issue = $1 and payload->>'kind' = $2`, r.root, kind).Scan(&count) == nil && count == 0
	})
	r.daemon.stop()

	allAccepted, allRefused := r.allNotices()
	for _, p := range append(allAccepted, allRefused...) {
		if p.Topic == controllerTopic && isRefresh(p) {
			t.Fatalf("held refresh reached the controller route: %+v", p)
		}
	}
	for _, line := range loggedLines(t, r.logs.String(), alertline.Message) {
		if line["kind"] == kind {
			t.Fatalf("held refresh published a deployment alert: %+v", line)
		}
	}
	key := fmt.Sprintf("legion-outbox:%d:%d", row, createdAt.UnixMicro())
	accepted = inboxes.of(recoveredSession, isRefresh)
	var delivered, refused []listenerPublish
	for _, p := range allAccepted {
		if isRefresh(p) {
			delivered = append(delivered, p)
		}
	}
	for _, p := range allRefused {
		if isRefresh(p) {
			refused = append(refused, p)
		}
	}
	if len(accepted) != 1 || len(delivered) != 1 || delivered[0] != accepted[0] || accepted[0].Topic != issueTopic ||
		accepted[0].Message != message || accepted[0].DedupeKey != record.AfterRefusals(key, len(refused)) {
		t.Fatalf("held refresh deliveries = %+v, recovered inbox = %+v, want one notice on %s with the retained key %s after %d refusals",
			delivered, accepted, issueTopic, key, len(refused))
	}
	for i, p := range refused {
		if p.Topic != issueTopic || p.Message != message || p.Payload != accepted[0].Payload || p.DedupeKey != record.AfterRefusals(key, i) {
			t.Fatalf("refused refresh %d = %+v, want the recovered notice's issue route and payload under its earlier key", i, p)
		}
	}
	var notice record.Notice
	if err := json.Unmarshal([]byte(accepted[0].Payload), &notice); err != nil || notice.Kind != original.Kind || notice.Claim != original.Claim ||
		notice.Role != original.Role || notice.HeldSince == nil || !notice.HeldSince.Equal(*original.HeldSince) || notice.Reason != original.Reason {
		t.Fatalf("recovered held-refresh payload = %s, error %v, want the original notice %s from %s", accepted[0].Payload, err, key, r.root)
	}
}

type upgradeNoticeInboxes struct {
	listener *noticeListener
	mu       sync.Mutex
	received map[string][]listenerPublish
}

func (i *upgradeNoticeInboxes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		i.listener.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	response := httptest.NewRecorder()
	i.listener.ServeHTTP(response, r)
	var recipient struct {
		Holder string `json:"holder"`
	}
	var publish listenerPublish
	if response.Code == http.StatusOK && json.Unmarshal(response.Body.Bytes(), &recipient) == nil &&
		recipient.Holder != "" && json.Unmarshal(body, &publish) == nil {
		i.mu.Lock()
		i.received[recipient.Holder] = append(i.received[recipient.Holder], publish)
		i.mu.Unlock()
	}
	for name, values := range response.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(response.Code)
	_, _ = response.Body.WriteTo(w)
}

func (i *upgradeNoticeInboxes) of(session string, matches func(listenerPublish) bool) []listenerPublish {
	i.mu.Lock()
	defer i.mu.Unlock()
	var result []listenerPublish
	for _, p := range i.received[session] {
		if matches(p) {
			result = append(result, p)
		}
	}
	return result
}
