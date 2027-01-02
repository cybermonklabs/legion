//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestIncompleteAnswerConfigPreservesStoppedDelivery(t *testing.T) {
	var calls atomic.Int64
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(model.Close)
	logs := t.TempDir()
	natsURL := startSessionsNATS(t, logs)
	listener := startSessionsListener(t, logs, natsURL)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: []string{
		"ENVOY_URL=" + listener, "DISPATCH_TEST_EMBEDDER_OFF=1",
	}})
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.EnvoyURL, cfg.NatsURLs = listener, []string{natsURL}
	})
	observeHTTP := func(base string, observe func(*http.Response) error) string {
		target, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ModifyResponse = observe
		server := httptest.NewServer(proxy)
		t.Cleanup(server.Close)
		return server.URL
	}
	var heartbeats, replyAttempts atomic.Int64
	r.cfg.EnvoyURL = observeHTTP(listener, func(response *http.Response) error {
		request := response.Request
		if request.Method == http.MethodPut && request.URL.Path == "/v1/legion/projects/"+string(r.project) &&
			response.StatusCode == http.StatusOK {
			heartbeats.Add(1)
		}
		return nil
	})
	r.cfg.DispatchURL = observeHTTP(r.cfg.DispatchURL, func(response *http.Response) error {
		request := response.Request
		path := request.URL.Path
		if request.Method == http.MethodPost && (strings.HasSuffix(path, "/reply") ||
			strings.HasSuffix(path, "/replies") || strings.HasSuffix(path, "/comments")) {
			replyAttempts.Add(1)
		}
		return nil
	})
	callDispatch := func(method, path string, body, out any) {
		dispatchCallAs(t, scratch.base, method, path, body, out, asPerson)
	}
	callDispatch(http.MethodPost, "/api/v1/projects", map[string]string{
		"key": r.cfg.Project, "name": "Answers configuration proof", "default_assignee": "smoke",
	}, nil)
	var created struct{ Key string }
	callDispatch(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "A stopped agent receives its previous delivery outcome",
	}, &created)
	if created.Key == "" {
		t.Fatal("the fixture issue has no key")
	}
	root := r.root(created.Key, phase.Done)
	root.Status, root.DispatchStatus = "done", "done"
	parked := r.stopped(root.Key, claim.RoleArchitect)
	r.seed(root, parked)
	const other = "ses_a13_other"
	request := func(method, route string, body any) (int, []byte) {
		return dispatchAnswerWith(t, listener, method, route, body, func(*http.Request) {})
	}
	for _, sid := range []string{parked.Session, other} {
		status, body := request(http.MethodPost, "/v1/interests/subscribe", map[string]any{
			"session_id": sid, "dir": logs, "title": "A13 " + sid, "self_subscribed": true,
			"topics": []string{"notifications.agent." + sid}, "delivery": map[string]bool{"consumer": true},
			"capabilities": []string{"steer"},
		})
		if status != http.StatusOK {
			t.Fatalf("register %s: %d %s", sid, status, body)
		}
		status, body = request(http.MethodDelete, "/v1/sessions/"+sid, nil)
		if status != http.StatusOK {
			t.Fatalf("stop %s: %d %s", sid, status, body)
		}
	}
	conn, err := nats.Connect(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stored := func(event string, after uint64) string {
		info, err := js.StreamInfo("ENVOY_NOTIFICATIONS", nats.Context(t.Context()))
		if err != nil || info.State.LastSeq <= after || event == "" {
			t.Fatalf("nothing to read for event %q after stream sequence %d: %v", event, after, err)
		}
		var subjects []string
		for seq := after + 1; seq <= info.State.LastSeq; seq++ {
			msg, err := js.GetMsg("ENVOY_NOTIFICATIONS", seq, nats.Context(t.Context()))
			if err != nil {
				t.Fatalf("read notification sequence %d: %v", seq, err)
			}
			var item listenerwire.Envelope
			if json.Unmarshal(msg.Data, &item) == nil && item.EventID == event {
				subjects = append(subjects, msg.Subject)
			}
		}
		if len(subjects) != 1 {
			t.Fatalf("event %s is stored on %v, want one retained copy", event, subjects)
		}
		return subjects[0]
	}
	position := func() uint64 {
		info, err := js.StreamInfo("ENVOY_NOTIFICATIONS", nats.Context(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		return info.State.LastSeq
	}
	type sendDelivery struct{ Recipient, State, RecipientState, Subject string }
	send := func(sid, key string) sendDelivery {
		before := position()
		status, body := request(http.MethodPost, "/v1/messages/send", map[string]string{
			"target_session": sid, "source": "agent", "source_session": "ses_a13_sender",
			"message": "What did we record?", "idempotency_key": key,
		})
		var reply listenerwire.SendResponse
		if status != http.StatusOK || json.Unmarshal(body, &reply) != nil || reply.Recipient != sid || reply.State != "stopped" {
			t.Fatalf("send to stopped %s: %d %s", sid, status, body)
		}
		return sendDelivery{reply.Recipient, reply.State, fmt.Sprint(reply.RecipientState), stored(reply.EventID, before)}
	}
	type keptDelivery struct{ Reason, Holder, Subject string }
	type deliveries struct {
		Send    sendDelivery
		Role    keptDelivery
		Mention rigDelivery
	}
	publish := func(token claim.Token, key string) keptDelivery {
		before := position()
		status, body := request(http.MethodPost, "/v1/messages/publish", map[string]any{
			"topic": "notifications.role." + string(token), "source": "agent", "source_session": "ses_a13_sender",
			"message": "What did we decide?", "keep": true, "idempotency_key": key + "-role",
		})
		var kept struct {
			EventID string `json:"event_id"`
			Reason  string `json:"kept_reason"`
			Holder  string `json:"holder"`
			Kept    bool   `json:"kept"`
		}
		if status != http.StatusAccepted || json.Unmarshal(body, &kept) != nil || !kept.Kept || kept.Reason != "unclaimed" || kept.Holder != "" {
			t.Fatalf("publish to a role with no holder: %d %s", status, body)
		}
		return keptDelivery{kept.Reason, kept.Holder, stored(kept.EventID, before)}
	}
	mention := func(session, key string) rigDelivery {
		target := "session:" + session
		var comment struct{ ID string }
		callDispatch(http.MethodPost, "/api/v1/issues/"+root.Key+"/comments", map[string]any{
			"body": "What did the architect find? " + key, "mentions": []map[string]string{{"target": target}}, "delivery": "steer",
		}, &comment)
		if comment.ID == "" {
			t.Fatal("Dispatch stored no comment")
		}
		return testwait.Until(t, "Dispatch to persist the mention's delivery outcome", func() (rigDelivery, bool) {
			var read struct {
				Comment struct{ Deliveries []rigDelivery }
			}
			callDispatch(http.MethodGet, "/api/v1/comments/"+comment.ID, nil, &read)
			for _, delivery := range read.Comment.Deliveries {
				if delivery.Target == target && delivery.Attempt > 0 && delivery.State != "" && delivery.State != "pending" {
					return delivery, true
				}
			}
			return rigDelivery{}, false
		})
	}

	var baseline deliveries
	for _, mode := range []string{"absent", "missing-model", "missing-store"} {
		settings := answerOffFixtureConfig(t, model.URL, mode)
		r.cfg.Answers, r.cfg.Warnings = settings.Answers, settings.Warnings
		r.cfg.Runtime.Kubernetes.SessionStore = settings.Runtime.Kubernetes.SessionStore
		if mode != "absent" {
			r.d.stop()
			rebindHeldPorts(t, &r.cfg)
		}
		priorHeartbeat := heartbeats.Load()
		r.boot()
		sessionsAwait(t, "the daemon to publish the parked agent without answering", 5*time.Second, func() bool {
			if heartbeats.Load() <= priorHeartbeat {
				return false
			}
			var entry struct {
				SessionID       string `json:"session_id"`
				Live, Answering *bool
			}
			status, body := request(http.MethodGet, "/v1/legion/agents/sessions/"+parked.Session, nil)
			return status == http.StatusOK && json.Unmarshal(body, &entry) == nil && entry.SessionID == parked.Session &&
				entry.Live != nil && !*entry.Live && entry.Answering != nil && !*entry.Answering
		})
		got := deliveries{
			Send:    send(parked.Session, mode+"-send"),
			Role:    publish(parked.Token, mode),
			Mention: mention(parked.Session, mode),
		}
		if mode == "absent" {
			baseline = got
		} else {
			if got != baseline {
				t.Fatalf("%s changed deliveries: got %+v, baseline %+v", mode, got, baseline)
			}
			for _, control := range []struct {
				name  string
				wrong deliveries
			}{
				{"Send", deliveries{send(other, mode+"-wrong-send"), got.Role, got.Mention}},
				{"kept role publish", deliveries{got.Send, publish(r.token(root.Key, claim.RoleTester), mode+"-wrong-role"), got.Mention}},
				{"mention", deliveries{got.Send, got.Role, mention(other, mode+"-wrong-mention")}},
			} {
				if control.wrong == baseline {
					t.Fatalf("the %s comparison accepted a changed %s route", mode, control.name)
				}
			}
		}
		var comments []dispatch.Comment
		callDispatch(http.MethodGet, "/api/v1/issues/"+root.Key+"/comments", nil, &comments)
		answers := 0
		for _, comment := range comments {
			if comment.Author.ID == parked.Session {
				answers++
			}
		}
		if rows, writes := r.count(`select count(*) from answer_questions where issue=$1`, root.Key), replyAttempts.Load(); rows != 0 || writes != 0 || !noStoppedAnswer(answers, calls.Load()) {
			t.Fatalf("%s started stopped answering: questions=%d reply attempts=%d replies=%d model calls=%d", mode, rows, writes, answers, calls.Load())
		}
		t.Logf("%s: stored Send %s, kept publish %s, mention delivery %+v, zero model calls", mode, got.Send.Subject, got.Role.Subject, got.Mention)
	}
}

func noStoppedAnswer(replies int, calls int64) bool {
	return replies == 0 && calls == 0
}

func answerOffFixtureConfig(t *testing.T, modelURL, mode string) config.Config {
	t.Helper()
	const routes = `providers:
  anthropic:
    baseUrl: %s
    api: anthropic-messages
    models: [{id: a13-model, name: A13}]
`
	var extra, warning string
	switch mode {
	case "absent":
	case "missing-model":
		extra = "answers:\n  conversation_store: {dsn_file: ./conversations-dsn}\n"
		warning = "names no model provider"
	case "missing-store":
		extra = "answers:\n  routes_file: ./models.yml\n  providers: {anthropic: {base_url: " + modelURL + ", api_key_file: ./model-token}}\n" +
			"  prices: {anthropic/a13-model: {input: 1, output: 1, cache_read: 1, cache_write: 1}}\n"
		warning = "answers.conversation_store.dsn_file"
	default:
		t.Fatalf("unknown answer config mode %s", mode)
	}
	path := legiontest.KubernetesCheckConfig(t, extra)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "models.yml"), []byte(fmt.Sprintf(routes, modelURL)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "model-token"), []byte("fixture-model\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Answers != nil || (warning != "" && !strings.Contains(strings.Join(cfg.Warnings, "\n"), warning)) {
		t.Fatalf("%s did not leave the answer loop off for the named reason: %v", mode, cfg.Warnings)
	}
	return cfg
}
