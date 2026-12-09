package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
)

// The limits the listener reads a request body to: the one every /v1 route reads to (apiBodyLimit),
// and each webhook route's own (webhook's githubMaxBody and slackMaxBody).
const (
	v1BodyLimit     = 4 << 20
	githubBodyLimit = 25 << 20
	slackBodyLimit  = 1 << 20
)

// bodyLimitRig is a listener's /v1 routes and its webhook routes, every webhook configured, over the
// stores of one NATS account, each built as main builds it (registerV1Routes, webhookRoutes,
// openWebhooks). logs is what the /v1 routes log.
type bodyLimitRig struct {
	client         *bus.Client
	consumerClient *bus.Client
	observer       *kvEffectObserver
	registry       *store.Registry
	ciStore        *cistore.Store
	sessions       *session.SessionRegistry
	slackClock     *clocktest.Fake
	v1             *http.ServeMux
	webhooks       http.Handler
	webhookPaths   []string
	logs           *cmdtest.LockedBuffer
	requestID      int
}

// roleWatch exposes the watcher's existing read timers to forcing overlays without changing
// their intervals or the clocks of the normal body-limit fixture.
func newBodyLimitRig(t *testing.T, roleWatch ...kvwatch.Option) *bodyLimitRig {
	t.Helper()
	observer := newKVEffectObserver(t, testnats.URL(t), bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.CIStateBucket)
	client := setupPublishTestClient(t)
	var consumerClient *bus.Client
	consumers := setupSessionConsumersWithOptions(t, client, bus.WithStartCheck(func(client *bus.Client) error {
		consumerClient = client
		return nil
	}))
	observer.addPublisher(t, "stores and webhook publishers", client)
	observer.addPublisher(t, "session consumers", consumerClient)
	registry, sessions := openRouteTestRegistries(t, client, store.WithRoleClaimWatch(roleWatch...))
	ctx := testwait.Context(t)
	legionAgents, err := legionagents.Open(ctx, client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	ciStore, err := cistore.Open(ctx, client.Conn, logging.New("test"), cistore.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ciStore.StopWatch)
	logs := &cmdtest.LockedBuffer{}
	v1 := http.NewServeMux()
	fake := clocktest.New(time.Unix(1_700_000_000, 0))
	consumers.clock = fake
	registerV1Routes(v1, withPublishRoute(t, &listenerDeps{
		client:       client,
		registry:     registry,
		sessions:     sessions,
		legionAgents: newLegionAgentRegistry(legionAgents),
		consumers:    consumers,
		clock:        fake,
	}), "test-machine", logging.NewWithWriter("test", logs))
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion"},
		Slack:      &webhook.SlackWebhook{Secret: webhookSecret},
		BodyBudget: webhook.DefaultBodyBudget,
	}, nil, webhook.WithSlackClock(fake))
	gate := newStartingGate("webhook", logging.New("test"))
	openWebhooks(gate, hooks, client, ciStore)
	var webhookPaths []string
	for _, hook := range hooks {
		webhookPaths = append(webhookPaths, hook.path)
	}
	return &bodyLimitRig{client: client, consumerClient: consumerClient, observer: observer, registry: registry, ciStore: ciStore, sessions: sessions, slackClock: fake, v1: v1, webhooks: gate, webhookPaths: webhookPaths, logs: logs}
}

func (rig *bodyLimitRig) next(prefix string) string {
	rig.requestID++
	return fmt.Sprintf("%s-%d", prefix, rig.requestID)
}

// register writes a live session entry for id, as a registration would.
func (rig *bodyLimitRig) register(t *testing.T, id string) {
	t.Helper()
	if err := rig.sessions.PutWithin(testwait.Context(t), id, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + id, Title: id}); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
}

// serve answers request as the listener does: a webhook path on the webhook routes, any other on
// the /v1 routes.
func (rig *bodyLimitRig) serve(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	request = request.WithContext(testwait.Context(t))
	handler := http.Handler(rig.v1)
	if slices.Contains(rig.webhookPaths, request.URL.Path) {
		handler = rig.webhooks
	}
	testwait.Returns(t, request.Method+" "+request.URL.Path+" to answer", func() {
		handler.ServeHTTP(recorder, request)
	})
	return recorder
}

// v1Request is a request to a /v1 route, as a client sends it.
func v1Request(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

// marshalled is value as JSON.
func marshalled(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return string(encoded)
}

// bodyLimitRow is one route that reads a request body. build returns the route's request with a
// body of exactly size bytes that the route serves today, naming a session, role, event or
// delivery no earlier request named, and does first whatever the request needs, such as the
// registration an unsubscribe removes. real returns the largest real request a caller sends the
// route, as its comment measures it.
type bodyLimitRow struct {
	name, path         string
	limit              int
	registerSendTarget bool
	// webhook is set for a webhook route, which answers an error as text, where a /v1 route
	// answers {"error": …}.
	webhook bool
	// record names the line the route writes for each request (requestRecord), when it writes one.
	record string
	build  func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest
	real   func(t *testing.T, rig *bodyLimitRig) bodyLimitRequest
}

// bodyLimitRequest keeps the request's identity when its bytes are built, before serve consumes
// its body. No witness is inferred from unrelated stream progress or a watcher marker.
type bodyLimitRequest struct {
	*http.Request
	effect bodyLimitEffect
}

type bodyLimitEffect struct {
	sessionID, role, title, dir                               string
	topics                                                    []string
	topic, source, message, payload, sourceEventID, dedupeKey string
}

// Every listener route that reads a request body reads it to a limit, set above the largest real
// request of that route, and answers a body past it 413 with an error that names the limit, in bytes
// and in MiB, having done nothing else: no store write, no publish, no consumer. A body at the limit,
// and the largest real request, are served as any request under the limit is. The /v1 routes share
// one limit, 4 MiB: the largest real request is a send or a publish whose message and payload each
// come near NATS's 1 MiB max payload, about 2 MiB, since the envelope carries the payload and only
// a one-line summary of the message. Each webhook route has its own. The rows are every route that
// reads a body: /v1/messages/send and publish, /v1/interests/subscribe and unsubscribe,
// /v1/roles/set, the two Legion agent PUTs, and the GitHub and Slack webhooks. The
// listener's other routes read no body. A /v1 body is read to the limit whole, past its first JSON
// value too: a small send followed by more than the limit of spaces is refused as a body past it.
// A body past the limit is refused whatever it holds: one that is not JSON, sent with its
// Content-Length and without one (chunked), is answered 413 as well, and not 400.
func TestARequestBodyOverTheLimitIsRefused(t *testing.T) {
	t.Parallel()
	const unpadded = 0
	// One immutable source for both the padding and the malformed bodies.
	padding := strings.Repeat("x", githubBodyLimit+1)
	padded := func(t *testing.T, object string, size int) string {
		t.Helper()
		if size == unpadded { // notJSON needs the request metadata, not a padded body
			return object
		}
		open, closed := strings.CutSuffix(object, "}")
		fill := size - len(open) - len(`,"pad":""}`)
		if !closed || fill < 0 || fill > len(padding) {
			t.Fatalf("cannot pad %.200s to %d bytes", object, size)
		}
		return open + `,"pad":"` + padding[:fill] + `"}`
	}
	const (
		sendTarget     = "ses_body_limit_send_target"
		realSubscriber = "ses_body_limit_real_subscriber"
		teamTopic      = "notifications.team.body-limit"
		started        = "2026-11-16T03:15:00Z"
	)

	// The largest registration the live listener held on 2026-11-16, read from GET /v1/sessions and
	// GET /v1/interests/ there: 802 topics, their list 34,611 bytes of JSON, none longer than 90
	// bytes. No session's title was longer than 66 bytes, no directory longer than 86, and no
	// capability list longer than the three delivery modes.
	realTopics := make([]string, 802)
	for i := range realTopics {
		realTopics[i] = fmt.Sprintf("notifications.team.real-registration-%04d", i)
	}
	realTitle := strings.Repeat("t", 66)
	realDir := "/" + strings.Repeat("d", 85)
	registration := func(t *testing.T, id string, topics []string, title, dir string) string {
		return marshalled(t, map[string]any{
			"session_id":         id,
			"dir":                dir,
			"title":              title,
			"topics":             topics,
			"port":               0,
			"capabilities":       []string{"aside", "btw", "steer"},
			"self_subscribed":    true,
			"delivery":           map[string]any{"consumer": true, "epoch": "epoch-" + id},
			"client_instance_id": id + "-instance",
			"host":               "body-limit-host",
			"plugin":             "@legion/pi-envoy",
			"plugin_version":     "0.0.0",
		})
	}
	// Both routes use the same registration bytes, but each writes them to its
	// own account. The unsubscribe case can run without the subscribe subtest.
	realRegistration := registration(t, realSubscriber, realTopics, realTitle, realDir)
	subscribed := func(t *testing.T, rig *bodyLimitRig, id, body string) {
		t.Helper()
		if answer := rig.serve(t, v1Request(http.MethodPost, "/v1/interests/subscribe", body)); answer.Code != http.StatusOK {
			t.Fatalf("register %s: status %d, body %.300s", id, answer.Code, answer.Body.String())
		}
	}
	// A message and a payload of 1,000,000 bytes each: the envelope holds the payload whole and
	// fits the 1 MiB max payload, so the body, about 2 MB, is served.
	realMessage := map[string]any{"source": "agent", "message": strings.Repeat("m", 1_000_000), "payload": strings.Repeat("p", 1_000_000)}
	// The largest Legion agent entry the registry takes: a 128-byte session id and a 1,024-byte
	// title (legionagents' maxSessionIDBytes and maxTitleBytes).
	largestEntry := func(id string) string {
		return marshalled(t, map[string]string{
			"session_id": id, "legion_project": "infra", "issue": "INFRA-3589", "role": "tester",
			"role_token": "legion-infra-infra-3589-tester", "title": strings.Repeat("T", 1024),
			"harness": "omp", "started_at": started,
		})
	}
	longID := func(id string) string {
		return id + strings.Repeat("x", 128-len(id))
	}
	comment := func(id string) string {
		return `{"action":"created","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},` +
			`"issue":{"number":7,"title":"t","html_url":"https://github.com/acme/widgets/issues/7"},` +
			`"comment":{"id":` + id + `,"body":"no mention here","html_url":"https://github.com/acme/widgets/issues/7#issuecomment-` + id + `","user":{"login":"someone","type":"User"}},` +
			`"sender":{"login":"someone","type":"User"}}`
	}
	slackEvent := func(eventID, text string) string {
		return `{"type":"event_callback","event_id":"` + eventID + `","team_id":"T01234567",` +
			`"event":{"type":"message","channel":"C01234567","user":"U01234567","text":"` + text + `",` +
			`"blocks":[{"type":"rich_text","block_id":"b","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"` + text + `"}]}]}],` +
			`"ts":"1700000000.000100"}}`
	}

	rows := []bodyLimitRow{
		{
			name: "send", path: "/v1/messages/send", limit: v1BodyLimit, record: "listener send",
			registerSendTarget: true,
			build: func(t *testing.T, _ *bodyLimitRig, size int) bodyLimitRequest {
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/messages/send", padded(t, marshalled(t, map[string]any{
					"target_session": sendTarget, "source": "agent", "message": "a send of its size",
				}), size)), bodyLimitEffect{topic: contracts.LegacyAgentSubject(sendTarget), source: "agent", message: "a send of its size"}}
			},
			real: func(t *testing.T, _ *bodyLimitRig) bodyLimitRequest {
				body := maps.Clone(realMessage)
				body["target_session"] = sendTarget
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/messages/send", marshalled(t, body)),
					bodyLimitEffect{topic: contracts.LegacyAgentSubject(sendTarget), source: "agent", payload: body["payload"].(string)}}
			},
		},
		{
			name: "publish", path: "/v1/messages/publish", limit: v1BodyLimit, record: "listener publish",
			build: func(t *testing.T, _ *bodyLimitRig, size int) bodyLimitRequest {
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/messages/publish", padded(t, marshalled(t, map[string]any{
					"topic": teamTopic, "source": "agent", "message": "a publish of its size",
				}), size)), bodyLimitEffect{topic: teamTopic, source: "agent", message: "a publish of its size"}}
			},
			real: func(t *testing.T, _ *bodyLimitRig) bodyLimitRequest {
				body := maps.Clone(realMessage)
				body["topic"] = teamTopic
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/messages/publish", marshalled(t, body)),
					bodyLimitEffect{topic: teamTopic, source: "agent", payload: body["payload"].(string)}}
			},
		},
		{
			name: "subscribe", path: "/v1/interests/subscribe", limit: v1BodyLimit,
			build: func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest {
				id := rig.next("ses_body_limit_subscribe")
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/interests/subscribe", padded(t, registration(t, id, []string{teamTopic}, "Body limit", "/test/"+id), size)),
					bodyLimitEffect{sessionID: id, topics: []string{teamTopic}, title: "Body limit", dir: "/test/" + id}}
			},
			real: func(t *testing.T, _ *bodyLimitRig) bodyLimitRequest {
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/interests/subscribe", realRegistration),
					bodyLimitEffect{sessionID: realSubscriber, topics: realTopics, title: realTitle, dir: realDir}}
			},
		},
		{
			name: "unsubscribe", path: "/v1/interests/unsubscribe", limit: v1BodyLimit,
			build: func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest {
				id := rig.next("ses_body_limit_unsubscribe")
				subscribed(t, rig, id, registration(t, id, []string{teamTopic}, "Body limit", "/test/"+id))
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/interests/unsubscribe", padded(t, marshalled(t, map[string]any{
					"session_id": id, "topics": []string{teamTopic}, "client_instance_id": id + "-instance",
				}), size)), bodyLimitEffect{sessionID: id, topics: []string{teamTopic}}}
			},
			// An unsubscribe of every topic of the largest registration.
			real: func(t *testing.T, rig *bodyLimitRig) bodyLimitRequest {
				subscribed(t, rig, realSubscriber, realRegistration)
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/interests/unsubscribe", marshalled(t, map[string]any{
					"session_id": realSubscriber, "topics": realTopics, "client_instance_id": realSubscriber + "-instance",
				})), bodyLimitEffect{sessionID: realSubscriber, topics: realTopics}}
			},
		},
		{
			name: "role claim", path: "/v1/roles/set", limit: v1BodyLimit,
			build: func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest {
				id := rig.next("ses_body_limit_claimant")
				rig.register(t, id)
				role := rig.next("body-limit-role")
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/roles/set", padded(t, marshalled(t, map[string]any{
					"session_id": id, "role": role,
				}), size)), bodyLimitEffect{sessionID: id, role: role}}
			},
			// A soft claim naming every field envoy-client's setRole sends, its ids as long as a
			// session id is.
			real: func(t *testing.T, rig *bodyLimitRig) bodyLimitRequest {
				id := longID(rig.next("ses_body_limit_real_claimant"))[:36]
				rig.register(t, id)
				role := fmt.Sprintf("legion-infra-infra-%d-implementer", 3589+rig.requestID)
				return bodyLimitRequest{v1Request(http.MethodPost, "/v1/roles/set", marshalled(t, map[string]any{
					"session_id": id, "role": role, "soft": true,
					"previous_session_id": strings.Repeat("p", 36), "client_instance_id": strings.Repeat("c", 36),
				})), bodyLimitEffect{sessionID: id, role: role}}
			},
		},
		{
			name: "legion agent batch", path: "/v1/legion/agents", limit: v1BodyLimit,
			build: func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest {
				id := rig.next("ses-body-limit-batch")
				return bodyLimitRequest{v1Request(http.MethodPut, "/v1/legion/agents", padded(t, `{"entries":[`+legionEntry(id, "INFRA-3589", "tester", started)+`]}`, size)),
					bodyLimitEffect{sessionID: id, role: "tester"}}
			},
			// The largest batch the registry takes: legionagents.MaxBatch entries, each the largest
			// entry.
			real: func(t *testing.T, rig *bodyLimitRig) bodyLimitRequest {
				entries := make([]string, legionagents.MaxBatch)
				var firstID string
				for i := range entries {
					id := longID(rig.next("ses-body-limit-real-batch"))
					if i == 0 {
						firstID = id
					}
					entries[i] = largestEntry(id)
				}
				return bodyLimitRequest{v1Request(http.MethodPut, "/v1/legion/agents", `{"entries":[`+strings.Join(entries, ",")+`]}`),
					bodyLimitEffect{sessionID: firstID, role: "tester"}}
			},
		},
		{
			name: "legion agent entry", path: "/v1/legion/agents/sessions/", limit: v1BodyLimit,
			build: func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest {
				id := rig.next("ses-body-limit-entry")
				return bodyLimitRequest{v1Request(http.MethodPut, "/v1/legion/agents/sessions/"+id, padded(t, legionEntry(id, "INFRA-3589", "tester", started), size)),
					bodyLimitEffect{sessionID: id, role: "tester"}}
			},
			real: func(t *testing.T, rig *bodyLimitRig) bodyLimitRequest {
				id := longID(rig.next("ses-body-limit-real-entry"))
				return bodyLimitRequest{v1Request(http.MethodPut, "/v1/legion/agents/sessions/"+id, largestEntry(id)),
					bodyLimitEffect{sessionID: id, role: "tester"}}
			},
		},
		{
			name: "github webhook", path: "/webhook/github", limit: githubBodyLimit, webhook: true,
			build: func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest {
				id := strconv.Itoa(1000 + rig.requestID)
				delivery := rig.next("delivery-body-limit")
				return bodyLimitRequest{githubDelivery("issue_comment", delivery, padded(t, comment(id), size)),
					bodyLimitEffect{topic: "notifications.github.acme.widgets.issue.7.comment", source: "github", sourceEventID: delivery, dedupeKey: "github." + delivery}}
			},
			// GitHub delivers a payload of up to 25 MB ("Payload cap",
			// docs.github.com/en/webhooks/webhook-events-and-payloads).
			real: func(t *testing.T, rig *bodyLimitRig) bodyLimitRequest {
				id := strconv.Itoa(1000 + rig.requestID)
				delivery := rig.next("delivery-body-limit-real")
				return bodyLimitRequest{githubDelivery("issue_comment", delivery, padded(t, comment(id), 25_000_000)),
					bodyLimitEffect{topic: "notifications.github.acme.widgets.issue.7.comment", source: "github", sourceEventID: delivery, dedupeKey: "github." + delivery}}
			},
		},
		{
			name: "slack webhook", path: "/webhook/slack", limit: slackBodyLimit, webhook: true,
			build: func(t *testing.T, rig *bodyLimitRig, size int) bodyLimitRequest {
				id := rig.next("Ev_body_limit")
				return bodyLimitRequest{slackDelivery(rig.slackClock.Now(), padded(t, slackEvent(id, "a message of its size"), size)),
					bodyLimitEffect{topic: "notifications.slack.T01234567.C01234567.message", source: "slack", sourceEventID: id, dedupeKey: "slack." + id}}
			},
			// A message at the 40,000 characters Slack cuts a message's text to ("Truncating
			// content", docs.slack.dev/reference/methods/chat.postMessage), each a six-byte \u
			// escape, in its text and again in its blocks.
			real: func(t *testing.T, rig *bodyLimitRig) bodyLimitRequest {
				id := rig.next("Ev_body_limit_real")
				return bodyLimitRequest{slackDelivery(rig.slackClock.Now(), slackEvent(id, strings.Repeat(`\u00e9`, 40_000))),
					bodyLimitEffect{topic: "notifications.slack.T01234567.C01234567.message", source: "slack", sourceEventID: id, dedupeKey: "slack." + id}}
			},
		},
	}

	// refused serves request, whose body is one byte past row's limit, and requires the route to
	// answer 413 naming the limit, having written, published and logged nothing else.
	refused := func(t *testing.T, rig *bodyLimitRig, row bodyLimitRow, request *http.Request) {
		t.Helper()
		logged := rig.logs.Len()
		var answer *httptest.ResponseRecorder
		effects := rig.observer.window(t, func() {
			answer = rig.serve(t, request)
		})
		if answer == nil {
			effects.requireKnown(t)
		}
		body := answer.Body.String()
		if answer.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s with a body of %d bytes: status %d, body %.300s; want 413", row.path, row.limit+1, answer.Code, body)
		}
		refusal := body
		if !row.webhook {
			var answered listenerwire.APIError
			if err := json.Unmarshal(answer.Body.Bytes(), &answered); err != nil {
				t.Fatalf("%s: the refusal %.300s is not the route's JSON error: %v", row.path, body, err)
			}
			refusal = answered.Error
		}
		if names := fmt.Sprintf("%d bytes (%d MiB)", row.limit, row.limit>>20); !strings.Contains(refusal, names) {
			t.Fatalf("%s: the refusal reads %q, want it to name the limit, %s", row.path, refusal, names)
		}
		effects.requireNoApplicationEffects(t)
		if row.record != "" {
			wantRecord(t, rig.logs.String()[logged:], row.record, map[string]any{
				"outcome": "too_large", "status": float64(http.StatusRequestEntityTooLarge),
			})
		}
		t.Logf("%s refused %d bytes: 413 %s", row.path, row.limit+1, strings.TrimSpace(refusal))
	}
	// notJSON is row's request one byte past its limit, with its method, path and headers, and a
	// body of that size that is not JSON: it starts with x. chunked sends it with no
	// Content-Length, so the route learns the body's size only by reading it.
	notJSON := func(t *testing.T, rig *bodyLimitRig, row bodyLimitRow, chunked bool) *http.Request {
		t.Helper()
		request := row.build(t, rig, unpadded).Request
		body := padding[:row.limit+1]
		request.Body = io.NopCloser(strings.NewReader(body))
		request.ContentLength = int64(len(body))
		if chunked {
			request.ContentLength = -1
			request.TransferEncoding = []string{"chunked"}
		}
		return request
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newBodyLimitRig(t)
			if row.registerSendTarget {
				rig.register(t, sendTarget)
			}
			// The five cases share setup, not concurrent writes. Each observation
			// starts only after its request builder has completed every setup write.
			t.Run("one byte over the limit", func(t *testing.T) {
				refused(t, rig, row, row.build(t, rig, row.limit+1).Request)
			})
			t.Run("one byte over the limit, not JSON, with its Content-Length", func(t *testing.T) {
				refused(t, rig, row, notJSON(t, rig, row, false))
			})
			t.Run("one byte over the limit, not JSON, chunked", func(t *testing.T) {
				refused(t, rig, row, notJSON(t, rig, row, true))
			})
			t.Run("at the limit", func(t *testing.T) {
				wantServed(t, rig, row, row.build(t, rig, row.limit))
			})
			t.Run("the largest real request", func(t *testing.T) {
				wantServed(t, rig, row, row.real(t, rig))
			})
		})
	}

	t.Run("send: a small value followed by more than the limit", func(t *testing.T) {
		t.Parallel()
		rig := newBodyLimitRig(t)
		rig.register(t, sendTarget)
		small := marshalled(t, map[string]any{"target_session": sendTarget, "source": "agent", "message": "a send followed by spaces"})
		request := v1Request(http.MethodPost, "/v1/messages/send", small+strings.Repeat(" ", v1BodyLimit))
		// With no Content-Length the route reads the body to find its size, so the refusal is
		// the read's past the first JSON value, not the refusal of a Content-Length past the limit.
		request.ContentLength = -1
		request.TransferEncoding = []string{"chunked"}
		logged := rig.logs.Len()
		var answer *httptest.ResponseRecorder
		effects := rig.observer.window(t, func() {
			answer = rig.serve(t, request)
		})
		if answer == nil {
			effects.requireKnown(t)
		}
		if answer.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("a send of %d bytes followed by %d spaces: status %d, body %.300s; want 413", len(small), v1BodyLimit, answer.Code, answer.Body.String())
		}
		effects.requireNoApplicationEffects(t)
		wantRecord(t, rig.logs.String()[logged:], "listener send", map[string]any{
			"outcome": "too_large", "status": float64(http.StatusRequestEntityTooLarge),
		})
	})
}

// failsAfter is a request body that reads as data and then fails, as a client that resets its
// connection partway through its body does.
type failsAfter struct {
	data string
	read bool
}

func (f *failsAfter) Read(p []byte) (int, error) {
	if f.read {
		return 0, errors.New("connection reset by peer")
	}
	f.read = true
	return copy(p, f.data), nil
}

// A /v1 body is judged by what its decode met and what the read of its rest met, one of each:
// either one past the limit is a 413 naming it, any other failure of either is a 400
// "invalid json", and a body both read cleanly is served. Each case is sent with no
// Content-Length, so the route learns the body's size only by reading it.
func TestAV1BodyIsJudgedByItsDecodeAndTheReadOfItsRest(t *testing.T) {
	t.Parallel()
	overTheLimit := strings.Repeat(" ", v1BodyLimit)
	for _, row := range []struct {
		name    string
		body    io.Reader
		status  int
		message string
	}{
		{name: "the decode and the rest read cleanly", body: strings.NewReader(`{"a":1}`), status: 0, message: ""},
		{name: "the rest runs past the limit", body: strings.NewReader(`{"a":1}` + overTheLimit), status: http.StatusRequestEntityTooLarge, message: apiBodyTooLarge},
		{name: "the rest fails to read", body: &failsAfter{data: `{"a":1}`}, status: http.StatusBadRequest, message: "invalid json"},
		{name: "a syntax error, and the rest reads cleanly", body: strings.NewReader(`{"a":x} and more`), status: http.StatusBadRequest, message: "invalid json"},
		{name: "a syntax error, and the rest runs past the limit", body: strings.NewReader(`x` + overTheLimit), status: http.StatusRequestEntityTooLarge, message: apiBodyTooLarge},
		{name: "the decode runs past the limit", body: strings.NewReader(`"` + strings.Repeat("x", v1BodyLimit) + `"`), status: http.StatusRequestEntityTooLarge, message: apiBodyTooLarge},
		{name: "an empty body", body: strings.NewReader(""), status: http.StatusBadRequest, message: "invalid json"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", row.body)
			request.ContentLength = -1
			var into any
			status, message := readAPIBody(httptest.NewRecorder(), request, &into)
			if status != row.status || message != row.message {
				t.Fatalf("readAPIBody = %d %q, want %d %q", status, message, row.status, row.message)
			}
		})
	}
}

// wantServed serves request and asserts the route served it as it serves any request: 200, with
// the store write or publish the route makes.
func wantServed(t *testing.T, rig *bodyLimitRig, row bodyLimitRow, request bodyLimitRequest) {
	t.Helper()
	size := request.ContentLength
	var answer *httptest.ResponseRecorder
	effects := rig.observer.window(t, func() {
		answer = rig.serve(t, request.Request)
	})
	effects.requireKnown(t)
	if answer.Code != http.StatusOK {
		t.Fatalf("%s with a body of %d bytes: status %d, body %.300s; want 200", row.path, size, answer.Code, answer.Body.String())
	}
	request.effect.requireStored(t, rig, row.name, effects)
	t.Logf("%s served %d bytes: 200", row.path, size)
}

// requireStored reads the request's own stored message or leader record. An accepted request
// must commit beyond its raw before position; a setup record or unrelated write is not evidence.
func (want bodyLimitEffect) requireStored(t *testing.T, rig *bodyLimitRig, row string, effects kvEffects) {
	t.Helper()
	if want.topic != "" {
		for seq := effects.Before[bus.Stream]; seq < effects.After[bus.Stream]; {
			seq++
			message, err := rig.client.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t)))
			if errors.Is(err, natsgo.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				t.Fatalf("read %s's stored notification at %d: %v", row, seq, err)
			}
			if message.Subject != want.topic {
				continue
			}
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				t.Fatalf("decode %s's stored notification at %d: %v", row, seq, err)
			}
			if item.Topic == want.topic && item.Source == want.source &&
				(want.message == "" || item.PayloadSummary == want.message) &&
				(want.payload == "" || item.Payload == want.payload) &&
				(want.sourceEventID == "" || item.SourceEventID == want.sourceEventID) &&
				(want.dedupeKey == "" || item.DedupeKey == want.dedupeKey) {
				t.Logf("%s request-owned notification on %s committed at %d after %d", row, want.topic, seq, effects.Before[bus.Stream])
				return
			}
		}
		t.Fatalf("%s answered 200 without its request-owned stored notification on %s after %d (source event %q)", row, want.topic, effects.Before[bus.Stream], want.sourceEventID)
	}
	read := func(bucket, key string) natsgo.KeyValueEntry {
		t.Helper()
		kv, err := bus.OpenKeyValue(testwait.Context(t), rig.client.Conn, rig.client.JS(), bucket)
		if err != nil {
			t.Fatalf("open %s's stored witness bucket %s: %v", row, bucket, err)
		}
		entry, err := kv.NewestHeldFromLeader(testwait.Context(t), key)
		if err != nil {
			t.Fatalf("%s answered 200 without its request-owned stored record %s/%s: %v", row, bucket, key, err)
		}
		stream, subject := "KV_"+bucket, "$KV."+bucket+"."+key
		operation := ""
		if entry.Operation() == natsgo.KeyValueDelete {
			operation = "DEL"
		} else if entry.Operation() == natsgo.KeyValuePurge {
			operation = "PURGE"
		}
		for _, write := range effects.Writes[stream] {
			if write.Subject == subject && write.Operation == operation && write.Sequence == entry.Revision() &&
				entry.Revision() > effects.Before[stream] && entry.Revision() <= effects.After[stream] {
				return entry
			}
		}
		t.Fatalf("%s answered 200 without its request-owned committed operation on %s in (%d,%d]: stored revision %d, ordinary writes %+v",
			row, subject, effects.Before[stream], effects.After[stream], entry.Revision(), effects.Writes[stream])
		return nil
	}
	decode := func(entry natsgo.KeyValueEntry, into any) {
		t.Helper()
		if entry.Operation() != natsgo.KeyValuePut {
			t.Fatalf("%s's stored witness %s is operation %v, want PUT", row, entry.Key(), entry.Operation())
		}
		if err := json.Unmarshal(entry.Value(), into); err != nil {
			t.Fatalf("decode %s's stored witness %s: %v", row, entry.Key(), err)
		}
	}
	switch row {
	case "subscribe":
		var interest store.Interest
		decode(read(bus.InterestBucket, want.sessionID), &interest)
		topics := append(slices.Clone(want.topics), contracts.LegacyAgentSubject(want.sessionID))
		if interest.SessionID != want.sessionID || interest.MachineID != "test-machine" || interest.Dir != want.dir ||
			!slices.Equal(slices.Sorted(slices.Values(interest.Topics)), slices.Sorted(slices.Values(topics))) {
			t.Fatalf("subscribe's request-owned interest does not carry its registration: %+v, want session %s, dir %q, topics %v", interest, want.sessionID, want.dir, topics)
		}
		var entry session.SessionEntry
		decode(read(bus.SessionBucket, want.sessionID), &entry)
		if entry.SessionID != want.sessionID || entry.MachineID != "test-machine" || entry.Dir != want.dir || entry.Title != want.title ||
			!entry.SelfSubscribed || entry.ClientInstanceID != want.sessionID+"-instance" || entry.Host != "body-limit-host" ||
			entry.Delivery != session.DeliveryConsumer || entry.Epoch != "epoch-"+want.sessionID ||
			entry.Plugin != "@legion/pi-envoy" || entry.PluginVersion != "0.0.0" ||
			!slices.Equal(entry.Capabilities, []string{"aside", "btw", "steer"}) {
			t.Fatalf("subscribe's request-owned session does not carry its registration: %+v, want session %s, title %q, dir %q", entry, want.sessionID, want.title, want.dir)
		}
	case "unsubscribe":
		entry := read(bus.InterestBucket, want.sessionID)
		if entry.Operation() == natsgo.KeyValueDelete {
			return
		}
		var interest store.Interest
		decode(entry, &interest)
		if interest.SessionID != want.sessionID {
			t.Fatalf("unsubscribe's request-owned interest names %s, want %s", interest.SessionID, want.sessionID)
		}
		for _, topic := range want.topics {
			if slices.Contains(interest.Topics, topic) {
				t.Fatalf("unsubscribe's request-owned interest at revision %d still holds removed topic %s", entry.Revision(), topic)
			}
		}
	case "role claim":
		var claim store.RoleClaim
		decode(read(bus.RoleClaimBucket, want.role), &claim)
		if claim.HolderSessionID != want.sessionID {
			t.Fatalf("role claim's request-owned role %s names claimant %s, want %s", want.role, claim.HolderSessionID, want.sessionID)
		}
	case "legion agent batch", "legion agent entry":
		var entry legionagents.Entry
		decode(read(bus.LegionAgentBucket, "session."+want.sessionID), &entry)
		if entry.SessionID != want.sessionID || entry.LegionProject != "infra" || entry.Role != want.role {
			t.Fatalf("%s's request-owned agent record does not carry its entry: %+v, want session %s, project infra, role %s", row, entry, want.sessionID, want.role)
		}
	default:
		t.Fatalf("no request-owned stored witness for body-limit row %q", row)
	}
}

// wantRecord asserts that logs hold exactly one line named msg, carrying fields.
func wantRecord(t *testing.T, logs, msg string, fields map[string]any) {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(logs) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == msg {
			found = append(found, record)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the request logged %d %q lines, want one:\n%s", len(found), msg, logs)
	}
	for field, want := range fields {
		if found[0][field] != want {
			t.Fatalf("the %q line's %s = %#v, want %#v: %v", msg, field, found[0][field], want, found[0])
		}
	}
}
